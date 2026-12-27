/** @param {MangaAlphaInternal} MA */
(function (MA) {
  'use strict';

  // <shard-imports>
  const { state } = MA;
  const {
    CHUNKED_UPLOAD_THRESHOLD, api, bindDisplayPrefControls, closeModal, confirmModal,
    copyTextSafeGlobal, displayPrefCardHTML, ensureLibrariesLoaded, esc,
    fmtBgmCollectionType, fmtBytes, fmtMiB, fmtTime, focusIfDesktop, librarySourceText,
    mergedWorks, navigate, openModal, providerLabel, renderShell, resetDisplayPrefs,
    seriesVersionURL, toast, uploadFileInChunks, xhrUploadFormData,
  } = MA.core;
  const { bumpCoverVersion, coverThumbURL } = MA.shelf;
  /** @type {MACoreNamespace['isAccessRevokedError']} */
  const isAccessRevokedError = (...args) => MA.core.isAccessRevokedError(...args);
  /** @type {MAShelfNamespace['mergePendingBookProgress']} */
  const mergePendingBookProgress = (...args) => MA.shelf.mergePendingBookProgress(...args);
  /** @type {MAShelfNamespace['pendingSeriesCardOverlay']} */
  const pendingSeriesCardOverlay = (...args) => MA.shelf.pendingSeriesCardOverlay(...args);
  // </shard-imports>

  // --- Collections & ReadLists Views ---

  async function loadSeriesCollectionsBar(seriesID) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const seq = (typeof state === 'object' && state ? state.routeSeq : 0);
    const bar = document.getElementById('series-collections-bar');
    if (!bar) return;
    try {
      const items = await api(`/api/v1/series/${encodeURIComponent(seriesID)}/collections`);
      if (seq !== (typeof state === 'object' && state ? state.routeSeq : 0) || !bar.isConnected) return;
      if (!items || !items.length) {
        bar.style.display = 'none';
        bar.innerHTML = '';
        return;
      }
      bar.style.display = '';
      bar.innerHTML = `<span style="font-size:12px;color:var(--text-muted)">${esc(_t('收藏夹：'))}</span>` +
        items.map((c) => `<a href="/collections/${encodeURIComponent(c.id)}" data-nav class="chip chip-org">★ ${esc(c.name)}</a>`).join('');
    } catch (_) {}
  }

  async function loadBookReadListsBar(bookID) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const seq = (typeof state === 'object' && state ? state.routeSeq : 0);
    const bar = document.getElementById('book-readlists-bar');
    if (!bar) return;
    try {
      const items = await api(`/api/v1/books/${encodeURIComponent(bookID)}/readlists`);
      if (seq !== (typeof state === 'object' && state ? state.routeSeq : 0) || !bar.isConnected) return;
      if (!items || !items.length) {
        bar.style.display = 'none';
        bar.innerHTML = '';
        return;
      }
      bar.style.display = '';
      bar.innerHTML = `<span style="font-size:12px;color:var(--text-muted)">${esc(_t('阅读列表：'))}</span>` +
        items.map((rl) => `<a href="/readlists/${encodeURIComponent(rl.id)}" data-nav class="chip chip-org">▤ ${esc(rl.name)}</a>`).join('');
    } catch (_) {}
  }

  function openCollectionFormModal(existing, onSaved, opts = {}) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const isEdit = !!existing;
    openModal({
      title: isEdit ? _t('编辑收藏夹') : _t('新建收藏夹'),
      maxWidth: '480px',
      bodyHTML: `
        <form id="org-col-form" style="display:grid;gap:14px">
          <div class="field">
            <label for="org-col-name">${esc(_t('收藏夹名称'))}</label>
            <input id="org-col-name" type="text" value="${esc(existing ? existing.name : '')}" placeholder="${esc(_t('例如：必看神作、周末补番'))}" required>
          </div>
          <label class="org-check-row">
            <input type="checkbox" id="org-col-ordered" ${existing && existing.ordered ? 'checked' : ''}>
            <span>${esc(_t('启用手动排序（支持在详情页调整作品顺序）'))}</span>
          </label>
          ${isEdit ? `<label class="check-row">
            <input type="checkbox" id="org-col-kobo" ${existing.koboSync ? 'checked' : ''}> ${esc(_t('同步到 Kobo'))}
          </label>` : ''}
        </form>
      `,
      footHTML: `
        <button type="button" class="btn" id="org-col-cancel">${esc(_t('取消'))}</button>
        <button type="submit" form="org-col-form" class="btn btn-primary" id="org-col-save">${esc(isEdit ? _t('保存修改') : _t('创建收藏夹'))}</button>
      `,
      onMount: () => {
        document.getElementById('org-col-cancel').onclick = closeModal;
        focusIfDesktop(document.getElementById('org-col-name'));
        document.getElementById('org-col-form').onsubmit = async (e) => {
          e.preventDefault();
          const name = document.getElementById('org-col-name').value.trim();
          const ordered = document.getElementById('org-col-ordered').checked;
          if (!name) { toast(_t('请输入收藏夹名称'), 'error'); return; }
          const btn = document.getElementById('org-col-save');
          btn.disabled = true;
          try {
            if (isEdit) {
              const nextKoboSync = Boolean(document.getElementById('org-col-kobo').checked);
              if (!existing.koboSync && nextKoboSync && typeof confirmRemoteTrafficForKoboIfNeeded === 'function') {
                const ok = await confirmRemoteTrafficForKoboIfNeeded({
                  libraryIds: Array.isArray(opts.libraryIds) ? opts.libraryIds : [],
                  libraries: opts.libraries,
                });
                if (!ok) {
                  btn.disabled = false;
                  return;
                }
              }
              await api(`/api/v1/collections/${encodeURIComponent(existing.id)}`, {
                method: 'PATCH',
                body: { name, ordered,
                  ...(Boolean(existing.koboSync) !== nextKoboSync
                    ? { koboSync: nextKoboSync } : {}),
                },
              });
              toast(_t('收藏夹已更新'));
            } else {
              await api('/api/v1/collections', {
                method: 'POST',
                body: { name, ordered, seriesIds: [] },
              });
              toast(_t('收藏夹已创建'));
            }
            closeModal();
            if (onSaved) onSaved();
          } catch (err) {
            toast(err.message, 'error');
            btn.disabled = false;
          }
        };
      },
    });
  }

  function openReadListFormModal(existing, onSaved, opts = {}) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const isEdit = !!existing;
    openModal({
      title: isEdit ? _t('编辑阅读列表') : _t('新建阅读列表'),
      maxWidth: '500px',
      bodyHTML: `
        <form id="org-rl-form" style="display:grid;gap:14px">
          <div class="field">
            <label for="org-rl-name">${esc(_t('阅读列表名称'))}</label>
            <input id="org-rl-name" type="text" value="${esc(existing ? existing.name : '')}" placeholder="${esc(_t('例如：联动阅读顺序、待看单册'))}" required>
          </div>
          <div class="field">
            <label for="org-rl-summary">${esc(_t('简介（可选）'))}</label>
            <textarea id="org-rl-summary" rows="3" placeholder="${esc(_t('记录阅读顺序说明或备注…'))}">${esc(existing ? (existing.summary || '') : '')}</textarea>
          </div>
          <label class="org-check-row">
            <input type="checkbox" id="org-rl-ordered" ${!existing || existing.ordered ? 'checked' : ''}>
            <span>${esc(_t('启用手动排序（按添加与调整后的顺序阅读）'))}</span>
          </label>
          ${isEdit ? `<label class="check-row">
            <input type="checkbox" id="org-rl-kobo" ${existing.koboSync ? 'checked' : ''}> ${esc(_t('同步到 Kobo'))}
          </label>` : ''}
        </form>
      `,
      footHTML: `
        <button type="button" class="btn" id="org-rl-cancel">${esc(_t('取消'))}</button>
        <button type="submit" form="org-rl-form" class="btn btn-primary" id="org-rl-save">${esc(isEdit ? _t('保存修改') : _t('创建阅读列表'))}</button>
      `,
      onMount: () => {
        document.getElementById('org-rl-cancel').onclick = closeModal;
        focusIfDesktop(document.getElementById('org-rl-name'));
        document.getElementById('org-rl-form').onsubmit = async (e) => {
          e.preventDefault();
          const name = document.getElementById('org-rl-name').value.trim();
          const summary = document.getElementById('org-rl-summary').value.trim();
          const ordered = document.getElementById('org-rl-ordered').checked;
          if (!name) { toast(_t('请输入阅读列表名称'), 'error'); return; }
          const btn = document.getElementById('org-rl-save');
          btn.disabled = true;
          try {
            if (isEdit) {
              const nextKoboSync = Boolean(document.getElementById('org-rl-kobo').checked);
              if (!existing.koboSync && nextKoboSync && typeof confirmRemoteTrafficForKoboIfNeeded === 'function') {
                const ok = await confirmRemoteTrafficForKoboIfNeeded({
                  libraryIds: Array.isArray(opts.libraryIds) ? opts.libraryIds : [],
                  libraries: opts.libraries,
                });
                if (!ok) {
                  btn.disabled = false;
                  return;
                }
              }
              await api(`/api/v1/readlists/${encodeURIComponent(existing.id)}`, {
                method: 'PATCH',
                body: { name, summary, ordered,
                  ...(Boolean(existing.koboSync) !== nextKoboSync
                    ? { koboSync: nextKoboSync } : {}),
                },
              });
              toast(_t('阅读列表已更新'));
            } else {
              await api('/api/v1/readlists', {
                method: 'POST',
                body: { name, summary, ordered, bookIds: [] },
              });
              toast(_t('阅读列表已创建'));
            }
            closeModal();
            if (onSaved) onSaved();
          } catch (err) {
            toast(err.message, 'error');
            btn.disabled = false;
          }
        };
      },
    });
  }

  async function openAddSeriesToCollectionModal(seriesID, seriesTitle, onChanged, opts = {}) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    let collections = [];
    try {
      const page = await api('/api/v1/collections?unpaged=true&sort=name,asc');
      collections = (page && page.content) || [];
    } catch (err) {
      toast(err.message, 'error');
      return;
    }
    const initialSet = new Set();
    collections.forEach((c) => {
      if ((c.seriesIds || []).includes(seriesID)) initialSet.add(c.id);
    });

    const renderListHTML = () => {
      if (!collections.length) {
        return `<div class="empty-box" style="padding:18px">${esc(_t('还没有收藏夹，请在下方输入名称快速创建并加入。'))}</div>`;
      }
      return `<div class="org-picker-list">${collections.map((c) => `
        <label class="org-check-item">
          <input type="checkbox" data-pick-col="${esc(c.id)}" ${(c.seriesIds || []).includes(seriesID) ? 'checked' : ''}>
          <span class="org-check-name">${esc(c.name)}</span>
          <span class="badge">${esc(_t('{count} 部', { count: (c.seriesIds || []).length }))}</span>
        </label>
      `).join('')}</div>`;
    };

    openModal({
      title: _t('管理收藏夹 · {title}', { title: seriesTitle }),
      maxWidth: '520px',
      bodyHTML: `
        <div style="display:grid;gap:14px">
          <div id="org-col-picker-wrap">${renderListHTML()}</div>
          <form id="org-col-quick-create" class="org-quick-create">
            <input type="text" id="org-col-quick-name" placeholder="${esc(_t('输入新收藏夹名称并直接加入…'))}">
            <button type="submit" class="btn btn-sm btn-primary">${esc(_t('新建并加入'))}</button>
          </form>
        </div>
      `,
      footHTML: `
        <button type="button" class="btn" id="org-col-pick-cancel">${esc(_t('关闭'))}</button>
        <button type="button" class="btn btn-primary" id="org-col-pick-save">${esc(_t('保存更改'))}</button>
      `,
      onMount: (body) => {
        document.getElementById('org-col-pick-cancel').onclick = closeModal;
        document.getElementById('org-col-quick-create').onsubmit = async (e) => {
          e.preventDefault();
          const input = document.getElementById('org-col-quick-name');
          const name = input.value.trim();
          if (!name) return;
          try {
            const created = await api('/api/v1/collections', {
              method: 'POST',
              body: { name, ordered: false, seriesIds: [seriesID] },
            });
            collections.push(created);
            initialSet.add(created.id);
            input.value = '';
            document.getElementById('org-col-picker-wrap').innerHTML = renderListHTML();
            toast(_t('已创建并加入「{name}」', { name: created.name }));
            if (onChanged) onChanged();
          } catch (err) { toast(err.message, 'error'); }
        };
        document.getElementById('org-col-pick-save').onclick = async () => {
          const btn = document.getElementById('org-col-pick-save');
          btn.disabled = true;
          try {
            const boxes = Array.from(body.querySelectorAll('input[data-pick-col]'));
            const addingToKoboSynced = boxes.some((box) => {
              const cid = box.getAttribute('data-pick-col');
              if (!box.checked || initialSet.has(cid)) return false;
              const col = collections.find((x) => x.id === cid);
              return Boolean(col && col.koboSync);
            });
            if (addingToKoboSynced && typeof confirmRemoteTrafficForKoboIfNeeded === 'function') {
              let targetLibID = String(opts.libraryId || '').trim();
              if (!targetLibID && typeof api === 'function') {
                try {
                  const sInfo = await api(`/api/v1/series/${encodeURIComponent(seriesID)}`);
                  targetLibID = String(sInfo?.libraryId || '').trim();
                } catch (_) {}
              }
              const ok = await confirmRemoteTrafficForKoboIfNeeded({
                libraryIds: targetLibID ? [targetLibID] : [],
                libraries: opts.libraries,
              });
              if (!ok) {
                btn.disabled = false;
                return;
              }
            }
            let changed = 0;
            for (const box of boxes) {
              const cid = box.getAttribute('data-pick-col');
              const checked = box.checked;
              const wasIn = initialSet.has(cid);
              if (checked === wasIn) continue;
              const col = collections.find((x) => x.id === cid);
              if (!col) continue;
              const nextIDs = checked
                ? [...(col.seriesIds || []), seriesID]
                : (col.seriesIds || []).filter((x) => x !== seriesID);
              await api(`/api/v1/collections/${encodeURIComponent(cid)}`, {
                method: 'PATCH',
                body: { seriesIds: nextIDs },
              });
              changed++;
            }
            if (changed > 0) toast(_t('收藏夹已更新'));
            closeModal();
            if (onChanged) onChanged();
          } catch (err) {
            toast(err.message, 'error');
            btn.disabled = false;
          }
        };
      },
    });
  }

  async function openAddBookToReadListModal(bookID, bookName, onChanged, opts = {}) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    let readlists = [];
    try {
      const page = await api('/api/v1/readlists?unpaged=true&sort=name,asc');
      readlists = (page && page.content) || [];
    } catch (err) {
      toast(err.message, 'error');
      return;
    }
    const initialSet = new Set();
    readlists.forEach((rl) => {
      if ((rl.bookIds || []).includes(bookID)) initialSet.add(rl.id);
    });

    const renderListHTML = () => {
      if (!readlists.length) {
        return `<div class="empty-box" style="padding:18px">${esc(_t('还没有阅读列表，请在下方输入名称快速创建并加入。'))}</div>`;
      }
      return `<div class="org-picker-list">${readlists.map((rl) => `
        <label class="org-check-item">
          <input type="checkbox" data-pick-rl="${esc(rl.id)}" ${(rl.bookIds || []).includes(bookID) ? 'checked' : ''}>
          <span class="org-check-name">${esc(rl.name)}</span>
          <span class="badge">${esc(_t('{count} 册', { count: (rl.bookIds || []).length }))}</span>
        </label>
      `).join('')}</div>`;
    };

    openModal({
      title: _t('加入阅读列表 · {name}', { name: bookName }),
      maxWidth: '520px',
      bodyHTML: `
        <div style="display:grid;gap:14px">
          <div id="org-rl-picker-wrap">${renderListHTML()}</div>
          <form id="org-rl-quick-create" class="org-quick-create">
            <input type="text" id="org-rl-quick-name" placeholder="${esc(_t('输入新阅读列表名称并直接加入…'))}">
            <button type="submit" class="btn btn-sm btn-primary">${esc(_t('新建并加入'))}</button>
          </form>
        </div>
      `,
      footHTML: `
        <button type="button" class="btn" id="org-rl-pick-cancel">${esc(_t('关闭'))}</button>
        <button type="button" class="btn btn-primary" id="org-rl-pick-save">${esc(_t('保存更改'))}</button>
      `,
      onMount: (body) => {
        document.getElementById('org-rl-pick-cancel').onclick = closeModal;
        document.getElementById('org-rl-quick-create').onsubmit = async (e) => {
          e.preventDefault();
          const input = document.getElementById('org-rl-quick-name');
          const name = input.value.trim();
          if (!name) return;
          try {
            const created = await api('/api/v1/readlists', {
              method: 'POST',
              body: { name, summary: '', ordered: true, bookIds: [bookID] },
            });
            readlists.push(created);
            initialSet.add(created.id);
            input.value = '';
            document.getElementById('org-rl-picker-wrap').innerHTML = renderListHTML();
            toast(_t('已创建并加入「{name}」', { name: created.name }));
            if (onChanged) onChanged();
          } catch (err) { toast(err.message, 'error'); }
        };
        document.getElementById('org-rl-pick-save').onclick = async () => {
          const btn = document.getElementById('org-rl-pick-save');
          btn.disabled = true;
          try {
            const boxes = Array.from(body.querySelectorAll('input[data-pick-rl]'));
            const addingToKoboSynced = boxes.some((box) => {
              const rid = box.getAttribute('data-pick-rl');
              if (!box.checked || initialSet.has(rid)) return false;
              const rl = readlists.find((x) => x.id === rid);
              return Boolean(rl && rl.koboSync);
            });
            if (addingToKoboSynced && typeof confirmRemoteTrafficForKoboIfNeeded === 'function') {
              let targetLibID = String(opts.libraryId || '').trim();
              if (!targetLibID && typeof api === 'function') {
                try {
                  const bInfo = await api(`/api/v1/books/${encodeURIComponent(bookID)}`);
                  targetLibID = String(bInfo?.libraryId || '').trim();
                } catch (_) {}
              }
              const ok = await confirmRemoteTrafficForKoboIfNeeded({
                libraryIds: targetLibID ? [targetLibID] : [],
                libraries: opts.libraries,
              });
              if (!ok) {
                btn.disabled = false;
                return;
              }
            }
            let changed = 0;
            for (const box of boxes) {
              const rid = box.getAttribute('data-pick-rl');
              const checked = box.checked;
              const wasIn = initialSet.has(rid);
              if (checked === wasIn) continue;
              const rl = readlists.find((x) => x.id === rid);
              if (!rl) continue;
              const nextIDs = checked
                ? [...(rl.bookIds || []), bookID]
                : (rl.bookIds || []).filter((x) => x !== bookID);
              await api(`/api/v1/readlists/${encodeURIComponent(rid)}`, {
                method: 'PATCH',
                body: { bookIds: nextIDs },
              });
              changed++;
            }
            if (changed > 0) toast(_t('阅读列表已更新'));
            closeModal();
            if (onChanged) onChanged();
          } catch (err) {
            toast(err.message, 'error');
            btn.disabled = false;
          }
        };
      },
    });
  }

  async function renderCollections() {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const seq = (typeof state === 'object' && state ? state.routeSeq : 0);
    document.title = _t('收藏夹 · MangaAlpha');
    const sp = new URLSearchParams(location.search);
    const search = (sp.get('search') || '').trim();
    renderShell('collections', `<div class="boot-splash" style="min-height:40vh"><div class="spinner"></div><p>${esc(_t('正在加载收藏夹…'))}</p></div>`);
    try {
      const qs = new URLSearchParams({ size: '100', sort: 'name,asc' });
      if (search) qs.set('search', search);
      const page = await api(`/api/v1/collections?${qs.toString()}`);
      if (seq !== (typeof state === 'object' && state ? state.routeSeq : 0)) return;
      const items = (page && page.content) || [];
      const content = document.getElementById('page-content');
      if (!content) return;
      content.innerHTML = `
        <section class="section">
          <div class="org-booklist-switch" role="tablist" aria-label="${esc(_t('书单类型切换'))}">
            <a href="/collections" data-nav role="tab" aria-selected="true" class="org-booklist-tab active" data-booklist-tab="collections">${esc(_t('收藏夹'))}</a>
            <a href="/readlists" data-nav role="tab" aria-selected="false" class="org-booklist-tab" data-booklist-tab="readlists">${esc(_t('阅读列表'))}</a>
            <a href="/page-favorites" data-nav role="tab" aria-selected="false" class="org-booklist-tab" data-booklist-tab="page-favorites">${esc(_t('单页收藏'))}</a>
          </div>
          <div class="section-head" style="flex-wrap:wrap;gap:10px">
            <h2>${esc(_t('收藏夹（{count}）', { count: page ? page.totalElements : items.length }))}</h2>
            <div class="org-toolbar">
              <form id="collections-filter-form" class="org-search-form">
                <input type="text" id="collections-search-input" value="${esc(search)}" placeholder="${esc(_t('筛选收藏夹…'))}">
                <button type="submit" class="btn btn-sm">${esc(_t('搜索'))}</button>
              </form>
              <button type="button" class="btn btn-primary btn-sm" id="btn-create-collection">${esc(_t('+ 新建收藏夹'))}</button>
            </div>
          </div>
          ${items.length ? `
            <div class="poster-grid">
              ${items.map((c) => `
                <a href="/collections/${encodeURIComponent(c.id)}" data-nav class="poster-card">
                  <div class="poster-thumb">
                    <img loading="lazy" src="${coverThumbURL('collections', c.id)}" alt="${esc(c.name)}">
                    ${c.ordered ? `<span class="poster-badge-top-left">${esc(_t('手动排序'))}</span>` : ''}
                    <span class="poster-badge-top-right">${esc(_t('{count} 部', { count: (c.seriesIds || []).length }))}</span>
                  </div>
                  <div class="poster-body">
                    <div class="poster-title" title="${esc(c.name)}">${esc(c.name)}</div>
                    <div class="poster-sub">${esc(_t('共 {count} 部作品', { count: (c.seriesIds || []).length }))}${c.filtered ? esc(_t(' · 含已隐藏项')) : ''}</div>
                  </div>
                </a>
              `).join('')}
            </div>
          ` : `
            <div class="empty-box">
              <p style="margin:0 0 12px">${esc(search ? _t('没有找到匹配的收藏夹。') : _t('还没有创建任何收藏夹。你可以在这里创建，或从任意漫画详情页快速加入，与客户端实时同步。'))}</p>
              <button type="button" class="btn btn-primary btn-sm" id="btn-empty-create-col">${esc(_t('+ 创建收藏夹'))}</button>
            </div>
          `}
        </section>
      `;
      document.getElementById('collections-filter-form').onsubmit = (e) => {
        e.preventDefault();
        const val = document.getElementById('collections-search-input').value.trim();
        navigate(val ? `/collections?search=${encodeURIComponent(val)}` : '/collections');
      };
      const openCreate = () => openCollectionFormModal(null, () => renderCollections());
      document.getElementById('btn-create-collection').onclick = openCreate;
      const emptyBtn = document.getElementById('btn-empty-create-col');
      if (emptyBtn) emptyBtn.onclick = openCreate;
    } catch (err) {
      if (seq !== (typeof state === 'object' && state ? state.routeSeq : 0)) return;
      toast(err.message, 'error');
    }
  }

  async function renderCollectionDetail(collectionID, { signal = null, throwOnAccessError = false, throwOnError = false } = {}) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const seq = (typeof state === 'object' && state ? state.routeSeq : 0);
    renderShell('collections', `<div class="boot-splash" style="min-height:40vh"><div class="spinner"></div><p>${esc(_t('正在加载收藏夹…'))}</p></div>`);
    try {
      const reqOpts = signal ? { signal } : undefined;
      const [col, seriesPage] = await Promise.all([
        api(`/api/v1/collections/${encodeURIComponent(collectionID)}`, reqOpts),
        api(`/api/v1/collections/${encodeURIComponent(collectionID)}/series?unpaged=true`, reqOpts),
        ensureLibrariesLoaded(),
      ]);
      if (seq !== (typeof state === 'object' && state ? state.routeSeq : 0)) return;
      const items = (seriesPage && seriesPage.content) || [];
      document.title = _t('{name} · 收藏夹 · MangaAlpha', { name: col.name });
      const content = document.getElementById('page-content');
      if (!content) return;
      content.innerHTML = `
        <div style="margin-bottom:12px;font-size:13px;color:var(--text-muted)">
          <a href="/collections" data-nav data-nav-back style="color:var(--accent)">${esc(_t('← 返回收藏夹列表'))}</a>
          <span> / </span>
          <span>${esc(col.name)}</span>
        </div>
        <section class="card org-header-card">
          <div class="org-header-cover">
            <img src="${coverThumbURL('collections', col.id)}" alt="${esc(col.name)}">
          </div>
          <div class="org-header-main">
            <div class="detail-badges">
              <span class="badge badge-accent">${esc(_t('收藏夹'))}</span>
              <span class="badge">${esc(_t('共 {count} 部可见作品', { count: items.length }))}</span>
              <span class="badge">${esc(col.ordered ? _t('手动排序') : _t('按书名排序'))}</span>
              ${col.filtered ? `<span class="badge badge-warn">${esc(_t('含隐藏/NSFW 过滤项'))}</span>` : ''}
            </div>
            <h1 style="margin:6px 0 10px;font-size:22px">${esc(col.name)}</h1>
            <div class="detail-cta">
              <button type="button" class="btn" id="btn-edit-col">${esc(_t('编辑收藏夹'))}</button>
              <button type="button" class="btn" id="btn-delete-col">${esc(_t('删除收藏夹'))}</button>
              ${koboListControls(col.koboSync)}
            </div>
          </div>
        </section>
        <section class="section" style="margin-top:18px">
          ${items.length ? `
            <div class="poster-grid">
              ${items.map((s, idx) => {
                const meta = s.metadata || {};
                const title = meta.title || s.name || _t('未命名');
                const origDiff = s.name && s.name !== title ? s.name : '';
                const isOneShot = Boolean(s.oneshot);
                const pendingOverlay = typeof pendingSeriesCardOverlay === 'function' ? pendingSeriesCardOverlay(s) : null;
                const total = Number(s.booksCount || 0);
                const unread = pendingOverlay ? pendingOverlay.unread : Number(s.booksUnreadCount || 0);
                const read = pendingOverlay ? pendingOverlay.read : Number(s.booksReadCount || 0);
                const hasPendingSync = Boolean(pendingOverlay && pendingOverlay.hasPending);
                const pct = total > 0 ? Math.min(100, Math.round((read / total) * 100)) : 0;
                const subText = isOneShot
                  ? (origDiff ? `${_t('单篇')} · ${origDiff}` : _t('单篇'))
                  : (origDiff || _t('共 {count} 册', { count: total }));
                const subTooltip = isOneShot
                  ? subText
                  : (origDiff && total > 0 ? `${origDiff} · ${_t('共 {count} 册', { count: total })}` : subText);
                return `
                  <div class="poster-card org-member-card" data-series-id="${esc(s.id)}"${isOneShot ? ' data-oneshot="1"' : ''}>
                    <a href="/series/${encodeURIComponent(s.id)}" data-nav style="display:flex;flex-direction:column;flex:1">
                      <div class="poster-thumb">
                        <img loading="lazy" src="${coverThumbURL('series', s.id)}" alt="${esc(title)}">
                        ${col.ordered ? `<span class="poster-badge-top-left">#${idx + 1}</span>` : ''}
                        ${unread > 0 ? `<span class="poster-badge-top-right" title="${esc(_t('{count} 册未读', { count: unread }))}">${unread}</span>` : ''}
                        ${isOneShot ? `<span class="poster-badge-bottom-left" title="${esc(_t('单篇 (One-shot)'))}">${esc(_t('单篇'))}</span>` : ''}
                        ${hasPendingSync ? `<span class="poster-badge-bottom-right" data-pending-sync-series="${esc(s.id)}">${esc(_t('待同步'))}</span>` : ''}
                        ${read > 0 ? `<div class="poster-progress-bar" title="${esc(_t('已读 {read} / {total} 册', { read, total }))}"><span style="width:${pct}%"></span></div>` : ''}
                      </div>
                      <div class="poster-body">
                        <div class="poster-title" title="${esc(title)}">${esc(title)}</div>
                        <div class="poster-sub" title="${esc(subTooltip)}">${esc(subText)}</div>
                        ${librarySourceText(s.libraryId) ? `<div class="poster-source" title="${esc(librarySourceText(s.libraryId))}">${esc(librarySourceText(s.libraryId))}</div>` : ''}
                      </div>
                    </a>
                    <div class="org-card-actions">
                      ${col.ordered ? `
                        <button type="button" class="btn btn-sm" data-col-move="${idx}" data-dir="-1" ${idx === 0 ? 'disabled' : ''} title="${esc(_t('前移'))}">↑</button>
                        <button type="button" class="btn btn-sm" data-col-move="${idx}" data-dir="1" ${idx === items.length - 1 ? 'disabled' : ''} title="${esc(_t('后移'))}">↓</button>
                      ` : ''}
                      <button type="button" class="btn btn-sm" data-col-remove="${esc(s.id)}">${esc(_t('移除'))}</button>
                    </div>
                  </div>
                `;
              }).join('')}
            </div>
          ` : `<div class="empty-box">${esc(_t('该收藏夹暂无可见作品。请前往任意漫画详情页点击「+ 收藏夹」添加。'))}</div>`}
        </section>
      `;

      const colLibraryIds = Array.from(new Set(items.map((s) => s && s.libraryId).filter(Boolean)));
      bindKoboListControls(content, 'collections', collectionID, () => seq === (typeof state === 'object' && state ? state.routeSeq : 0), { libraryIds: colLibraryIds });
      document.getElementById('btn-edit-col').onclick = () => openCollectionFormModal(col, () => renderCollectionDetail(collectionID), { libraryIds: colLibraryIds });
      const deleteColBtn = document.getElementById('btn-delete-col');
      deleteColBtn.onclick = async () => {
        if (!(await confirmModal(_t('确定删除收藏夹「{name}」？这不会删除其中的漫画文件。', { name: col.name }), { title: _t('删除收藏夹'), confirmText: _t('确认删除') }))) return;
        if (!deleteColBtn.isConnected) return;
        try {
          await api(`/api/v1/collections/${encodeURIComponent(collectionID)}`, { method: 'DELETE' });
          toast(_t('收藏夹已删除'));
          navigate('/collections', true);
        } catch (err) { toast(err.message, 'error'); }
      };

      const visibleIDs = items.map((s) => s.id);
      const saveSeriesOrder = async (nextIDs) => {
        try {
          await api(`/api/v1/collections/${encodeURIComponent(collectionID)}`, {
            method: 'PATCH',
            body: { seriesIds: nextIDs },
          });
          renderCollectionDetail(collectionID);
        } catch (err) { toast(err.message, 'error'); }
      };
      content.querySelectorAll('button[data-col-move]').forEach((btn) => {
        btn.onclick = () => {
          const i = Number(btn.getAttribute('data-col-move'));
          const d = Number(btn.getAttribute('data-dir'));
          const j = i + d;
          if (j < 0 || j >= visibleIDs.length) return;
          const next = visibleIDs.slice();
          [next[i], next[j]] = [next[j], next[i]];
          saveSeriesOrder(next);
        };
      });
      content.querySelectorAll('button[data-col-remove]').forEach((btn) => {
        btn.onclick = () => {
          const sid = btn.getAttribute('data-col-remove');
          saveSeriesOrder(visibleIDs.filter((id) => id !== sid));
        };
      });
    } catch (err) {
      if (seq !== (typeof state === 'object' && state ? state.routeSeq : 0)) return;
      if (throwOnError || (throwOnAccessError && typeof isAccessRevokedError === 'function' && isAccessRevokedError(err))) throw err;
      document.title = 'MangaAlpha';
      const content = document.getElementById('page-content');
      if (content) {
        content.innerHTML = `<section class="section"><div class="empty-box">${esc(_t('无法加载该收藏夹：{error}', { error: err.message }))} <a href="/" data-nav class="btn btn-sm">${esc(_t('返回书架首页'))}</a></div></section>`;
      } else {
        toast(err.message, 'error');
      }
    }
  }

  async function renderReadLists() {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const seq = (typeof state === 'object' && state ? state.routeSeq : 0);
    document.title = _t('阅读列表 · MangaAlpha');
    const sp = new URLSearchParams(location.search);
    const search = (sp.get('search') || '').trim();
    renderShell('readlists', `<div class="boot-splash" style="min-height:40vh"><div class="spinner"></div><p>${esc(_t('正在加载阅读列表…'))}</p></div>`);
    try {
      const qs = new URLSearchParams({ size: '100', sort: 'name,asc' });
      if (search) qs.set('search', search);
      const page = await api(`/api/v1/readlists?${qs.toString()}`);
      if (seq !== (typeof state === 'object' && state ? state.routeSeq : 0)) return;
      const items = (page && page.content) || [];
      const content = document.getElementById('page-content');
      if (!content) return;
      content.innerHTML = `
        <section class="section">
          <div class="org-booklist-switch" role="tablist" aria-label="${esc(_t('书单类型切换'))}">
            <a href="/collections" data-nav role="tab" aria-selected="false" class="org-booklist-tab" data-booklist-tab="collections">${esc(_t('收藏夹'))}</a>
            <a href="/readlists" data-nav role="tab" aria-selected="true" class="org-booklist-tab active" data-booklist-tab="readlists">${esc(_t('阅读列表'))}</a>
            <a href="/page-favorites" data-nav role="tab" aria-selected="false" class="org-booklist-tab" data-booklist-tab="page-favorites">${esc(_t('单页收藏'))}</a>
          </div>
          <div class="section-head" style="flex-wrap:wrap;gap:10px">
            <h2>${esc(_t('阅读列表（{count}）', { count: page ? page.totalElements : items.length }))}</h2>
            <div class="org-toolbar">
              <form id="readlists-filter-form" class="org-search-form">
                <input type="text" id="readlists-search-input" value="${esc(search)}" placeholder="${esc(_t('筛选阅读列表…'))}">
                <button type="submit" class="btn btn-sm">${esc(_t('搜索'))}</button>
              </form>
              <button type="button" class="btn btn-primary btn-sm" id="btn-create-readlist">${esc(_t('+ 新建阅读列表'))}</button>
            </div>
          </div>
          ${items.length ? `
            <div class="poster-grid">
              ${items.map((rl) => `
                <a href="/readlists/${encodeURIComponent(rl.id)}" data-nav class="poster-card">
                  <div class="poster-thumb">
                    <img loading="lazy" src="${coverThumbURL('readlists', rl.id)}" alt="${esc(rl.name)}">
                    ${rl.ordered ? `<span class="poster-badge-top-left">${esc(_t('有序'))}</span>` : ''}
                    <span class="poster-badge-top-right">${esc(_t('{count} 册', { count: (rl.bookIds || []).length }))}</span>
                  </div>
                  <div class="poster-body">
                    <div class="poster-title" title="${esc(rl.name)}">${esc(rl.name)}</div>
                    <div class="poster-sub" title="${esc(rl.summary || '')}">${esc(rl.summary || _t('共 {count} 册', { count: (rl.bookIds || []).length }))}${rl.filtered ? esc(_t(' · 含已隐藏项')) : ''}</div>
                  </div>
                </a>
              `).join('')}
            </div>
          ` : `
            <div class="empty-box">
              <p style="margin:0 0 12px">${esc(search ? _t('没有找到匹配的阅读列表。') : _t('还没有创建任何阅读列表。你可以在这里创建，或将不同作品的单卷加入列表，与客户端实时同步。'))}</p>
              <button type="button" class="btn btn-primary btn-sm" id="btn-empty-create-rl">${esc(_t('+ 创建阅读列表'))}</button>
            </div>
          `}
        </section>
      `;
      document.getElementById('readlists-filter-form').onsubmit = (e) => {
        e.preventDefault();
        const val = document.getElementById('readlists-search-input').value.trim();
        navigate(val ? `/readlists?search=${encodeURIComponent(val)}` : '/readlists');
      };
      const openCreate = () => openReadListFormModal(null, () => renderReadLists());
      document.getElementById('btn-create-readlist').onclick = openCreate;
      const emptyBtn = document.getElementById('btn-empty-create-rl');
      if (emptyBtn) emptyBtn.onclick = openCreate;
    } catch (err) {
      if (seq !== (typeof state === 'object' && state ? state.routeSeq : 0)) return;
      toast(err.message, 'error');
    }
  }

  let readListRenderSeq = 0;
  async function renderReadListDetail(readListID, { silent = false, signal = null, throwOnAccessError = false, throwOnError = false } = {}) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const seq = (typeof state === 'object' && state ? state.routeSeq : 0);
    const rlSeq = ++readListRenderSeq;
    const startPath = location.pathname;
    const isCurrent = () => seq === (typeof state === 'object' && state ? state.routeSeq : 0) && rlSeq === readListRenderSeq && location.pathname === startPath;
    const prevScrollX = typeof window !== 'undefined' && typeof window.scrollX === 'number' ? window.scrollX : 0;
    const prevScrollY = typeof window !== 'undefined' && typeof window.scrollY === 'number' ? window.scrollY : 0;
    if (!silent) renderShell('readlists', `<div class="boot-splash" style="min-height:40vh"><div class="spinner"></div><p>${esc(_t('正在加载阅读列表…'))}</p></div>`);
    try {
      const reqOpts = signal ? { signal } : undefined;
      const [rl, booksPage] = await Promise.all([
        api(`/api/v1/readlists/${encodeURIComponent(readListID)}`, reqOpts),
        api(`/api/v1/readlists/${encodeURIComponent(readListID)}/books?unpaged=true`, reqOpts),
        ensureLibrariesLoaded(),
      ]);
      if (!isCurrent()) return false;
      const books = (booksPage && booksPage.content) || [];
      document.title = _t('{name} · 阅读列表 · MangaAlpha', { name: rl.name });
      const content = document.getElementById('page-content');
      if (!content) return false;
      content.innerHTML = `
        <div style="margin-bottom:12px;font-size:13px;color:var(--text-muted)">
          <a href="/readlists" data-nav data-nav-back style="color:var(--accent)">${esc(_t('← 返回阅读列表'))}</a>
          <span> / </span>
          <span>${esc(rl.name)}</span>
        </div>
        <section class="card org-header-card">
          <div class="org-header-cover">
            <img src="${coverThumbURL('readlists', rl.id)}" alt="${esc(rl.name)}">
          </div>
          <div class="org-header-main">
            <div class="detail-badges">
              <span class="badge badge-accent">${esc(_t('阅读列表'))}</span>
              <span class="badge">${esc(_t('共 {count} 册可见单卷', { count: books.length }))}</span>
              <span class="badge">${esc(rl.ordered ? _t('手动排序') : _t('按文件名排序'))}</span>
              ${rl.filtered ? `<span class="badge badge-warn">${esc(_t('含隐藏/NSFW 过滤项'))}</span>` : ''}
            </div>
            <h1 style="margin:6px 0 8px;font-size:22px">${esc(rl.name)}</h1>
            ${rl.summary ? `<p class="detail-summary" style="margin:0 0 12px">${esc(rl.summary)}</p>` : ''}
            <div class="detail-cta">
              <button type="button" class="btn" id="btn-edit-rl">${esc(_t('编辑阅读列表'))}</button>
              <button type="button" class="btn" id="btn-delete-rl">${esc(_t('删除阅读列表'))}</button>
              ${koboListControls(rl.koboSync)}
            </div>
          </div>
        </section>
        <section class="card" style="margin-top:18px">
          <div class="section-head" style="margin-bottom:12px">
            <h2>${esc(_t('包含单册（{count}）', { count: books.length }))}</h2>
          </div>
          ${books.length ? `
            <div class="volume-list">
              ${books.map((rawB, idx) => {
                const b = typeof mergePendingBookProgress === 'function' ? mergePendingBookProgress(rawB) : rawB;
                const rp = b.readProgress;
                const pgCount = (b.media && b.media.pagesCount) || 0;
                const startPg = rp && !rp.completed && rp.page > 0 ? rp.page : 1;
                let stateBadge = `<span class="badge">${esc(_t('未读'))}</span>`;
                if (rp && rp.completed) stateBadge = `<span class="badge badge-success">${esc(_t('已读'))}</span>`;
                else if (rp && rp.page > 0) stateBadge = `<span class="badge badge-accent">${esc(pgCount > 0 ? _t('第 {page} / {total} 页', { page: rp.page, total: pgCount }) : _t('第 {page} 页', { page: rp.page }))}</span>`;
                return `
                  <div class="volume-row">
                    <div class="volume-info">
                      <div class="volume-title">
                        ${rl.ordered ? `<span class="badge" style="margin-right:6px">#${idx + 1}</span>` : ''}
                        <a href="/book/${encodeURIComponent(b.id)}" data-nav>${esc(b.name)}</a>
                      </div>
                      <div class="volume-meta">
                        ${stateBadge}
                        ${b._pendingSync ? `<span class="badge badge-warn" data-pending-sync-book="${esc(b.id)}">${esc(_t('待同步'))}</span>` : ''}
                        ${librarySourceText(b.libraryId) ? `<span class="badge">${esc(librarySourceText(b.libraryId))}</span>` : ''}
                        <a href="/series/${encodeURIComponent(b.seriesId)}" data-nav style="color:var(--accent)">${esc(b.seriesTitle || _t('查看系列'))}</a>
                        <span>${esc(b.size || '')}</span>
                      </div>
                    </div>
                    <div class="volume-actions">
                      <a href="/reader/series/${encodeURIComponent(b.seriesId)}/book/${encodeURIComponent(b.id)}?page=${startPg}" class="btn btn-primary btn-sm">${esc(rp && !rp.completed && rp.page > 0 ? _t('继续读') : _t('阅读'))}</a>
                      ${rl.ordered ? `
                        <button type="button" class="btn btn-sm" data-rl-move="${idx}" data-dir="-1" ${idx === 0 ? 'disabled' : ''} title="${esc(_t('上移'))}">↑</button>
                        <button type="button" class="btn btn-sm" data-rl-move="${idx}" data-dir="1" ${idx === books.length - 1 ? 'disabled' : ''} title="${esc(_t('下移'))}">↓</button>
                      ` : ''}
                      <button type="button" class="btn btn-sm" data-rl-remove="${esc(b.id)}">${esc(_t('移除'))}</button>
                    </div>
                  </div>
                `;
              }).join('')}
            </div>
          ` : `<div class="empty-box">${esc(_t('该阅读列表暂无可见单册。可在系列页开启「批量选择」后点「加入阅读列表」，或在单卷详情页点击「+ 阅读列表」。'))}</div>`}
        </section>
      `;

      const rlLibraryIds = Array.from(new Set(books.map((b) => b && b.libraryId).filter(Boolean)));
      bindKoboListControls(content, 'readlists', readListID, () => seq === (typeof state === 'object' && state ? state.routeSeq : 0), { libraryIds: rlLibraryIds });
      document.getElementById('btn-edit-rl').onclick = () => openReadListFormModal(rl, () => renderReadListDetail(readListID), { libraryIds: rlLibraryIds });
      const deleteRlBtn = document.getElementById('btn-delete-rl');
      deleteRlBtn.onclick = async () => {
        if (!(await confirmModal(_t('确定删除阅读列表「{name}」？这不会删除其中的漫画文件。', { name: rl.name }), { title: _t('删除阅读列表'), confirmText: _t('确认删除') }))) return;
        if (!deleteRlBtn.isConnected) return;
        try {
          await api(`/api/v1/readlists/${encodeURIComponent(readListID)}`, { method: 'DELETE' });
          toast(_t('阅读列表已删除'));
          navigate('/readlists', true);
        } catch (err) { toast(err.message, 'error'); }
      };

      const visibleIDs = books.map((b) => b.id);
      const saveBookOrder = async (nextIDs) => {
        try {
          await api(`/api/v1/readlists/${encodeURIComponent(readListID)}`, {
            method: 'PATCH',
            body: { bookIds: nextIDs },
          });
          renderReadListDetail(readListID);
        } catch (err) { toast(err.message, 'error'); }
      };
      content.querySelectorAll('button[data-rl-move]').forEach((btn) => {
        btn.onclick = () => {
          const i = Number(btn.getAttribute('data-rl-move'));
          const d = Number(btn.getAttribute('data-dir'));
          const j = i + d;
          if (j < 0 || j >= visibleIDs.length) return;
          const next = visibleIDs.slice();
          [next[i], next[j]] = [next[j], next[i]];
          saveBookOrder(next);
        };
      });
      content.querySelectorAll('button[data-rl-remove]').forEach((btn) => {
        btn.onclick = () => {
          const bid = btn.getAttribute('data-rl-remove');
          saveBookOrder(visibleIDs.filter((id) => id !== bid));
        };
      });
      if (silent && typeof window !== 'undefined' && typeof window.scrollTo === 'function') {
        window.scrollTo(prevScrollX, prevScrollY);
      }
      return true;
    } catch (err) {
      if (!isCurrent()) return false;
      if (throwOnError || (throwOnAccessError && typeof isAccessRevokedError === 'function' && isAccessRevokedError(err))) throw err;
      if (!silent) {
        document.title = 'MangaAlpha';
        const content = document.getElementById('page-content');
        if (content) {
          content.innerHTML = `<section class="section"><div class="empty-box">${esc(_t('无法加载该阅读列表：{error}', { error: err.message }))} <a href="/" data-nav class="btn btn-sm">${esc(_t('返回书架首页'))}</a></div></section>`;
        } else {
          toast(err.message, 'error');
        }
      }
      return false;
    }
  }

  // --- Reading History Timeline (/history) ---

  function historyTimestampMs(book) {
    const rp = book && book.readProgress;
    const raw = (rp && (rp.readDate || rp.lastModified || rp.created)) || '';
    if (!raw) return 0;
    const ms = Date.parse(raw);
    return Number.isNaN(ms) ? 0 : ms;
  }

  function historyDayKey(ms) {
    if (!ms) return 'unknown';
    const d = new Date(ms);
    const y = d.getFullYear();
    const m = String(d.getMonth() + 1).padStart(2, '0');
    const day = String(d.getDate()).padStart(2, '0');
    return `${y}-${m}-${day}`;
  }

  function historyDayLabel(dayKey) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    if (!dayKey || dayKey === 'unknown') return _t('更早');
    const parts = dayKey.split('-').map(Number);
    if (parts.length !== 3) return dayKey;
    const target = new Date(parts[0], parts[1] - 1, parts[2]);
    const now = new Date();
    const today = new Date(now.getFullYear(), now.getMonth(), now.getDate());
    const diffDays = Math.round((today.getTime() - target.getTime()) / 86400000);
    if (diffDays === 0) return _t('今天');
    if (diffDays === 1) return _t('1 天前');
    if (diffDays >= 2 && diffDays <= 6) return _t('{days} 天前', { days: diffDays });
    return dayKey;
  }

  function historyTimeText(ms) {
    if (!ms) return '';
    try {
      const dateLocale = (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.getLocaleMeta === 'function' && MA.i18n.getLocaleMeta()?.dateLocale) || 'zh-CN';
      return new Date(ms).toLocaleTimeString(dateLocale, { hour: 'numeric', minute: '2-digit', hour12: true });
    } catch (_) {
      const d = new Date(ms);
      return `${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`;
    }
  }

  function groupHistoryDays(groups) {
    const dayOrder = [];
    const dayMap = new Map();
    for (const g of groups) {
      if (!g || !g.primary) continue;
      const dayKey = g.dayKey || historyDayKey(historyTimestampMs(g.primary));
      if (!dayMap.has(dayKey)) {
        const dayObj = { dayKey, label: historyDayLabel(dayKey), entries: [] };
        dayMap.set(dayKey, dayObj);
        dayOrder.push(dayObj);
      }
      dayMap.get(dayKey).entries.push(g);
    }
    return dayOrder;
  }

  function renderHistoryEntryHTML(entry) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const mergeBook = (book) => (typeof mergePendingBookProgress === 'function' ? mergePendingBookProgress(book) : book);
    const b = mergeBook(entry.primary);
    const others = Array.isArray(entry.others) ? entry.others.map(mergeBook) : [];
    const entryKey = entry.groupKey
      ? `${entry.dayKey || 'unknown'}::${entry.groupKey}`
      : (entry.key || `${entry.dayKey || 'unknown'}::${b.seriesId || b.id}`);
    const rp = b.readProgress || {};
    const pg = Number(rp.page) || 1;
    const totalPg = Number((b.media && b.media.pagesCount) || 0);
    const completed = Boolean(rp.completed);
    const readerPage = completed ? 1 : pg;
    const readerURL = `/reader/series/${encodeURIComponent(b.seriesId)}/book/${encodeURIComponent(b.id)}?page=${readerPage}`;
    const seriesURL = (entry.mergedByBangumi && entry.bgmSubjectId)
      ? seriesVersionURL(b.seriesId)
      : `/series/${encodeURIComponent(b.seriesId)}`;
    const seriesTitle = entry.seriesTitle || b.seriesTitle || b.name || _t('未命名');
    const bookLabel = (b.metadata && b.metadata.title) ? b.metadata.title : b.name;
    const timeStr = historyTimeText(historyTimestampMs(b));
    const sourceText = librarySourceText(b.libraryId);
    const statusBadge = completed
      ? `<span class="badge badge-success">${esc(_t('已读完'))}</span>`
      : `<span class="badge badge-accent">${esc(totalPg > 0 ? _t('第 {page} / {total} 页', { page: pg, total: totalPg }) : _t('第 {page} 页', { page: pg }))}</span>`;

    const subHTML = others.length > 0 ? `
      <div class="history-entry-footer">
        <button type="button" class="history-more-btn" data-hist-toggle="${esc(entryKey)}" data-hist-count="${others.length}" aria-expanded="false">
          ${esc(_t('▸ 当天另有 {count} 卷', { count: others.length }))}
        </button>
        <a href="${seriesURL}" data-nav style="font-size:12px;color:var(--text-muted)">${esc(_t('作品详情 →'))}</a>
      </div>
      <div class="history-sub-list" data-hist-children="${esc(entryKey)}" hidden>
        ${others.map((ob) => {
          const orp = ob.readProgress || {};
          const opg = Number(orp.page) || 1;
          const ototal = Number((ob.media && ob.media.pagesCount) || 0);
          const odone = Boolean(orp.completed);
          const oUrl = `/reader/series/${encodeURIComponent(ob.seriesId)}/book/${encodeURIComponent(ob.id)}?page=${odone ? 1 : opg}`;
          const oName = (ob.metadata && ob.metadata.title) ? ob.metadata.title : ob.name;
          const oTime = historyTimeText(historyTimestampMs(ob));
          const isDiffVersion = Boolean(entry.mergedByBangumi) && (
            (ob.seriesId && b.seriesId && ob.seriesId !== b.seriesId) ||
            (ob.libraryId && b.libraryId && ob.libraryId !== b.libraryId)
          );
          const oSource = isDiffVersion ? librarySourceText(ob.libraryId) : '';
          return `
            <a class="history-sub-item" href="${oUrl}">
              <span class="history-sub-name" title="${esc(oName)}">${esc(oName)}</span>
              <span class="history-sub-meta">
                ${oSource ? `<span class="history-sub-source" title="${esc(oSource)}">${esc(oSource)}</span>` : ''}
                ${odone ? `<span class="badge badge-success">${esc(_t('已读完'))}</span>` : `<span class="badge badge-accent">${esc(ototal > 0 ? _t('第 {page} / {total} 页', { page: opg, total: ototal }) : _t('第 {page} 页', { page: opg }))}</span>`}
                ${ob._pendingSync ? `<span class="badge badge-warn" data-pending-sync-book="${esc(ob.id)}">${esc(_t('待同步'))}</span>` : ''}
                ${oTime ? `<span>${esc(oTime)}</span>` : ''}
              </span>
            </a>`;
        }).join('')}
      </div>` : '';

    return `
      <article class="history-entry">
        <div class="history-row">
          <a class="history-cover" href="${seriesURL}" data-nav title="${esc(_t('查看作品详情：{title}', { title: seriesTitle }))}">
            <img loading="lazy" src="${coverThumbURL('series', b.seriesId)}" alt="${esc(seriesTitle)}">
          </a>
          <a class="history-main" href="${readerURL}" title="${esc(_t('打开阅读器：{title}', { title: bookLabel }))}">
            <div class="history-title">${esc(seriesTitle)}</div>
            <div class="history-sub">
              <span class="history-vol" title="${esc(bookLabel)}">${esc(bookLabel)}</span>
              ${statusBadge}
              ${b._pendingSync ? `<span class="badge badge-warn" data-pending-sync-book="${esc(b.id)}">${esc(_t('待同步'))}</span>` : ''}
              ${timeStr ? `<span class="history-time">${esc(timeStr)}</span>` : ''}
            </div>
            ${sourceText ? `<div class="history-source">${esc(sourceText)}</div>` : ''}
          </a>
        </div>
        ${subHTML}
      </article>`;
  }

  let historyRenderSeq = 0;

  async function renderHistory({ silent = false, signal = null, throwOnAccessError = false, throwOnError = false } = {}) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const seq = (typeof state === 'object' && state ? state.routeSeq : 0);
    const hSeq = ++historyRenderSeq;
    const prevScrollX = typeof window !== 'undefined' && typeof window.scrollX === 'number' ? window.scrollX : 0;
    const prevScrollY = typeof window !== 'undefined' && typeof window.scrollY === 'number' ? window.scrollY : 0;
    let restoredScroll = false;
    const restoreScroll = () => {
      if (!silent || restoredScroll) return;
      restoredScroll = true;
      if (typeof window !== 'undefined' && typeof window.scrollTo === 'function') {
        window.scrollTo(prevScrollX, prevScrollY);
      }
    };
    document.title = _t('阅读历史 · MangaAlpha');
    const sp = new URLSearchParams(location.search);
    const search = (sp.get('search') || '').trim();
    const historyViewKey = `${search}|${mergedWorks() ? 1 : 0}`;
    if (!silent || !state.historyView || state.historyView.key !== historyViewKey) {
      state.historyView = { key: historyViewKey, pages: 1 };
    }
    const targetPages = silent
      ? Math.max(1, Number(state.historyView && state.historyView.pages) || 1)
      : 1;
    const expandedSet = new Set(
      silent && typeof document !== 'undefined' && typeof document.querySelectorAll === 'function'
        ? Array.from(document.querySelectorAll('[data-hist-toggle][aria-expanded="true"]'))
          .map((el) => el.getAttribute('data-hist-toggle'))
          .filter(Boolean)
        : [],
    );
    if (!silent) renderShell('history', `<div class="boot-splash" style="min-height:40vh"><div class="spinner"></div><p>${esc(_t('正在加载阅读历史…'))}</p></div>`);

    const PAGE_SIZE = 30;
    const loadedGroups = [];
    const seenGroupKeys = new Set();
    let nextPage = 0;
    let totalPages = 1;
    let totalBooks = 0;
    let loadingMore = false;

    const isCurrent = () => seq === (typeof state === 'object' && state ? state.routeSeq : 0) && hSeq === historyRenderSeq;
    const tzOffset = -new Date().getTimezoneOffset();
    const fetchPage = async (pageIdx) => {
      const url = `/admin/api/bookshelf/history?page=${pageIdx}&size=${PAGE_SIZE}&tz_offset=${tzOffset}&merge_bangumi=${mergedWorks() ? '1' : '0'}${search ? '&search=' + encodeURIComponent(search) : ''}`;
      return api(url, signal ? { signal } : undefined);
    };
    const appendPage = (page) => {
      const rows = (page && Array.isArray(page.content)) ? page.content : [];
      totalBooks = Number((page && (page.totalBooks ?? page.totalElements)) || 0);
      totalPages = Number((page && page.totalPages) || 0);
      nextPage += 1;
      const added = [];
      for (const g of rows) {
        if (!g || !g.primary) continue;
        const dk = g.dayKey || historyDayKey(historyTimestampMs(g.primary));
        const gk = g.groupKey || g.primary.seriesId || g.primary.id;
        const dedupKey = `${dk}::${gk}`;
        if (seenGroupKeys.has(dedupKey)) continue;
        seenGroupKeys.add(dedupKey);
        loadedGroups.push(g);
        added.push(g);
      }
      return added;
    };

    const renderDayGroupHTML = (day) => `
      <section class="history-day-group" data-hist-day="${esc(day.dayKey)}">
        <div class="history-day-head">${esc(day.label)}</div>
        <div class="history-list">
          ${day.entries.map((entry) => renderHistoryEntryHTML(entry)).join('')}
        </div>
      </section>`;

    const captureExpandedFromDom = (root) => {
      if (!root || typeof root.querySelectorAll !== 'function') return;
      root.querySelectorAll('[data-hist-toggle]').forEach((el) => {
        const key = el.getAttribute('data-hist-toggle');
        if (!key) return;
        if (el.getAttribute('aria-expanded') === 'true') expandedSet.add(key);
        else expandedSet.delete(key);
      });
    };

    const bindHistoryToggles = (root) => {
      if (!root || typeof root.querySelectorAll !== 'function') return;
      root.querySelectorAll('button[data-hist-toggle]').forEach((btn) => {
        if (btn._histToggleBound) return;
        btn._histToggleBound = true;
        btn.onclick = () => {
          const key = btn.getAttribute('data-hist-toggle');
          const count = btn.getAttribute('data-hist-count') || '0';
          const contentEl = document.getElementById('page-content') || root;
          const list = contentEl.querySelector(`[data-hist-children="${CSS.escape(key)}"]`);
          if (!list) return;
          const expanded = list.hasAttribute('hidden');
          if (expanded) {
            list.removeAttribute('hidden');
            if (key) expandedSet.add(key);
          } else {
            list.setAttribute('hidden', '');
            if (key) expandedSet.delete(key);
          }
          btn.setAttribute('aria-expanded', expanded ? 'true' : 'false');
          btn.textContent = expanded ? _t('▾ 收起当天其余 {count} 卷', { count }) : _t('▸ 当天另有 {count} 卷', { count });
        };
      });
    };

    const appendMoreToDom = (addedGroups) => {
      const content = document.getElementById('page-content');
      if (!content || !isCurrent()) return false;
      const timeline = typeof content.querySelector === 'function' ? content.querySelector('.history-timeline') : null;
      if (!timeline || typeof timeline.insertAdjacentHTML !== 'function' || typeof timeline.querySelector !== 'function') {
        return false;
      }
      const addedDays = groupHistoryDays(addedGroups);
      for (const day of addedDays) {
        const existingDay = timeline.querySelector(`[data-hist-day="${CSS.escape(day.dayKey)}"]`);
        const existingList = existingDay && typeof existingDay.querySelector === 'function'
          ? existingDay.querySelector('.history-list')
          : null;
        if (existingList && typeof existingList.insertAdjacentHTML === 'function') {
          existingList.insertAdjacentHTML('beforeend', day.entries.map((entry) => renderHistoryEntryHTML(entry)).join(''));
        } else {
          timeline.insertAdjacentHTML('beforeend', renderDayGroupHTML(day));
        }
      }
      bindHistoryToggles(timeline);
      const heading = document.getElementById('history-heading');
      if (heading) heading.textContent = totalBooks > 0 ? _t('历史（共 {count} 卷记录）', { count: totalBooks.toLocaleString() }) : _t('历史');
      const hasMore = nextPage < totalPages;
      const moreWrap = document.getElementById('history-more-wrap');
      const moreBtn = document.getElementById('btn-history-more');
      if (!hasMore) {
        if (moreWrap && typeof moreWrap.remove === 'function') moreWrap.remove();
        else if (moreBtn) moreBtn.hidden = true;
      } else if (moreBtn) {
        moreBtn.disabled = false;
        moreBtn.textContent = _t('加载更多历史');
      }
      return true;
    };

    const paint = () => {
      const content = document.getElementById('page-content');
      if (!content || !isCurrent()) return;
      captureExpandedFromDom(content);
      const days = groupHistoryDays(loadedGroups);
      const hasMore = nextPage < totalPages;
      content.innerHTML = `
        <section class="section">
          <div class="section-head">
            <h2 id="history-heading">${esc(totalBooks > 0 ? _t('历史（共 {count} 卷记录）', { count: totalBooks.toLocaleString() }) : _t('历史'))}</h2>
            <div class="org-toolbar history-toolbar">
              <form id="history-filter-form" class="org-search-form">
                <input type="text" id="history-search-input" value="${esc(search)}" placeholder="${esc(_t('搜索历史漫画或卷名…'))}">
                <button type="submit" class="btn btn-sm">${esc(_t('搜索'))}</button>
                <button type="button" class="btn btn-sm" id="btn-history-refresh">${esc(_t('刷新'))}</button>
              </form>
              <label class="pref-toggle pref-toggle-inline history-merge-toggle" for="history-merge-bgm" title="${esc(_t('与书架联动：仅网页端合并显示，第三方客户端仍独立展示'))}">
                <span class="pref-toggle-text">
                  <strong>${esc(_t('合并相同 Bangumi ID'))}</strong>
                </span>
                <span class="switch">
                  <input type="checkbox" id="history-merge-bgm" ${mergedWorks() ? 'checked' : ''}>
                  <span class="switch-track" aria-hidden="true"></span>
                </span>
              </label>
            </div>
          </div>
          ${days.length ? `
            <div class="history-timeline" id="history-timeline">
              ${days.map((day) => renderDayGroupHTML(day)).join('')}
            </div>
            ${hasMore ? `
              <div class="pagination" id="history-more-wrap">
                <button type="button" class="btn" id="btn-history-more" ${loadingMore ? 'disabled' : ''}>${esc(loadingMore ? _t('加载中…') : _t('加载更多历史'))}</button>
              </div>` : ''}
          ` : `
            <div class="empty-box">
              <p style="margin:0">${esc(search ? _t('没有找到匹配的阅读历史记录。') : _t('还没有阅读历史记录。打开任意漫画开始阅读后，这里会按时间线记录你的阅读足迹。'))}</p>
            </div>
          `}
        </section>
      `;

      document.getElementById('history-filter-form').onsubmit = (e) => {
        e.preventDefault();
        const val = document.getElementById('history-search-input').value.trim();
        navigate(val ? `/history?search=${encodeURIComponent(val)}` : '/history');
      };
      document.getElementById('btn-history-refresh').onclick = () => renderHistory();
      const historyMergeToggle = document.getElementById('history-merge-bgm');
      if (historyMergeToggle) {
        historyMergeToggle.onchange = (e) => {
          localStorage.setItem('fk115_merge_bangumi', e.target.checked ? '1' : '0');
          renderHistory();
        };
      }
      bindHistoryToggles(content);
      const moreBtn = document.getElementById('btn-history-more');
      if (moreBtn) {
        moreBtn.onclick = async () => {
          if (loadingMore || nextPage >= totalPages) return;
          loadingMore = true;
          moreBtn.disabled = true;
          moreBtn.textContent = _t('加载中…');
          try {
            const page = await fetchPage(nextPage);
            if (!isCurrent()) return;
            const added = appendPage(page);
            loadingMore = false;
            if (state.historyView && state.historyView.key === historyViewKey) {
              state.historyView.pages = Math.max(1, nextPage);
            }
            if (!appendMoreToDom(added)) {
              paint();
            }
          } catch (err) {
            if (!isCurrent()) return;
            loadingMore = false;
            toast(err.message, 'error');
            moreBtn.disabled = false;
            moreBtn.textContent = _t('加载更多历史');
          }
        };
      }
      if (expandedSet.size > 0) {
        expandedSet.forEach((key) => {
          const btn = typeof content.querySelector === 'function'
            ? content.querySelector(`button[data-hist-toggle="${CSS.escape(key)}"]`) : null;
          const list = typeof content.querySelector === 'function'
            ? content.querySelector(`[data-hist-children="${CSS.escape(key)}"]`) : null;
          if (!btn || !list) return;
          list.removeAttribute('hidden');
          btn.setAttribute('aria-expanded', 'true');
          btn.textContent = _t('▾ 收起当天其余 {count} 卷', { count: btn.getAttribute('data-hist-count') || '0' });
        });
      }
      restoreScroll();
    };

    try {
      // Start the first page immediately (matching the legacy parallel fetch) so a
      // non-silent render paints without waiting for library metadata.
      const librariesReady = ensureLibrariesLoaded();
      librariesReady.catch(() => {});
      const firstPage = await fetchPage(0);
      if (!isCurrent()) return;
      appendPage(firstPage);
      const desiredPages = Math.min(totalPages, targetPages);
      if (desiredPages > 1) {
        const extraIndices = [];
        for (let p = 1; p < desiredPages; p += 1) extraIndices.push(p);
        const extraResults = new Array(extraIndices.length);
        let cursor = 0;
        let firstErr = null;
        const workerCount = Math.min(3, extraIndices.length);
        await Promise.all(Array.from({ length: workerCount }, async () => {
          while (cursor < extraIndices.length && isCurrent() && !firstErr) {
            const slot = cursor++;
            try {
              extraResults[slot] = await fetchPage(extraIndices[slot]);
            } catch (err) {
              if (!firstErr) firstErr = err;
              break;
            }
          }
        }));
        if (!isCurrent()) return;
        if (firstErr) throw firstErr;
        for (let slot = 0; slot < extraResults.length; slot += 1) {
          if (extraResults[slot]) appendPage(extraResults[slot]);
        }
      }
      await librariesReady;
      if (!isCurrent()) return;
      state.historyView = { key: historyViewKey, pages: Math.max(1, nextPage) };
      paint();
    } catch (err) {
      if (seq !== (typeof state === 'object' && state ? state.routeSeq : 0) || hSeq !== historyRenderSeq) return;
      if (throwOnError || (throwOnAccessError && typeof isAccessRevokedError === 'function' && isAccessRevokedError(err))) throw err;
      if (!silent) {
        document.title = 'MangaAlpha';
        const content = document.getElementById('page-content');
        if (content) {
          content.innerHTML = `<section class="section"><div class="empty-box">${esc(_t('无法加载阅读历史：{error}', { error: err.message }))} <a href="/" data-nav class="btn btn-sm">${esc(_t('返回书架首页'))}</a></div></section>`;
        } else {
          toast(err.message, 'error');
        }
      }
    }
  }

  // --- Personal Account Settings Page (/account) ---
  const koboDeviceAPI = '/admin/api/me/kobo/devices';
  const koboSendAPI = '/admin/api/kobo-send';

  function koboProgressBadge(book) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const _e = typeof esc === 'function' ? esc : (s) => String(s == null ? '' : s).replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
    if (book.completed) return `<span class="badge badge-success">${_e(_t('已读'))}</span>`;
    if (book.progressPercent > 0) return `<span class="badge badge-accent">${_e(_t('在读 {pct}%', { pct: Math.round(book.progressPercent) }))}</span>`;
    return `<span class="badge">${_e(_t('未读'))}</span>`;
  }

  async function renderKoboSend() {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const _e = typeof esc === 'function' ? esc : (s) => String(s == null ? '' : s).replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
    const seq = (typeof state === 'object' && state ? state.routeSeq : 0);
    const isCurrent = () => seq === (typeof state === 'object' && state ? state.routeSeq : 0);
    document.title = _t('发送到 Kobo · MangaAlpha');
    renderShell('account', `
      <div class="section-head">
        <h1>${_e(_t('发送到 Kobo'))}</h1>
        <div class="kobo-actions">
          <a href="/account" data-nav class="btn btn-sm">${_e(_t('← 返回账号设置'))}</a>
          <a href="/account#kobo" data-nav class="btn btn-sm">${_e(_t('管理 Kobo 设备'))}</a>
        </div>
      </div>
      <section id="kobo-send-panel" class="card">${_e(_t('正在加载…'))}</section>`);
    const panel = document.getElementById('kobo-send-panel');
    const load = async () => {
      const data = await api(koboSendAPI, { isCurrent });
      const gib = 1024 ** 3;
      const used = data.usedBytes < gib ? fmtMiB(data.usedBytes) : `${(data.usedBytes / gib).toFixed(2)} GiB`;
      panel.innerHTML = `
        <div class="section-head">
          <div><h2>${esc(_t('上传 EPUB'))}</h2><div>${esc(_t('已用 {used} / {quota} GiB · 单本上限 {max} MiB', { used, quota: data.quotaBytes / gib, max: data.maxBookBytes / 1024 ** 2 }))}</div></div>
        </div>
        <progress class="kobo-quota" aria-label="${esc(_t('Kobo 存储配额'))}" max="${data.quotaBytes}" value="${data.usedBytes}"></progress>
        <form id="kobo-upload-form" class="kobo-form">
          <label class="field kobo-drop-zone">${esc(_t('选择或拖入 .epub / .kepub.epub'))}
            <input name="file" type="file" accept=".epub,application/epub+zip">
            <span class="kobo-muted" data-kobo-file aria-live="polite"></span>
          </label>
          <label class="check-row"><input name="convertToKepub" type="checkbox" checked> ${esc(_t('自动转为 KePub 格式（推荐）'))}</label>
          <label class="field">${esc(_t('接收设备'))}<select name="targetDeviceId">
            <option value="">${esc(_t('本人全部 Kobo 设备（默认）'))}</option>
            ${data.devices.map(d => `<option value="${esc(d.id)}">${esc(d.name)}</option>`).join('')}
          </select></label>
          <div class="kobo-actions"><button type="submit" class="btn btn-primary">${esc(_t('上传到 Kobo'))}</button><span role="status"></span></div>
        </form>
        <h2 class="kobo-subheading">${esc(_t('已上传书籍'))}</h2>
        ${data.uploads.length ? data.uploads.map(book => `<article class="kobo-book">
          ${book.hasCover ? `<img loading="lazy" alt="${esc(_t('封面'))}" src="${koboSendAPI}/${encodeURIComponent(book.id)}/cover">` : ''}
          <div class="kobo-book-info"><strong>${esc(book.title)}</strong>
            ${book.authors ? `<div>${esc(book.authors)}</div>` : ''}
            <div class="kobo-actions"><span>${fmtBytes(book.sizeBytes)}</span>${koboProgressBadge(book)}</div>
            <button type="button" class="btn btn-sm" data-kobo-delete-upload="${esc(book.id)}">${esc(_t('删除（下次同步从 Kobo 移除）'))}</button>
          </div>
        </article>`).join('') : `<p class="kobo-muted">${esc(_t('暂无已上传书籍。'))}</p>`}`;
      const form = panel.querySelector('form');
      const input = form.elements.file;
      const zone = panel.querySelector('.kobo-drop-zone');
      const fileLabel = zone.querySelector('[data-kobo-file]');
      let dropped;
      input.onchange = () => {
        dropped = null;
        fileLabel.textContent = input.files[0]?.name || '';
      };
      zone.ondragover = event => {
        event.preventDefault();
        zone.classList.add('dragging');
      };
      zone.ondragleave = () => zone.classList.remove('dragging');
      zone.ondrop = event => {
        event.preventDefault();
        zone.classList.remove('dragging');
        dropped = event.dataTransfer?.files[0];
        input.value = '';
        fileLabel.textContent = dropped?.name || '';
      };
      form.onsubmit = async event => {
        event.preventDefault();
        const file = dropped || input.files[0];
        if (!file || !/\.epub$/i.test(file.name)) {
          toast(_t('请选择 .epub 或 .kepub.epub 文件'), 'error');
          return;
        }
        if (file.size > data.maxBookBytes || file.size > data.quotaBytes - data.usedBytes) {
          toast(_t('文件超过单本上限或剩余配额'), 'error');
          return;
        }
        const convertToKepub = Boolean(form.elements.convertToKepub.checked);
        const targetDeviceId = String(form.elements.targetDeviceId.value || '');
        const button = form.querySelector('button');
        const status = form.querySelector('[role="status"]');
        button.disabled = true;
        status.textContent = _t('正在上传并处理 EPUB…');
        try {
          if (Number(file.size || 0) > CHUNKED_UPLOAD_THRESHOLD) {
            await uploadFileInChunks({
              baseURL: `${koboSendAPI}/upload`,
              file,
              initBody: { convertToKepub, targetDeviceId },
              completeBody: { convertToKepub, targetDeviceId },
              isCurrent,
              onProgress: ({ loaded, total, pct }) => {
                if (!isCurrent()) return;
                status.textContent = _t('正在分片上传：{pct}%（{loaded} / {total}）…', { pct, loaded: fmtBytes(loaded), total: fmtBytes(total) });
              },
              onCompleting: () => {
                if (!isCurrent()) return;
                status.textContent = _t('已上传 100%，正在解析转换 EPUB…');
              },
            });
          } else {
            const body = new FormData();
            body.append('convertToKepub', String(convertToKepub));
            body.append('targetDeviceId', targetDeviceId);
            body.append('file', file);
            const hasXHR = typeof XMLHttpRequest === 'function' ||
              (typeof window !== 'undefined' && typeof window.XMLHttpRequest === 'function');
            if (typeof xhrUploadFormData === 'function' && hasXHR) {
              await xhrUploadFormData(`${koboSendAPI}/upload`, body, {
                onProgress: ({ loaded, total, computable, pct }) => {
                  if (!isCurrent()) return;
                  if (computable && loaded >= total) {
                    status.textContent = _t('已上传 100%，正在解析转换 EPUB…');
                  } else if (computable) {
                    status.textContent = _t('正在上传：{pct}%（{loaded} / {total}）…', { pct, loaded: fmtBytes(loaded), total: fmtBytes(total) });
                  } else {
                    status.textContent = _t('正在上传：{loaded}…', { loaded: fmtBytes(loaded) });
                  }
                },
              });
            } else {
              await api(`${koboSendAPI}/upload`, { method: 'POST', body, isCurrent });
            }
          }
          if (!isCurrent()) return;
          await load();
          toast(_t('上传成功'));
        } catch (err) {
          if (err.name !== 'AbortError' && isCurrent()) status.textContent = err.message;
          if (isCurrent()) button.disabled = false;
        }
      };
      panel.querySelectorAll('[data-kobo-delete-upload]').forEach(button => {
        button.onclick = async () => {
          if (!(await confirmModal(_t('删除上传的 EPUB？下次设备同步时将从 Kobo 移除。'), { title: _t('删除上传'), confirmText: _t('确认删除') })) || !isCurrent()) return;
          try {
            await api(`${koboSendAPI}/${encodeURIComponent(button.dataset.koboDeleteUpload)}`, { method: 'DELETE', isCurrent });
            await load();
            toast(_t('已删除'));
          } catch (err) {
            if (err.name !== 'AbortError') toast(err.message, 'error');
          }
        };
      });
    };
    try { await load(); }
    catch (err) { if (isCurrent() && err.name !== 'AbortError') panel.textContent = err.message; }
  }

  function koboDeviceFormHTML(models, device = {}) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const modelId = device.modelId || '';
    const options = color => models.filter(p => p.id && p.id !== 'custom' && p.isColor === color)
      .map(p => `<option value="${esc(p.id)}" ${modelId === p.id ? 'selected' : ''}>${esc(p.name)}（${p.width} × ${p.height}）</option>`).join('');
    const check = (name, label, checked) => `<label class="check-row"><input type="checkbox" name="${name}" ${checked ? 'checked' : ''}> ${esc(label)}</label>`;
    const rawDescreen = Number(device.descreen);
    const descreen = Number.isFinite(rawDescreen) ? Math.max(0, Math.min(100, Math.round(rawDescreen))) : 0;
    const rawDither = String(device.ditherMode || 'none').trim().toLowerCase();
    const ditherMode = (rawDither === 'floyd16' || rawDither === 'bayer16') ? rawDither : 'none';
    const selectedPreset = models.find(p => p && p.id === modelId);
    const colorScreen = modelId === 'custom' ? Boolean(device.isColor) : Boolean(selectedPreset && selectedPreset.isColor);
    return `<form class="kobo-form" data-kobo-device-form>
      <div class="grid-2">
        <label class="field">${esc(_t('设备名称'))}<input name="name" required maxlength="128" value="${esc(device.name || '')}"></label>
        <label class="field">${esc(_t('Kobo 型号'))}<select name="modelId">
          <option value="">${esc(_t('留空（保持原图分辨率与色彩）'))}</option>
          <optgroup label="${esc(_t('黑白'))}">${options(false)}</optgroup><optgroup label="${esc(_t('彩墨 Colour'))}">${options(true)}</optgroup>
          <option value="custom" ${modelId === 'custom' ? 'selected' : ''}>${esc(_t('自定义分辨率'))}</option>
        </select></label>
      </div>
      <div data-kobo-custom ${modelId === 'custom' ? '' : 'hidden'}>
        <div class="grid-2">
          <label class="field">${esc(_t('宽度（像素）'))}<input name="customWidth" type="number" min="1" value="${esc(device.customWidth || '')}"></label>
          <label class="field">${esc(_t('高度（像素）'))}<input name="customHeight" type="number" min="1" value="${esc(device.customHeight || '')}"></label>
        </div>
        ${check('isColor', _t('彩墨屏幕'), device.isColor)}
      </div>
      <div class="grid-2">
        <label class="field">${esc(_t('阅读方向'))}<select name="readingDirection">
          <option value="RTL">${esc(_t('RTL · 从右向左'))}</option><option value="LTR" ${device.readingDirection === 'LTR' ? 'selected' : ''}>${esc(_t('LTR · 从左向右'))}</option>
        </select></label>
        <label class="field">${esc(_t('宽幅双页'))}<select name="spreadMode">
          ${[['split', _t('切分')], ['rotate', _t('旋转')], ['keep', _t('保留')]].map(([value, label]) => `<option value="${value}" ${device.spreadMode === value ? 'selected' : ''}>${esc(label)}</option>`).join('')}
        </select></label>
        <label class="field">Gamma<input type="number" name="gamma" min="0.1" max="10" step="any" required value="${esc(device.gamma || 1)}"></label>
        <label class="field">${esc(_t('抗摩尔纹去网纹强度（0–100，0 = 关闭）'))}
          <div class="kobo-descreen-control">
            <input type="range" data-kobo-descreen-range min="0" max="100" step="1" value="${descreen}" aria-label="${esc(_t('抗摩尔纹去网纹强度滑块'))}">
            <input type="number" name="descreen" min="0" max="100" step="1" value="${descreen}">
          </div>
        </label>
        <label class="field">${esc(_t('16 级墨水屏抖动'))}<select name="ditherMode">
          <option value="none" ${ditherMode === 'none' ? 'selected' : ''}>${esc(_t('关闭（默认）'))}</option>
          <option value="floyd16" ${ditherMode === 'floyd16' ? 'selected' : ''}>${esc(_t('Floyd-Steinberg 16 级'))}</option>
          <option value="bayer16" ${ditherMode === 'bayer16' ? 'selected' : ''}>${esc(_t('有序 Bayer 16 级'))}</option>
        </select>
        <span class="field-hint" data-kobo-dither-hint>${esc(colorScreen ? _t('提示：16 级墨水屏抖动仅对黑白墨水屏生效，当前彩墨设备会自动跳过抖动。') : _t('仅对黑白墨水屏生效；彩墨设备将自动跳过 16 级灰度抖动。'))}</span></label>
      </div>
      <div class="kobo-actions">
        ${check('cropMargins', _t('裁边'), device.cropMargins !== false)}
        ${check('antiRainbow', _t('彩墨消彩虹纹'), device.antiRainbow)}
        ${check('unreadOnly', _t('仅同步未读/在读（读完自动移除）'), device.unreadOnly)}
      </div>
      <div><button type="submit" class="btn btn-primary btn-sm">${esc(device.id ? _t('保存设备设置') : _t('新增 Kobo 设备'))}</button></div>
    </form>`;
  }

  function koboOfflinePatchGuideHTML() {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    return `<div class="kobo-offline-patch-guide" id="kobo-offline-patch-card">
      <div class="kobo-offline-patch-head">
        <strong>${esc(_t('Kobo 离线检测补丁（可选进阶）'))}</strong>
        <span class="badge">${esc(_t('进阶教程'))}</span>
      </div>
      <p class="kobo-muted" style="margin:6px 0 8px">
        ${esc(_t('如需屏蔽 Kobo 官方固件的联网检测并仅使用自建 MangaAlpha 同步，可按对应固件版本应用社区离线补丁。'))}
      </p>
      <p class="kobo-warning" style="margin:0 0 10px">
        <strong>${esc(_t('风险警示：'))}</strong>${esc(_t('应用固件补丁前请务必核对设备精确固件版本号，并提前完整备份原机配置与数据库，避免不匹配补丁导致同步异常或重置。'))}
      </p>
      <div class="kobo-actions">
        <a class="btn btn-sm btn-primary" id="kobo-offline-patch-link" href="https://malpha.cc/manual/account/kobo-offline-patch" target="_blank" rel="noopener noreferrer">${esc(_t('查看官网详细教程 ↗'))}</a>
      </div>
    </div>`;
  }

  function koboDevicePayload(elements) {
    const payload = {};
    for (const key of ['name', 'modelId', 'readingDirection', 'spreadMode']) payload[key] = elements[key].value.trim();
    for (const key of ['customWidth', 'customHeight', 'gamma']) payload[key] = Number(elements[key].value);
    for (const key of ['isColor', 'cropMargins', 'antiRainbow', 'unreadOnly']) payload[key] = elements[key].checked;
    const rawDescreen = Number(elements.descreen ? elements.descreen.value : 0);
    payload.descreen = Number.isFinite(rawDescreen) ? Math.max(0, Math.min(100, Math.round(rawDescreen))) : 0;
    const rawDither = String(elements.ditherMode ? elements.ditherMode.value : 'none').trim().toLowerCase();
    payload.ditherMode = (rawDither === 'floyd16' || rawDither === 'bayer16') ? rawDither : 'none';
    return payload;
  }

  async function renderKoboDevices(panel, isCurrent, onCount = (_count) => {}) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    let syncURL = '';
    const deviceList = panel?.querySelector('[data-kobo-devices]');
    if (!deviceList) return;
    const showError = err => { if (isCurrent() && err.name !== 'AbortError') toast(err.message, 'error'); };
    const copy = async value => {
      const copied = await copyTextSafeGlobal(value);
      toast(copied ? _t('已复制') : _t('请手动复制'), copied ? undefined : 'error');
    };
    const setURL = value => {
      syncURL = value;
    };
    const load = async () => {
      const { devices = [], models = [], koboBaseUrl = '' } = await api(koboDeviceAPI, { isCurrent });
      if (!isCurrent()) return;
      const devicesById = new Map(devices.map(d => [d.id, d]));
      onCount(devices.length);
      deviceList.innerHTML = `
        ${syncURL ? `<label class="field">Kobo eReader.conf · [OneStoreServices]
          <input id="kobo-sync-snippet" value="${esc(`api_endpoint=${syncURL}`)}" readonly>
        </label><div class="kobo-actions"><button type="button" id="kobo-copy-endpoint" class="btn btn-sm">${esc(_t('复制配置'))}</button>
          <span class="kobo-muted">${esc(_t('链接只在新增或重新生成时显示。'))}</span></div>` : ''}
        ${devices.map(device => `<div class="kobo-device" data-kobo-device="${esc(device.id)}">
          <div class="kobo-actions"><strong>${esc(device.name)}</strong><span class="badge">${esc(device.tokenPreview)}…</span>
            <span class="kobo-muted">${esc(device.lastSyncAt ? _t('最近同步 {time}', { time: fmtTime(device.lastSyncAt * 1000) }) : _t('尚未同步'))}</span></div>
          ${device.detectedModel && (device.matchedPreset?.id || device.detectedModel) !== device.modelId ? `<div class="kobo-actions">
            <span class="badge">${esc(_t('检测到型号：{model}', { model: device.detectedModel }))}</span>
            ${device.matchedPreset ? `<button type="button" class="btn btn-sm" data-kobo-adopt>${esc(_t('一键采用'))}</button>` : ''}
          </div>` : ''}
          ${Number(device.dismissedCount) > 0 ? `<div class="kobo-actions" data-kobo-dismissed-bar>
            <span class="kobo-muted">${esc(_t('已在设备端移除 {count} 本', { count: Number(device.dismissedCount) }))}</span>
            <button type="button" class="btn btn-sm" data-kobo-dismissed-view>${esc(_t('查看 / 恢复'))}</button>
          </div>` : ''}
          <details><summary>${esc(_t('转换与同步设置'))}</summary>${koboDeviceFormHTML(models, device)}</details>
          <div class="kobo-actions"><button type="button" class="btn btn-sm" data-kobo-rotate>${esc(_t('重新生成同步链接'))}</button>
            <button type="button" class="btn btn-sm" data-kobo-remove>${esc(_t('删除设备'))}</button></div>
        </div>`).join('')}
        ${devices.length ? '' : `<p class="kobo-muted">${esc(_t('尚未配置 Kobo 同步设备，展开下方「新增 Kobo 设备」可生成专属同步地址。'))}</p>`}
        ${koboBaseUrl ? `<p class="kobo-muted">${esc(_t('同步服务器 {url}', { url: koboBaseUrl }))}</p>` : ''}
        <details><summary>${esc(_t('新增 Kobo 设备'))}</summary>${koboDeviceFormHTML(models)}${koboOfflinePatchGuideHTML()}</details>`;
      deviceList.querySelector('#kobo-copy-endpoint')?.addEventListener('click', () => copy(`api_endpoint=${syncURL}`));
      for (const form of deviceList.querySelectorAll('[data-kobo-device-form]')) {
        const id = form.closest('[data-kobo-device]')?.dataset.koboDevice;
        const ditherHint = form.querySelector('[data-kobo-dither-hint]');
        const descreenRange = form.querySelector('[data-kobo-descreen-range]');
        const descreenInput = form.elements.descreen;
        const syncDitherHint = () => {
          if (!ditherHint) return;
          const mid = form.elements.modelId ? form.elements.modelId.value : '';
          const preset = models.find(p => p && p.id === mid);
          const isColorDev = mid === 'custom' ? Boolean(form.elements.isColor && form.elements.isColor.checked) : Boolean(preset && preset.isColor);
          ditherHint.textContent = isColorDev
            ? _t('提示：16 级墨水屏抖动仅对黑白墨水屏生效，当前彩墨设备会自动跳过抖动。')
            : _t('仅对黑白墨水屏生效；彩墨设备将自动跳过 16 级灰度抖动。');
        };
        const setupCustom = () => {
          const custom = form.elements.modelId.value === 'custom';
          form.querySelector('[data-kobo-custom]').hidden = !custom;
          form.elements.customWidth.required = custom;
          form.elements.customHeight.required = custom;
          syncDitherHint();
        };
        if (descreenRange && descreenInput) {
          descreenRange.oninput = () => {
            const v = Math.max(0, Math.min(100, Math.round(Number(descreenRange.value) || 0)));
            descreenInput.value = String(v);
          };
          descreenInput.oninput = () => {
            const raw = Number(descreenInput.value);
            if (Number.isFinite(raw)) {
              descreenRange.value = String(Math.max(0, Math.min(100, Math.round(raw))));
            }
          };
        }
        if (form.elements.isColor) form.elements.isColor.onchange = syncDitherHint;
        form.elements.modelId.onchange = setupCustom;
        setupCustom();
        form.onsubmit = async event => {
          event.preventDefault();
          const button = form.querySelector('button');
          button.disabled = true;
          try {
            const result = await api(id ? `${koboDeviceAPI}/${encodeURIComponent(id)}` : koboDeviceAPI,
              { method: id ? 'PATCH' : 'POST', body: koboDevicePayload(form.elements), isCurrent });
            if (result.syncUrl) setURL(result.syncUrl);
            await load();
            toast(id ? _t('设备设置已保存') : _t('Kobo 设备已新增'));
          } catch (err) { showError(err); }
          finally { button.disabled = false; }
        };
      }
      for (const row of deviceList.querySelectorAll('[data-kobo-device]')) {
        const url = `${koboDeviceAPI}/${encodeURIComponent(row.dataset.koboDevice)}`;
        const bind = (selector, action) => {
          const button = row.querySelector(selector);
          if (!button) return;
          button.onclick = async () => {
            button.disabled = true;
            try { if (await action()) await load(); }
            catch (err) { showError(err); }
            finally { button.disabled = false; }
          };
        };
        bind('[data-kobo-adopt]', async () => {
          await api(url, { method: 'PATCH', body: { adoptDetectedModel: true }, isCurrent });
          return true;
        });
        bind('[data-kobo-remove]', async () => {
          if (!(await confirmModal(_t('删除设备并停用该同步链接？'), { title: _t('删除 Kobo 设备'), confirmText: _t('确认删除') })) || !isCurrent()) return false;
          await api(url, { method: 'DELETE', isCurrent });
          setURL('');
          return true;
        });
        bind('[data-kobo-rotate]', async () => {
          if (!(await confirmModal(_t('重新生成后，设备上的旧同步链接会失效。'), { title: _t('重新生成同步链接'), confirmText: _t('重新生成') })) || !isCurrent()) return false;
          const result = await api(`${url}/rotate-token`, { method: 'POST', isCurrent });
          setURL(result.syncUrl);
          return true;
        });
        const viewBtn = row.querySelector('[data-kobo-dismissed-view]');
        if (viewBtn) {
          const dev = devicesById.get(row.dataset.koboDevice);
          viewBtn.onclick = () => { if (dev) openKoboDismissedModal(dev, isCurrent, load); };
        }
      }
    };
    try { await load(); }
    catch (err) { if (isCurrent() && err.name !== 'AbortError') deviceList.textContent = err.message; }
  }

  function openKoboDismissedModal(device, isCurrent, onRestored) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const baseURL = `${koboDeviceAPI}/${encodeURIComponent(device.id)}/dismissed`;
    openModal({
      title: _t('{name} · 已在设备端移除', { name: device.name }),
      maxWidth: '560px',
      bodyHTML: `<div id="kobo-dismissed-list"><p class="kobo-muted">${esc(_t('正在加载…'))}</p></div>`,
      footHTML: `<button type="button" class="btn btn-sm" id="kobo-dismissed-close">${esc(_t('关闭'))}</button>` +
        `<button type="button" class="btn btn-sm btn-primary" id="kobo-dismissed-restore-all" hidden>${esc(_t('全部恢复'))}</button>`,
      onMount: () => {
        const listEl = document.getElementById('kobo-dismissed-list');
        const closeBtn = document.getElementById('kobo-dismissed-close');
        const restoreAllBtn = document.getElementById('kobo-dismissed-restore-all');
        if (closeBtn) closeBtn.onclick = closeModal;
        const refresh = async () => {
          try {
            const data = await api(baseURL, { isCurrent });
            if (!isCurrent() || !listEl || !listEl.isConnected) return;
            const items = Array.isArray(data && data.items) ? data.items : [];
            if (restoreAllBtn) restoreAllBtn.hidden = items.length === 0;
            if (!items.length) {
              listEl.innerHTML = `<p class="kobo-muted">${esc(_t('当前没有在设备端移除的书籍。'))}</p>`;
              return;
            }
            listEl.innerHTML = items.map(item => {
              const meta = [];
              if (item.seriesTitle) meta.push(item.seriesTitle);
              else if (item.itemType === 'upload') meta.push(_t('已上传书籍'));
              if (item.dismissedAt) meta.push(_t('移除于 {time}', { time: fmtTime(item.dismissedAt * 1000) }));
              return `<div class="kobo-actions" data-kobo-dismissed-row style="justify-content:space-between;padding:10px 0;border-bottom:1px solid var(--border)">
                <div style="min-width:0;flex:1 1 200px">
                  <div style="font-weight:600;overflow-wrap:anywhere">${esc(item.title || item.itemId)}</div>
                  ${meta.length ? `<div class="kobo-muted" style="font-size:12px">${esc(meta.join(' · '))}</div>` : ''}
                </div>
                <button type="button" class="btn btn-sm" data-kobo-restore-type="${esc(item.itemType)}" data-kobo-restore-id="${esc(item.itemId)}">${esc(_t('恢复'))}</button>
              </div>`;
            }).join('');
            for (const btn of listEl.querySelectorAll('[data-kobo-restore-id]')) {
              btn.onclick = async () => {
                btn.disabled = true;
                try {
                  await api(`${baseURL}/restore`, {
                    method: 'POST',
                    body: { items: [{ itemType: btn.dataset.koboRestoreType, itemId: btn.dataset.koboRestoreId }] },
                    isCurrent,
                  });
                  if (!isCurrent()) return;
                  toast(_t('已恢复，Kobo 下次同步时将重新推送'));
                  if (onRestored) await onRestored();
                  await refresh();
                } catch (err) {
                  if (isCurrent() && err.name !== 'AbortError') toast(err.message, 'error');
                  btn.disabled = false;
                }
              };
            }
          } catch (err) {
            if (!isCurrent() || !listEl || !listEl.isConnected || err.name === 'AbortError') return;
            if (restoreAllBtn) restoreAllBtn.hidden = true;
            listEl.innerHTML = `<p class="kobo-warning">${esc(err.message)}</p>`;
          }
        };
        if (restoreAllBtn) {
          restoreAllBtn.onclick = async () => {
            restoreAllBtn.disabled = true;
            try {
              await api(`${baseURL}/restore`, { method: 'POST', body: { all: true }, isCurrent });
              if (!isCurrent()) return;
              toast(_t('已恢复，Kobo 下次同步时将重新推送'));
              closeModal();
              if (onRestored) await onRestored();
            } catch (err) {
              if (isCurrent() && err.name !== 'AbortError') toast(err.message, 'error');
              restoreAllBtn.disabled = false;
            }
          };
        }
        refresh();
      },
    });
  }

  function koboListControls(enabled) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    return `<label class="check-row"><input type="checkbox" id="kobo-list-sync" ${enabled ? 'checked' : ''}> ${esc(_t('同步到 Kobo'))}</label>
      <button type="button" class="btn btn-sm" id="kobo-preconvert" ${enabled ? '' : 'hidden'}>${esc(_t('预先转换'))}</button>`;
  }

  const KOBO_REMOTE_TRAFFIC_ACK_KEY = 'fk115_kobo_remote_traffic_ack';

  function isKoboRemoteTrafficLibrary(lib, allLibs) {
    if (!lib || typeof lib !== 'object') return false;
    if (lib.requiresRemoteTrafficPrompt === true || lib.hasRemoteLayer === true || lib.hasRemoteSource === true) return true;
    if (lib.requiresRemoteTrafficPrompt === false) return false;
    const pt = String(lib.providerType || '').trim().toLowerCase();
    if (!pt || pt === 'local') return false;
    if (pt === '115' || pt === 'webdav' || pt === 'gdrive' || pt === 'remote_ma' || pt === 'suwayomi') return true;
    if (pt === 'union') {
      const layers = Array.isArray(lib.unionLayers) ? lib.unionLayers : [];
      if (layers.length > 0) return layers.some((ly) => isKoboRemoteTrafficLibrary(ly, allLibs));
      if (Array.isArray(allLibs) && lib.id) {
        const members = allLibs.filter((m) => m && m.unionParentId === lib.id);
        if (members.length > 0) return members.some((m) => isKoboRemoteTrafficLibrary(m, allLibs));
      }
    }
    return false;
  }

  async function confirmRemoteTrafficForKoboIfNeeded({ libraryIds = [], libraries = null } = {}) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const uniqueIDs = Array.from(new Set((Array.isArray(libraryIds) ? libraryIds : []).filter(Boolean)));
    if (uniqueIDs.length === 0) return true;
    try {
      if (typeof localStorage !== 'undefined' && localStorage.getItem(KOBO_REMOTE_TRAFFIC_ACK_KEY) === '1') {
        return true;
      }
    } catch (_) {}

    let allLibs = Array.isArray(libraries) ? libraries : null;
    if (!allLibs) {
      if (typeof state === 'object' && state && Array.isArray(state.libraries) && state.libraries.length > 0) {
        allLibs = state.libraries;
      } else if (typeof ensureLibrariesLoaded === 'function') {
        try {
          await ensureLibrariesLoaded();
          allLibs = (typeof state === 'object' && state && Array.isArray(state.libraries)) ? state.libraries : [];
        } catch (_) {
          allLibs = [];
        }
      } else {
        allLibs = [];
      }
    }
    const byID = new Map(allLibs.filter((l) => l && l.id).map((l) => [l.id, l]));
    const matched = uniqueIDs.map((id) => byID.get(id)).filter(Boolean);
    const remoteLibs = matched.filter((lib) => isKoboRemoteTrafficLibrary(lib, allLibs));
    if (remoteLibs.length === 0) return true;

    if (typeof confirmModal !== 'function') return true;
    const names = remoteLibs.map((lib) => lib.name || lib.id).slice(0, 4).join(_t('、'));
    const suffix = remoteLibs.length > 4 ? _t(' 等 {count} 个远端书库', { count: remoteLibs.length }) : '';
    let rememberChecked = false;
    const ok = await confirmModal(
      _t('检测到所选内容包含非本地/SMB 远端书库（{names}{suffix}）。开启或加入 Kobo 同步后，转换与下发会按需读取远端存储流量，确认继续？', { names, suffix }),
      {
        title: _t('远端书库 Kobo 同步提示'),
        confirmText: _t('确认继续'),
        cancelText: _t('取消'),
        danger: false,
        checkboxLabel: _t('以后不再提示'),
        checkboxId: 'kobo-remote-traffic-ack',
        onRemember: (checked) => { rememberChecked = Boolean(checked); },
      },
    );
    if (ok && rememberChecked) {
      try {
        if (typeof localStorage !== 'undefined') localStorage.setItem(KOBO_REMOTE_TRAFFIC_ACK_KEY, '1');
      } catch (_) {}
    }
    return ok;
  }

  function bindKoboListControls(panel, kind, id, isCurrent, opts = {}) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const toggle = panel.querySelector('#kobo-list-sync');
    const convert = panel.querySelector('#kobo-preconvert');
    toggle.onchange = async () => {
      const koboSync = toggle.checked;
      if (koboSync && typeof confirmRemoteTrafficForKoboIfNeeded === 'function') {
        toggle.disabled = true;
        const ok = await confirmRemoteTrafficForKoboIfNeeded({
          libraryIds: Array.isArray(opts.libraryIds) ? opts.libraryIds : [],
          libraries: opts.libraries,
        });
        if (!ok) {
          toggle.checked = false;
          toggle.disabled = false;
          return;
        }
      }
      toggle.disabled = true;
      try {
        await api(`/api/v1/${kind}/${encodeURIComponent(id)}`, { method: 'PATCH', body: { koboSync }, isCurrent });
        convert.hidden = !koboSync;
        toast(koboSync ? _t('已启用 Kobo 同步') : _t('已关闭 Kobo 同步'));
      } catch (err) {
        toggle.checked = !koboSync;
        if (err.name !== 'AbortError') toast(err.message, 'error');
      } finally { toggle.disabled = false; }
    };
    convert.onclick = async () => {
      convert.disabled = true;
      try {
        const key = kind === 'collections' ? 'collectionId' : 'readListId';
        const result = await api('/admin/api/me/kobo/preconvert', { method: 'POST', body: { [key]: id }, isCurrent });
        toast(_t('已提交 {count} 项转换', { count: result.queuedCount }));
      } catch (err) {
        if (err.name !== 'AbortError') toast(err.message, 'error');
      } finally { convert.disabled = false; }
    };
  }


  function isAndroidClient() {
    return typeof navigator !== 'undefined' && typeof navigator.userAgent === 'string' && navigator.userAgent.includes('FK115Android/');
  }

  function isAndroidLocalClient() {
    return isAndroidClient() && (navigator.userAgent.includes('FK115AndroidLocal/')
      || Boolean(window.FK115AndroidBridge && typeof window.FK115AndroidBridge.isLocalMode === 'function'
        && window.FK115AndroidBridge.isLocalMode()));
  }

  function androidSettingsLink() {
    const _t = typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t : (k) => String(k);
    return `<a class="btn btn-sm" href="/__android/settings">${esc(_t('手机端设置'))}</a>`;
  }

  function friendlyUALabel(ua = '') {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    if (/FK115Android\//i.test(ua)) return 'MangaAlpha Android';
    const platform = /Android/.test(ua) ? 'Android'
      : /iPad|iPhone|iPod/.test(ua) ? 'iOS'
      : /Windows/.test(ua) ? 'Windows'
      : /Macintosh/.test(ua) ? 'macOS'
      : /Linux/.test(ua) ? 'Linux' : '';
    const browser = /Edg(?:A|iOS)?\//.test(ua) ? 'Edge'
      : /(?:Firefox|FxiOS)\//.test(ua) ? 'Firefox'
      : /(?:Chrome|CriOS)\//.test(ua) ? 'Chrome'
      : /Safari\//.test(ua) ? 'Safari' : '';
    return [platform, browser].filter(Boolean).join(' · ') || _t('网页浏览器');
  }

  function accountConnectionRows(devices, sessions, clientConnections) {
    const time = (value) => new Date(value || 0).getTime() || 0;
    const deviceRows = devices.map((device) => ({
      device, sessions: [], current: Boolean(device.current), lastSeen: Number(device.lastSeenAt || 0) * 1000,
    }));
    const rowsByDevice = new Map(deviceRows.map((row) => [row.device.deviceId, row]));
    const currentDeviceRow = deviceRows.find((row) => row.current);
    const sessionRows = [];
    for (const session of sessions) {
      const row = (session.deviceId && rowsByDevice.get(session.deviceId))
        || (session.current ? currentDeviceRow : null);
      const lastSeen = time(session.lastSeenAt);
      if (row) {
        row.sessions.push(session);
        row.current = row.current || Boolean(session.current);
        row.lastSeen = Math.max(row.lastSeen, lastSeen);
      } else {
        sessionRows.push({ session, current: Boolean(session.current), lastSeen });
      }
    }
    const clientRows = clientConnections.map((conn) => ({ conn, lastSeen: time(conn.lastSeenAt) }));
    return [...deviceRows, ...sessionRows, ...clientRows].sort((a, b) =>
      Number(Boolean(b.current)) - Number(Boolean(a.current)) || b.lastSeen - a.lastSeen);
  }

  async function renderAccountDevices(panel, currentDevice, isCurrent, onCount = (_count) => {}) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    if (!panel) return;
    const deviceURL = '/admin/api/me/devices';
    const clientURL = '/admin/api/me/client-connections';
    const sessionURL = '/admin/api/auth/sessions';
    const deviceId = currentDevice?.deviceId ||
      (document.cookie || '').match(/(?:^|;\s*)fk115_device_id=([A-Za-z0-9._-]{4,64})(?:;|$)/)?.[1];
    const defaultLabel = () => window.MangaAlphaAndroid ? 'MangaAlpha Android' : friendlyUALabel(navigator.userAgent);
    await api(deviceURL + '/register', {
      method: 'POST', body: { deviceId, label: currentDevice ? '' : defaultLabel() }, isCurrent,
    }).catch(() => {});
    if (!isCurrent()) return;
    let loadFailed = false;
    const loadList = (url) => api(url, { isCurrent }).catch(() => {
      loadFailed = true;
      return [];
    });
    let [devices, sessions, clientConnections] = await Promise.all([
      loadList(deviceURL),
      loadList(sessionURL),
      api(clientURL, { isCurrent }).catch(() => []),
    ]);
    if (!isCurrent()) return;
    devices = Array.isArray(devices) ? devices : [];
    sessions = Array.isArray(sessions) ? sessions : [];
    clientConnections = Array.isArray(clientConnections) ? clientConnections : [];

    const protocolLabels = new Map([['komga', 'Komga'], ['opds', 'OPDS'], ['userscript', _t('油猴脚本')], ['agent', 'Agent'], ['api', 'API']]);
    const sessionID = (session) => session.id || session.tokenPrefix;
    let editing = null;
    let busy = false;

    function render() {
      if (!isCurrent()) return;
      const rows = accountConnectionRows(devices, sessions, clientConnections);
      const current = rows.find((row) => row.device && row.current)?.device;
      if (current || !loadFailed) state.auth.einkDevice = Boolean(current?.isEink);
      onCount(rows.length);
      panel.innerHTML = `
        ${loadFailed ? `<p class="kobo-muted" role="status">${esc(_t('部分设备或会话加载失败，请重新打开账号设置。'))}</p>` : ''}
        ${rows.length ? `<div class="table-wrap account-connections"><table class="data-table">
          <thead><tr><th>${esc(_t('设备或客户端'))}</th><th>${esc(_t('连接 / Key'))}</th><th>${esc(_t('电纸书模式'))}</th><th>${esc(_t('最近活跃'))}</th><th>${esc(_t('操作'))}</th></tr></thead>
          <tbody>${rows.map(({ device, sessions: linked, session, conn, current, lastSeen }, index) => {
            const ua = device?.userAgent || linked?.find((item) => item.userAgent)?.userAgent || session?.userAgent || conn?.userAgent;
            const label = device?.label || conn?.label || friendlyUALabel(ua);
            const canRename = Boolean(device || conn);
            const editingRow = canRename && editing === (device || conn);
            const offlineIDs = (linked || (session ? [session] : [])).filter((item) => !item.current && sessionID(item)).map(sessionID);
            const protocol = protocolLabels.get(conn?.lastPathKind);
            const authBadge = conn?.authKind === 'apikey'
              ? `<span class="badge badge-accent">🔑 ${esc(_t('Key：{name} ({prefix}…)', { name: conn.apiKeyName || _t('未命名'), prefix: conn.apiKeyPrefix }))}</span>${protocol ? ` <span class="badge">${esc(protocol)}</span>` : ''}`
              : conn?.authKind === 'basic'
                ? `<span class="badge">🔐 ${esc(_t('账号密码'))}${conn.lastPathKind === 'opds' ? ' · OPDS' : ''}</span>`
                : `<span class="badge">🌐 ${esc(device ? _t('网页 / App 登录') : _t('网页 / App 会话'))}</span>`;
            return `<tr data-account-connection="${index}">
              <td>
                <strong>${esc(label)}</strong>
                ${ua ? `<span class="account-connection-ua" title="${esc(ua)}">${esc(ua)}</span>` : ''}
                ${editingRow ? `<form class="inline-action-bar account-connection-rename" data-connection-rename-form>
                  <input aria-label="${esc(_t('设备或客户端名称'))}" value="${esc(label)}" required maxlength="128">
                  <button type="submit" class="btn btn-sm btn-primary">${esc(_t('保存'))}</button>
                  <button type="button" class="btn btn-sm" data-connection-cancel>${esc(_t('取消'))}</button>
                </form>` : ''}
              </td>
              <td class="account-connection-badges">
                ${current ? `<span class="badge badge-accent">${esc(_t('当前设备'))}</span>` : ''}
                ${authBadge}
                ${device?.isEink ? `<span class="badge">${esc(_t('墨水屏模式'))}</span>` : ''}
                ${linked?.length > 1 ? `<span class="badge">${esc(_t('{count} 个会话', { count: linked.length }))}</span>` : ''}
              </td>
              <td>${device ? `<label class="check-row"><input type="checkbox" data-device-eink aria-label="${esc(_t('电纸书模式'))}" ${device.isEink ? 'checked' : ''}>
                ${esc(device.isEink ? _t('已开启') : _t('已关闭'))}</label>` : '<span class="kobo-muted">—</span>'}</td>
              <td>${esc(fmtTime(lastSeen))}</td>
              <td><div class="inline-action-bar">
                ${canRename && !editingRow ? `<button type="button" class="btn btn-sm" data-connection-rename>${esc(_t('改名'))}</button>` : ''}
                ${offlineIDs.length ? `<button type="button" class="btn btn-sm" data-connection-offline>${esc(_t('强制下线'))}</button>` : ''}
                ${device ? `<button type="button" class="btn btn-sm" data-device-delete>${esc(_t('删除'))}</button>` : ''}
                ${conn ? `<button type="button" class="btn btn-sm" data-client-remove>${esc(_t('移除记录'))}</button>` : ''}
                ${conn?.authKind === 'apikey' && conn.apiKeyId ? `<button type="button" class="btn btn-sm" data-client-revoke>${esc(_t('吊销此 Key'))}</button>` : ''}
              </div></td>
            </tr>`;
          }).join('')}</tbody>
        </table></div>` : `<p class="kobo-muted">${esc(_t('暂无已连接设备与客户端。'))}</p>`}`;
      for (const el of panel.querySelectorAll('[data-account-connection]')) {
        const { device, sessions: linked, session, conn } = rows[Number(el.dataset.accountConnection)];
        const rename = el.querySelector('[data-connection-rename]');
        if (rename) rename.onclick = () => {
          editing = device || conn;
          render();
          panel.querySelector('[data-connection-rename-form] input')?.focus();
        };
        const form = el.querySelector('[data-connection-rename-form]');
        if (form) {
          form.querySelector('[data-connection-cancel]').onclick = () => {
            editing = null;
            render();
          };
          form.onsubmit = (event) => {
            event.preventDefault();
            const input = form.querySelector('input');
            const label = input.value.trim();
            if (!label) return;
            return device ? updateDevice(device, { label }) : updateClient(conn, { label });
          };
        }
        const checkbox = el.querySelector('[data-device-eink]');
        if (checkbox) checkbox.onchange = () => updateDevice(device, { isEink: checkbox.checked });
        const removeDevice = el.querySelector('[data-device-delete]');
        if (removeDevice) removeDevice.onclick = () => mutate(async () => {
          if (await confirmModal(_t('删除设备「{name}」？', { name: device.label || device.deviceId }), { confirmText: _t('删除') }) && isCurrent()) {
            await api(deviceURL + '/' + encodeURIComponent(device.deviceId), { method: 'DELETE', isCurrent });
            devices = devices.filter((item) => item !== device);
          }
        });
        const offline = el.querySelector('[data-connection-offline]');
        if (offline) offline.onclick = () => mutate(async () => {
          for (const item of (linked || [session]).filter((s) => !s.current && sessionID(s))) {
            await api(sessionURL + '/' + encodeURIComponent(sessionID(item)), { method: 'DELETE', isCurrent });
            sessions = sessions.filter((s) => s !== item);
          }
          if (isCurrent()) toast(_t('已强制下线'));
        });
        const removeClient = el.querySelector('[data-client-remove]');
        if (removeClient) removeClient.onclick = () => updateClient(conn);
        const revoke = el.querySelector('[data-client-revoke]');
        if (revoke) revoke.onclick = () => mutate(async () => {
          if (!(await confirmModal(_t('确认吊销该 API Key？'), { title: _t('吊销 API Key'), confirmText: _t('确认吊销') })) || !isCurrent()) return;
          await api('/admin/api/auth/api-keys/' + encodeURIComponent(conn.apiKeyId), { method: 'DELETE', isCurrent });
          if (isCurrent()) {
            toast(_t('API Key 已吊销'));
            await renderAccountPage();
          }
        });
      }
    }

    async function mutate(action) {
      if (!isCurrent() || busy) return;
      busy = true;
      panel.querySelectorAll('button, input').forEach((control) => { control.disabled = true; });
      try {
        await action();
      } catch (err) {
        if (isCurrent()) toast(err.message, 'error');
      } finally {
        busy = false;
        render();
      }
    }

    function updateDevice(device, body) {
      return mutate(async () => {
        const updated = await api(deviceURL + '/' + encodeURIComponent(device.deviceId), { method: 'PATCH', body, isCurrent });
        if (!isCurrent()) return;
        devices = devices.map((item) => item === device ? updated : item);
        if (body.label !== undefined) editing = null;
      });
    }

    function updateClient(conn, body) {
      return mutate(async () => {
        const updated = await api(clientURL + '/' + encodeURIComponent(conn.id), {
          method: body ? 'PATCH' : 'DELETE', body, isCurrent,
        });
        if (!isCurrent()) return;
        clientConnections = body
          ? clientConnections.map((item) => item === conn ? updated : item)
          : clientConnections.filter((item) => item !== conn);
        if (editing === conn) editing = null;
      });
    }

    render();
  }

  function renderAccountLangCardHTML() {
    const _i18n = typeof MA === 'object' && MA && MA.i18n ? MA.i18n : null;
    if (!_i18n || typeof _i18n.listLocales !== 'function') return '';
    const locales = _i18n.listLocales();
    if (!Array.isArray(locales) || locales.length === 0) return '';
    const active = typeof _i18n.getUiLang === 'function' ? _i18n.getUiLang() : 'zh-CN';
    const _t = typeof _i18n.t === 'function' ? _i18n.t : (k) => String(k == null ? '' : k);
    return `<div class="card" id="acc-lang-card">
      <h3>语言 / Language</h3>
      <p class="card-hint" style="margin-top:0">${esc(_t('切换网页书架与内置阅读器的界面语言（仅保存在当前浏览器）。'))}</p>
      <div class="pref-grid">
        <div class="pref-field">
          <label for="acc-ui-lang-select">语言 / Language</label>
          <select id="acc-ui-lang-select" data-ui-lang-select>
            ${locales.map((loc) => `<option value="${esc(loc.code)}" ${loc.code === active ? 'selected' : ''}>${esc(loc.autonym)}</option>`).join('')}
          </select>
        </div>
      </div>
    </div>`;
  }

  function lowBandwidthPolicyLabel(policy) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    if (policy === 'force_on') return _t('强制开启');
    if (policy === 'default_on') return _t('默认开启');
    return _t('默认关闭');
  }

  async function renderAccountPage() {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const seq = (typeof state === 'object' && state ? state.routeSeq : 0);
    const uid = state.auth?.userId || '';
    document.title = _t('账号设置 · MangaAlpha');
    renderShell('account', `<div class="boot-splash" style="min-height:40vh"><div class="spinner"></div><p>${esc(_t('正在加载账号设置…'))}</p></div>`);

    try {
      const [me, keys, tracker] = await Promise.all([
        api('/admin/api/me'),
        api('/admin/api/auth/api-keys'),
        api('/admin/api/bangumi/tracker?limit=20').catch(() => null),
      ]);
      if (seq !== (typeof state === 'object' && state ? state.routeSeq : 0) || (state.auth?.userId || '') !== uid) return;
      const content = document.getElementById('page-content');
      if (!content) return;

      const user = (me && me.user) || {};
      let preferences = me?.preferences || {};
      const visibleLibs = (me && Array.isArray(me.visibleLibraries)) ? me.visibleLibraries : [];
      const authorizedLibs = (me && Array.isArray(me.authorizedLibraries))
        ? me.authorizedLibraries
        : visibleLibs.map((l) => Object.assign({}, l, { hidden: false }));
      const hiddenLibIds = (me && Array.isArray(me.hiddenLibraryIds))
        ? me.hiddenLibraryIds
        : authorizedLibs.filter((l) => l && l.hidden).map((l) => l.id);
      const initialHiddenSet = new Set(hiddenLibIds);
      if (state.auth) {
        state.auth.authorizedLibrariesCount = authorizedLibs.length;
        state.auth.hasHiddenLibraries = initialHiddenSet.size > 0;
      }
      const clients = (me && me.clients) || {};
      const isAndroidUA = isAndroidClient();
      const komgaURL = clients.komgaUrl || location.origin;
      const koreaderURL = clients.koreaderOpdsUrl || `${location.origin}/api/opds/v1.2`;
      const komgaOpdsURL = clients.komgaOpdsUrl || `${location.origin}/opds/v1.2/catalog`;
      const tr = tracker || {};
      const trRecords = Array.isArray(tr.records) ? tr.records : [];
      const isAdmin = Boolean(me && me.isAdmin);
      const presetKey = (new URLSearchParams(location.search).get('presetKey') || '').trim();
      const kohariaLink = `<a href="https://github.com/Mister-album/Koharia" target="_blank" rel="noopener noreferrer" style="color:var(--accent)">${esc(_t('Koharia（Android）↗'))}</a>`;
      const mihonLink = `<a href="https://mihon.app/" target="_blank" rel="noopener noreferrer" style="color:var(--accent)">${esc(_t('Mihon（Android）↗'))}</a>`;
      const thirdPartyClientsHTML = _t('第三方 Komga 客户端共用此地址，包括 {koharia}、{mihon}（装有 Komga 扩展）与 KMReader（iOS / macOS）。', { koharia: kohariaLink, mihon: mihonLink });
      const koreaderLink = `<strong><a href="https://koreader.rocks/" target="_blank" rel="noopener noreferrer" style="color:var(--accent)">KOReader ↗</a></strong>`;
      const opdsPluginLink = `<a href="https://github.com/hugo1120/opdsforcomic.koplugin/releases" target="_blank" rel="noopener noreferrer" style="color:var(--accent)"><code>opdsforcomic.koplugin</code> ↗</a>`;
      const apiKeyDescHTML = isAdmin
        ? _t('支持通过 {bearer} 或 {apiKey} 访问 Komga 接口、油猴脚本与 AI Agent 接口（{manifest}），随时可单独吊销。', {
          bearer: `<code>Authorization: Bearer &lt;${esc(_t('密钥'))}&gt;</code>`,
          apiKey: `<code>X-API-Key: &lt;${esc(_t('密钥'))}&gt;</code>`,
          manifest: '<code>GET /api/agent/v1/manifest</code>',
        })
        : _t('可用于 Komga 客户端（{apiKey}）或油猴脚本免密认证，随时可单独吊销。', { apiKey: '<code>X-API-Key</code>' });
      const patLink = `<a href="https://next.bgm.tv/demo/access-token" target="_blank" rel="noopener noreferrer" style="color:var(--accent)">${esc(_t('前往获取 ↗'))}</a>`;

      content.innerHTML = `
        <div class="section-head" style="margin-bottom:14px">
          <div>
            <h2 style="margin:0">${esc(_t('账号设置'))}</h2>
            <div style="font-size:12.5px;color:var(--text-secondary);margin-top:2px">${esc(_t('以下设置仅影响当前登录账号，不会修改其他用户或全服配置。'))}</div>
          </div>
          <div class="kobo-actions">
            ${isAdmin ? `<a href="/admin" data-nav class="btn btn-sm">${esc(_t('前往管理后台 →'))}</a>` : ''}
            <button type="button" class="btn btn-sm" id="acc-logout-btn">${esc(_t('退出登录'))}</button>
          </div>
        </div>

        <div class="grid-2">
          <div class="card">
            <h3>${esc(_t('我的账号与权限'))}</h3>
            <div style="display:grid;gap:8px;font-size:13px;color:var(--text-secondary)">
              <div>${esc(_t('用户名：'))}<strong style="color:var(--text)">${esc(user.username || state.auth.username)}</strong>
                <span class="badge ${isAdmin ? 'badge-accent' : ''}" style="margin-left:6px">${esc(isAdmin ? _t('管理员') : _t('普通用户'))}</span>
              </div>
              <div>${esc(_t('可访问书库：'))}<span id="acc-visible-libs">
                ${visibleLibs.length === 0
                  ? `<span class="badge">${esc(authorizedLibs.length > 0 ? _t('已全部隐藏') : _t('暂无可见书库'))}</span>`
                  : visibleLibs.map((l) => `<a href="/libraries/${encodeURIComponent(l.id)}" data-nav class="badge">${esc(l.name)}</a>`).join(' ')}
              </span></div>
              ${user.allowNsfw ? `
                <div style="margin-top:6px;padding:10px 12px;border-radius:8px;background:var(--bg-input);border:1px solid var(--border)">
                  <label class="check-row" style="font-size:13px;font-weight:600;color:var(--text)">
                    <input type="checkbox" id="acc-show-nsfw" ${user.showNsfw ? 'checked' : ''}>
                    <span>${esc(_t('在书架、Komga 客户端与 OPDS 中显示 NSFW 作品'))}</span>
                  </label>
                  <div style="font-size:12px;color:var(--text-muted);margin-top:4px">${esc(_t('此开关仅影响当前账号视图，不会影响其他用户。'))}</div>
                </div>` : ''}
              <div>
                <label class="check-row">
                  <input type="checkbox" id="acc-low-bandwidth">
                  <span>${esc(_t('省流模式（页面缩放至 1280px / JPEG 75% 节省流量）'))}</span>
                </label>
                <div class="inline-action-bar acc-bandwidth-actions">
                  <span class="badge badge-accent" id="acc-low-bandwidth-policy">${esc(_t('全服策略：{label}', { label: lowBandwidthPolicyLabel(preferences.lowBandwidthPolicy) }))}</span>
                  ${(isAdmin ? '<a href="/admin?tab=settings&section=low-bandwidth" data-nav class="btn btn-sm">全服省流设置 →</a>' : '').replace('全服省流设置 →', () => esc(_t('全服省流设置 →')))}
                </div>
                <p id="acc-low-bandwidth-hint" class="acc-lib-filter-hint" hidden>${esc(_t('管理员已全服强制开启省流模式'))}</p>
                <button type="button" id="acc-low-bandwidth-reset" class="btn btn-sm" hidden>${esc(_t('跟随全服策略'))}</button>
              </div>
              ${authorizedLibs.length > 0 ? `
                <div class="acc-lib-filter-box" id="acc-lib-filter-box">
                  <div class="acc-lib-filter-head">
                    <div>
                      <div class="acc-lib-filter-title">${esc(_t('选择显示的书库'))}</div>
                      <div class="acc-lib-filter-hint">${esc(_t('隐藏后在网页书架、历史、Komga 客户端与 OPDS 目录中不再展示，管理员新增授权书库默认显示；已收藏直链仍可打开'))}</div>
                    </div>
                    <button type="button" class="btn btn-sm" id="acc-libs-show-all">${esc(_t('全部显示'))}</button>
                  </div>
                  <div class="acc-lib-list" id="acc-lib-list">
                    ${authorizedLibs.map((l) => {
                      const shown = !initialHiddenSet.has(l.id);
                      return `
                        <label class="acc-lib-item">
                          <input type="checkbox" class="acc-lib-check" data-acc-lib-id="${esc(l.id)}" ${shown ? 'checked' : ''}>
                          <span class="acc-lib-name" title="${esc(l.name)}">${esc(l.name)}</span>
                          <span class="badge">${esc(providerLabel(l.providerType, l.webdavAccountName))}</span>
                        </label>`;
                    }).join('')}
                  </div>
                </div>` : ''}
            </div>
          </div>

          <form class="card" id="acc-pw-form">
            <h3>${esc(isAdmin ? _t('修改管理员用户名 / 密码') : _t('修改登录密码'))}</h3>
            <p style="font-size:12.5px;color:var(--text-secondary);margin-top:0">
              ${_t('当前用户名：{username}{note}', {
                username: `<code>${esc(user.username || state.auth.username)}</code>`,
                note: esc(isAdmin ? _t('（可仅改用户名、仅改密码或同时修改）') : _t('（用户名由管理员统一维护，不可自助修改）')),
              })}
            </p>
            <div class="field">
              <label>${esc(_t('当前密码'))}</label>
              <input type="password" id="acc-cur-pw" autocomplete="current-password" required>
            </div>
            ${isAdmin ? `
              <div class="field">
                <label>${_t('新用户名（留空保持 {username}）', { username: `<code>${esc(user.username || state.auth.username)}</code>` })}</label>
                <input type="text" id="acc-new-user" autocomplete="username" placeholder="${esc(user.username || state.auth.username)}">
              </div>` : ''}
            <div class="field">
              <label>${esc(isAdmin ? _t('新密码（留空不改密码，修改需至少 8 位）') : _t('新密码（至少 8 位）'))}</label>
              <input type="password" id="acc-new-pw" autocomplete="new-password" ${isAdmin ? '' : 'required'} minlength="8">
            </div>
            <div class="field">
              <label>${esc(_t('确认新密码'))}</label>
              <input type="password" id="acc-new-pw2" autocomplete="new-password" ${isAdmin ? '' : 'required'} minlength="8">
            </div>
            <button type="submit" class="btn btn-primary">${esc(isAdmin ? _t('更新凭据（自动注销其他设备会话）') : _t('保存新密码（自动注销其他设备会话）'))}</button>
          </form>
        </div>

        ${renderAccountLangCardHTML()}

        ${displayPrefCardHTML()}

        <section class="card">
          <h3>${esc(_t('内置阅读器偏好'))}</h3>
          <p>${esc(_t('所有阅读模式、双页错位、翻页方向、滤镜与快捷键默认值均按账号云端同步。'))}</p>
          <a href="/reader/settings/reader?from=account" class="btn btn-sm">${esc(_t('打开全局阅读器设置'))}</a>
        </section>

        <div class="grid-2">
          <div class="card">
            <h3>${esc(_t('阅读客户端接入地址'))}</h3>
            <p style="font-size:12.5px;color:var(--text-secondary);margin-top:0">${esc(_t('使用当前账号的用户名与密码登录。支持 API Key 的客户端也可使用本页生成的个人密钥。'))}</p>
            <div style="display:grid;gap:10px">
              <div>
                <div style="font-size:12px;color:var(--text-secondary);margin-bottom:4px">
                  <a href="https://github.com/xJogger/MangaAlpha/releases/latest" target="_blank" rel="noopener noreferrer" style="color:var(--accent)"><strong>${esc(_t('MangaAlpha 官方 Android 客户端 ↗'))}</strong></a>${esc(_t('（Android 首选）'))}
                  ${isAndroidUA ? `<span class="badge badge-success">${esc(_t('当前客户端'))}</span>` : ''}
                  <div>${esc(_t('首次启动时，选「电纸书模式（连接远程服务器）」或「阅读器模式（连接远程服务器）」，填入下方地址并登录，阅读进度、收藏夹和阅读列表随账号同步。要在 Android 设备上运行自己的书库，请选「服务器 + 阅读器模式（本机内嵌服务）」。'))}</div>
                  <div>${thirdPartyClientsHTML}</div>
                </div>
                <div style="display:flex;gap:6px;align-items:center">
                  <div class="code-box" style="flex:1;min-width:0;margin:0">${esc(komgaURL)}</div>
                  <button type="button" class="btn btn-sm" style="flex-shrink:0" data-acc-copy="${esc(komgaURL)}">${esc(_t('复制'))}</button>
                </div>
              </div>
              <div>
                <div style="font-size:12px;color:var(--text-secondary);margin-bottom:4px">${_t('{koreader} 墨水屏 OPDS（封闭式墨水屏阅读器支持安装 KOReader 的设备，推荐搭配 {plugin} 插件）', { koreader: koreaderLink, plugin: opdsPluginLink })}</div>
                <div style="display:flex;gap:6px;align-items:center">
                  <div class="code-box" style="flex:1;min-width:0;margin:0">${esc(koreaderURL)}</div>
                  <button type="button" class="btn btn-sm" style="flex-shrink:0" data-acc-copy="${esc(koreaderURL)}">${esc(_t('复制'))}</button>
                </div>
              </div>
              <div>
                <div style="font-size:12px;color:var(--text-secondary);margin-bottom:4px"><strong>${esc(_t('标准 Komga OPDS v1.2'))}</strong></div>
                <div style="display:flex;gap:6px;align-items:center">
                  <div class="code-box" style="flex:1;min-width:0;margin:0">${esc(komgaOpdsURL)}</div>
                  <button type="button" class="btn btn-sm" style="flex-shrink:0" data-acc-copy="${esc(komgaOpdsURL)}">${esc(_t('复制'))}</button>
                </div>
              </div>
            </div>
            <div style="margin-top:12px;padding-top:12px;border-top:1px solid var(--border)">
              <div style="font-size:12.5px;font-weight:600;margin-bottom:6px">${esc(_t('Bangumi 浏览器油猴脚本'))}</div>
              <div style="display:flex;flex-wrap:wrap;gap:8px;align-items:center">
                <a class="btn btn-sm" href="/bgm/userscript/latest.user.js" target="_blank" rel="noopener noreferrer">${esc(_t('① 安装 / 更新油猴脚本'))}</a>
                <button type="button" class="btn btn-sm btn-primary" id="acc-us-pair-key">${esc(_t('② 一键配对个人专属 Key 到油猴'))}</button>
              </div>
              <div id="bgm-us-status" style="margin-top:6px;font-size:12px;color:var(--text-muted)"></div>
            </div>
          </div>

          <div class="card" ${presetKey ? 'style="border-color:var(--accent);box-shadow:0 0 0 2px var(--accent-soft)"' : ''}>
            <h3>${esc(_t('我的 API Key（仅作用于当前账号权限）'))}</h3>
            <p style="font-size:12.5px;color:var(--text-secondary);margin-top:0">${apiKeyDescHTML}</p>
            <div class="inline-action-bar" style="margin-bottom:12px">
              <input type="text" id="acc-ak-name" value="${esc(presetKey)}" placeholder="${esc(_t('备注名称，例如：第三方客户端 / 油猴脚本'))}" style="height:36px;padding:0 10px;border-radius:8px;border:1px solid var(--border-strong);background:var(--bg-input);color:var(--text)">
              <button type="button" class="btn btn-primary" id="acc-ak-create">${esc(_t('生成 API Key'))}</button>
            </div>
            <div id="acc-ak-revealed" style="display:none;margin-bottom:12px"></div>
            ${(keys || []).length === 0 ? `<div class="empty-box" style="padding:18px">${esc(_t('暂未创建个人 API Key。'))}</div>` : `
              <div class="table-wrap"><table class="data-table">
                <thead><tr><th>${esc(_t('名称'))}</th><th>${esc(_t('前缀'))}</th><th>${esc(_t('最近使用'))}</th><th>${esc(_t('操作'))}</th></tr></thead>
                <tbody>
                  ${keys.map((k) => `
                    <tr>
                      <td><strong>${esc(k.name)}</strong></td>
                      <td><code>${esc(k.keyPrefix)}…</code></td>
                      <td style="font-size:12px;color:var(--text-muted)">${fmtTime(k.lastUsedAt || k.createdAt)}</td>
                      <td><button type="button" class="btn btn-sm" data-acc-del-ak="${esc(k.id)}">${esc(_t('吊销'))}</button></td>
                    </tr>`).join('')}
                </tbody>
              </table></div>`}
          </div>
        </div>

        ${tracker ? `
        <div class="card">
          <div class="section-head" style="margin-bottom:8px">
            <h3>${esc(_t('我的 Bangumi 进度追踪器（单向自动同步）'))}</h3>
            <div style="display:flex;flex-wrap:wrap;gap:6px;align-items:center">
              ${tr.hasToken
                ? `<span class="badge ${tr.enabled ? 'badge-success' : ''}">${esc(tr.enabled ? _t('已启用自动同步') : _t('已绑定（未开启同步）'))}${tr.nickname || tr.username ? ` · ${esc(tr.nickname || tr.username)}${tr.username ? ` (@${esc(tr.username)})` : ''}` : ''}</span>`
                : `<span class="badge">${esc(_t('未绑定 Bangumi 账号'))}</span>`}
              ${tr.hasToken ? `<span class="badge ${tr.autoRefresh ? 'badge-accent' : ''}">${esc(tr.autoRefresh ? _t('OAuth 自动续期') : 'Personal Access Token')}</span>` : ''}
              ${tr.hasToken && tr.expired ? `<span class="badge badge-danger">${esc(_t('授权已过期'))}</span>` : (tr.hasToken && tr.expiresSoon ? `<span class="badge" style="color:var(--warn);border-color:var(--warn)">${esc(_t('即将到期'))}</span>` : '')}
            </div>
          </div>
          <p style="margin:0 0 12px;font-size:12.5px;color:var(--text-secondary);line-height:1.65">
            ${esc(_t('绑定你自己的 Bangumi 账号后，至少读完一卷或一话（标为已读）时会自动将卷 / 话进度单向同步到你的 Bangumi 收藏（仅翻页未读完不会触发同步，且与其他用户的进度和账号完全隔离）。'))}
          </p>
          ${tr.hasToken ? `
            <div style="display:flex;flex-wrap:wrap;gap:14px;align-items:center;margin-bottom:10px;padding:8px 10px;border-radius:8px;background:var(--bg-input);border:1px solid var(--border);font-size:12px;color:var(--text-secondary)">
              <span>${esc(_t('当前方式：'))}<strong>${esc(tr.autoRefresh ? _t('Bangumi OAuth（自动续期）') : 'Personal Access Token')}</strong></span>
              ${tr.expiresAt ? `<span>${esc(_t('到期：'))}<strong style="color:${tr.expired ? 'var(--danger)' : tr.expiresSoon ? 'var(--warn)' : 'var(--text)'}">${esc(fmtTime(tr.expiresAt))}</strong></span>` : ''}
              ${tr.lastRefreshAt ? `<span>${esc(_t('最近刷新：{time}', { time: fmtTime(tr.lastRefreshAt) }))}</span>` : ''}
              ${tr.lastRefreshError ? `<span style="color:var(--danger)">${esc(_t('最近刷新失败：{error}', { error: tr.lastRefreshError }))}</span>` : ''}
            </div>` : ''}
          <div style="display:flex;flex-wrap:wrap;gap:8px;align-items:center;margin-bottom:12px">
            <button type="button" class="btn btn-sm" id="acc-bgm-oauth-start">${esc(tr.hasToken && tr.autoRefresh ? _t('重新进行 Bangumi OAuth 授权') : _t('使用 Bangumi OAuth 一键授权（推荐）'))}</button>
            ${tr.hasToken && tr.autoRefresh ? `<button type="button" class="btn btn-sm" id="acc-bgm-oauth-refresh">${esc(_t('立即刷新授权'))}</button>` : ''}
            ${tr.hasToken ? `<button type="button" class="btn btn-sm" id="acc-bgm-test">${esc(_t('测试连接'))}</button>` : ''}
            ${tr.hasToken ? `<button type="button" class="btn btn-sm" id="acc-bgm-clear">${esc(_t('解绑清空'))}</button>` : ''}
          </div>
          <form id="acc-bgm-form" style="display:grid;gap:10px">
            <div style="display:flex;flex-wrap:wrap;gap:16px;align-items:center">
              <label class="check-row" style="font-size:13px;font-weight:600;color:var(--text)">
                <input type="checkbox" id="acc-bgm-enabled" ${tr.enabled ? 'checked' : ''}>
                <span>${esc(_t('启用自动单向同步'))}</span>
              </label>
              <label style="display:inline-flex;align-items:center;gap:8px;font-size:12.5px;color:var(--text-secondary)">
                <span>${esc(_t('NSFW 策略：'))}</span>
                <select id="acc-bgm-nsfw-mode" style="height:30px;padding:0 8px;border-radius:7px;border:1px solid var(--border-strong);background:var(--bg-input);color:var(--text)">
                  <option value="skip" ${(tr.nsfwMode || 'skip') === 'skip' ? 'selected' : ''}>${esc(_t('跳过 NSFW 作品不同步（默认）'))}</option>
                  <option value="private" ${tr.nsfwMode === 'private' ? 'selected' : ''}>${esc(_t('以私密收藏（private）同步 NSFW'))}</option>
                </select>
              </label>
              <label class="check-row" style="font-size:12.5px;color:var(--text-secondary)">
                <input type="checkbox" id="acc-bgm-private-default" ${tr.privateDefault ? 'checked' : ''}>
                <span>${esc(_t('新建普通作品收藏时默认设为私密'))}</span>
              </label>
              <button type="submit" class="btn btn-primary btn-sm" id="acc-bgm-save">${esc(_t('保存追踪设置'))}</button>
            </div>
            <details style="border:1px solid var(--border);border-radius:8px;padding:8px 10px;background:var(--bg-input)">
              <summary style="cursor:pointer;font-size:12.5px;font-weight:600;color:var(--text-secondary)">${esc(_t('备选方式：手动粘贴 Personal Access Token 或 OAuth 回调链接'))}</summary>
              <div style="display:grid;gap:10px;margin-top:8px">
                <div>
                  <div style="font-size:12px;color:var(--text-muted);margin-bottom:4px">${_t('Personal Access Token（{link}）：', { link: patLink })}</div>
                  <div class="inline-action-bar">
                    <input type="password" id="acc-bgm-token" autocomplete="off" placeholder="${esc(_t('粘贴 Bangumi Personal Access Token'))}" style="height:30px;padding:0 10px;border-radius:8px;border:1px solid var(--border-strong);background:var(--bg-card);color:var(--text)">
                    <button type="submit" class="btn btn-sm">${esc(_t('验证并保存 PAT'))}</button>
                    <button type="button" class="btn btn-sm" id="acc-bgm-pat-test">${esc(_t('测试输入 Token'))}</button>
                  </div>
                </div>
                <div>
                  <div style="font-size:12px;color:var(--text-muted);margin-bottom:4px">${esc(_t('若 OAuth 弹窗被拦截，可手动粘贴回调 URL 或授权码 code：'))}</div>
                  <div class="inline-action-bar">
                    <input type="text" id="acc-bgm-oauth-manual-code" placeholder="${esc(_t('粘贴回调链接（含 ?code=...）或纯 code'))}" style="height:30px;padding:0 10px;border-radius:8px;border:1px solid var(--border-strong);background:var(--bg-card);color:var(--text)">
                    <button type="button" class="btn btn-sm" id="acc-bgm-oauth-manual-submit">${esc(_t('提交完成授权'))}</button>
                  </div>
                </div>
              </div>
            </details>
          </form>
          <div id="acc-bgm-test-result" style="margin-top:8px;font-size:12.5px"></div>
          ${trRecords.length > 0 ? `
            <div style="margin-top:12px">
              <div style="font-size:12.5px;font-weight:600;margin-bottom:6px;color:var(--text-secondary)">${esc(_t('我的最近同步记录（最多 20 条）'))}</div>
              <div class="table-wrap"><table class="data-table">
                <thead><tr><th>${esc(_t('作品'))}</th><th>${esc(_t('Bangumi 条目'))}</th><th>${esc(_t('状态'))}</th><th>${esc(_t('远端进度'))}</th><th>${esc(_t('更新时间 / 说明'))}</th><th>${esc(_t('操作'))}</th></tr></thead>
                <tbody>
                  ${trRecords.map((rec) => {
                    const statusBadge = rec.status === 'synced'
                      ? `<span class="badge badge-success">${esc(_t('已同步'))}</span>`
                      : rec.status === 'skipped'
                        ? `<span class="badge">${esc(_t('已跳过'))}</span>`
                        : `<span class="badge badge-danger">${esc(_t('失败'))}</span>`;
                    const progParts = [];
                    const tLbl = fmtBgmCollectionType(rec.remoteType);
                    if (tLbl) progParts.push(tLbl);
                    if (Number(rec.remoteVolStatus) > 0) progParts.push(_t('第 {vol} 卷', { vol: Number(rec.remoteVolStatus) }));
                    if (Number(rec.remoteEpStatus) > 0) progParts.push(_t('第 {ep} 话', { ep: Number(rec.remoteEpStatus) }));
                    if (rec.remotePrivate) progParts.push(_t('私密'));
                    return `
                      <tr>
                        <td>${rec.seriesId ? `<a href="/series/${encodeURIComponent(rec.seriesId)}" data-nav style="color:var(--accent);font-weight:500">${esc(rec.seriesTitle || rec.seriesId)}</a>` : esc(rec.seriesTitle || '—')}</td>
                        <td><a href="https://bgm.tv/subject/${rec.bgmSubjectId}" target="_blank" rel="noopener noreferrer" class="badge badge-bgm">#${rec.bgmSubjectId} ↗</a></td>
                        <td>${statusBadge}</td>
                        <td style="font-size:12px">${esc(progParts.join(' · ') || '—')}</td>
                        <td class="cell-wrap" style="font-size:12px;color:${rec.status === 'failed' ? 'var(--danger)' : 'var(--text-muted)'}">${esc(rec.lastError || fmtTime(rec.lastSyncedAt || rec.updatedAt))}</td>
                        <td>${rec.seriesId && rec.status === 'failed' ? `<button type="button" class="btn btn-sm" data-acc-retry-tracker="${esc(rec.seriesId)}">${esc(_t('重试'))}</button>` : ''}</td>
                      </tr>`;
                  }).join('')}
                </tbody>
              </table></div>
            </div>` : ''}
        </div>` : ''}

        <section class="card" id="devices">
          <div class="section-head account-devices-head">
            <h3>${esc(_t('我的设备与连接'))} <span class="badge badge-accent" id="acc-connections-count" role="status">${esc(_t('正在加载'))}</span></h3>
            <div class="inline-action-bar">
              ${'<a href="/kobo-send" data-nav class="btn btn-sm">发送到 Kobo</a>'.replace('发送到 Kobo', () => esc(_t('发送到 Kobo')))}
            </div>
          </div>
          <h4>${esc(_t('已连接设备与客户端'))}</h4>
          <div id="acc-devices">${esc(_t('正在加载设备与客户端…'))}</div>
          <div id="kobo" class="account-kobo">
            <h4>${esc(_t('Kobo 无线书库同步设备'))}</h4>
            <div data-kobo-devices>${esc(_t('正在加载 Kobo 设备…'))}</div>
          </div>
        </section>
      `;

      const isCurrent = () => seq === (typeof state === 'object' && state ? state.routeSeq : 0) && state.auth?.userId === uid && content.isConnected !== false;
      const accLogoutBtn = document.getElementById('acc-logout-btn');
      if (accLogoutBtn) {
        accLogoutBtn.onclick = async (ev) => {
          const topLogout = document.getElementById('logout-btn');
          if (topLogout && typeof topLogout.onclick === 'function') {
            return topLogout.onclick(ev);
          }
          try { await api('/admin/api/auth/logout', { method: 'POST', allow401: true }); } catch (_) {}
          state.authCheckedAt = 0;
          if (typeof bumpCoverVersion === 'function') bumpCoverVersion();
          if (typeof resetDisplayPrefs === 'function') resetDisplayPrefs();
          if (typeof navigate === 'function') navigate('/login', true);
        };
      }
      const kobo = document.getElementById('kobo');
      const countBadge = document.getElementById('acc-connections-count');
      let connectionsCount = 0;
      let koboCount = 0;
      const updateCount = () => {
        if (countBadge && isCurrent()) countBadge.textContent = _t('{count} 个连接', { count: connectionsCount + koboCount });
      };
      void renderKoboDevices(kobo, isCurrent, (count) => {
        koboCount = count;
        updateCount();
      });
      const connectionsLoaded = renderAccountDevices(document.getElementById('acc-devices'), me?.currentDevice, isCurrent, (count) => {
        connectionsCount = count;
        updateCount();
      });
      if (location.hash === '#kobo') {
        void connectionsLoaded.then(() => {
          if (!isCurrent()) return;
          const reduceMotion = window.matchMedia?.('(prefers-reduced-motion: reduce)').matches;
          kobo?.scrollIntoView?.({ block: 'start', behavior: reduceMotion ? 'auto' : 'smooth' });
        });
      }

      const bandwidthToggle = document.getElementById('acc-low-bandwidth');
      const bandwidthHint = document.getElementById('acc-low-bandwidth-hint');
      const bandwidthReset = document.getElementById('acc-low-bandwidth-reset');
      const bandwidthPolicy = document.getElementById('acc-low-bandwidth-policy');
      const syncBandwidth = (saving = false) => {
        const _tBw = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
        const locked = preferences.lowBandwidthPolicy === 'force_on';
        bandwidthToggle.checked = locked || Boolean(preferences.lowBandwidthEffective);
        bandwidthToggle.disabled = locked || saving;
        bandwidthHint.hidden = !locked;
        bandwidthReset.hidden = locked || preferences.lowBandwidthMode == null;
        bandwidthReset.disabled = saving;
        if (bandwidthPolicy) bandwidthPolicy.textContent = _tBw('全服策略：{label}', { label: lowBandwidthPolicyLabel(preferences.lowBandwidthPolicy) });
      };
      async function saveBandwidth(body) {
        syncBandwidth(true);
        try {
          const response = await api('/admin/api/me/preferences', { method: 'PUT', body });
          if (seq === (typeof state === 'object' && state ? state.routeSeq : 0) && state.auth.userId === uid) preferences = response.preferences;
        } catch (err) {
          toast(err.message, 'error');
        } finally {
          syncBandwidth();
        }
      }
      syncBandwidth();
      bandwidthToggle.onchange = () => saveBandwidth({ lowBandwidthMode: bandwidthToggle.checked });
      bandwidthReset.onclick = () => saveBandwidth({ clearLowBandwidthMode: true });

      const nsfwToggle = document.getElementById('acc-show-nsfw');
      if (nsfwToggle) {
        nsfwToggle.onchange = async (e) => {
          const want = e.target.checked;
          const startUser = state.auth.userId || '';
          nsfwToggle.disabled = true;
          try {
            const res = await api('/admin/api/me/preferences', { method: 'PUT', body: { showNsfw: want } });
            if ((state.auth.userId || '') !== startUser) return;
            const persisted = (res && typeof res.showNsfw === 'boolean') ? res.showNsfw : want;
            nsfwToggle.checked = persisted;
            const changed = Boolean(state.auth.showNsfw) !== persisted;
            state.auth.showNsfw = persisted;
            if (changed) bumpCoverVersion();
            state.taxonomies.loaded = false;
            toast(persisted ? _t('已开启显示 NSFW 作品') : _t('已隐藏 NSFW 作品'));
          } catch (err) {
            nsfwToggle.checked = !want;
            toast(err.message, 'error');
          } finally {
            nsfwToggle.disabled = false;
          }
        };
      }

      const libFilterBox = document.getElementById('acc-lib-filter-box');
      if (libFilterBox && authorizedLibs.length > 0) {
        const showAllBtn = document.getElementById('acc-libs-show-all');
        const getLibCheckboxes = () => Array.from(content.querySelectorAll('input[data-acc-lib-id]'));
        let savingLibPrefs = false;
        let lastHiddenIds = Array.from(initialHiddenSet);

        const syncLibFilterUI = (hiddenIds) => {
          const hiddenSet = new Set(hiddenIds);
          getLibCheckboxes().forEach((cb) => {
            const lid = cb.getAttribute('data-acc-lib-id');
            cb.checked = !hiddenSet.has(lid);
          });
          if (showAllBtn) {
            showAllBtn.disabled = savingLibPrefs || hiddenSet.size === 0;
          }
          const visibleBox = document.getElementById('acc-visible-libs');
          if (visibleBox) {
            const nextVisible = authorizedLibs.filter((l) => !hiddenSet.has(l.id));
            visibleBox.innerHTML = nextVisible.length === 0
              ? `<span class="badge">${esc(authorizedLibs.length > 0 ? _t('已全部隐藏') : _t('暂无可见书库'))}</span>`
              : nextVisible.map((l) => `<a href="/libraries/${encodeURIComponent(l.id)}" data-nav class="badge">${esc(l.name)}</a>`).join(' ');
          }
        };

        const setLibControlsDisabled = (disabled) => {
          getLibCheckboxes().forEach((cb) => { cb.disabled = disabled; });
          if (showAllBtn) {
            showAllBtn.disabled = disabled || lastHiddenIds.length === 0;
          }
        };

        const saveHiddenLibraries = async (nextHiddenIds) => {
          if (savingLibPrefs) return;
          const startUser = state.auth.userId || '';
          const startSeq = (typeof state === 'object' && state ? state.routeSeq : 0);
          savingLibPrefs = true;
          setLibControlsDisabled(true);
          try {
            const res = await api('/admin/api/me/preferences', {
              method: 'PUT',
              body: { hiddenLibraryIds: nextHiddenIds },
            });
            if (startSeq !== (typeof state === 'object' && state ? state.routeSeq : 0) || (state.auth.userId || '') !== startUser) return;
            const persistedHidden = (res && Array.isArray(res.hiddenLibraryIds)) ? res.hiddenLibraryIds : nextHiddenIds;
            lastHiddenIds = persistedHidden.slice();
            state.auth.hasHiddenLibraries = persistedHidden.length > 0;
            state.auth.authorizedLibrariesCount = authorizedLibs.length;
            state.taxonomies.loaded = false;
            try {
              const latestLibs = await api('/api/v1/libraries');
              if (startSeq === (typeof state === 'object' && state ? state.routeSeq : 0) && (state.auth.userId || '') === startUser) {
                state.libraries = latestLibs || [];
              }
            } catch (_) {}
            toast(
              persistedHidden.length === 0
                ? _t('已设为显示全部已授权书库')
                : (persistedHidden.length >= authorizedLibs.length
                  ? _t('已隐藏全部已授权书库')
                  : _t('已保存书库显示设置（已隐藏 {count} 个）', { count: persistedHidden.length })),
            );
          } catch (err) {
            if (startSeq === (typeof state === 'object' && state ? state.routeSeq : 0) && (state.auth.userId || '') === startUser) {
              toast(err.message, 'error');
            }
          } finally {
            savingLibPrefs = false;
            if (startSeq === (typeof state === 'object' && state ? state.routeSeq : 0) && (state.auth.userId || '') === startUser) {
              syncLibFilterUI(lastHiddenIds);
              setLibControlsDisabled(false);
            }
          }
        };

        syncLibFilterUI(lastHiddenIds);

        getLibCheckboxes().forEach((cb) => {
          cb.onchange = () => {
            if (savingLibPrefs) {
              syncLibFilterUI(lastHiddenIds);
              return;
            }
            const nextHidden = getLibCheckboxes()
              .filter((el) => !el.checked)
              .map((el) => el.getAttribute('data-acc-lib-id'))
              .filter(Boolean);
            saveHiddenLibraries(nextHidden);
          };
        });

        if (showAllBtn) {
          showAllBtn.onclick = () => {
            if (savingLibPrefs) return;
            syncLibFilterUI([]);
            saveHiddenLibraries([]);
          };
        }
      }

      bindDisplayPrefControls(content);
      if (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.bindLangControls === 'function') {
        MA.i18n.bindLangControls(content);
      }

      document.getElementById('acc-pw-form').onsubmit = async (e) => {
        e.preventDefault();
        const currentPassword = document.getElementById('acc-cur-pw').value;
        const newUsername = isAdmin ? (document.getElementById('acc-new-user')?.value || '').trim() : '';
        const newPassword = document.getElementById('acc-new-pw').value;
        const newPassword2 = document.getElementById('acc-new-pw2').value;
        if (!newUsername && !newPassword) { toast(_t('请填写要修改的新用户名或新密码'), 'error'); return; }
        if (newPassword) {
          if (newPassword.length < 8) { toast(_t('新密码至少需要 8 位字符'), 'error'); return; }
          if (newPassword !== newPassword2) { toast(_t('两次输入的新密码不一致'), 'error'); return; }
        }
        try {
          const updated = await api('/admin/api/auth/credentials', {
            method: 'PUT',
            body: isAdmin ? { currentPassword, newUsername, newPassword } : { currentPassword, newPassword },
            allow401: true,
          });
          if (updated && updated.username) state.auth.username = updated.username;
          toast(isAdmin ? _t('管理员凭据已更新，其他设备会话已自动下线') : _t('登录密码已更新，其他设备会话已自动下线'));
          renderAccountPage();
        } catch (err) { toast(err.message, 'error'); }
      };

      content.querySelectorAll('button[data-acc-copy]').forEach((btn) => {
        btn.onclick = async () => {
          const ok = await copyTextSafeGlobal(btn.getAttribute('data-acc-copy') || '');
          toast(ok ? _t('已复制到剪贴板') : _t('请手动选中复制'), ok ? 'ok' : 'error');
        };
      });

      const accUsPairBtn = document.getElementById('acc-us-pair-key');
      if (accUsPairBtn) {
        accUsPairBtn.onclick = async () => {
          accUsPairBtn.disabled = true;
          const popup = window.open('about:blank', '_blank');
          try {
            const res = await api('/admin/api/bangumi/userscript/pair-key', { method: 'POST' });
            const hash = `server=${encodeURIComponent(location.origin)}&key=${encodeURIComponent(res.key)}`;
            const pairUrl = `${location.origin}${res.pairPath || '/bgm/userscript/pair'}#${hash}`; // #fragment only, never ?key= query (INVARIANT(§6.1))
            if (popup && !popup.closed) popup.location.href = pairUrl;
            else window.location.href = pairUrl;
            const stEl = document.getElementById('bgm-us-status');
            if (stEl) {
              const rotNote = res.rotatedOldKeys > 0 ? _t('（已自动吊销 {count} 个旧油猴 Key）', { count: res.rotatedOldKeys }) : '';
              stEl.innerHTML = `<span style="color:var(--success)">${_t('✅ 已生成新专属 Key（前缀 {prefix}）{rotNote}并打开配对页自动写入油猴存储。若未自动完成，请先点左侧「① 安装 / 更新油猴脚本」。', { prefix: `<code>${esc(res.keyPrefix || '')}</code>`, rotNote: esc(rotNote) })}</span>`;
            }
            toast(_t('已打开配对页同步个人专属 Key 到油猴'));
          } catch (err) {
            if (popup && !popup.closed) popup.close();
            toast(err.message || _t('配对失败'), 'error');
          } finally {
            accUsPairBtn.disabled = false;
          }
        };
      }

      document.getElementById('acc-ak-create').onclick = async () => {
        const name = document.getElementById('acc-ak-name').value.trim();
        if (!name) { toast(_t('请填写 API Key 备注名称'), 'error'); return; }
        const startSeq = (typeof state === 'object' && state ? state.routeSeq : 0);
        const startUser = state.auth.userId || '';
        try {
          const res = await api('/admin/api/auth/api-keys', { method: 'POST', body: { name } });
          if (startSeq !== (typeof state === 'object' && state ? state.routeSeq : 0) || (state.auth.userId || '') !== startUser) return;
          await renderAccountPage();
          if (startSeq !== (typeof state === 'object' && state ? state.routeSeq : 0) || (state.auth.userId || '') !== startUser) return;
          const rev = document.getElementById('acc-ak-revealed');
          if (rev) {
            rev.style.display = '';
            rev.innerHTML = `
              <div style="padding:10px 12px;border-radius:8px;background:var(--success-soft);border:1px solid var(--success)">
                <div style="font-size:12px;font-weight:600;color:var(--success);margin-bottom:4px">${esc(_t('请立即复制保存，此完整密钥仅显示一次：'))}</div>
                <div class="code-box" style="user-select:all">${esc(res.key)}</div>
              </div>`;
          }
        } catch (err) { toast(err.message, 'error'); }
      };

      content.querySelectorAll('button[data-acc-del-ak]').forEach((btn) => {
        btn.onclick = async () => {
          if (!(await confirmModal(_t('确认吊销该 API Key？'), { title: _t('吊销 API Key'), confirmText: _t('确认吊销') }))) return;
          if (!btn.isConnected) return;
          try {
            await api(`/admin/api/auth/api-keys/${encodeURIComponent(btn.getAttribute('data-acc-del-ak'))}`, { method: 'DELETE' });
            toast(_t('API Key 已吊销'));
            renderAccountPage();
          } catch (err) { toast(err.message, 'error'); }
        };
      });

      if (tracker) {
        const oauthStartBtn = document.getElementById('acc-bgm-oauth-start');
        if (oauthStartBtn) {
          oauthStartBtn.onclick = async () => {
            oauthStartBtn.disabled = true;
            const box = document.getElementById('acc-bgm-test-result');
            if (box) box.innerHTML = `<span style="color:var(--text-secondary)">${esc(_t('正在生成 Bangumi OAuth 授权链接…'))}</span>`;
            try {
              const rep = await api('/admin/api/bangumi/tracker/oauth/start', { method: 'POST' });
              state.bgmOAuthLastState = rep.state || '';
              const popup = window.open(rep.authorizeUrl, 'mangaalpha_bgm_oauth', 'width=560,height=720');
              if (!popup && box) {
                box.innerHTML = `<span style="color:var(--warn)">${_t('浏览器拦截了弹窗，请点此 {link}', { link: `<a href="${esc(rep.authorizeUrl)}" target="_blank" rel="noopener noreferrer" style="color:var(--accent);font-weight:600">${esc(_t('手动打开 Bangumi 授权页 ↗'))}</a>` })}</span>`;
              } else if (box) {
                box.innerHTML = `<span style="color:var(--text-secondary)">${esc(_t('已打开 Bangumi 授权窗口，请在弹出的页面中点击「同意授权」…'))}</span>`;
              }
            } catch (err) {
              toast(err.message || _t('启动 OAuth 授权失败'), 'error');
              if (box) box.innerHTML = `<span style="color:var(--danger)">❌ ${esc(err.message)}</span>`;
            } finally {
              oauthStartBtn.disabled = false;
            }
          };
        }
        const oauthRefreshBtn = document.getElementById('acc-bgm-oauth-refresh');
        if (oauthRefreshBtn) {
          oauthRefreshBtn.onclick = async () => {
            oauthRefreshBtn.disabled = true;
            try {
              await api('/admin/api/bangumi/tracker/oauth/refresh', { method: 'POST' });
              toast(_t('Bangumi OAuth 授权已刷新续期'));
              renderAccountPage();
            } catch (err) {
              toast(err.message || _t('刷新失败'), 'error');
              oauthRefreshBtn.disabled = false;
            }
          };
        }
        const manualBtn = document.getElementById('acc-bgm-oauth-manual-submit');
        if (manualBtn) {
          manualBtn.onclick = async () => {
            const val = (document.getElementById('acc-bgm-oauth-manual-code')?.value || '').trim();
            if (!val) { toast(_t('请先粘贴回调链接或授权码 code'), 'error'); return; }
            manualBtn.disabled = true;
            try {
              await api('/admin/api/bangumi/tracker/oauth/exchange', {
                method: 'POST',
                body: { codeOrUrl: val, state: state.bgmOAuthLastState || '' },
              });
              toast(_t('Bangumi OAuth 授权绑定成功'));
              renderAccountPage();
            } catch (err) {
              toast(err.message || _t('换取 OAuth Token 失败'), 'error');
              manualBtn.disabled = false;
            }
          };
        }
        const formEl = document.getElementById('acc-bgm-form');
        if (formEl) {
          formEl.onsubmit = async (e) => {
            e.preventDefault();
            const tokVal = (document.getElementById('acc-bgm-token')?.value || '').trim();
            const payload = {
              enabled: Boolean(document.getElementById('acc-bgm-enabled')?.checked),
              nsfwMode: document.getElementById('acc-bgm-nsfw-mode')?.value || 'skip',
              privateDefault: Boolean(document.getElementById('acc-bgm-private-default')?.checked),
            };
            if (tokVal) payload.accessToken = tokVal;
            try {
              await api('/admin/api/bangumi/tracker/config', { method: 'PUT', body: payload });
              toast(tokVal ? _t('Bangumi Token 验证通过，追踪器配置已保存') : _t('Bangumi 追踪器配置已保存'));
              renderAccountPage();
            } catch (err) { toast(err.message || _t('保存失败'), 'error'); }
          };
        }
        const runAccTrackerTest = async (btn, useInput) => {
          if (!btn) return;
          btn.disabled = true;
          const box = document.getElementById('acc-bgm-test-result');
          const tokVal = useInput ? (document.getElementById('acc-bgm-token')?.value || '').trim() : '';
          if (box) box.innerHTML = `<span style="color:var(--text-secondary)">${esc(_t('正在连接 api.bgm.tv 验证授权…'))}</span>`;
          try {
            const rep = await api('/admin/api/bangumi/tracker/test', {
              method: 'POST',
              body: tokVal ? { accessToken: tokVal } : {},
            });
            if (rep && rep.ok && box) {
              const who = `${rep.nickname || rep.username}${rep.username ? ` (@${rep.username})` : ''}`;
              box.innerHTML = `<span style="color:var(--success)">${esc(_t('✅ 授权有效：{who} · 延迟 {ms} ms', { who, ms: rep.latencyMs }))}</span>`;
            } else if (box) {
              box.innerHTML = `<span style="color:var(--danger)">${esc(_t('❌ 验证失败：{error}', { error: (rep && rep.error) || _t('Token 无效') }))}</span>`;
            }
          } catch (err) {
            if (box) box.innerHTML = `<span style="color:var(--danger)">❌ ${esc(err.message)}</span>`;
          } finally {
            btn.disabled = false;
          }
        };
        const tBtn = document.getElementById('acc-bgm-test');
        if (tBtn) tBtn.onclick = () => runAccTrackerTest(tBtn, false);
        const ptBtn = document.getElementById('acc-bgm-pat-test');
        if (ptBtn) ptBtn.onclick = () => runAccTrackerTest(ptBtn, true);
        const clearBtn = document.getElementById('acc-bgm-clear');
        if (clearBtn) {
          clearBtn.onclick = async () => {
            if (!(await confirmModal(_t('确认解绑并清空个人 Bangumi 追踪器授权？'), { title: _t('解绑 Bangumi 追踪器'), confirmText: _t('确认解绑') }))) return;
            if (!clearBtn.isConnected) return;
            try {
              await api('/admin/api/bangumi/tracker/config', { method: 'PUT', body: { clearToken: true } });
              toast(_t('已解绑 Bangumi 追踪器'));
              renderAccountPage();
            } catch (err) { toast(err.message, 'error'); }
          };
        }
        content.querySelectorAll('button[data-acc-retry-tracker]').forEach((btn) => {
          btn.onclick = async () => {
            const sid = btn.getAttribute('data-acc-retry-tracker');
            btn.disabled = true;
            btn.textContent = _t('同步中…');
            try {
              await api(`/admin/api/series/${encodeURIComponent(sid)}/bangumi/tracker/retry`, { method: 'POST' });
              toast(_t('已重试同步至 Bangumi'));
              renderAccountPage();
            } catch (err) {
              toast(err.message || _t('重试同步失败'), 'error');
              renderAccountPage();
            }
          };
        });
      }
    } catch (err) {
      if (seq !== (typeof state === 'object' && state ? state.routeSeq : 0)) return;
      toast(err.message, 'error');
    }
  }

  // <shard-exports>
  Object.assign(MA.core, { isAndroidClient, isAndroidLocalClient, androidSettingsLink });
  Object.assign(MA.shelf, {
    loadSeriesCollectionsBar, loadBookReadListsBar, openAddSeriesToCollectionModal,
    openAddBookToReadListModal, confirmRemoteTrafficForKoboIfNeeded,
    renderCollections, renderCollectionDetail, renderReadLists, renderReadListDetail,
    renderHistory, renderKoboSend, renderAccountPage,
  });
  // </shard-exports>
})(window.__MA_INTERNAL__);
