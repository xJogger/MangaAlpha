/** @param {MangaAlphaInternal} MA */
(function (MA) {
  'use strict';

  // <shard-imports>
  const { state } = MA;
  const {
    actionMenuItem, api, closeActionMenu, closeModal, confirmModal, displayPref, esc,
    fmtBytes, isAdminUser, navigate, openModal, providerLabel, renderActionMenu,
    renderSeriesTrackerBadge, renderShell, schedulePoll, stopPolling, toast,
  } = MA.core;
  const { alignedGridPageSize, pageGridColumns } = MA.shelf;
  /** @type {MAShelfNamespace['bookSafeHttpURL']} */
  const bookSafeHttpURL = (...args) => MA.shelf.bookSafeHttpURL(...args);
  /** @type {MAShelfNamespace['comicInfoStatusMeta']} */
  const comicInfoStatusMeta = (...args) => MA.shelf.comicInfoStatusMeta(...args);
  /** @type {MAShelfNamespace['loadDetailRetainedBanner']} */
  const loadDetailRetainedBanner = (...args) => MA.shelf.loadDetailRetainedBanner(...args);
  /** @type {MAShelfNamespace['openBangumiMatchModal']} */
  const openBangumiMatchModal = (...args) => MA.shelf.openBangumiMatchModal(...args);
  /** @type {MAShelfNamespace['openBookBangumiModal']} */
  const openBookBangumiModal = (...args) => MA.shelf.openBookBangumiModal(...args);
  /** @type {MAShelfNamespace['openBookCoverModal']} */
  const openBookCoverModal = (...args) => MA.shelf.openBookCoverModal(...args);
  /** @type {MAShelfNamespace['openBookUnlockModal']} */
  const openBookUnlockModal = (...args) => MA.shelf.openBookUnlockModal(...args);
  /** @type {MAShelfNamespace['openMetadataEditModal']} */
  const openMetadataEditModal = (...args) => MA.shelf.openMetadataEditModal(...args);
  /** @type {MAShelfNamespace['loadBookReadListsBar']} */
  const loadBookReadListsBar = (...args) => MA.shelf.loadBookReadListsBar(...args);
  /** @type {MAShelfNamespace['loadSeriesCollectionsBar']} */
  const loadSeriesCollectionsBar = (...args) => MA.shelf.loadSeriesCollectionsBar(...args);
  /** @type {MAShelfNamespace['openAddBookToReadListModal']} */
  const openAddBookToReadListModal = (...args) => MA.shelf.openAddBookToReadListModal(...args);
  /** @type {MAShelfNamespace['openAddSeriesToCollectionModal']} */
  const openAddSeriesToCollectionModal = (...args) => MA.shelf.openAddSeriesToCollectionModal(...args);
  /** @type {MAShelfNamespace['confirmRemoteTrafficForKoboIfNeeded']} */
  const confirmRemoteTrafficForKoboIfNeeded = (...args) => MA.shelf.confirmRemoteTrafficForKoboIfNeeded(...args);
  /** @type {MAShelfNamespace['clearPendingProgressForBook']} */
  const clearPendingProgressForBook = (...args) => MA.shelf.clearPendingProgressForBook(...args);
  /** @type {MAShelfNamespace['clearPendingProgressForBooks']} */
  const clearPendingProgressForBooks = (...args) => MA.shelf.clearPendingProgressForBooks(...args);
  /** @type {MAShelfNamespace['clearPendingProgressForSeries']} */
  const clearPendingProgressForSeries = (...args) => MA.shelf.clearPendingProgressForSeries(...args);
  /** @type {MACoreNamespace['isAccessRevokedError']} */
  const isAccessRevokedError = (...args) => MA.core.isAccessRevokedError(...args);
  /** @type {MAShelfNamespace['mergePendingBookProgress']} */
  const mergePendingBookProgress = (...args) => MA.shelf.mergePendingBookProgress(...args);
  /** @type {MAShelfNamespace['mergePendingSeriesDetailTarget']} */
  const mergePendingSeriesDetailTarget = (...args) => MA.shelf.mergePendingSeriesDetailTarget(...args);
  // </shard-imports>

  // --- Series Detail View (/series/:id) ---

  async function openBatchAppendReadlistsModal(bookIds, userId, isCurrent, opts = {}) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    if (bookIds.length > 500) {
      toast(_t('每次最多加入 500 卷，请减少选择。'), 'error');
      return;
    }
    const headers = { 'X-FK115-User-Id': userId };
    let readlists;
    try {
      const page = await api('/api/v1/readlists?unpaged=true', { headers });
      readlists = page?.content || [];
    } catch (err) {
      if (isCurrent()) toast(err.message, 'error');
      return;
    }
    if (!isCurrent()) return;

    openModal({
      title: _t('加入阅读列表 · {n} 卷', { n: bookIds.length }),
      maxWidth: '520px',
      bodyHTML: `
        ${readlists.length ? `<p>${esc(_t('勾选要追加所选卷的阅读列表。'))}</p>` : ''}
        ${readlists.length ? `<div class="org-picker-list">${readlists.map((rl) => `
          <label class="org-check-item">
            <input type="checkbox" data-batch-readlist="${esc(rl.id)}">
            <span class="org-check-name">${esc(rl.name)}</span>
            <span class="badge">${esc(_t('{n} 册', { n: (rl.bookIds || []).length }))}</span>
          </label>`).join('')}</div>` : `<div class="empty-box">${esc(_t('还没有阅读列表。'))}</div>`}
        <section class="modal-form-section">
          <h4>${esc(_t('或新建阅读列表并加入'))}</h4>
          <div class="field"><label for="batch-rl-name">${esc(_t('名称'))}</label><input id="batch-rl-name" type="text"></div>
          <div class="field"><label for="batch-rl-summary">${esc(_t('简介（可选）'))}</label><textarea id="batch-rl-summary" rows="2"></textarea></div>
        </section>`,
      footHTML: `<button type="button" class="btn btn-primary" id="batch-rl-save" disabled>${esc(_t('加入阅读列表'))}</button>`,
      onMount: (body) => {
        const boxes = Array.from(body.querySelectorAll('input[data-batch-readlist]'));
        const nameInput = document.getElementById('batch-rl-name');
        const summaryInput = document.getElementById('batch-rl-summary');
        const save = document.getElementById('batch-rl-save');
        let busy = false;
        let added = 0;
        let skipped = 0;
        const active = () => save.isConnected && isCurrent();
        const syncSave = () => {
          save.disabled = busy || !(nameInput.value.trim() || boxes.some((box) => box.checked));
        };
        boxes.forEach((box) => { box.onchange = syncSave; });
        nameInput.oninput = syncSave;
        save.onclick = async () => {
          if (save.disabled || !active()) return;
          const selected = boxes.filter((box) => box.checked);
          if (selected.length > 100) {
            toast(_t('每次最多追加到 100 个阅读列表，请减少选择。'), 'error');
            return;
          }
          const selectedKoboSynced = selected.some((box) => {
            const rid = box.getAttribute('data-batch-readlist');
            const rl = readlists.find((x) => x.id === rid);
            return Boolean(rl && rl.koboSync);
          });
          if (selectedKoboSynced && opts && opts.libraryId && typeof confirmRemoteTrafficForKoboIfNeeded === 'function') {
            const ok = await confirmRemoteTrafficForKoboIfNeeded({ libraryIds: [opts.libraryId] });
            if (!ok || !active()) return;
          }
          const name = nameInput.value.trim();
          const summary = summaryInput.value.trim();
          const inputs = [...boxes, nameInput, summaryInput];
          busy = true;
          inputs.forEach((input) => { input.disabled = true; });
          syncSave();
          try {
            if (selected.length) {
              const readlistIds = selected.map((box) => box.getAttribute('data-batch-readlist'));
              const result = await api('/api/v1/readlists/batch-append', {
                method: 'POST', headers, body: { readlistIds, bookIds },
              });
              for (const list of result.updated || []) {
                added += list.addedCount;
                skipped += list.skippedCount;
              }
              selected.forEach((box) => { box.checked = false; });
            }
            if (!active()) return;
            if (name) {
              const created = await api('/api/v1/readlists', {
                method: 'POST', headers, body: { name, summary, ordered: true, bookIds },
              });
              added += created.bookIds.length;
            }
            if (!active()) return;
            toast(_t('已新增 {added} 册，去重跳过 {skipped} 册', { added, skipped }));
            closeModal();
          } catch (err) {
            if (active()) toast(added || skipped ? _t('已新增 {added} 册，去重跳过 {skipped} 册。{msg}', { added, skipped, msg: err.message }) : err.message, 'error');
          } finally {
            busy = false;
            inputs.forEach((input) => { input.disabled = false; });
            syncSave();
          }
        };
      },
    });
  }

  const SERIES_BOOKS_BATCH_SIZE = 60;

  function currentUserId() {
    return state.auth?.authenticated ? state.auth.userId || '' : '';
  }

  // Scope per-user cover version and fk115_cover_nsfw_<uid> state so account or NSFW
  // visibility switches invalidate cached thumbnails via coverThumbURL(). INVARIANT(§1.2, §1.3, §3.1)
  function loadCoverVersion(bump = false) {
    const uid = currentUserId();
    if (!uid) return;
    const key = `fk115_cover_ver_${uid}`;
    const saved = Number(localStorage.getItem(key));
    const previous = Math.max(saved || 0, state.coverVerUserId === uid ? state.coverVer : 0);
    state.coverVer = bump || !previous ? Math.max(Date.now(), previous + 1) : previous;
    state.coverVerUserId = uid;
    localStorage.setItem(key, String(state.coverVer));
    localStorage.setItem('fk115_cover_user_id', uid);
    localStorage.setItem(`fk115_cover_nsfw_${uid}`, String(Boolean(state.auth.showNsfw)));
  }

  function bumpCoverVersion() {
    loadCoverVersion(true);
  }

  function extractCatalogRevision(source) {
    if (source === null || source === undefined || source === '') return null;
    if (typeof source === 'number' || typeof source === 'string') {
      const n = Number(String(source).trim());
      return Number.isFinite(n) && n >= 0 ? Math.floor(n) : null;
    }
    if (typeof source !== 'object') return null;
    const candidates = [
      source.catalogRevision,
      source.catalog_revision,
      source.coverRevision,
      source.shelfRevision && typeof source.shelfRevision === 'object' ? source.shelfRevision.catalog : undefined,
      source.shelf_revision && typeof source.shelf_revision === 'object' ? source.shelf_revision.catalog : undefined,
    ];
    for (const raw of candidates) {
      if (raw === null || raw === undefined || raw === '') continue;
      const n = Number(String(raw).trim());
      if (Number.isFinite(n) && n >= 0) return Math.floor(n);
    }
    return null;
  }

  function syncCatalogRevision(source) {
    const nextRev = extractCatalogRevision(source);
    if (nextRev === null) return false;
    const uid = currentUserId();
    if (!uid) return false;
    const storageKey = `fk115_catalog_rev_${uid}`;
    let storedRev = null;
    try {
      const raw = localStorage.getItem(storageKey);
      if (raw !== null && raw !== '') {
        const parsed = Number(raw);
        if (Number.isFinite(parsed) && parsed >= 0) storedRev = Math.floor(parsed);
      }
    } catch (_) {}
    const memRev = state.catalogRevUserId === uid && typeof state.catalogRev === 'number' && Number.isFinite(state.catalogRev)
      ? state.catalogRev
      : null;
    let prevRev = null;
    if (storedRev !== null && memRev !== null) prevRev = Math.max(storedRev, memRev);
    else if (storedRev !== null) prevRev = storedRev;
    else if (memRev !== null) prevRev = memRev;

    if (prevRev === null) {
      state.catalogRev = nextRev;
      state.catalogRevUserId = uid;
      try { localStorage.setItem(storageKey, String(nextRev)); } catch (_) {}
      return false;
    }
    if (nextRev > prevRev) {
      state.catalogRev = nextRev;
      state.catalogRevUserId = uid;
      try { localStorage.setItem(storageKey, String(nextRev)); } catch (_) {}
      bumpCoverVersion();
      return true;
    }
    if (state.catalogRevUserId !== uid || state.catalogRev !== prevRev) {
      state.catalogRev = prevRev;
      state.catalogRevUserId = uid;
    }
    return false;
  }

  function coverThumbURL(type, id, version = state.coverVer) {
    const uid = currentUserId();
    const scope = uid ? `u=${encodeURIComponent(uid)}&` : '';
    return `/api/v1/${type}/${encodeURIComponent(id)}/thumbnail?${scope}v=${encodeURIComponent(version)}&defer=1&placeholder=1`;
  }

  function isSeriesPath(seriesID) {
    return location.pathname === `/series/${encodeURIComponent(seriesID)}` || location.pathname === `/series/${seriesID}`;
  }

  function resolveSeriesBooksViewMode(seriesID) {
    const ov = (typeof state === 'object' && state && state.seriesBooksViewOverride) || null;
    if (ov && ov.seriesId === seriesID && (ov.mode === 'list' || ov.mode === 'cover')) {
      return ov.mode;
    }
    if (typeof displayPref === 'function') {
      return displayPref('seriesBooksView') === 'cover' ? 'cover' : 'list';
    }
    return 'list';
  }

  function setSeriesBooksViewOverride(seriesID, mode) {
    if (typeof state === 'object' && state) {
      state.seriesBooksViewOverride = {
        seriesId: String(seriesID || ''),
        mode: mode === 'cover' ? 'cover' : 'list',
      };
    }
  }

  function bookCoverSourceLabel(src) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    switch (String(src || 'auto').toLowerCase()) {
      case 'custom': return _t('自定义');
      case 'ext': return _t('离线源');
      case 'bangumi': return 'BGM';
      case 'book': return _t('首页');
      default: return _t('自动');
    }
  }

  async function runBoundedConcurrency(items, limit, shouldContinue, worker) {
    const width = Math.min(limit, items.length);
    const results = [];
    let next = 0;
    const workers = Array.from({ length: width }, async () => {
      while (next < items.length && shouldContinue()) {
        const item = items[next++];
        results.push(await worker(item));
      }
    });
    await Promise.all(workers);
    return results;
  }

  function disconnectBookCoverObserver() {
    if (typeof state === 'object' && state && state.bookCoverObserver) {
      try { state.bookCoverObserver.disconnect(); } catch (_) {}
      state.bookCoverObserver = null;
    }
  }

  function bindSeriesBookCovers(root) {
    disconnectBookCoverObserver();
    if (!root) return;
    const imgs = Array.from(root.querySelectorAll('img[data-src]'));
    if (imgs.length === 0) return;
    const revealImg = (img) => {
      const src = img.getAttribute('data-src');
      if (!src) return;
      img.setAttribute('src', src);
      img.src = src;
      if (typeof img.removeAttribute === 'function') img.removeAttribute('data-src');
    };
    const IO = typeof IntersectionObserver === 'function'
      ? IntersectionObserver
      : (typeof window !== 'undefined' && typeof window.IntersectionObserver === 'function' ? window.IntersectionObserver : null);
    if (!IO) {
      imgs.forEach(revealImg);
      return;
    }
    const observer = new IO((entries) => {
      entries.forEach((entry) => {
        if (entry && (entry.isIntersecting || (typeof entry.intersectionRatio === 'number' && entry.intersectionRatio > 0))) {
          const target = entry.target;
          if (target) {
            revealImg(target);
            if (typeof observer.unobserve === 'function') {
              try { observer.unobserve(target); } catch (_) {}
            }
          }
        }
      });
    }, { rootMargin: '240px 0px' });
    imgs.forEach((img) => observer.observe(img));
    if (typeof state === 'object' && state) state.bookCoverObserver = observer;
  }

  function openBatchMaintModal({ operation, targetType, targetId, targetName, library = null, unionSources = null, libByID = null, onStarted }) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const isCovers = operation === 'batch_book_covers';
    const isRemoteProvider = (pt) => {
      const norm = String(pt || '').trim().toLowerCase();
      return norm === '115' || norm === 'webdav';
    };
    const isRemoteCoverTarget = (() => {
      if (!isCovers || !library) return false;
      const pt = String(library.providerType || '').trim().toLowerCase();
      if (isRemoteProvider(pt)) return true;
      if (pt === 'local') return false;
      if (pt === 'union') {
        const layers = Array.isArray(library.unionLayers) && library.unionLayers.length > 0
          ? library.unionLayers
          : (Array.isArray(unionSources) ? unionSources : []);
        if (layers.length > 0) {
          return layers.some((ly) => {
            if (!ly) return false;
            if (isRemoteProvider(ly.providerType)) return true;
            const mem = ly.memberLibraryId && libByID && typeof libByID.get === 'function'
              ? libByID.get(ly.memberLibraryId)
              : null;
            return Boolean(mem && isRemoteProvider(mem.providerType));
          });
        }
        return true;
      }
      return false;
    })();
    const resolveEffectiveCoverPolicy = () => {
      const explicitEff = String(library?.effectiveCoverPolicy || '').trim().toLowerCase();
      if (explicitEff === 'local_first' || explicitEff === 'metadata_first') return explicitEff;
      const libPolicy = String(library?.coverPolicy || '').trim().toLowerCase();
      if (libPolicy === 'local_first' || libPolicy === 'metadata_first') return libPolicy;
      const globalPolicy = String(
        (typeof state === 'object' && state && state.auth && state.auth.defaultCoverPolicy) || '',
      ).trim().toLowerCase();
      return globalPolicy === 'local_first' ? 'local_first' : 'metadata_first';
    };
    const effectiveCoverPolicy = isCovers ? resolveEffectiveCoverPolicy() : 'metadata_first';
    const defaultUnmatchedOnly = effectiveCoverPolicy !== 'local_first';
    const title = isCovers ? _t('提取归档卷封面 · {name}', { name: targetName }) : _t('批量读取 ComicInfo · {name}', { name: targetName });
    const desc = isCovers
      ? _t('显式从漫画归档第 1 页提取并缓存单卷封面（始终保留自定义上传封面与手动锁定的 Bangumi/外部外源封面，自动跳过固实 RAR 与未解锁加密包）。离线数据库单卷封面请前往「元数据与刮削」按顺延链匹配。')
      : _t('显式按需流式读取漫画归档内的 ComicInfo.xml 并缓存卷元数据（自动跳过固实 RAR、加密包及手工锁定字段）。');
    const extraLabel = _t('顺带补全第 1 页卷封面');
    const unmatchedOnlyLabel = _t('仅补提未匹配外源封面的分卷（取消勾选将一并提取已匹配分卷的第 1 页，仍始终保留自定义上传与手动锁定的外源封面）');
    const forceLabel = isCovers
      ? _t('重新提取已缓存的本地卷封面（仍始终保留自定义上传与手动锁定的外源封面）')
      : _t('强制重读（重新解析已读过 ComicInfo 的卷）');
    openModal({
      title,
      maxWidth: '520px',
      bodyHTML: `
        <p style="margin:0 0 12px;font-size:13px;color:var(--text-secondary);line-height:1.6">${esc(desc)}</p>
        ${isCovers ? `
        <div class="field">
          <label class="check-row">
            <input type="checkbox" id="bm-job-unmatched-only" ${defaultUnmatchedOnly ? 'checked' : ''}>
            <span>${esc(unmatchedOnlyLabel)}</span>
          </label>
        </div>` : `
        <div class="field">
          <label class="check-row">
            <input type="checkbox" id="bm-job-extra">
            <span>${esc(extraLabel)}</span>
          </label>
        </div>`}
        <div class="field" style="margin-bottom:0">
          <label class="check-row">
            <input type="checkbox" id="bm-job-force">
            <span>${esc(forceLabel)}</span>
          </label>
        </div>
      `,
      footHTML: `<button type="button" class="btn btn-primary" id="bm-job-start">${esc(isCovers ? _t('开始提取') : _t('开始执行'))}</button>`,
      onMount: () => {
        const startBtn = document.getElementById('bm-job-start');
        if (!startBtn) return;
        startBtn.onclick = async () => {
          if (startBtn.disabled) return;
          if (isRemoteCoverTarget) {
            const confirmed = await confirmModal(_t('网盘库批量提取第 1 页需要按需拉取归档分片，可能消耗网盘流量或触发限速，确认继续？'), {
              title: _t('确认网盘库提取封面'),
              confirmText: _t('确认继续'),
            });
            if (!confirmed || !startBtn.isConnected || startBtn.disabled) return;
          }
          startBtn.disabled = true;
          const extraChecked = Boolean(document.getElementById('bm-job-extra')?.checked);
          const forceChecked = Boolean(document.getElementById('bm-job-force')?.checked);
          const payload = {
            operation,
            targetType,
            targetId,
            force: forceChecked,
          };
          if (isCovers) {
            const unmatchedOnly = Boolean(document.getElementById('bm-job-unmatched-only')?.checked);
            payload.fallbackPage1 = true;
            payload.extractPage1 = true;
            payload.includeMatched = !unmatchedOnly;
          } else {
            payload.extractPage1 = extraChecked;
          }
          try {
            await api('/admin/api/maintenance-jobs', { method: 'POST', body: payload });
            toast(isCovers ? _t('提取归档卷封面任务已加入队列') : _t('批量读取 ComicInfo 任务已加入队列'));
            closeModal();
            if (onStarted) onStarted();
          } catch (err) {
            if (startBtn.isConnected) startBtn.disabled = false;
            toast(err.message, 'error');
          }
        };
      },
    });
  }

  function pickStartBook(books, target = null, readCount = 0) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const serverBook = target?.bookId ? {
      id: target.bookId, name: target.bookName, metadata: { title: target.bookTitle },
      readProgress: { page: target.page, completed: target.completed },
    } : null;
    if (!serverBook && !books?.length) return null;
    const bookLabel = (b) => b.metadata?.title || b.name;
    let inProg = serverBook && target.inProgress ? serverBook : null;
    if (!serverBook) {
      let latest = -Infinity;
      for (const book of books) {
        const progress = book.readProgress;
        if (!progress || progress.completed || !(progress.page > 0)) continue;
        const updated = Date.parse(progress.lastModified);
        const time = Number.isNaN(updated) ? -Infinity : updated;
        if (!inProg || time > latest) {
          inProg = book;
          latest = time;
        }
      }
    }
    if (inProg) {
      const mid = bookLabel(inProg);
      const page = inProg.readProgress.page;
      return {
        book: inProg,
        page,
        prefix: `${_t('继续阅读')} ·\u00a0`,
        middle: mid,
        suffix: _t('（第 {page} 页）', { page }),
        fullLabel: _t('继续阅读 · {title}（第 {page} 页）', { title: mid, page }),
      };
    }
    const firstUnread = serverBook
      ? (target.allRead ? null : serverBook)
      : books.find((b) => !b.readProgress || !b.readProgress.completed);
    if (firstUnread) {
      const hasAnyRead = serverBook ? readCount > 0 : books.some((b) => b.readProgress?.completed);
      if (hasAnyRead) {
        const mid = bookLabel(firstUnread);
        return {
          book: firstUnread,
          page: 1,
          prefix: `${_t('继续读下一卷')} ·\u00a0`,
          middle: mid,
          suffix: '',
          fullLabel: _t('继续读下一卷 · {title}', { title: mid }),
        };
      }
      const startLabel = _t('开始阅读');
      return {
        book: firstUnread,
        page: 1,
        prefix: startLabel,
        middle: '',
        suffix: '',
        fullLabel: startLabel,
      };
    }
    const rereadLabel = _t('从第一卷重读');
    return {
      book: serverBook || books[0],
      page: 1,
      prefix: rereadLabel,
      middle: '',
      suffix: '',
      fullLabel: rereadLabel,
    };
  }

  function seriesBooksBatchSize(mode, grid) {
    if (mode !== 'cover') return SERIES_BOOKS_BATCH_SIZE;
    const cols = pageGridColumns(grid || document.getElementById('series-books-body')
      || document.getElementById('series-books-measure'));
    const alignedSize = alignedGridPageSize(SERIES_BOOKS_BATCH_SIZE, cols);
    // Keep cover batches within the existing fetch budget.
    return alignedSize > SERIES_BOOKS_BATCH_SIZE && alignedSize > cols ? alignedSize - cols : alignedSize;
  }

  async function renderSeriesDetail(seriesID, { boundNSFW = false, nsfwHiddenNotice = '', silent = false, throwOnAccessError = false, throwOnError = false, booksLimit = undefined, signal = null } = {}) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const seq = (typeof state === 'object' && state ? state.routeSeq : 0);
    const reqSeq = (state.seriesDetailReqSeq = (state.seriesDetailReqSeq || 0) + 1);
    const uid = currentUserId();
    const prevScrollX = silent && typeof window !== 'undefined' && typeof window.scrollX === 'number' ? window.scrollX : 0;
    const prevScrollY = silent && typeof window !== 'undefined' && typeof window.scrollY === 'number' ? window.scrollY : 0;
    const maintOpen = silent ? Boolean(document.getElementById('series-maint-panel')?.open) : false;
    if (!silent) {
      renderShell('libraries', `
        <div class="boot-splash" style="min-height:45vh"><div class="spinner"></div><p>${esc(_t('正在读取作品详情…'))}</p></div>
        <div class="card series-books-measure" aria-hidden="true"><div class="poster-grid" id="series-books-measure"></div></div>`);
    }
    const isCurrent = () => reqSeq === state.seriesDetailReqSeq && seq === (typeof state === 'object' && state ? state.routeSeq : 0) && uid === currentUserId();
    const opts = signal ? { isCurrent, signal } : { isCurrent };
    try {
      const batchSize = seriesBooksBatchSize(resolveSeriesBooksViewMode(seriesID));
      const visibleCount = booksLimit ?? (silent && state.seriesBooks?.seriesId === seriesID
        ? state.seriesBooks.seriesBooksBatchLimit : batchSize);
      const limit = Math.min(500, Math.max(batchSize, visibleCount));
      const detail = await api(`/admin/api/series/${encodeURIComponent(seriesID)}/detail?booksLimit=${limit}&booksOffset=0&includeMaint=0`, opts);
      while (isCurrent() && detail.hasMoreBooks && detail.books.length < visibleCount) {
        const offset = detail.books.length;
        const size = Math.min(500, visibleCount - offset);
        const slice = await api(`/admin/api/series/${encodeURIComponent(seriesID)}/detail?booksOnly=1&booksLimit=${size}&booksOffset=${offset}`, opts);
        if (!isCurrent()) return false;
        detail.books.push(...slice.books);
        Object.assign(detail.bookExtras, slice.bookExtras);
        detail.hasMoreBooks = Boolean(slice.books.length && slice.hasMoreBooks);
      }
      if (!isCurrent() || (silent && !isSeriesPath(seriesID))) return false;
      if (booksLimit !== undefined && state.seriesBooks?.seriesId === seriesID && state.seriesBooks.userId === uid) {
        state.seriesBooks.seriesBooksBatchLimit = Math.min(
          detail.books.length, Math.max(state.seriesBooks.seriesBooksBatchLimit, booksLimit),
        );
      }
      paintSeriesDetail(seriesID, detail, []);
      if (silent) {
        const panel = document.getElementById('series-maint-panel');
        if (maintOpen && panel) panel.open = true;
        if (typeof window !== 'undefined' && typeof window.scrollTo === 'function') {
          window.scrollTo(prevScrollX, prevScrollY);
        }
      }
      return true;
    } catch (err) {
      if (reqSeq !== state.seriesDetailReqSeq || seq !== (typeof state === 'object' && state ? state.routeSeq : 0) || uid !== currentUserId()) return false;
      if ((boundNSFW || nsfwHiddenNotice) && !state.auth.showNsfw && (err.status === 404 || err.code === 'NOT_FOUND')) {
        toast(nsfwHiddenNotice || _t('已绑定 Bangumi。所属系列已标记为 NSFW，在当前显示设置下已隐藏。'));
        navigate('/libraries');
        return false;
      }
      if (throwOnError || (throwOnAccessError && typeof isAccessRevokedError === 'function' && isAccessRevokedError(err))) throw err;
      if (!silent) {
        document.title = 'MangaAlpha';
        const content = document.getElementById('page-content');
        if (content) {
          content.innerHTML = `<section class="section"><div class="empty-box">${esc(_t('无法加载该作品：{msg}', { msg: err.message }))} <a href="/" data-nav class="btn btn-sm">${esc(_t('返回书架首页'))}</a></div></section>`;
        } else {
          toast(err.message, 'error');
        }
      }
      return false;
    }
  }

  function paintSeriesDetail(seriesID, detail, maintJobs) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    closeActionMenu();
    disconnectBookCoverObserver();
    const s = detail.series;
    const meta = s.metadata || {};
    const booksMeta = s.booksMetadata || {};
    const rawMeta = detail.rawMeta || {};
    const rawBooks = detail.books || [];
    const mergeBook = (book) => (typeof mergePendingBookProgress === 'function' ? mergePendingBookProgress(book) : book);
    const books = rawBooks.map(mergeBook);
    const extras = detail.bookExtras || {};
    let bookMaint = {};
    const booksTotal = detail.booksTotal ?? books.length;
    let hasMoreBooks = Boolean(detail.hasMoreBooks);
    let booksLoading = false;
    let readBooksCount = detail.readBooksCount ?? books.filter((book) => book.readProgress?.completed).length;
    let startTarget = detail.startTarget;
    if (typeof mergePendingSeriesDetailTarget === 'function') {
      const merged = mergePendingSeriesDetailTarget(seriesID, books, rawBooks, detail.startTarget, readBooksCount, booksTotal, hasMoreBooks);
      startTarget = merged.startTarget;
      readBooksCount = merged.readBooksCount;
    }
    const lib = detail.library || {};
    const title = meta.title || detail.originalName;
    document.title = `${title} · MangaAlpha`;

    const effectiveOneShot = Boolean(detail.effectiveOneShot ?? s.oneshot);
    const fileBackedOneShot = Boolean(detail.fileBackedOneShot ?? (effectiveOneShot && !detail.oneShotOverride));
    const oneShotOverride = Boolean(detail.oneShotOverride);
    const canToggleOneShot = Boolean(detail.canToggleOneShot);
    const isOneShotView = effectiveOneShot && books.length === 1;
    const oneShotBook = isOneShotView ? books[0] : null;
    const oneShotBookDetail = isOneShotView ? (detail.oneShotBookDetail || null) : null;
    const rawOneShotBookObj = isOneShotView ? ((oneShotBookDetail && oneShotBookDetail.book) || oneShotBook) : null;
    const oneShotBookObj = rawOneShotBookObj ? mergeBook(rawOneShotBookObj) : null;
    const oneShotBookMeta = (oneShotBookObj && oneShotBookObj.metadata) || {};
    const oneShotExtra = oneShotBook ? (extras[oneShotBook.id] || {}) : {};
    if (isOneShotView && oneShotBookDetail && !oneShotBookDetail.rawBookMeta) {
      oneShotBookDetail.rawBookMeta = {};
    }
    const oneShotRawBookMeta = isOneShotView
      ? ((oneShotBookDetail && oneShotBookDetail.rawBookMeta) || oneShotExtra)
      : {};
    const oneShotBookTitle = isOneShotView
      ? ((oneShotBookMeta.title || '').trim() || oneShotBookObj?.name || title)
      : '';
    const inferArchiveType = (name) => {
      const m = String(name || '').match(/\.([A-Za-z0-9]+)$/);
      return m ? m[1].toUpperCase() : '';
    };
    const resolveBookEPUBLayout = (bookObj, detailObj) => String((detailObj && detailObj.epubLayout) || (bookObj && bookObj.epubLayout) || '').trim();
    const resolveBookEPUBModeOverride = (bookObj, detailObj) => String((detailObj && detailObj.epubModeOverride) || (bookObj && bookObj.epubModeOverride) || '').trim();
    const resolveBookDownloadURL = (bookObj, detailObj) => String((detailObj && detailObj.fileDownloadUrl) || (bookObj && bookObj.fileDownloadUrl) || '').trim();
    const epubLayoutBadgeHTML = (layout) => {
      if (layout === 'reflow') return `<span class="badge badge-warn" data-epub-badge="reflow">${esc(_t('EPUB · 文本'))}</span>`;
      if (layout === 'drm') return '<span class="badge badge-danger" data-epub-badge="drm">EPUB · DRM</span>';
      return '';
    };
    const epubNoticeHTML = (layout, idAttr = '') => {
      if (layout === 'reflow') {
        return `<div class="epub-notice"${idAttr ? ` id="${idAttr}"` : ''} role="status"><span>${esc(_t('该文件为文字排版型 EPUB，不支持在线按页看图，可下载原文件或通过 Kobo 无线同步阅读。'))}</span></div>`;
      }
      if (layout === 'drm') {
        return `<div class="epub-notice is-drm"${idAttr ? ` id="${idAttr}"` : ''} role="status"><span>${esc(_t('该 EPUB 受 DRM 保护，暂不支持在线解析阅读，可下载原文件。'))}</span></div>`;
      }
      return '';
    };

    const oneShotArchiveType = isOneShotView
      ? ((oneShotBookDetail && oneShotBookDetail.archiveType) || inferArchiveType(oneShotBookObj?.name))
      : '';
    const oneShotMediaType = isOneShotView ? (oneShotBookObj?.media?.mediaType || '') : '';
    const oneShotPagesCount = isOneShotView ? Number(oneShotBookObj?.media?.pagesCount || 0) : 0;
    const oneShotEpubLayout = isOneShotView ? resolveBookEPUBLayout(oneShotBookObj, oneShotBookDetail) : '';
    const oneShotEpubModeOverride = isOneShotView ? resolveBookEPUBModeOverride(oneShotBookObj, oneShotBookDetail) : '';
    const oneShotFileDownloadUrl = isOneShotView ? resolveBookDownloadURL(oneShotBookObj, oneShotBookDetail) : '';
    const oneShotIsNonComicEPUB = oneShotEpubLayout === 'reflow' || oneShotEpubLayout === 'drm';
    const oneShotCanToggleEPUBMode = Boolean(oneShotFileDownloadUrl && oneShotEpubLayout !== 'drm');
    const oneShotSize = isOneShotView
      ? (oneShotBookObj?.size || (oneShotBookObj?.sizeBytes ? fmtBytes(oneShotBookObj.sizeBytes) : detail.totalSize) || '')
      : '';
    const oneShotEncrypted = Boolean(oneShotBookDetail && oneShotBookDetail.encrypted);
    const oneShotUnlocked = Boolean(oneShotBookDetail && oneShotBookDetail.unlocked);
    const oneShotCiMeta = isOneShotView
      ? (typeof comicInfoStatusMeta === 'function'
        ? comicInfoStatusMeta(oneShotRawBookMeta.comicInfoStatus)
        : { label: oneShotRawBookMeta.comicInfoStatus ? _t('ComicInfo：{status}', { status: oneShotRawBookMeta.comicInfoStatus }) : _t('ComicInfo：未读取'), cls: '' })
      : null;
    const oneShotBookBgmID = isOneShotView
      ? Number((oneShotBookDetail && oneShotBookDetail.bgmVolume && oneShotBookDetail.bgmVolume.subjectId) || oneShotRawBookMeta.bgmSubjectId || 0)
      : 0;
    const oneShotBookExtSrcID = isOneShotView
      ? ((oneShotBookDetail && oneShotBookDetail.extSource && oneShotBookDetail.extSource.sourceId) || oneShotRawBookMeta.extSourceId || '')
      : '';
    const oneShotBookExtEntryID = isOneShotView
      ? ((oneShotBookDetail && oneShotBookDetail.extSource && oneShotBookDetail.extSource.entryId) || oneShotRawBookMeta.extEntryId || '')
      : '';
    const oneShotBookExtSrcName = isOneShotView
      ? ((oneShotBookDetail && oneShotBookDetail.extSource && oneShotBookDetail.extSource.sourceName) || (state.extSourceNames && state.extSourceNames[oneShotBookExtSrcID]) || oneShotBookExtSrcID)
      : '';
    const oneShotUnionSources = isOneShotView
      ? ((oneShotBookDetail && Array.isArray(oneShotBookDetail.unionSources) && oneShotBookDetail.unionSources.length > 0)
        ? oneShotBookDetail.unionSources
        : (Array.isArray(oneShotExtra.unionSources) ? oneShotExtra.unionSources : []))
      : [];
    const oneShotReleaseDate = isOneShotView ? (oneShotBookMeta.releaseDate || rawMeta.releaseDate || '') : '';
    const safeHttp = typeof bookSafeHttpURL === 'function'
      ? bookSafeHttpURL
      : ((raw) => (/^https?:\/\/\S+$/i.test(String(raw || '').trim()) ? String(raw || '').trim() : ''));
    const oneShotSafeLinks = isOneShotView
      ? (Array.isArray(oneShotBookMeta.links) ? oneShotBookMeta.links : [])
        .map((l) => ({ label: (l && l.label) || (l && l.url) || _t('链接'), url: safeHttp(l && l.url) }))
        .filter((l) => l.url)
      : [];

    const coverSrc = rawMeta.coverSource || 'auto';
    const bgmID = rawMeta.bgmSubjectId || 0;
    const extSourceID = rawMeta.extSourceId || '';
    const extEntryID = rawMeta.extEntryId || '';
    const hasExtBind = Boolean(extSourceID && extEntryID);
    const extSourceName = detail.extSourceName || rawMeta.extSourceName || (state.extSourceNames && state.extSourceNames[extSourceID]) || extSourceID;
    const bgmScore = typeof rawMeta.bgmScore === 'number' && rawMeta.bgmScore > 0 ? rawMeta.bgmScore.toFixed(1) : '';
    const authors = (() => {
      const list = [];
      const seen = new Set();
      const pushAuthors = (arr) => {
        for (const a of (Array.isArray(arr) ? arr : [])) {
          if (!a || !a.name) continue;
          const role = a.role || 'writer';
          const key = `${String(a.name).trim().toLowerCase()}|${String(role).trim().toLowerCase()}`;
          if (seen.has(key)) continue;
          seen.add(key);
          list.push(a);
        }
      };
      pushAuthors(rawMeta.authors);
      if (isOneShotView) pushAuthors(oneShotBookMeta.authors);
      return list;
    })();
    const genres = (meta.genres || []);
    const mergedTags = (() => {
      const seen = new Set();
      const out = [];
      for (const rawTag of (Array.isArray(meta.tags) ? meta.tags : [])) {
        const val = String(rawTag || '').trim();
        if (!val) continue;
        const key = val.toLowerCase();
        if (seen.has(key)) continue;
        seen.add(key);
        out.push({ value: val, fromBooks: false });
      }
      const bookAggTags = Array.isArray(booksMeta.tags) && booksMeta.tags.length > 0
        ? booksMeta.tags
        : (isOneShotView && Array.isArray(oneShotBookMeta.tags) ? oneShotBookMeta.tags : []);
      for (const rawTag of bookAggTags) {
        const val = String(rawTag || '').trim();
        if (!val) continue;
        const key = val.toLowerCase();
        if (seen.has(key)) continue;
        seen.add(key);
        out.push({ value: val, fromBooks: true });
      }
      return out;
    })();
    const altTitles = (meta.alternateTitles || []);

    const seriesSummaryText = String(meta.summary || '').trim();
    const fallbackBookSummary = String(booksMeta.summary || (isOneShotView ? oneShotBookMeta.summary : '') || '').trim();
    const fallbackSummaryNumber = String(booksMeta.summaryNumber || (isOneShotView ? oneShotBookMeta.number : '') || '').trim();
    const useBookSummaryFallback = !seriesSummaryText && Boolean(fallbackBookSummary);
    const fallbackSummarySourceLabel = fallbackSummaryNumber
      ? _t('简介来自第 {n} 卷', { n: fallbackSummaryNumber })
      : _t('简介来自单卷元数据');

    const content = document.getElementById('page-content');
    if (!content) return;
    const admin = Boolean(isAdminUser() || (state.auth && state.auth.isAdmin === undefined && state.auth.role === 'admin'));
    const initialViewMode = resolveSeriesBooksViewMode(seriesID);
    const userId = currentUserId();
    if (state.seriesBooks?.seriesId !== seriesID || state.seriesBooks.userId !== userId) {
      state.seriesBooks = {
        seriesId: seriesID,
        userId,
        seriesBooksBatchLimit: seriesBooksBatchSize(initialViewMode),
        userLoadedMore: false,
        batchSelectMode: false,
        batchBusy: false,
        selectedBookIds: new Set(),
        progressVersion: 0,
      };
    }
    const seriesBooks = state.seriesBooks;
    const { selectedBookIds } = seriesBooks;
    const seq = (typeof state === 'object' && state ? state.routeSeq : 0);
    const onSameSeries = () => state.seriesBooks === seriesBooks &&
      isSeriesPath(seriesID) && currentUserId() === userId;
    const onCurrentSeries = () => seq === (typeof state === 'object' && state ? state.routeSeq : 0) && onSameSeries();
    let useSeriesProgressCounts = true;

    const renderSeriesActions = () => {
      const actionTarget = pickStartBook(books, startTarget, readBooksCount);
      const allRead = booksTotal > 0 && readBooksCount >= booksTotal;
      const hasAnyProgress = (useSeriesProgressCounts && (s.booksReadCount > 0 || s.booksInProgressCount > 0)) ||
        readBooksCount > 0 || startTarget?.inProgress ||
        books.some((book) => book.readProgress && (book.readProgress.completed || book.readProgress.page > 0));
      const resetAction = hasAnyProgress && !allRead ? actionMenuItem(_t('重置未读'), 'id="btn-reset-series-read"') : '';
      const retryTrackerAction = detail.tracker?.status === 'failed' ? actionMenuItem(_t('重试 Bangumi 追番同步'), 'id="btn-retry-bgm-tracker"') : '';
      if (isOneShotView && oneShotBookObj) {
        const osRp = oneShotBookObj.readProgress;
        const osInProg = Boolean(osRp && !osRp.completed && osRp.page > 0);
        const osCompleted = Boolean(osRp && osRp.completed);
        const osStartPg = osInProg ? osRp.page : 1;
        const osReadLabel = osInProg
          ? _t('继续阅读（第 {page} 页）', { page: osRp.page })
          : (osCompleted ? _t('重新阅读') : _t('开始阅读'));
        const seriesBoundForBook = Boolean(oneShotBookDetail?.seriesBangumiBound || bgmID > 0);
        const showBookBgmItem = seriesBoundForBook || oneShotBookBgmID > 0;
        const osPrimaryActionHTML = oneShotIsNonComicEPUB
          ? (oneShotFileDownloadUrl
            ? `<a href="${esc(oneShotFileDownloadUrl)}" download class="btn btn-primary" id="btn-oneshot-download-epub">${esc(_t('下载 EPUB'))}</a>`
            : '')
          : `<a href="/reader/series/${encodeURIComponent(seriesID)}/book/${encodeURIComponent(oneShotBookObj.id)}?page=${osStartPg}" class="btn btn-primary btn-cta-read" data-oneshot-read-link title="${esc(osReadLabel)}"><span class="btn-part-fixed">▶\u00a0${esc(osReadLabel)}</span></a>${oneShotFileDownloadUrl ? `<a href="${esc(oneShotFileDownloadUrl)}" download class="btn" id="btn-oneshot-download-epub">${esc(_t('下载 EPUB'))}</a>` : ''}`;
        return `
          ${osPrimaryActionHTML}
          <button type="button" class="btn" id="btn-series-collections">${esc(_t('+ 收藏夹'))}</button>
          <button type="button" class="btn" id="btn-oneshot-readlist">${esc(_t('+ 阅读列表'))}</button>
          ${oneShotEncrypted ? `<button type="button" class="btn" id="btn-oneshot-unlock-archive">${esc(oneShotUnlocked ? _t('重新解锁归档') : _t('解锁加密归档'))}</button>` : ''}
          ${allRead
            ? `<button type="button" class="btn" id="btn-reset-series-read">${esc(_t('标为未读'))}</button>`
            : `<button type="button" class="btn" id="btn-mark-series-read">${esc(_t('标为已读'))}</button>`}
          ${admin ? renderActionMenu(_t('管理 ▾'), `
            <div class="action-menu-group-label">${esc(_t('元数据'))}</div>
            ${actionMenuItem(_t('元数据匹配 / 绑定'), 'id="btn-open-bgm"')}
            ${showBookBgmItem ? actionMenuItem(seriesBoundForBook ? _t('选择 Bangumi 单卷') : _t('管理单卷 Bangumi 匹配'), 'id="btn-oneshot-bind-bangumi"') : ''}
            ${actionMenuItem(_t('编辑元数据'), 'id="btn-edit-meta"')}
            ${canToggleOneShot ? actionMenuItem(_t('标记为单篇 (One-shot) · {status}', { status: oneShotOverride ? _t('已开启') : _t('未开启') }), `id="series-oneshot-toggle" aria-pressed="${oneShotOverride}"`) : ''}
            ${retryTrackerAction}
            <div class="action-menu-divider"></div>
            <div class="action-menu-group-label">${esc(_t('归档与封面'))}</div>
            ${actionMenuItem(_t('单卷封面管理'), 'id="btn-oneshot-manage-cover"')}
            ${actionMenuItem(_t('提取归档封面'), 'id="btn-series-batch-covers"')}
            ${actionMenuItem(_t('读取 ComicInfo.xml'), 'id="btn-oneshot-refresh-comicinfo"')}
            ${actionMenuItem(_t('重建归档页索引'), 'id="btn-oneshot-rebuild-index"')}
            ${oneShotCanToggleEPUBMode ? actionMenuItem(
              oneShotEpubModeOverride === 'force_images' ? _t('恢复自动判定') : _t('按图片页提取'),
              `id="btn-oneshot-epub-mode-toggle" data-epub-next-mode="${oneShotEpubModeOverride === 'force_images' ? 'auto' : 'force_images'}"`,
            ) : ''}
            ${resetAction ? `<div class="action-menu-divider"></div>${resetAction}` : ''}
          `, _t('管理'), '') : resetAction || retryTrackerAction ? renderActionMenu('⋯', resetAction + retryTrackerAction, _t('作品操作'), '') : ''}`;
      }
      const actionTargetBook = actionTarget ? (books.find((book) => book.id === actionTarget.book.id) || actionTarget.book) : null;
      const actionTargetLayout = actionTargetBook ? resolveBookEPUBLayout(actionTargetBook) : '';
      const actionTargetDownloadUrl = actionTargetBook ? resolveBookDownloadURL(actionTargetBook) : '';
      const actionTargetNonComicEPUB = actionTargetLayout === 'reflow' || actionTargetLayout === 'drm';
      const seriesPrimaryActionHTML = actionTarget
        ? (actionTargetNonComicEPUB && actionTargetDownloadUrl
          ? `<a href="${esc(actionTargetDownloadUrl)}" download class="btn btn-primary" id="btn-series-download-epub">${esc(_t('下载 EPUB'))}</a>`
          : `<a href="/reader/series/${encodeURIComponent(seriesID)}/book/${encodeURIComponent(actionTarget.book.id)}?page=${actionTarget.page}" class="btn btn-primary btn-cta-read" title="${esc(actionTarget.fullLabel)}"><span class="btn-part-fixed">▶\u00a0${esc(actionTarget.prefix)}</span>${actionTarget.middle ? `<span class="btn-part-ellipsis">${esc(actionTarget.middle)}</span>` : ''}${actionTarget.suffix ? `<span class="btn-part-fixed">${esc(actionTarget.suffix)}</span>` : ''}</a>`)
        : '';
      return `
        ${seriesPrimaryActionHTML}
        <button type="button" class="btn" id="btn-series-collections">${esc(_t('+ 收藏夹'))}</button>
        ${allRead
          ? `<button type="button" class="btn" id="btn-reset-series-read">${esc(_t('标为未读'))}</button>`
          : `<button type="button" class="btn" id="btn-mark-series-read">${esc(_t('全部标为已读'))}</button>`}
        ${admin ? renderActionMenu(_t('管理 ▾'), `
          <div class="action-menu-group-label">${esc(_t('元数据'))}</div>
          ${actionMenuItem(_t('元数据匹配 / 绑定'), 'id="btn-open-bgm"')}
          ${actionMenuItem(_t('编辑元数据'), 'id="btn-edit-meta"')}
          ${canToggleOneShot ? actionMenuItem(_t('标记为单篇 (One-shot) · {status}', { status: oneShotOverride ? _t('已开启') : _t('未开启') }), `id="series-oneshot-toggle" aria-pressed="${oneShotOverride}"`) : ''}
          ${retryTrackerAction}
          <div class="action-menu-divider"></div>
          <div class="action-menu-group-label">${esc(_t('归档与封面'))}</div>
          ${actionMenuItem(_t('提取归档卷封面'), `id="btn-series-batch-covers" title="${esc(_t('逐卷补提未匹配分卷的单卷封面'))}" ${books.length ? '' : 'disabled'}`)}
          ${actionMenuItem(_t('批量读取 ComicInfo'), `id="btn-series-batch-comicinfo" ${books.length ? '' : 'disabled'}`)}
          ${resetAction ? `<div class="action-menu-divider"></div>${resetAction}` : ''}
        `, _t('管理'), '') : resetAction || retryTrackerAction ? renderActionMenu('⋯', resetAction + retryTrackerAction, _t('作品操作'), '') : ''}`;
    };

    const oneShotReadBadgeHTML = (() => {
      if (!isOneShotView || !oneShotBookObj) return '';
      const rp = oneShotBookObj.readProgress;
      const pendingBadge = oneShotBookObj._pendingSync
        ? `<span class="badge badge-warn" data-pending-sync-book="${esc(oneShotBookObj.id)}">${esc(_t('待同步'))}</span>`
        : '';
      if (rp && rp.completed) return `<span class="badge badge-success" data-oneshot-read-badge>${esc(_t('已读完'))}</span>${pendingBadge}`;
      if (rp && rp.page > 0) return `<span class="badge badge-accent" data-oneshot-read-badge>${esc(oneShotPagesCount > 0 ? _t('阅读中 · 第 {page} / {total} 页', { page: rp.page, total: oneShotPagesCount }) : _t('阅读中 · 第 {page} 页', { page: rp.page }))}</span>${pendingBadge}`;
      return `<span class="badge" data-oneshot-read-badge>${esc(_t('未读'))}</span>${pendingBadge}`;
    })();

    const oneShotFactsHTML = (() => {
      if (!isOneShotView || !oneShotBookObj) return '';
      const oneShotPagesFactVal = oneShotEpubLayout === 'reflow'
        ? _t('文本排版')
        : oneShotEpubLayout === 'drm'
          ? _t('DRM 受保护')
          : (oneShotPagesCount > 0 ? _t('{n} 页', { n: oneShotPagesCount }) : _t('未建页数索引'));
      const facts = [
        { label: _t('文件格式'), val: `${esc(oneShotArchiveType || '—')}${oneShotMediaType ? ` <span style="color:var(--text-muted);font-weight:400">(${esc(oneShotMediaType)})</span>` : ''}` },
        { label: oneShotIsNonComicEPUB ? _t('排版类型') : _t('总页数'), val: esc(oneShotPagesFactVal) },
        { label: _t('文件大小'), val: esc(oneShotSize || '—') },
      ];
      if (oneShotBookMeta.number) facts.push({ label: _t('单卷编号'), val: esc(oneShotBookMeta.number) });
      if (oneShotReleaseDate) facts.push({ label: _t('发行日期'), val: esc(oneShotReleaseDate) });
      if (oneShotBookMeta.isbn) facts.push({ label: 'ISBN', val: esc(oneShotBookMeta.isbn) });
      if (oneShotRawBookMeta.numberSortExplicit && oneShotBookMeta.numberSort != null) {
        facts.push({ label: _t('排序值 (numberSort)'), val: `${esc(String(oneShotBookMeta.numberSort))} <span class="badge badge-accent">${esc(_t('自定义'))}</span>` });
      }
      return `
        <div class="book-meta-facts" id="oneshot-book-facts">
          ${facts.map((f) => `
            <div class="book-meta-fact">
              <div class="book-meta-fact-label">${esc(f.label)}</div>
              <div class="book-meta-fact-val">${f.val}</div>
            </div>`).join('')}
        </div>`;
    })();

    const oneShotUnionHTML = isOneShotView && oneShotUnionSources.length > 0 ? `
      <div class="union-source-box" id="oneshot-union-sources">
        <div style="font-weight:600">${esc(_t('联合库多副本来源（读取失败时按优先级自动回退）'))}</div>
        ${oneShotUnionSources.map((src, idx) => {
          const isActiveLayer = Boolean(src.active);
          return `
            <div style="display:flex;flex-wrap:wrap;align-items:center;gap:8px">
              <span class="badge ${isActiveLayer ? 'badge-success' : ''}">${esc(isActiveLayer ? _t('生效层 #{n}', { n: idx + 1 }) : _t('备用层 #{n}', { n: idx + 1 }))}</span>
              <strong>${esc(src.sourceLibraryName)}</strong>
              <span style="color:var(--text-muted)">${esc(providerLabel(src.providerType, src.webdavAccountName))} · ${fmtBytes(src.sourceSize)}</span>
            </div>`;
        }).join('')}
      </div>` : '';

    const hasAnyMatchBadge = bgmID > 0 || hasExtBind || (isOneShotView && (oneShotBookBgmID > 0 || Boolean(oneShotBookExtSrcID && oneShotBookExtEntryID)));

    const maintenanceStatsHTML = (stats) => `
      ${stats.inferred ? `<div><strong>${esc(_t('页面流推断进度：'))}</strong>${esc(_t('最近 {last} · 最大 {max}', { last: stats.inferred.last, max: stats.inferred.max }))}</div>` : ''}
      <div><strong>${esc(_t('归档索引统计：'))}</strong>${esc(isOneShotView && oneShotBookDetail?.indexStatus ? `${oneShotBookDetail.indexStatus}${oneShotBookDetail.indexDuration ? ` (${oneShotBookDetail.indexDuration})` : ''}` : stats.indexSummary)}</div>
      <div><strong>${esc(_t('系列封面统计：'))}</strong>${esc(stats.coverSummary)}</div>
      <div><strong>${esc(_t('真实 Range 下载统计：'))}</strong>${esc(isOneShotView && oneShotBookDetail?.downloadSpeed ? `${oneShotBookDetail.downloadSpeed}${oneShotBookDetail.downloadBytes ? ` · ${oneShotBookDetail.downloadBytes}` : ''}` : stats.downloadStat)}</div>`;
    const oneShotMetaParts = [
      _t('单篇 One-Shot'),
      oneShotEpubLayout === 'reflow'
        ? _t('文本排版')
        : oneShotEpubLayout === 'drm'
          ? _t('DRM 受保护')
          : (isOneShotView && oneShotPagesCount > 0 ? _t('{n} 页', { n: oneShotPagesCount }) : ''),
      isOneShotView ? oneShotSize : detail.totalSize,
    ].filter(Boolean);
    const bgmProtectedTip = _t('若打开提示“数据库中没有查询您所指定的条目”，说明该条目在 Bangumi 网页端受登录保护，请先在浏览器登录 bgm.tv 账号后再访问');
    const bgmNoticeHTML = esc(_t('提示：部分带受限标签的条目在未登录 {host} 时网页会提示“没有查询您所指定的条目”，登录 Bangumi 账号后即可正常打开。', { host: '__HOST__' })).replace('__HOST__', '<code>bgm.tv</code>');
    content.innerHTML = `
      <div style="margin-bottom:12px;font-size:13px;color:var(--text-muted);overflow-wrap:anywhere;word-break:break-word">
        <a href="/libraries/${encodeURIComponent(lib.id || '')}" data-nav style="color:var(--accent)">${esc(lib.name || _t('书库'))}</a>
        <span> / </span>
        <span>${esc(title)}</span>
      </div>

      <div id="series-retained-banner"></div>

      <section class="detail-hero"${isOneShotView ? ` data-oneshot-detail="1" data-oneshot-book-id="${esc(oneShotBook.id)}"` : ''}>
        <div class="detail-cover-col">
          <div class="detail-cover-frame">
            <img id="series-cover-img" src="${coverThumbURL('series', seriesID)}" alt="${esc(title)}">
          </div>
          ${admin ? `
            <div class="segmented" title="${esc(_t('切换封面显示来源'))}">
              <button type="button" data-cover-src="auto" class="${coverSrc === 'auto' ? 'active' : ''}">${esc(_t('自动'))}</button>
              <button type="button" data-cover-src="bangumi" class="${coverSrc === 'bangumi' ? 'active' : ''}">Bangumi</button>
              <button type="button" data-cover-src="book" class="${coverSrc === 'book' ? 'active' : ''}">${esc(isOneShotView ? _t('单卷图') : _t('首卷图'))}</button>
            </div>` : ''}
        </div>

        <div class="detail-main">
          <div class="detail-badges">
            <span class="badge">${esc(lib.name || _t('书库'))}</span>
            <span class="badge">${esc(providerLabel(lib.providerType, lib.webdavAccountName))}</span>
            ${isOneShotView && oneShotArchiveType ? `<span class="badge badge-accent">${esc(oneShotArchiveType)}</span>` : ''}
            ${isOneShotView ? epubLayoutBadgeHTML(oneShotEpubLayout) : ''}
            ${isOneShotView && oneShotEpubModeOverride === 'force_images' ? `<span class="badge badge-accent" data-epub-mode-badge="force_images">${esc(_t('强制按图片页提取'))}</span>` : ''}
            <span class="badge">${esc(effectiveOneShot ? oneShotMetaParts.join(' · ') : _t('共 {n} 册 · {size}', { n: books.length, size: detail.totalSize }))}</span>
            ${oneShotReadBadgeHTML}
            ${isOneShotView && oneShotEncrypted
              ? `<span class="badge ${oneShotUnlocked ? 'badge-success' : 'badge-warn'}" id="oneshot-encrypt-badge">${esc(oneShotUnlocked ? _t('加密归档 · 已解锁') : _t('加密归档 · 未解锁'))}</span>`
              : ''}
            ${fileBackedOneShot ? `<span class="badge badge-accent" title="${esc(_t('来自全单篇书库或单篇子目录配置（只读）'))}">${esc(_t('文件型单篇'))}</span>` : ''}
            ${!fileBackedOneShot && oneShotOverride ? `<span class="badge badge-accent">${esc(_t('手工单篇'))}</span>` : ''}
            <span class="badge badge-accent">${esc(meta.status || 'ONGOING')}</span>
            ${rawMeta.isNsfw ? `<span class="badge badge-danger">NSFW</span>` : ''}
            ${meta.publisher ? `<a href="/libraries?publisher=${encodeURIComponent(meta.publisher)}" data-nav class="badge">${esc(meta.publisher)}</a>` : ''}
            ${isOneShotView && oneShotCiMeta && oneShotRawBookMeta.comicInfoStatus
              ? `<span class="badge ${oneShotCiMeta.cls}">${esc(oneShotCiMeta.label)}</span>`
              : ''}
            ${isOneShotView && oneShotRawBookMeta.seriesGroup ? `<span class="badge" title="${esc(_t('来自 ComicInfo SeriesGroup'))}">${esc(_t('分组：{val}', { val: oneShotRawBookMeta.seriesGroup }))}</span>` : ''}
            ${isOneShotView && oneShotRawBookMeta.storyArc ? `<span class="badge" title="${esc(_t('来自 ComicInfo StoryArc'))}">${esc(_t('故事线：{val}', { val: `${oneShotRawBookMeta.storyArc}${oneShotRawBookMeta.storyArcNumber ? ` #${oneShotRawBookMeta.storyArcNumber}` : ''}` }))}</span>` : ''}
            ${bgmID > 0
              ? `<a href="https://bgm.tv/subject/${bgmID}" target="_blank" rel="noopener noreferrer" class="badge badge-bgm" title="${esc(bgmProtectedTip)}">Bangumi #${bgmID}${bgmScore ? ` · ★ ${bgmScore}` : ''} ↗</a>`
              : ''}
            ${isOneShotView && oneShotBookBgmID > 0 && oneShotBookBgmID !== bgmID
              ? `<a href="https://bgm.tv/subject/${oneShotBookBgmID}" target="_blank" rel="noopener noreferrer" class="badge badge-bgm" title="${esc(_t('单卷独立 Bangumi 条目 #{id}', { id: oneShotBookBgmID }))}">${esc(_t('单卷 Bangumi #{id} ↗', { id: oneShotBookBgmID }))}</a>`
              : ''}
            ${hasExtBind
              ? `<span class="badge badge-accent" title="${esc(rawMeta.matchOrigin ? _t('已绑定扩展数据源 {name} · 条目 #{id} · 来源：{origin}', { name: extSourceName, id: extEntryID, origin: rawMeta.matchOrigin }) : _t('已绑定扩展数据源 {name} · 条目 #{id}', { name: extSourceName, id: extEntryID }))}">${esc(_t('扩展源：{name} #{id}', { name: extSourceName, id: extEntryID }))}</span>`
              : ''}
            ${isOneShotView && oneShotBookExtSrcID && oneShotBookExtEntryID && (oneShotBookExtSrcID !== extSourceID || oneShotBookExtEntryID !== extEntryID)
              ? `<span class="badge badge-accent" title="${esc(_t('单卷扩展数据源 {name} · 条目 #{id}', { name: oneShotBookExtSrcName, id: oneShotBookExtEntryID }))}">${esc(_t('单卷扩展源：{name} #{id}', { name: oneShotBookExtSrcName, id: oneShotBookExtEntryID }))}</span>`
              : ''}
            ${!hasAnyMatchBadge
              ? `<span class="badge">${esc(_t(rawMeta.scrapeStatus === 'ambiguous' ? '同名待确认' : (rawMeta.scrapeStatus === 'unmatched' ? '元数据未命中' : '尚未匹配元数据')))}</span>`
              : ''}
            ${bgmID > 0 ? renderSeriesTrackerBadge(detail.tracker) : ''}
          </div>

          <h1>${esc(title)}</h1>
          <div class="detail-orig">
            ${detail.originalName !== title ? `<div>${esc(_t('原始目录名：'))}<strong>${esc(detail.originalName)}</strong></div>` : ''}
            ${isOneShotView && oneShotBookObj?.name && oneShotBookObj.name !== title && oneShotBookObj.name !== detail.originalName
              ? `<div>${esc(_t('原始文件名：'))}<strong>${esc(oneShotBookObj.name)}</strong></div>`
              : ''}
            <div>${esc(_t('所属书库：'))}<strong>${esc(lib.name || _t('书库'))}</strong>（${esc(providerLabel(lib.providerType, lib.webdavAccountName))}）</div>
            <div>${esc(_t('相对路径：'))}${esc(isOneShotView && oneShotBookDetail?.relativePath ? oneShotBookDetail.relativePath : detail.relativePath)}</div>
            ${!oneShotUnionHTML && Array.isArray(detail.unionSeriesSources) && detail.unionSeriesSources.length > 0
              ? `<div>${esc(_t('联合库来源层（按优先级）：'))}${detail.unionSeriesSources.map((src, i) => `<strong>#${i + 1} ${esc(src.sourceLibraryName)}</strong> (${esc(providerLabel(src.providerType, src.webdavAccountName))})`).join(' → ')}</div>`
              : ''}
            ${(bgmID > 0 || oneShotBookBgmID > 0) ? `<div style="margin-top:2px">${bgmNoticeHTML}</div>` : ''}
          </div>

          ${oneShotFactsHTML}
          ${oneShotUnionHTML}
          ${isOneShotView && oneShotEncrypted && !oneShotUnlocked ? `
            <div class="oneshot-encrypt-notice" id="oneshot-encrypt-notice" role="status">
              <span>${esc(_t('该单篇归档已加密且尚未解锁，点击下方「解锁加密归档」输入解压密码后即可流式阅读并建立页索引。'))}</span>
            </div>` : ''}
          ${isOneShotView ? epubNoticeHTML(oneShotEpubLayout, 'oneshot-epub-notice') : ''}

          <div id="series-versions"></div>
          <div class="detail-cta" id="series-actions">${renderSeriesActions()}</div>

          ${seriesSummaryText
            ? `<p class="detail-summary">${esc(meta.summary)}</p>`
            : useBookSummaryFallback
              ? `<div class="detail-summary-fallback" id="series-summary-fallback"><p class="detail-summary">${esc(fallbackBookSummary)}</p><div class="detail-summary-source">${esc(fallbackSummarySourceLabel)}</div></div>`
              : ''}

          <div id="series-collections-bar" class="chip-group" style="display:none"></div>
          ${isOneShotView ? '<div id="book-readlists-bar" class="chip-group" style="display:none"></div>' : ''}

          ${authors.length > 0 ? `
            <div class="chip-group">
              <span style="font-size:12px;color:var(--text-muted)">${esc(_t('作者：'))}</span>
              ${authors.map((a) => `<a href="/libraries?author=${encodeURIComponent(a.name)}" data-nav class="chip">${esc(a.name)}${a.role && a.role !== 'writer' ? ` (${esc(a.role)})` : ''}</a>`).join('')}
            </div>` : ''}

          ${genres.length > 0 ? `
            <div class="chip-group">
              <span style="font-size:12px;color:var(--text-muted)">${esc(_t('分类：'))}</span>
              ${genres.map((g) => `<a href="/libraries?genre=${encodeURIComponent(g)}" data-nav class="chip">${esc(g)}</a>`).join('')}
            </div>` : ''}

          ${mergedTags.length > 0 ? `
            <div class="chip-group" id="series-tags-group">
              <span style="font-size:12px;color:var(--text-muted)">${esc(_t('标签：'))}</span>
              ${mergedTags.map((t) => (t.fromBooks
                ? `<a href="/libraries?tag=${encodeURIComponent(t.value)}" data-nav class="chip chip-book-agg" title="${esc(_t('聚合自分卷标签'))}"># ${esc(t.value)}</a>`
                : `<a href="/libraries?tag=${encodeURIComponent(t.value)}" data-nav class="chip"># ${esc(t.value)}</a>`)).join('')}
            </div>` : ''}

          ${oneShotSafeLinks.length > 0 ? `
            <div class="chip-group">
              <span style="font-size:12px;color:var(--text-muted)">${esc(_t('链接：'))}</span>
              ${oneShotSafeLinks.map((l) => `<a href="${esc(l.url)}" target="_blank" rel="noopener noreferrer" class="chip">${esc(l.label)} ↗</a>`).join('')}
            </div>` : ''}

          ${altTitles.length > 0 ? `
            <div style="font-size:12px;color:var(--text-muted);margin-top:8px">
              ${esc(_t('别名：'))}${altTitles.map((at) => esc(at.title)).join(' / ')}
            </div>` : ''}
        </div>
      </section>

      ${admin ? `
      <details class="card" id="series-maint-panel" ${maintJobs.some((j) => j.status === 'queued' || j.status === 'running') ? 'open' : ''}>
        <summary style="cursor:pointer;font-weight:600;user-select:none">${esc(_t('归档索引、推断阅读进度与真实下载统计（Mihon / 维护面板）'))}</summary>
        <div style="margin-top:14px;display:grid;gap:10px;font-size:13px">
          <div><strong>${esc(_t('Mihon / Komga 同步进度：'))}</strong>${esc(s.booksInProgressCount > 0 ? _t('已读 {read} / {total} 本（阅读中 {inProg} 本）', { read: s.booksReadCount, total: s.booksCount, inProg: s.booksInProgressCount }) : _t('已读 {read} / {total} 本', { read: s.booksReadCount, total: s.booksCount }))}</div>
          <div id="series-maint-stats" aria-live="polite">${detail.indexSummary !== undefined
            ? maintenanceStatsHTML(detail) : esc(_t('展开后加载维护统计…'))}</div>
          <div style="display:flex;flex-wrap:wrap;gap:8px;margin-top:6px">
            <button type="button" class="btn btn-sm" data-maint="series_index" data-force="false">${esc(isOneShotView ? _t('生成归档索引') : _t('生成全部缺失索引'))}</button>
            <button type="button" class="btn btn-sm" data-maint="series_index" data-force="true">${esc(isOneShotView ? _t('强制重建归档索引') : _t('强制重建全部索引'))}</button>
            <button type="button" class="btn btn-sm" data-maint="series_thumbnail" data-force="false" title="${esc(_t('提取首卷作为系列封面（供书架与第 1 卷展示）'))}">${esc(_t('提取首卷作为系列封面'))}</button>
            <button type="button" class="btn btn-sm" data-maint="series_thumbnail" data-force="true" title="${esc(_t('重新提取首卷作为系列封面（供书架与第 1 卷展示）'))}">${esc(_t('强制重建系列与首卷封面'))}</button>
          </div>
          <div id="series-maint-jobs">${renderMaintJobRows(maintJobs)}</div>
        </div>
      </details>` : ''}

      ${isOneShotView ? '' : `
      <section class="card" id="series-books-section">
        <div class="series-books-head">
          <div class="section-head" style="margin-bottom:0">
            <h2>${esc(_t('卷列表（{n}）', { n: booksTotal }))}</h2>
          </div>
          <div class="series-books-toolbar">
            ${books.length > 0 ? `<button type="button" class="btn btn-sm${seriesBooks.batchSelectMode ? ' btn-primary' : ''}" id="btn-books-batch-toggle">${esc(seriesBooks.batchSelectMode ? _t('退出批量选择') : _t('批量选择'))}</button>` : ''}
            <div class="segmented series-view-segmented" role="group" aria-label="${esc(_t('卷列表视图切换'))}" title="${esc(_t('仅当前页面临时切换，默认模式可在「账号设置」修改'))}">
              <button type="button" data-books-view="list" class="${initialViewMode === 'list' ? 'active' : ''}">${esc(_t('列表'))}</button>
              <button type="button" data-books-view="cover" class="${initialViewMode === 'cover' ? 'active' : ''}">${esc(_t('封面'))}</button>
            </div>
          </div>
        </div>
        <div id="series-books-body"></div>
      </section>`}
    `;

    const booksBody = document.getElementById('series-books-body');
    const volumeActions = (book) => {
      const progress = book.readProgress;
      const resume = progress && !progress.completed && progress.page > 0;
      const id = esc(book.id);
      const epubLayout = resolveBookEPUBLayout(book);
      const fileDownloadUrl = resolveBookDownloadURL(book);
      const isNonComicEPUB = epubLayout === 'reflow' || epubLayout === 'drm';
      const primaryAction = isNonComicEPUB
        ? (fileDownloadUrl
          ? `<a href="${esc(fileDownloadUrl)}" download class="btn btn-primary btn-sm" data-book-download-epub="${id}">${esc(_t('下载 EPUB'))}</a>`
          : '')
        : `<a href="/reader/series/${encodeURIComponent(seriesID)}/book/${encodeURIComponent(book.id)}?page=${resume ? progress.page : 1}" class="btn btn-primary btn-sm">${esc(resume ? _t('继续读') : _t('阅读'))}</a>${fileDownloadUrl ? `<a href="${esc(fileDownloadUrl)}" download class="btn btn-sm" data-book-download-epub="${id}">${esc(_t('下载 EPUB'))}</a>` : ''}`;
      return `
        ${primaryAction}
        ${progress?.completed
          ? `<button type="button" class="btn btn-sm" data-book-unread="${id}">${esc(_t('标未读'))}</button>`
          : `<button type="button" class="btn btn-sm" data-book-read="${id}">${esc(_t('标已读'))}</button>`}`;
    };
    const syncBatchStatusUI = (visibleBooks) => {
      const countEl = document.getElementById('series-books-selected-count');
      if (countEl) countEl.textContent = String(selectedBookIds.size);
      const clearBtn = document.getElementById('btn-books-select-clear');
      if (clearBtn) clearBtn.disabled = seriesBooks.batchBusy || selectedBookIds.size === 0;
      const readBtn = document.getElementById('btn-books-batch-read');
      if (readBtn) readBtn.disabled = seriesBooks.batchBusy || selectedBookIds.size === 0;
      const unreadBtn = document.getElementById('btn-books-batch-unread');
      if (unreadBtn) unreadBtn.disabled = seriesBooks.batchBusy || selectedBookIds.size === 0;
      const appendBtn = document.getElementById('btn-books-batch-readlist');
      if (appendBtn) appendBtn.disabled = seriesBooks.batchBusy || selectedBookIds.size === 0;
      const selAllBtn = document.getElementById('btn-books-select-all');
      if (selAllBtn) selAllBtn.disabled = seriesBooks.batchBusy || visibleBooks.length === 0;
    };

    const renderSeriesBooksBody = (fillBatch = false) => {
      if (!booksBody) return;
      disconnectBookCoverObserver();
      const { seriesBooksBatchLimit, batchSelectMode, batchBusy } = seriesBooks;
      const visibleBooks = books.slice(0, seriesBooksBatchLimit);
      if (selectedBookIds.size > 0) {
        const visibleIds = new Set(visibleBooks.map((book) => book.id));
        for (const id of selectedBookIds) {
          if (!visibleIds.has(id)) selectedBookIds.delete(id);
        }
      }
      if (books.length === 0) {
        booksBody.innerHTML = `<div class="empty-box">${esc(_t('该系列暂无漫画文件。'))}</div>`;
        return;
      }
      const mode = resolveSeriesBooksViewMode(seriesID);
      const visibleCount = visibleBooks.length;
      const available = hasMoreBooks ? booksTotal : books.length;
      const remaining = Math.max(0, available - visibleCount);
      const batchSize = seriesBooksBatchSize(mode, booksBody.querySelector('.series-books-cover-grid') || booksBody);
      const nextStep = Math.min(batchSize, remaining);

      const batchSelectedHTML = esc(_t('已选 {selected} / {total} 卷', { selected: '__SEL__', total: visibleCount }))
        .replace('__SEL__', `<strong id="series-books-selected-count">${selectedBookIds.size}</strong>`);
      const batchBarHTML = batchSelectMode ? `
        <div class="series-books-batch-bar" id="series-books-batch-bar">
          <span>${batchSelectedHTML}</span>
          <div class="series-books-batch-actions">
            <button type="button" class="btn btn-sm" id="btn-books-select-all" ${batchBusy || visibleCount === 0 ? 'disabled' : ''}>${esc(_t('全选已展示'))}</button>
            <button type="button" class="btn btn-sm" id="btn-books-select-clear" ${batchBusy || selectedBookIds.size === 0 ? 'disabled' : ''}>${esc(_t('清空选择'))}</button>
            <button type="button" class="btn btn-sm btn-primary" id="btn-books-batch-read" ${batchBusy || selectedBookIds.size === 0 ? 'disabled' : ''}>${esc(_t('批量标为已读'))}</button>
            <button type="button" class="btn btn-sm" id="btn-books-batch-unread" ${batchBusy || selectedBookIds.size === 0 ? 'disabled' : ''}>${esc(_t('批量标为未读'))}</button>
            <button type="button" class="btn btn-sm" id="btn-books-batch-readlist" ${batchBusy || selectedBookIds.size === 0 ? 'disabled' : ''}>${esc(_t('加入阅读列表'))}</button>
          </div>
        </div>` : '';

      const renderVolumeRowInnerHTML = (b) => {
        const ex = extras[b.id] || {};
        const unionSrcs = Array.isArray(ex.unionSources) ? ex.unionSources : [];
        const activeSrc = unionSrcs[0] || null;
        const backupSrcs = unionSrcs.slice(1);
        const rp = b.readProgress;
        const pgCount = (b.media && b.media.pagesCount) || 0;
        const epubLayout = resolveBookEPUBLayout(b);
        const epubModeOverride = resolveBookEPUBModeOverride(b);
        const bookTitle = (b.metadata && b.metadata.title) ? b.metadata.title : b.name;
        const isSelected = selectedBookIds.has(b.id);
        const pageMetaText = epubLayout === 'reflow'
          ? _t('文本排版')
          : epubLayout === 'drm'
            ? _t('DRM 受保护')
            : (pgCount > 0 ? _t('{n} 页', { n: pgCount }) : _t('未建页数索引'));
        let stateBadge = `<span class="badge">${esc(_t('未读'))}</span>`;
        if (rp && rp.completed) stateBadge = `<span class="badge badge-success">${esc(_t('已读'))}</span>`;
        else if (rp && rp.page > 0) stateBadge = `<span class="badge badge-accent">${esc(pgCount > 0 ? _t('第 {page} / {total} 页', { page: rp.page, total: pgCount }) : _t('第 {page} 页', { page: rp.page }))}</span>`;
        return `
          ${batchSelectMode ? `<label class="book-row-check" title="${esc(_t('选择此卷'))}"><input type="checkbox" data-book-select="${esc(b.id)}" ${isSelected ? 'checked' : ''}></label>` : ''}
          <div class="volume-info">
            <div class="volume-title">
              <a href="/book/${encodeURIComponent(b.id)}" data-nav>${esc(bookTitle)}</a>
            </div>
            <div class="volume-meta">
              ${stateBadge}
              ${epubLayoutBadgeHTML(epubLayout)}
              ${epubModeOverride === 'force_images' ? `<span class="badge badge-accent" data-epub-mode-badge="force_images">${esc(_t('强制按图片页提取'))}</span>` : ''}
              ${b._pendingSync ? `<span class="badge badge-warn" data-pending-sync-book="${esc(b.id)}">${esc(_t('待同步'))}</span>` : ''}
              ${bookTitle !== b.name ? `<span title="${esc(_t('原始文件名'))}">${esc(b.name)}</span>` : ''}
              ${ex.comicInfoStatus === 'parsed' ? `<span class="badge badge-success">ComicInfo</span>` : ''}
              ${ex.hasCustomCover ? `<span class="badge badge-accent">${esc(_t('自定义封面'))}</span>` : ''}
              ${ex.coverSource && ex.coverSource !== 'auto' ? `<span class="badge">${esc(_t('封面：{src}', { src: bookCoverSourceLabel(ex.coverSource) }))}</span>` : ''}
              ${ex.numberSortExplicit ? `<span class="badge">${esc(_t('自定义排序'))}</span>` : ''}
              ${activeSrc ? `<span class="badge" title="${esc(_t('当前生效读取层'))}">${esc(activeSrc.sourceLibraryName)} · ${esc(providerLabel(activeSrc.providerType, activeSrc.webdavAccountName))}</span>` : ''}
              ${backupSrcs.length > 0 ? `<span class="badge" title="${esc(_t('备用回退副本：{list}', { list: backupSrcs.map((x) => `${x.sourceLibraryName} (${providerLabel(x.providerType, x.webdavAccountName)}, ${fmtBytes(x.sourceSize)})`).join(' / ') }))}">${esc(_t('+{n} 备用副本', { n: backupSrcs.length }))}</span>` : ''}
              <span>${esc(b.size)}</span>
              <span>${esc(pageMetaText)}</span>
              ${ex.indexStatus ? `<span>${esc(ex.indexStatus)}</span>` : ''}
              ${ex.downloadStat ? `<span>${esc(ex.downloadStat)}</span>` : ''}
              ${ex.inferredProgress ? `<span>${esc(ex.inferredProgress)}</span>` : ''}
            </div>
          </div>
          <div class="volume-actions">${volumeActions(b)}</div>`;
      };

      const itemsHTML = mode === 'cover'
        ? `<div class="poster-grid series-books-cover-grid">
            ${visibleBooks.map((b) => {
              const ex = extras[b.id] || {};
              const rp = b.readProgress;
              const pgCount = (b.media && b.media.pagesCount) || 0;
              const epubLayout = resolveBookEPUBLayout(b);
              const epubModeOverride = resolveBookEPUBModeOverride(b);
              const bookTitle = (b.metadata && b.metadata.title) ? b.metadata.title : b.name;
              const volNum = (b.metadata && b.metadata.number) ? String(b.metadata.number) : (b.number != null ? String(b.number) : '');
              const isSelected = selectedBookIds.has(b.id);
              const pageSubText = epubLayout === 'reflow'
                ? ` · ${_t('文本排版')}`
                : epubLayout === 'drm'
                  ? ` · ${_t('DRM 受保护')}`
                  : (pgCount > 0 ? ` · ${_t('{n} 页', { n: pgCount })}` : '');
              const posterBadges = [
                epubLayoutBadgeHTML(epubLayout),
                epubModeOverride === 'force_images' ? `<span class="badge badge-accent" data-epub-mode-badge="force_images">${esc(_t('强制按图片页提取'))}</span>` : '',
                b._pendingSync ? `<span class="badge badge-warn" data-pending-sync-book="${esc(b.id)}">${esc(_t('待同步'))}</span>` : '',
              ].filter(Boolean).join('');
              let pct = 0;
              let statusBadge = '';
              if (rp && rp.completed) {
                pct = 100;
                statusBadge = `<span class="poster-badge-top-right is-read">${esc(_t('已读'))}</span>`;
              } else if (rp && rp.page > 0) {
                pct = pgCount > 0 ? Math.min(100, Math.round((rp.page / pgCount) * 100)) : 15;
                statusBadge = `<span class="poster-badge-top-right">${esc(pgCount > 0 ? `${rp.page}/${pgCount}` : _t('{page}页', { page: rp.page }))}</span>`;
              }
              return `
                <div class="poster-card book-poster-card${isSelected ? ' is-selected' : ''}" data-book-card="${esc(b.id)}">
                  <div class="poster-thumb">
                    <a href="/book/${encodeURIComponent(b.id)}" data-nav class="book-poster-link">
                      <img class="book-cover-lazy" data-src="${coverThumbURL('books', b.id)}" loading="lazy" alt="${esc(bookTitle)}">
                    </a>
                    ${batchSelectMode ? `<label class="book-poster-select" title="${esc(_t('选择此卷'))}"><input type="checkbox" data-book-select="${esc(b.id)}" ${isSelected ? 'checked' : ''}></label>` : ''}
                    ${volNum ? `<span class="poster-badge-top-left book-vol-badge${batchSelectMode ? ' has-batch-check' : ''}">#${esc(volNum)}</span>` : ''}
                    ${statusBadge}
                    ${pct > 0 ? `<div class="poster-progress-bar"><span style="width:${pct}%"></span></div>` : ''}
                  </div>
                  <div class="poster-body">
                    <a href="/book/${encodeURIComponent(b.id)}" data-nav class="poster-title" title="${esc(bookTitle)}">${esc(bookTitle)}</a>
                    <div class="poster-sub" title="${esc(b.name)}">${esc(b.size)}${esc(pageSubText)}${ex.comicInfoStatus === 'parsed' ? ' · ComicInfo' : ''}</div>
                    ${posterBadges ? `<div class="book-poster-badges">${posterBadges}</div>` : ''}
                    <div class="book-poster-actions">${volumeActions(b)}</div>
                  </div>
                </div>`;
            }).join('')}
          </div>`
        : `<div class="volume-list">
            ${visibleBooks.map((b) => {
              const isSelected = selectedBookIds.has(b.id);
              return `
                <div class="volume-row${isSelected ? ' is-selected' : ''}" data-book-row="${esc(b.id)}">
                  ${renderVolumeRowInnerHTML(b)}
                </div>`;
            }).join('')}
          </div>`;

      const shownPartialHTML = esc(_t('已显示 {shown} / {total} 卷', { shown: '__SHOWN__', total: available })).replace('__SHOWN__', `<strong>${visibleCount}</strong>`);
      const shownAllHTML = esc(_t('已显示全部 {total} 卷', { total: '__TOTAL__' })).replace('__TOTAL__', `<strong>${books.length}</strong>`);
      const moreBarHTML = remaining > 0 ? `
        <div class="series-books-more-bar" id="series-books-more-bar">
          <span>${shownPartialHTML}</span>
          <button type="button" class="btn btn-sm btn-primary" id="btn-books-load-more" ${booksLoading ? 'disabled' : ''}>${esc(booksLoading ? _t('加载中…') : _t('加载更多 {n} 卷', { n: nextStep }))}</button>
          <button type="button" class="btn btn-sm" id="btn-books-show-all" ${booksLoading ? 'disabled' : ''}>${esc(_t('显示全部'))}</button>
        </div>` : (books.length > batchSize ? `
        <div class="series-books-more-bar" id="series-books-more-bar">
          <span>${shownAllHTML}</span>
        </div>` : '');

      booksBody.innerHTML = batchBarHTML + itemsHTML + moreBarHTML;

      if (mode === 'cover') {
        bindSeriesBookCovers(booksBody);
      }

      // Pin X-FK115-User-Id on batch progress writes and abort immediately on 409 USER_CONTEXT_MISMATCH.
      // INVARIANT(§3.7, §5.14)
      const runBatchProgress = async (completed) => {
        const initiatorUserId = currentUserId();
        if (!initiatorUserId || !onCurrentSeries() || seriesBooks.batchBusy || selectedBookIds.size === 0) return;
        const ids = Array.from(selectedBookIds);
        if (typeof clearPendingProgressForBooks === 'function') {
          clearPendingProgressForBooks(initiatorUserId, ids);
        }
        let contextMismatch = false;
        const canDispatch = () => !contextMismatch && onCurrentSeries() && currentUserId() === initiatorUserId;
        const opts = {
          method: completed ? 'PATCH' : 'DELETE',
          body: completed ? { completed: true } : undefined,
          headers: { 'X-FK115-User-Id': initiatorUserId },
          isCurrent: canDispatch,
        };
        seriesBooks.batchBusy = true;
        syncBatchStatusUI(visibleBooks);
        const results = await runBoundedConcurrency(ids, 4, canDispatch, async (bid) => {
          try {
            await api(`/api/v1/books/${encodeURIComponent(bid)}/read-progress`, opts);
            return { bid, ok: true };
          } catch (err) {
            if (err.status === 409 && err.code === 'USER_CONTEXT_MISMATCH') contextMismatch = true;
            return { bid, ok: false };
          }
        });
        seriesBooks.batchBusy = false;
        if (contextMismatch || !onSameSeries()) return;
        const succeeded = new Set(results.filter((r) => r.ok).map((r) => r.bid));
        if (typeof clearPendingProgressForBooks === 'function' && succeeded.size > 0) {
          clearPendingProgressForBooks(initiatorUserId, Array.from(succeeded));
        }
        const okCount = succeeded.size;
        const failCount = results.length - okCount;
        if (okCount > 0) seriesBooks.progressVersion += 1;
        seriesBooks.applyBatchProgress(succeeded, completed);
        if (!onCurrentSeries()) return;
        if (failCount > 0) {
          toast(_t('批量处理完成：成功 {ok} 卷，失败 {fail} 卷', { ok: okCount, fail: failCount }), 'error');
        } else {
          toast(completed ? _t('已将 {n} 卷标为已读', { n: okCount }) : _t('已将 {n} 卷重置为未读', { n: okCount }));
        }
      };

      const bindBookRowInteractions = (root) => {
        if (!root || typeof root.querySelectorAll !== 'function') return;
        root.querySelectorAll('input[data-book-select]').forEach((cb) => {
          cb.onchange = () => {
            const bid = cb.getAttribute('data-book-select');
            if (!bid) return;
            if (cb.checked) selectedBookIds.add(bid);
            else selectedBookIds.delete(bid);
            const wrap = booksBody.querySelector(`[data-book-card="${CSS.escape(bid)}"],[data-book-row="${CSS.escape(bid)}"]`);
            if (wrap && wrap.classList) wrap.classList.toggle('is-selected', cb.checked);
            syncBatchStatusUI(visibleBooks);
          };
        });
        root.querySelectorAll('button[data-book-read]').forEach((btn) => {
          btn.onclick = () => setBookRead(btn.getAttribute('data-book-read'), true);
        });
        root.querySelectorAll('button[data-book-unread]').forEach((btn) => {
          btn.onclick = () => setBookRead(btn.getAttribute('data-book-unread'), false);
        });
      };

      const setBookRead = async (bid, completed) => {
        if (!onCurrentSeries()) return;
        const activeUid = currentUserId();
        if (typeof clearPendingProgressForBook === 'function') {
          clearPendingProgressForBook(activeUid, bid);
        }
        try {
          await api(`/api/v1/books/${encodeURIComponent(bid)}/read-progress`, {
            method: completed ? 'PATCH' : 'DELETE',
            body: completed ? { completed: true } : undefined,
            isCurrent: onCurrentSeries,
          });
          if (typeof clearPendingProgressForBook === 'function') {
            clearPendingProgressForBook(activeUid, bid);
          }
          if (!onCurrentSeries()) return;
          await renderSeriesDetail(seriesID, {
            silent: true, booksLimit: Math.max(SERIES_BOOKS_BATCH_SIZE, books.length),
          });
        } catch (err) {
          if (onCurrentSeries()) toast(err.message, 'error');
        }
      };

      bindBookRowInteractions(booksBody);
      seriesBooks.patchBookMaint = (maintMap) => {
        if (!booksBody?.isConnected || !maintMap || typeof maintMap !== 'object') return;
        // Cover mode does not display per-book maintenance badges; skip DOM work so mounted/warming cover <img> nodes are untouched.
        if (mode === 'cover') return;
        let patched = false;
        for (const b of visibleBooks) {
          if (!maintMap[b.id]) continue;
          const row = typeof booksBody.querySelector === 'function'
            ? booksBody.querySelector(`[data-book-row="${CSS.escape(b.id)}"]`)
            : null;
          if (!row) continue;
          row.innerHTML = renderVolumeRowInnerHTML(b);
          bindBookRowInteractions(row);
          patched = true;
        }
        if (patched && typeof window !== 'undefined' && typeof window.scrollTo === 'function') {
          window.scrollTo(window.scrollX, window.scrollY);
        }
      };

      const selAllBtn = document.getElementById('btn-books-select-all');
      if (selAllBtn) {
        selAllBtn.onclick = () => {
          visibleBooks.forEach((b) => selectedBookIds.add(b.id));
          renderSeriesBooksBody();
        };
      }
      const selClearBtn = document.getElementById('btn-books-select-clear');
      if (selClearBtn) {
        selClearBtn.onclick = () => {
          selectedBookIds.clear();
          renderSeriesBooksBody();
        };
      }
      const batchReadBtn = document.getElementById('btn-books-batch-read');
      if (batchReadBtn) batchReadBtn.onclick = () => runBatchProgress(true);
      const batchUnreadBtn = document.getElementById('btn-books-batch-unread');
      if (batchUnreadBtn) batchUnreadBtn.onclick = () => runBatchProgress(false);

      const batchReadlistBtn = document.getElementById('btn-books-batch-readlist');
      if (batchReadlistBtn) {
        batchReadlistBtn.onclick = async () => {
          if (!userId || !onCurrentSeries() || batchReadlistBtn.disabled) return;
          const bookIds = visibleBooks.filter((book) => selectedBookIds.has(book.id)).map((book) => book.id);
          if (!bookIds.length) return;
          seriesBooks.batchBusy = true;
          syncBatchStatusUI(visibleBooks);
          try {
            await openBatchAppendReadlistsModal(bookIds, userId, () => onCurrentSeries() && batchReadlistBtn.isConnected, { libraryId: s.libraryId });
          } finally {
            seriesBooks.batchBusy = false;
            if (onCurrentSeries()) syncBatchStatusUI(books.slice(0, seriesBooks.seriesBooksBatchLimit));
          }
        };
      }

      const showBooks = async (wanted, userRequested = true) => {
        const isCurrent = () => onCurrentSeries() && booksBody.isConnected;
        if (!isCurrent() || booksLoading) return;
        if (userRequested) seriesBooks.userLoadedMore = true;
        const targetCount = () => userRequested ? wanted : seriesBooks.seriesBooksBatchLimit;
        if (hasMoreBooks && books.length < wanted) {
          booksLoading = true;
          loadMoreBtn.disabled = showAllBtn.disabled = true;
          loadMoreBtn.textContent = _t('加载中…');
          try {
            while (hasMoreBooks && books.length < targetCount() && isCurrent()) {
              const offset = books.length;
              const limit = Math.min(500, targetCount() - offset);
              const slice = await api(`/admin/api/series/${encodeURIComponent(seriesID)}/detail?booksOnly=1&booksLimit=${limit}&booksOffset=${offset}`, { isCurrent });
              if (!isCurrent()) return;
              if (!slice.books?.length) {
                hasMoreBooks = false;
                break;
              }
              books.push(...slice.books.map(mergeBook));
              Object.assign(extras, slice.bookExtras);
              for (const { id } of slice.books) {
                if (bookMaint[id]) {
                  if (extras[id] == null) extras[id] = {};
                  Object.assign(extras[id], bookMaint[id]);
                }
              }
              hasMoreBooks = Boolean(slice.hasMoreBooks);
            }
          } catch (err) {
            if (isCurrent()) toast(err.message, 'error');
          } finally {
            booksLoading = false;
          }
        }
        if (isCurrent()) {
          if (userRequested) seriesBooks.seriesBooksBatchLimit = Math.min(books.length, wanted);
          renderSeriesBooksBody();
        }
      };
      const loadMoreBtn = document.getElementById('btn-books-load-more');
      const showAllBtn = document.getElementById('btn-books-show-all');
      if (loadMoreBtn) loadMoreBtn.onclick = () => showBooks(visibleCount + nextStep);
      if (showAllBtn) showAllBtn.onclick = () => showBooks(available);
      if (fillBatch && hasMoreBooks && books.length < seriesBooksBatchLimit) {
        void showBooks(seriesBooksBatchLimit, false);
      }
    };

    seriesBooks.applyBatchProgress = (succeeded, completed) => {
      succeeded.forEach((bid) => selectedBookIds.delete(bid));
      if (succeeded.size > 0) {
        useSeriesProgressCounts = false;
        for (const book of books) {
          if (!succeeded.has(book.id)) continue;
          if (Boolean(book.readProgress?.completed) !== completed) readBooksCount += completed ? 1 : -1;
          const page = book.media?.pagesCount || book.readProgress?.page || 1;
          book.readProgress = completed ? { completed: true, page } : null;
        }
      }
      if (booksBody?.isConnected && onCurrentSeries()) {
        renderSeriesBooksBody();
        if (succeeded.size > 0) {
          const refreshActions = () => {
            closeActionMenu();
            document.getElementById('series-actions').innerHTML = renderSeriesActions();
            bindSeriesActions();
          };
          if (!hasMoreBooks) {
            startTarget = null;
            refreshActions();
          } else if (!startTarget || succeeded.has(startTarget.bookId) || (!completed && !startTarget.inProgress)) {
            startTarget = null;
            const version = seriesBooks.progressVersion;
            const isCurrent = () => onCurrentSeries() && booksBody.isConnected &&
              version === seriesBooks.progressVersion;
            void api(`/admin/api/series/${encodeURIComponent(seriesID)}/detail?booksLimit=1&includeMaint=0`, { isCurrent })
              .then((update) => {
                if (!isCurrent()) return;
                startTarget = update.startTarget;
                readBooksCount = update.readBooksCount ?? readBooksCount;
                refreshActions();
              }).catch(() => {});
          } else {
            refreshActions();
          }
        }
      }
    };
    seriesBooks.refreshDisplayPrefs = () => {
      if (!onCurrentSeries() || !booksBody?.isConnected) return;
      const mode = resolveSeriesBooksViewMode(seriesID);
      content.querySelectorAll('button[data-books-view]').forEach((btn) => {
        btn.classList.toggle('active', btn.getAttribute('data-books-view') === mode);
      });
      renderSeriesBooksBody();
    };
    renderSeriesBooksBody();

    const batchToggleBtn = document.getElementById('btn-books-batch-toggle');
    if (batchToggleBtn) {
      batchToggleBtn.onclick = () => {
        seriesBooks.batchSelectMode = !seriesBooks.batchSelectMode;
        if (!seriesBooks.batchSelectMode) selectedBookIds.clear();
        batchToggleBtn.textContent = seriesBooks.batchSelectMode ? _t('退出批量选择') : _t('批量选择');
        batchToggleBtn.classList.toggle('btn-primary', seriesBooks.batchSelectMode);
        renderSeriesBooksBody();
      };
    }

    content.querySelectorAll('button[data-books-view]').forEach((btn) => {
      btn.onclick = () => {
        const nextMode = btn.getAttribute('data-books-view') === 'cover' ? 'cover' : 'list';
        setSeriesBooksViewOverride(seriesID, nextMode);
        if (!seriesBooks.userLoadedMore) {
          const grid = booksBody?.querySelector('.series-books-cover-grid') || booksBody;
          seriesBooks.seriesBooksBatchLimit = seriesBooksBatchSize(nextMode, grid);
        }
        content.querySelectorAll('button[data-books-view]').forEach((other) => {
          if (other.classList) other.classList.toggle('active', other === btn);
        });
        renderSeriesBooksBody(!seriesBooks.userLoadedMore);
      };
    });

    content.querySelectorAll('button[data-cover-src]').forEach((btn) => {
      btn.onclick = async () => {
        const src = btn.getAttribute('data-cover-src');
        try {
          await api(`/api/v1/series/${encodeURIComponent(seriesID)}/metadata`, {
            method: 'PATCH',
            body: { coverSource: src },
          });
          if (!onCurrentSeries()) return;
          bumpCoverVersion();
          toast(_t('封面来源已切换'));
          renderSeriesDetail(seriesID);
        } catch (err) {
          if (!onCurrentSeries()) return;
          toast(err.message, 'error');
        }
      };
    });

    const startSeriesBatchMaint = (operation) => {
      openBatchMaintModal({
        operation,
        targetType: 'series',
        targetId: seriesID,
        targetName: title,
        library: lib,
        unionSources: detail.unionSeriesSources || oneShotUnionSources,
        onStarted: () => {
          if (!onCurrentSeries()) return;
          navigate(operation === 'batch_book_covers'
            ? '/admin?tab=jobs&section=covers' : '/admin?tab=jobs&section=maint');
        },
      });
    };

    function bindSeriesActions() {
      const oneshotToggle = document.getElementById('series-oneshot-toggle');
      if (oneshotToggle) {
        oneshotToggle.onclick = async () => {
          const nextVal = !oneShotOverride;
          oneshotToggle.disabled = true;
          try {
            await api(`/admin/api/series/${encodeURIComponent(seriesID)}/oneshot`, {
              method: 'PATCH',
              body: { oneShotOverride: nextVal },
            });
            if (!onCurrentSeries()) return;
            toast(nextVal ? _t('已标记为单篇 (One-shot)') : _t('已取消单篇标记'));
            renderSeriesDetail(seriesID);
          } catch (err) {
            if (!onCurrentSeries()) return;
            if (oneshotToggle.isConnected) oneshotToggle.disabled = false;
            toast(err.message, 'error');
          }
        };
      }

      const batchCoversBtn = document.getElementById('btn-series-batch-covers');
      if (batchCoversBtn) batchCoversBtn.onclick = () => startSeriesBatchMaint('batch_book_covers');
      const batchComicInfoBtn = document.getElementById('btn-series-batch-comicinfo');
      if (batchComicInfoBtn) batchComicInfoBtn.onclick = () => startSeriesBatchMaint('batch_comicinfo');
      const btnOpenBgm = document.getElementById('btn-open-bgm');
      if (btnOpenBgm) btnOpenBgm.onclick = () => openBangumiMatchModal(seriesID, detail);
      const btnEditMeta = document.getElementById('btn-edit-meta');
      if (btnEditMeta) btnEditMeta.onclick = () => openMetadataEditModal(seriesID, detail);

      if (isOneShotView && oneShotBook) {
        const readlistBtn = document.getElementById('btn-oneshot-readlist');
        if (readlistBtn) {
          readlistBtn.onclick = () => {
            if (typeof openAddBookToReadListModal === 'function') {
              openAddBookToReadListModal(oneShotBook.id, oneShotBookTitle, () => {
                if (!onCurrentSeries()) return;
                if (typeof loadBookReadListsBar === 'function') loadBookReadListsBar(oneShotBook.id);
              }, { libraryId: oneShotBook.libraryId || s.libraryId });
            }
          };
        }
        const unlockBtn = document.getElementById('btn-oneshot-unlock-archive');
        if (unlockBtn) {
          unlockBtn.onclick = () => {
            if (typeof openBookUnlockModal === 'function') {
              openBookUnlockModal(oneShotBook.id, oneShotBookTitle, {
                unlocked: oneShotUnlocked,
                onUnlocked: () => {
                  if (onCurrentSeries()) renderSeriesDetail(seriesID);
                },
              });
            }
          };
        }
        const bindBookBgmBtn = document.getElementById('btn-oneshot-bind-bangumi');
        if (bindBookBgmBtn) {
          bindBookBgmBtn.onclick = () => {
            if (typeof openBookBangumiModal === 'function') {
              openBookBangumiModal(
                oneShotBook.id,
                Boolean(oneShotBookDetail?.seriesBangumiBound || bgmID > 0),
                oneShotBookBgmID,
                { onSaved: (boundNSFW) => (onCurrentSeries() ? renderSeriesDetail(seriesID, { boundNSFW }) : false) },
              );
            }
          };
        }
        const manageCoverBtn = document.getElementById('btn-oneshot-manage-cover');
        if (manageCoverBtn) {
          manageCoverBtn.onclick = () => {
            if (typeof openBookCoverModal === 'function') {
              openBookCoverModal(
                oneShotBook.id,
                oneShotBookTitle,
                oneShotRawBookMeta,
                document.getElementById('series-cover-img'),
                manageCoverBtn,
                {
                  coverSrcFor: (ver) => coverThumbURL('series', seriesID, ver),
                  onCustomSaved: async () => {
                    if (!onCurrentSeries()) return;
                    if ((rawMeta.coverSource || 'auto') === 'bangumi') {
                      await api(`/api/v1/series/${encodeURIComponent(seriesID)}/metadata`, {
                        method: 'PATCH',
                        body: { coverSource: 'auto' },
                      });
                      if (!onCurrentSeries()) return;
                      rawMeta.coverSource = 'auto';
                      content.querySelectorAll('button[data-cover-src]').forEach((b) => {
                        if (b.classList) b.classList.toggle('active', b.getAttribute('data-cover-src') === 'auto');
                      });
                    }
                  },
                },
              );
            }
          };
        }
        const refreshCiBtn = document.getElementById('btn-oneshot-refresh-comicinfo');
        if (refreshCiBtn) {
          refreshCiBtn.onclick = async () => {
            refreshCiBtn.disabled = true;
            refreshCiBtn.textContent = _t('读取中…');
            try {
              const res = await api(`/admin/api/books/${encodeURIComponent(oneShotBook.id)}/comicinfo/refresh`, {
                method: 'POST',
                body: { force: true },
              });
              if (!onCurrentSeries()) return;
              const status = res && res.status;
              const msgMap = {
                parsed: _t('已从归档解析 ComicInfo.xml'),
                absent: _t('归档内未找到 ComicInfo.xml'),
                skipped_solid: _t('固实 RAR 归档已跳过 ComicInfo 解析'),
                skipped_encrypted: _t('加密归档已跳过 ComicInfo 解析'),
                skipped_unsupported: _t('当前归档格式暂不支持 ComicInfo 解析'),
              };
              toast(msgMap[status] || _t('ComicInfo 刷新完成'));
              renderSeriesDetail(seriesID);
            } catch (err) {
              if (!onCurrentSeries()) return;
              if (refreshCiBtn.isConnected) {
                refreshCiBtn.disabled = false;
                refreshCiBtn.textContent = _t('读取 ComicInfo.xml');
              }
              toast(err.message, 'error');
            }
          };
        }
        const rebuildIdxBtn = document.getElementById('btn-oneshot-rebuild-index');
        if (rebuildIdxBtn) {
          rebuildIdxBtn.onclick = async () => {
            rebuildIdxBtn.disabled = true;
            try {
              await api('/admin/api/maintenance-jobs', {
                method: 'POST',
                body: { operation: 'series_index', seriesId: seriesID, force: true },
              });
              if (!onCurrentSeries()) return;
              toast(_t('归档索引重建任务已加入队列'));
              navigate('/admin?tab=jobs&section=maint');
            } catch (err) {
              if (!onCurrentSeries()) return;
              if (rebuildIdxBtn.isConnected) rebuildIdxBtn.disabled = false;
              toast(err.message, 'error');
            }
          };
        }
        const epubModeBtn = document.getElementById('btn-oneshot-epub-mode-toggle');
        if (epubModeBtn) {
          epubModeBtn.onclick = async () => {
            const nextMode = epubModeBtn.getAttribute('data-epub-next-mode') === 'auto' ? 'auto' : 'force_images';
            const prevLabel = epubModeBtn.textContent;
            epubModeBtn.disabled = true;
            epubModeBtn.textContent = _t('处理中…');
            try {
              const res = await api(`/admin/api/books/${encodeURIComponent(oneShotBook.id)}/epub-mode`, {
                method: 'POST',
                headers: { 'X-FK115-User-Id': currentUserId() },
                body: { mode: nextMode },
              });
              if (!onCurrentSeries()) return;
              if (typeof bumpCoverVersion === 'function') bumpCoverVersion();
              toast(nextMode === 'force_images'
                ? (res && Number(res.pageCount || 0) > 0 ? _t('已切换为按图片页提取（共 {n} 页）', { n: res.pageCount }) : _t('已切换为按图片页提取'))
                : _t('已恢复自动判定'));
              renderSeriesDetail(seriesID);
            } catch (err) {
              if (!onCurrentSeries()) return;
              if (epubModeBtn.isConnected) {
                epubModeBtn.disabled = false;
                epubModeBtn.textContent = prevLabel;
              }
              toast(err.message, 'error');
            }
          };
        }
      }

      const retryTrackerBtn = document.getElementById('btn-retry-bgm-tracker');
      if (retryTrackerBtn) {
        retryTrackerBtn.onclick = async () => {
          retryTrackerBtn.disabled = true;
          retryTrackerBtn.textContent = _t('同步中…');
          try {
            await api(`/admin/api/series/${encodeURIComponent(seriesID)}/bangumi/tracker/retry`, { method: 'POST' });
            if (!onCurrentSeries()) return;
            toast(_t('已同步至 Bangumi'));
          } catch (err) {
            if (!onCurrentSeries()) return;
            toast(err.message || _t('Bangumi 同步失败'), 'error');
          }
          if (!onCurrentSeries()) return;
          renderSeriesDetail(seriesID);
        };
      }

      document.getElementById('btn-series-collections').onclick = () => openAddSeriesToCollectionModal(seriesID, title, () => {
        if (onCurrentSeries()) loadSeriesCollectionsBar(seriesID);
      }, { libraryId: s.libraryId });
      const markSeriesReadBtn = document.getElementById('btn-mark-series-read');
      if (markSeriesReadBtn) {
        markSeriesReadBtn.onclick = async () => {
          const activeUid = currentUserId();
          const seriesBookIds = books.map((b) => b.id);
          if (typeof clearPendingProgressForSeries === 'function') {
            clearPendingProgressForSeries(activeUid, seriesID, seriesBookIds);
          }
          try {
            await api(`/api/v1/series/${encodeURIComponent(seriesID)}/read-progress`, { method: 'POST' });
            if (typeof clearPendingProgressForSeries === 'function') {
              clearPendingProgressForSeries(activeUid, seriesID, seriesBookIds);
            }
            if (!onCurrentSeries()) return;
            toast(isOneShotView ? _t('已标记为已读') : _t('已将整部作品标记为已读'));
            renderSeriesDetail(seriesID);
          } catch (err) {
            if (!onCurrentSeries()) return;
            toast(err.message, 'error');
          }
        };
      }
      const resetSeriesReadBtn = document.getElementById('btn-reset-series-read');
      if (resetSeriesReadBtn) {
        resetSeriesReadBtn.onclick = async () => {
          if (!(await confirmModal(isOneShotView ? _t('确认清空该单篇的阅读进度？') : _t('确认清空整部作品的阅读进度？'), { title: _t('清空阅读进度'), confirmText: _t('确认清空') }))) return;
          if (!onCurrentSeries() || !resetSeriesReadBtn.isConnected) return;
          const activeUid = currentUserId();
          const seriesBookIds = books.map((b) => b.id);
          if (typeof clearPendingProgressForSeries === 'function') {
            clearPendingProgressForSeries(activeUid, seriesID, seriesBookIds);
          }
          try {
            await api(`/api/v1/series/${encodeURIComponent(seriesID)}/read-progress`, { method: 'DELETE' });
            if (typeof clearPendingProgressForSeries === 'function') {
              clearPendingProgressForSeries(activeUid, seriesID, seriesBookIds);
            }
            if (!onCurrentSeries()) return;
            toast(_t('阅读进度已重置'));
            renderSeriesDetail(seriesID);
          } catch (err) {
            if (!onCurrentSeries()) return;
            toast(err.message, 'error');
          }
        };
      }
    }
    bindSeriesActions();
    loadSeriesVersions(seriesID, bgmID);
    loadSeriesCollectionsBar(seriesID);
    if (isOneShotView && oneShotBook && typeof loadBookReadListsBar === 'function') {
      loadBookReadListsBar(oneShotBook.id);
    }
    if (typeof loadDetailRetainedBanner === 'function') {
      loadDetailRetainedBanner('series', seriesID, {
        containerId: 'series-retained-banner',
        isCurrent: onCurrentSeries,
        onRestored: () => renderSeriesDetail(seriesID, { silent: true }),
      });
    }

    content.querySelectorAll('button[data-maint]').forEach((btn) => {
      btn.onclick = async () => {
        const operation = btn.getAttribute('data-maint');
        const force = btn.getAttribute('data-force') === 'true';
        btn.disabled = true;
        try {
          await api('/admin/api/maintenance-jobs', {
            method: 'POST',
            body: { operation, seriesId: seriesID, force },
          });
          if (!onCurrentSeries() || !btn.isConnected) return;
          const isCover = operation === 'series_thumbnail';
          toast(isCover ? _t('首卷封面任务已加入队列') : _t('维护任务已加入队列'));
          navigate(isCover ? '/admin?tab=jobs&section=covers' : '/admin?tab=jobs&section=maint');
        } catch (err) {
          if (!onCurrentSeries()) return;
          if (btn.isConnected) btn.disabled = false;
          toast(err.message, 'error');
        }
      };
    });

    const panel = document.getElementById('series-maint-panel');
    if (admin && panel) {
      const stats = document.getElementById('series-maint-stats');
      const jobsBox = document.getElementById('series-maint-jobs');
      const isCurrent = () => onCurrentSeries() && panel.isConnected;
      let statsLoaded = detail.indexSummary !== undefined;
      let statsLoading = false;
      const loadStats = async () => {
        if (!panel.open || !stats || statsLoaded || statsLoading || !isCurrent()) return;
        statsLoading = true;
        stats.textContent = _t('正在加载维护统计…');
        try {
          const result = await api(`/admin/api/series/${encodeURIComponent(seriesID)}/detail?maintOnly=1`, { isCurrent });
          if (!isCurrent()) return;
          stats.innerHTML = maintenanceStatsHTML(result);
          statsLoaded = true;
          bookMaint = result.bookMaint || {};
          for (const { id } of books) {
            if (bookMaint[id]) {
              if (extras[id] == null) extras[id] = {};
              Object.assign(extras[id], bookMaint[id]);
            }
          }
          if (booksBody?.isConnected && Object.keys(bookMaint).length > 0 && typeof seriesBooks.patchBookMaint === 'function') {
            seriesBooks.patchBookMaint(bookMaint);
          }
        } catch (_) {
          if (isCurrent()) stats.textContent = _t('维护统计加载失败，请重新展开。');
        } finally {
          statsLoading = false;
        }
      };
      panel.ontoggle = loadStats;
      const showJobs = (jobs) => {
        if (!isCurrent() || !jobsBox) return;
        jobsBox.innerHTML = renderMaintJobRows(jobs);
        bindMaintCancelButtons(jobsBox, () => pollSeriesMaint(seriesID));
        if ((jobs || []).some((j) => j.status === 'queued' || j.status === 'running')) {
          panel.open = true;
          void loadStats();
          schedulePoll(() => pollSeriesMaint(seriesID), 2000, seq);
        }
      };
      if (maintJobs.length > 0) showJobs(maintJobs);
      else void api(`/admin/api/maintenance-jobs?targetType=series&targetId=${encodeURIComponent(seriesID)}&limit=6`, { isCurrent })
        .then(showJobs).catch(() => {});
      void loadStats();
    }
  }

  function loadSeriesVersions(seriesID, bgmID) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    if (!bgmID || Number(bgmID) <= 0) return;
    const qs = new URLSearchParams(location.search);
    const keepVersionsFlag = qs.get('versions') === '1';
    const seq = (typeof state === 'object' && state ? state.routeSeq : 0);
    const box = document.getElementById('series-versions');
    const targetURL = (id) => {
      const params = new URLSearchParams();
      if (keepVersionsFlag) params.set('versions', '1');
      const q = params.toString();
      return `/series/${encodeURIComponent(id)}${q ? '?' + q : ''}`;
    };
    api(`/admin/api/bookshelf/versions/${encodeURIComponent(seriesID)}`)
      .then(({ versions, lastRead }) => {
        if (seq !== (typeof state === 'object' && state ? state.routeSeq : 0) || !box?.isConnected || (versions || []).length < 2) return;
        const currentVer = versions.find((v) => v.id === seriesID) || versions[0];
        let resume = '';
        if (lastRead && !lastRead.completed) {
          resume = `<a class="btn btn-primary btn-sm" data-stop-toggle href="/reader/series/${encodeURIComponent(lastRead.seriesId)}/book/${encodeURIComponent(lastRead.bookId)}?page=${Number(lastRead.page) || 1}">${esc(_t('继续最近阅读'))}</a>`;
        } else if (lastRead && lastRead.seriesId !== seriesID) {
          resume = `<a class="btn btn-sm" data-stop-toggle href="${targetURL(lastRead.seriesId)}" data-nav>${esc(_t('回到最近读的版本'))}</a>`;
        }
        box.innerHTML = `
          <details class="series-versions-panel">
            <summary class="series-versions-summary">
              <div class="series-versions-head">
                <span class="series-versions-title">
                  <span class="series-versions-caret">▶</span>
                  <span class="series-versions-label">${esc(_t('多版本切换'))}</span>
                  <span class="badge badge-accent series-versions-count">${esc(_t('共 {n} 个版本', { n: versions.length }))}</span>
                </span>
                ${resume ? `<span class="series-versions-resume">${resume}</span>` : ''}
              </div>
              <div class="series-versions-current">${esc(_t('当前：{lib} · {provider}（{n} 册）', { lib: currentVer.library, provider: providerLabel(currentVer.provider), n: Number(currentVer.booksCount) }))}</div>
            </summary>
            <div class="series-versions-list">
              ${versions.map((v) => {
                const isCur = v.id === seriesID;
                const isLast = lastRead && lastRead.seriesId === v.id;
                return `
                  <a class="series-version-item ${isCur ? 'is-current' : ''}" href="${targetURL(v.id)}" data-nav>
                    <span class="series-version-main">
                      <span class="series-version-name" title="${esc(v.name)}">${esc(v.name)}</span>
                      <span class="series-version-meta">${esc(_t('{lib} · {provider} · {n} 册', { lib: v.library, provider: providerLabel(v.provider), n: Number(v.booksCount) }))}</span>
                    </span>
                    <span class="series-version-actions">
                      ${isLast ? `<span class="badge">${esc(_t('最近阅读'))}</span>` : ''}
                      ${isCur ? `<span class="badge badge-accent">${esc(_t('当前'))}</span>` : `<span class="btn btn-sm">${esc(_t('切换'))}</span>`}
                    </span>
                  </a>`;
              }).join('')}
            </div>
          </details>`;
        box.querySelectorAll('[data-stop-toggle]').forEach((el) => {
          el.addEventListener('click', (ev) => ev.stopPropagation());
        });
      }).catch(() => {});
  }

  async function pollSeriesMaint(seriesID) {
    const seq = (typeof state === 'object' && state ? state.routeSeq : 0);
    const uid = currentUserId();
    const isCurrent = () => uid && seq === (typeof state === 'object' && state ? state.routeSeq : 0) && isSeriesPath(seriesID) && uid === currentUserId();
    if (!isCurrent()) return;
    const opts = { headers: { 'X-FK115-User-Id': uid }, isCurrent };
    try {
      const jobs = await api(`/admin/api/maintenance-jobs?targetType=series&targetId=${encodeURIComponent(seriesID)}&limit=6`, opts);
      if (!isCurrent()) return;
      const box = document.getElementById('series-maint-jobs');
      if (box) {
        box.innerHTML = renderMaintJobRows(jobs || []);
        bindMaintCancelButtons(box, () => pollSeriesMaint(seriesID));
      }
      if ((jobs || []).some((j) => j.status === 'queued' || j.status === 'running')) {
        schedulePoll(() => pollSeriesMaint(seriesID), 2000, seq);
      } else {
        stopPolling(seq);
        const panelOpen = document.getElementById('series-maint-panel')?.open;
        const progressVersion = state.seriesBooks?.progressVersion;
        const visibleCount = state.seriesBooks?.seriesBooksBatchLimit || SERIES_BOOKS_BATCH_SIZE;
        const limit = visibleCount > 500 ? 0 : visibleCount;
        const detail = await api(`/admin/api/series/${encodeURIComponent(seriesID)}/detail?booksLimit=${limit}&includeMaint=0`, opts);
        if (!isCurrent()) return;
        if (progressVersion !== state.seriesBooks?.progressVersion) {
          await pollSeriesMaint(seriesID);
          return;
        }
        bumpCoverVersion();
        paintSeriesDetail(seriesID, detail, jobs || []);
        const panel = document.getElementById('series-maint-panel');
        if (panelOpen && panel) panel.open = true;
      }
    } catch (_) { if (isCurrent()) stopPolling(seq); }
  }

  function renderMaintJobRows(jobs) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    if (!jobs || jobs.length === 0) return '';
    const statusBadges = {
      queued: [_t('排队中'), 'badge-accent'],
      running: [_t('运行中'), 'badge-accent'],
      success: [_t('已完成'), 'badge-success'],
      partial: [_t('部分成功'), 'badge-warn'],
      failed: [_t('失败'), 'badge-danger'],
      canceled: [_t('已取消'), ''],
    };
    return `<div style="margin-top:8px;display:grid;gap:6px">${jobs.map((j) => {
      const [label, badge] = statusBadges[j.status] || [j.status, ''];
      return `
      <div style="display:flex;align-items:center;justify-content:space-between;flex-wrap:wrap;gap:8px 10px;padding:7px 10px;border-radius:6px;background:var(--bg-input);border:1px solid var(--border)">
        <div style="min-width:0;overflow-wrap:anywhere;word-break:break-word">
          <span class="badge ${badge}">${esc(label)}</span>
          <strong style="margin-left:6px">${esc(j.operation)}</strong>
          <span style="color:var(--text-secondary);margin-left:8px">${esc(_t('{processed}/{total} · 成功 {ok} · 跳过 {skipped} · 失败 {failed}', { processed: j.processedItems ?? 0, total: j.totalItems ?? 0, ok: j.succeededItems ?? j.generatedCount ?? 0, skipped: j.skippedItems ?? j.skippedCount ?? 0, failed: j.failedItems ?? j.failedCount ?? 0 }))}</span>
          ${Array.isArray(j.errors) && j.errors.length ? `<ul style="color:var(--danger);margin:4px 0 0;padding-inline-start:20px">${j.errors.map((err) => `<li>${esc(err)}</li>`).join('')}</ul>` : ''}
        </div>
        ${(j.status === 'queued' || j.status === 'running') ? `<button type="button" class="btn btn-sm" data-cancel-maint="${esc(j.id)}">${esc(_t('取消'))}</button>` : ''}
      </div>`;
    }).join('')}</div>`;
  }

  function bindMaintCancelButtons(root, onDone) {
    root.querySelectorAll('button[data-cancel-maint]').forEach((btn) => {
      btn.onclick = async () => {
        try {
          await api(`/admin/api/maintenance-jobs/${encodeURIComponent(btn.getAttribute('data-cancel-maint'))}/cancel`, { method: 'POST' });
          if (btn.isConnected && onDone) onDone();
        } catch (err) { toast(err.message, 'error'); }
      };
    });
  }

  // --- Feedback Telemetry Helpers ---

  function openFeedbackTelemetryPreviewModal(data) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    if (typeof openModal !== 'function') return;
    const summaryObj = (data && data.summary) || {};
    let summaryText = '{}';
    try {
      summaryText = JSON.stringify(summaryObj, null, 2);
    } catch (_) {}
    const diagText = String((data && data.diagnosticsText) || '').trim() || _t('(当前暂无脱敏诊断日志)');
    const summaryBytesText = typeof fmtBytes === 'function' ? fmtBytes((data && data.summaryBytes) || 0) : `${Number((data && data.summaryBytes) || 0)} B`;
    const diagBytesText = typeof fmtBytes === 'function' ? fmtBytes((data && data.diagnosticsBytes) || 0) : `${Number((data && data.diagnosticsBytes) || 0)} B`;
    openModal({
      title: _t('待上传脱敏遥测内容预览'),
      bodyHTML: `
        <div class="fb-telemetry-preview-grid">
          <div class="fb-success-box" style="margin-top:0">
            ${esc(_t('以下内容为即将自动上报的完整明文预览：100% 零书名、零文件名、零本机/网盘路径、零原始 IP、零 Token/密码/MAFB 反馈码。'))}
          </div>
          <div class="fb-telemetry-preview-section">
            <div class="fb-telemetry-preview-head">
              <span>${esc(_t('结构化性能摘要 JSON'))}</span>
              <span class="badge">${esc(summaryBytesText)}</span>
            </div>
            <pre class="fb-telemetry-preview-pre" id="fb-telemetry-preview-summary">${esc(summaryText)}</pre>
          </div>
          <div class="fb-telemetry-preview-section">
            <div class="fb-telemetry-preview-head">
              <span>${esc(_t('脱敏诊断日志原文'))}</span>
              <span class="badge">${esc(diagBytesText)}</span>
            </div>
            <pre class="fb-telemetry-preview-pre" id="fb-telemetry-preview-diag">${esc(diagText)}</pre>
          </div>
        </div>
      `,
      footHTML: `<button type="button" class="btn btn-primary" id="fb-telemetry-preview-close">${esc(_t('关闭'))}</button>`,
      onMount: (root) => {
        const closeBtn = (root && typeof root.querySelector === 'function' ? root.querySelector('#fb-telemetry-preview-close') : null)
          || document.getElementById('fb-telemetry-preview-close');
        if (closeBtn && typeof closeModal === 'function') {
          closeBtn.onclick = () => closeModal();
        }
      },
    });
  }

  function bindFeedbackTelemetryControls(card, currentStatus, isActive, onStatusUpdated) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    if (!card) return;
    const toggle = typeof card.querySelector === 'function' ? card.querySelector('#fb-telemetry-toggle') : null;
    if (toggle) {
      toggle.onchange = async () => {
        const enabled = Boolean(toggle.checked);
        toggle.disabled = true;
        try {
          const next = await api('/admin/api/feedback/telemetry', { method: 'PUT', body: { enabled } });
          if (typeof isActive === 'function' && !isActive()) return;
          toast(enabled ? _t('已开启每日自动上传脱敏诊断与性能摘要') : _t('已关闭每日自动上传，您的徽章与手动反馈不受影响'));
          if (typeof onStatusUpdated === 'function') onStatusUpdated(next || currentStatus);
        } catch (err) {
          if (typeof isActive !== 'function' || isActive()) {
            toggle.checked = !enabled;
            toggle.disabled = false;
            toast((err && err.message) || _t('更新自动上传设置失败'), 'error');
          }
        }
      };
    }

    const previewBtn = typeof card.querySelector === 'function' ? card.querySelector('#fb-telemetry-preview-btn') : null;
    if (previewBtn) {
      previewBtn.onclick = async () => {
        previewBtn.disabled = true;
        const origText = previewBtn.textContent || _t('预览待上传内容');
        previewBtn.textContent = _t('加载中…');
        try {
          const data = await api('/admin/api/feedback/telemetry/preview');
          if (typeof isActive === 'function' && !isActive()) return;
          openFeedbackTelemetryPreviewModal(data);
        } catch (err) {
          if (typeof isActive !== 'function' || isActive()) {
            toast((err && err.message) || _t('加载遥测预览失败'), 'error');
          }
        } finally {
          if (previewBtn.isConnected !== false) {
            previewBtn.disabled = false;
            previewBtn.textContent = origText;
          }
        }
      };
    }
  }

  // <shard-exports>
  Object.assign(MA.shelf, {
    currentUserId, loadCoverVersion, bumpCoverVersion, syncCatalogRevision, coverThumbURL,
    isSeriesPath, openBatchMaintModal, renderSeriesDetail, renderMaintJobRows,
    bindMaintCancelButtons, bindFeedbackTelemetryControls,
  });
  // </shard-exports>
})(window.__MA_INTERNAL__);
