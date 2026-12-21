  function openExtMetaAddSourceModal(tagDictSources, onSaved) {
    const dicts = (tagDictSources || []).slice();
    openModal({
      title: '手动添加自定义数据源',
      maxWidth: '580px',
      bodyHTML: `
        <div class="segmented extmeta-modal-tabs" role="tablist">
          <button type="button" data-emas-tab="path" class="active">本机路径 / 远程 URL</button>
          <button type="button" data-emas-tab="upload">Web 流式上传</button>
        </div>
        <div class="grid-2">
          <div class="field">
            <label for="emas-name">数据源名称</label>
            <input type="text" id="emas-name" placeholder="例如：本地社区离线图库">
          </div>
          <div class="field" id="emas-kind-field">
            <label for="emas-kind">数据源类型 (kind)</label>
            <select id="emas-kind">
              <option value="offline_sqlite">离线图库 (offline_sqlite)</option>
              <option value="tag_dictionary">标签词典 (tag_dictionary)</option>
              <option value="mapping_pack">映射包 (mapping_pack)</option>
              <option value="bangumi_archive">Bangumi 源 (bangumi_archive)</option>
            </select>
          </div>
        </div>
        <div class="grid-2">
          <div class="field" id="emas-schema-field">
            <label for="emas-schema" id="emas-schema-label">数据结构规范 (schemaType)</label>
            <select id="emas-schema">
              <option value="">自动探测（推荐）</option>
              <option value="komga_sqlite_v1">komga_sqlite_v1（Komga database.sqlite）</option>
              <option value="mangaalpha_meta_v2">mangaalpha_meta_v2（开放规范 v2）</option>
              <option value="mangaalpha_meta_v1">mangaalpha_meta_v1（单表标准）</option>
              <option value="gallery_v1">gallery_v1（四表图库兼容）</option>
              <option value="tag_translation_text_v1">tag_translation_text_v1（标签词典）</option>
              <option value="mangaalpha_mapping_v1">mangaalpha_mapping_v1（NDJSON 映射包）</option>
            </select>
          </div>
          <div class="field">
            <label for="emas-auto-update">自动更新频率</label>
            <select id="emas-auto-update">
              <option value="manual" selected>手动更新 (manual)</option>
              <option value="weekly">每周自动更新 (weekly)</option>
              <option value="monthly">每月自动更新 (monthly)</option>
            </select>
          </div>
        </div>
        <div id="emas-pane-path">
          <div class="field">
            <label for="emas-download-url">离线包下载链接（可选）</label>
            <input type="url" id="emas-download-url" placeholder="https://... (.sqlite / .zst / .gz / .zip / .ndjson.gz)">
          </div>
          <div class="field">
            <label for="emas-local-path">服务器本地文件路径（可选）</label>
            <input type="text" id="emas-local-path" placeholder="/data/metadata/my-meta.sqlite">
            <div class="field-hint extmeta-local-wal-hint">${EXT_LOCAL_WAL_HINT}</div>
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
            <label for="emas-tag-dict">关联标签词典</label>
            <select id="emas-tag-dict">
              <option value="">不使用翻译词典</option>
              ${dicts.map((d) => `<option value="${esc(d.id)}">${esc(d.name)}</option>`).join('')}
            </select>
          </div>
          <div class="field">
            <label for="emas-tag-mode">标签翻译模式</label>
            <select id="emas-tag-mode">
              <option value="zh" selected>中文标签（默认）</option>
              <option value="bilingual">中英双语标签</option>
              <option value="raw">英文原始标签（不翻译）</option>
            </select>
          </div>
        </div>
        <div class="field-hint" id="emas-gallery-dict-hint">图库自动关联中文标签词典。导入后可在源配置中更新或上传词典。</div>
        <div class="field" id="emas-import-covers-wrap">
          <label class="check-row">
            <input type="checkbox" id="emas-import-covers">
            <span>匹配时同时导入内嵌封面到本地</span>
          </label>
          <div class="field-hint">自动探测时，Komga 数据库默认导入封面。已导入的封面会保留在本地缓存。</div>
        </div>
        <div class="field" style="margin-bottom:0">
          <label class="check-row">
            <input type="checkbox" id="emas-enabled" checked>
            <span>创建后立即启用</span>
          </label>
        </div>
      `,
      footHTML: `
        <button type="button" class="btn btn-primary" id="emas-create-btn">添加数据源</button>
        <button type="button" class="btn btn-primary" id="emas-upload-btn" style="display:none">开始流式上传并导入</button>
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
            schemaLabel.textContent = isUpload ? '参考格式（用于封面导入默认值）' : '数据结构规范 (schemaType)';
            if (nameInput) {
              nameInput.placeholder = isUpload ? '可选，留空则自动使用上传文件名' : '例如：本地社区离线图库';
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
            toast('请输入数据源名称', 'error');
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
            toast('自定义数据源已添加');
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
    const candidateMap = new Map((chainCandidates || []).map((s) => [s.id, s]));
    let selected = extNormalizeChain(currentChainIDs);
    const itemsList = (chainCandidates || []).slice();
    selected.forEach((id) => {
      if (!candidateMap.has(id)) {
        const placeholder = { id, name: id === 'bangumi' ? '内置 Bangumi 源' : id, kind: id === 'bangumi' ? 'bangumi_archive' : 'offline_sqlite', ready: true, enabled: true };
        candidateMap.set(id, placeholder);
        itemsList.push(placeholder);
      }
    });

    openModal({
      title: `调整书库多源顺延链 · ${lib.name}`,
      maxWidth: '580px',
      bodyHTML: `
        <p style="margin:0 0 10px;font-size:12.5px;color:var(--text-secondary);line-height:1.6">
          勾选参与该书库刮削的离线元数据/Bangumi 源，并通过上下按钮调整优先级（<strong>#1 → #2 → ...</strong>）。
          <br>离线源全部未命中时自动由已启用的社区映射包兜底；若全部取消勾选则恢复默认使用内置 Bangumi 源。
        </p>
        ${itemsList.length === 0
          ? `<div class="empty-box">暂无可用的离线源或 Bangumi 源，请先在上方市场订阅或手动添加。</div>`
          : `<div id="mchain-picker" class="union-layer-list"></div>`}
      `,
      footHTML: `<button type="button" class="btn btn-primary" id="mchain-save">保存顺延链</button>`,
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
                  ${src.ready === false ? `<span class="badge badge-warn">未就绪</span>` : ''}
                  ${src.enabled === false ? `<span class="badge badge-warn">已停用（不生效）</span>` : ''}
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
              ? '顺延链已保存，请通过「单独操作 ▾ → 全量重匹配」应用新优先级'
              : '顺延链已保存');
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
      title: '脱敏映射包导出预览（mangaalpha_mapping_v1）',
      maxWidth: '820px',
      bodyHTML: `
        <div class="extmeta-export-preview-meta">
          <span class="badge badge-success">可导出脱敏条数：${count.toLocaleString()}</span>
          <span class="badge">已排除 NSFW：${excludedNsfw.toLocaleString()}</span>
          <span class="badge ${skippedPrivacy > 0 ? 'badge-warn' : ''}">隐私规则拦截：${skippedPrivacy.toLocaleString()}</span>
        </div>
        <p style="margin:0 0 12px;font-size:12.5px;color:var(--text-secondary);line-height:1.6">
          导出引擎已自动剔除本地磁盘路径、私有 IP、凭据与 URL；请抽检下方前 ${parsedSample.length} 条样本，确认不包含私人目录名或敏感信息后再下载提交 PR。
        </p>
        ${parsedSample.length === 0
          ? `<div class="empty-box">暂无符合筛选条件的可导出脱敏映射记录。</div>`
          : `
            <div class="table-wrap" style="margin-bottom:12px">
              <table class="data-table">
                <thead><tr><th>主键 (key)</th><th>原始键 (rawKey)</th><th>作者</th><th>目标源</th><th>目标 ID</th><th>来源</th><th>分级</th></tr></thead>
                <tbody>
                  ${parsedSample.map((r) => `
                    <tr>
                      <td class="cell-wrap">${esc(r.key || '')}</td>
                      <td class="cell-wrap">${esc(r.rawKey || '—')}</td>
                      <td>${esc(r.author || '—')}</td>
                      <td><span class="badge">${esc(r.targetSource || '')}</span></td>
                      <td><code>${esc(r.targetId || '')}</code></td>
                      <td><span class="badge">${esc(r.origin || '—')}</span></td>
                      <td>${r.isNsfw ? `<span class="badge badge-danger">NSFW</span>` : `<span class="badge">常规</span>`}</td>
                    </tr>`).join('')}
                </tbody>
              </table>
            </div>
            <details>
              <summary style="cursor:pointer;font-size:12.5px;color:var(--text-secondary);margin-bottom:6px">查看原始 NDJSON 文本（前 30 行）</summary>
              <pre class="extmeta-ndjson-preview">${esc(rawPreviewLines)}</pre>
            </details>
          `}
        <div style="margin-top:12px;font-size:12px;color:var(--text-muted)">
          共享方式：下载 <code>.ndjson</code> 后，前往社区元数据仓库提交 Pull Request（详见 <code>docs/METADATA_SOURCES.md</code>）。
        </div>
      `,
      footHTML: `
        <a href="${esc(extSafeHttpURL(repoPRUrl) || 'https://github.com/BlackMuseCode/mangaalpha-metadata-repo')}" target="_blank" rel="noopener noreferrer" class="btn">前往社区仓库提 PR ↗</a>
        <button type="button" class="btn btn-primary" id="extmeta-export-download-btn" ${count <= 0 && !ndjsonText ? 'disabled' : ''}>下载 .ndjson</button>
      `,
      onMount: () => {
        const dlBtn = document.getElementById('extmeta-export-download-btn');
        if (!dlBtn) return;
        dlBtn.onclick = async () => {
          dlBtn.disabled = true;
          try {
            if (ndjsonText) {
              if (!extTriggerBlobDownload('mangaalpha-mappings.ndjson', ndjsonText)) {
                throw new Error('当前环境不支持浏览器 Blob 下载');
              }
              toast(`已导出 ${count} 条脱敏映射 (.ndjson)`);
              return;
            }
            const uid = (typeof state === 'object' && state && state.auth && state.auth.userId) || '';
            const headers = { 'Content-Type': 'application/json', 'X-FK115-UI': '1' };
            if (uid) headers['X-FK115-User-Id'] = uid;
            const resp = await fetch('/admin/api/metadata/mappings/export', {
              method: 'POST',
              credentials: 'same-origin',
              headers,
              body: JSON.stringify(Object.assign({}, exportPayload, { preview: false })),
            });
            if (!resp.ok) throw new Error(`导出下载失败 (${resp.status})`);
            const blob = await resp.blob();
            if (!extTriggerBlobDownload('mangaalpha-mappings.ndjson', blob)) {
              throw new Error('当前环境不支持浏览器 Blob 下载');
            }
            toast('脱敏映射包已开始下载');
          } catch (err) {
            toast(err.message, 'error');
          } finally {
            if (dlBtn.isConnected) dlBtn.disabled = false;
          }
        };
      },
    });
  }

  function bindLibrarySourceExportCard(body, onConverted) {
    const allEl = document.getElementById('extmeta-libexp-all-libs');
    const libCbs = Array.from(body.querySelectorAll('input[data-extmeta-libexp-lib]'));
    const coverEl = document.getElementById('extmeta-libexp-cover-mode');
    const progEl = document.getElementById('extmeta-libexp-progress');
    const pinEl = document.getElementById('extmeta-libexp-pin');
    const nameEl = document.getElementById('extmeta-libexp-name');
    const convertBtn = document.getElementById('extmeta-libexp-convert-btn');
    const downloadBtn = document.getElementById('extmeta-libexp-download-btn');
    if (!convertBtn && !downloadBtn) return;
    const readDraft = () => {
      const allLibs = allEl ? Boolean(allEl.checked) : true;
      const d = { allLibs, libraryIds: allLibs ? [] : libCbs.filter((c) => c.checked).map((c) => c.value), coverMode: coverEl ? coverEl.value : 'all_covers', includeReadingProgress: progEl ? Boolean(progEl.checked) : false, pinToTop: pinEl ? Boolean(pinEl.checked) : true, sourceName: nameEl ? nameEl.value.trim() : '' };
      if (typeof state === 'object' && state) state.extMetaLibExportDraft = d;
      return d;
    };
    const setBusy = (busy) => { if (convertBtn && convertBtn.isConnected) convertBtn.disabled = busy; if (downloadBtn && downloadBtn.isConnected) downloadBtn.disabled = busy; };
    if (allEl) allEl.onchange = () => { if (allEl.checked) libCbs.forEach((c) => { c.checked = false; }); readDraft(); };
    libCbs.forEach((cb) => { cb.onchange = () => { if (cb.checked && allEl) allEl.checked = false; if (!libCbs.some((c) => c.checked) && allEl) allEl.checked = true; readDraft(); }; });
    [coverEl, progEl, pinEl, nameEl].forEach((el) => { if (el) el.onchange = readDraft; });
    if (nameEl) nameEl.oninput = readDraft;
    if (convertBtn) convertBtn.onclick = async () => {
      const d = readDraft();
      setBusy(true);
      try {
        const res = await api('/admin/api/metadata/convert-library-source', { method: 'POST', body: { libraryIds: d.libraryIds, coverMode: d.coverMode, includeReadingProgress: d.includeReadingProgress, pinToTop: d.pinToTop, sourceName: d.sourceName } });
        const progPart = Number(res.progressCount || 0) > 0 ? ` · ${Number(res.progressCount).toLocaleString()} 条阅读进度` : '';
        toast(`已转为离线源「${res.sourceName || d.sourceName || '书库离线源'}」：${Number(res.seriesCount || 0).toLocaleString()} 部作品 · ${Number(res.coverCount || 0).toLocaleString()} 张封面${progPart}${res.pinnedToTop ? '（已置顶第 1 优先级）' : ''}`);
        if (onConverted) onConverted();
      } catch (err) { toast(err.message, 'error'); } finally { setBusy(false); }
    };
    if (downloadBtn) downloadBtn.onclick = async () => {
      const d = readDraft();
      setBusy(true);
      try {
        const uid = (typeof state === 'object' && state && state.auth && state.auth.userId) || '';
        const headers = { 'Content-Type': 'application/json', 'X-FK115-UI': '1', ...(uid ? { 'X-FK115-User-Id': uid } : {}) };
        const resp = await fetch('/admin/api/metadata/export-library-source', { method: 'POST', credentials: 'same-origin', headers, body: JSON.stringify({ libraryIds: d.libraryIds, coverMode: d.coverMode, includeReadingProgress: d.includeReadingProgress, sourceName: d.sourceName }) });
        if (!resp.ok) { let msg = `导出失败 (${resp.status})`; try { const j = await resp.json(); if (j && j.message) msg = j.message; } catch (_) {} throw new Error(msg); }
        const cd = resp.headers && typeof resp.headers.get === 'function' ? (resp.headers.get('Content-Disposition') || '') : '';
        const m = cd.match(/filename="([^"]+)"/i);
        if (!extTriggerBlobDownload(m ? m[1] : 'mangaalpha-library-meta.sqlite', await resp.blob())) throw new Error('当前环境不支持浏览器 Blob 下载');
        toast('离线元数据 .sqlite 文件已开始下载');
      } catch (err) { toast(err.message, 'error'); } finally { setBusy(false); }
    };
  }

  async function renderAdminBangumi(body) {
    const seq = typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0);
    const reqSeq = (state.adminBangumiReqSeq = (state.adminBangumiReqSeq || 0) + 1);
    const uid = state.auth?.userId || '';
    const [st, libs, tracker, extOverview] = await Promise.all([
      api('/admin/api/bangumi/status'),
      api('/admin/api/libraries'),
      api('/admin/api/bangumi/tracker?limit=0').catch(() => ({})),
      api('/admin/api/metadata/overview').catch(() => ({})),
    ]);
    const curSeq = typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0);
    if (curSeq !== seq || reqSeq !== state.adminBangumiReqSeq || body?.isConnected === false || (state.auth?.userId || '') !== uid) return;
    paintAdminBangumi(body, st, libs || [], tracker || {}, extOverview || {}, seq);
  }

  function paintAdminBangumi(body, st, libs = [], tracker = {}, extOverview = {}, pollSeq = (typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0))) {
    const refreshBangumi = () => (typeof runAdminSubRender === 'function'
      ? runAdminSubRender('bangumi', body, () => renderAdminBangumi(body))
      : renderAdminBangumi(body).catch((err) => {
        if (err && err.name !== 'AbortError' && !err.recovered) toast(err.message || '刷新失败', 'error');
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
        ? '本次请同时包含 NSFW 作品（使用 nsfw=all）。'
        : '本次仅处理非 NSFW 作品（默认 nsfw=exclude）。';
      return `请帮我把 MangaAlpha（${base}）中规则未命中的漫画精确匹配并绑定 Bangumi 条目。\n请先读取公开内置指引：${guideUrl}\n然后严格按指引完成两步：\n1. 如尚未授权，先发起一键授权请求并把「授权确认链接」和「核对码」发给我，待我点击批准后自动领取 API Key；\n2. 领取授权后按内置防幻觉 SOP 逐条核实候选并批量绑定。${nsfwNote}\n补充能力：如用于自动化上传/下载后通知增量刷新，可调用 POST /api/agent/v1/ingest/notify（或 /libraries/{libraryID}/ingest）局部入库，无需全库重扫。\n遇到疑似 Bug 请优先整理脱敏说明，引导我通过后台「官方反馈中心」或 https://malpha.cc/feedback 提交（严禁读取、索要或提交用户的 MAFB- 反馈码，严禁代发或泄露隐私）；功能需求可生成脱敏 Markdown 草稿与 GitHub 模板链接交由我自行提交。`;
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
    const weekdays = ['周日', '周一', '周二', '周三', '周四', '周五', '周六'];
    const checkResultLabel = (r) => ({
      up_to_date: '已是最新（已跳过下载）',
      updated: '已下载并更新离线库',
      failed: '检查或更新失败',
      canceled: '已取消',
    }[r] || r || '');

    body.innerHTML = `
      <div class="stat-grid stat-grid-4">
        <div class="stat-box"><div class="k">总系列数</div><div class="v">${Number(st.totalSeries || 0).toLocaleString()}${(!st.showNsfw && st.nsfwCount > 0) ? `<span class="stat-note">已隐藏 NSFW ${Number(st.nsfwCount).toLocaleString()} 部</span>` : ''}</div></div>
        <div class="stat-box"><div class="k">已匹配</div><div class="v" style="color:var(--success)">${Number(st.matchedCount || 0).toLocaleString()}</div></div>
        <div class="stat-box"><div class="k">待刮削</div><div class="v">${Number(st.pendingCount || 0).toLocaleString()}</div></div>
        <div class="stat-box"><div class="k">未匹配</div><div class="v" style="color:var(--warn)">${Number(st.unmatchedCount || 0).toLocaleString()}</div></div>
      </div>

      <details class="card extmeta-guide-card" id="extmeta-guide-details" ${guideOpen ? 'open' : ''}>
        <summary class="extmeta-guide-summary">
          <span class="extmeta-guide-title">
            <span class="extmeta-guide-caret">▶</span>
            <span>新手引导：多源元数据刮削、市场订阅与顺延链配置说明</span>
          </span>
          <span class="badge">快速上手</span>
        </summary>
        <div class="extmeta-guide-body">
          <ol class="extmeta-guide-list">
            <li><strong>内置 Bangumi 离线索引库</strong>：在下方「Bangumi 离线索引库」拉取中文简介增强镜像或官方原版快照，即可本地毫秒级完成常规漫画匹配，并支持 <code>api.bgm.tv</code> 实时搜索与 AI Agent 协助。</li>
            <li><strong>元数据市场与源管理</strong>。订阅仓库 <code>repo.json</code>，按需启用并下载扩展离线 SQLite 图库、标签翻译词典或社区脱敏映射包。</li>
            <li><strong>在书库管理刮削并配置顺延链</strong>。可在书库卡片或多选工具栏启动刮削，通过「顺延链」为每个顶层书库设置 <code>#1 → #2 → ...</code>。默认使用内置 Bangumi 源，所有离线源均未命中时由已启用的社区映射包兜底。 <a href="/admin?tab=libraries" data-nav style="color:var(--accent);font-weight:600">前往书库管理 →</a></li>
          </ol>
        </div>
      </details>

      <div class="card" id="extmeta-agent-card">
        <div class="section-head" style="margin-bottom:8px">
          <h3>使用 AI Agent 协助匹配未命中作品</h3>
          <span class="badge ${Number(st.unmatchedCount || 0) > 0 ? 'badge-accent' : 'badge-success'}">未命中 ${Number(st.unmatchedCount || 0).toLocaleString()} 部 · 待刮削 ${Number(st.pendingCount || 0).toLocaleString()} 部</span>
        </div>
        <p style="margin:0 0 10px;font-size:12.5px;color:var(--text-secondary);line-height:1.65">
          无需在服务器配置大模型 Key：直接将下方提示词复制给你手头的 <strong>Claude Code / Codex / Cursor / Antigravity / OpenClaw</strong> 等 AI Agent。
          Agent 会自动读取公开内置指引（不含任何私密书库数据），发给你一个带<strong>核对码</strong>的一键授权链接；你点击批准后，Agent 自动按防幻觉 SOP 核实候选并批量绑定。
        </p>
        <div style="display:flex;flex-wrap:wrap;gap:10px;align-items:center;margin-bottom:10px">
          <button type="button" class="btn btn-primary btn-sm" id="bgm-agent-copy-btn">复制给 AI Agent</button>
          <a class="btn btn-sm" href="/api/agent/v1/guide" target="_blank" rel="noopener noreferrer">查看内置匹配指引 ↗</a>
          <label class="check-row" style="font-size:12.5px;color:var(--text-secondary)">
            <input type="checkbox" id="bgm-agent-include-nsfw" ${agentIncludeNsfw ? 'checked' : ''}>
            <span>本次包含 NSFW 作品（默认排除）</span>
          </label>
        </div>
        <pre id="bgm-agent-prompt-box" class="code-box" style="margin:0;white-space:pre-wrap;word-break:break-word;font-size:12px;line-height:1.6;user-select:all">${esc(agentPromptText)}</pre>
      </div>

      <div class="grid-2" style="align-items:start">
        <div class="card" id="bgm-nsfw-info-card">
          <div style="display:flex;align-items:center;justify-content:space-between;flex-wrap:wrap;gap:12px">
            <div>
              <h3 style="margin:0 0 4px">NSFW 分级识别与按账号隔离</h3>
              <div style="font-size:12.5px;color:var(--text-secondary);overflow-wrap:anywhere">
                系统自动识别 Bangumi <code>nsfw: true</code> 条目、扩展源 NSFW 条目及含成人目录特征的作品（非 <code>nsfw: true</code> 的普通受限标签作品不受影响），当前未隐藏书库中共识别 <strong>${Number(st.nsfwCount || 0).toLocaleString()}</strong> 部 NSFW 作品。默认对前台书架、Komga 客户端与 OPDS 隐藏；账号授权在「<a href="/admin?tab=users" data-nav style="color:var(--accent)">用户管理</a>」配置，个人显示开关在「<a href="/account" data-nav style="color:var(--accent)">账号设置</a>」调整。
              </div>
            </div>
            <div style="display:flex;flex-wrap:wrap;gap:8px">
              <a href="/admin?tab=users" data-nav class="btn btn-sm">前往用户管理</a>
              <a href="/account" data-nav class="btn btn-sm">前往账号设置</a>
            </div>
          </div>
        </div>

        <div class="card">
          <div class="section-head" style="margin-bottom:8px">
            <h3>网络代理设置（Bangumi 与扩展元数据通用）</h3>
            <span class="badge ${st.proxyUrl ? 'badge-success' : ''}">${st.proxyUrl ? '已启用代理' : '当前为直连'}</span>
          </div>
          <p style="font-size:12.5px;color:var(--text-secondary);margin:0 0 12px">
            统一加速 GitHub 离线快照与元数据市场下载（中文简介增强版 / <code>bangumi/Archive</code> / 扩展源仓库）、软件版本更新检测与下载、<code>api.bgm.tv</code> 检索与封面抓取。<strong>仅作用于元数据与 GitHub 相关请求，绝不影响 115 网盘与 WebDAV 流量。</strong>
          </p>
          <div class="inline-action-bar">
            <input type="text" id="bgm-proxy-url" value="${esc(proxyInputVal)}" placeholder="留空直连；支持 http://127.0.0.1:7890 或 socks5://127.0.0.1:1080" style="height:36px;padding:0 11px;border-radius:8px;border:1px solid var(--border-strong);background:var(--bg-input);color:var(--text)">
            <button type="button" class="btn btn-primary" id="bgm-proxy-save">保存代理</button>
            <button type="button" class="btn" id="bgm-proxy-test">测试连通性与延迟</button>
            ${st.proxyUrl ? `<button type="button" class="btn" id="bgm-proxy-clear">清空改回直连</button>` : ''}
          </div>
          <div id="bgm-proxy-probe-result" style="margin-top:10px;font-size:12.5px">${state.bgmProxyProbeHTML || ''}</div>
        </div>
      </div>

      <div class="card">
        <h3>Bangumi 离线索引库</h3>
        <p style="font-size:12.5px;color:var(--text-secondary)">
          支持默认<strong>中文简介增强镜像</strong>（全站非 NSFW 外文简介 AI 翻译为简体中文，与官方 100% 同构）或切换回 <code>bangumi/Archive</code> 官方原版 / 自定义源。拉取快照并校验 SHA256 后流式导入全量书籍主条目，几万部漫画可在本地 SQLite 毫秒级完成匹配，零 API 限流风险。
        </p>
        <form id="bgm-arch-source-form" style="margin:10px 0 12px;padding:10px 12px;border-radius:8px;background:var(--bg-input);border:1px solid var(--border)">
          <div style="font-size:12.5px;font-weight:600;margin-bottom:6px">离线快照数据源</div>
          <div class="inline-action-bar">
            <select id="bgm-arch-source" style="height:30px;padding:0 8px;border-radius:7px;border:1px solid var(--border-strong);background:var(--bg-card);color:var(--text)">
              <option value="zh_cn" ${srcState.source === 'zh_cn' ? 'selected' : ''}>中文简介增强镜像（默认 · xJogger/bangumi-archive-zh）</option>
              <option value="official" ${srcState.source === 'official' ? 'selected' : ''}>Bangumi 官方原版（bangumi/Archive）</option>
              <option value="custom" ${srcState.source === 'custom' ? 'selected' : ''}>自定义兼容源（aux/latest.json）</option>
            </select>
            <button type="submit" class="btn btn-sm" ${arch.updating ? 'disabled' : ''}>保存源</button>
          </div>
          <div id="bgm-arch-custom-wrap" style="margin-top:8px;display:${srcState.source === 'custom' ? '' : 'none'}">
            <input type="url" id="bgm-arch-custom-url" value="${esc(srcState.customUrl)}" placeholder="https://raw.githubusercontent.com/.../aux/latest.json" style="width:100%;height:30px;padding:0 10px;border-radius:7px;border:1px solid var(--border-strong);background:var(--bg-card);color:var(--text)">
          </div>
          ${archSrc.metaUrl ? `<div style="margin-top:6px;font-size:11.5px;color:var(--text-muted);word-break:break-all">当前元数据地址：<code>${esc(archSrc.metaUrl)}</code></div>` : ''}
        </form>
        <div style="font-size:13px;margin:12px 0;display:grid;gap:4px">
          <div>状态：${archReady ? `<span class="badge badge-success">已就绪 · ${Number(arch.subjectCount || 0).toLocaleString()} 条书籍条目</span>` : `<span class="badge badge-warn">尚未建立离线索引</span>`}</div>
          ${arch.dumpName ? `<div style="color:var(--text-muted);font-size:12px">快照版本：${esc(arch.dumpName)} · 导入于 ${fmtTime(arch.importedAt)}</div>` : ''}
          ${(arch.lastCheckAt || sched.lastCheckedAt) ? `<div style="color:var(--text-muted);font-size:12px">最近检查：${fmtTime(arch.lastCheckAt || sched.lastCheckedAt)}${checkResultLabel(arch.lastCheckResult || sched.lastResult) ? ` · ${esc(checkResultLabel(arch.lastCheckResult || sched.lastResult))}` : ''}</div>` : ''}
          ${arch.lastSyncAt ? `<div style="color:var(--text-muted);font-size:12px">最近元数据自动同步：${fmtTime(arch.lastSyncAt)} · 增量更新 ${Number(arch.lastSyncUpdatedSeries || 0).toLocaleString()} 部作品</div>` : ''}
          ${arch.updating ? `
            <div style="margin-top:6px">
              <div style="font-size:12px;color:var(--accent);margin-bottom:4px">正在更新：${esc(arch.phase || '下载/解析中')} ${arch.totalBytes > 0 ? `(${fmtBytes(arch.downloadedBytes)} / ${fmtBytes(arch.totalBytes)} · ${dlPct}%)` : ''}</div>
              <div class="progress-track"><span style="width:${dlPct || 35}%"></span></div>
            </div>` : ''}
          ${arch.lastError ? `<div style="color:var(--danger);font-size:12px">最近错误：${esc(arch.lastError)}</div>` : ''}
          ${arch.lastSyncError ? `<div style="color:var(--danger);font-size:12px">最近同步错误：${esc(arch.lastSyncError)}</div>` : ''}
        </div>
        ${archNeedsTankobonReimport ? `
        <div class="extmeta-warn-banner" id="bgm-arch-tankobon-banner" role="alert">
          <div class="extmeta-warn-banner-body">
            <strong>⚠ 需要重新导入：</strong>
            <span>当前 Bangumi 离线库版本早于 v6。重新导入后即可使用完整书籍关联，并自动补匹配番外、画集和第 0 卷。</span>
          </div>
          <button type="button" class="btn btn-sm" id="bgm-arch-reimport-tankobon-btn" ${arch.updating ? 'disabled' : ''}>重新导入离线库</button>
        </div>` : ''}
        <div style="display:flex;gap:8px;flex-wrap:wrap">
          <button type="button" class="btn btn-primary" id="bgm-arch-update" ${arch.updating ? 'disabled' : ''}>${archReady ? '检查并更新离线索引库' : '一键下载并构建离线索引库'}</button>
          ${arch.updating ? `<button type="button" class="btn" id="bgm-arch-cancel">取消下载</button>` : ''}
        </div>

        <form id="bgm-arch-sched-form" style="margin-top:14px;padding-top:12px;border-top:1px solid var(--border)">
          <div style="display:flex;align-items:center;justify-content:space-between;gap:8px;flex-wrap:wrap;margin-bottom:8px">
            <strong style="font-size:13px">定时检查更新（服务器本机时区）</strong>
            <label class="check-row" style="font-size:12.5px">
              <input type="checkbox" id="bgm-arch-sched-enabled" ${schedState.enabled ? 'checked' : ''}>
              <span>启用定时更新</span>
            </label>
          </div>
          <div style="display:flex;gap:8px;flex-wrap:wrap;align-items:center">
            <select id="bgm-arch-sched-freq" style="height:30px;padding:0 8px;border-radius:7px;border:1px solid var(--border-strong);background:var(--bg-input);color:var(--text)">
              <option value="weekly" ${schedState.frequency === 'weekly' ? 'selected' : ''}>每周</option>
              <option value="monthly" ${schedState.frequency === 'monthly' ? 'selected' : ''}>每月</option>
            </select>
            <select id="bgm-arch-sched-dow" style="height:30px;padding:0 8px;border-radius:7px;border:1px solid var(--border-strong);background:var(--bg-input);color:var(--text);display:${schedState.frequency === 'weekly' ? '' : 'none'}">
              ${weekdays.map((lbl, idx) => `<option value="${idx}" ${schedState.dayOfWeek === idx ? 'selected' : ''}>${lbl}</option>`).join('')}
            </select>
            <select id="bgm-arch-sched-dom" style="height:30px;padding:0 8px;border-radius:7px;border:1px solid var(--border-strong);background:var(--bg-input);color:var(--text);display:${schedState.frequency === 'monthly' ? '' : 'none'}">
              ${Array.from({ length: 28 }, (_, i) => i + 1).map((d) => `<option value="${d}" ${schedState.dayOfMonth === d ? 'selected' : ''}>每月 ${d} 日</option>`).join('')}
            </select>
            <input type="time" id="bgm-arch-sched-time" value="${esc(schedState.timeOfDay)}" style="height:30px;padding:0 8px;border-radius:7px;border:1px solid var(--border-strong);background:var(--bg-input);color:var(--text)">
            <button type="submit" class="btn btn-sm">保存定时</button>
          </div>
          <div style="margin-top:6px;font-size:11.5px;color:var(--text-muted);line-height:1.5">
            ${sched.enabled && sched.nextRunAt ? `下次计划检查：<strong>${fmtTime(sched.nextRunAt)}</strong> · ` : ''}${archSrc.source === 'official'
              ? '官方原版每周三约 05:04 发布新快照（默认推荐周三 06:00）；'
              : '上游每周三约 05:04 发布，中文增强镜像于周三上午完成增量翻译发布（默认推荐周四 06:00，切换数据源时若未自定义时间会自动同步对应默认日）；'}快照未更新自动跳过下载，导入新版后自动本地增量同步已匹配作品的未锁定元数据（不重下封面、不覆盖手动锁定字段）。
          </div>
        </form>
      </div>

      ${showOnlineEnrichBanner ? `
            <div class="extmeta-enrich-banner">
              <span class="badge ${onlineEnrichCooldown ? 'badge-danger' : onlineEnrichRunning ? 'badge-accent' : ''}">
                ${onlineEnrichCooldown ? '在线补全已熔断保护' : onlineEnrichRunning ? '在线补全运行中' : onlineEnrich.status === 'canceled' ? '在线补全已取消' : onlineEnrich.status === 'success' ? '在线补全已完成' : '在线补全状态'}
              </span>
              <span>已处理 ${onlineProcessed}${onlineTotal > 0 ? ` / ${onlineTotal}` : ''}${(onlineEnrich.matched != null || onlineEnrich.failed != null) ? ` · 命中 ${onlineMatched} · 失败 ${onlineFailed}` : ''}</span>
              ${onlineHTTPStatus > 0 ? `<span class="badge badge-warn">HTTP ${onlineHTTPStatus}</span>` : ''}
              ${onlineEnrich.cooldownUntil ? `<span class="badge badge-warn">冷却至：${fmtTime(onlineEnrich.cooldownUntil)}</span>` : ''}
              ${onlineEnrich.lastError ? `<span style="color:var(--danger)">${esc(onlineEnrich.lastError)}</span>` : ''}
            </div>` : ''}

      <div class="card" id="extmeta-market-card">
        <div class="section-head" style="margin-bottom:8px">
          <h3>元数据市场与源管理</h3>
          <button type="button" class="btn btn-sm" id="extmeta-source-add-btn">+ 手动添加自定义源</button>
        </div>
        <p style="font-size:12.5px;color:var(--text-secondary);margin:0 0 10px">
          通过标准 <code>mangaalpha-repo-v1</code> 仓库清单订阅社区离线图库、标签翻译词典与脱敏映射包，也可手动接入服务器本地 SQLite 文件或兼容在线 API。
        </p>
        <div class="inline-action-bar">
          <input type="url" id="extmeta-repo-url" value="${esc(repoDraftVal)}" placeholder="输入元数据仓库 repo.json 地址（https://.../repo.json）" style="height:36px;padding:0 11px;border-radius:8px;border:1px solid var(--border-strong);background:var(--bg-input);color:var(--text)">
          <button type="button" class="btn btn-primary" id="extmeta-repo-subscribe-btn">订阅仓库</button>
        </div>
        <div class="extmeta-rec-row">
          <button type="button" class="btn btn-sm btn-rec-fill" id="extmeta-repo-fill-rec">填入社区推荐仓库地址</button>
          <span class="field-hint">点击仅预填地址，确认无误后再点击「订阅仓库」（不自动发起请求）。</span>
        </div>

        <div class="extmeta-subdivider">
          <div style="font-size:13px;font-weight:600;margin-bottom:8px">已订阅仓库（${repos.length}）</div>
          ${repos.length === 0
            ? `<div class="empty-box" style="padding:18px">暂未订阅外部元数据仓库。</div>`
            : `<div class="extmeta-repo-list">
                ${repos.map((r) => {
                  const safeHome = extSafeHttpURL(r.homepage);
                  return `
                    <div class="extmeta-repo-item">
                      <div class="extmeta-repo-info">
                        <div class="extmeta-source-title-row">
                          <strong>${esc(r.name || r.url)}</strong>
                          ${r.repoVersion ? `<span class="badge badge-accent">${esc(r.repoVersion)}</span>` : ''}
                          ${r.enabled === false ? `<span class="badge badge-warn">已停用</span>` : ''}
                        </div>
                        ${r.description ? `<div style="font-size:12px;color:var(--text-secondary);margin-top:3px">${esc(r.description)}</div>` : ''}
                        <div class="extmeta-repo-url"><code>${esc(r.url)}</code></div>
                        <div class="extmeta-source-meta">
                          <span>上次同步：${fmtTime(r.lastSyncedAt)}</span>
                          ${safeHome ? `<a href="${esc(safeHome)}" target="_blank" rel="noopener noreferrer" style="color:var(--accent)">仓库主页 ↗</a>` : ''}
                        </div>
                        ${r.lastError ? `<div class="extmeta-source-err">同步错误：${esc(r.lastError)}</div>` : ''}
                      </div>
                      <div class="extmeta-repo-actions">
                        <button type="button" class="btn btn-sm" data-extmeta-repo-refresh="${esc(r.id)}">刷新</button>
                        <button type="button" class="btn btn-sm" data-extmeta-repo-del="${esc(r.id)}" data-extmeta-repo-name="${esc(r.name || r.url)}">删除</button>
                      </div>
                    </div>`;
                }).join('')}
              </div>`}
        </div>

        <div class="extmeta-subdivider" style="margin-bottom:0">
          <div class="section-head" style="margin-bottom:8px">
            <span style="font-size:13px;font-weight:600">已配置扩展数据源（${visibleMarketSources.length}）</span>
            <span class="badge">${visibleMarketSources.filter((s) => s.ready).length} 个已就绪</span>
          </div>
          ${visibleMarketSources.length === 0
            ? `<div class="empty-box" style="padding:18px">暂无扩展数据源，请订阅仓库或点击右上角「+ 手动添加自定义源」。</div>`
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
                    downloading: '下载中',
                    indexing: '建索引中',
                    syncing: '同步中',
                    running: '同步中',
                  }[rawPhase] || rawPhase || '同步中');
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
                            <span class="badge ${s.ready ? 'badge-success' : 'badge-warn'}">${s.ready ? '已就绪' : '未就绪'}</span>
                            <span class="badge ${s.enabled ? 'badge-accent' : ''}">${s.enabled ? '已启用' : '已停用'}</span>
                            ${s.kind === 'offline_sqlite' && s.importCovers ? `<span class="badge badge-accent">匹配时导入内嵌封面</span>` : ''}
                            ${s.onlineEnabled ? `<span class="badge badge-warn">在线补全已开</span>` : ''}
                          </div>
                          ${s.description ? `<div style="font-size:12px;color:var(--text-secondary);margin-top:4px">${esc(s.description)}</div>` : ''}
                          ${extWalWarningHTML(s)}
                          <div class="extmeta-source-meta">
                            <span>条目数：<strong>${Number(s.entryCount || 0).toLocaleString()}</strong></span>
                            ${Number(s.fileSize || 0) > 0 ? `<span>体积：${fmtBytes(s.fileSize)}</span>` : ''}
                            <span>更新频率：${esc(extAutoUpdateLabel(s.autoUpdate))}</span>
                            <span>上次更新：${fmtTime(s.lastUpdatedAt)}</span>
                            ${isGallery ? `<span>标题策略：${esc((EXT_GALLERY_TITLE_MODES[s.titleMode] || EXT_GALLERY_TITLE_MODES.zh_clean)[0])}</span>
                              <span>标签翻译：${esc(extTagDisplayModeLabel(s.tagDisplayMode))}${s.tagDisplayMode === 'raw' ? '' : `（${esc(dictStatus)}）`}</span>`
                              : dict ? `<span>词典：${esc(dict.name)}（${esc(extTagDisplayModeLabel(s.tagDisplayMode))}）</span>` : ''}
                          </div>
                          ${(s.localPath || s.downloadUrl || s.onlineApiUrl) ? `
                            <div class="extmeta-source-meta">
                              ${s.localPath ? `<span>本地路径：<code>${esc(s.localPath)}</code></span>` : ''}
                              ${s.downloadUrl ? `<span>下载地址：<code>${esc(s.downloadUrl)}</code></span>` : ''}
                              ${s.onlineApiUrl ? `<span>在线 API：<code>${esc(s.onlineApiUrl)}</code></span>` : ''}
                            </div>` : ''}
                          ${syncJob ? `
                            <div class="extmeta-sync-box">
                              <div style="font-size:12px;color:var(--accent);margin-bottom:4px">
                                同步状态：${esc(syncPhaseLabel)}
                                ${syncJob.totalBytes > 0 ? ` · ${fmtBytes(syncJob.downloadedBytes)} / ${fmtBytes(syncJob.totalBytes)} (${syncPct}%)` : ''}
                                ${indexedCount > 0 ? ` · 已建索引 ${indexedCount.toLocaleString()} 条` : ''}
                              </div>
                              <div class="progress-track"><span style="width:${syncPct}%"></span></div>
                            </div>` : ''}
                          ${s.lastError ? `<div class="extmeta-source-err">最近错误：${esc(s.lastError)}</div>` : ''}
                        </div>
                        <div class="extmeta-source-actions">
                          <label class="check-row" style="margin-right:4px">
                            <input type="checkbox" data-extmeta-src-toggle="${esc(s.id)}" ${s.enabled ? 'checked' : ''}>
                            <span>启用</span>
                          </label>
                          <button type="button" class="btn btn-sm" data-extmeta-src-sync="${esc(s.id)}" data-force="false" ${syncJob ? 'disabled' : ''}>${s.ready ? '检查更新' : '立即下载'}</button>
                          <button type="button" class="btn btn-sm" data-extmeta-src-sync="${esc(s.id)}" data-force="true" ${syncJob ? 'disabled' : ''}>强制重下</button>
                          <button type="button" class="btn btn-sm" data-extmeta-src-edit="${esc(s.id)}">配置</button>
                          <button type="button" class="btn btn-sm" data-extmeta-src-del="${esc(s.id)}" data-extmeta-src-name="${esc(s.name)}">删除</button>
                        </div>
                      </div>
                    </div>`;
                }).join('')}
              </div>`}
        </div>
      </div>

      ${renderLibrarySourceExportCardHTML(libs)}

      <details class="card" id="extmeta-export-card">
        <summary>
          <strong>社区脱敏映射包导出（mangaalpha_mapping_v1）</strong>
          <span class="field-hint">展开可按书库脱敏导出 .ndjson 映射包或向社区提 PR</span>
        </summary>
        <div class="extmeta-export-body">
          <p style="font-size:12.5px;color:var(--text-secondary);margin:0 0 12px">
            将手动校对或 AI Agent 确认的高质量作品绑定导出为脱敏 <code>.ndjson</code> 映射包（仅含清洗标题、作者、目标源与条目 ID，自动过滤本地路径、IP、Token 与 URL），供自己备份或向社区仓库提 PR 共建共享。
          </p>
          <div class="field">
            <label>导出书库范围</label>
            <div class="extmeta-export-checks">
              <label class="check-row">
                <input type="checkbox" id="extmeta-export-all-libs" ${exportDraft.allLibs ? 'checked' : ''}>
                <span><strong>全部书库</strong></span>
              </label>
              ${topLevelLibs.map((l) => `
                <label class="check-row">
                  <input type="checkbox" data-extmeta-export-lib="${esc(l.id)}" value="${esc(l.id)}" ${!exportDraft.allLibs && exportDraft.libraryIds.includes(l.id) ? 'checked' : ''}>
                  <span>${esc(l.name)}${l.enabled === false ? ' <span class="badge badge-warn">已隐藏</span>' : ''}</span>
                </label>`).join('')}
            </div>
          </div>
          <div class="field">
            <label>包含的绑定来源</label>
            <div class="extmeta-export-checks">
              <label class="check-row"><input type="checkbox" data-extmeta-export-origin="manual" value="manual" ${exportDraft.origins.includes('manual') ? 'checked' : ''}><span>手动绑定 (manual)</span></label>
              <label class="check-row"><input type="checkbox" data-extmeta-export-origin="agent" value="agent" ${exportDraft.origins.includes('agent') ? 'checked' : ''}><span>AI Agent 绑定 (agent)</span></label>
              <label class="check-row"><input type="checkbox" data-extmeta-export-origin="auto" value="auto" ${exportDraft.origins.includes('auto') ? 'checked' : ''}><span>自动刮削命中 (auto)</span></label>
              <label class="check-row"><input type="checkbox" data-extmeta-export-origin="mapping" value="mapping" ${exportDraft.origins.includes('mapping') ? 'checked' : ''}><span>社区映射命中 (mapping)</span></label>
            </div>
          </div>
          <div class="field">
            <label class="check-row">
              <input type="checkbox" id="extmeta-export-include-nsfw" ${exportDraft.includeNsfw ? 'checked' : ''}>
              <span>包含 NSFW 条目（默认严格排除；公开共享前请先核对社区仓库收录规范）</span>
            </label>
          </div>
          <div style="display:flex;flex-wrap:wrap;gap:8px;align-items:center">
            <button type="button" class="btn btn-primary" id="extmeta-export-preview-btn">预览脱敏结果</button>
            <a href="${esc(extSafeHttpURL(extDeriveRepoPRURL(recommendedRepoUrl)))}" target="_blank" rel="noopener noreferrer" class="btn btn-sm">前往社区仓库提 PR ↗</a>
            <span class="field-hint">将先在弹窗展示脱敏条数、已排除 NSFW 数与前 30 条样本，确认无误后再下载 <code>.ndjson</code>。</span>
          </div>
        </div>
      </details>

      <div class="card" id="bgm-oauth-app-box">
        <div class="section-head" style="margin-bottom:8px;flex-wrap:wrap;gap:8px">
          <div>
            <h3 style="margin:0 0 4px">Bangumi 进度追踪器（全局 OAuth 应用配置）</h3>
            <div style="font-size:12.5px;color:var(--text-secondary)">
              每个账号独立绑定自己的 Bangumi 进度同步；管理员和普通用户均可在个人「账号设置」中管理自己的授权、开关与同步记录。
            </div>
          </div>
          <a href="/account" data-nav class="btn btn-sm btn-primary">前往「账号设置」管理我的同步 →</a>
        </div>
        <div style="margin-top:10px;padding:10px 12px;border-radius:8px;background:var(--bg-input);border:1px solid var(--border)">
          <div style="font-size:12.5px;font-weight:600;color:var(--text-secondary);margin-bottom:6px">
            全局自定义 Bangumi OAuth App（可选，默认使用官方内置应用${tr.usingCustomOAuthApp ? ' · 当前已启用自定义 App' : ''}）
          </div>
          <div style="font-size:12px;color:var(--text-muted);margin-bottom:8px">
            如需覆盖全服 OAuth 应用，可在 <a href="https://bgm.tv/dev/app" target="_blank" rel="noopener noreferrer" style="color:var(--accent)">bgm.tv/dev/app ↗</a> 自建应用（回调地址留空即可）并填入下方，对全站所有用户生效。
          </div>
          <div class="inline-action-bar">
            <input type="text" id="bgm-tracker-oauth-cid" value="${esc(trackerCustomIDDraft)}" placeholder="自定义 App ID（例如 bgm...）"
              style="height:30px;padding:0 10px;border-radius:8px;border:1px solid var(--border-strong);background:var(--bg-card);color:var(--text)">
            <input type="password" id="bgm-tracker-oauth-csec" autocomplete="off" value="${esc(trackerCustomSecDraft)}"
              placeholder="${tr.hasCustomOAuthSecret ? '已保存自定义 App Secret（留空保持不变）' : '自定义 App Secret'}"
              style="height:30px;padding:0 10px;border-radius:8px;border:1px solid var(--border-strong);background:var(--bg-card);color:var(--text)">
            <button type="button" class="btn btn-sm" id="bgm-tracker-oauth-app-save">保存自定义 App</button>
            ${tr.usingCustomOAuthApp ? `<button type="button" class="btn btn-sm" id="bgm-tracker-oauth-app-reset">恢复默认内置 App</button>` : ''}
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
        toast('已填入社区推荐仓库地址，请确认后点击「订阅仓库」');
      };
    }
    const repoSubBtn = document.getElementById('extmeta-repo-subscribe-btn');
    if (repoSubBtn && repoInputEl) {
      repoSubBtn.onclick = async () => {
        const url = repoInputEl.value.trim();
        if (!url) {
          toast('请输入元数据仓库 repo.json 地址', 'error');
          return;
        }
        repoSubBtn.disabled = true;
        try {
          await api('/admin/api/metadata/repos', { method: 'POST', body: { url } });
          if (typeof state === 'object' && state) state.extMetaRepoDraft = '';
          toast('仓库订阅成功');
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
          toast('仓库已刷新');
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
        if (!(await confirmModal(`确认删除订阅仓库「${name}」？该仓库下的订阅源及书库链引用将一并移除。`, { title: '删除元数据仓库', confirmText: '确认删除' }))) return;
        if (!btn.isConnected) return;
        btn.disabled = true;
        try {
          await api(`/admin/api/metadata/repos/${encodeURIComponent(id)}`, { method: 'DELETE' });
          toast('已删除订阅仓库');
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
          toast(nextEnabled ? `已启用数据源「${src.name}」` : `已停用数据源「${src.name}」`);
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
          toast(force ? '已开始强制重下并重建索引' : '已开始检查并同步数据源');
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
        if (!(await confirmModal(`确认删除数据源「${name}」？`, { title: '删除数据源', confirmText: '确认删除' }))) return;
        if (!btn.isConnected) return;
        btn.disabled = true;
        try {
          await api(`/admin/api/metadata/sources/${encodeURIComponent(id)}`, { method: 'DELETE' });
          toast('数据源已删除');
          void refreshBangumi();
        } catch (err) {
          btn.disabled = false;
          toast(err.message, 'error');
        }
      };
    });

    bindLibrarySourceExportCard(body, () => void refreshBangumi());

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
          toast('请至少勾选一种绑定来源', 'error');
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
        toast(proxyUrl ? '代理已保存并立即生效' : '已切换为直连模式');
        void refreshBangumi();
      } catch (err) { toast(err.message, 'error'); }
    };
    const clearProxyBtn = document.getElementById('bgm-proxy-clear');
    if (clearProxyBtn) {
      clearProxyBtn.onclick = async () => {
        try {
          state.bgmProxyProbeHTML = '';
          await api('/admin/api/bangumi/config', { method: 'PUT', body: { proxyUrl: '' } });
          toast('已清空代理并恢复直连');
          void refreshBangumi();
        } catch (err) { toast(err.message, 'error'); }
      };
    }
    document.getElementById('bgm-proxy-test').onclick = async () => {
      const btn = document.getElementById('bgm-proxy-test');
      const probeBox = document.getElementById('bgm-proxy-probe-result');
      const proxyUrl = document.getElementById('bgm-proxy-url').value.trim();
      btn.disabled = true;
      if (probeBox) probeBox.innerHTML = `<span style="color:var(--text-secondary)">正在测试 GitHub 与 api.bgm.tv 连通性…</span>`;
      try {
        const rep = await api('/admin/api/bangumi/proxy/test', { method: 'POST', body: { proxyUrl } });
        const fmtItem = (label, p) => p && p.ok
          ? `<span style="color:var(--success)">✅ ${label}：连通 (${p.latencyMs} ms${p.detail ? ` · ${esc(p.detail)}` : ''})</span>`
          : `<span style="color:var(--danger)">❌ ${label}：失败 (${esc((p && p.error) || '超时')})</span>`;
        state.bgmProxyProbeHTML = `<div style="display:flex;flex-wrap:wrap;gap:16px;padding:8px 11px;border-radius:8px;background:var(--bg-input);border:1px solid var(--border)">
          <span>模式：<strong>${rep.direct ? '直连' : esc(rep.proxyUrl)}</strong></span>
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
          toast('离线索引数据源已保存；点击「检查并更新离线索引库」即可拉取对应源');
          void refreshBangumi();
        } catch (err) { toast(err.message, 'error'); }
      };
    }

    document.getElementById('bgm-arch-update').onclick = async () => {
      try {
        if (!(await startOfflineDownload('/admin/api/bangumi/archive/update', { force: false }))) return;
        toast('已开始检查并更新离线索引库');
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
          toast('已开始重新导入 Bangumi 离线索引库');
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
          toast('Bangumi 离线库定时更新配置已保存');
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
        toast(ok ? '已复制提示词，直接粘贴给你的 AI Agent 即可' : '浏览器阻止自动复制，请手动全选下方文本框复制', ok ? 'info' : 'error');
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
          toast('全局自定义 Bangumi OAuth App 配置已保存');
          void refreshBangumi();
        } catch (err) {
          toast(err.message || '保存自定义 OAuth App 失败', 'error');
        } finally {
          oauthAppSaveBtn.disabled = false;
        }
      };
    }
    const oauthAppResetBtn = document.getElementById('bgm-tracker-oauth-app-reset');
    if (oauthAppResetBtn) {
      oauthAppResetBtn.onclick = async () => {
        if (!(await confirmModal('确认清除自定义 App 配置并恢复官方内置 MangaAlpha 应用？', { title: '恢复内置 OAuth 应用', confirmText: '确认恢复' }))) return;
        if (!oauthAppResetBtn.isConnected) return;
        try {
          await api('/admin/api/bangumi/tracker/config', { method: 'PUT', body: { clearCustomOAuthApp: true } });
          toast('已恢复默认内置 Bangumi OAuth 应用');
          void refreshBangumi();
        } catch (err) { toast(err.message, 'error'); }
      };
    }

    const hasActive = Boolean(arch.updating)
      || activeSyncs.some((j) => j.status === 'queued' || j.status === 'running')
      || Boolean(onlineEnrich && (onlineEnrich.running || onlineEnrich.status === 'running' || onlineEnrich.status === 'cooldown'));
    const curPollSeq = typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0);
    if (curPollSeq === pollSeq) {
      if (hasActive) {
        const pollBangumiTick = async () => {
          const isStillActive = () => {
            const nowSeq = typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0);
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
    const seq = typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0);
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
    const curSeq = typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0);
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

  function paintAdminJobs(body, pipelines = [], scans = [], covers = [], maints = [], bgmRuns = [], extScrapeRuns = [], libs = [], koboQueue = null, pollSeq = (typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0)), ingestLogs = []) {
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
      const targetName = r.libraryName
        || (ids.length > 0 ? ids.map((id) => (libMap.get(id) && libMap.get(id).name) || id).join('、') : '')
        || (libObj && libObj.name)
        || singleLibID
        || '全部未隐藏书库';
      const provType = isSingle ? (r.providerType || (libObj && libObj.providerType) || '') : '';
      const wdName = isSingle ? (r.webdavAccountName || (r.providerType ? '' : (libObj && libObj.webdavAccountName)) || '') : '';
      return `<strong>${esc(targetName)}</strong>${provType ? ` <span class="badge">${esc(providerLabel(provType, wdName))}</span>` : ''}`;
    };

    const jobSections = [
      ['kobo', 'Kobo 书库转换', Number(koboQueue?.queuedCount || 0) + Number(Boolean(koboQueue?.activeJob)), 0],
      ['pipelines', '自动化流水线', pipelineList.filter(isActive).length, pipelineList.length],
      ['scans', '书库扫描', scanList.filter(isActive).length, scanList.length],
      ['scrapes', '元数据刮削', mergedScrapes.filter(isActive).length, mergedScrapes.length],
      ['covers', '批量封面', coverJobs.filter(isActive).length, coverJobs.length],
      ['maint', '归档维护', archiveMaintJobs.filter(isActive).length, archiveMaintJobs.length],
    ];
    if (ingestList.length > 0) {
      jobSections.push(['ingest', '外部入库', ingestList.filter(isIngestActive).length, ingestList.length]);
    }
    const ingestStatusMeta = (status) => ({
      queued: { label: '排队中', cls: 'badge-accent' },
      running: { label: '执行中', cls: 'badge-accent' },
      retrying: { label: '重试中', cls: 'badge-warn' },
      waiting_scan: { label: '等待全量扫描', cls: 'badge-warn' },
      success: { label: '成功', cls: 'badge-success' },
      partial: { label: '部分完成', cls: 'badge-warn' },
      failed: { label: '失败', cls: 'badge-danger' },
      canceled: { label: '已取消', cls: '' },
    }[status] || { label: status || '-', cls: '' });
    const ingestActionLabel = (action) => ({
      refresh: '增量刷新',
      delete: '删除移除',
    }[action] || action || 'refresh');
    const requestedSection = new URLSearchParams(location.search).get('section');

    body.innerHTML = `
      <nav class="jobs-subnav" aria-label="后台任务分类">
        ${jobSections.map(([key, label, activeCount, total]) => `
          <button type="button" class="lib-pill${requestedSection === key ? ' active' : ''}" data-job-jump="${key}"
            ${requestedSection === key ? 'aria-current="location"' : ''}>
            ${label} <span class="badge${activeCount ? ' badge-accent' : ''}">${activeCount ? `运行中 ${activeCount}` : total}</span>
          </button>`).join('')}
      </nav>
      <div style="display:flex;justify-content:space-between;align-items:center;flex-wrap:wrap;gap:8px;margin-bottom:14px">
        <span style="font-size:13px;color:var(--text-secondary)">
          ${anyActive ? '⚡ 检测到运行中任务，正在自动同步进度…' : '当前无运行中任务（空闲时不会后台轮询刷屏）'}
        </span>
        <button type="button" class="btn btn-sm" id="jobs-refresh-btn">手动刷新</button>
      </div>

      <div class="card" id="job-sec-kobo" data-job-section="kobo">
        <h3>Kobo 书库转换</h3>
        ${koboQueue ? `<dl class="kobo-actions">
          <div><dt>正在转换</dt><dd>${esc(koboQueue.activeJob?.displayTitle || koboQueue.activeJob?.bookTitle || koboQueue.activeJob?.bookId || '空闲')}</dd></div>
          <div><dt>排队</dt><dd>${koboQueue.queuedCount}</dd></div>
          <div><dt>QPS</dt><dd>${koboQueue.qps}</dd></div>
        </dl>` : '<div class="empty-box">暂无 Kobo 转换任务。</div>'}
      </div>

      <div class="card" id="job-sec-pipelines" data-job-section="pipelines">
        <h3>自动化流水线记录</h3>
        ${pipelineList.length === 0 ? `<div class="empty-box">暂无流水线运行记录。</div>` : `
          <div class="table-wrap"><table class="data-table">
            <thead><tr><th>书库</th><th>触发</th><th>阶段</th><th>状态</th><th>摘要 / 错误</th><th>开始时间</th><th>操作</th></tr></thead>
            <tbody>
              ${pipelineList.map((p) => `
                <tr>
                  <td>${jobLibrary(p)}</td>
                  <td><span class="badge">${esc(p.triggerType === 'scheduled' ? '定时' : (p.triggerType === 'sweep' ? '扫库' : '手动'))}</span></td>
                  <td><span class="badge">${esc(pipelineStageLabel(p.stage))}</span></td>
                  <td><span class="badge ${p.status === 'success' ? 'badge-success' : p.status === 'failed' ? 'badge-danger' : 'badge-accent'}">${esc(p.status)}</span></td>
                  <td class="cell-wrap" style="font-size:12px">
                    ${p.summary ? `<div>${esc(p.summary)}</div>` : ''}
                    ${p.error ? `<div style="color:var(--danger)">${esc(p.error)}</div>` : ''}
                  </td>
                  <td>${fmtTime(p.startedAt || p.createdAt)}</td>
                  <td>${isActive(p) ? `<button type="button" class="btn btn-sm" data-cancel-pipeline="${esc(p.id)}">取消</button>` : ''}</td>
                </tr>`).join('')}
            </tbody>
          </table></div>`}
      </div>

      <div class="card" id="job-sec-scans" data-job-section="scans">
        <h3>书库扫描记录</h3>
        ${scanList.length === 0 ? `<div class="empty-box">暂无扫描记录。</div>` : `
          <div class="table-wrap"><table class="data-table">
            <thead><tr><th>书库</th><th>状态</th><th>统计</th><th>开始时间</th><th>错误信息</th><th>操作</th></tr></thead>
            <tbody>
              ${scanList.map((s) => `
                <tr>
                  <td>${jobLibrary(s)} ${s.triggerType === 'union_refresh' ? '<span class="badge badge-accent">合并刷新</span>' : ''}</td>
                  <td><span class="badge ${(s.status === 'completed' || s.status === 'success') ? 'badge-success' : s.status === 'failed' ? 'badge-danger' : 'badge-accent'}">${esc(s.status)}</span></td>
                  <td>${s.triggerType === 'union_refresh'
                    ? `合并系列 ${s.seriesSeen ?? 0} · 单册 ${s.booksSeen ?? 0}`
                    : `目录 ${s.directoriesSeen ?? s.directoriesScanned ?? 0} · 系列 ${s.seriesSeen ?? s.seriesFound ?? 0} · 单册 ${s.booksSeen ?? s.booksFound ?? 0}`}</td>
                  <td>${fmtTime(s.startedAt)}</td>
                  <td class="cell-wrap" style="color:var(--danger);font-size:12px">${esc(s.error || '')}</td>
                  <td>${isActive(s) ? `<button type="button" class="btn btn-sm" data-cancel-scan="${esc(s.id)}">取消</button>` : ''}</td>
                </tr>`).join('')}
            </tbody>
          </table></div>`}
      </div>

      <div class="card" id="job-sec-scrapes" data-job-section="scrapes">
        <h3>元数据刮削记录</h3>
        ${mergedScrapes.length === 0 ? `<div class="empty-box">暂无元数据刮削任务记录。</div>` : `
          <div class="table-wrap"><table class="data-table">
            <thead><tr><th>目标</th><th>模式 / 引擎</th><th>状态</th><th>进度</th><th>命中 / 未匹配 / 跳过</th><th>当前处理 / 开始时间</th><th>操作</th></tr></thead>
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
                    ? `<span class="badge badge-warn">多源 · 含在线补全</span>`
                    : `<span class="badge">多源 · 纯离线</span>`);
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
                    <td>${active && rid ? `<button type="button" class="btn btn-sm" ${cancelAttr}="${esc(rid)}">取消</button>` : ''}</td>
                  </tr>`;
              }).join('')}
            </tbody>
          </table></div>`}
      </div>

      <div class="card" id="job-sec-covers" data-job-section="covers">
        <h3>批量首卷封面任务</h3>
        ${coverList.length === 0
          ? (archiveCoverJobs.length ? '' : '<div class="empty-box">暂无批量封面任务记录。</div>') : `
          <div class="table-wrap"><table class="data-table">
            <thead><tr><th>书库</th><th>状态</th><th>进度</th><th>生成 / 跳过 / 失败</th><th>当前处理</th><th>操作</th></tr></thead>
            <tbody>
              ${coverList.map((c) => `
                <tr>
                  <td>${jobLibrary(c)}</td>
                  <td><span class="badge ${(c.status === 'completed' || c.status === 'success') ? 'badge-success' : c.status === 'failed' ? 'badge-danger' : 'badge-accent'}">${esc(c.status)}</span></td>
                  <td>${c.processedSeries || 0} / ${c.totalSeries || 0}</td>
                  <td>${c.generatedCount || 0} / ${c.skippedCount || 0} / ${c.failedCount || 0}</td>
                  <td class="cell-wrap" style="font-size:12px;color:var(--text-muted)">${esc(c.currentSeries || fmtTime(c.startedAt))}</td>
                  <td>${isActive(c) ? `<button type="button" class="btn btn-sm" data-cancel-cover="${esc(c.id)}">取消</button>` : ''}</td>
                </tr>`).join('')}
            </tbody>
          </table></div>`}
        ${archiveCoverJobs.length ? renderMaintJobRows(archiveCoverJobs) : ''}
      </div>

      <div class="card" id="job-sec-maint" data-job-section="maint">
        <h3>归档健康检查与维护</h3>
        ${archiveMaintJobs.length === 0 ? `<div class="empty-box">暂无维护任务记录。</div>` : renderMaintJobRows(archiveMaintJobs)}
      </div>

      ${ingestList.length > 0 ? `
      <div class="card" id="job-sec-ingest" data-job-section="ingest">
        <h3>外部入库日志（${ingestList.length}）</h3>
        <div class="table-wrap"><table class="data-table">
          <thead><tr><th>来源</th><th>目标书库</th><th>操作</th><th>状态</th><th>路径摘要</th><th>增量统计</th><th>错误摘要</th><th>时间</th></tr></thead>
          <tbody>
            ${ingestList.map((r) => {
              const stMeta = ingestStatusMeta(r.status);
              const statsParts = [
                `+系列 ${Number(r.seriesAdded || 0)}`,
                `+单册 ${Number(r.booksAdded || 0)}`,
              ];
              if (Number(r.booksRemoved || 0) > 0) statsParts.push(`-单册 ${Number(r.booksRemoved)}`);
              return `
                <tr>
                  <td><span class="badge">${esc(r.source || 'external')}</span></td>
                  <td>${jobLibrary(r)}</td>
                  <td><span class="badge">${esc(ingestActionLabel(r.action))}</span></td>
                  <td><span class="badge ${stMeta.cls}">${esc(stMeta.label)}</span></td>
                  <td class="cell-wrap" style="font-size:12px">${esc(r.pathsSummary || '—')}</td>
                  <td style="font-size:12px">
                    <div>${esc(statsParts.join(' · '))}</div>
                    ${r.scrapeTriggered ? '<span class="badge badge-accent" style="margin-top:3px">已触发离线刮削</span>' : ''}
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
        if (err && err.name !== 'AbortError' && !err.recovered) toast(err.message || '刷新失败', 'error');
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
          toast('已发送取消请求');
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
          toast('已发送取消请求');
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

    const curPollSeq = typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0);
    if (curPollSeq === pollSeq) {
      if (anyActive) {
        const pollJobsTick = async () => {
          const isStillActive = () => {
            const nowSeq = typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0);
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

  // --- Admin Cache & Settings Tab ---

  function normalizeUpdateVersion(raw) {
    return String(raw || '').trim().replace(/^[vV]/, '');
  }

  function isSelfUpdateBusyState(stName) {
    return ['backing_up', 'downloading', 'verifying', 'extracting', 'installing', 'restarting'].includes(String(stName || ''));
  }

  function selfUpdateLayoutLabel(layout) {
    switch (String(layout || '')) {
      case 'standalone': return '独立单文件';
      case 'symlink_current': return '软链接目录 (current → releases)';
      case 'docker': return 'Docker 容器';
      case 'android': return 'Android 客户端';
      case 'go_run': return '临时构建目录';
      case 'unsupported': return '自定义 / 不可自动替换布局';
      default: return layout ? String(layout) : '未检测';
    }
  }

  function requiredBackupBytesEstimate(dbSizeBytes) {
    const db = Math.max(0, Number(dbSizeBytes || 0));
    return db + Math.ceil(db / 5) + 64 * 1024 * 1024;
  }

  function reloadAfterSelfUpdate() {
    if (typeof location !== 'undefined' && typeof location.reload === 'function') {
      location.reload();
    }
  }

  function selfUpdateProgressHTML(upd, tracker) {
    const t = tracker || {};
    const stName = t.active && t.phase === 'restarting'
      ? 'restarting'
      : (t.active && t.phase === 'completed' ? 'completed' : String((upd && upd.selfUpdateState) || 'idle'));
    if (!stName || stName === 'idle') return '';

    if (stName === 'failed') {
      const errText = (upd && (upd.selfUpdateError || upd.selfUpdateMessage)) || '自升级失败';
      return `<div class="update-notice update-notice-danger" id="upd-self-progress-box">自升级失败：${esc(errText)}</div>`;
    }

    const stageLabels = {
      downloading: '下载安装包',
      verifying: 'SHA-256 校验',
      extracting: '解压与版本验证',
      backing_up: '备份数据库',
      installing: '替换程序文件',
      restarting: '平滑重启中',
      completed: '升级完成',
    };
    const badgeLabel = stageLabels[stName] || stName;
    let pct = 15;
    let detail = (upd && upd.selfUpdateMessage) || '';
    let sizeInfo = '';

    if (stName === 'downloading') {
      const done = Number(upd && upd.selfUpdateProgressBytes) || 0;
      const total = Number(upd && upd.selfUpdateTotalBytes) || 0;
      if (total > 0) {
        pct = Math.max(4, Math.min(100, Math.round((done * 100) / total)));
        sizeInfo = `${fmtBytes(done)} / ${fmtBytes(total)} (${pct}%)`;
      } else if (done > 0) {
        pct = 35;
        sizeInfo = fmtBytes(done);
      }
      if (!detail) detail = '正在下载更新包…';
    } else if (stName === 'verifying') {
      pct = 55;
    } else if (stName === 'extracting') {
      pct = 72;
    } else if (stName === 'backing_up') {
      pct = 84;
    } else if (stName === 'installing' || stName === 'restarting') {
      pct = 94;
      if (t.active && t.phase === 'restarting') {
        detail = `正在等待新版本 ${t.targetVersion || ''} 重新上线（期间短暂断连属正常现象）…`;
      }
    } else if (stName === 'completed') {
      pct = 100;
      detail = `已升级至 ${t.targetVersion || (upd && upd.currentVersion) || ''}，正在刷新页面…`;
    }

    return `
      <div class="update-progress-box" id="upd-self-progress-box">
        <div class="update-progress-head">
          <span><span class="badge badge-accent">${esc(badgeLabel)}</span> ${esc(detail)}</span>
          ${sizeInfo ? `<span style="color:var(--text-muted)">${esc(sizeInfo)}</span>` : ''}
        </div>
        <div class="progress-track"><span style="width:${pct}%"></span></div>
        ${upd && upd.selfUpdateBackupPath ? `<div style="font-size:12px;color:var(--text-muted)">数据库备份已保存：<code>${esc(upd.selfUpdateBackupPath)}</code></div>` : ''}
      </div>
    `;
  }

  function updateSelfUpdateProgressDOM(upd) {
    const slot = document.getElementById('upd-self-progress');
    if (slot) {
      slot.innerHTML = selfUpdateProgressHTML(upd, state.selfUpdateTracker);
    }
    const applyBtn = document.getElementById('upd-apply-btn');
    if (applyBtn) {
      const busy = Boolean((state.selfUpdateTracker && state.selfUpdateTracker.active) || isSelfUpdateBusyState(upd && upd.selfUpdateState));
      applyBtn.disabled = busy;
      applyBtn.textContent = busy ? '升级进行中…' : '一键下载并升级';
    }
  }

  function scheduleSelfUpdateTick(fn, ms, expectedSeq = null) {
    if (typeof schedulePoll === 'function') {
      schedulePoll(fn, ms, expectedSeq);
      return;
    }
    setTimeout(fn, ms);
  }

  function stopSelfUpdateTick(expectedSeq = null) {
    if (typeof stopPolling === 'function') {
      stopPolling(expectedSeq);
    }
  }

  function isSelfUpdatePollingCurrent(tracker) {
    if (!tracker || !tracker.active || state.selfUpdateTracker !== tracker) return false;
    const curSeq = typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0);
    if (typeof tracker.routeSeq === 'number' && tracker.routeSeq !== curSeq) return false;
    const curUid = (state.auth && state.auth.userId) || '';
    if (tracker.userId && curUid !== tracker.userId) return false;
    const onSettingsPage = typeof location !== 'undefined' &&
      (location.pathname === '/admin' || location.pathname === '/admin/') &&
      state.adminTab === 'settings';
    const progressEl = typeof document !== 'undefined' ? document.getElementById('upd-self-progress') : null;
    const modalSubmitEl = typeof document !== 'undefined' ? document.getElementById('upd-confirm-submit') : null;
    const hasActiveUI = Boolean(
      onSettingsPage ||
      (progressEl && progressEl.isConnected !== false) ||
      (modalSubmitEl && modalSubmitEl.isConnected !== false)
    );
    return hasActiveUI;
  }

  function enterSelfUpdateRestart(tracker) {
    tracker.phase = 'restarting';
    if (tracker.restartStartedAt == null) tracker.restartStartedAt = Date.now();
  }

  async function pollSelfUpdateProgress() {
    const tracker = state.selfUpdateTracker;
    if (!isSelfUpdatePollingCurrent(tracker)) {
      if (tracker && typeof tracker.routeSeq === 'number') {
        stopSelfUpdateTick(tracker.routeSeq);
      }
      return;
    }
    const boundSeq = typeof tracker.routeSeq === 'number'
      ? tracker.routeSeq
      : (typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0));
    const targetVer = tracker.targetVersion;

    if (tracker.phase === 'applying') {
      try {
        const st = await api('/admin/api/update/status');
        if (!isSelfUpdatePollingCurrent(tracker)) return;
        state.updateStatus = st;
        paintAdminUpdateBanner(st);
        if (st && st.selfUpdateState === 'failed') {
          tracker.active = false;
          stopSelfUpdateTick(boundSeq);
          updateSelfUpdateProgressDOM(st);
          toast(st.selfUpdateError || '自升级失败', 'error');
          return;
        }
        if (st && st.selfUpdateState === 'idle' && targetVer && normalizeUpdateVersion(st.currentVersion) === normalizeUpdateVersion(targetVer)) {
          tracker.phase = 'completed';
          tracker.active = false;
          stopSelfUpdateTick(boundSeq);
          updateSelfUpdateProgressDOM(st);
          toast(`已升级至 ${st.currentVersion}`);
          setTimeout(() => {
            const nowSeq = typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0);
            if (nowSeq === boundSeq) reloadAfterSelfUpdate();
          }, 700);
          return;
        }
        if (st && st.selfUpdateState === 'restarting') {
          enterSelfUpdateRestart(tracker);
          updateSelfUpdateProgressDOM(st);
          scheduleSelfUpdateTick(pollSelfUpdateProgress, 800, boundSeq);
          return;
        }
        if (st && st.selfUpdateState === 'idle') {
          tracker.active = false;
          stopSelfUpdateTick(boundSeq);
          updateSelfUpdateProgressDOM(st);
          return;
        }
        updateSelfUpdateProgressDOM(st);
        scheduleSelfUpdateTick(pollSelfUpdateProgress, 700, boundSeq);
      } catch (err) {
        if (!isSelfUpdatePollingCurrent(tracker)) return;
        if (err && (err.status === 401 || err.status === 403 || err.code === 'USER_CONTEXT_MISMATCH')) {
          tracker.active = false;
          stopSelfUpdateTick(boundSeq);
          return;
        }
        // Network drop or gateway 502/503/504 during shutdown is expected; silently wait for /health.
        enterSelfUpdateRestart(tracker);
        updateSelfUpdateProgressDOM(state.updateStatus);
        scheduleSelfUpdateTick(pollSelfUpdateProgress, 800, boundSeq);
      }
      return;
    }

    // Phase 2: restarting -> poll /health without raising red error toasts on temporary disconnects.
    if (Date.now() - tracker.restartStartedAt > 90000) {
      tracker.active = false;
      stopSelfUpdateTick(boundSeq);
      const slot = document.getElementById('upd-self-progress');
      if (slot) {
        slot.innerHTML = `<div class="update-notice update-notice-warn" id="upd-self-progress-box">等待服务重启超时，请手动刷新页面确认当前运行版本。</div>`;
      }
      return;
    }

    let healthy = false;
    try {
      const resp = await fetch('/health', { method: 'GET', cache: 'no-store' });
      if (resp && resp.ok) {
        const body = await resp.json().catch(() => null);
        if (body && body.status === 'ok') {
          healthy = true;
        }
      }
    } catch (_) {
      healthy = false;
    }

    if (!isSelfUpdatePollingCurrent(tracker)) return;
    if (healthy) {
      try {
        const st = await api('/admin/api/update/status');
        if (!isSelfUpdatePollingCurrent(tracker)) return;
        state.updateStatus = st;
        if (st && st.selfUpdateState === 'failed') {
          tracker.active = false;
          stopSelfUpdateTick(boundSeq);
          paintAdminUpdateBanner(st);
          updateSelfUpdateProgressDOM(st);
          toast(st.selfUpdateError || '自升级失败，已保留原版本运行', 'error');
          return;
        }
        if (st && targetVer && normalizeUpdateVersion(st.currentVersion) === normalizeUpdateVersion(targetVer)) {
          tracker.phase = 'completed';
          tracker.active = false;
          stopSelfUpdateTick(boundSeq);
          paintAdminUpdateBanner(st);
          updateSelfUpdateProgressDOM(st);
          toast(`已升级至 ${st.currentVersion}`);
          setTimeout(() => {
            const nowSeq = typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0);
            if (nowSeq === boundSeq) reloadAfterSelfUpdate();
          }, 700);
          return;
        }
        if (st && isSelfUpdateBusyState(st.selfUpdateState) && st.selfUpdateState !== 'restarting') {
          // A connection drop during preparation can recover before restart starts.
          tracker.phase = 'applying';
          tracker.restartStartedAt = null;
          paintAdminUpdateBanner(st);
        }
      } catch (_) {
        // Old process may still be tearing down or new process may still be initializing; keep polling quietly.
      }
    }
    if (!isSelfUpdatePollingCurrent(tracker)) return;
    updateSelfUpdateProgressDOM(state.updateStatus);
    scheduleSelfUpdateTick(pollSelfUpdateProgress, 800, boundSeq);
  }

  function startSelfUpdateTracking(targetVersion, initialStatus) {
    const seq = typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0);
    const tracker = {
      active: true,
      phase: 'applying',
      targetVersion: String(targetVersion || (initialStatus && initialStatus.selfUpdateTargetVersion) || ''),
      restartStartedAt: null,
      routeSeq: seq,
      userId: (state.auth && state.auth.userId) || '',
    };
    if (initialStatus && initialStatus.selfUpdateState === 'restarting') {
      enterSelfUpdateRestart(tracker);
    }
    state.selfUpdateTracker = tracker;
    updateSelfUpdateProgressDOM(initialStatus);
    scheduleSelfUpdateTick(pollSelfUpdateProgress, 600, seq);
  }

  function openSelfUpdateConfirmModal(upd, onStarted) {
    if (typeof openModal !== 'function') return;
    const notesRaw = String((upd && upd.releaseNotes) || '').trim();
    const notesSummary = notesRaw.length > 1200 ? (notesRaw.slice(0, 1200) + '\n…') : notesRaw;
    const dbBytes = Number((upd && upd.dbSizeBytes) || 0);
    const freeBytes = Number((upd && upd.backupFreeBytes) || 0);
    const spaceKnown = Boolean(upd && upd.backupSpaceKnown);
    const reqBytes = requiredBackupBytesEstimate(dbBytes);
    const lowSpace = spaceKnown && freeBytes < reqBytes;

    openModal({
      title: `一键下载并升级至 ${upd.latestVersion || ''}`,
      maxWidth: '580px',
      bodyHTML: `
        <div style="display:grid;gap:12px;font-size:13.5px">
          <div style="display:flex;flex-wrap:wrap;gap:8px;align-items:center">
            <span>当前版本：<code>${esc(upd.currentVersion || '-')}</code></span>
            <span>→</span>
            <span>目标版本：<span class="badge badge-accent">${esc(upd.latestVersion || '-')}</span></span>
          </div>
          <div style="display:flex;flex-wrap:wrap;gap:8px;align-items:center;font-size:12.5px;color:var(--text-secondary)">
            <span>运行平台：<code>${esc(upd.platform || '-')}</code></span>
            <span>部署布局：<span class="badge">${esc(selfUpdateLayoutLabel(upd.selfUpdateLayout))}</span></span>
          </div>
          ${notesSummary ? `
            <div>
              <div style="font-size:12.5px;color:var(--text-secondary);margin-bottom:4px">更新说明摘要</div>
              <pre class="diag-log-view" style="max-height:170px;margin-top:0">${esc(notesSummary)}</pre>
            </div>` : ''}
          <div style="padding:10px 12px;border-radius:var(--radius-sm);border:1px solid var(--border);background:var(--bg-input);display:grid;gap:6px">
            <label class="check-row" for="upd-backup-db-checkbox" style="font-weight:600;color:var(--text)">
              <input type="checkbox" id="upd-backup-db-checkbox">
              <span>升级前备份数据库</span>
            </label>
            <div id="upd-backup-space-hint" style="font-size:12px;color:var(--text-muted)">
              当前数据库（fake-komga-115.db）体积：${esc(fmtBytes(dbBytes))} · 备份盘可用空间：${spaceKnown ? esc(fmtBytes(freeBytes)) : '未知'}
            </div>
            ${lowSpace ? `<div class="update-notice update-notice-warn" id="upd-backup-space-warn" style="margin-bottom:0">备份盘剩余空间低于建议阈值（约 ${esc(fmtBytes(reqBytes))}），勾选备份将被拦截，建议先清理磁盘或取消勾选备份。</div>` : ''}
          </div>
          <div style="font-size:12px;color:var(--text-muted)">
            升级过程会先下载并严格校验 SHA256SUMS 与新版本可执行文件，校验全部通过后才会短暂重启服务（期间页面将自动重连并刷新）。
          </div>
        </div>
      `,
      footHTML: `
        <button type="button" class="btn btn-sm" id="upd-confirm-cancel">取消</button>
        <button type="button" class="btn btn-sm btn-primary" id="upd-confirm-submit">确认并开始升级</button>
      `,
      onMount: () => {
        const cancelBtn = document.getElementById('upd-confirm-cancel');
        if (cancelBtn) {
          cancelBtn.onclick = () => { if (typeof closeModal === 'function') closeModal(); };
        }
        const submitBtn = document.getElementById('upd-confirm-submit');
        if (submitBtn) {
          submitBtn.onclick = async () => {
            const backupDb = Boolean(document.getElementById('upd-backup-db-checkbox')?.checked);
            submitBtn.disabled = true;
            submitBtn.textContent = '启动升级中…';
            try {
              const nextSt = await api('/admin/api/update/apply', {
                method: 'POST',
                body: { version: upd.latestVersion || '', backupDb },
              });
              if (typeof closeModal === 'function') closeModal();
              state.updateStatus = nextSt;
              paintAdminUpdateBanner(nextSt);
              startSelfUpdateTracking(upd.latestVersion || (nextSt && nextSt.selfUpdateTargetVersion) || '', nextSt);
              toast('已开始下载并校验新版本');
              if (typeof onStarted === 'function') onStarted(nextSt);
            } catch (err) {
              toast(err.message, 'error');
              submitBtn.disabled = false;
              submitBtn.textContent = '确认并开始升级';
            }
          };
        }
      },
    });
  }

  async function renderAdminSettings(body) {
    const seq = typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0);
    const reqSeq = (state.adminSettingsReqSeq = (state.adminSettingsReqSeq || 0) + 1);
    const uid = state.auth?.userId;
    const isCurrent = () => (typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0)) === seq
      && reqSeq === state.adminSettingsReqSeq
      && body.isConnected !== false
      && state.auth?.userId === uid;
    const [cache, settings, diagData, updStatus, apwData] = await Promise.all([
      api('/admin/api/cache'),
      api('/admin/api/settings'),
      api('/admin/api/diagnostics?limit=80').catch(() => ({ status: {}, events: [] })),
      api('/admin/api/update/status').catch(() => null),
      api('/admin/api/archive-passwords').catch(() => ({ groups: [], totalPasswords: 0, totalBindings: 0 })),
    ]);
    if (!isCurrent()) return;
    if (updStatus) {
      state.updateStatus = updStatus;
      paintAdminUpdateBanner(updStatus);
    }
    const upd = updStatus || {};
    const apwGroups = (apwData && Array.isArray(apwData.groups)) ? apwData.groups : [];
    const apwTotalBindings = Number(apwData && apwData.totalBindings) || 0;
    const isAndroidUA = navigator.userAgent.includes('FK115Android/');
    const selfUpdateBusy = isSelfUpdateBusyState(upd.selfUpdateState) || Boolean(state.selfUpdateTracker && state.selfUpdateTracker.active);
    const canSelfUpdate = !isAndroidUA && Boolean(upd.selfUpdateSupported) && Boolean(upd.hasUpdate) && !upd.checksumsUnavailable;
    const entries = cache.entries || {};
    const pickCacheStat = (t) => (Array.isArray(entries) ? entries.find((e) => e && e.type === t) : entries[t]) || {};
    const rangeStat = pickCacheStat('range');
    const pageStat = pickCacheStat('page');
    const thumbStat = cache.seriesThumbnails || {};
    const bgmThumb = cache.bangumiCovers || {};
    const koboCache = cache.koboCache;
    const diagStatus = (diagData && diagData.status) || {};
    const diagEvents = (diagData && diagData.events) || [];
    const listenPortRaw = settings.listenPort || settings.listen_port || settings.port || '';
    let currentListenPort = Number.parseInt(listenPortRaw, 10) || 25600;
    const portManagedBy = String(settings.portManagedBy || '').trim().toLowerCase();
    const portEditable = settings.portEditable === true || settings.portEditable === 'true';
    const portManagedLabels = {
      cli: '命令行 --port',
      env: '环境变量 FK115_PORT',
      docker: 'Docker 容器',
      android: 'Android 客户端',
    };
    const portManagedNotice = (managedBy) => {
      if (managedBy === 'cli') return '当前监听端口由命令行参数 --port 指定，管理后台已锁定。如需修改，请调整启动参数后重启服务。';
      if (managedBy === 'env') return '当前监听端口由环境变量 FK115_PORT 指定，管理后台已锁定。如需修改，请更新环境变量配置后重启服务。';
      if (managedBy === 'docker') return '当前运行在 Docker 容器中，端口由容器映射托管（-p / FK115_PORT），管理后台已锁定。如需修改，请调整容器端口映射或环境变量后重建容器。';
      if (managedBy === 'android') return '当前运行在 Android 本机内置模式，管理后台已锁定。如需修改局域网服务端口，请前往「手机端设置」调整。';
      return '当前监听端口由运行环境托管，不支持在管理后台在线修改。';
    };
    const effectiveLocationPort = (loc) => {
      if (!loc) return 0;
      const raw = String(loc.port || '').trim();
      if (raw) {
        const parsed = Number.parseInt(raw, 10);
        if (Number.isFinite(parsed) && parsed > 0) return parsed;
      }
      const proto = String(loc.protocol || '').toLowerCase();
      if (proto === 'https:') return 443;
      if (proto === 'http:') return 80;
      return 0;
    };
    const buildPortTargetURL = (loc, nextPort, targetPath = '/admin?tab=settings') => {
      const proto = String((loc && loc.protocol) || 'http:');
      const host = String((loc && loc.hostname) || '127.0.0.1');
      const bracketed = host.includes(':') && !host.startsWith('[') ? `[${host}]` : host;
      return `${proto}//${bracketed}:${nextPort}${targetPath}`;
    };
    const formatDiagLines = (events) => {
      if (!events || events.length === 0) return '（暂无诊断事件记录）';
      return events.slice().reverse().map((ev) => {
        const ts = (ev.ts || '').replace('T', ' ').replace(/\.\d+Z$/, 'Z');
        const parts = [`[${ts}]`, (ev.level || 'info').toUpperCase(), `${ev.component || 'core'}/${ev.stage || '-'}`];
        if (ev.action) parts.push(ev.action);
        if (ev.code) parts.push(`code=${ev.code}`);
        if (ev.status) parts.push(`http=${ev.status}`);
        if (ev.durationMs) parts.push(`${ev.durationMs}ms`);
        if (ev.detail) parts.push(ev.detail);
        if (ev.meta && Object.keys(ev.meta).length) parts.push(JSON.stringify(ev.meta));
        return parts.join(' ');
      }).join('\n');
    };

    body.innerHTML = `
      <div class="card" id="admin-low-bandwidth-card">
        <h3>省流模式全服策略</h3>
        <p class="field-hint">最大宽度 1280px · JPEG 75% · 保留 /raw 原图出口</p>
        <form class="inline-action-bar" id="admin-low-bandwidth-form">
          <label class="field">
            <span class="visually-hidden">省流模式全服策略</span>
            <select id="low-bandwidth-policy" name="low_bandwidth_policy">
              <option value="off" ${!settings.low_bandwidth_policy || settings.low_bandwidth_policy === 'off' ? 'selected' : ''}>默认关闭（各账号可自行开启）</option>
              <option value="default_on" ${settings.low_bandwidth_policy === 'default_on' ? 'selected' : ''}>全服默认开启（各账号可自行关闭）</option>
              <option value="force_on" ${settings.low_bandwidth_policy === 'force_on' ? 'selected' : ''}>强制全服开启（锁定个人开关，适合窄带公网）</option>
            </select>
          </label>
          <button type="submit" class="btn btn-primary btn-sm">保存省流策略</button>
        </form>
      </div>

      <div class="card">
        <div class="section-head" style="flex-wrap:wrap;gap:10px">
          <div>
            <h3 style="margin:0 0 4px">软件版本与更新检测</h3>
            <div style="font-size:12.5px;color:var(--text-secondary)">
              默认每 24 小时后台静默检查一次 GitHub Releases（自动复用「元数据刮削」页配置的网络代理；未配置则直连）。单文件与标准软链接目录部署支持后台一键下载、SHA-256 校验与平滑重启自升级；Docker / 只读 / 开发构建提供明确提示与手动下载链接。
            </div>
          </div>
          <label class="check-row" style="font-weight:600;color:var(--text)">
            <input type="checkbox" id="upd-auto-check" ${upd.autoCheckEnabled !== false ? 'checked' : ''}>
            <span>每 24 小时自动检查更新</span>
          </label>
        </div>
        <div style="display:flex;flex-wrap:wrap;gap:10px;align-items:center;margin:10px 0;font-size:13px">
          <span>当前版本：<code>${esc(upd.currentVersion || '-')}</code></span>
          <span class="badge">${esc(upd.platform || '-')}</span>
          ${upd.selfUpdateLayout ? `<span class="badge" id="upd-layout-badge">${esc(selfUpdateLayoutLabel(upd.selfUpdateLayout))}</span>` : ''}
          ${upd.inDocker ? `<span class="badge badge-accent">Docker 容器</span>` : ''}
          ${isAndroidUA ? `<span class="badge badge-accent">Android 客户端</span>` : ''}
          ${upd.hasUpdate
            ? `<span class="badge badge-accent">发现新版本：${esc(upd.latestVersion)}</span>`
            : (upd.latestVersion ? `<span class="badge badge-success">已是最新版本 (${esc(upd.latestVersion)})</span>` : `<span class="badge">尚未检查</span>`)}
          ${upd.checkedAt ? `<span style="font-size:12px;color:var(--text-muted)">最近检查：${fmtTime(upd.checkedAt)}</span>` : ''}
        </div>
        ${upd.hasUpdate && upd.checksumsUnavailable ? `<div class="update-notice update-notice-warn" id="upd-checksums-unavailable-banner">已发现新版本 <strong>${esc(upd.latestVersion)}</strong>，但校验文件（SHA256SUMS）下载受阻，暂无法一键自升级。可在「元数据刮削」页配置代理后重试${upd.releaseUrl ? `，或<a href="${esc(upd.releaseUrl)}" target="_blank" rel="noopener noreferrer" style="color:var(--accent);font-weight:600">手动前往发布页下载 ↗</a>` : '，或手动前往发布页下载'}。</div>` : ''}
        ${upd.lastError && !(upd.hasUpdate && upd.checksumsUnavailable) ? `<div style="font-size:12.5px;color:var(--danger);margin-bottom:10px">最近检查失败：${esc(upd.lastError)}（若无法直连 GitHub，可在「元数据刮削」页配置网络代理；若刚在『元数据刮削』页填写了代理，请确认已点击『保存刮削设置』而不仅是『测试代理』）</div>` : ''}
        ${!isAndroidUA && !upd.selfUpdateSupported && upd.selfUpdateReason && !(upd.hasUpdate && upd.checksumsUnavailable) ? `<div class="update-notice" id="upd-self-update-reason">${esc(upd.selfUpdateReason)}</div>` : ''}
        ${upd.inDocker && upd.dockerCommand ? `
          <div style="display:flex;gap:8px;align-items:center;flex-wrap:wrap;margin-bottom:10px">
            <div class="code-box" style="flex:1 1 200px;min-width:0;max-width:100%">${esc(upd.dockerCommand)}</div>
            <button type="button" class="btn btn-sm btn-primary" id="upd-copy-docker">复制拉取命令</button>
          </div>` : ''}
        <div style="display:flex;flex-wrap:wrap;gap:8px;align-items:center">
          <button type="button" class="btn btn-sm${(canSelfUpdate || (isAndroidUA && upd.hasUpdate) || (!isAndroidUA && !upd.inDocker && upd.hasUpdate && upd.assetUrl)) ? '' : ' btn-primary'}" id="upd-check-now" ${upd.checking || selfUpdateBusy ? 'disabled' : ''}>${upd.checking ? '检查中…' : '立即检查更新'}</button>
          ${isAndroidUA && upd.hasUpdate ? `<a class="btn btn-sm btn-primary" href="/__android/settings">打开手机端下载并校验安装</a>` : ''}
          ${canSelfUpdate ? `<button type="button" class="btn btn-sm btn-primary" id="upd-apply-btn" ${selfUpdateBusy ? 'disabled' : ''}>${selfUpdateBusy ? '升级进行中…' : '一键下载并升级'}</button>` : ''}
          ${!isAndroidUA && !upd.inDocker && upd.hasUpdate && upd.assetUrl ? `<a class="btn btn-sm ${canSelfUpdate ? '' : 'btn-primary'}" href="${esc(upd.assetUrl)}" target="_blank" rel="noopener noreferrer">${canSelfUpdate ? '手动下载 ' : '下载 '}${esc(upd.assetName)}${upd.assetSize ? ` (${fmtBytes(upd.assetSize)})` : ''}</a>` : ''}
          ${upd.releaseUrl ? `<a class="btn btn-sm" href="${esc(upd.releaseUrl)}" target="_blank" rel="noopener noreferrer">查看 GitHub Release 页面</a>` : ''}
          ${upd.hasUpdate && !upd.dismissed ? `<button type="button" class="btn btn-sm" id="upd-dismiss-ver">忽略 ${esc(upd.latestVersion)}</button>` : ''}
          ${upd.hasUpdate && upd.dismissed ? `<button type="button" class="btn btn-sm" id="upd-undismiss-ver">恢复顶部提示</button>` : ''}
        </div>
        <div id="upd-self-progress">${selfUpdateProgressHTML(upd, state.selfUpdateTracker)}</div>
        ${upd.releaseNotes ? `<details style="margin-top:10px" ${upd.hasUpdate ? 'open' : ''}><summary style="cursor:pointer;font-size:12.5px;color:var(--text-secondary)">查看 ${esc(upd.latestVersion || '最新')} 更新日志</summary><pre class="diag-log-view" style="max-height:220px">${esc(upd.releaseNotes)}</pre></details>` : ''}
      </div>

      <div class="card">
        <div class="section-head">
          <h3>磁盘与数据库缓存统计</h3>
          <button type="button" class="btn btn-sm" data-clear-cache="all">清空全部缓存</button>
        </div>
        <div class="stat-grid">
          <div class="stat-box">
            <div class="k">Range 分块缓存（115 / WebDAV）</div>
            <div class="v" style="font-size:17px">${fmtMiB(rangeStat.bytes)} · ${rangeStat.files ?? rangeStat.count ?? 0} 块</div>
            <button type="button" class="btn btn-sm" style="margin-top:8px" data-clear-cache="range">清理 Range</button>
          </div>
          <div class="stat-box">
            <div class="k">解压页面缓存</div>
            <div class="v" style="font-size:17px">${fmtMiB(pageStat.bytes)} · ${pageStat.files ?? pageStat.count ?? 0} 页</div>
            <button type="button" class="btn btn-sm" style="margin-top:8px" data-clear-cache="page">清理页面缓存</button>
          </div>
          <div class="stat-box">
            <div class="k">归档目录索引 (ZIP/RAR)</div>
            <div class="v" style="font-size:17px">${Number(cache.archiveIndexes || 0).toLocaleString()} 本</div>
            <button type="button" class="btn btn-sm" style="margin-top:8px" data-clear-cache="archive">清理索引</button>
          </div>
          <div class="stat-box">
            <div class="k">首卷缩略图缓存</div>
            <div class="v" style="font-size:17px">${fmtMiB(thumbStat.bytes)} · ${thumbStat.files ?? thumbStat.count ?? 0} 张</div>
            <button type="button" class="btn btn-sm" style="margin-top:8px" data-clear-cache="thumbnail">清理首卷封面</button>
          </div>
          ${koboCache ? `<div class="stat-box">
            <div class="k">Kobo KePub 缓存</div>
            <div class="v">${fmtBytes(koboCache.sizeBytes)} / ${koboCache.maxBytes / 1024 ** 3} GiB · ${koboCache.count} 本</div>
            <button type="button" class="btn btn-sm" data-clear-cache="kobo">清理 Kobo 缓存</button>
          </div>` : ''}
          <div class="stat-box">
            <div class="k">Bangumi 懒加载封面缓存</div>
            <div class="v" style="font-size:17px">${fmtMiB(bgmThumb.bytes)} · ${bgmThumb.files ?? bgmThumb.count ?? 0} 张</div>
            <button type="button" class="btn btn-sm" style="margin-top:8px" data-clear-cache="bangumi">清理 Bgm 封面</button>
          </div>
        </div>
      </div>

      <form class="card kobo-form" id="kobo-settings">
        <h3>Kobo 转换与上传设置</h3>
        <div class="grid-2">
          <label class="field">Kobo 转换 QPS<input name="kobo_convert_qps" type="number" min="0.001" step="any" required value="${esc(settings.kobo_convert_qps)}"></label>
          <label class="field">KePub 缓存上限（GiB）<input name="kobo_cache_max_gib" type="number" min="1" required value="${esc(settings.kobo_cache_max_gib)}"></label>
          <label class="field">Kobo 服务基础地址<input name="kobo_base_url" type="url" placeholder="留空自动识别" value="${esc(settings.kobo_base_url)}"></label>
          <label class="field">单本 EPUB 上限（MiB）<input name="kobo_upload_max_book_mib" type="number" min="1" required value="${esc(settings.kobo_upload_max_book_mib)}"></label>
          <label class="field">每位用户的上传配额（GiB）<input name="kobo_upload_user_quota_gib" type="number" min="1" required value="${esc(settings.kobo_upload_user_quota_gib)}"></label>
          <label class="field">外部兼容主机（可选）<input name="kobo_compat_host" type="url" placeholder="留空使用本机自给自足桩，或填 https://kb.malpha.cc" value="${esc(settings.kobo_compat_host)}"></label>
        </div>
        <label class="check-row"><input name="kobo_offline_compat_enabled" type="checkbox" ${settings.kobo_offline_compat_enabled !== 'false' ? 'checked' : ''}> 启用 Kobo 离线兼容模式（默认开启，推荐）</label>
        <div><button type="submit" class="btn btn-primary">保存 Kobo 设置</button></div>
      </form>

      <div class="card" id="admin-listen-port-card">
        <div class="section-head" style="flex-wrap:wrap;gap:8px;margin-bottom:6px">
          <h3 style="margin:0">服务监听端口</h3>
          <span class="badge ${portEditable ? 'badge-success' : ''}" id="admin-port-mode-badge">${esc(portEditable ? '可在线热切换' : `由${portManagedLabels[portManagedBy] || '运行环境'}托管`)}</span>
        </div>
        <p class="field-hint" style="margin-top:0">${esc(portEditable
          ? '支持在线热切换 HTTP 监听端口（1024 ~ 65535），生效后无需重启进程；直连访问将自动跳转并重连，反向代理部署需同步更新上游转发端口。'
          : portManagedNotice(portManagedBy))}</p>
        <form class="inline-action-bar" id="admin-listen-port-form">
          <label class="field">
            <span class="visually-hidden">服务监听端口</span>
            <input type="number" id="admin-listen-port-input" name="port" min="1024" max="65535" step="1" required value="${esc(String(currentListenPort))}" ${portEditable ? '' : 'disabled'}>
          </label>
          <button type="submit" class="btn btn-primary btn-sm" id="admin-listen-port-submit" ${portEditable ? '' : 'disabled'}>应用新端口</button>
        </form>
        <div id="admin-listen-port-status" class="field-hint" style="margin-top:8px" hidden></div>
      </div>

      <form class="card" id="sys-settings-form">
        <h3>运行参数与缓存策略</h3>
        <div class="grid-2">
          <div class="field"><label>115 API 限速 (req/s)</label><input type="text" name="api_rate_per_second" value="${esc(settings.api_rate_per_second || '1')}"></div>
          <div class="field"><label>115 突发请求上限 (Burst)</label><input type="number" min="1" max="20" step="1" name="api_rate_burst" value="${esc(settings.api_rate_burst || '1')}"><div class="field-hint">默认 1 最稳妥；风控稳定时设 2~3 可加快点开漫画时的首图响应</div></div>
          <div class="field"><label>下载直链缓存秒数 (downurl_ttl_seconds)</label><input type="number" name="downurl_ttl_seconds" value="${esc(settings.downurl_ttl_seconds || '1200')}"></div>
          <div class="field"><label>Range 分块大小 (MiB)</label><input type="number" step="0.25" min="0.25" name="range_block_size_mib" value="${esc(bytesToMiBInput(settings.range_block_size, 1))}"></div>
          <div class="field"><label>Range 缓存上限 (MiB)</label><input type="number" step="1" min="0" name="range_cache_max_mib" value="${esc(bytesToMiBInput(settings.range_cache_max_bytes, 10240))}"></div>
          <div class="field"><label>页面缓存上限 (MiB)</label><input type="number" step="1" min="0" name="page_cache_max_mib" value="${esc(bytesToMiBInput(settings.page_cache_max_bytes, 5120))}"></div>
          <div class="field"><label>向后预读页数 (page_prefetch_count)</label><input type="number" name="page_prefetch_count" value="${esc(settings.page_prefetch_count || '2')}"></div>
          <div class="field"><label>单页最大允许体积 (MiB)</label><input type="number" step="1" min="1" name="max_page_size_mib" value="${esc(bytesToMiBInput(settings.max_page_size, 100))}"></div>
          <div class="field"><label>下一卷索引预热阈值（剩余页数 1-100）</label><input type="number" name="volume_index_prefetch_remaining_pages" value="${esc(settings.volume_index_prefetch_remaining_pages || '10')}"></div>
        </div>
        <div style="display:flex;flex-wrap:wrap;gap:18px;margin:10px 0 16px">
          <label class="check-row"><input type="checkbox" name="volume_index_prefetch_enabled" ${settings.volume_index_prefetch_enabled === 'true' ? 'checked' : ''}><span>启用下一卷目录索引自动预热</span></label>
        </div>
        <p style="margin:0 0 8px;font-size:12px;color:var(--text-muted)">请在「书库管理」的「定时任务」中配置定时扫库、元数据刮削与自动补封面。</p>
        <p style="margin:0 0 14px;font-size:12px;color:var(--text-muted)">NSFW 访问权限请在「<a href="/admin?tab=users" data-nav style="color:var(--accent)">用户管理</a>」授予，个人前台显示开关请在「<a href="/account" data-nav style="color:var(--accent)">账号设置</a>」调整。</p>
        <button type="submit" class="btn btn-primary">保存系统设置</button>
      </form>

      <div class="card">
        <div class="section-head" style="margin-bottom:8px">
          <h3 style="margin:0">已记住的压缩包密码（全服共享 · ${apwGroups.length} 组 · ${apwTotalBindings} 本）</h3>
          ${apwGroups.length > 0 ? `<button type="button" class="btn btn-sm" id="apw-clear-all">全部清空</button>` : ''}
        </div>
        <p style="font-size:12.5px;color:var(--text-secondary);margin-top:0">在网页阅读器打开加密 ZIP / RAR 并输入正确密码后会自动记住并绑定对应漫画，同文件夹其它文件也会自动尝试复用。删除或清空密码后将同步清理对应解密页缓存，下次打开会重新提示输入密码。</p>
        ${apwGroups.length === 0 ? `<div class="empty-box" style="padding:18px">暂未记住任何压缩包密码。</div>` : `
          <div style="display:grid;gap:12px">
            ${apwGroups.map((g, idx) => `
              <div style="border:1px solid var(--border);border-radius:10px;padding:12px 14px;background:var(--bg-soft, var(--bg))">
                <div style="display:flex;align-items:center;justify-content:space-between;gap:10px;flex-wrap:wrap;margin-bottom:8px">
                  <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">
                    <span class="badge">密码 #${idx + 1}</span>
                    <code data-apw-text="${esc(g.id)}" data-apw-shown="0" style="font-size:13px;padding:2px 8px;border-radius:6px;background:var(--bg-input)">••••••••</code>
                    <button type="button" class="btn btn-sm" data-apw-toggle="${esc(g.id)}">显示</button>
                    <span style="font-size:12px;color:var(--text-muted)">绑定 ${(g.bindings || []).length} 本 · 更新于 ${fmtTime(g.updatedAt)}</span>
                  </div>
                  <button type="button" class="btn btn-sm" data-apw-del-group="${esc(g.id)}">删除此密码</button>
                </div>
                ${(g.bindings || []).length === 0 ? `<div style="font-size:12px;color:var(--text-muted)">暂无可见绑定条目</div>` : `
                  <div class="table-wrap"><table class="data-table">
                    <thead><tr><th>作品</th><th>卷名</th><th>书库</th><th>绑定时间</th><th>操作</th></tr></thead>
                    <tbody>
                      ${(g.bindings || []).map((b) => `
                        <tr>
                          <td>${b.seriesId ? `<a href="/series/${encodeURIComponent(b.seriesId)}" data-nav style="color:var(--accent)">${esc(b.seriesTitle || b.seriesId)}</a>` : esc(b.seriesTitle || '—')}</td>
                          <td style="font-size:12.5px">${esc(b.bookName)}</td>
                          <td style="font-size:12px;color:var(--text-secondary)">${esc(b.libraryName || '—')}</td>
                          <td style="font-size:12px;color:var(--text-muted)">${fmtTime(b.updatedAt)}</td>
                          <td><button type="button" class="btn btn-sm" data-apw-del-binding="${esc(b.bookId)}">解绑</button></td>
                        </tr>`).join('')}
                    </tbody>
                  </table></div>`}
              </div>`).join('')}
          </div>`}
      </div>

      ${typeof renderAdminRetainedRecordsCardHTML === 'function' ? renderAdminRetainedRecordsCardHTML() : ''}

      ${typeof renderAdminFeedbackCardHTML === 'function' ? renderAdminFeedbackCardHTML({ loading: true }) : ''}

      <div class="card" id="admin-diagnostics-card">
        <div class="section-head" style="flex-wrap:wrap;gap:10px">
          <div>
            <h3 style="margin:0 0 4px">脱敏诊断日志与排障导出</h3>
            <div style="font-size:12.5px;color:var(--text-secondary)">
              仅按白名单记录启动、扫描、归档索引、单页读取、WebDAV/SAF 错误与耗时；自动脱敏凭据、Cookie、API Key、URL 与私人路径，本地限量轮转（上限约 2 MiB，不自动上传）。
            </div>
          </div>
          <label class="check-row" style="font-weight:600;color:var(--text)">
            <input type="checkbox" id="diag-verbose-toggle" ${diagStatus.verbose ? 'checked' : ''}>
            <span>详细排障模式</span>
          </label>
        </div>
        <div style="display:flex;flex-wrap:wrap;gap:10px;align-items:center;margin:10px 0 8px;font-size:12.5px;color:var(--text-muted)">
          <span class="badge ${diagStatus.verbose ? 'badge-accent' : ''}">${diagStatus.verbose ? '详细模式' : '精简模式（默认）'}</span>
          <span>已记录 ${Number(diagStatus.eventsCount || 0).toLocaleString()} 条 · 占用 ${fmtBytes(diagStatus.totalBytes || 0)}</span>
          ${diagStatus.hasAndroidLog ? `<span class="badge badge-success">含 Android 原生事件</span>` : ''}
          <button type="button" class="btn btn-sm" id="diag-refresh-btn">刷新预览</button>
          ${isAndroidUA
            ? `<a class="btn btn-sm btn-primary" href="/__android/settings">前往手机端设置导出 (.txt)</a>`
            : `<a class="btn btn-sm btn-primary" href="/admin/api/diagnostics/export" download>导出诊断报告 (.txt)</a>`}
          <button type="button" class="btn btn-sm" id="diag-clear-btn">清空日志</button>
        </div>
        <pre class="diag-log-view" id="diag-log-preview">${esc(formatDiagLines(diagEvents))}</pre>
      </div>
    `;

    const updApplyBtn = document.getElementById('upd-apply-btn');
    if (updApplyBtn && canSelfUpdate) {
      updApplyBtn.onclick = () => openSelfUpdateConfirmModal(upd);
    }
    if (upd.selfUpdateState === 'failed' && state.selfUpdateTracker) {
      state.selfUpdateTracker.active = false;
    }
    if (isSelfUpdateBusyState(upd.selfUpdateState) && !(state.selfUpdateTracker && state.selfUpdateTracker.active)) {
      startSelfUpdateTracking(upd.selfUpdateTargetVersion || upd.latestVersion || '', upd);
    } else if (state.selfUpdateTracker && state.selfUpdateTracker.active) {
      state.selfUpdateTracker.routeSeq = seq;
      state.selfUpdateTracker.userId = (state.auth && state.auth.userId) || '';
      updateSelfUpdateProgressDOM(upd);
      scheduleSelfUpdateTick(pollSelfUpdateProgress, 700, seq);
    }
    const updCheckBtn = document.getElementById('upd-check-now');
    const refreshSettings = () => (typeof runAdminSubRender === 'function'
      ? runAdminSubRender('settings', body, () => renderAdminSettings(body))
      : renderAdminSettings(body).catch((err) => {
        if (err && err.name !== 'AbortError' && !err.recovered) toast(err.message || '刷新失败', 'error');
      }));

    if (updCheckBtn) {
      updCheckBtn.onclick = async () => {
        updCheckBtn.disabled = true;
        updCheckBtn.textContent = '检查中…';
        try {
          const st = await api('/admin/api/update/check', { method: 'POST' });
          state.updateStatus = st;
          paintAdminUpdateBanner(st);
          if (st && st.hasUpdate && st.checksumsUnavailable) toast(`发现新版本 ${st.latestVersion}，但校验文件下载受阻`);
          else if (st && st.lastError) toast(`检查失败：${st.lastError}`, 'error');
          else if (st && st.hasUpdate) toast(`发现新版本 ${st.latestVersion}`);
          else toast('当前已是最新版本');
          void refreshSettings();
        } catch (err) {
          toast(err.message, 'error');
          updCheckBtn.disabled = false;
          updCheckBtn.textContent = '立即检查更新';
        }
      };
    }
    const updAutoToggle = document.getElementById('upd-auto-check');
    if (updAutoToggle) {
      updAutoToggle.onchange = async (e) => {
        const autoCheckEnabled = e.target.checked;
        try {
          state.updateStatus = await api('/admin/api/update/config', { method: 'PUT', body: { autoCheckEnabled } });
          toast(autoCheckEnabled ? '已开启每 24 小时自动检查更新' : '已关闭后台自动检查更新');
        } catch (err) {
          e.target.checked = !autoCheckEnabled;
          toast(err.message, 'error');
        }
      };
    }
    const updCopyDocker = document.getElementById('upd-copy-docker');
    if (updCopyDocker && upd.dockerCommand) {
      updCopyDocker.onclick = async () => {
        try {
          await navigator.clipboard.writeText(upd.dockerCommand);
          toast('已复制 Docker 拉取命令');
        } catch (_) {
          toast(upd.dockerCommand);
        }
      };
    }
    const updDismissBtn = document.getElementById('upd-dismiss-ver');
    if (updDismissBtn && upd.latestVersion) {
      updDismissBtn.onclick = async () => {
        try {
          state.updateStatus = await api('/admin/api/update/config', { method: 'PUT', body: { dismissVersion: upd.latestVersion } });
          paintAdminUpdateBanner(state.updateStatus);
          toast(`已忽略 ${upd.latestVersion} 的顶部提醒`);
          void refreshSettings();
        } catch (err) { toast(err.message, 'error'); }
      };
    }
    const updUndismissBtn = document.getElementById('upd-undismiss-ver');
    if (updUndismissBtn) {
      updUndismissBtn.onclick = async () => {
        try {
          state.updateStatus = await api('/admin/api/update/config', { method: 'PUT', body: { dismissVersion: '' } });
          paintAdminUpdateBanner(state.updateStatus);
          void refreshSettings();
        } catch (err) { toast(err.message, 'error'); }
      };
    }

    body.querySelectorAll('button[data-clear-cache]').forEach((btn) => {
      btn.onclick = async () => {
        const ct = btn.getAttribute('data-clear-cache');
        if (!(await confirmModal(`确认清理缓存 (${ct})？`, { title: '清理缓存', confirmText: '确认清理' }))) return;
        if (!btn.isConnected) return;
        try {
          await api(`/admin/api/cache/${encodeURIComponent(ct)}`, { method: 'DELETE' });
          bumpCoverVersion();
          toast('缓存清理完成');
          void refreshSettings();
        } catch (err) { toast(err.message, 'error'); }
      };
    });

    const bandwidthForm = body.querySelector('#admin-low-bandwidth-form');
    if (bandwidthForm) bandwidthForm.onsubmit = async (event) => {
      event.preventDefault();
      const select = bandwidthForm.elements.low_bandwidth_policy;
      const save = bandwidthForm.querySelector('button[type="submit"]');
      if (save.disabled) return;
      save.disabled = select.disabled = true;
      try {
        await api('/admin/api/settings', { method: 'PUT', body: { low_bandwidth_policy: select.value } });
        if (bandwidthForm.isConnected) toast('省流策略已保存');
      } catch (err) {
        if (bandwidthForm.isConnected) toast(err.message, 'error');
      } finally {
        save.disabled = select.disabled = false;
      }
    };
    if (!body.settingsInitialJumpDone) {
      body.settingsInitialJumpDone = true;
      if (new URLSearchParams(location.search).get('section') === 'low-bandwidth') {
        jumpToSection(body.querySelector('#admin-low-bandwidth-card'));
      }
    }

    const koboSettingsForm = body.querySelector('#kobo-settings');
    if (koboSettingsForm) koboSettingsForm.onsubmit = async (event) => {
      event.preventDefault();
      const form = event.currentTarget;
      const payload = Object.fromEntries(new FormData(form));
      payload.kobo_offline_compat_enabled = form.elements.kobo_offline_compat_enabled.checked;
      if (form.elements.kobo_compat_host) {
        payload.kobo_compat_host = String(form.elements.kobo_compat_host.value || '').trim();
      }
      try {
        await api('/admin/api/settings', { method: 'PUT', body: payload });
        toast('Kobo 设置已保存');
      } catch (err) {
        toast(err.message, 'error');
        return;
      }
      if (form.isConnected) await refreshSettings();
    };

    const listenPortForm = body.querySelector('#admin-listen-port-form');
    if (listenPortForm) listenPortForm.onsubmit = async (event) => {
      event.preventDefault();
      if (!portEditable) return;
      const portInput = listenPortForm.querySelector('#admin-listen-port-input') || (listenPortForm.elements && listenPortForm.elements.port);
      const portSubmit = listenPortForm.querySelector('#admin-listen-port-submit') || listenPortForm.querySelector('button[type="submit"]');
      const portStatus = body.querySelector('#admin-listen-port-status');
      if (!portInput || (portSubmit && portSubmit.disabled)) return;
      const rawText = String(portInput.value || '').trim();
      const nextPort = Number.parseInt(rawText, 10);
      if (!/^\d+$/.test(rawText) || !Number.isFinite(nextPort) || nextPort < 1024 || nextPort > 65535) {
        toast('监听端口必须在 1024 到 65535 之间', 'error');
        return;
      }
      portInput.disabled = true;
      if (portSubmit) portSubmit.disabled = true;
      const probeRouteSeq = typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0);
      const isProbeCurrent = () => {
        const nowSeq = typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0);
        return nowSeq === probeRouteSeq && listenPortForm.isConnected !== false;
      };
      let redirecting = false;
      try {
        const res = await api('/admin/api/system/port', { method: 'POST', body: { port: nextPort } });
        if (!isProbeCurrent()) return;
        const appliedPort = Number(res && res.port) || nextPort;
        const prevPort = Number(res && res.previousPort) || currentListenPort;
        currentListenPort = appliedPort;
        portInput.value = String(appliedPort);
        if (appliedPort === prevPort) {
          toast(`监听端口保持为 ${appliedPort}`);
          return;
        }
        const browserPort = effectiveLocationPort(typeof location !== 'undefined' ? location : null);
        if (browserPort === prevPort && typeof location !== 'undefined') {
          redirecting = true;
          const targetURL = buildPortTargetURL(location, appliedPort, '/admin?tab=settings');
          const healthURL = buildPortTargetURL(location, appliedPort, '/health');
          const msg = `端口已热切换至 ${appliedPort}，正在自动跳转并重连…`;
          if (portStatus) {
            portStatus.hidden = false;
            portStatus.textContent = msg;
          }
          toast(msg);
          let redirected = false;
          const deadline = Date.now() + 2500;
          const schedulePortProbe = (fn, ms) => {
            if (redirected || !isProbeCurrent()) return;
            if (typeof schedulePoll === 'function') {
              schedulePoll(fn, ms, probeRouteSeq);
              return;
            }
            setTimeout(() => {
              if (!redirected && isProbeCurrent()) fn();
            }, ms);
          };
          const stopPortProbe = () => {
            if (typeof stopPolling === 'function') {
              stopPolling(probeRouteSeq);
            }
          };
          const go = () => {
            if (redirected || !isProbeCurrent()) return;
            redirected = true;
            stopPortProbe();
            location.href = targetURL;
          };
          const probe = async () => {
            if (redirected || !isProbeCurrent()) {
              stopPortProbe();
              return;
            }
            if (typeof fetch !== 'function') {
              go();
              return;
            }
            let fetchTimer = null;
            const fetchOpts = { mode: 'no-cors', cache: 'no-store' };
            if (typeof AbortController === 'function') {
              const ctrl = new AbortController();
              fetchOpts.signal = ctrl.signal;
              fetchTimer = setTimeout(() => {
                try { ctrl.abort(); } catch (_) {}
              }, Math.max(200, deadline - Date.now()));
            }
            try {
              await Promise.resolve(fetch(healthURL, fetchOpts));
              go();
            } catch (_) {
              if (redirected || !isProbeCurrent()) {
                stopPortProbe();
                return;
              }
              if (Date.now() >= deadline) {
                go();
                return;
              }
              schedulePortProbe(probe, 400);
            } finally {
              if (fetchTimer) clearTimeout(fetchTimer);
            }
          };
          schedulePortProbe(probe, 600);
        } else {
          const proxyMsg = `服务已在 ${appliedPort} 监听生效，请同步更新反向代理上游转发端口。`;
          if (portStatus) {
            portStatus.hidden = false;
            portStatus.textContent = proxyMsg;
          }
          toast(proxyMsg);
        }
      } catch (err) {
        if (listenPortForm.isConnected !== false) toast(err.message, 'error');
      } finally {
        if (!redirecting) {
          portInput.disabled = !portEditable;
          if (portSubmit) portSubmit.disabled = !portEditable;
        }
      }
    };

    document.getElementById('sys-settings-form').onsubmit = async (e) => {
      e.preventDefault();
      const fd = new FormData(e.target);
      const payload = {};
      ['api_rate_per_second', 'api_rate_burst', 'downurl_ttl_seconds', 'page_prefetch_count', 'volume_index_prefetch_remaining_pages']
        .forEach((k) => { payload[k] = String(fd.get(k) || '').trim(); });
      const mibPairs = [
        ['range_block_size', 'range_block_size_mib', 'Range 分块大小'],
        ['range_cache_max_bytes', 'range_cache_max_mib', 'Range 缓存上限'],
        ['page_cache_max_bytes', 'page_cache_max_mib', '页面缓存上限'],
        ['max_page_size', 'max_page_size_mib', '单页最大允许体积'],
      ];
      for (const [byteKey, mibField, label] of mibPairs) {
        const converted = mibInputToBytes(fd.get(mibField));
        if (converted === null) {
          toast(`${label} 请输入有效的非负数字 (MiB)`, 'error');
          return;
        }
        payload[byteKey] = converted;
      }
      ['volume_index_prefetch_enabled']
        .forEach((k) => { payload[k] = e.target.elements[k].checked ? 'true' : 'false'; });
      try {
        await api('/admin/api/settings', { method: 'PUT', body: payload });
        state.taxonomies.loaded = false;
        toast('系统设置已保存');
        void refreshSettings();
      } catch (err) { toast(err.message, 'error'); }
    };

    const apwPwMap = new Map(apwGroups.map((g) => [g.id, g.password || '']));
    body.querySelectorAll('button[data-apw-toggle]').forEach((btn) => {
      btn.onclick = () => {
        const gid = btn.getAttribute('data-apw-toggle');
        const codeEl = body.querySelector(`code[data-apw-text="${CSS.escape(gid)}"]`);
        if (!codeEl) return;
        const shown = codeEl.getAttribute('data-apw-shown') === '1';
        if (shown) {
          codeEl.textContent = '••••••••';
          codeEl.setAttribute('data-apw-shown', '0');
          btn.textContent = '显示';
        } else {
          codeEl.textContent = apwPwMap.get(gid) || '';
          codeEl.setAttribute('data-apw-shown', '1');
          btn.textContent = '隐藏';
        }
      };
    });
    const apwClearBtn = document.getElementById('apw-clear-all');
    if (apwClearBtn) {
      apwClearBtn.onclick = async () => {
        if (!(await confirmModal('确认清空全部已记住的压缩包密码？对应加密卷缓存也将同步清理，下次打开需重新输入密码。', { title: '清空压缩包密码', confirmText: '确认清空' }))) return;
        if (!apwClearBtn.isConnected) return;
        try {
          await api('/admin/api/archive-passwords', { method: 'DELETE' });
          toast('已清空全部压缩包密码');
          void refreshSettings();
        } catch (err) { toast(err.message, 'error'); }
      };
    }
    body.querySelectorAll('button[data-apw-del-group]').forEach((btn) => {
      btn.onclick = async () => {
        if (!(await confirmModal('确认删除此条已记住的密码并解除名下全部漫画绑定？', { title: '删除压缩包密码', confirmText: '确认删除' }))) return;
        if (!btn.isConnected) return;
        try {
          await api(`/admin/api/archive-passwords/${encodeURIComponent(btn.getAttribute('data-apw-del-group'))}`, { method: 'DELETE' });
          toast('压缩包密码已删除');
          void refreshSettings();
        } catch (err) { toast(err.message, 'error'); }
      };
    });
    body.querySelectorAll('button[data-apw-del-binding]').forEach((btn) => {
      btn.onclick = async () => {
        try {
          await api(`/admin/api/archive-passwords/bindings/${encodeURIComponent(btn.getAttribute('data-apw-del-binding'))}`, { method: 'DELETE' });
          toast('已解除该卷密码绑定');
          void refreshSettings();
        } catch (err) { toast(err.message, 'error'); }
      };
    });

    const diagVerboseToggle = document.getElementById('diag-verbose-toggle');
    if (diagVerboseToggle) {
      diagVerboseToggle.onchange = async (e) => {
        const verbose = e.target.checked;
        try {
          await api('/admin/api/diagnostics/config', { method: 'PUT', body: { verbose } });
          toast(verbose ? '已开启详细诊断记录' : '已切换回精简诊断记录');
          void refreshSettings();
        } catch (err) {
          e.target.checked = !verbose;
          toast(err.message, 'error');
        }
      };
    }
    const diagRefreshBtn = document.getElementById('diag-refresh-btn');
    if (diagRefreshBtn) {
      diagRefreshBtn.onclick = () => refreshSettings();
    }
    const diagClearBtn = document.getElementById('diag-clear-btn');
    if (diagClearBtn) {
      diagClearBtn.onclick = async () => {
        if (!(await confirmModal('确认清空当前所有本地诊断日志？', { title: '清空诊断日志', confirmText: '确认清空' }))) return;
        if (!diagClearBtn.isConnected) return;
        try {
          await api('/admin/api/diagnostics', { method: 'DELETE' });
          toast('诊断日志已清空');
          void refreshSettings();
        } catch (err) { toast(err.message, 'error'); }
      };
    }

    if (typeof bindAdminRetainedRecordsCard === 'function') {
      bindAdminRetainedRecordsCard(body, isCurrent);
    }

    if (typeof bindAdminFeedbackCard === 'function') {
      bindAdminFeedbackCard(body, { loading: true }, isCurrent);
    }

    if (location.hash === '#diagnostics' || location.hash === '#feedback') {
      const targetId = location.hash === '#feedback' ? 'admin-feedback-card' : 'admin-diagnostics-card';
      history.replaceState(null, '', location.pathname + location.search);
      requestAnimationFrame(() => {
        const targetEl = document.getElementById(targetId)
          || document.getElementById('admin-feedback-card')
          || document.getElementById('admin-diagnostics-card');
        if (targetEl && typeof targetEl.scrollIntoView === 'function') {
          targetEl.scrollIntoView({ behavior: 'smooth', block: 'start' });
        }
      });
    }
  }

  // --- Admin Security & API Keys Tab ---
