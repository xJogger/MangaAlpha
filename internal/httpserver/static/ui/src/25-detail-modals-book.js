// INVARIANT(§3.7, §5.14, §6.1)

/** @param {MangaAlphaInternal} MA */
(function (MA) {
  'use strict';

  // <shard-imports>
  const { state } = MA;
  const {
    actionMenuItem, api, closeActionMenu, closeModal, confirmModal, esc, fmtBytes, fmtTime,
    focusIfDesktop, getModalSignal, isAdminUser, isPhysicalArchiveProvider, navigate,
    openModal, providerLabel, recoverUnauthorized, recoverUserContext, renderActionMenu, renderShell, schedulePoll, stopPolling,
    toast, xhrUploadFormData,
  } = MA.core;
  const {
    bindMaintCancelButtons, bumpCoverVersion, coverThumbURL, currentUserId,
    renderMaintJobRows, renderSeriesDetail,
  } = MA.shelf;
  /** @type {MAAdminNamespace['extBindPhysLibChecks']} */
  const extBindPhysLibChecks = (...args) => MA.admin.extBindPhysLibChecks(...args);
  /** @type {MAAdminNamespace['extReadPhysLibDraft']} */
  const extReadPhysLibDraft = (...args) => MA.admin.extReadPhysLibDraft(...args);
  /** @type {MAAdminNamespace['extRenderPhysLibChecks']} */
  const extRenderPhysLibChecks = (...args) => MA.admin.extRenderPhysLibChecks(...args);
  /** @type {MAShelfNamespace['loadBookReadListsBar']} */
  const loadBookReadListsBar = (...args) => MA.shelf.loadBookReadListsBar(...args);
  /** @type {MAShelfNamespace['openAddBookToReadListModal']} */
  const openAddBookToReadListModal = (...args) => MA.shelf.openAddBookToReadListModal(...args);
  /** @type {MAShelfNamespace['clearPendingProgressForBook']} */
  const clearPendingProgressForBook = (...args) => MA.shelf.clearPendingProgressForBook(...args);
  /** @type {MACoreNamespace['isAccessRevokedError']} */
  const isAccessRevokedError = (...args) => MA.core.isAccessRevokedError(...args);
  /** @type {MAShelfNamespace['mergePendingBookProgress']} */
  const mergePendingBookProgress = (...args) => MA.shelf.mergePendingBookProgress(...args);
  // </shard-imports>

  // --- Bangumi Match Modal ---

  function bgmSignedDelta(value) {
    const n = Number(value || 0);
    return `${n > 0 ? '+' : ''}${n.toFixed(2)}`;
  }

  function bgmScoreBreakdownHTML(candidate) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const b = candidate && candidate.breakdown;
    if (!b) return '';
    const parts = [
      b.exactTitle ? _t('标题 {val}（完全一致）', { val: Number(b.titleScore || 0).toFixed(2) }) : _t('标题 {val}', { val: Number(b.titleScore || 0).toFixed(2) }),
      _t('平台 {val}', { val: bgmSignedDelta(b.platformDelta) }),
      _t('系列 {val}', { val: bgmSignedDelta(b.seriesBonus) }),
      _t('版本 {val}', { val: bgmSignedDelta(b.editionDelta) }),
      _t('作者 {val}', { val: bgmSignedDelta(b.authorDelta) }),
    ];
    if (Number(b.scanlatorPenalty || 0) !== 0) parts.push(_t('扫图组 {val}', { val: bgmSignedDelta(b.scanlatorPenalty) }));
    if (Number(b.shortTitlePenalty || 0) !== 0) parts.push(_t('短标题 {val}', { val: bgmSignedDelta(b.shortTitlePenalty) }));
    parts.push(_t('人气 {val}', { val: bgmSignedDelta(b.popularityBonus) }));
    parts.push(_t('合计 {val}', { val: Number(b.final || 0).toFixed(2) }));
    return `<details style="margin-top:5px;font-size:12px;color:var(--text-muted)"><summary style="cursor:pointer">${esc(_t('评分明细'))}</summary><div style="margin-top:3px">${esc(parts.join(' · '))}</div></details>`;
  }

  function stripArchiveExt(raw) {
    const text = String(raw == null ? '' : raw).trim();
    if (!text) return '';
    if (/\.kepub\.epub$/i.test(text)) {
      const stem = text.slice(0, -11);
      return stem.trim() ? stem : text;
    }
    const m = text.match(/\.(cbz|cbr|cb7|cbt|zip|rar|7z|tar|pdf|epub|kepub|mobi|azw3)$/i);
    if (m) {
      const stem = text.slice(0, -m[0].length);
      return stem.trim() ? stem : text;
    }
    return text;
  }

  function openBangumiMatchModal(seriesID, detail) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const rawMeta = detail.rawMeta || {};
    const hasExtBind = Boolean(rawMeta.extSourceId && rawMeta.extEntryId);
    const initialSearchQuery = stripArchiveExt(detail.originalName);
    const defaultHint = _t('支持直接粘贴 Subject ID（如 24596）或 https://bgm.tv/subject/... 链接（部分受限条目需登录 bgm.tv 才能在网页端打开）。');
    const extDefaultHint = _t('支持输入作品关键词、外部条目 ID 或规范链接（将查询本地离线索引并自动应用关联标签词典）。');
    openModal({
      title: _t('元数据匹配 / 绑定 · {name}', { name: detail.originalName }),
      anchored: true,
      stable: true,
      subheadHTML: `
        <div style="display:flex;gap:8px;flex-wrap:wrap;align-items:center;margin-bottom:8px">
          <input type="text" id="bgm-search-q" value="${esc(initialSearchQuery)}" placeholder="${esc(_t('输入漫画标题关键词、Bangumi 条目 ID 或 bgm.tv 链接'))}" style="flex:1 1 200px;min-width:0;height:36px;padding:0 11px;border-radius:8px;border:1px solid var(--border-strong);background:var(--bg-input);color:var(--text)">
          <button type="button" class="btn btn-primary" id="bgm-search-btn">${esc(_t('搜索候选'))}</button>
          <button type="button" class="btn" id="bgm-auto-btn">${esc(_t('自动清洗匹配'))}</button>
          ${rawMeta.bgmSubjectId ? `<button type="button" class="btn" id="bgm-clear-btn">${esc(_t('解除绑定 (#{id})', { id: rawMeta.bgmSubjectId }))}</button>` : ''}
          ${hasExtBind ? `<button type="button" class="btn" id="extmeta-clear-btn">${esc(_t('解除扩展源绑定'))}</button>` : ''}
        </div>
        <div id="bgm-source-switcher-wrap" class="extmeta-source-switcher" style="display:none">
          <label for="bgm-source-select" style="font-size:12.5px;font-weight:600;color:var(--text-secondary);flex-shrink:0">${esc(_t('数据源：'))}</label>
          <select id="bgm-source-select">
            <option value="bangumi" selected>${esc(_t('Bangumi（内置在线 + 离线索引）'))}</option>
          </select>
        </div>
        <div id="bgm-parsed-hint" class="bgm-parsed-hint">${esc(defaultHint)}</div>
      `,
      bodyHTML: `
        <div id="bgm-candidates-box"><div class="boot-splash" style="min-height:140px"><div class="spinner"></div><p>${esc(_t('正在搜索候选条目…'))}</p></div></div>
      `,
      onMount: () => {
        const searchInput = document.getElementById('bgm-search-q');
        const box = document.getElementById('bgm-candidates-box');
        const hint = document.getElementById('bgm-parsed-hint');
        const sourceWrap = document.getElementById('bgm-source-switcher-wrap');
        const sourceSelect = document.getElementById('bgm-source-select');
        const openRouteSeq = (typeof state === 'object' && state ? state.routeSeq : 0);
        const seriesLibraryID = String((detail && ((detail.series && detail.series.libraryId) || (detail.library && detail.library.id) || detail.libraryId)) || '').trim();
        let searchID = 0;
        let mutating = false;
        let activeSource = 'bangumi';
        let userPickedSource = false;
        let userTriggeredSearch = false;
        let userEditedSearch = false;
        const autoBtn = document.getElementById('bgm-auto-btn');
        const clearBtn = document.getElementById('bgm-clear-btn');
        const clearExtBtn = document.getElementById('extmeta-clear-btn');
        const searchBtn = document.getElementById('bgm-search-btn');

        const setMutating = (busy) => {
          mutating = busy;
          if (autoBtn) autoBtn.disabled = busy;
          if (clearBtn) clearBtn.disabled = busy;
          if (clearExtBtn) clearExtBtn.disabled = busy;
          if (sourceSelect) sourceSelect.disabled = busy;
          box.querySelectorAll('button[data-bind-bgm],button[data-bind-ext-entry]').forEach((b) => { b.disabled = busy; });
        };

        const syncSourceUI = () => {
          const isBgm = activeSource === 'bangumi';
          if (autoBtn) autoBtn.style.display = isBgm ? '' : 'none';
          if (searchInput) {
            searchInput.placeholder = isBgm
              ? _t('输入漫画标题关键词、Bangumi 条目 ID 或 bgm.tv 链接')
              : _t('输入作品关键词、外部条目 ID 或规范链接');
          }
          if (hint) {
            hint.textContent = isBgm ? defaultHint : extDefaultHint;
            hint.title = hint.textContent;
          }
        };

        const normalizeChainIDs = (raw) => {
          if (!Array.isArray(raw)) return [];
          const seen = new Set();
          const out = [];
          raw.forEach((item) => {
            if (item && typeof item === 'object' && item.enabled === false) return;
            const id = typeof item === 'string' ? item.trim() : String((item && item.sourceId) || '').trim();
            if (id && !seen.has(id)) {
              seen.add(id);
              out.push(id);
            }
          });
          return out;
        };

        const populateExternalSources = (ov, applyDefault) => {
          const allSources = (ov && Array.isArray(ov.sources)) ? ov.sources : [];
          if (typeof state === 'object' && state) {
            const nameMap = Object.assign({}, state.extSourceNames || {});
            allSources.forEach((s) => { if (s && s.id && s.name) nameMap[s.id] = s.name; });
            state.extSourceNames = nameMap;
          }
          const readyOffline = allSources.filter((s) => s && s.kind === 'offline_sqlite' && s.ready);
          if (!sourceSelect || !sourceWrap) return;
          if (readyOffline.length === 0) {
            if (applyDefault) activeSource = 'bangumi';
            return;
          }
          const bgmOption = { id: 'bangumi', label: _t('Bangumi（内置在线 + 离线索引）') };
          const toExtOption = (s) => {
            const note = [s.schemaType || '', s.enabled === false ? _t('未启用') : ''].filter(Boolean).join(' · ');
            return { id: s.id, label: `${s.name}${note ? ` (${note})` : ''}`, enabled: s.enabled !== false };
          };
          const extOptions = readyOffline.map(toExtOption);
          const extByID = new Map(extOptions.map((item) => [item.id, item]));
          const rawChain = seriesLibraryID && ov && ov.libraryChains ? ov.libraryChains[seriesLibraryID] : null;
          const chainIDs = normalizeChainIDs(rawChain);

          const chainOptions = [];
          const inChain = new Set();
          chainIDs.forEach((id) => {
            if (id === 'bangumi') {
              if (!inChain.has('bangumi')) {
                inChain.add('bangumi');
                chainOptions.push(bgmOption);
              }
              return;
            }
            const extOpt = extByID.get(id);
            if (extOpt && extOpt.enabled && !inChain.has(extOpt.id)) {
              inChain.add(extOpt.id);
              chainOptions.push(extOpt);
            }
          });

          const allAvailable = [bgmOption].concat(extOptions);
          const otherOptions = chainOptions.length > 0
            ? allAvailable.filter((item) => !inChain.has(item.id))
            : extOptions;
          const primaryOptions = chainOptions.length > 0 ? chainOptions : [bgmOption];
          const defaultVal = primaryOptions[0].id;
          const prevVal = sourceSelect.value || activeSource || 'bangumi';
          const validIDs = new Set(allAvailable.map((item) => item.id));
          const selectedVal = applyDefault
            ? defaultVal
            : (validIDs.has(prevVal) ? prevVal : defaultVal);
          const renderOption = (item) => `<option value="${esc(item.id)}"${item.id === selectedVal ? ' selected' : ''}>${esc(item.label)}</option>`;

          if (chainOptions.length > 0) {
            sourceSelect.innerHTML =
              `<optgroup label="${esc(_t('当前书库顺延链'))}">${primaryOptions.map(renderOption).join('')}</optgroup>` +
              (otherOptions.length > 0 ? `<optgroup label="${esc(_t('其他可用源'))}">${otherOptions.map(renderOption).join('')}</optgroup>` : '');
          } else {
            sourceSelect.innerHTML =
              renderOption(bgmOption) +
              (otherOptions.length > 0 ? `<optgroup label="${esc(_t('其他可用源'))}">${otherOptions.map(renderOption).join('')}</optgroup>` : '');
          }
          sourceSelect.value = selectedVal;
          activeSource = selectedVal;
          sourceWrap.style.display = '';
        };

        const savedAmbiguousCandidates = Array.isArray(rawMeta.scrapeCandidates)
          ? rawMeta.scrapeCandidates.filter((c) => c && Number(c.subjectId || c.id || 0) > 0)
          : [];
        const mapSavedBangumiCandidate = (c) => ({
          id: Number(c.subjectId || c.id || 0),
          name: c.name || '',
          nameCn: c.nameCn || '',
          authors: Array.isArray(c.authors)
            ? c.authors.map((a) => (typeof a === 'string' ? { name: a } : (a && a.name ? { name: a.name } : null))).filter(Boolean)
            : [],
          platformLabel: c.platformLabel || _t('漫画'),
          totalVolumes: c.totalVolumes,
          rank: c.rank || 0,
          score: c.score,
          confidence: Number(c.confidence || 0),
          coverUrl: c.coverUrl || '',
          summary: c.reason || '',
        });
        const renderSavedAmbiguous = () => {
          const mapped = savedAmbiguousCandidates.map(mapSavedBangumiCandidate);
          const note = `<div class="empty-box" style="margin-bottom:10px;color:var(--text-secondary)">${esc(_t('以下为离线刮削发现的同名高优候选，可直接一键绑定，也可点击上方『搜索候选』手动检索：'))}</div>`;
          renderBangumiCandidates(mapped, note);
        };

        const renderBangumiCandidates = (cands, noteHTML = '') => {
          if (cands.length === 0) {
            box.innerHTML = noteHTML + `<div class="empty-box">${esc(_t('未找到匹配的 Bangumi 书籍条目，请尝试缩短关键词或直接输入 Bangumi Subject ID。'))}</div>`;
            return;
          }
          box.innerHTML = noteHTML + cands.map((c) => {
            const imgURL = `/admin/api/bangumi/subjects/${encodeURIComponent(c.id)}/cover${c.coverUrl ? `?u=${encodeURIComponent(c.coverUrl)}` : ''}`;
            const authorsTxt = (c.authors || []).map((a) => a.name).join(' / ');
            return `
                <div class="bgm-candidate">
                  <img loading="lazy" src="${esc(imgURL)}" alt="">
                  <div style="flex:1;min-width:0">
                    <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">
                      <strong style="font-size:15px">${esc(c.nameCn || c.name)}</strong>
                      <span class="badge badge-bgm">#${c.id} · ${esc(c.platformLabel || _t('漫画'))}</span>
                      ${c.nsfw ? `<span class="badge badge-danger">NSFW</span>` : ''}
                      ${c.score ? `<span class="badge">★ ${Number(c.score).toFixed(1)}</span>` : ''}
                      ${c.confidence ? `<span class="badge badge-accent">${esc(_t('匹配度 {pct}%', { pct: Math.round(c.confidence * 100) }))}</span>` : ''}
                    </div>
                    ${c.nameCn && c.name && c.name !== c.nameCn ? `<div style="font-size:12px;color:var(--text-muted)">${esc(_t('原名：{name}', { name: c.name }))}</div>` : ''}
                    <div style="font-size:12px;color:var(--text-secondary);margin-top:3px">
                      ${authorsTxt ? `${esc(_t('作者：{val}', { val: authorsTxt }))} · ` : ''}
                      ${c.publisher ? `${esc(_t('出版社：{val}', { val: c.publisher }))} · ` : ''}
                      ${c.releaseDate ? esc(_t('发售：{val}', { val: c.releaseDate })) : ''}
                    </div>
                    ${c.summary ? `<div style="font-size:12px;color:var(--text-muted);margin-top:5px;display:-webkit-box;-webkit-line-clamp:2;-webkit-box-orient:vertical;overflow:hidden">${esc(c.summary)}</div>` : ''}
                    ${bgmScoreBreakdownHTML(c)}
                  </div>
                  <div class="bgm-candidate-actions">
                    <button type="button" class="btn btn-primary btn-sm" data-bind-bgm="${c.id}">${esc(_t('选用此条目'))}</button>
                    <a href="https://bgm.tv/subject/${c.id}" target="_blank" rel="noopener noreferrer" class="btn btn-sm">${esc(_t('查看 ↗'))}</a>
                  </div>
                </div>`;
          }).join('');

          box.querySelectorAll('button[data-bind-bgm]').forEach((btn) => {
            btn.disabled = mutating;
            btn.onclick = async () => {
              if (mutating) return;
              const subjectId = Number(btn.getAttribute('data-bind-bgm'));
              setMutating(true);
              try {
                await api(`/admin/api/series/${encodeURIComponent(seriesID)}/bangumi/bind`, {
                  method: 'POST',
                  body: { subjectId },
                });
                bumpCoverVersion();
                state.taxonomies.loaded = false;
                toast(_t('已绑定 Bangumi #{id}', { id: subjectId }));
                if (box.isConnected && openRouteSeq === (typeof state === 'object' && state ? state.routeSeq : 0)) {
                  closeModal();
                  renderSeriesDetail(seriesID);
                }
              } catch (err) {
                toast(err.message, 'error');
                if (box.isConnected) setMutating(false);
              }
            };
          });
        };

        const renderExternalCandidates = (sourceId, cands) => {
          if (!cands || cands.length === 0) {
            box.innerHTML = `<div class="empty-box">${esc(_t('在该扩展数据源中未找到匹配条目，请尝试修改关键词或直接粘贴外部条目 ID / 规范链接。'))}</div>`;
            return;
          }
          box.innerHTML = cands.map((c) => {
            const cSrcID = c.sourceId || sourceId;
            const cEntryID = String(c.entryId || '');
            const mainTitle = c.displayTitle || c.title || c.titleAlt || cEntryID;
            const originalTitles = Array.from(new Set([c.title, c.titleAlt])).filter((value) => value && value !== mainTitle);
            const imgURL = `/admin/api/metadata/sources/${encodeURIComponent(cSrcID)}/entries/${encodeURIComponent(cEntryID)}/cover`;
            const authorsList = Array.isArray(c.authors)
              ? c.authors.map((a) => (typeof a === 'string' ? a : (a && a.name) || '')).filter(Boolean)
              : [];
            const tagsList = Array.isArray(c.tags) ? c.tags.filter(Boolean) : [];
            const rawScore = Number(c.score || 0);
            const scoreBadge = rawScore > 0
              ? (rawScore <= 1 ? _t('匹配度 {pct}%', { pct: Math.round(rawScore * 100) }) : _t('匹配度 {val}', { val: rawScore.toFixed(2) }))
              : '';
            return `
              <div class="bgm-candidate">
                <img loading="lazy" src="${esc(imgURL)}" alt="" onerror="this.style.visibility='hidden'">
                <div style="flex:1;min-width:0">
                  <div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap">
                    <strong style="font-size:15px;overflow-wrap:anywhere">${esc(mainTitle)}</strong>
                    <span class="badge badge-accent">#${esc(cEntryID)}</span>
                    ${c.category ? `<span class="badge">${esc(c.category)}</span>` : ''}
                    ${c.isNsfw ? `<span class="badge badge-danger">NSFW</span>` : ''}
                    ${Number(c.rating || 0) > 0 ? `<span class="badge">★ ${Number(c.rating).toFixed(1)}</span>` : ''}
                    ${scoreBadge ? `<span class="badge badge-success">${esc(scoreBadge)}</span>` : ''}
                    ${c.matchReason ? `<span class="badge">${esc(c.matchReason)}</span>` : ''}
                  </div>
                  ${originalTitles.map((value) => `<div style="font-size:12px;color:var(--text-muted);margin-top:2px;overflow-wrap:anywhere">${esc(_t('原文：{val}', { val: value }))}</div>`).join('')}
                  ${authorsList.length > 0 ? `<div style="font-size:12px;color:var(--text-secondary);margin-top:3px">${esc(_t('作者：{val}', { val: authorsList.join(' / ') }))}</div>` : ''}
                  ${tagsList.length > 0 ? `
                    <div class="extmeta-cand-tags">
                      ${tagsList.slice(0, 14).map((t) => `<span class="extmeta-cand-tag" title="${esc(t)}">${esc(t)}</span>`).join('')}
                      ${tagsList.length > 14 ? `<span class="extmeta-cand-tag">+${tagsList.length - 14}</span>` : ''}
                    </div>` : ''}
                  ${c.summary ? `<div style="font-size:12px;color:var(--text-muted);margin-top:5px;display:-webkit-box;-webkit-line-clamp:2;-webkit-box-orient:vertical;overflow:hidden">${esc(c.summary)}</div>` : ''}
                </div>
                <div class="bgm-candidate-actions">
                  <button type="button" class="btn btn-primary btn-sm" data-bind-ext-src="${esc(cSrcID)}" data-bind-ext-entry="${esc(cEntryID)}">${esc(_t('绑定此条目'))}</button>
                </div>
              </div>`;
          }).join('');

          box.querySelectorAll('button[data-bind-ext-entry]').forEach((btn) => {
            btn.disabled = mutating;
            btn.onclick = async () => {
              if (mutating) return;
              const srcID = btn.getAttribute('data-bind-ext-src') || sourceId;
              const entryID = btn.getAttribute('data-bind-ext-entry') || '';
              if (!srcID || !entryID) return;
              setMutating(true);
              try {
                await api(`/admin/api/series/${encodeURIComponent(seriesID)}/metadata/bind`, {
                  method: 'POST',
                  body: { sourceId: srcID, entryId: entryID },
                });
                bumpCoverVersion();
                state.taxonomies.loaded = false;
                toast(_t('已绑定扩展条目 #{id}', { id: entryID }));
                if (box.isConnected && openRouteSeq === (typeof state === 'object' && state ? state.routeSeq : 0)) {
                  closeModal();
                  renderSeriesDetail(seriesID);
                }
              } catch (err) {
                toast(err.message, 'error');
                if (box.isConnected) setMutating(false);
              }
            };
          });
        };

        const doSearch = async (qVal) => {
          const id = ++searchID;
          const targetSource = activeSource;
          box.innerHTML = `<div class="boot-splash" style="min-height:140px"><div class="spinner"></div><p>${esc(targetSource === 'bangumi' ? _t('正在搜索 Bangumi…') : _t('正在检索扩展数据源…'))}</p></div>`;
          try {
            if (targetSource === 'bangumi') {
              const res = await api(`/admin/api/series/${encodeURIComponent(seriesID)}/bangumi/candidates?q=${encodeURIComponent(qVal)}`);
              if (id !== searchID || !box.isConnected) return;
              const parsed = res.parsed || {};
              const parsedParts = [];
              if (parsed.candidates && parsed.candidates.length > 0) {
                parsedParts.push(_t('清洗候选词：{val}', { val: parsed.candidates.join(' / ') }));
                if (parsed.authors && parsed.authors.length) parsedParts.push(_t('识别作者：{val}', { val: parsed.authors.join(_t('、')) }));
                if (parsed.publisher) parsedParts.push(_t('版本/出版社：{val}', { val: parsed.publisher }));
              }
              hint.textContent = parsedParts.length > 0 ? parsedParts.join(' · ') : defaultHint;
              hint.title = hint.textContent;
              renderBangumiCandidates(res.candidates || []);
              return;
            }
            const res = await api(`/admin/api/series/${encodeURIComponent(seriesID)}/metadata/candidates?sourceId=${encodeURIComponent(targetSource)}&q=${encodeURIComponent(qVal)}`);
            if (id !== searchID || !box.isConnected) return;
            hint.textContent = extDefaultHint;
            hint.title = extDefaultHint;
            renderExternalCandidates(res.sourceId || targetSource, res.candidates || []);
          } catch (err) {
            if (id !== searchID || !box.isConnected) return;
            box.innerHTML = `<div class="empty-box" style="color:var(--danger)">${esc(err.message)}</div>`;
          }
        };

        const runInitialSearch = () => {
          syncSourceUI();
          const isBgm = activeSource === 'bangumi';
          if (isBgm && savedAmbiguousCandidates.length > 0) {
            renderSavedAmbiguous();
            return Promise.resolve();
          }
          return doSearch(isBgm ? '' : searchInput.value.trim());
        };

        if (sourceSelect) {
          sourceSelect.onchange = () => {
            userPickedSource = true;
            userTriggeredSearch = true;
            activeSource = sourceSelect.value || 'bangumi';
            return runInitialSearch();
          };
        }

        if (searchBtn) {
          searchBtn.onclick = () => {
            userTriggeredSearch = true;
            return doSearch(searchInput.value.trim());
          };
        }
        if (searchInput && typeof searchInput.addEventListener === 'function') {
          searchInput.addEventListener('input', () => {
            userEditedSearch = true;
          });
          searchInput.addEventListener('keydown', (e) => {
            if (e.key !== 'Enter' || e.isComposing || e.keyCode === 229) return;
            e.preventDefault();
            userTriggeredSearch = true;
            doSearch(searchInput.value.trim());
          });
        }
        if (autoBtn) {
          autoBtn.onclick = async () => {
            if (mutating || activeSource !== 'bangumi') return;
            userTriggeredSearch = true;
            const id = ++searchID;
            setMutating(true);
            try {
              const res = await api(`/admin/api/series/${encodeURIComponent(seriesID)}/bangumi/auto`, { method: 'POST', body: {} });
              if (res.matched) {
                bumpCoverVersion();
                state.taxonomies.loaded = false;
                toast(_t('自动匹配成功！'));
                if (box.isConnected && openRouteSeq === (typeof state === 'object' && state ? state.routeSeq : 0)) {
                  closeModal();
                  renderSeriesDetail(seriesID);
                }
                return;
              }
              if (id !== searchID || !box.isConnected) return;
              const cands = res.candidates || [];
              const threshold = Number(res.threshold || 0.72);
              if (cands.length > 0) {
                const isAmbiguous = Boolean(res.metadata && res.metadata.scrapeStatus === 'ambiguous');
                const best = Math.round(Number(cands[0].confidence || 0) * 100);
                const note = isAmbiguous
                  ? `<div class="empty-box" style="margin-bottom:10px;color:var(--text-secondary)">${esc(_t('自动匹配发现同名候选，已暂停自动绑定以防误绑。下面是评分最高的 {n} 个候选，请手动选用：', { n: cands.length }))}</div>`
                  : `<div class="empty-box" style="margin-bottom:10px;color:var(--text-secondary)">${esc(_t('自动匹配未通过：最高 {best}% 低于阈值 {threshold}%。下面是评分最高的 {n} 个候选，展开“评分明细”可以看到每一项加减分。', { best, threshold: Math.round(threshold * 100), n: cands.length }))}</div>`;
                renderBangumiCandidates(cands, note);
                toast(isAmbiguous ? _t('发现同名候选，请在弹窗中手动确认') : _t('自动匹配置信度不足，已列出评分最高的候选'), 'error');
              } else {
                box.innerHTML = `<div class="empty-box" style="color:var(--danger)">${esc(_t('自动匹配没有找到任何候选：可能是标题清洗后为空，或 Bangumi 本地索引与在线搜索都没有命中。'))}</div>`;
                toast(_t('自动匹配没有找到候选'), 'error');
              }
            } catch (err) {
              if (id === searchID) toast(err.message, 'error');
            } finally {
              if (box.isConnected) setMutating(false);
            }
          };
        }
        if (clearBtn) {
          clearBtn.onclick = async () => {
            if (mutating) return;
            const confirmed = await confirmModal(_t('确认解除 Bangumi 绑定并恢复原始目录标题与首卷封面？'), {
              title: _t('解除 Bangumi 绑定'),
              confirmText: _t('确认解除'),
            });
            if (!confirmed || mutating || !box.isConnected || openRouteSeq !== (typeof state === 'object' && state ? state.routeSeq : 0)) return;
            setMutating(true);
            try {
              await api(`/admin/api/series/${encodeURIComponent(seriesID)}/bangumi/bind`, { method: 'DELETE' });
              bumpCoverVersion();
              toast(_t('已解除 Bangumi 绑定'));
              if (box.isConnected && openRouteSeq === (typeof state === 'object' && state ? state.routeSeq : 0)) {
                closeModal();
                renderSeriesDetail(seriesID);
              }
            } catch (err) {
              toast(err.message, 'error');
              if (box.isConnected) setMutating(false);
            }
          };
        }
        if (clearExtBtn) {
          clearExtBtn.onclick = async () => {
            if (mutating) return;
            const confirmed = await confirmModal(_t('确认解除当前作品的扩展数据源绑定？'), {
              title: _t('解除扩展源绑定'),
              confirmText: _t('确认解除'),
            });
            if (!confirmed || mutating || !box.isConnected || openRouteSeq !== (typeof state === 'object' && state ? state.routeSeq : 0)) return;
            setMutating(true);
            try {
              await api(`/admin/api/series/${encodeURIComponent(seriesID)}/metadata/bind`, { method: 'DELETE' });
              bumpCoverVersion();
              state.taxonomies.loaded = false;
              toast(_t('已解除扩展源绑定'));
              if (box.isConnected && openRouteSeq === (typeof state === 'object' && state ? state.routeSeq : 0)) {
                closeModal();
                renderSeriesDetail(seriesID);
              }
            } catch (err) {
              toast(err.message, 'error');
              if (box.isConnected) setMutating(false);
            }
          };
        }

        const hasSavedAmbiguous = savedAmbiguousCandidates.length > 0;
        if (detail && detail.metadataOverview) {
          populateExternalSources(detail.metadataOverview, !hasSavedAmbiguous);
          runInitialSearch();
        } else if (detail && Array.isArray(detail.metadataSources)) {
          populateExternalSources({
            sources: detail.metadataSources,
            libraryChains: detail.libraryChains || null,
          }, !hasSavedAmbiguous);
          runInitialSearch();
        } else {
          if (hasSavedAmbiguous) {
            syncSourceUI();
            renderSavedAmbiguous();
          }
          api('/admin/api/metadata/overview')
            .catch(() => ({}))
            .then((ov) => {
              if (!box.isConnected || openRouteSeq !== (typeof state === 'object' && state ? state.routeSeq : 0)) return;
              // Preserve in-progress search box edits when async overview metadata resolves.
              populateExternalSources(ov, !userPickedSource && !userTriggeredSearch && !userEditedSearch && !hasSavedAmbiguous);
              if (!hasSavedAmbiguous && !userTriggeredSearch && !userEditedSearch && !mutating) {
                runInitialSearch();
              } else if (userEditedSearch && !hasSavedAmbiguous && !userTriggeredSearch && !mutating && searchID === 0) {
                syncSourceUI();
                box.innerHTML = `<div class="empty-box">${esc(_t('已修改关键词，请按回车或点击「搜索候选」开始检索。'))}</div>`;
              }
            });
        }
      },
    });
  }

  // --- Metadata Edit Modal ---

  function openMetadataEditModal(seriesID, detail) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const isOneShot = Boolean(detail && (detail.effectiveOneShot ?? detail.series?.oneshot))
      && Array.isArray(detail.books) && detail.books.length === 1;
    if (isOneShot) {
      return openOneShotMetadataEditModal(seriesID, detail);
    }
    const m = detail.rawMeta || {};
    const genresStr = (m.genres || []).join(', ');
    const tagsStr = (m.tags || []).join(', ');
    const lockLbl = esc(_t('锁定'));
    openModal({
      title: _t('编辑系列元数据（手动保存后自动锁定对应字段）'),
      bodyHTML: `
        <div class="grid-2">
          <div class="field">
            <div class="field-label-row"><label for="em-title">${esc(_t('显示标题'))}</label><label class="check-row"><input type="checkbox" id="em-title-lock" ${m.titleLock ? 'checked' : ''}>${lockLbl}</label></div>
            <input type="text" id="em-title" value="${esc(m.title || detail.originalName)}">
          </div>
          <div class="field">
            <div class="field-label-row"><label for="em-sort">${esc(_t('排序标题'))}</label><label class="check-row"><input type="checkbox" id="em-sort-lock" ${m.titleSortLock ? 'checked' : ''}>${lockLbl}</label></div>
            <input type="text" id="em-sort" value="${esc(m.titleSort || m.title || detail.originalName)}">
          </div>
          <div class="field">
            <div class="field-label-row"><label for="em-status">${esc(_t('连载状态'))}</label><label class="check-row"><input type="checkbox" id="em-status-lock" ${m.statusLock ? 'checked' : ''}>${lockLbl}</label></div>
            <select id="em-status">
              <option value="ONGOING" ${m.status === 'ONGOING' ? 'selected' : ''}>${esc(_t('ONGOING（连载中）'))}</option>
              <option value="ENDED" ${m.status === 'ENDED' ? 'selected' : ''}>${esc(_t('ENDED（已完结）'))}</option>
              <option value="HIATUS" ${m.status === 'HIATUS' ? 'selected' : ''}>${esc(_t('HIATUS（休刊）'))}</option>
              <option value="ABANDONED" ${m.status === 'ABANDONED' ? 'selected' : ''}>${esc(_t('ABANDONED（中止）'))}</option>
            </select>
          </div>
          <div class="field">
            <div class="field-label-row"><label for="em-dir">${esc(_t('阅读方向'))}</label><label class="check-row"><input type="checkbox" id="em-dir-lock" ${m.readingDirectionLock ? 'checked' : ''}>${lockLbl}</label></div>
            <select id="em-dir">
              <option value="">${esc(_t('未指定（沿用阅读器默认）'))}</option>
              <option value="RIGHT_TO_LEFT" ${m.readingDirection === 'RIGHT_TO_LEFT' ? 'selected' : ''}>${esc(_t('右翻日漫 (RIGHT_TO_LEFT)'))}</option>
              <option value="LEFT_TO_RIGHT" ${m.readingDirection === 'LEFT_TO_RIGHT' ? 'selected' : ''}>${esc(_t('左翻国漫/美漫 (LEFT_TO_RIGHT)'))}</option>
              <option value="WEBTOON" ${m.readingDirection === 'WEBTOON' ? 'selected' : ''}>${esc(_t('条漫 (WEBTOON)'))}</option>
              <option value="VERTICAL" ${m.readingDirection === 'VERTICAL' ? 'selected' : ''}>${esc(_t('纵向分页 (VERTICAL)'))}</option>
            </select>
          </div>
          <div class="field">
            <div class="field-label-row"><label for="em-pub">${esc(_t('出版社'))}</label><label class="check-row"><input type="checkbox" id="em-pub-lock" ${m.publisherLock ? 'checked' : ''}>${lockLbl}</label></div>
            <input type="text" id="em-pub" value="${esc(m.publisher || '')}">
          </div>
          <div class="field">
            <div class="field-label-row"><label for="em-date">${esc(_t('发售日期'))}</label><label class="check-row"><input type="checkbox" id="em-date-lock" ${m.releaseDateLock ? 'checked' : ''}>${lockLbl}</label></div>
            <input type="text" id="em-date" placeholder="YYYY-MM-DD" value="${esc(m.releaseDate || '')}">
          </div>
          <div class="field">
            <div class="field-label-row"><label for="em-nsfw">${esc(_t('NSFW 分级标记'))}</label><label class="check-row"><input type="checkbox" id="em-nsfw-lock" ${m.nsfwLock ? 'checked' : ''}>${lockLbl}</label></div>
            <select id="em-nsfw">
              <option value="false" ${!m.isNsfw ? 'selected' : ''}>${esc(_t('普通作品（非 NSFW）'))}</option>
              <option value="true" ${m.isNsfw ? 'selected' : ''}>${esc(_t('NSFW（受后台显示开关控制）'))}</option>
            </select>
          </div>
        </div>
        <div class="field">
          <div class="field-label-row"><label for="em-genres">${esc(_t('分类 Genres（英文逗号分隔）'))}</label><label class="check-row"><input type="checkbox" id="em-genres-lock" ${m.genresLock ? 'checked' : ''}>${lockLbl}</label></div>
          <input type="text" id="em-genres" value="${esc(genresStr)}">
        </div>
        <div class="field">
          <div class="field-label-row"><label for="em-tags">${esc(_t('标签 Tags（英文逗号分隔）'))}</label><label class="check-row"><input type="checkbox" id="em-tags-lock" ${m.tagsLock ? 'checked' : ''}>${lockLbl}</label></div>
          <input type="text" id="em-tags" value="${esc(tagsStr)}">
        </div>
        <div class="field">
          <div class="field-label-row"><label for="em-sum">${esc(_t('简介 Summary'))}</label><label class="check-row"><input type="checkbox" id="em-sum-lock" ${m.summaryLock ? 'checked' : ''}>${lockLbl}</label></div>
          <textarea id="em-sum">${esc(m.summary || '')}</textarea>
        </div>
      `,
      footHTML: `
        <button type="button" class="btn" id="em-unlock-all">${esc(_t('全部解除锁定'))}</button>
        <button type="button" class="btn btn-primary" id="em-save">${esc(_t('保存元数据'))}</button>
      `,
      onMount: () => {
        document.getElementById('em-unlock-all').onclick = () => {
          ['em-title-lock', 'em-sort-lock', 'em-status-lock', 'em-dir-lock', 'em-pub-lock', 'em-date-lock', 'em-nsfw-lock', 'em-genres-lock', 'em-tags-lock', 'em-sum-lock']
            .forEach((id) => { document.getElementById(id).checked = false; });
        };
        document.getElementById('em-save').onclick = async () => {
          const splitCSV = (s) => s.split(',').map((x) => x.trim()).filter(Boolean);
          const patch = {
            title: document.getElementById('em-title').value.trim(),
            titleLock: document.getElementById('em-title-lock').checked,
            titleSort: document.getElementById('em-sort').value.trim(),
            titleSortLock: document.getElementById('em-sort-lock').checked,
            status: document.getElementById('em-status').value,
            statusLock: document.getElementById('em-status-lock').checked,
            readingDirectionLock: document.getElementById('em-dir-lock').checked,
            publisher: document.getElementById('em-pub').value.trim(),
            publisherLock: document.getElementById('em-pub-lock').checked,
            releaseDate: document.getElementById('em-date').value.trim(),
            releaseDateLock: document.getElementById('em-date-lock').checked,
            isNsfw: document.getElementById('em-nsfw').value === 'true',
            nsfwLock: document.getElementById('em-nsfw-lock').checked,
            genres: splitCSV(document.getElementById('em-genres').value),
            genresLock: document.getElementById('em-genres-lock').checked,
            tags: splitCSV(document.getElementById('em-tags').value),
            tagsLock: document.getElementById('em-tags-lock').checked,
            summary: document.getElementById('em-sum').value.trim(),
            summaryLock: document.getElementById('em-sum-lock').checked,
          };
          const readingDirection = document.getElementById('em-dir').value;
          if (readingDirection !== (m.readingDirection || '')) patch.readingDirection = readingDirection;
          try {
            await api(`/api/v1/series/${encodeURIComponent(seriesID)}/metadata`, {
              method: 'PATCH',
              body: patch,
            });
            state.taxonomies.loaded = false;
            closeModal();
            const visible = await renderSeriesDetail(seriesID, {
              nsfwHiddenNotice: patch.isNsfw === true
                ? _t('元数据已保存。该作品已标记为 NSFW，在当前显示设置下已隐藏。')
                : '',
            });
            if (visible !== false) toast(_t('元数据已保存'));
          } catch (err) { toast(err.message, 'error'); }
        };
      },
    });
  }

  function openOneShotMetadataEditModal(seriesID, detail) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const m = detail.rawMeta || {};
    const oneShotDetail = detail.oneShotBookDetail || {};
    const book = oneShotDetail.book || (detail.books && detail.books[0]) || {};
    const bm = book.metadata || {};
    const rawBook = oneShotDetail.rawBookMeta || (detail.bookExtras && detail.bookExtras[book.id]) || {};
    const fileName = book.name || '';
    const fileTitle = fileName.replace(/\.[^.]*$/, '');
    const displayBookTitle = (bm.title || '').trim();
    const fallbackBookTitle = displayBookTitle === fileName || displayBookTitle === fileTitle ? '' : displayBookTitle;
    const customBookTitle = rawBook.title == null ? fallbackBookTitle : String(rawBook.title).trim();

    const formatAuthors = (arr) => (Array.isArray(arr) ? arr : [])
      .map((a) => (a && a.name ? (a.role && a.role !== 'writer' ? `${a.name} | ${a.role}` : a.name) : ''))
      .filter(Boolean)
      .join('\n');
    const genresStr = (m.genres || []).join(', ');
    const tagsStr = (m.tags || []).join(', ');
    const seriesAuthorsText = formatAuthors(m.authors);
    const bookAuthorsText = formatAuthors(Array.isArray(rawBook.authors) ? rawBook.authors : []);
    const bookTagsText = (Array.isArray(rawBook.tags) ? rawBook.tags : (Array.isArray(bm.tags) ? bm.tags : [])).join('\n');
    const bookLinksText = (Array.isArray(rawBook.links) ? rawBook.links : (Array.isArray(bm.links) ? bm.links : []))
      .map((l) => (l && l.url ? (l.label ? `${l.label} | ${l.url}` : l.url) : ''))
      .filter(Boolean)
      .join('\n');
    const bookNumberInit = rawBook.number != null ? String(rawBook.number) : String(bm.number || '');
    const bookNumSortInit = rawBook.numberSort != null
      ? String(rawBook.numberSort)
      : (bm.numberSort != null ? String(bm.numberSort) : '');
    const bookReleaseDateInit = rawBook.releaseDate != null ? String(rawBook.releaseDate) : String(bm.releaseDate || '');
    const bookIsbnInit = rawBook.isbn != null ? String(rawBook.isbn) : String(bm.isbn || '');
    const bookSummaryInit = rawBook.summary != null ? String(rawBook.summary) : String(bm.summary || '');
    const bookLock = (key) => Boolean(rawBook[key] ?? bm[key]);
    const lockLbl = esc(_t('锁定'));
    const authorFmtCode = `<code>${esc(_t('姓名 | 角色'))}</code>`;
    const linkFmtCode = `<code>${esc(_t('标签 | URL'))}</code>`;

    openModal({
      title: _t('编辑单篇元数据（作品与单卷分组 · 同事务保存）'),
      maxWidth: '720px',
      bodyHTML: `
        <section class="oneshot-meta-group" id="os-meta-group-series">
          <div class="oneshot-meta-group-head">
            <h4>${esc(_t('作品（系列）元数据'))}</h4>
            <button type="button" class="btn btn-sm" id="em-unlock-series">${esc(_t('解除本组锁定'))}</button>
          </div>
          <p class="oneshot-meta-group-hint">${esc(_t('用于书架展示、分类筛选、NSFW 分级与系列级锁定；未修改字段不会覆盖已有锁定值。'))}</p>
          <div class="grid-2">
            <div class="field">
              <div class="field-label-row"><label for="em-title">${esc(_t('显示标题'))}</label><label class="check-row"><input type="checkbox" id="em-title-lock" ${m.titleLock ? 'checked' : ''}>${lockLbl}</label></div>
              <input type="text" id="em-title" value="${esc(m.title || detail.originalName)}">
            </div>
            <div class="field">
              <div class="field-label-row"><label for="em-sort">${esc(_t('排序标题'))}</label><label class="check-row"><input type="checkbox" id="em-sort-lock" ${m.titleSortLock ? 'checked' : ''}>${lockLbl}</label></div>
              <input type="text" id="em-sort" value="${esc(m.titleSort || m.title || detail.originalName)}">
            </div>
            <div class="field">
              <div class="field-label-row"><label for="em-status">${esc(_t('连载状态'))}</label><label class="check-row"><input type="checkbox" id="em-status-lock" ${m.statusLock ? 'checked' : ''}>${lockLbl}</label></div>
              <select id="em-status">
                <option value="ONGOING" ${m.status === 'ONGOING' ? 'selected' : ''}>${esc(_t('ONGOING（连载中）'))}</option>
                <option value="ENDED" ${m.status === 'ENDED' ? 'selected' : ''}>${esc(_t('ENDED（已完结）'))}</option>
                <option value="HIATUS" ${m.status === 'HIATUS' ? 'selected' : ''}>${esc(_t('HIATUS（休刊）'))}</option>
                <option value="ABANDONED" ${m.status === 'ABANDONED' ? 'selected' : ''}>${esc(_t('ABANDONED（中止）'))}</option>
              </select>
            </div>
            <div class="field">
              <div class="field-label-row"><label for="em-dir">${esc(_t('阅读方向'))}</label><label class="check-row"><input type="checkbox" id="em-dir-lock" ${m.readingDirectionLock ? 'checked' : ''}>${lockLbl}</label></div>
              <select id="em-dir">
                <option value="">${esc(_t('未指定（沿用阅读器默认）'))}</option>
                <option value="RIGHT_TO_LEFT" ${m.readingDirection === 'RIGHT_TO_LEFT' ? 'selected' : ''}>${esc(_t('右翻日漫 (RIGHT_TO_LEFT)'))}</option>
                <option value="LEFT_TO_RIGHT" ${m.readingDirection === 'LEFT_TO_RIGHT' ? 'selected' : ''}>${esc(_t('左翻国漫/美漫 (LEFT_TO_RIGHT)'))}</option>
                <option value="WEBTOON" ${m.readingDirection === 'WEBTOON' ? 'selected' : ''}>${esc(_t('条漫 (WEBTOON)'))}</option>
                <option value="VERTICAL" ${m.readingDirection === 'VERTICAL' ? 'selected' : ''}>${esc(_t('纵向分页 (VERTICAL)'))}</option>
              </select>
            </div>
            <div class="field">
              <div class="field-label-row"><label for="em-pub">${esc(_t('出版社'))}</label><label class="check-row"><input type="checkbox" id="em-pub-lock" ${m.publisherLock ? 'checked' : ''}>${lockLbl}</label></div>
              <input type="text" id="em-pub" value="${esc(m.publisher || '')}">
            </div>
            <div class="field">
              <div class="field-label-row"><label for="em-date">${esc(_t('发售日期'))}</label><label class="check-row"><input type="checkbox" id="em-date-lock" ${m.releaseDateLock ? 'checked' : ''}>${lockLbl}</label></div>
              <input type="text" id="em-date" placeholder="YYYY-MM-DD" value="${esc(m.releaseDate || '')}">
            </div>
            <div class="field">
              <div class="field-label-row"><label for="em-nsfw">${esc(_t('NSFW 分级标记'))}</label><label class="check-row"><input type="checkbox" id="em-nsfw-lock" ${m.nsfwLock ? 'checked' : ''}>${lockLbl}</label></div>
              <select id="em-nsfw">
                <option value="false" ${!m.isNsfw ? 'selected' : ''}>${esc(_t('普通作品（非 NSFW）'))}</option>
                <option value="true" ${m.isNsfw ? 'selected' : ''}>${esc(_t('NSFW（受后台显示开关控制）'))}</option>
              </select>
            </div>
          </div>
          <div class="field">
            <div class="field-label-row"><label for="em-authors">${esc(_t('作品作者（每行一位，格式：{fmt}）', { fmt: '__FMT__' })).replace('__FMT__', authorFmtCode)}</label><label class="check-row"><input type="checkbox" id="em-authors-lock" ${m.authorsLock ? 'checked' : ''}>${lockLbl}</label></div>
            <textarea id="em-authors" placeholder="${esc(_t('例如：藤本树 | writer'))}">${esc(seriesAuthorsText)}</textarea>
          </div>
          <div class="field">
            <div class="field-label-row"><label for="em-genres">${esc(_t('分类 Genres（英文逗号分隔）'))}</label><label class="check-row"><input type="checkbox" id="em-genres-lock" ${m.genresLock ? 'checked' : ''}>${lockLbl}</label></div>
            <input type="text" id="em-genres" value="${esc(genresStr)}">
          </div>
          <div class="field">
            <div class="field-label-row"><label for="em-tags">${esc(_t('作品标签 Tags（英文逗号分隔）'))}</label><label class="check-row"><input type="checkbox" id="em-tags-lock" ${m.tagsLock ? 'checked' : ''}>${lockLbl}</label></div>
            <input type="text" id="em-tags" value="${esc(tagsStr)}">
          </div>
          <div class="field" style="margin-bottom:0">
            <div class="field-label-row"><label for="em-sum">${esc(_t('作品简介 Summary'))}</label><label class="check-row"><input type="checkbox" id="em-sum-lock" ${m.summaryLock ? 'checked' : ''}>${lockLbl}</label></div>
            <textarea id="em-sum">${esc(m.summary || '')}</textarea>
          </div>
        </section>

        <section class="oneshot-meta-group" id="os-meta-group-book">
          <div class="oneshot-meta-group-head">
            <h4>${esc(_t('单篇（文件 / 单卷）元数据'))}</h4>
            <button type="button" class="btn btn-sm" id="em-unlock-book">${esc(_t('解除本组锁定'))}</button>
          </div>
          <p class="oneshot-meta-group-hint">${esc(_t('作用于唯一单卷文件（{file}），支持独立 9 字段锁定与清空，与上方作品字段同事务原子保存。', { file: fileName || book.id || _t('单卷') }))}</p>
          <div class="grid-2">
            <div class="field">
              <div class="field-label-row"><label for="bm-edit-title">${esc(_t('单卷标题'))}</label><label class="check-row"><input type="checkbox" id="bm-edit-title-lock" ${bookLock('titleLock') ? 'checked' : ''}>${lockLbl}</label></div>
              <input type="text" id="bm-edit-title" value="${esc(customBookTitle)}"${customBookTitle ? '' : ` placeholder="${esc(_t('留空默认显示文件名：{name}', { name: fileName }))}"`}>
            </div>
            <div class="field">
              <div class="field-label-row"><label for="bm-edit-number">${esc(_t('单卷编号 (number)'))}</label><label class="check-row"><input type="checkbox" id="bm-edit-number-lock" ${bookLock('numberLock') ? 'checked' : ''}>${lockLbl}</label></div>
              <input type="text" id="bm-edit-number" value="${esc(bookNumberInit)}">
            </div>
            <div class="field">
              <div class="field-label-row"><label for="bm-edit-numberSort">${esc(_t('排序值 (numberSort)'))}</label><label class="check-row"><input type="checkbox" id="bm-edit-numberSort-lock" ${bookLock('numberSortLock') ? 'checked' : ''}>${lockLbl}</label></div>
              <input type="number" step="any" id="bm-edit-numberSort" value="${esc(bookNumSortInit)}">
              <label class="check-row" style="margin-top:4px"><input type="checkbox" id="bm-edit-clear-numberSort"><span>${esc(rawBook.numberSortExplicit ? _t('清除自定义排序（恢复按文件名排序 · 当前已覆盖）') : _t('清除自定义排序（恢复按文件名排序）'))}</span></label>
            </div>
            <div class="field">
              <div class="field-label-row"><label for="bm-edit-releaseDate">${esc(_t('单卷发售日期'))}</label><label class="check-row"><input type="checkbox" id="bm-edit-releaseDate-lock" ${bookLock('releaseDateLock') ? 'checked' : ''}>${lockLbl}</label></div>
              <input type="text" id="bm-edit-releaseDate" placeholder="YYYY-MM-DD" value="${esc(bookReleaseDateInit)}">
            </div>
            <div class="field">
              <div class="field-label-row"><label for="bm-edit-isbn">ISBN</label><label class="check-row"><input type="checkbox" id="bm-edit-isbn-lock" ${bookLock('isbnLock') ? 'checked' : ''}>${lockLbl}</label></div>
              <input type="text" id="bm-edit-isbn" value="${esc(bookIsbnInit)}">
            </div>
          </div>
          <div class="field">
            <div class="field-label-row"><label for="bm-edit-authors">${esc(_t('单卷作者（每行一位，格式：{fmt}）', { fmt: '__FMT__' })).replace('__FMT__', authorFmtCode)}</label><label class="check-row"><input type="checkbox" id="bm-edit-authors-lock" ${bookLock('authorsLock') ? 'checked' : ''}>${lockLbl}</label></div>
            <textarea id="bm-edit-authors" placeholder="${esc(_t('留空表示继承作品作者'))}">${esc(bookAuthorsText)}</textarea>
          </div>
          <div class="field">
            <div class="field-label-row"><label for="bm-edit-tags">${esc(_t('单卷标签 Tags（每行一个，保留标签内的逗号）'))}</label><label class="check-row"><input type="checkbox" id="bm-edit-tags-lock" ${bookLock('tagsLock') ? 'checked' : ''}>${lockLbl}</label></div>
            <textarea id="bm-edit-tags" placeholder="${esc(_t('每行一个标签，将自动聚合至作品详情与标签筛选'))}">${esc(bookTagsText)}</textarea>
          </div>
          <div class="field">
            <div class="field-label-row"><label for="bm-edit-links">${esc(_t('外部链接（每行一条，格式：{fmt} 或直接填 URL）', { fmt: '__FMT__' })).replace('__FMT__', linkFmtCode)}</label><label class="check-row"><input type="checkbox" id="bm-edit-links-lock" ${bookLock('linksLock') ? 'checked' : ''}>${lockLbl}</label></div>
            <textarea id="bm-edit-links" placeholder="${esc(_t('例如：Bangumi | https://bgm.tv/subject/...'))}">${esc(bookLinksText)}</textarea>
          </div>
          <div class="field" style="margin-bottom:0">
            <div class="field-label-row"><label for="bm-edit-summary">${esc(_t('单卷简介 Summary'))}</label><label class="check-row"><input type="checkbox" id="bm-edit-summary-lock" ${bookLock('summaryLock') ? 'checked' : ''}>${lockLbl}</label></div>
            <textarea id="bm-edit-summary" placeholder="${esc(_t('作品简介留空时将自动回退展示此简介'))}">${esc(bookSummaryInit)}</textarea>
          </div>
        </section>
      `,
      footHTML: `
        <button type="button" class="btn" id="em-unlock-all">${esc(_t('全部解除锁定'))}</button>
        <button type="button" class="btn btn-primary" id="em-save">${esc(_t('保存元数据'))}</button>
      `,
      onMount: () => {
        const lines = (value) => value.split(/\r?\n/).map((line) => line.trim()).filter(Boolean);
        const splitCSV = (value) => value.split(',').map((x) => x.trim()).filter(Boolean);
        const parseAuthors = (value) => lines(value).map((line) => {
          const pipe = line.indexOf('|');
          return pipe < 0
            ? { name: line, role: 'writer' }
            : { name: line.slice(0, pipe).trim(), role: line.slice(pipe + 1).trim() || 'writer' };
        }).filter((author) => author.name);
        const parseLinks = (value) => lines(value).map((line) => {
          const pipe = line.indexOf('|');
          return pipe < 0
            ? { label: 'Link', url: line }
            : { label: line.slice(0, pipe).trim() || 'Link', url: line.slice(pipe + 1).trim() };
        }).filter((link) => link.url);

        const seriesFieldDefs = [
          { key: 'title', lockKey: 'titleLock', inputId: 'em-title', lockId: 'em-title-lock' },
          { key: 'titleSort', lockKey: 'titleSortLock', inputId: 'em-sort', lockId: 'em-sort-lock' },
          { key: 'status', lockKey: 'statusLock', inputId: 'em-status', lockId: 'em-status-lock' },
          { key: 'readingDirection', lockKey: 'readingDirectionLock', inputId: 'em-dir', lockId: 'em-dir-lock' },
          { key: 'publisher', lockKey: 'publisherLock', inputId: 'em-pub', lockId: 'em-pub-lock' },
          { key: 'releaseDate', lockKey: 'releaseDateLock', inputId: 'em-date', lockId: 'em-date-lock' },
          { key: 'isNsfw', lockKey: 'nsfwLock', inputId: 'em-nsfw', lockId: 'em-nsfw-lock', parse: (v) => v === 'true' },
          { key: 'authors', lockKey: 'authorsLock', inputId: 'em-authors', lockId: 'em-authors-lock', parse: parseAuthors },
          { key: 'genres', lockKey: 'genresLock', inputId: 'em-genres', lockId: 'em-genres-lock', parse: splitCSV },
          { key: 'tags', lockKey: 'tagsLock', inputId: 'em-tags', lockId: 'em-tags-lock', parse: splitCSV },
          { key: 'summary', lockKey: 'summaryLock', inputId: 'em-sum', lockId: 'em-sum-lock' },
        ].map((def) => {
          const input = document.getElementById(def.inputId);
          const lock = document.getElementById(def.lockId);
          return { ...def, input, lock, initialValue: input.value.trim(), initialLock: lock.checked };
        });

        const bookFields = ['title', 'number', 'numberSort', 'releaseDate', 'isbn', 'authors', 'tags', 'links', 'summary']
          .map((key) => {
            const input = document.getElementById('bm-edit-' + key);
            const lock = document.getElementById('bm-edit-' + key + '-lock');
            return { key, input, lock, initialValue: input.value.trim(), initialLock: lock.checked };
          });

        const numSortEl = bookFields.find(({ key }) => key === 'numberSort').input;
        const clearNumSortEl = document.getElementById('bm-edit-clear-numberSort');
        if (clearNumSortEl && numSortEl) {
          clearNumSortEl.onchange = () => {
            numSortEl.disabled = Boolean(clearNumSortEl.checked);
          };
        }
        const unlockSeriesBtn = document.getElementById('em-unlock-series');
        if (unlockSeriesBtn) {
          unlockSeriesBtn.onclick = () => {
            seriesFieldDefs.forEach(({ lock }) => { lock.checked = false; });
          };
        }
        const unlockBookBtn = document.getElementById('em-unlock-book');
        if (unlockBookBtn) {
          unlockBookBtn.onclick = () => {
            bookFields.forEach(({ lock }) => { lock.checked = false; });
          };
        }
        const unlockAllBtn = document.getElementById('em-unlock-all');
        if (unlockAllBtn) {
          unlockAllBtn.onclick = () => {
            seriesFieldDefs.forEach(({ lock }) => { lock.checked = false; });
            bookFields.forEach(({ lock }) => { lock.checked = false; });
          };
        }

        const saveBtn = document.getElementById('em-save');
        if (saveBtn) {
          saveBtn.onclick = async () => {
            if (saveBtn.disabled) return;
            const seriesPatch = {};
            for (const f of seriesFieldDefs) {
              if (f.lock.checked !== f.initialLock) seriesPatch[f.lockKey] = f.lock.checked;
              const val = f.input.value.trim();
              if (val !== f.initialValue) {
                seriesPatch[f.key] = f.parse ? f.parse(val) : val;
              }
            }

            const bookParsers = { authors: parseAuthors, tags: lines, links: parseLinks };
            const bookPatch = { bookId: book.id };
            for (const { key, input, lock, initialValue, initialLock } of bookFields) {
              if (lock.checked !== initialLock) bookPatch[key + 'Lock'] = lock.checked;
              const value = input.value.trim();
              if (key !== 'numberSort') {
                if (value !== initialValue) bookPatch[key] = bookParsers[key] ? bookParsers[key](value) : value;
                continue;
              }
              if (clearNumSortEl && clearNumSortEl.checked) {
                bookPatch.clearNumberSort = true;
              } else if (input.validity?.badInput || (value && !Number.isFinite(Number(value)))) {
                toast(_t('排序值 (numberSort) 必须是有效数字'), 'error');
                return;
              } else if (value && value !== initialValue && (!initialValue || Number(value) !== Number(initialValue))) {
                bookPatch.numberSort = Number(value);
              }
            }

            if (Object.keys(seriesPatch).length === 0 && Object.keys(bookPatch).length === 1) {
              closeModal();
              return;
            }

            saveBtn.disabled = true;
            try {
              await api(`/admin/api/series/${encodeURIComponent(seriesID)}/oneshot-metadata`, {
                method: 'PATCH',
                body: { ...seriesPatch, bookPatch },
              });
              if (!saveBtn.isConnected) return;
              state.taxonomies.loaded = false;
              closeModal();
              const visible = await renderSeriesDetail(seriesID, {
                nsfwHiddenNotice: seriesPatch.isNsfw === true
                  ? _t('元数据已保存。该作品已标记为 NSFW，在当前显示设置下已隐藏。')
                  : '',
              });
              if (visible !== false) toast(_t('单篇元数据已保存'));
            } catch (err) {
              if (saveBtn.isConnected) saveBtn.disabled = false;
              toast(err.message, 'error');
            }
          };
        }
      },
    });
  }

  function openBookUnlockModal(bookID, bookTitle, { unlocked = false, onUnlocked = undefined } = {}) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    openModal({
      title: _t('解锁加密归档 · {title}', { title: bookTitle }),
      maxWidth: '460px',
      bodyHTML: `
        <p style="margin:0 0 12px;font-size:13px;color:var(--text-secondary);line-height:1.6">
          ${esc(unlocked
            ? _t('当前归档已绑定有效解压密码。若压缩包密码已更换，可在此输入新密码重新验证并更新绑定。')
            : _t('输入压缩包解压密码后将立即流式校验并建立页数索引；成功后同目录加密归档也会自动复用密码。'))}
        </p>
        <form id="unlock-archive-form">
          <div class="field" style="margin-bottom:0">
            <label for="unlock-archive-password">${esc(_t('解压密码'))}</label>
            <input type="password" id="unlock-archive-password" autocomplete="off" placeholder="${esc(_t('请输入压缩包密码'))}" required>
          </div>
        </form>
      `,
      footHTML: `
        <button type="button" class="btn" id="unlock-archive-cancel">${esc(_t('取消'))}</button>
        <button type="button" class="btn btn-primary" id="unlock-archive-submit">${esc(_t('验证并解锁'))}</button>
      `,
      onMount: () => {
        const form = document.getElementById('unlock-archive-form');
        const pwInput = document.getElementById('unlock-archive-password');
        const cancelBtn = document.getElementById('unlock-archive-cancel');
        const submitBtn = document.getElementById('unlock-archive-submit');
        if (typeof focusIfDesktop === 'function' && pwInput) focusIfDesktop(pwInput);
        if (cancelBtn) cancelBtn.onclick = () => closeModal();
        const doUnlock = async () => {
          if (!submitBtn || submitBtn.disabled) return;
          const password = pwInput ? pwInput.value : '';
          if (!password) {
            toast(_t('请输入解压密码'), 'error');
            return;
          }
          submitBtn.disabled = true;
          try {
            const res = await api(`/admin/api/books/${encodeURIComponent(bookID)}/unlock`, {
              method: 'POST',
              body: { password },
            });
            if (!submitBtn.isConnected) return;
            bumpCoverVersion();
            toast(res && Number(res.pageCount) > 0 ? _t('加密归档已解锁（共 {n} 页）', { n: res.pageCount }) : _t('加密归档已解锁'));
            closeModal();
            if (typeof onUnlocked === 'function') onUnlocked(res);
          } catch (err) {
            if (submitBtn.isConnected) submitBtn.disabled = false;
            toast(err.message || _t('解压密码错误或解锁失败'), 'error');
          }
        };
        if (submitBtn) submitBtn.onclick = doUnlock;
        if (form) {
          form.onsubmit = (e) => {
            e.preventDefault();
            doUnlock();
          };
        }
      },
    });
  }

  // --- Book Detail View (/book/:id & /books/:id) ---

  function comicInfoStatusMeta(status) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    switch (String(status || '').trim()) {
      case 'parsed': return { label: _t('ComicInfo：已解析'), cls: 'badge-success' };
      case 'absent': return { label: _t('ComicInfo：归档无 XML'), cls: '' };
      case 'skipped_solid': return { label: _t('ComicInfo：固实 RAR 跳过'), cls: 'badge-warn' };
      case 'skipped_encrypted': return { label: _t('ComicInfo：加密归档跳过'), cls: 'badge-warn' };
      case 'skipped_unsupported': return { label: _t('ComicInfo：格式不支持跳过'), cls: 'badge-warn' };
      default: return { label: _t('ComicInfo：未读取'), cls: '' };
    }
  }

  function bookSafeHttpURL(raw) {
    const val = String(raw || '').trim();
    return /^https?:\/\/\S+$/i.test(val) ? val : '';
  }

  // Scope book cover writes with X-FK115-User-Id so mutations stay bound to the active account.
  function openBookCoverModal(bookID, bookTitle, rawBookMeta, coverImage, manageButton, opts = {}) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const coverURL = `/admin/api/books/${encodeURIComponent(bookID)}/cover`;
    const userId = currentUserId();
    const headers = { 'X-FK115-User-Id': userId };
    const sources = [
      ['auto', _t('自动'), _t('按顺延链候选优先级自动选取，最后回退已缓存首页。')],
      ['ext', _t('优先离线库封面'), _t('优先使用 Komga DB 等离线扩展源封面。')],
      ['bangumi', _t('优先 Bangumi 单卷封面'), _t('优先使用绑定的 Bangumi 单行本封面。')],
      ['book', _t('仅用归档首页（已缓存）'), _t('跳过元数据封面，使用已缓存的第 1 页缩略图。')],
    ];
    const sourceLabels = {
      custom: _t('自定义封面'),
      ext: _t('离线库封面'),
      bangumi: _t('Bangumi 单卷封面'),
      book: _t('归档首页（已缓存）'),
      placeholder: _t('默认占位图'),
    };
    let mode = 'file';
    openModal({
      title: _t('管理单卷封面 · {title}', { title: bookTitle }),
      maxWidth: '520px',
      bodyHTML: `
        <div class="book-cover-status" aria-live="polite">
          <strong>${esc(_t('当前实际显示：'))}</strong><span id="bkc-effective"></span>
          <div class="field-hint" id="bkc-custom-note" hidden>${esc(_t('当前已设置自定义封面，自定义封面始终优先显示；清除后按下方自动策略生效。'))}</div>
        </div>
        <section class="modal-form-section">
          <h4>${esc(_t('自定义封面'))}</h4>
          <div class="segmented extmeta-modal-tabs" role="tablist">
            <button type="button" data-bkc-tab="file" class="active">${esc(_t('上传本地图片'))}</button>
            <button type="button" data-bkc-tab="url">${esc(_t('指定图片 URL'))}</button>
          </div>
          <div id="bkc-pane-file">
            <div class="field">
              <label for="bkc-file">${esc(_t('选择封面图片文件（JPG / PNG / WebP / GIF）'))}</label>
              <input type="file" id="bkc-file" accept="image/*">
              <div class="extmeta-file-meta" id="bkc-file-meta">${esc(_t('保存后立即使用新封面。'))}</div>
            </div>
            <div class="extmeta-upload-progress" id="bkc-upload-progress-wrap" style="display:none">
              <div style="font-size:12px;color:var(--accent);margin-bottom:5px" id="bkc-upload-status">${esc(_t('正在上传…'))}</div>
              <div class="progress-track"><span id="bkc-upload-bar" style="width:0%"></span></div>
            </div>
          </div>
          <div id="bkc-pane-url" style="display:none">
            <div class="field" style="margin-bottom:0">
              <label for="bkc-url">${esc(_t('远程封面图片 URL（仅支持 http / https）'))}</label>
              <input type="url" id="bkc-url" value="${esc(rawBookMeta.customCoverUrl || '')}" placeholder="https://example.com/cover.jpg">
              <div class="field-hint">${esc(_t('保存后，服务端将校验并抓取图片作为新封面。'))}</div>
            </div>
          </div>
          <div class="book-cover-actions">
            <button type="button" class="btn btn-primary btn-sm" id="bkc-submit">${esc(_t('保存封面'))}</button>
            <button type="button" class="btn btn-sm" id="bkc-clear" hidden>${esc(_t('清除自定义封面'))}</button>
          </div>
        </section>
        <section class="modal-form-section">
          <h4 id="bkc-strategy-label">${esc(_t('自动封面来源策略'))}</h4>
          <div class="book-cover-strategies" role="group" aria-labelledby="bkc-strategy-label">
            ${sources.map(([id, label, hint]) => `
              <button type="button" class="btn" data-book-cover-src="${id}" aria-pressed="false">
                <strong>${esc(label)}</strong><span>${esc(hint)}</span>
              </button>`).join('')}
          </div>
        </section>
      `,
      onMount: (body) => {
        const paneFile = document.getElementById('bkc-pane-file');
        const paneUrl = document.getElementById('bkc-pane-url');
        const fileInput = document.getElementById('bkc-file');
        const fileMeta = document.getElementById('bkc-file-meta');
        const urlInput = document.getElementById('bkc-url');
        const progWrap = document.getElementById('bkc-upload-progress-wrap');
        const progBar = document.getElementById('bkc-upload-bar');
        const progStatus = document.getElementById('bkc-upload-status');
        const submitBtn = document.getElementById('bkc-submit');
        const clearBtn = document.getElementById('bkc-clear');
        const status = document.getElementById('bkc-effective');
        const customNote = document.getElementById('bkc-custom-note');
        const tabs = Array.from(body.querySelectorAll('button[data-bkc-tab]'));
        const strategies = Array.from(body.querySelectorAll('button[data-book-cover-src]'));
        const active = () => submitBtn.isConnected && currentUserId() === userId;
        const setBusy = (busy) => {
          [submitBtn, clearBtn, fileInput, urlInput, ...tabs, ...strategies].forEach((el) => { el.disabled = busy; });
        };
        const paint = () => {
          const { coverSource, effectiveCoverSource, effectiveCoverLabel, hasCustomCover } = rawBookMeta;
          const effective = effectiveCoverSource || (hasCustomCover ? 'custom' : '');
          status.textContent = effectiveCoverLabel || sourceLabels[effective] || _t('暂未提供');
          customNote.hidden = clearBtn.hidden = !hasCustomCover;
          const strategy = { external: 'ext', archive: 'book' }[coverSource] || coverSource;
          const selected = sources.some(([id]) => id === strategy) ? strategy : 'auto';
          strategies.forEach((btn) => {
            btn.setAttribute('aria-pressed', String(btn.getAttribute('data-book-cover-src') === selected));
          });
        };
        const updateCover = async (request, message, { customSaved = false } = {}) => {
          if (!active() || submitBtn.disabled) return;
          setBusy(true);
          if (manageButton) manageButton.disabled = true;
          try {
            const res = await request();
            if (currentUserId() !== userId) return;
            Object.assign(rawBookMeta, res);
            if (customSaved && typeof opts.onCustomSaved === 'function') {
              await opts.onCustomSaved(res);
              if (currentUserId() !== userId) return;
            }
            bumpCoverVersion();
            if (coverImage && coverImage.isConnected) {
              coverImage.src = typeof opts.coverSrcFor === 'function'
                ? opts.coverSrcFor(state.coverVer)
                : coverThumbURL('books', bookID);
            }
            if (!active()) return;
            if (Object.prototype.hasOwnProperty.call(res, 'customCoverUrl')) urlInput.value = rawBookMeta.customCoverUrl || '';
            paint();
            toast(message);
          } catch (err) {
            if (active()) toast(err.message, 'error');
          } finally {
            progWrap.style.display = 'none';
            if (manageButton) manageButton.disabled = false;
            if (active()) setBusy(false);
          }
        };

        tabs.forEach((tabBtn) => {
          tabBtn.onclick = () => {
            mode = tabBtn.getAttribute('data-bkc-tab');
            tabs.forEach((other) => other.classList.toggle('active', other === tabBtn));
            paneFile.style.display = mode === 'file' ? '' : 'none';
            paneUrl.style.display = mode === 'url' ? '' : 'none';
          };
        });

        fileInput.onchange = () => {
          const file = fileInput.files?.[0];
          fileMeta.textContent = file
            ? _t('已选择：{name}（{size}）', { name: file.name, size: fmtBytes(file.size || 0) })
            : _t('保存后立即使用新封面。');
        };
        submitBtn.onclick = async () => {
          if (!active() || submitBtn.disabled) return;
          if (mode === 'file') {
            const file = fileInput.files?.[0];
            if (!file) {
              toast(_t('请先选择要上传的封面图片'), 'error');
              return;
            }
            const fd = new FormData();
            fd.append('file', file);
            progWrap.style.display = '';
            progBar.style.width = '0%';
            progStatus.textContent = _t('准备上传 {name}…', { name: file.name });
            return updateCover(() => xhrUploadFormData(coverURL, fd, {
              onProgress: ({ loaded, total, computable, pct }) => {
                progBar.style.width = `${computable ? pct : 35}%`;
                progStatus.textContent = computable
                  ? _t('正在上传：{pct}%（{loaded} / {total}）', { pct, loaded: fmtBytes(loaded), total: fmtBytes(total) })
                  : _t('正在上传：{loaded}…', { loaded: fmtBytes(loaded) });
              },
            }), _t('单卷自定义封面已上传'), { customSaved: true });
          }
          const url = urlInput.value.trim();
          if (!bookSafeHttpURL(url)) {
            toast(_t('请输入有效的 http / https 图片地址'), 'error');
            return;
          }
          return updateCover(() => api(coverURL, { method: 'POST', headers, body: { url } }), _t('单卷自定义封面已保存'), { customSaved: true });
        };
        clearBtn.onclick = async () => {
          if (!active() || clearBtn.disabled || clearBtn.hidden) return;
          const confirmed = await confirmModal(_t('确认清除此卷的自定义封面并恢复自动策略？'), {
            title: _t('清除自定义封面'), confirmText: _t('确认清除'),
          });
          if (!confirmed) return;
          return updateCover(() => api(coverURL, { method: 'DELETE', headers }), _t('已清除自定义封面'));
        };
        strategies.forEach((btn) => {
          btn.onclick = () => {
            const coverSource = btn.getAttribute('data-book-cover-src');
            return updateCover(() => api(`${coverURL}-source`, { method: 'PATCH', headers, body: { coverSource } }),
              _t('单卷封面来源已切换'));
          };
        });
        paint();
      },
    });
  }

  function openBookMetadataEditModal(bookID, detail) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const b = detail.book || {};
    const m = b.metadata || {};
    const raw = detail.rawBookMeta || {};
    const fileName = b.name || '';
    const fileTitle = fileName.replace(/\.[^.]*$/, '');
    const displayTitle = (m.title || '').trim();
    // Older detail responses use the filename without its extension as the display title.
    const fallbackTitle = displayTitle === fileName || displayTitle === fileTitle ? '' : displayTitle;
    const customTitle = raw.title == null ? fallbackTitle : String(raw.title).trim();
    const authorsText = (Array.isArray(m.authors) ? m.authors : [])
      .map((a) => (a && a.name ? (a.role && a.role !== 'writer' ? `${a.name} | ${a.role}` : a.name) : ''))
      .filter(Boolean)
      .join('\n');
    const tagsText = (Array.isArray(m.tags) ? m.tags : []).join('\n');
    const linksText = (Array.isArray(m.links) ? m.links : [])
      .map((l) => (l && l.url ? (l.label ? `${l.label} | ${l.url}` : l.url) : ''))
      .filter(Boolean)
      .join('\n');
    const numSortInit = m.numberSort != null ? String(m.numberSort) : '';
    const lockLbl = esc(_t('锁定'));
    const authorFmtCode = `<code>${esc(_t('姓名 | 角色'))}</code>`;
    const linkFmtCode = `<code>${esc(_t('标签 | URL'))}</code>`;

    openModal({
      title: _t('编辑单卷元数据（支持 9 字段逐项锁定）'),
      bodyHTML: `
        <div class="grid-2">
          <div class="field">
            <div class="field-label-row"><label for="bm-edit-title">${esc(_t('卷标题'))}</label><label class="check-row"><input type="checkbox" id="bm-edit-title-lock" ${m.titleLock ? 'checked' : ''}>${lockLbl}</label></div>
            <input type="text" id="bm-edit-title" value="${esc(customTitle)}"${customTitle ? '' : ` placeholder="${esc(_t('留空默认显示文件名：{name}', { name: fileName }))}"`}>
          </div>
          <div class="field">
            <div class="field-label-row"><label for="bm-edit-number">${esc(_t('卷号 (number)'))}</label><label class="check-row"><input type="checkbox" id="bm-edit-number-lock" ${m.numberLock ? 'checked' : ''}>${lockLbl}</label></div>
            <input type="text" id="bm-edit-number" value="${esc(m.number || '')}">
          </div>
          <div class="field">
            <div class="field-label-row"><label for="bm-edit-numberSort">${esc(_t('排序值 (numberSort)'))}</label><label class="check-row"><input type="checkbox" id="bm-edit-numberSort-lock" ${m.numberSortLock ? 'checked' : ''}>${lockLbl}</label></div>
            <input type="number" step="any" id="bm-edit-numberSort" value="${esc(numSortInit)}">
            <label class="check-row" style="margin-top:4px"><input type="checkbox" id="bm-edit-clear-numberSort"><span>${esc(raw.numberSortExplicit ? _t('清除自定义排序（恢复按文件名排序 · 当前已覆盖）') : _t('清除自定义排序（恢复按文件名排序）'))}</span></label>
          </div>
          <div class="field">
            <div class="field-label-row"><label for="bm-edit-releaseDate">${esc(_t('发售日期'))}</label><label class="check-row"><input type="checkbox" id="bm-edit-releaseDate-lock" ${m.releaseDateLock ? 'checked' : ''}>${lockLbl}</label></div>
            <input type="text" id="bm-edit-releaseDate" placeholder="YYYY-MM-DD" value="${esc(m.releaseDate || '')}">
          </div>
          <div class="field">
            <div class="field-label-row"><label for="bm-edit-isbn">ISBN</label><label class="check-row"><input type="checkbox" id="bm-edit-isbn-lock" ${m.isbnLock ? 'checked' : ''}>${lockLbl}</label></div>
            <input type="text" id="bm-edit-isbn" value="${esc(m.isbn || '')}">
          </div>
        </div>
        <div class="field">
          <div class="field-label-row"><label for="bm-edit-authors">${esc(_t('作者（每行一位，格式：{fmt}，角色留空默认 writer）', { fmt: '__FMT__' })).replace('__FMT__', authorFmtCode)}</label><label class="check-row"><input type="checkbox" id="bm-edit-authors-lock" ${m.authorsLock ? 'checked' : ''}>${lockLbl}</label></div>
          <textarea id="bm-edit-authors" placeholder="${esc(_t('例如：尾田荣一郎 | writer'))}">${esc(authorsText)}</textarea>
        </div>
        <div class="field">
          <div class="field-label-row"><label for="bm-edit-tags">${esc(_t('标签 Tags（每行一个，保留标签内的逗号）'))}</label><label class="check-row"><input type="checkbox" id="bm-edit-tags-lock" ${m.tagsLock ? 'checked' : ''}>${lockLbl}</label></div>
          <textarea id="bm-edit-tags" placeholder="${esc(_t('每行一个标签，例如 History, Modern'))}">${esc(tagsText)}</textarea>
        </div>
        <div class="field">
          <div class="field-label-row"><label for="bm-edit-links">${esc(_t('外部链接（每行一条，格式：{fmt} 或直接填 URL）', { fmt: '__FMT__' })).replace('__FMT__', linkFmtCode)}</label><label class="check-row"><input type="checkbox" id="bm-edit-links-lock" ${m.linksLock ? 'checked' : ''}>${lockLbl}</label></div>
          <textarea id="bm-edit-links" placeholder="${esc(_t('例如：Bangumi | https://bgm.tv/subject/...'))}">${esc(linksText)}</textarea>
        </div>
        <div class="field" style="margin-bottom:0">
          <div class="field-label-row"><label for="bm-edit-summary">${esc(_t('单卷简介 Summary'))}</label><label class="check-row"><input type="checkbox" id="bm-edit-summary-lock" ${m.summaryLock ? 'checked' : ''}>${lockLbl}</label></div>
          <textarea id="bm-edit-summary">${esc(m.summary || '')}</textarea>
        </div>
      `,
      footHTML: `
        <button type="button" class="btn" id="bm-edit-unlock-all">${esc(_t('全部解除锁定'))}</button>
        <button type="button" class="btn btn-primary" id="bm-edit-save">${esc(_t('保存卷元数据'))}</button>
      `,
      onMount: () => {
        const fields = ['title', 'number', 'numberSort', 'releaseDate', 'isbn', 'authors', 'tags', 'links', 'summary']
          .map((key) => {
            const input = document.getElementById('bm-edit-' + key);
            const lock = document.getElementById('bm-edit-' + key + '-lock');
            return { key, input, lock, initialValue: input.value.trim(), initialLock: lock.checked };
          });
        const numSortEl = fields.find(({ key }) => key === 'numberSort').input;
        const clearNumSortEl = document.getElementById('bm-edit-clear-numberSort');
        if (clearNumSortEl && numSortEl) {
          clearNumSortEl.onchange = () => {
            numSortEl.disabled = Boolean(clearNumSortEl.checked);
          };
        }
        const unlockBtn = document.getElementById('bm-edit-unlock-all');
        if (unlockBtn) {
          unlockBtn.onclick = () => {
            fields.forEach(({ lock }) => { lock.checked = false; });
          };
        }
        const saveBtn = document.getElementById('bm-edit-save');
        if (saveBtn) {
          saveBtn.onclick = async () => {
            if (saveBtn.disabled) return;
            const lines = (value) => value.split(/\r?\n/).map((line) => line.trim()).filter(Boolean);
            const parsers = {
              authors: (value) => lines(value).map((line) => {
                const pipe = line.indexOf('|');
                return pipe < 0
                  ? { name: line, role: 'writer' }
                  : { name: line.slice(0, pipe).trim(), role: line.slice(pipe + 1).trim() || 'writer' };
              }).filter((author) => author.name),
              tags: lines,
              links: (value) => lines(value).map((line) => {
                const pipe = line.indexOf('|');
                return pipe < 0
                  ? { label: 'Link', url: line }
                  : { label: line.slice(0, pipe).trim() || 'Link', url: line.slice(pipe + 1).trim() };
              }).filter((link) => link.url),
            };

            const patch = {};
            for (const { key, input, lock, initialValue, initialLock } of fields) {
              if (lock.checked !== initialLock) patch[key + 'Lock'] = lock.checked;
              const value = input.value.trim();
              if (key !== 'numberSort') {
                if (value !== initialValue) patch[key] = parsers[key] ? parsers[key](value) : value;
                continue;
              }
              if (clearNumSortEl.checked) {
                patch.clearNumberSort = true;
              } else if (input.validity?.badInput || (value && !Number.isFinite(Number(value)))) {
                toast(_t('排序值 (numberSort) 必须是有效数字'), 'error');
                return;
              } else if (value && value !== initialValue && (!initialValue || Number(value) !== Number(initialValue))) {
                patch.numberSort = Number(value);
              }
            }
            if (Object.keys(patch).length === 0) {
              closeModal();
              return;
            }

            saveBtn.disabled = true;
            try {
              await api(`/api/v1/books/${encodeURIComponent(bookID)}/metadata`, {
                method: 'PATCH',
                body: patch,
              });
              if (!saveBtn.isConnected) return;
              toast(_t('单卷元数据已保存'));
              closeModal();
              renderBookDetail(bookID);
            } catch (err) {
              if (saveBtn.isConnected) saveBtn.disabled = false;
              toast(err.message, 'error');
            }
          };
        }
      },
    });
  }

  function openBookBangumiModal(bookID, seriesBangumiBound, selectedID, opts = {}) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const seq = (typeof state === 'object' && state ? state.routeSeq : 0);
    const uid = currentUserId();
    const base = `/admin/api/books/${encodeURIComponent(bookID)}/bangumi`;
    const isCurrent = () => uid && uid === currentUserId() && seq === (typeof state === 'object' && state ? state.routeSeq : 0);
    const scoped = { headers: { 'X-FK115-User-Id': uid }, isCurrent };
    openModal({
      title: _t('选择 Bangumi 单卷'),
      maxWidth: '620px',
      anchored: true,
      stable: true,
      bodyHTML: `
        <div class="field" id="bkb-filter-field">
          <label for="bkb-filter">${esc(_t('筛选关联书籍'))}</label>
          <input id="bkb-filter" type="search" placeholder="${esc(_t('标题、卷号或关系'))}">
        </div>
        <button type="button" class="btn btn-sm" id="bkb-refresh">${esc(_t('刷新在线关联'))}</button>
        <p class="book-bangumi-status" id="bkb-status" role="status"></p>
        <div id="bkb-candidates"></div>`,
      footHTML: `<button type="button" class="book-bangumi-clear" id="bkb-clear" hidden>${esc(_t('清除当前卷匹配'))}</button>`,
      onMount: () => {
        const filter = document.getElementById('bkb-filter');
        const filterField = document.getElementById('bkb-filter-field');
        const list = document.getElementById('bkb-candidates');
        const status = document.getElementById('bkb-status');
        const refresh = document.getElementById('bkb-refresh');
        const clear = document.getElementById('bkb-clear');
        let candidates = [];
        let busy = false;
        let useLive = false;
        let seriesBound = seriesBangumiBound;
        let currentID = Number(selectedID || 0);

        const active = () => isCurrent() && list.isConnected;
        const normalized = (value) => String(value || '').normalize('NFKC').toLowerCase().trim();
        const setBusy = (value) => {
          busy = value;
          refresh.disabled = value || !seriesBound;
          clear.disabled = value;
          list.querySelectorAll('button[data-bkb-subject]').forEach((button) => {
            button.disabled = value;
          });
        };
        const save = async (candidate) => {
          if (busy || !active() || (candidate && !seriesBound)) return;
          const subjectID = Number(candidate?.subjectId || 0);
          setBusy(true);
          const method = subjectID ? 'PUT' : 'DELETE';
          try {
            const result = await api(`${base}/binding${subjectID && useLive ? '?live=1' : ''}`, {
              ...scoped, method, ...(subjectID ? { body: { subjectId: subjectID } } : {}),
            });
            if (!isCurrent()) return;
            if (active()) closeModal();
            bumpCoverVersion();
            const boundNSFW = Boolean(subjectID && (result?.isNsfw ?? candidate?.isNsfw));
            const visible = typeof opts.onSaved === 'function'
              ? await opts.onSaved(boundNSFW)
              : await renderBookDetail(bookID, { boundNSFW });
            if (visible && isCurrent()) toast(subjectID ? _t('已更新单卷 Bangumi 匹配') : _t('已清除当前卷匹配'));
          } catch (err) {
            if (active()) {
              status.textContent = err.message;
              toast(err.message, 'error');
            }
          } finally {
            if (active()) setBusy(false);
          }
        };
        const paint = () => {
          filterField.hidden = refresh.hidden = !seriesBound;
          clear.hidden = currentID <= 0;
          if (!seriesBound) {
            status.textContent = _t('所属系列未绑定 Bangumi，暂不支持重新选择关联书籍');
            list.innerHTML = '';
            return;
          }
          const query = normalized(filter.value).split(/\s+/).filter(Boolean);
          const visible = candidates.filter((item) => {
            const searchable = normalized([item.name, item.nameCn, item.relationLabel, item.relatedSeriesName].join(' '));
            return query.every((part) => searchable.includes(part));
          });
          const groups = [
            ['tankobon', _t('单行本')],
            ['related', _t('番外 / 前传 / 画集 / 其他关联书籍')],
            ['parent', _t('所属系列')],
          ];
          list.innerHTML = groups.map(([group, label]) => {
            const items = visible.filter((item) => item.group === group);
            if (!items.length) return '';
            return `<section class="book-bangumi-group">
              <h4>${esc(label)}</h4>
              ${items.map((item) => {
                const subjectID = Number(item.subjectId);
                const selected = item.selected || subjectID === currentID;
                const title = item.nameCn || item.name;
                const cover = bookSafeHttpURL(item.coverUrl);
                return `<button type="button" class="card book-bangumi-candidate" data-bkb-subject="${subjectID}"
                  aria-pressed="${Boolean(selected)}">
                  ${cover ? `<img src="${esc(cover)}" alt="" loading="lazy" referrerpolicy="no-referrer">` : ''}
                  <span class="book-bangumi-candidate-info">
                    <strong>${esc(title)}</strong>
                    ${item.name && item.name !== title ? `<span>${esc(item.name)}</span>` : ''}
                    ${item.relatedSeriesName ? `<span>${esc(item.relatedSeriesName)}</span>` : ''}
                    <span class="book-bangumi-candidate-labels">
                      <span class="badge">${esc(item.relationLabel || _t('关联书籍'))}</span>
                      ${item.isNsfw ? `<span class="badge badge-danger" title="${esc(_t('绑定此条目会将所属系列标记为 NSFW'))}">NSFW</span>` : ''}
                      ${item.date ? `<span>${esc(item.date)}</span>` : ''}
                      ${selected ? `<span class="badge badge-accent">${esc(_t('当前匹配'))}</span>` : ''}
                    </span>
                  </span>
                </button>`;
              }).join('')}
            </section>`;
          }).join('') || `<p class="book-bangumi-status">${esc(_t('没有符合条件的关联书籍'))}</p>`;
          list.querySelectorAll('button[data-bkb-subject]').forEach((button) => {
            button.disabled = busy;
            const candidate = visible.find((item) => Number(item.subjectId) === Number(button.getAttribute('data-bkb-subject')));
            if (candidate) button.onclick = () => save(candidate);
          });
        };
        const load = async (live = false) => {
          if (busy || !active()) return;
          setBusy(true);
          status.textContent = live ? _t('正在刷新在线关联…') : _t('正在读取关联书籍…');
          try {
            const data = await api(`${base}/candidates${live ? '?live=1' : ''}`, scoped);
            if (!active()) return;
            seriesBound = data.seriesBound;
            currentID = Number(data.currentSubjectId || 0);
            candidates = data.candidates || [];
            useLive = live;
            status.textContent = data.liveUnavailable ? _t('在线关联暂不可用，当前显示离线结果') : '';
            paint();
          } catch (err) {
            if (active()) status.textContent = err.message;
          } finally {
            if (active()) setBusy(false);
          }
        };
        if (!seriesBound) paint();
        clear.hidden = currentID <= 0;
        clear.onclick = () => save();
        refresh.onclick = () => load(true);
        filter.oninput = paint;
        return load();
      },
    });
  }

  async function renderBookDetail(bookID, { boundNSFW = false, silent = false, signal = null, throwOnAccessError = false, throwOnError = false } = {}) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const seq = (typeof state === 'object' && state ? state.routeSeq : 0);
    const reqSeq = (state.bookDetailReqSeq = (state.bookDetailReqSeq || 0) + 1);
    const uid = state.auth.userId || '';
    const pathname = location.pathname;
    const prevScrollX = silent && typeof window !== 'undefined' && typeof window.scrollX === 'number' ? window.scrollX : 0;
    const prevScrollY = silent && typeof window !== 'undefined' && typeof window.scrollY === 'number' ? window.scrollY : 0;
    if (!silent) {
      renderShell('libraries', `<div class="boot-splash" style="min-height:40vh"><div class="spinner"></div><p>${esc(_t('正在读取单册详情…'))}</p></div>`);
    }
    const isCurrent = () => reqSeq === state.bookDetailReqSeq && seq === (typeof state === 'object' && state ? state.routeSeq : 0) &&
      uid === currentUserId() && location.pathname === pathname;
    const opts = signal ? { isCurrent, signal } : { isCurrent };
    try {
      const detail = await api(`/admin/api/books/${encodeURIComponent(bookID)}/detail`, opts);
      if (!isCurrent()) return false;
      paintBookDetail(bookID, detail, []);
      if (isAdminUser()) {
        void api(`/admin/api/maintenance-jobs?targetType=book&targetId=${encodeURIComponent(bookID)}&limit=6`, opts)
          .then((jobs) => {
            const box = document.getElementById('book-maint-jobs');
            if (!isCurrent() || !box) return;
            box.innerHTML = renderMaintJobRows(jobs);
            bindMaintCancelButtons(box, () => pollBookMaint(bookID));
            if ((jobs || []).some((j) => j.status === 'queued' || j.status === 'running')) {
              schedulePoll(() => pollBookMaint(bookID), 1800, seq);
            }
          }).catch(() => {});
      }
      if (silent && typeof window !== 'undefined' && typeof window.scrollTo === 'function') {
        window.scrollTo(prevScrollX, prevScrollY);
      }
      return true;
    } catch (err) {
      if (reqSeq !== state.bookDetailReqSeq || seq !== (typeof state === 'object' && state ? state.routeSeq : 0) || (state.auth.userId || '') !== uid) return false;
      if (boundNSFW && !state.auth.showNsfw && (err.status === 404 || err.code === 'NOT_FOUND')) {
        toast(_t('已绑定 Bangumi。所属系列已标记为 NSFW，在当前显示设置下已隐藏。'));
        navigate('/libraries');
        return false;
      }
      if (throwOnError || (throwOnAccessError && typeof isAccessRevokedError === 'function' && isAccessRevokedError(err))) throw err;
      if (!silent) {
        document.title = 'MangaAlpha';
        const content = document.getElementById('page-content');
        if (content) {
          content.innerHTML = `<section class="section"><div class="empty-box">${esc(_t('无法加载该单册：{msg}', { msg: err.message }))} <a href="/" data-nav class="btn btn-sm">${esc(_t('返回书架首页'))}</a></div></section>`;
        } else {
          toast(err.message, 'error');
        }
      }
      return false;
    }
  }

  function paintBookDetail(bookID, detail, jobs) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    closeActionMenu();
    const rawBook = detail.book || {};
    const b = typeof mergePendingBookProgress === 'function' ? mergePendingBookProgress(rawBook) : rawBook;
    const meta = b.metadata || {};
    if (!detail.rawBookMeta) detail.rawBookMeta = {};
    const rawBookMeta = detail.rawBookMeta;
    const rp = b.readProgress;
    const pgCount = (b.media && b.media.pagesCount) || 0;
    const epubLayout = String(detail.epubLayout || b.epubLayout || '').trim();
    const epubModeOverride = String(detail.epubModeOverride || b.epubModeOverride || '').trim();
    const fileDownloadUrl = String(detail.fileDownloadUrl || b.fileDownloadUrl || '').trim();
    const isNonComicEPUB = epubLayout === 'reflow' || epubLayout === 'drm';
    const canToggleEPUBMode = Boolean(fileDownloadUrl && epubLayout !== 'drm');
    const inProgress = rp && !rp.completed && rp.page > 0;
    const startPg = inProgress ? rp.page : 1;
    const resetAction = inProgress ? actionMenuItem(_t('重置未读'), 'id="bk-mark-unread"') : '';
    const admin = Boolean(isAdminUser() || (state.auth && state.auth.isAdmin === undefined && state.auth.role === 'admin'));
    const bookTitle = (meta.title || '').trim() || b.name || _t('单册详情');
    const epubBadgeHTML = epubLayout === 'reflow'
      ? `<span class="badge badge-warn" data-epub-badge="reflow">${esc(_t('EPUB · 文本'))}</span>`
      : epubLayout === 'drm'
        ? '<span class="badge badge-danger" data-epub-badge="drm">EPUB · DRM</span>'
        : '';
    const epubNoticeHTML = epubLayout === 'reflow'
      ? `<div class="epub-notice" id="book-epub-notice" role="status"><span>${esc(_t('该文件为文字排版型 EPUB，不支持在线按页看图，可下载原文件或通过 Kobo 无线同步阅读。'))}</span></div>`
      : epubLayout === 'drm'
        ? `<div class="epub-notice is-drm" id="book-epub-notice" role="status"><span>${esc(_t('该 EPUB 受 DRM 保护，暂不支持在线解析阅读，可下载原文件。'))}</span></div>`
        : '';
    const bookPrimaryActionHTML = isNonComicEPUB
      ? (fileDownloadUrl ? `<a href="${esc(fileDownloadUrl)}" download class="btn btn-primary" id="bk-download-epub">${esc(_t('下载 EPUB'))}</a>` : '')
      : `<a href="/reader/series/${encodeURIComponent(detail.seriesId)}/book/${encodeURIComponent(bookID)}?page=${startPg}" class="btn btn-primary">
              ▶ ${esc(inProgress ? _t('继续阅读（第 {page} 页）', { page: rp.page }) : _t('立即在线阅读'))}
            </a>${fileDownloadUrl ? `<a href="${esc(fileDownloadUrl)}" download class="btn" id="bk-download-epub">${esc(_t('下载 EPUB'))}</a>` : ''}`;
    const displayIndexStatus = detail.indexStatus || (epubLayout === 'reflow' ? _t('文本排版') : epubLayout === 'drm' ? _t('DRM 受保护') : '—');
    const ciMeta = comicInfoStatusMeta(rawBookMeta.comicInfoStatus);
    const authors = Array.isArray(meta.authors) ? meta.authors : [];
    const tags = Array.isArray(meta.tags) ? meta.tags : [];
    const safeLinks = (Array.isArray(meta.links) ? meta.links : [])
      .map((l) => ({ label: (l && l.label) || (l && l.url) || _t('链接'), url: bookSafeHttpURL(l && l.url) }))
      .filter((l) => l.url);
    const bgmProtectedTip = _t('若打开提示“数据库中没有查询您所指定的条目”，说明该条目在 Bangumi 网页端受登录保护，请先在浏览器登录 bgm.tv 账号后再访问');
    document.title = `${bookTitle} · MangaAlpha`;

    const content = document.getElementById('page-content');
    if (!content) return;

    content.innerHTML = `
      <div style="margin-bottom:12px;font-size:13px;color:var(--text-muted);overflow-wrap:anywhere;word-break:break-word">
        <a href="/series/${encodeURIComponent(detail.seriesId)}" data-nav data-nav-back style="color:var(--accent)">${esc(b.oneshot ? _t('← 返回作品：{title}', { title: detail.seriesTitle || detail.originalSeries }) : _t('← 返回系列：{title}', { title: detail.seriesTitle || detail.originalSeries }))}</a>
      </div>

      <div id="book-retained-banner"></div>

      <section class="detail-hero">
        <div class="detail-cover-col">
          <div class="detail-cover-frame">
            <img id="book-cover-img" src="${coverThumbURL('books', bookID)}" alt="${esc(bookTitle)}">
          </div>
          ${admin ? `<button type="button" class="btn btn-sm" id="bk-manage-cover">${esc(_t('管理封面'))}</button>` : ''}
        </div>

        <div class="detail-main">
          <div class="detail-badges">
            <span class="badge">${esc(detail.libraryName)}</span>
            <span class="badge">${esc(providerLabel(detail.providerType, detail.webdavAccountName))}</span>
            <span class="badge badge-accent">${esc(detail.archiveType)}</span>
            ${epubBadgeHTML}
            ${epubModeOverride === 'force_images' ? `<span class="badge badge-accent" data-epub-mode-badge="force_images">${esc(_t('强制按图片页提取'))}</span>` : ''}
            ${rp && rp.completed
              ? `<span class="badge badge-success">${esc(_t('已读完'))}</span>`
              : rp && rp.page > 0
                ? `<span class="badge badge-accent">${esc(pgCount > 0 ? _t('阅读中 · 第 {page} / {total} 页', { page: rp.page, total: pgCount }) : _t('阅读中 · 第 {page} 页', { page: rp.page }))}</span>`
                : `<span class="badge">${esc(_t('未读'))}</span>`}
            ${b._pendingSync ? `<span class="badge badge-warn" data-pending-sync-book="${esc(bookID)}">${esc(_t('待同步'))}</span>` : ''}
            ${detail.encrypted
              ? `<span class="badge ${detail.unlocked ? 'badge-success' : 'badge-warn'}">${esc(detail.unlocked ? _t('加密归档 · 已解锁') : _t('加密归档 · 未解锁'))}</span>`
              : ''}
            <span class="badge ${ciMeta.cls}">${esc(ciMeta.label)}</span>
            ${rawBookMeta.seriesGroup ? `<span class="badge" title="${esc(_t('来自 ComicInfo SeriesGroup'))}">${esc(_t('分组：{val}', { val: rawBookMeta.seriesGroup }))}</span>` : ''}
            ${rawBookMeta.storyArc ? `<span class="badge" title="${esc(_t('来自 ComicInfo StoryArc'))}">${esc(_t('故事线：{val}', { val: `${rawBookMeta.storyArc}${rawBookMeta.storyArcNumber ? ` #${rawBookMeta.storyArcNumber}` : ''}` }))}</span>` : ''}
            ${Number(rawBookMeta.bgmSubjectId || 0) > 0 ? `<a href="https://bgm.tv/subject/${Number(rawBookMeta.bgmSubjectId)}" target="_blank" rel="noopener noreferrer" class="badge badge-bgm" title="${esc(bgmProtectedTip)}">Bangumi #${Number(rawBookMeta.bgmSubjectId)} ↗</a>` : ''}
            ${rawBookMeta.extSourceId && rawBookMeta.extEntryId ? `<span class="badge badge-accent">${esc(_t('扩展源 #{id}', { id: rawBookMeta.extEntryId }))}</span>` : ''}
          </div>

          <h1>${esc(bookTitle)}</h1>
          <div class="detail-orig">
            ${b.name && b.name !== bookTitle ? `<div>${esc(_t('原始文件名：'))}<strong>${esc(b.name)}</strong></div>` : ''}
            <div>${esc(b.oneshot ? _t('所属作品：') : _t('所属系列：'))}<a href="/series/${encodeURIComponent(detail.seriesId)}" data-nav style="color:var(--accent)">${esc(detail.seriesTitle || detail.originalSeries || '')}</a></div>
            <div>${esc(_t('所属书库：'))}<strong>${esc(detail.libraryName)}</strong>（${esc(providerLabel(detail.providerType, detail.webdavAccountName))}）</div>
            <div>${esc(_t('相对路径：'))}${esc(detail.relativePath)}</div>
          </div>

          <div class="book-meta-facts">
            <div class="book-meta-fact">
              <div class="book-meta-fact-label">${esc(_t('卷号'))}</div>
              <div class="book-meta-fact-val">${esc(meta.number || '—')}</div>
            </div>
            <div class="book-meta-fact">
              <div class="book-meta-fact-label">${esc(_t('排序值 (numberSort)'))}</div>
              <div class="book-meta-fact-val">${meta.numberSort != null ? esc(String(meta.numberSort)) : '—'}${rawBookMeta.numberSortExplicit ? ` <span class="badge badge-accent">${esc(_t('自定义'))}</span>` : ''}</div>
            </div>
            <div class="book-meta-fact">
              <div class="book-meta-fact-label">${esc(_t('发售日'))}</div>
              <div class="book-meta-fact-val">${esc(meta.releaseDate || '—')}</div>
            </div>
            <div class="book-meta-fact">
              <div class="book-meta-fact-label">ISBN</div>
              <div class="book-meta-fact-val">${esc(meta.isbn || '—')}</div>
            </div>
          </div>

          ${Array.isArray(detail.unionSources) && detail.unionSources.length > 0 ? `
            <div class="union-source-box">
              <div style="font-weight:600">${esc(_t('联合库多副本来源（读取失败时按优先级自动回退）'))}</div>
              ${detail.unionSources.map((src, idx) => {
                const isActiveLayer = src.active !== undefined ? Boolean(src.active) : idx === 0;
                return `
                <div style="display:flex;flex-wrap:wrap;align-items:center;gap:8px">
                  <span class="badge ${isActiveLayer ? 'badge-success' : ''}">${esc(isActiveLayer ? _t('生效层 #{n}', { n: idx + 1 }) : _t('备用层 #{n}', { n: idx + 1 }))}</span>
                  <strong>${esc(src.sourceLibraryName)}</strong>
                  <span style="color:var(--text-muted)">${esc(providerLabel(src.providerType, src.webdavAccountName))} · ${fmtBytes(src.sourceSize)}</span>
                </div>`;
              }).join('')}
            </div>` : ''}

          ${epubNoticeHTML}
          <div class="detail-cta" style="margin-top:16px">
            ${bookPrimaryActionHTML}
            ${detail.previousBookId ? `<a href="/book/${encodeURIComponent(detail.previousBookId)}" data-nav class="btn">${esc(_t('← 上一卷'))}</a>` : ''}
            ${detail.nextBookId ? `<a href="/book/${encodeURIComponent(detail.nextBookId)}" data-nav class="btn">${esc(_t('下一卷 →'))}</a>` : ''}
            <button type="button" class="btn" id="bk-add-readlist">${esc(_t('+ 阅读列表'))}</button>
            ${detail.encrypted ? `<button type="button" class="btn" id="bk-unlock-archive">${esc(detail.unlocked ? _t('重新解锁归档') : _t('解锁加密归档'))}</button>` : ''}
            ${rp?.completed
              ? `<button type="button" class="btn" id="bk-mark-unread">${esc(_t('标为未读'))}</button>`
              : `<button type="button" class="btn" id="bk-mark-read">${esc(_t('标为已读'))}</button>`}
            ${admin ? renderActionMenu(_t('管理 ▾'), `
              <div class="action-menu-group-label">${esc(_t('元数据'))}</div>
              ${actionMenuItem(_t('编辑卷元数据'), 'id="bk-edit-meta"')}
              ${detail.seriesBangumiBound || Number(rawBookMeta.bgmSubjectId || 0) > 0
                ? actionMenuItem(detail.seriesBangumiBound ? _t('选择 Bangumi 单卷') : _t('管理单卷 Bangumi 匹配'), 'id="bk-bind-bangumi"')
                : ''}
              ${actionMenuItem(_t('读取 ComicInfo.xml'), 'id="bk-refresh-comicinfo"')}
              <div class="action-menu-divider"></div>
              <div class="action-menu-group-label">${esc(_t('归档索引'))}</div>
              ${actionMenuItem(_t('生成归档索引'), 'id="bk-idx-build"')}
              ${actionMenuItem(_t('强制重建归档索引'), 'id="bk-idx-force"')}
              ${canToggleEPUBMode ? actionMenuItem(
                epubModeOverride === 'force_images' ? _t('恢复自动判定') : _t('按图片页提取'),
                `id="bk-epub-mode-toggle" data-epub-next-mode="${epubModeOverride === 'force_images' ? 'auto' : 'force_images'}"`,
              ) : ''}
              ${resetAction ? `<div class="action-menu-divider"></div>${resetAction}` : ''}
            `, _t('管理'), '') : resetAction ? renderActionMenu('⋯', resetAction, _t('阅读状态操作'), '') : ''}
          </div>
          <div id="book-readlists-bar" class="chip-group" style="display:none;margin-top:12px"></div>

          ${meta.summary ? `<p class="detail-summary">${esc(meta.summary)}</p>` : ''}

          ${authors.length > 0 ? `
            <div class="chip-group">
              <span style="font-size:12px;color:var(--text-muted)">${esc(_t('作者：'))}</span>
              ${authors.map((a) => `<a href="/libraries?author=${encodeURIComponent(a.name)}" data-nav class="chip">${esc(a.name)}${a.role && a.role !== 'writer' ? ` (${esc(a.role)})` : ''}</a>`).join('')}
            </div>` : ''}

          ${tags.length > 0 ? `
            <div class="chip-group">
              <span style="font-size:12px;color:var(--text-muted)">${esc(_t('标签：'))}</span>
              ${tags.map((t) => `<a href="/libraries?tag=${encodeURIComponent(t)}" data-nav class="chip"># ${esc(t)}</a>`).join('')}
            </div>` : ''}

          ${safeLinks.length > 0 ? `
            <div class="chip-group">
              <span style="font-size:12px;color:var(--text-muted)">${esc(_t('链接：'))}</span>
              ${safeLinks.map((l) => `<a href="${esc(l.url)}" target="_blank" rel="noopener noreferrer" class="chip">${esc(l.label)} ↗</a>`).join('')}
            </div>` : ''}

          <div class="stat-grid" style="margin-top:18px">
            <div class="stat-box"><div class="k">${esc(_t('文件大小'))}</div><div class="v" style="font-size:17px">${esc(b.size)}</div></div>
            <div class="stat-box"><div class="k">${esc(isNonComicEPUB ? _t('排版 / 索引状态') : _t('页数 / 索引状态'))}</div><div class="v" style="font-size:15px">${esc(displayIndexStatus)}${detail.indexDuration ? ` (${esc(detail.indexDuration)})` : ''}</div></div>
            <div class="stat-box"><div class="k">${esc(_t('真实下载速度'))}</div><div class="v" style="font-size:15px">${esc(detail.downloadSpeed)}${detail.downloadBytes ? ` · ${esc(detail.downloadBytes)}` : ''}</div></div>
            ${detail.inferred ? `<div class="stat-box"><div class="k">${esc(_t('推断加载进度'))}</div><div class="v" style="font-size:14px">${esc(_t('最近 {val}', { val: detail.inferred.last }))}<br>${esc(_t('最大 {val}', { val: detail.inferred.max }))}</div></div>` : ''}
          </div>

          ${admin ? `<div id="book-maint-jobs">${renderMaintJobRows(jobs)}</div>` : ''}
        </div>
      </section>
    `;

    document.getElementById('bk-add-readlist').onclick = () => {
      openAddBookToReadListModal(bookID, bookTitle, () => loadBookReadListsBar(bookID), { libraryId: b.libraryId || detail.library?.id || '' });
    };
    loadBookReadListsBar(bookID);
    if (typeof loadDetailRetainedBanner === 'function') {
      const bookSeq = (typeof state === 'object' && state ? (state.routeSeq || 0) : 0);
      const bookUid = currentUserId();
      const bookPath = location.pathname;
      loadDetailRetainedBanner('book', bookID, {
        containerId: 'book-retained-banner',
        isCurrent: () => ((typeof state === 'object' && state ? (state.routeSeq || 0) : 0)) === bookSeq &&
          currentUserId() === bookUid && location.pathname === bookPath,
        onRestored: () => renderBookDetail(bookID, { silent: true }),
      });
    }
    const unlockBookBtn = document.getElementById('bk-unlock-archive');
    if (unlockBookBtn) {
      unlockBookBtn.onclick = () => {
        if (typeof openBookUnlockModal === 'function') {
          openBookUnlockModal(bookID, bookTitle, {
            unlocked: Boolean(detail.unlocked),
            onUnlocked: () => renderBookDetail(bookID),
          });
        }
      };
    }
    const markBookReadBtn = document.getElementById('bk-mark-read');
    if (markBookReadBtn) markBookReadBtn.onclick = async () => {
      const activeUid = currentUserId();
      if (typeof clearPendingProgressForBook === 'function') {
        clearPendingProgressForBook(activeUid, bookID);
      }
      try {
        await api(`/api/v1/books/${encodeURIComponent(bookID)}/read-progress`, { method: 'PATCH', body: { completed: true } });
        if (typeof clearPendingProgressForBook === 'function') {
          clearPendingProgressForBook(activeUid, bookID);
        }
        renderBookDetail(bookID);
      } catch (err) { toast(err.message, 'error'); }
    };
    const markBookUnreadBtn = document.getElementById('bk-mark-unread');
    if (markBookUnreadBtn) markBookUnreadBtn.onclick = async () => {
      const activeUid = currentUserId();
      if (typeof clearPendingProgressForBook === 'function') {
        clearPendingProgressForBook(activeUid, bookID);
      }
      try {
        await api(`/api/v1/books/${encodeURIComponent(bookID)}/read-progress`, { method: 'DELETE' });
        if (typeof clearPendingProgressForBook === 'function') {
          clearPendingProgressForBook(activeUid, bookID);
        }
        renderBookDetail(bookID);
      } catch (err) { toast(err.message, 'error'); }
    };
    if (admin) {
      const coverImg = document.getElementById('book-cover-img');
      const manageCover = document.getElementById('bk-manage-cover');
      manageCover.onclick = () => {
        if (!manageCover.disabled) openBookCoverModal(bookID, bookTitle, rawBookMeta, coverImg, manageCover);
      };
      const editBookMetaBtn = document.getElementById('bk-edit-meta');
      if (editBookMetaBtn) {
        editBookMetaBtn.onclick = () => openBookMetadataEditModal(bookID, detail);
      }
      const bindBangumiBtn = document.getElementById('bk-bind-bangumi');
      if (bindBangumiBtn) {
        bindBangumiBtn.onclick = () => openBookBangumiModal(bookID, detail.seriesBangumiBound, rawBookMeta.bgmSubjectId);
      }
      const refreshCiBtn = document.getElementById('bk-refresh-comicinfo');
      if (refreshCiBtn) {
        refreshCiBtn.onclick = async () => {
          refreshCiBtn.disabled = true;
          refreshCiBtn.textContent = _t('读取中…');
          try {
            const res = await api(`/admin/api/books/${encodeURIComponent(bookID)}/comicinfo/refresh`, {
              method: 'POST',
              body: { force: true },
            });
            const status = res && res.status;
            const msgMap = {
              parsed: _t('已从归档解析 ComicInfo.xml'),
              absent: _t('归档内未找到 ComicInfo.xml'),
              skipped_solid: _t('固实 RAR 归档已跳过 ComicInfo 解析'),
              skipped_encrypted: _t('加密归档已跳过 ComicInfo 解析'),
              skipped_unsupported: _t('当前归档格式暂不支持 ComicInfo 解析'),
            };
            toast(msgMap[status] || _t('ComicInfo 刷新完成'));
            renderBookDetail(bookID);
          } catch (err) {
            if (refreshCiBtn.isConnected) {
              refreshCiBtn.disabled = false;
              refreshCiBtn.textContent = _t('读取 ComicInfo.xml');
            }
            toast(err.message, 'error');
          }
        };
      }
      const startBookIdx = async (force) => {
        const seq = (typeof state === 'object' && state ? state.routeSeq : 0);
        const uid = currentUserId();
        try {
          await api('/admin/api/maintenance-jobs', { method: 'POST', body: { operation: 'book_index', bookId: bookID, force } });
          if (seq !== (typeof state === 'object' && state ? state.routeSeq : 0) || uid !== currentUserId()) return;
          toast(_t('归档索引任务已提交'));
          navigate('/admin?tab=jobs&section=maint');
        } catch (err) { toast(err.message, 'error'); }
      };
      const btnBuild = document.getElementById('bk-idx-build');
      const btnForce = document.getElementById('bk-idx-force');
      if (btnBuild) btnBuild.onclick = () => startBookIdx(false);
      if (btnForce) btnForce.onclick = () => startBookIdx(true);
      const epubModeBtn = document.getElementById('bk-epub-mode-toggle');
      if (epubModeBtn) {
        epubModeBtn.onclick = async () => {
          const seq = (typeof state === 'object' && state ? state.routeSeq : 0);
          const uid = currentUserId();
          const nextMode = epubModeBtn.getAttribute('data-epub-next-mode') === 'auto' ? 'auto' : 'force_images';
          const prevLabel = epubModeBtn.textContent;
          epubModeBtn.disabled = true;
          epubModeBtn.textContent = _t('处理中…');
          try {
            const res = await api(`/admin/api/books/${encodeURIComponent(bookID)}/epub-mode`, {
              method: 'POST',
              headers: { 'X-FK115-User-Id': uid },
              body: { mode: nextMode },
            });
            if (seq !== (typeof state === 'object' && state ? state.routeSeq : 0) || uid !== currentUserId()) return;
            if (typeof bumpCoverVersion === 'function') bumpCoverVersion();
            toast(nextMode === 'force_images'
              ? (res && Number(res.pageCount || 0) > 0 ? _t('已切换为按图片页提取（共 {n} 页）', { n: res.pageCount }) : _t('已切换为按图片页提取'))
              : _t('已恢复自动判定'));
            renderBookDetail(bookID);
          } catch (err) {
            if (epubModeBtn.isConnected) {
              epubModeBtn.disabled = false;
              epubModeBtn.textContent = prevLabel;
            }
            toast(err.message, 'error');
          }
        };
      }
      bindMaintCancelButtons(content, () => pollBookMaint(bookID));
      if (jobs.some((j) => j.status === 'queued' || j.status === 'running')) {
        schedulePoll(() => pollBookMaint(bookID), 1800, (typeof state === 'object' && state ? (state.routeSeq || 0) : 0));
      }
    }
  }

  // Guard book maintenance polling with routeSeq + X-FK115-User-Id so route or user switches
  // cannot overwrite a newer view or bump cover versions across accounts.
  async function pollBookMaint(bookID) {
    const pathname = location.pathname;
    const routeBookID = pathname.match(/^\/books?\/([^/]+)$/)?.[1];
    if (routeBookID !== encodeURIComponent(bookID) && routeBookID !== bookID) return;
    const seq = (typeof state === 'object' && state ? state.routeSeq : 0);
    const uid = currentUserId();
    const isCurrent = () => uid && seq === (typeof state === 'object' && state ? state.routeSeq : 0) && pathname === location.pathname && uid === currentUserId();
    if (!isCurrent()) return;
    const opts = { headers: { 'X-FK115-User-Id': uid }, isCurrent };
    try {
      const jobs = await api(`/admin/api/maintenance-jobs?targetType=book&targetId=${encodeURIComponent(bookID)}&limit=6`, opts);
      if (!isCurrent()) return;
      const box = document.getElementById('book-maint-jobs');
      if (box) {
        box.innerHTML = renderMaintJobRows(jobs || []);
        bindMaintCancelButtons(box, () => pollBookMaint(bookID));
      }
      if ((jobs || []).some((j) => j.status === 'queued' || j.status === 'running')) {
        schedulePoll(() => pollBookMaint(bookID), 1800, seq);
      } else {
        stopPolling(seq);
        const detail = await api(`/admin/api/books/${encodeURIComponent(bookID)}/detail`, opts);
        if (!isCurrent()) return;
        bumpCoverVersion();
        paintBookDetail(bookID, detail, jobs || []);
      }
    } catch (_) { if (isCurrent()) stopPolling(seq); }
  }

  // --- Retained User Records Vault Card & Detail Restore Banner ---
  // Kept in 25-detail-modals-book.js to keep 40-admin-scrape-jobs-settings-users.js within the
  // 3000-line modular budget while sharing helpers across settings & detail views.
  function renderRetainedItemBadgesHTML(item) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const badges = [];
    const progUsers = Number(item.progressUserCount || 0);
    if (item.hasProgress || progUsers > 0) {
      badges.push(`<span class="badge badge-accent">${esc(progUsers > 0 ? _t('阅读进度 {n} 账号', { n: progUsers }) : _t('阅读进度'))}</span>`);
    }
    if (item.hasManualMeta) {
      badges.push(`<span class="badge badge-bgm">${esc(_t('手工元数据'))}</span>`);
    }
    if (item.hasCustomCover) {
      badges.push(`<span class="badge badge-warn">${esc(_t('自定义封面'))}</span>`);
    }
    const colCount = Number(item.collectionCount || 0);
    const rlCount = Number(item.readListCount || 0);
    if (colCount > 0) {
      badges.push(`<span class="badge">${esc(_t('收藏夹 {n}', { n: colCount }))}</span>`);
    }
    if (rlCount > 0) {
      badges.push(`<span class="badge">${esc(_t('阅读列表 {n}', { n: rlCount }))}</span>`);
    }
    if (badges.length === 0 && item.hasCollections) {
      badges.push(`<span class="badge">${esc(_t('收藏·书单'))}</span>`);
    }
    return badges.join(' ');
  }

  function renderRetainedMatchCellHTML(item) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const mt = item.matchedTarget;
    const isBook = item.recordKind === 'book';
    const targetSeriesId = (mt && mt.seriesId) || item.matchedSeriesId || '';
    const targetBookId = (mt && mt.bookId) || item.matchedBookId || '';
    const targetLib = (mt && mt.libraryName) || item.matchedLibraryName || '';
    if (isBook && targetBookId) {
      const href = `/book/${encodeURIComponent(targetBookId)}`;
      const label = (mt && mt.name) || item.origFileName || item.origName || targetBookId;
      return `<div class="retained-match-hit"><a href="${href}" data-nav class="retained-match-link">${esc(_t('已匹配：{label}', { label }))}</a>${targetLib ? `<div style="font-size:11.5px;color:var(--text-muted)">${esc(targetLib)}</div>` : ''}</div>`;
    }
    if (!isBook && targetSeriesId) {
      const href = `/series/${encodeURIComponent(targetSeriesId)}`;
      const label = (mt && mt.name) || item.origName || targetSeriesId;
      return `<div class="retained-match-hit"><a href="${href}" data-nav class="retained-match-link">${esc(_t('已匹配：{label}', { label }))}</a>${targetLib ? `<div style="font-size:11.5px;color:var(--text-muted)">${esc(targetLib)}</div>` : ''}</div>`;
    }
    return `<span style="font-size:12px;color:var(--text-muted)">${esc(_t('暂未匹配'))}</span>`;
  }

  function renderAdminRetainedRecordsInnerHTML(data, query, loading, errMsg) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const items = (data && Array.isArray(data.items)) ? data.items : [];
    const total = Number((data && data.total) || 0);
    const matchedCount = Number((data && data.matchedCount) || 0);
    const page = Number((data && data.page) || 0);
    const size = Number((data && data.size) || 20);
    const totalPages = Math.max(1, Math.ceil(total / size));
    return `
      <div class="section-head" style="flex-wrap:wrap;gap:8px;margin-bottom:8px">
        <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">
          <h3 style="margin:0">${esc(_t('已移除作品与单卷的用户历史记录'))}</h3>
          ${!loading ? `<span class="badge">${esc(_t('共 {n} 条', { n: total }))}</span>` : ''}
          ${!loading && matchedCount > 0 ? `<span class="badge badge-success">${esc(_t('可恢复 {n} 条', { n: matchedCount }))}</span>` : ''}
        </div>
        <div style="display:flex;gap:8px;flex-wrap:wrap">
          ${matchedCount > 0 ? `<button type="button" class="btn btn-sm btn-primary" id="retained-restore-all-matched">${esc(_t('一键恢复全部已匹配项 ({n})', { n: matchedCount }))}</button>` : ''}
          ${total > 0 ? `<button type="button" class="btn btn-sm" id="retained-clear-all">${esc(_t('全部清空'))}</button>` : ''}
        </div>
      </div>
      <p style="font-size:12.5px;color:var(--text-secondary);margin-top:0">${esc(_t('当文件被移出目录、重命名或删除书库时，含阅读进度、人工编辑/锁定元数据、自定义封面或收藏/书单归属的记录会自动暂存于此，避免误删丢失；纯未读白板文件不入库。重新扫入后可一键还原。'))}</p>
      <form class="retained-toolbar" id="retained-search-form">
        <input type="search" id="retained-search-input" placeholder="${esc(_t('搜索原作品名、文件名或原书库…'))}" value="${esc(query || '')}">
        <button type="submit" class="btn btn-sm" id="retained-search-btn">${esc(_t('搜索'))}</button>
        ${query ? `<button type="button" class="btn btn-sm" id="retained-search-clear">${esc(_t('重置'))}</button>` : ''}
      </form>
      ${loading ? `<div class="empty-box" style="padding:18px">${esc(_t('正在加载历史记录…'))}</div>`
        : errMsg ? `<div class="empty-box" style="padding:18px">${esc(_t('加载失败：{msg}', { msg: errMsg }))}</div>`
          : items.length === 0 ? `<div class="empty-box" style="padding:18px">${esc(query ? _t('未找到匹配的历史记录。') : _t('暂无已移除的用户历史记录。'))}</div>`
            : `
        <div class="table-wrap"><table class="data-table">
          <thead><tr><th>${esc(_t('原作品 / 卷名'))}</th><th>${esc(_t('原书库'))}</th><th>${esc(_t('保留项'))}</th><th>${esc(_t('匹配状态'))}</th><th>${esc(_t('移除时间'))}</th><th>${esc(_t('操作'))}</th></tr></thead>
          <tbody>
            ${items.map((item) => {
              const isBook = item.recordKind === 'book';
              const hasMatch = Boolean((isBook ? item.matchedBookId : item.matchedSeriesId) || item.matchedTarget);
              return `
              <tr>
                <td style="min-width:160px;overflow-wrap:anywhere">
                  <span class="badge" style="margin-right:4px">${esc(isBook ? _t('单卷') : _t('作品'))}</span>
                  <strong>${esc(item.origName || item.origFileName || item.id)}</strong>
                  ${isBook && item.origFileName && item.origFileName !== item.origName ? `<div style="font-size:11.5px;color:var(--text-muted)">${esc(item.origFileName)}</div>` : ''}
                </td>
                <td style="font-size:12px;color:var(--text-secondary)">${esc(item.origLibraryName || '—')}</td>
                <td><div style="display:flex;flex-wrap:wrap;gap:4px">${renderRetainedItemBadgesHTML(item)}</div></td>
                <td>${renderRetainedMatchCellHTML(item)}</td>
                <td style="font-size:12px;color:var(--text-muted);white-space:nowrap">${fmtTime(item.deletedAt)}</td>
                <td style="white-space:nowrap">
                  <button type="button" class="btn btn-sm ${hasMatch ? 'btn-primary' : ''}" data-retained-restore="${esc(item.id)}" ${hasMatch ? '' : `disabled title="${esc(_t('当前书库中未检测到可匹配作品'))}"`}>${esc(_t('恢复'))}</button>
                  <button type="button" class="btn btn-sm" data-retained-del="${esc(item.id)}">${esc(_t('彻底删除'))}</button>
                </td>
              </tr>`;
            }).join('')}
          </tbody>
        </table></div>
        ${totalPages > 1 ? `
          <div style="display:flex;align-items:center;justify-content:space-between;gap:8px;margin-top:10px;font-size:12.5px;color:var(--text-secondary)">
            <span>${esc(_t('第 {page} / {totalPages} 页（共 {total} 条）', { page: page + 1, totalPages, total }))}</span>
            <div style="display:flex;gap:6px">
              <button type="button" class="btn btn-sm" id="retained-page-prev" ${page <= 0 ? 'disabled' : ''}>${esc(_t('上一页'))}</button>
              <button type="button" class="btn btn-sm" id="retained-page-next" ${page + 1 >= totalPages ? 'disabled' : ''}>${esc(_t('下一页'))}</button>
            </div>
          </div>` : ''}
      `}
    `;
  }

  function renderAdminRetainedRecordsCardHTML() {
    return `<div class="card" id="admin-retained-records-card">${renderAdminRetainedRecordsInnerHTML(null, '', true, '')}</div>`;
  }

  function bindAdminRetainedRecordsCard(body, isStillCurrent) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const card = (body && typeof body.querySelector === 'function' ? body.querySelector('#admin-retained-records-card') : null)
      || document.getElementById('admin-retained-records-card');
    if (!card) return;
    let currentQuery = '';
    let currentPage = 0;
    let fetchSeq = 0;
    const pageSize = 20;
    const active = () => card.isConnected !== false && (typeof isStillCurrent !== 'function' || isStillCurrent());

    const load = async (q, page) => {
      const mySeq = ++fetchSeq;
      currentQuery = q;
      currentPage = page;
      const params = new URLSearchParams();
      if (q) params.set('q', q);
      params.set('page', String(page));
      params.set('size', String(pageSize));
      try {
        const data = await api(`/admin/api/retained-records?${params.toString()}`);
        if (mySeq !== fetchSeq || !active()) return;
        card.innerHTML = renderAdminRetainedRecordsInnerHTML(data, currentQuery, false, '');
        attach();
      } catch (err) {
        if (mySeq !== fetchSeq || !active()) return;
        card.innerHTML = renderAdminRetainedRecordsInnerHTML(null, currentQuery, false, (err && err.message) || _t('请求失败'));
        attach();
      }
    };

    const attach = () => {
      const searchForm = card.querySelector('#retained-search-form');
      if (searchForm) {
        searchForm.onsubmit = (e) => {
          e.preventDefault();
          const input = card.querySelector('#retained-search-input');
          void load(String((input && input.value) || '').trim(), 0);
        };
      }
      const searchClear = card.querySelector('#retained-search-clear');
      if (searchClear) {
        searchClear.onclick = () => void load('', 0);
      }
      const prevBtn = card.querySelector('#retained-page-prev');
      if (prevBtn) prevBtn.onclick = () => void load(currentQuery, Math.max(0, currentPage - 1));
      const nextBtn = card.querySelector('#retained-page-next');
      if (nextBtn) nextBtn.onclick = () => void load(currentQuery, currentPage + 1);

      const restoreAllBtn = card.querySelector('#retained-restore-all-matched');
      if (restoreAllBtn) {
        restoreAllBtn.onclick = async () => {
          if (restoreAllBtn.disabled) return;
          if (!(await confirmModal(_t('确认一键恢复全部已匹配的历史记录？（保留目标上更新的阅读进度，恢复后对应暂存记录将自动核销）'), { title: _t('一键恢复历史记录'), confirmText: _t('确认恢复'), danger: false }))) return;
          if (!active()) return;
          restoreAllBtn.disabled = true;
          restoreAllBtn.textContent = _t('恢复中…');
          try {
            const res = await api('/admin/api/retained-records/restore-matched', { method: 'POST' });
            if (!active()) return;
            if (typeof bumpCoverVersion === 'function') bumpCoverVersion();
            toast(_t('已恢复 {n} 条历史记录', { n: Number((res && res.restoredCount) || 0) }));
            void load(currentQuery, 0);
          } catch (err) {
            if (active()) {
              restoreAllBtn.disabled = false;
              toast((err && err.message) || _t('批量恢复失败'), 'error');
            }
          }
        };
      }

      const clearAllBtn = card.querySelector('#retained-clear-all');
      if (clearAllBtn) {
        clearAllBtn.onclick = async () => {
          if (clearAllBtn.disabled) return;
          if (!(await confirmModal(_t('确认彻底清空全部暂存的历史记录？此操作不可撤销，关联的孤儿自定义封面文件也将一并清理。'), { title: _t('清空历史记录'), confirmText: _t('确认清空') }))) return;
          if (!active()) return;
          clearAllBtn.disabled = true;
          try {
            await api('/admin/api/retained-records', { method: 'DELETE' });
            if (!active()) return;
            toast(_t('已清空全部历史记录'));
            void load('', 0);
          } catch (err) {
            if (active()) {
              clearAllBtn.disabled = false;
              toast((err && err.message) || _t('清空失败'), 'error');
            }
          }
        };
      }

      card.querySelectorAll('button[data-retained-restore]').forEach((btn) => {
        btn.onclick = async () => {
          if (btn.disabled) return;
          const rid = btn.getAttribute('data-retained-restore');
          btn.disabled = true;
          btn.textContent = _t('恢复中…');
          try {
            await api(`/admin/api/retained-records/${encodeURIComponent(rid)}/restore`, { method: 'POST', body: {} });
            if (!active()) return;
            if (typeof bumpCoverVersion === 'function') bumpCoverVersion();
            toast(_t('历史记录已恢复'));
            void load(currentQuery, currentPage);
          } catch (err) {
            if (active()) {
              btn.disabled = false;
              btn.textContent = _t('恢复');
              toast((err && err.message) || _t('恢复失败'), 'error');
            }
          }
        };
      });

      card.querySelectorAll('button[data-retained-del]').forEach((btn) => {
        btn.onclick = async () => {
          if (btn.disabled) return;
          const rid = btn.getAttribute('data-retained-del');
          if (!(await confirmModal(_t('确认彻底删除该条历史记录？删除后不可恢复。'), { title: _t('彻底删除历史记录'), confirmText: _t('彻底删除') }))) return;
          if (!active()) return;
          btn.disabled = true;
          try {
            await api(`/admin/api/retained-records/${encodeURIComponent(rid)}`, { method: 'DELETE' });
            if (!active()) return;
            toast(_t('已彻底删除该条历史记录'));
            void load(currentQuery, currentPage);
          } catch (err) {
            if (active()) {
              btn.disabled = false;
              toast((err && err.message) || _t('删除失败'), 'error');
            }
          }
        };
      });
    };

    void load('', 0);
  }

  function loadDetailRetainedBanner(kind, entityID, { containerId, isCurrent, onRestored } = {}) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const uid = typeof currentUserId === 'function' ? currentUserId() : '';
    const prefix = kind === 'series' ? 'series' : 'books';
    const matchURL = `/api/v1/${prefix}/${encodeURIComponent(entityID)}/retained-matches`;
    const restoreURL = `/api/v1/${prefix}/${encodeURIComponent(entityID)}/retained-restore`;
    const reqHeaders = uid ? { 'X-FK115-User-Id': uid } : {};
    const stillCurrent = () => (typeof isCurrent !== 'function' || isCurrent());

    void api(matchURL, { headers: reqHeaders, isCurrent: stillCurrent })
      .then((data) => {
        if (!stillCurrent() || !data) return;
        const box = document.getElementById(containerId || (kind === 'series' ? 'series-retained-banner' : 'book-retained-banner'));
        if (!box) return;
        const isAdmin = Boolean(data.isAdmin);
        const showAdmin = isAdmin && Boolean(data.canRestore);
        const showSelf = !isAdmin && Boolean(data.canRestoreOwnProgress);
        if (!showAdmin && !showSelf) {
          box.innerHTML = '';
          return;
        }
        const recs = Array.isArray(data.records) ? data.records : [];
        let summaryText = '';
        let btnLabel = '';
        const sep = _t('、');
        if (showAdmin) {
          const parts = [];
          if (data.hasManualMeta) parts.push(_t('手工元数据'));
          if (data.hasCustomCover) parts.push(_t('自定义封面'));
          if (Number(data.progressUserCount || 0) > 0) parts.push(_t('{n} 个账号阅读进度', { n: Number(data.progressUserCount) }));
          if (Number(data.collectionCount || 0) > 0) parts.push(_t('{n} 个收藏夹', { n: Number(data.collectionCount) }));
          if (Number(data.readListCount || 0) > 0) parts.push(_t('{n} 个阅读列表', { n: Number(data.readListCount) }));
          summaryText = parts.length > 0
            ? _t('检测到 {n} 条可恢复的历史数据记录（含 {parts}）。', { n: recs.length, parts: parts.join(sep) })
            : _t('检测到 {n} 条可恢复的历史数据记录。', { n: recs.length });
          btnLabel = _t('恢复数据记录');
        } else {
          const preview = recs.slice(0, 2).map((r) => (r.completed
            ? _t('{name}（已读完）', { name: r.targetBookName || r.origName || _t('单卷') })
            : _t('{name}（第 {page} 页）', { name: r.targetBookName || r.origName || _t('单卷'), page: Number(r.page || 0) }))).join(sep);
          summaryText = preview
            ? (recs.length > 2
              ? _t('检测到您在此处有 {n} 条历史阅读进度：{preview} 等。', { n: recs.length, preview })
              : _t('检测到您在此处有 {n} 条历史阅读进度：{preview}。', { n: recs.length, preview }))
            : _t('检测到您在此处有 {n} 条历史阅读进度。', { n: recs.length });
          btnLabel = _t('恢复我的阅读进度');
        }
        box.innerHTML = `
          <div class="retained-restore-banner" role="status">
            <div class="retained-restore-text">${esc(summaryText)}</div>
            <button type="button" class="btn btn-sm btn-primary" id="detail-retained-restore-btn">${esc(btnLabel)}</button>
          </div>
        `;
        const restoreBtn = box.querySelector('#detail-retained-restore-btn') || document.getElementById('detail-retained-restore-btn');
        if (restoreBtn) {
          restoreBtn.onclick = async () => {
            if (restoreBtn.disabled) return;
            restoreBtn.disabled = true;
            restoreBtn.textContent = _t('恢复中…');
            try {
              const res = await api(restoreURL, {
                method: 'POST',
                headers: uid ? { 'X-FK115-User-Id': uid } : {},
                body: {},
                isCurrent: stillCurrent,
              });
              if (!stillCurrent()) return;
              box.innerHTML = '';
              if (showAdmin && typeof bumpCoverVersion === 'function') bumpCoverVersion();
              toast(showAdmin
                ? _t('已恢复 {n} 条历史数据记录', { n: Number((res && res.restoredCount) || recs.length) })
                : _t('已恢复您的历史阅读进度'));
              if (typeof onRestored === 'function') void onRestored();
            } catch (err) {
              if (stillCurrent() && restoreBtn.isConnected) {
                restoreBtn.disabled = false;
                restoreBtn.textContent = btnLabel;
                toast((err && err.message) || _t('恢复失败'), 'error');
              }
            }
          };
        }
      })
      .catch(() => {});
  }

  // --- Admin Metadata Data Tools Cards (Duplicates Audit Log + ComicInfo.xml Batch Export) ---
  // Kept in 25-detail-modals-book.js to keep 40-admin-scrape-jobs-settings-users.js within the
  // 3000-line modular budget.
  function renderMetadataDataToolsCardsHTML(libs) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const pLibs = (Array.isArray(libs) ? libs : []).filter((l) => Boolean(l && (typeof isPhysicalArchiveProvider === 'function' ? isPhysicalArchiveProvider(l.providerType) : (l.providerType !== 'union' && l.providerType !== 'remote_ma' && l.providerType !== 'suwayomi'))));
    const dis = pLibs.length === 0 ? 'disabled' : '';
    const dupD = extReadPhysLibDraft('dup', 'extMetaDupExportDraft');
    const ciD = extReadPhysLibDraft('ci', 'extMetaComicInfoDraft');
    const sAll = document.getElementById('extmeta-ci-scope-all');
    const sEd = document.getElementById('extmeta-ci-scope-edited');
    const savedCi = (typeof state === 'object' && state && state.extMetaComicInfoDraft) || {};
    const ciScope = sAll && sAll.checked ? 'all_scraped' : (sEd && sEd.checked ? 'edited_only' : (savedCi.scope === 'all_scraped' ? 'all_scraped' : 'edited_only'));
    const ciDescHTML = esc(_t('纯数据库流式导出标准 {xml} 与根目录 {manifest}（自动排除虚拟联合库，全程零拆包）。', { xml: '__XML__', manifest: '__MAN__' }))
      .replace('__XML__', '<code>ComicInfo.xml</code>')
      .replace('__MAN__', '<code>manifest.json</code>');
    const ciEditedLabelHTML = esc(_t('{strong}（默认）', { strong: '__S__' }))
      .replace('__S__', `<strong>${esc(_t('仅人工修改 / 锁定过元信息的漫画'))}</strong>`);
    return `<div class="grid-2" id="extmeta-data-tools-grid" style="align-items:start">
      <div class="card" id="extmeta-duplicates-card">
        <div class="section-head" style="margin-bottom:8px"><h3>${esc(_t('导出重复漫画排查日志 (.txt)'))}</h3><span class="badge">${esc(_t('纯库核算 · 零拆包'))}</span></div>
        <p style="font-size:12.5px;color:var(--text-secondary);margin:0 0 12px">${esc(_t('跨物理书库排查同外部 ID 整套重复与「同名 + 同字节大小」单卷重复，按可释放冗余空间降序导出（自动排除虚拟联合库）。'))}</p>
        <div class="field"><label>${esc(_t('扫描物理书库范围（自动排除虚拟联合库）'))}</label>${extRenderPhysLibChecks('dup', pLibs, dupD)}</div>
        <button type="button" class="btn btn-primary" id="extmeta-dup-export-btn" ${dis}>${esc(_t('导出重复排查日志 (.txt)'))}</button>
      </div>
      <div class="card" id="extmeta-comicinfo-card">
        <div class="section-head" style="margin-bottom:8px"><h3>${esc(_t('批量打包导出 ComicInfo.xml (.zip)'))}</h3><span class="badge">${esc(_t('标准 ComicInfo · 零拆包'))}</span></div>
        <p style="font-size:12.5px;color:var(--text-secondary);margin:0 0 12px">${ciDescHTML}</p>
        <div class="field" style="margin-bottom:10px"><label>${esc(_t('导出筛选范围'))}</label><div class="extmeta-export-checks">
          <label class="check-row"><input type="radio" name="extmeta-ci-scope" id="extmeta-ci-scope-edited" value="edited_only" ${ciScope !== 'all_scraped' ? 'checked' : ''}><span>${ciEditedLabelHTML}</span></label>
          <label class="check-row"><input type="radio" name="extmeta-ci-scope" id="extmeta-ci-scope-all" value="all_scraped" ${ciScope === 'all_scraped' ? 'checked' : ''}><span>${esc(_t('全部已刮削元信息的漫画'))}</span></label>
        </div></div>
        <div class="field"><label>${esc(_t('导出物理书库范围（自动排除虚拟联合库）'))}</label>${extRenderPhysLibChecks('ci', pLibs, ciD)}</div>
        <button type="button" class="btn btn-primary" id="extmeta-ci-export-btn" ${dis}>${esc(_t('批量打包下载 (.zip)'))}</button>
      </div>
    </div>`;
  }

  function extBuildNativeExportURL(baseUrl, params) {
    const qs = new URLSearchParams();
    if (params && typeof params === 'object') {
      if (params.scope) qs.set('scope', String(params.scope));
      if (Array.isArray(params.libraryIds)) {
        params.libraryIds.forEach((id) => {
          const v = String(id || '').trim();
          if (v) qs.append('libraryIds', v);
        });
      }
    }
    const query = qs.toString();
    return query ? `${baseUrl}?${query}` : baseUrl;
  }

  function extDispatchNativeGetDownload(downloadUrl, fname) {
    if (typeof MA === 'object' && MA && MA.androidDownload && MA.androidDownload.downloadGet(downloadUrl, fname)) return;
    const a = document.createElement('a'); a.href = downloadUrl; a.download = fname; a.rel = 'noopener'; a.style.display = 'none';
    document.body.appendChild(a); a.click(); a.remove();
  }

  async function extNativeStreamDownload(baseUrl, params, fallback, okMsg, setBusy) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    if (setBusy) setBusy(true);
    try {
      const downloadUrl = extBuildNativeExportURL(baseUrl, params);
      const uid = (typeof currentUserId === 'function' ? currentUserId() : '') || (typeof state === 'object' && state && state.auth && state.auth.userId) || '';
      const headers = Object.assign({ 'X-FK115-UI': '1' }, uid ? { 'X-FK115-User-Id': uid } : {});
      const resp = await fetch(downloadUrl, { method: 'HEAD', credentials: 'same-origin', headers });
      const activeUid = (typeof currentUserId === 'function' ? currentUserId() : '') || (typeof state === 'object' && state && state.auth && state.auth.userId) || '';
      if (activeUid !== uid) return;
      if (!resp.ok) {
        if (resp.status === 401 && typeof recoverUnauthorized === 'function') throw recoverUnauthorized({});
        if (resp.status === 409 && typeof recoverUserContext === 'function') throw recoverUserContext();
        let msg = _t('导出失败 ({status})', { status: resp.status });
        if (resp.status === 429) msg = _t('已有元数据导出任务正在进行，请稍后重试');
        else if (resp.status === 401) msg = _t('登录已失效，请重新登录后重试');
        else if (resp.status === 403) msg = _t('需要管理员权限才能执行导出');
        else if (resp.status === 400) msg = _t('导出参数无效，请检查筛选范围后重试');
        throw new Error(msg);
      }
      const cd = resp.headers && typeof resp.headers.get === 'function' ? (resp.headers.get('Content-Disposition') || '') : '';
      const m = cd.match(/filename="([^"]+)"/i);
      extDispatchNativeGetDownload(downloadUrl, m ? m[1] : fallback);
      toast(okMsg);
    } catch (err) {
      if (!(err && err.recovered)) toast((err && err.message) || _t('导出失败'), 'error');
    } finally {
      if (setBusy) setBusy(false);
    }
  }

  function bindMetadataDataToolsCards(body) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const dupBtn = document.getElementById('extmeta-dup-export-btn');
    if (dupBtn) {
      const readDup = extBindPhysLibChecks(body, 'dup', 'extMetaDupExportDraft');
      dupBtn.onclick = () => extNativeStreamDownload('/admin/api/metadata/export-duplicates-log', { libraryIds: readDup().libraryIds }, 'mangaalpha-duplicates.txt', _t('重复漫画排查日志 (.txt) 已开始下载'), (b) => { if (dupBtn.isConnected !== false) dupBtn.disabled = b; });
    }
    const ciBtn = document.getElementById('extmeta-ci-export-btn');
    if (ciBtn) {
      const sEd = document.getElementById('extmeta-ci-scope-edited');
      const sAll = document.getElementById('extmeta-ci-scope-all');
      const readCi = extBindPhysLibChecks(body, 'ci', 'extMetaComicInfoDraft', () => ({ scope: sAll && sAll.checked ? 'all_scraped' : 'edited_only' }));
      if (sEd) sEd.onchange = () => { if (sEd.checked && sAll) sAll.checked = false; readCi(); };
      if (sAll) sAll.onchange = () => { if (sAll.checked && sEd) sEd.checked = false; readCi(); };
      ciBtn.onclick = () => {
        const d = readCi();
        return extNativeStreamDownload('/admin/api/metadata/export-comicinfo-zip', { scope: d.scope, libraryIds: d.libraryIds }, 'mangaalpha-comicinfo.zip', _t('ComicInfo.xml 压缩包 (.zip) 已开始下载'), (b) => { if (ciBtn.isConnected !== false) ciBtn.disabled = b; });
      };
    }
  }

  // <shard-exports>
  Object.assign(MA.shelf, {
    openBangumiMatchModal, openMetadataEditModal, openBookUnlockModal, comicInfoStatusMeta,
    bookSafeHttpURL, openBookCoverModal, openBookBangumiModal, renderBookDetail,
    renderAdminRetainedRecordsCardHTML, bindAdminRetainedRecordsCard,
    loadDetailRetainedBanner, renderMetadataDataToolsCardsHTML, bindMetadataDataToolsCards,
  });
  // </shard-exports>
})(window.__MA_INTERNAL__);
