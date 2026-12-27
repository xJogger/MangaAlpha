// INVARIANT(§6.1, §6.2)

/** @param {MangaAlphaInternal} MA */
(function (MA) {
  'use strict';

  // <shard-imports>
  const { state } = MA;
  const {
    api, closeActionMenu, displayPref, esc, filterChipsHTML, focusIfDesktop, getCardSize,
    getRouteSignal, isAbortError, isAdminUser, mergedWorks, navigate, posterSkeletonGridHTML,
    posterSkeletonHTML, providerLabel, renderShell, seriesCardHTML, setCardSize,
    teardownShelfObserver, toast,
  } = MA.core;
  /** @type {MAShelfNamespace['coverThumbURL']} */
  const coverThumbURL = (...args) => MA.shelf.coverThumbURL(...args);
  /** @type {MAShelfNamespace['currentUserId']} */
  const currentUserId = (...args) => MA.shelf.currentUserId(...args);
  /** @type {MAAdminNamespace['createLibraryActionController']} */
  const createLibraryActionController = (...args) => MA.admin.createLibraryActionController(...args);
  /** @type {MACoreNamespace['isAccessRevokedError']} */
  const isAccessRevokedError = (...args) => MA.core.isAccessRevokedError(...args);
  /** @type {MAShelfNamespace['mergePendingBookProgress']} */
  const mergePendingBookProgress = (...args) => MA.shelf.mergePendingBookProgress(...args);
  // </shard-imports>

  // --- Home View (/) ---

  function renderHome() {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    document.title = _t('书架 · MangaAlpha');
    const seq = (typeof state === 'object' && state ? state.routeSeq : 0);
    teardownHomeGridObserver();
    const continueSize = displayPref('homeContinueSize');
    const updatedSize = displayPref('homeUpdatedSize');
    const addedSize = displayPref('homeAddedSize');
    const allDisabled = continueSize === 0 && updatedSize === 0 && addedSize === 0;
    const skeletonCount = updatedSize > 0 ? homeSkeletonCount(updatedSize) : 0;
    renderShell('home', `<section id="home-libs"></section>
      <section id="home-continue" aria-live="polite"></section>
      <section id="home-updated" aria-live="polite">${updatedSize > 0 ? `
        <div class="section-block">
          <div class="section-head"><h2>${esc(_t('最近更新'))}</h2></div>
          ${posterSkeletonGridHTML(skeletonCount)}
        </div>` : ''}</section>
      <section id="home-added" aria-live="polite"></section>
      <section id="home-empty" aria-live="polite"></section>`);
    function load(slot, fetchData, render, afterRender) {
      fetchData().then((data) => {
        if (seq !== (typeof state === 'object' && state ? state.routeSeq : 0)) return;
        const target = document.getElementById(slot);
        if (target) {
          target.innerHTML = render(data);
          if (typeof afterRender === 'function') afterRender(target, data);
        }
      }).catch((err) => {
        if (seq !== (typeof state === 'object' && state ? state.routeSeq : 0)) return;
        const target = document.getElementById(slot);
        if (!target) return;
        target.innerHTML = `<div class="empty-box">${esc(err.message)} <button type="button" class="btn btn-sm">${esc(_t('重试'))}</button></div>`;
        target.querySelector('button').onclick = () => load(slot, fetchData, render, afterRender);
      });
    }
    const seriesURL = mergedWorks() ? '/admin/api/bookshelf/series?merge_bangumi=1&' : '/api/v1/series?';
    let initialLibsPromise = api('/api/v1/libraries');
    const libsReady = initialLibsPromise.then((libs) => {
      if (seq === (typeof state === 'object' && state ? state.routeSeq : 0)) {
        state.libraries = libs || [];
        state.librariesScopeKey = [
          (state.auth && state.auth.userId) || '',
          Boolean(state.auth && state.auth.showNsfw) ? '1' : '0',
          Number(state.auth && state.auth.authorizedLibrariesCount) || 0,
          Boolean(state.auth && state.auth.hasHiddenLibraries) ? '1' : '0',
          String(state.coverVer || 0),
        ].join('|');
      }
      return libs || [];
    }).catch(() => state.libraries || []);
    load('home-libs', () => {
      const p = initialLibsPromise || api('/api/v1/libraries');
      initialLibsPromise = null;
      return p;
    }, (libs) => {
      state.libraries = libs || [];
      const emptyEl = document.getElementById('home-empty');
      let html = '';
      const allAuthorizedHidden = state.libraries.length === 0 && Boolean(
        state.auth && (state.auth.hasHiddenLibraries || Number(state.auth.authorizedLibrariesCount || 0) > 0),
      );
      if (state.libraries.length === 0) {
        if (emptyEl) emptyEl.innerHTML = '';
        if (allAuthorizedHidden) {
          html += `
            <div class="card" style="text-align:center;padding:38px 20px">
              <h2>${esc(_t('当前已隐藏全部已授权书库'))}</h2>
              <p style="color:var(--text-secondary);max-width:540px;margin:8px auto 18px">
                ${esc(_t('你在「账号设置」中已将全部已授权书库设为隐藏，因此书架、历史与外部客户端暂不展示任何书库。可前往账号设置恢复显示。'))}
              </p>
              <a href="/account" data-nav class="btn btn-primary">${esc(_t('前往账号设置恢复显示'))}</a>
            </div>`;
        } else {
          const welcomeAdminHTML = esc(_t('当前暂无可展示的书库（尚未创建书库，或所有书库均已设为隐藏）。支持挂载 {s1}、{s2} 与 {s3}，并支持 Bangumi 中文元数据刮削与内置简体中文双页阅读器。', { s1: '__S1__', s2: '__S2__', s3: '__S3__' }))
            .replace('__S1__', `<strong>${esc(_t('115 网盘目录'))}</strong>`)
            .replace('__S2__', `<strong>${esc(_t('本地 / SMB 挂载目录'))}</strong>`)
            .replace('__S3__', `<strong>${esc(_t('WebDAV 远程目录（CloudDrive2 / OpenList / NAS）'))}</strong>`);
          html += isAdminUser() ? `
            <div class="card" style="text-align:center;padding:38px 20px">
              <h2>${esc(_t('欢迎来到 MangaAlpha 书架'))}</h2>
              <p style="color:var(--text-secondary);max-width:540px;margin:8px auto 18px">${welcomeAdminHTML}</p>
              <a href="/admin?tab=libraries" data-nav class="btn btn-primary">${esc(_t('前往管理后台管理书库'))}</a>
            </div>` : `
            <div class="card" style="text-align:center;padding:38px 20px">
              <h2>${esc(_t('欢迎来到 MangaAlpha 书架'))}</h2>
              <p style="color:var(--text-secondary);max-width:540px;margin:8px auto 18px">
                ${esc(_t('当前账号暂无可访问的书库。请联系管理员在「用户管理」中为你分配书库访问权限。'))}
              </p>
              <a href="/account" data-nav class="btn btn-primary">${esc(_t('查看账号设置'))}</a>
            </div>`;
        }
      } else if (emptyEl) {
        emptyEl.innerHTML = allDisabled ? `
          <div class="card" style="text-align:center;padding:38px 20px;max-width:560px;margin:18px auto 0">
            <h2>${esc(_t('首页展示板块已全部关闭'))}</h2>
            <p style="color:var(--text-secondary);max-width:460px;margin:8px auto 18px">
              ${esc(_t('「继续阅读」「最近更新」「最新入库」当前均已关闭，可在账号设置中随时重新开启。'))}
            </p>
            <div style="display:flex;justify-content:center;flex-wrap:wrap;gap:10px">
              <a href="/libraries" data-nav class="btn btn-primary">${esc(_t('浏览书库'))}</a>
              <a href="/account" data-nav class="btn">${esc(_t('账号设置'))}</a>
            </div>
          </div>` : '';
      }

      return html;
    });
    if (continueSize > 0) {
      const continueFetchSize = homeContinueFetchSize(continueSize);
      load(
        'home-continue',
        () => api(`/admin/api/bookshelf/continue-reading?size=${continueFetchSize}&merge_bangumi=${mergedWorks() ? '1' : '0'}`),
        (res) => renderHomeContinueHTML(res, continueSize),
        (target) => syncHomeSlotGrid(target, seq),
      );
    }
    if (updatedSize > 0) {
      const updatedFetchSize = homePosterFetchSize(updatedSize);
      load('home-updated', () => Promise.all([api(seriesURL + 'sort=lastModifiedDate,desc&size=' + updatedFetchSize), libsReady]).then(([data]) => data), (res) => {
        const updatedList = res?.content || [];
        let html = '';
        if (updatedList.length > 0) {
          html += `
            <section class="section-block">
              <div class="section-head">
                <h2>${esc(_t('最近更新'))}</h2>
                <a href="/libraries?sort=lastModifiedDate,desc" data-nav class="more-link">${esc(_t('更多 →'))}</a>
              </div>
              <div class="poster-grid" data-home-grid="poster" data-home-target="${esc(String(updatedSize))}">${updatedList.map((x) => seriesCardHTML(x)).join('')}</div>
            </section>`;
        }

        return html;
      }, (target) => syncHomeSlotGrid(target, seq));
    }
    if (addedSize > 0) {
      const addedFetchSize = homePosterFetchSize(addedSize);
      load('home-added', () => Promise.all([api(seriesURL + 'sort=createdDate,desc&size=' + addedFetchSize), libsReady]).then(([data]) => data), (res) => {
        const addedList = res?.content || [];
        let html = '';
        if (addedList.length > 0) {
          html += `
            <section class="section-block">
              <div class="section-head">
                <h2>${esc(_t('最新入库'))}</h2>
                <a href="/libraries?sort=createdDate,desc" data-nav class="more-link">${esc(_t('更多 →'))}</a>
              </div>
              <div class="poster-grid" data-home-grid="poster" data-home-target="${esc(String(addedSize))}">${addedList.map((x) => seriesCardHTML(x)).join('')}</div>
            </section>`;
        }

        return html;
      }, (target) => syncHomeSlotGrid(target, seq));
    }
  }

  function renderHomeContinueHTML(res, targetSize = null) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const validGroups = (res?.content || []).filter((g) => {
      const rawBook = (g && g.primary) || g;
      return Boolean(rawBook && rawBook.id);
    });
    if (validGroups.length === 0) return '';
    const resolvedTarget = Number(targetSize) > 0
      ? Math.floor(Number(targetSize))
      : (typeof displayPref === 'function' ? Number(displayPref('homeContinueSize')) || validGroups.length : validGroups.length);
    const totalInProgress = Math.max(validGroups.length, Number(res?.totalElements || 0));
    return `
      <section class="section-block">
        <div class="section-head">
          <h2>${esc(_t('继续阅读'))}</h2>
        </div>
        <div class="continue-grid" data-home-grid="continue" data-home-target="${esc(String(resolvedTarget))}" data-home-total="${esc(String(totalInProgress))}">
          ${validGroups.map((g) => {
            const rawBook = (g && g.primary) || g;
            const b = typeof mergePendingBookProgress === 'function' ? mergePendingBookProgress(rawBook) : rawBook;
            const rp = b.readProgress;
            const completed = Boolean(rp && rp.completed);
            const pg = (rp && rp.page) || 1;
            const totalPg = (b.media && b.media.pagesCount) || 0;
            const readerURL = `/reader/series/${encodeURIComponent(b.seriesId)}/book/${encodeURIComponent(b.id)}?page=${completed ? 1 : pg}`;
            const seriesURL = `/series/${encodeURIComponent(b.seriesId)}${g && g.mergedByBangumi && g.bgmSubjectId ? '?versions=1' : ''}`;
            const seriesTitle = b.seriesTitle || b.name || _t('未命名');
            const bookTitle = (b.metadata && b.metadata.title) ? b.metadata.title : b.name;
            const otherInProgress = Number((g && g.otherInProgressCount) || 0);
            const statusBadge = completed
              ? `<span class="badge badge-success">${esc(_t('已读完'))}</span>`
              : (rp && rp.page > 0)
                ? `<span class="badge badge-accent">${esc(totalPg > 0 ? _t('第 {page} / {total} 页', { page: pg, total: totalPg }) : _t('第 {page} 页', { page: pg }))}</span>`
                : `<span class="badge">${esc(_t('未读'))}</span>`;
            return `
              <div class="continue-card">
                <a href="${seriesURL}" data-nav>
                  <img loading="lazy" src="${coverThumbURL('series', b.seriesId)}" alt="">
                </a>
                <div class="continue-info">
                  <a href="${seriesURL}" data-nav class="continue-series" title="${esc(seriesTitle)}">${esc(seriesTitle)}</a>
                  <div class="continue-book" title="${esc(bookTitle)}">${esc(bookTitle)}</div>
                  <div class="continue-badges">
                    ${statusBadge}
                    ${b._pendingSync ? `<span class="badge badge-warn" data-pending-sync-book="${esc(b.id)}">${esc(_t('待同步'))}</span>` : ''}
                    ${otherInProgress > 0 ? `<span class="badge" title="${esc(_t('同作品还有 {n} 卷正在阅读，点击系列名查看全部卷', { n: otherInProgress }))}">${esc(_t('另有 {n} 卷在读', { n: otherInProgress }))}</span>` : ''}
                  </div>
                </div>
                <a href="${readerURL}" class="btn btn-primary btn-sm">${esc(completed ? _t('重读') : _t('继续读'))}</a>
              </div>`;
          }).join('')}
        </div>
      </section>`;
  }

  let homeGridObserver = null;
  let homeGridObserverSeq = -1;
  let homeGridResizeHandler = null;
  const homeGridObservedSlots = new Map();

  function homePosterFetchSize(targetSize) {
    const n = Math.max(0, Math.floor(Number(targetSize) || 0));
    if (n <= 0) return 0;
    return Math.min(60, Math.max(n + 10, 12));
  }

  function homeContinueFetchSize(targetSize) {
    const n = Math.max(0, Math.floor(Number(targetSize) || 0));
    if (n <= 0) return 0;
    return Math.min(32, n + 4);
  }

  function measureGridColumns(gridEl, kind = '') {
    const isContinue = kind === 'continue' || Boolean(
      gridEl && (
        (gridEl.classList && typeof gridEl.classList.contains === 'function' && gridEl.classList.contains('continue-grid')) ||
        String(gridEl.className || '').split(/\s+/).includes('continue-grid')
      ),
    );
    const getCS = typeof getComputedStyle === 'function'
      ? getComputedStyle
      : (typeof window !== 'undefined' && typeof window.getComputedStyle === 'function' ? window.getComputedStyle : null);
    if (gridEl && (gridEl.className || gridEl.nodeType === 1) && getCS) {
      try {
        const cs = getCS(gridEl);
        const gtc = String((cs && cs.gridTemplateColumns) || '').trim();
        if (gtc && gtc !== 'none' && !/repeat\(|minmax\(/i.test(gtc)) {
          const tracks = gtc.split(/\s+/).filter(Boolean);
          if (tracks.length > 0 && tracks.every((t) => /^\d+(?:\.\d+)?px$/i.test(t) && parseFloat(t) > 0)) {
            return tracks.length;
          }
        }
      } catch (_) {}
    }
    const winWidth = typeof window !== 'undefined' ? Number(window.innerWidth || 0) : 0;
    const elWidth = gridEl ? Number(gridEl.clientWidth || 0) : 0;
    const width = elWidth > 0 ? elWidth : winWidth;
    if (!(width > 0)) return 1;
    const narrow = (winWidth > 0 ? winWidth : width) <= 780;
    if (isContinue) {
      if (narrow) return 1;
      return Math.max(1, Math.floor((width + 14) / (290 + 14)));
    }
    const rawCardSize = typeof getCardSize === 'function'
      ? getCardSize()
      : ((typeof document !== 'undefined' && document.documentElement && document.documentElement.dataset && document.documentElement.dataset.cardSize) || 'standard');
    const cardSize = rawCardSize === 'compact' || rawCardSize === 'large' ? rawCardSize : 'standard';
    const minCol = cardSize === 'compact'
      ? (narrow ? 104 : 132)
      : (cardSize === 'large' ? (narrow ? 164 : 212) : (narrow ? 132 : 164));
    const gap = narrow ? (cardSize === 'compact' ? 10 : 12) : 16;
    return Math.max(1, Math.floor((width + gap) / (minCol + gap)));
  }

  function alignedGridPageSize(targetSize, cols) {
    return Number.isFinite(cols) && cols > 1
      ? Math.max(cols, Math.round(targetSize / cols) * cols)
      : targetSize;
  }

  function pageGridColumns(grid, container = document.getElementById('page-content')) {
    if (grid?.clientWidth > 0) return measureGridColumns(grid, 'poster');
    if (!(container?.clientWidth > 0)) return 1;
    const narrow = (window.innerWidth || container.clientWidth) <= 780;
    return measureGridColumns({ clientWidth: Math.max(1, container.clientWidth - (narrow ? 24 : 36)) }, 'poster');
  }

  function calcHomePosterVisibleCount(available, targetSize, cols) {
    const avail = Math.max(0, Math.floor(Number(available) || 0));
    const n = Math.max(0, Math.floor(Number(targetSize) || 0));
    const c = Math.max(1, Math.floor(Number(cols) || 1));
    if (avail === 0 || n === 0) return 0;
    if (c <= 1) return Math.min(avail, n);
    if (avail <= c) return avail;
    const nearestRows = Math.max(1, Math.round(n / c));
    const ideal = nearestRows * c;
    if (avail >= ideal) return ideal;
    return Math.max(c, Math.floor(avail / c) * c);
  }

  function calcHomeContinueVisibleCount(available, totalElements, targetSize, cols) {
    const avail = Math.max(0, Math.floor(Number(available) || 0));
    const n = Math.max(0, Math.floor(Number(targetSize) || 0));
    const c = Math.max(1, Math.floor(Number(cols) || 1));
    if (avail === 0 || n === 0) return 0;
    const totalInProgress = Math.max(avail, Math.max(0, Math.floor(Number(totalElements) || 0)));
    if (totalInProgress <= n) return avail;
    if (c <= 1) return Math.min(avail, n);
    if (avail < c) return avail;
    const nearestRows = Math.max(1, Math.round(n / c));
    const ideal = nearestRows * c;
    if (avail >= ideal) return ideal;
    return Math.max(c, Math.floor(avail / c) * c);
  }

  function homeSkeletonCount(targetSize) {
    const n = Math.max(0, Math.floor(Number(targetSize) || 0));
    if (n <= 0) return 0;
    const host = typeof document !== 'undefined' && typeof document.getElementById === 'function'
      ? document.getElementById('page-content')
      : null;
    const winWidth = typeof window !== 'undefined' ? Number(window.innerWidth || 0) : 0;
    const hostWidth = host ? Number(host.clientWidth || 0) : 0;
    const shellWidth = hostWidth > 0 ? Math.min(1440, hostWidth) : Math.min(1440, winWidth);
    const narrow = (winWidth > 0 ? winWidth : shellWidth) <= 780;
    const padX = narrow ? 24 : 36;
    const netWidth = shellWidth > 0 ? Math.max(0, shellWidth - padX) : 0;
    const cols = measureGridColumns(netWidth > 0 ? { clientWidth: netWidth } : null, 'poster');
    if (cols <= 1) return Math.min(8, n);
    if (n < cols) return n;
    const target = Math.min(n, Math.max(cols, 8));
    const rows = Math.max(1, Math.round(target / cols));
    if (rows * cols > n) {
      return Math.max(cols, Math.floor(n / cols) * cols);
    }
    return rows * cols;
  }

  function alignHomeGridElement(gridEl) {
    if (!gridEl) return 0;
    const kind = (typeof gridEl.getAttribute === 'function' && gridEl.getAttribute('data-home-grid')) || '';
    const targetSize = Number((typeof gridEl.getAttribute === 'function' && gridEl.getAttribute('data-home-target')) || 0);
    if (!kind || !(targetSize > 0)) return 0;
    const rawCards = gridEl.children
      ? Array.from(gridEl.children)
      : (typeof gridEl.querySelectorAll === 'function'
        ? Array.from(gridEl.querySelectorAll(kind === 'continue' ? '.continue-card' : '.poster-card'))
        : []);
    if (rawCards.length === 0) return 0;
    const cols = measureGridColumns(gridEl, kind);
    let visibleCount;
    if (kind === 'continue') {
      const totalElements = Number((typeof gridEl.getAttribute === 'function' && gridEl.getAttribute('data-home-total')) || 0);
      visibleCount = calcHomeContinueVisibleCount(rawCards.length, totalElements, targetSize, cols);
    } else {
      visibleCount = calcHomePosterVisibleCount(rawCards.length, targetSize, cols);
    }
    for (let i = 0; i < rawCards.length; i += 1) {
      const shouldHide = i >= visibleCount;
      if (rawCards[i].hidden !== shouldHide) {
        rawCards[i].hidden = shouldHide;
      }
    }
    return visibleCount;
  }

  function isHomeGridRouteActive(expectedSeq) {
    if (expectedSeq !== (typeof state === 'object' && state ? state.routeSeq : 0)) return false;
    if (typeof document === 'undefined' || typeof document.getElementById !== 'function') return false;
    const anchor = document.getElementById('home-updated');
    return Boolean(anchor && anchor.isConnected !== false);
  }

  function teardownHomeGridObserver() {
    if (homeGridObserver) {
      try { homeGridObserver.disconnect(); } catch (_) {}
      homeGridObserver = null;
    }
    homeGridObserverSeq = -1;
    homeGridObservedSlots.clear();
    if (homeGridResizeHandler && typeof window !== 'undefined' && typeof window.removeEventListener === 'function') {
      try { window.removeEventListener('resize', homeGridResizeHandler); } catch (_) {}
      homeGridResizeHandler = null;
    }
  }

  function observeHomeGrid(gridEl, seq, slotKey = '') {
    if (!gridEl || !isHomeGridRouteActive(seq)) {
      if (seq !== (typeof state === 'object' && state ? state.routeSeq : 0)) teardownHomeGridObserver();
      return;
    }
    const RO = typeof ResizeObserver === 'function'
      ? ResizeObserver
      : (typeof window !== 'undefined' && typeof window.ResizeObserver === 'function' ? window.ResizeObserver : null);
    if (RO) {
      if (!homeGridObserver || homeGridObserverSeq !== seq) {
        teardownHomeGridObserver();
        homeGridObserverSeq = seq;
        homeGridObserver = new RO((entries) => {
          if (!isHomeGridRouteActive(seq)) {
            teardownHomeGridObserver();
            return;
          }
          const list = Array.isArray(entries) ? entries : [];
          for (let i = 0; i < list.length; i += 1) {
            const target = list[i] && list[i].target;
            if (target && target.isConnected !== false) {
              alignHomeGridElement(target);
            }
          }
        });
      }
      if (slotKey) {
        const prev = homeGridObservedSlots.get(slotKey);
        if (prev && prev !== gridEl && typeof homeGridObserver.unobserve === 'function') {
          try { homeGridObserver.unobserve(prev); } catch (_) {}
        }
        homeGridObservedSlots.set(slotKey, gridEl);
      }
      homeGridObserver.observe(gridEl);
      return;
    }
    if (typeof window !== 'undefined' && typeof window.addEventListener === 'function') {
      if (homeGridObserverSeq !== seq) {
        teardownHomeGridObserver();
        homeGridObserverSeq = seq;
        homeGridResizeHandler = () => {
          if (!isHomeGridRouteActive(seq)) {
            teardownHomeGridObserver();
            return;
          }
          ['home-continue', 'home-updated', 'home-added'].forEach((id) => {
            const slot = document.getElementById(id);
            const g = slot && typeof slot.querySelector === 'function' ? slot.querySelector('[data-home-grid]') : null;
            if (g) alignHomeGridElement(g);
          });
        };
        const routeSig = typeof getRouteSignal === 'function' ? getRouteSignal() : undefined;
        window.addEventListener('resize', homeGridResizeHandler, routeSig ? { signal: routeSig } : undefined);
      }
    }
  }

  function syncHomeSlotGrid(slotEl, seq) {
    if (!slotEl || typeof slotEl.querySelector !== 'function') return;
    const slotKey = slotEl.id || '';
    const unobserveSlot = () => {
      if (!slotKey || !homeGridObservedSlots.has(slotKey)) return;
      const prev = homeGridObservedSlots.get(slotKey);
      if (prev && homeGridObserver && typeof homeGridObserver.unobserve === 'function') {
        try { homeGridObserver.unobserve(prev); } catch (_) {}
      }
      homeGridObservedSlots.delete(slotKey);
    };
    const gridEl = slotEl.querySelector('[data-home-grid]');
    if (!gridEl) {
      unobserveSlot();
      return;
    }
    const kind = (typeof gridEl.getAttribute === 'function' && gridEl.getAttribute('data-home-grid')) || '';
    const cards = gridEl.children
      ? Array.from(gridEl.children)
      : (typeof gridEl.querySelectorAll === 'function'
        ? Array.from(gridEl.querySelectorAll(kind === 'continue' ? '.continue-card' : '.poster-card'))
        : []);
    if (cards.length === 0) {
      unobserveSlot();
      return;
    }
    alignHomeGridElement(gridEl);
    observeHomeGrid(gridEl, seq, slotKey);
  }

  // --- Libraries Browse View ---

  function normalizeSearchFallback(res, currentQuery = '') {
    const sf = res && typeof res === 'object' ? res.searchFallback : null;
    if (!sf || typeof sf !== 'object') return null;
    const applied = sf.applied === true || sf.fallbackApplied === true;
    if (!applied) return null;
    const originalQuery = String(sf.originalQuery || currentQuery || '').trim();
    const fallbackQuery = String(sf.fallbackQuery || '').trim();
    const rawSteps = Number(sf.strippedSteps);
    const strippedSteps = Number.isFinite(rawSteps) && rawSteps > 0 ? Math.floor(rawSteps) : 0;
    return { applied: true, originalQuery, fallbackQuery, strippedSteps };
  }

  function renderSearchFallbackBannerHTML(fallback) {
    if (!fallback || !fallback.applied) return '';
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const fallbackQuery = String(fallback.fallbackQuery || '').trim();
    const hintText = fallbackQuery
      ? _t('未找到精确匹配，已自动放宽尾词搜索：「{query}」', { query: fallbackQuery })
      : _t('未找到精确匹配，已自动放宽尾词搜索');
    return `
      <div class="search-fallback-banner" id="shelf-search-fallback-banner" role="status" aria-live="polite" data-search-fallback-applied="1">
        <span class="search-fallback-text">${esc(hintText)}</span>
        <button type="button" class="btn btn-sm search-fallback-close" id="shelf-search-fallback-dismiss" aria-label="${esc(_t('关闭提示'))}">${esc(_t('关闭'))}</button>
      </div>`;
  }

  async function renderLibraries(libraryID, { silent = false, scrollTop = false, shelfAnchor = null, resize = false, throwOnAccessError = false, throwOnError = false, signal = null } = {}) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const seq = (typeof state === 'object' && state ? state.routeSeq : 0);
    const reqSeq = (state.shelfReqSeq = (state.shelfReqSeq || 0) + 1);
    const startPathname = location.pathname || '';
    let startSearch = location.search || '';
    const previousView = state.shelfView;
    let renderedView = null;
    const shelfUserId = (state.auth && state.auth.userId) || '';
    const isStillCurrent = () => seq === (typeof state === 'object' && state ? state.routeSeq : 0)
      && (renderedView ? state.shelfView === renderedView : reqSeq === state.shelfReqSeq)
      && ((state.auth && state.auth.userId) || '') === shelfUserId
      && (!silent || ((location.pathname || '') === startPathname && (location.search || '') === startSearch));
    const prevAdvOpen = silent ? Boolean(document.getElementById('filter-advanced-panel') && !document.getElementById('filter-advanced-panel').hidden) : false;
    const autoExpandAdv = !silent
      && displayPref('shelfExpandAdvanced') === true
      && (typeof window !== 'undefined' && Number(window.innerWidth || 0) > 780);
    const shouldOpenAdv = prevAdvOpen || autoExpandAdv;
    const currentCardSize = typeof getCardSize === 'function' ? getCardSize() : 'standard';
    const prevSelectSnapshots = silent ? new Map() : null;
    if (silent) {
      ['f-pub', 'f-nsfw'].forEach((id) => {
        const el = document.getElementById(id);
        if (el && !el.disabled && el.innerHTML) {
          prevSelectSnapshots.set(id, { html: el.innerHTML, value: el.value });
        }
      });
      state.shelfRefreshAbort?.abort();
    } else {
      teardownShelfObserver();
    }
    const readMultiParam = (params, primaryKey, legacyKey = '') => {
      const read = (k) => {
        if (!k || !params) return [];
        const arr = typeof params.getAll === 'function' ? params.getAll(k) : [params.get(k)];
        return arr.map((v) => String(v || '').trim()).filter(Boolean);
      };
      const seen = new Set();
      const out = [];
      for (const v of read(primaryKey).concat(legacyKey ? read(legacyKey) : [])) {
        if (seen.has(v)) continue;
        seen.add(v);
        out.push(v);
      }
      return out;
    };
    const sp = new URLSearchParams(location.search);
    const q = sp.get('q') || '';
    const readStatus = sp.get('read_status') || '';
    const scrapeStatus = sp.get('scrape_status') || '';
    const oneshot = sp.get('oneshot') || '';
    const seriesStatus = sp.get('status') || '';
    const canViewNSFW = Boolean(state.auth && state.auth.allowNsfw && state.auth.showNsfw);
    const rawNsfw = (sp.get('nsfw') || '').trim().toLowerCase();
    const nsfw = (rawNsfw === 'exclude' || rawNsfw === 'false')
      ? 'exclude'
      : ((rawNsfw === 'only' || rawNsfw === 'true') ? 'only' : '');
    const includeGenres = readMultiParam(sp, 'genre_all', 'genre');
    const excludeGenres = readMultiParam(sp, 'exclude_genre');
    const includeTags = readMultiParam(sp, 'tag_all', 'tag');
    const excludeTags = readMultiParam(sp, 'exclude_tag');
    const publisher = sp.get('publisher') || '';
    const author = sp.get('author') || '';
    const sort = sp.get('sort') || 'lastModifiedDate,desc';
    // Match the backend (`strings.Contains(strings.ToLower(strings.TrimSpace(sort)), "random")`)
    // so variants like `Random` or `random,desc` also use `ORDER BY RANDOM()`.
    // Such sorts reshuffle on every request, so appending pages would silently
    // drop works that were never sampled while the footer still claimed
    // "loaded everything". Random roaming stays on plain pagination.
    const isRandomSort = sort.trim().toLowerCase().includes('random');
    const infiniteEnabled = Boolean(displayPref('shelfInfiniteScroll'));
    const infinite = infiniteEnabled && !isRandomSort;
    const rawPage = Math.max(0, parseInt(sp.get('page') || '0', 10) || 0);
    let page = infinite ? 0 : rawPage;
    const targetSize = displayPref('shelfPageSize');

    const buildURL = (overrides = {}) => {
      const nextLib = overrides.libraryID !== undefined ? overrides.libraryID : libraryID;
      const base = nextLib ? `/libraries/${encodeURIComponent(nextLib)}` : '/libraries';
      const nextSp = new URLSearchParams(location.search);
      Object.entries(overrides).forEach(([k, v]) => {
        if (k === 'libraryID') return;
        if (Array.isArray(v)) {
          nextSp.delete(k);
          const seen = new Set();
          v.forEach((item) => {
            const trimmed = String(item == null ? '' : item).trim();
            if (!trimmed || seen.has(trimmed)) return;
            seen.add(trimmed);
            nextSp.append(k, trimmed);
          });
          return;
        }
        if (v === '' || v === null || v === undefined) nextSp.delete(k);
        else nextSp.set(k, String(v));
      });
      if (overrides.page === undefined) nextSp.delete('page');
      const qs = nextSp.toString();
      return qs ? `${base}?${qs}` : base;
    };

    document.title = _t('浏览书库 · MangaAlpha');
    if (!silent) {
      // Cards already in the DOM were rendered for one specific account. A sibling
      // tab can switch users, so reuse them only for that same user and fall back
      // to the skeleton otherwise — never hand another account's titles over.
      const oldList = document.getElementById('library-cards');
      const staleList = document.getElementById('library-updating');
      const cardsOwner = oldList?.getAttribute('data-user-id') ?? staleList?.getAttribute('data-user-id') ?? null;
      // Fail closed on an empty userId: an old `data-user-id=""` grid is not a
      // safe preview for any account.
      const currentCards = Boolean(shelfUserId) && cardsOwner === shelfUserId
        ? (oldList?.innerHTML || staleList?.innerHTML || '')
        : '';
      renderShell('libraries', currentCards
        ? `<p id="library-list-status" class="list-status" role="status">${esc(_t('正在更新列表…'))}</p><div id="library-updating" class="poster-grid poster-grid-stale" data-user-id="${esc(shelfUserId)}" inert>${currentCards}</div>`
        : `<p id="library-list-status" class="visually-hidden" role="status">${esc(_t('正在加载漫画列表…'))}</p><div id="library-skeleton" class="poster-grid" aria-hidden="true">${posterSkeletonHTML(12)}</div>`, q);
    }

    const gridColumns = () => pageGridColumns(document.getElementById('library-cards')
      || document.getElementById('library-skeleton') || document.getElementById('library-updating'));
    const size = silent && !resize && previousView?.size
      ? previousView.size : alignedGridPageSize(targetSize, gridColumns());

    // Abort the request when the route or the filters change, so a slow page
    // cannot land on a newer view (or trip the global 401 redirect) after the
    // user has already navigated away.
    const shelfAbort = typeof AbortController === 'function' ? new AbortController() : null;
    let onOuterSignalAbort = null;
    if (shelfAbort && signal) {
      if (signal.aborted) {
        shelfAbort.abort();
      } else if (typeof signal.addEventListener === 'function') {
        onOuterSignalAbort = () => {
          try { shelfAbort.abort(); } catch (_) {}
        };
        signal.addEventListener('abort', onOuterSignalAbort, { once: true });
      }
    }
    if (silent) state.shelfRefreshAbort = shelfAbort;
    else state.shelfAbort = shelfAbort;
    // Always build the opts object (even without AbortController) so every shelf
    // read carries the current user id. auth.go rejects a stale X-FK115-User-Id
    // with 409 USER_CONTEXT_MISMATCH after a cross-tab account switch instead of
    // letting another account's titles land in this DOM.
    const apiOpts = {};
    if (shelfAbort) apiOpts.signal = shelfAbort.signal;
    else if (signal) apiOpts.signal = signal;
    if (shelfUserId) apiOpts.headers = { 'X-FK115-User-Id': shelfUserId };

    try {
      const apiParams = new URLSearchParams();
      apiParams.set('sort', sort);
      if (libraryID) apiParams.set('library_id', libraryID);
      if (q) apiParams.set('search', q);
      if (readStatus) apiParams.set('read_status', readStatus);
      if (scrapeStatus) apiParams.set('scrape_status', scrapeStatus);
      if (oneshot !== '') apiParams.set('oneshot', oneshot);
      if (seriesStatus) apiParams.set('status', seriesStatus);
      if (nsfw) apiParams.set('nsfw', nsfw);
      includeGenres.forEach((v) => apiParams.append('genre_all', v));
      excludeGenres.forEach((v) => apiParams.append('exclude_genre', v));
      includeTags.forEach((v) => apiParams.append('tag_all', v));
      excludeTags.forEach((v) => apiParams.append('exclude_tag', v));
      if (publisher) apiParams.set('publisher', publisher);
      if (author) apiParams.set('author', author);

      const seriesPath = mergedWorks() ? '/admin/api/bookshelf/series' : '/api/v1/series';
      if (mergedWorks()) apiParams.set('merge_bangumi', '1');
      const queryKey = `${infinite ? 'infinite' : 'paged'}:${apiParams.toString()}`;
      const matchingView = (view) => Boolean(shelfUserId && view?.userId === shelfUserId && view.key === queryKey);
      const anchor = matchingView(shelfAnchor) && (infinite || shelfAnchor.page === rawPage) ? shelfAnchor : null;
      const resizeView = !infinite && resize && matchingView(previousView) ? previousView : null;
      if (resizeView) {
        page = Math.floor(resizeView.anchorOffset / size);
      } else if (!infinite && anchor && anchor.size !== size) {
        page = Math.floor((rawPage * anchor.size + anchor.index) / size);
      }
      const replacePage = page !== rawPage || (infinite && sp.has('page'));
      const readPage = (pageIndex) => {
        const params = new URLSearchParams(apiParams);
        params.set('page', String(pageIndex));
        params.set('size', String(size));
        return api(`${seriesPath}?${params.toString()}`, apiOpts);
      };
      const scopeKey = [
        shelfUserId,
        Boolean(state.auth && state.auth.showNsfw) ? '1' : '0',
        Number(state.auth && state.auth.authorizedLibrariesCount) || 0,
        Boolean(state.auth && state.auth.hasHiddenLibraries) ? '1' : '0',
        String(state.coverVer || 0),
      ].join('|');
      const canReuseLibs = Array.isArray(state.libraries) && state.libraries.length > 0 &&
        (silent || state.librariesScopeKey === scopeKey);
      const libsPromise = canReuseLibs
        ? Promise.resolve(state.libraries)
        : api('/api/v1/libraries', apiOpts);
      const [libs, res] = await Promise.all([libsPromise, readPage(page)]);
      if (!isStillCurrent()) return false;
      const items = [...((res && res.content) || [])];
      let totalElements = Number((res && res.totalElements) || 0);
      let totalPages = Number((res && res.totalPages) || 0);
      let loadedPages = 1;
      if (infinite) {
        // History replay is bounded. A silent refresh keeps the loaded range
        // and only replaces the grid after all of its pages have been fetched.
        const historyPages = anchor ? Math.min(5, Math.ceil(anchor.loadedPages * anchor.size / size)) : 1;
        const refreshView = silent && matchingView(previousView) ? previousView : null;
        const seen = new Set(items.map((item) => item.id));
        const wanted = refreshView ? Math.ceil(refreshView.loadedPages * refreshView.size / size) : historyPages;
        const targetPageCount = Math.min(totalPages, wanted);
        if (targetPageCount > 1) {
          const extraIndices = [];
          for (let p = 1; p < targetPageCount; p += 1) extraIndices.push(p);
          const extraResults = new Array(extraIndices.length);
          let cursor = 0;
          let firstSilentErr = null;
          const workerCount = Math.min(3, extraIndices.length);
          await Promise.all(Array.from({ length: workerCount }, async () => {
            while (cursor < extraIndices.length && isStillCurrent() && !firstSilentErr) {
              const slot = cursor++;
              const pageIdx = extraIndices[slot];
              try {
                extraResults[slot] = { ok: true, data: await readPage(pageIdx) };
              } catch (err) {
                extraResults[slot] = { ok: false, err };
                if (silent && !firstSilentErr) firstSilentErr = err;
                if (!silent) break;
              }
            }
          }));
          if (!isStillCurrent()) return false;
          if (silent && firstSilentErr) throw firstSilentErr;
          for (let slot = 0; slot < extraResults.length; slot += 1) {
            const entry = extraResults[slot];
            if (!entry || !entry.ok) break;
            const extra = entry.data;
            totalElements = Number(extra?.totalElements ?? totalElements);
            totalPages = Number(extra?.totalPages ?? totalPages);
            if (!extra?.content?.length) {
              totalPages = Math.min(totalPages, loadedPages);
              break;
            }
            loadedPages += 1;
            for (const item of extra.content) {
              if (seen.has(item.id)) continue;
              seen.add(item.id);
              items.push(item);
            }
          }
        }
      }

      const content = document.getElementById('page-content');
      if (!content) return false;
      if (replacePage && typeof history !== 'undefined' && typeof history.replaceState === 'function') {
        history.replaceState(history.state, '', buildURL({ page: page || null }));
        startSearch = location.search || '';
      }
      if (silent) {
        state.shelfObserver?.disconnect();
        state.shelfObserver = null;
        state.shelfAbort?.abort();
        state.shelfAbort = shelfAbort;
      }
      const samePageRefresh = silent && matchingView(previousView) && previousView.page === page && previousView.size === size;
      const anchorOffset = resizeView || samePageRefresh ? previousView.anchorOffset : page * size;
      renderedView = { userId: shelfUserId, key: queryKey, page, size, anchorOffset, loadedPages, pathname: startPathname, search: startSearch };
      state.shelfView = renderedView;
      state.libraries = libs || [];
      state.librariesScopeKey = scopeKey;
      const activeLib = state.libraries.find((l) => l.id === libraryID);
      const allAuthorizedHidden = state.libraries.length === 0 && Boolean(
        state.auth && (state.auth.hasHiddenLibraries || Number(state.auth.authorizedLibrariesCount || 0) > 0),
      );
      const chipsHTML = filterChipsHTML(sp);
      const advActiveCount = [
        readStatus,
        scrapeStatus,
        oneshot,
        seriesStatus,
        canViewNSFW ? nsfw : '',
        publisher,
        author,
      ].filter((v) => String(v || '').trim() !== '').length
        + includeGenres.length + excludeGenres.length
        + includeTags.length + excludeTags.length;
      const genreSummary = taxonomyTriggerSummary(includeGenres, excludeGenres);
      const tagSummary = taxonomyTriggerSummary(includeTags, excludeTags);
      const outOfRangePage = !infinite && items.length === 0 && totalElements > 0 && page > 0;
      const showPager = !infinite && items.length > 0 && totalPages > 1;
      const libraryTitle = activeLib ? activeLib.name : _t('浏览书库');
      const modeLabel = infinite
        ? _t('无限滚动')
        : (isRandomSort && infiniteEnabled ? _t('随机漫游 · 分页浏览') : _t('分页浏览'));
      const resizeAnchor = resize && infinite && matchingView(previousView) ? captureShelfAnchor(previousView) : null;
      const prevScrollX = silent ? window.scrollX : 0;
      const prevScrollY = silent ? window.scrollY : 0;
      const browseScopeLabel = chipsHTML
        ? (activeLib ? _t('当前书库筛选结果') : _t('全部书库筛选结果'))
        : (activeLib ? _t('当前书库内的全部作品') : _t('全部已启用书库'));
      const browseSubText = _t('{scope} · 每页 {size} 部 · {mode}', { scope: browseScopeLabel, size, mode: modeLabel });
      const shelfCountHTML = (count) => esc(_t('共 {n} 部作品', { n: '__N__' })).replace('__N__', `<strong>${count.toLocaleString()}</strong>`);
      const searchFallback = typeof normalizeSearchFallback === 'function' ? normalizeSearchFallback(res, q) : null;
      const searchFallbackHTML = typeof renderSearchFallbackBannerHTML === 'function' ? renderSearchFallbackBannerHTML(searchFallback) : '';
      const resultsHTML = `
        ${searchFallbackHTML}
        <div class="shelf-toolbar">
          <span class="browse-count" id="shelf-count">${shelfCountHTML(totalElements)}</span>
          ${showPager ? shelfPagerHTML(page, totalPages, true) : ''}
        </div>
        ${items.length > 0
          ? `<div class="poster-grid" id="library-cards" data-user-id="${esc(shelfUserId)}">${items.map((item) => seriesCardHTML(item, libraryID)).join('')}</div>
             ${infinite
               ? '<div class="shelf-status" id="shelf-load-status" role="status" aria-live="polite"></div><div class="shelf-sentinel" id="shelf-sentinel" aria-hidden="true"></div>'
               : (showPager ? shelfPagerHTML(page, totalPages) : '')}`
          : (allAuthorizedHidden && !outOfRangePage
              ? `<div class="card" style="text-align:center;padding:38px 20px">
                  <h2>${esc(_t('当前已隐藏全部已授权书库'))}</h2>
                  <p style="color:var(--text-secondary);max-width:540px;margin:8px auto 18px">
                    ${esc(_t('你在「账号设置」中已将全部已授权书库设为隐藏，因此书架暂不展示任何作品。可前往账号设置恢复显示。'))}
                  </p>
                  <div style="display:flex;gap:10px;justify-content:center;flex-wrap:wrap">
                    <a href="/account" data-nav class="btn btn-primary">${esc(_t('前往账号设置恢复显示'))}</a>
                    ${chipsHTML ? `<button type="button" class="btn" id="empty-reset">${esc(_t('清除筛选条件'))}</button>` : ''}
                  </div>
                </div>`
              : `<div class="empty-box shelf-empty-box">
                  <p>${outOfRangePage
                    ? esc(_t('当前页码超出范围，可返回第一页查看作品。'))
                    : chipsHTML
                      ? esc(_t('没有找到符合筛选条件的漫画作品，试试放宽筛选条件。'))
                      : (activeLib ? esc(_t('「{name}」暂无可展示的漫画作品。', { name: activeLib.name })) : esc(_t('当前书架暂无可展示的漫画作品。')))}</p>
                  ${outOfRangePage
                    ? `<button type="button" class="btn btn-sm btn-primary" id="empty-reset">${esc(_t('返回第一页'))}</button>`
                    : (chipsHTML ? `<button type="button" class="btn btn-sm" id="empty-reset">${esc(_t('清除筛选条件'))}</button>` : '')}
                </div>`)}`;
      const existingFilterForm = document.getElementById('filter-form');
      const existingResultsRegion = document.getElementById('shelf-results-region');
      const partialResizeUpdate = Boolean(resize && silent && existingFilterForm && existingResultsRegion);
      if (partialResizeUpdate) {
        const subEl = document.getElementById('shelf-browse-sub');
        if (subEl) subEl.textContent = browseSubText;
        existingResultsRegion.innerHTML = resultsHTML;
      } else {
        closeActiveShelfPopover(false);
        if (typeof closeActionMenu === 'function') closeActionMenu(false);
        const advToggleLabel = (open) => (advActiveCount > 0
          ? `${_t('高级筛选 ({n})', { n: advActiveCount })} ${open ? '▴' : '▾'}`
          : `${_t('高级筛选')} ${open ? '▴' : '▾'}`);
        content.innerHTML = `
          <div class="browse-head">
            <div class="browse-heading">
              <div class="browse-title-row">
                <h1 class="browse-title">${esc(libraryTitle)}</h1>
              </div>
              <p class="browse-sub" id="shelf-browse-sub">${esc(browseSubText)}</p>
            </div>
            <div class="lib-strip" role="navigation" aria-label="${esc(_t('书库切换'))}">
              <a href="${esc(buildURL({ libraryID: '' }))}" data-nav class="lib-pill ${!libraryID ? 'active' : ''}">${esc(_t('全部书库'))}</a>
              ${state.libraries.map((l) => `
                <a href="${esc(buildURL({ libraryID: l.id }))}" data-nav class="lib-pill ${libraryID === l.id ? 'active' : ''}" data-shelf-lib-id="${esc(l.id)}">
                  <span>${esc(l.name)}</span>
                  <span class="badge">${esc(providerLabel(l.providerType, l.webdavAccountName))}</span>
                </a>
              `).join('')}
            </div>
          </div>

          <form class="filter-panel" id="filter-form" role="search">
            <div class="filter-search-row">
              <label class="filter-search-box">
                <span class="filter-search-icon" aria-hidden="true">
                  <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><circle cx="11" cy="11" r="8"/><path d="m21 21-4.3-4.3"/></svg>
                </span>
                <input type="search" id="f-q" class="filter-search-input" aria-label="${esc(_t('搜索书名、原文件夹名、别名或作者'))}" placeholder="${esc(_t('搜索书名、原文件夹名、别名或作者…'))}" value="${esc(q)}" autocomplete="off">
              </label>
              <label class="filter-field filter-field-sort">
                <span class="visually-hidden">${esc(_t('排序'))}</span>
                <select id="f-sort" aria-label="${esc(_t('排序方式'))}">
                  <option value="lastModifiedDate,desc" ${sort === 'lastModifiedDate,desc' ? 'selected' : ''}>${esc(_t('最近更新'))}</option>
                  <option value="createdDate,desc" ${sort === 'createdDate,desc' ? 'selected' : ''}>${esc(_t('最新入库'))}</option>
                  <option value="metadata.titleSort,asc" ${sort === 'metadata.titleSort,asc' ? 'selected' : ''}>${esc(_t('标题 A-Z'))}</option>
                  <option value="metadata.titleSort,desc" ${sort === 'metadata.titleSort,desc' ? 'selected' : ''}>${esc(_t('标题 Z-A'))}</option>
                  <option value="bgmRank,asc" ${sort === 'bgmRank,asc' ? 'selected' : ''}>${esc(_t('Bangumi 排名'))}</option>
                  <option value="bgmScore,desc" ${sort === 'bgmScore,desc' ? 'selected' : ''}>${esc(_t('Bangumi 评分'))}</option>
                  <option value="random" ${isRandomSort ? 'selected' : ''}>${esc(_t('随机漫游'))}</option>
                </select>
              </label>
              <label class="filter-field filter-field-size">
                <span class="visually-hidden">${esc(_t('卡片大小'))}</span>
                <select id="f-card-size" aria-label="${esc(_t('封面卡片大小'))}" data-card-size-select title="${esc(_t('封面卡片大小（仅当前浏览器）'))}">
                  <option value="compact" ${currentCardSize === 'compact' ? 'selected' : ''}>${esc(_t('紧凑卡片'))}</option>
                  <option value="standard" ${currentCardSize === 'standard' ? 'selected' : ''}>${esc(_t('标准卡片'))}</option>
                  <option value="large" ${currentCardSize === 'large' ? 'selected' : ''}>${esc(_t('宽松卡片'))}</option>
                </select>
              </label>
              <button type="button" class="btn filter-adv-toggle${advActiveCount > 0 ? ' filter-adv-active' : ''}" id="f-adv-toggle" aria-expanded="${shouldOpenAdv ? 'true' : 'false'}" aria-controls="filter-advanced-panel">${esc(advToggleLabel(shouldOpenAdv))}</button>
              <div class="filter-actions">
                <button type="submit" class="btn btn-primary" id="f-apply">${esc(_t('筛选'))}</button>
                <button type="button" class="btn" id="f-reset">${esc(_t('重置'))}</button>
              </div>
              <label class="pref-toggle pref-toggle-inline filter-merge-toggle" for="f-merge-bgm" ${'title="仅网页书架生效，第三方客户端仍独立展示，不改卷列表与阅读进度"'.replace('仅网页书架生效，第三方客户端仍独立展示，不改卷列表与阅读进度', () => esc(_t('仅网页书架生效，第三方客户端仍独立展示，不改卷列表与阅读进度')))}>
                <span class="pref-toggle-text">
                  <strong class="filter-merge-label-full">${esc(_t('合并相同 Bangumi ID'))}</strong>
                  <strong class="filter-merge-label-short" aria-hidden="true">${esc(_t('合并同条目'))}</strong>
                </span>
                <span class="switch">
                  <input type="checkbox" id="f-merge-bgm" aria-label="${esc(_t('合并相同 Bangumi ID'))}" ${mergedWorks() ? 'checked' : ''}>
                  <span class="switch-track" aria-hidden="true"></span>
                </span>
              </label>
            </div>
            <div class="filter-advanced" id="filter-advanced-panel"${shouldOpenAdv ? '' : ' hidden'}>
              <div class="filter-grid">
                <label class="filter-field">
                  <span class="filter-label">${esc(_t('阅读'))}</span>
                  <select id="f-read">
                    <option value="">${esc(_t('全部'))}</option>
                    <option value="UNREAD" ${readStatus === 'UNREAD' ? 'selected' : ''}>${esc(_t('未读'))}</option>
                    <option value="IN_PROGRESS" ${readStatus === 'IN_PROGRESS' ? 'selected' : ''}>${esc(_t('阅读中'))}</option>
                    <option value="READ" ${readStatus === 'READ' ? 'selected' : ''}>${esc(_t('已读完'))}</option>
                  </select>
                </label>
                <label class="filter-field">
                  <span class="filter-label">${esc(_t('匹配'))}</span>
                  <select id="f-scrape">
                    <option value="">${esc(_t('全部'))}</option>
                    ${`<option value="matched" ${scrapeStatus === 'matched' ? 'selected' : ''}>已匹配</option>`.replace('>已匹配<', () => `>${esc(_t('已匹配'))}<`)}
                    <option value="manual" ${scrapeStatus === 'manual' ? 'selected' : ''}>${esc(_t('手动指定'))}</option>
                    ${`<option value="ambiguous" ${scrapeStatus === 'ambiguous' ? 'selected' : ''}>同名待确认</option>`.replace('>同名待确认<', () => `>${esc(_t('同名待确认'))}<`)}
                    ${`<option value="unmatched" ${scrapeStatus === 'unmatched' ? 'selected' : ''}>未匹配</option>`.replace('>未匹配<', () => `>${esc(_t('未匹配'))}<`)}
                    <option value="none" ${(scrapeStatus === 'none' || scrapeStatus === 'pending') ? 'selected' : ''}>${esc(_t('尚未刮削'))}</option>
                  </select>
                </label>
                <label class="filter-field">
                  <span class="filter-label">${esc(_t('形态'))}</span>
                  <select id="f-oneshot">
                    <option value="">${esc(_t('全部'))}</option>
                    <option value="false" ${oneshot === 'false' ? 'selected' : ''}>${esc(_t('多卷系列'))}</option>
                    <option value="true" ${oneshot === 'true' ? 'selected' : ''}>${esc(_t('单本 One-Shot'))}</option>
                  </select>
                </label>
                <label class="filter-field">
                  <span class="filter-label">${esc(_t('连载'))}</span>
                  <select id="f-status">
                    <option value="">${esc(_t('全部'))}</option>
                    <option value="ONGOING" ${seriesStatus === 'ONGOING' ? 'selected' : ''}>${esc(_t('连载中'))}</option>
                    <option value="ENDED" ${seriesStatus === 'ENDED' ? 'selected' : ''}>${esc(_t('已完结'))}</option>
                    <option value="HIATUS" ${seriesStatus === 'HIATUS' ? 'selected' : ''}>${esc(_t('休刊'))}</option>
                    <option value="ABANDONED" ${seriesStatus === 'ABANDONED' ? 'selected' : ''}>${esc(_t('中止'))}</option>
                  </select>
                </label>
                ${canViewNSFW ? `<label class="filter-field">
                  <span class="filter-label">${esc(_t('分级'))}</span>
                  <select id="f-nsfw" aria-label="${esc(_t('分级筛选'))}">
                    <option value="" ${!nsfw ? 'selected' : ''}>${esc(_t('全部'))}</option>
                    <option value="exclude" ${nsfw === 'exclude' ? 'selected' : ''}>${esc(_t('排除 NSFW'))}</option>
                    <option value="only" ${nsfw === 'only' ? 'selected' : ''}>${esc(_t('仅看 NSFW'))}</option>
                  </select>
                </label>` : ''}
                <div class="filter-field">
                  <span class="filter-label" id="f-genre-label">${esc(_t('类型'))}</span>
                  <button type="button" id="f-genre" class="tax-picker-trigger${genreSummary.hasSelection ? ' tax-picker-trigger-active' : ''}${genreSummary.hasExclude ? ' tax-picker-trigger-has-exclude' : ''}" aria-labelledby="f-genre-label f-genre" aria-haspopup="dialog" aria-expanded="false" title="${esc(genreSummary.title)}">
                    <span class="tax-picker-trigger-text">${esc(genreSummary.text)}</span>
                    <span class="tax-picker-caret" aria-hidden="true">▾</span>
                  </button>
                </div>
                <div class="filter-field">
                  <span class="filter-label" id="f-tag-label">${esc(_t('标签'))}</span>
                  <button type="button" id="f-tag" class="tax-picker-trigger${tagSummary.hasSelection ? ' tax-picker-trigger-active' : ''}${tagSummary.hasExclude ? ' tax-picker-trigger-has-exclude' : ''}" aria-labelledby="f-tag-label f-tag" aria-haspopup="dialog" aria-expanded="false" title="${esc(tagSummary.title)}">
                    <span class="tax-picker-trigger-text">${esc(tagSummary.text)}</span>
                    <span class="tax-picker-caret" aria-hidden="true">▾</span>
                  </button>
                </div>
                <label class="filter-field">
                  <span class="filter-label">${esc(_t('出版社'))}</span>
                  <select id="f-pub" disabled>
                    <option value="">${esc(_t('全部'))}</option>
                    ${publisher ? `<option value="${esc(publisher)}" selected>${esc(publisher)}</option>` : ''}
                  </select>
                </label>
                <label class="filter-field">
                  <span class="filter-label">${esc(_t('作者'))}</span>
                  <input type="text" id="f-author" class="filter-author-input" placeholder="${esc(_t('全部作者'))}" value="${esc(author)}" autocomplete="off">
                </label>
              </div>
            </div>
            ${chipsHTML ? `<div class="filter-foot"><div class="filter-chips" id="f-active">${chipsHTML}</div></div>` : '<div class="filter-chips" id="f-active"></div>'}
          </form>

          <div id="shelf-results-region">${resultsHTML}</div>
        `;

        const filterForm = document.getElementById('filter-form');
        const readToolbarUserId = () => (typeof currentUserId === 'function'
          ? currentUserId()
          : ((state.auth && state.auth.userId) || ''));
        // Filter toolbar (#f-genre/#f-tag/#f-pub) and library pill context menu survive
        // partialResizeUpdate (card size change / viewport resize), so their liveness check
        // must stay route-scoped rather than pinning a single renderedView instance.
        const isToolbarCurrent = () => {
          if (seq !== (typeof state === 'object' && state ? state.routeSeq : 0) || readToolbarUserId() !== shelfUserId) return false;
          if ((location.pathname || '') !== startPathname) return false;
          const expectedSearch = (state.shelfView && state.shelfView.pathname === startPathname && state.shelfView.key === queryKey)
            ? (state.shelfView.search || '')
            : startSearch;
          if ((location.search || '') !== expectedSearch) return false;
          if (filterForm && document.getElementById('filter-form') !== filterForm) return false;
          return true;
        };
        const buildToolbarApiOpts = () => {
          const opts = {};
          const activeSignal = state.shelfAbort ? state.shelfAbort.signal : signal;
          if (activeSignal) opts.signal = activeSignal;
          if (shelfUserId) opts.headers = { 'X-FK115-User-Id': shelfUserId };
          return opts;
        };

        const applyFilters = (extraOverrides = {}) => {
          const nsfwEl = document.getElementById('f-nsfw');
          const nextOverrides = {
            q: document.getElementById('f-q').value.trim(),
            sort: document.getElementById('f-sort').value,
            read_status: document.getElementById('f-read').value,
            scrape_status: document.getElementById('f-scrape').value,
            oneshot: document.getElementById('f-oneshot').value,
            status: document.getElementById('f-status').value,
            publisher: document.getElementById('f-pub').value,
            author: document.getElementById('f-author').value.trim(),
            ...(canViewNSFW && nsfwEl ? { nsfw: nsfwEl.value } : {}),
            ...extraOverrides,
          };
          navigate(buildURL(nextOverrides));
        };
        const taxCache = (state.taxonomies && typeof state.taxonomies === 'object')
          ? state.taxonomies
          : (state.taxonomies = { loaded: false, key: '', genres: [], tags: [], publishers: [], bookshelfTags: {}, bookshelfGenres: {} });
        if (taxCache.key !== scopeKey) {
          taxCache.loaded = false;
          taxCache.publishers = [];
          taxCache.bookshelfTags = {};
          taxCache.bookshelfGenres = {};
        }
        if (!taxCache.bookshelfTags || typeof taxCache.bookshelfTags !== 'object') taxCache.bookshelfTags = {};
        if (!taxCache.bookshelfGenres || typeof taxCache.bookshelfGenres !== 'object') taxCache.bookshelfGenres = {};
        const hasCachedPublishers = () => Boolean(
          taxCache.loaded &&
          taxCache.key === scopeKey &&
          Array.isArray(taxCache.publishers)
        );
        const populateTaxonomySelect = (id, values, selected, failed = false) => {
          const select = document.getElementById(id);
          if (!select) return;
          const choices = (Array.isArray(values) ? values : []).slice(0, 150);
          if (selected && !choices.includes(selected)) choices.unshift(selected);
          select.innerHTML = `<option value="">${esc(failed ? _t('加载失败') : _t('全部'))}</option>` +
            choices.map((v) => `<option value="${esc(v)}" ${v === selected ? 'selected' : ''}>${esc(v)}</option>`).join('');
          select.disabled = Boolean(failed && !selected);
        };
        let publishersLoadedInView = false;
        let publishersFetchInFlight = false;
        const loadPublishers = async () => {
          if (publishersLoadedInView || publishersFetchInFlight) return;
          if (prevSelectSnapshots?.has('f-pub')) {
            publishersLoadedInView = true;
            return;
          }
          if (hasCachedPublishers()) {
            publishersLoadedInView = true;
            populateTaxonomySelect('f-pub', taxCache.publishers, publisher, false);
            return;
          }
          publishersFetchInFlight = true;
          let values;
          let failed = false;
          try {
            values = await api('/api/v1/publishers', buildToolbarApiOpts());
          } catch (_) {
            failed = true;
          }
          publishersFetchInFlight = false;
          if (!isToolbarCurrent()) return;
          const list = Array.isArray(values) ? values : [];
          populateTaxonomySelect('f-pub', list, publisher, failed);
          if (!failed) {
            taxCache.loaded = true;
            taxCache.key = scopeKey;
            taxCache.publishers = list;
            publishersLoadedInView = true;
          }
        };
        const fetchBookshelfTaxonomy = async (kind, searchTerm = '') => {
          const isTags = kind === 'tags';
          const bucket = isTags ? taxCache.bookshelfTags : taxCache.bookshelfGenres;
          const subKey = `${libraryID || ''}|${canViewNSFW ? nsfw : ''}`;
          const trimmed = String(searchTerm || '').trim();
          if (!trimmed && taxCache.key === scopeKey && bucket[subKey]) {
            return bucket[subKey];
          }
          const params = new URLSearchParams();
          if (libraryID) params.set('library_id', libraryID);
          if (canViewNSFW && (nsfw === 'exclude' || nsfw === 'only')) params.set('nsfw', nsfw);
          if (trimmed) params.set('q', trimmed);
          const qs = params.toString();
          const url = `/admin/api/bookshelf/${isTags ? 'tags' : 'genres'}${qs ? `?${qs}` : ''}`;
          const data = await api(url, buildToolbarApiOpts());
          const normalized = {
            items: Array.isArray(data && data.items) ? data.items : [],
            totalUnique: Number((data && data.totalUnique) || 0),
            truncated: Boolean(data && data.truncated),
          };
          if (!trimmed && isToolbarCurrent()) {
            taxCache.key = scopeKey;
            bucket[subKey] = normalized;
          }
          return normalized;
        };

        if (filterForm) filterForm.onsubmit = (e) => { e.preventDefault(); applyFilters(); };
        const advToggle = document.getElementById('f-adv-toggle');
        const advPanel = document.getElementById('filter-advanced-panel');
        if (advToggle && advPanel) {
          if (shouldOpenAdv) {
            advPanel.hidden = false;
            advToggle.setAttribute('aria-expanded', 'true');
            advToggle.textContent = advToggleLabel(true);
          }
          advToggle.onclick = () => {
            const nextOpen = Boolean(advPanel.hidden);
            advPanel.hidden = !nextOpen;
            advToggle.setAttribute('aria-expanded', nextOpen ? 'true' : 'false');
            advToggle.textContent = advToggleLabel(nextOpen);
            if (nextOpen) void loadPublishers();
          };
        }
        if (prevSelectSnapshots) {
          prevSelectSnapshots.forEach((snap, id) => {
            const select = document.getElementById(id);
            if (!select) return;
            select.innerHTML = snap.html;
            select.value = snap.value;
            select.disabled = false;
          });
        }
        ['f-sort', 'f-read', 'f-scrape', 'f-oneshot', 'f-status', 'f-nsfw', 'f-pub'].forEach((id) => {
          const select = document.getElementById(id);
          if (select) select.onchange = () => applyFilters();
        });
        const genreTrigger = document.getElementById('f-genre');
        if (genreTrigger) {
          createTaxonomyFilterPicker({
            kind: 'genres',
            label: _t('类型'),
            trigger: genreTrigger,
            include: includeGenres,
            exclude: excludeGenres,
            fetchStats: (term) => fetchBookshelfTaxonomy('genres', term),
            isStillCurrent: isToolbarCurrent,
            onChange: ({ include, exclude }) => {
              applyFilters({ genre_all: include, exclude_genre: exclude, genre: '' });
            },
          });
        }
        const tagTrigger = document.getElementById('f-tag');
        if (tagTrigger) {
          createTaxonomyFilterPicker({
            kind: 'tags',
            label: _t('标签'),
            trigger: tagTrigger,
            include: includeTags,
            exclude: excludeTags,
            fetchStats: (term) => fetchBookshelfTaxonomy('tags', term),
            isStillCurrent: isToolbarCurrent,
            onChange: ({ include, exclude }) => {
              applyFilters({ tag_all: include, exclude_tag: exclude, tag: '' });
            },
          });
        }
        const libStripEl = content.querySelector ? content.querySelector('.lib-strip') : null;
        if (libStripEl && typeof isAdminUser === 'function' && isAdminUser()) {
          bindShelfLibraryContextMenu({
            stripEl: libStripEl,
            activeLibraryID: libraryID,
            libraries: state.libraries,
            isStillCurrent: isToolbarCurrent,
            onMutated: (info) => {
              state.libraries = [];
              if (state.taxonomies) state.taxonomies.loaded = false;
              if (info && info.hiddenLibraryId && info.hiddenLibraryId === libraryID) {
                navigate('/libraries');
                return;
              }
              if (isToolbarCurrent()) {
                void renderLibraries(libraryID, { silent: true });
              }
            },
          });
        }
        const cardSizeSelect = document.getElementById('f-card-size');
        if (cardSizeSelect) {
          cardSizeSelect.onchange = (e) => {
            const nextSize = e.target.value;
            if (typeof setCardSize === 'function') {
              setCardSize(nextSize);
            } else {
              try { localStorage.setItem('fk115_card_size', nextSize); } catch (_) {}
              const root = typeof document !== 'undefined' ? document.documentElement : null;
              if (root && root.dataset) {
                if (nextSize === 'standard') delete root.dataset.cardSize;
                else root.dataset.cardSize = nextSize;
              }
            }
            if (seq === (typeof state === 'object' && state ? state.routeSeq : 0) && state.shelfView) {
              const nextAligned = alignedGridPageSize(displayPref('shelfPageSize'), gridColumns());
              if (nextAligned !== state.shelfView.size) {
                void renderLibraries(libraryID, { silent: true, resize: true });
              }
            }
          };
        }
        const mergeToggle = document.getElementById('f-merge-bgm');
        if (mergeToggle) {
          mergeToggle.onchange = (e) => {
            localStorage.setItem('fk115_merge_bangumi', e.target.checked ? '1' : '0');
            navigate(buildURL({}), true);
          };
        }
        if (hasCachedPublishers() || shouldOpenAdv || Boolean(publisher)) {
          void loadPublishers();
        }
        content.querySelectorAll('[data-filter-clear]').forEach((button) => {
          button.onclick = () => {
            const key = button.getAttribute('data-filter-clear');
            const val = button.getAttribute('data-filter-value');
            if (key === 'genre_all' || key === 'genre') {
              const next = val !== null ? includeGenres.filter((x) => x !== val) : [];
              navigate(buildURL({ genre_all: next, genre: '' }));
              return;
            }
            if (key === 'exclude_genre') {
              const next = val !== null ? excludeGenres.filter((x) => x !== val) : [];
              navigate(buildURL({ exclude_genre: next }));
              return;
            }
            if (key === 'tag_all' || key === 'tag') {
              const next = val !== null ? includeTags.filter((x) => x !== val) : [];
              navigate(buildURL({ tag_all: next, tag: '' }));
              return;
            }
            if (key === 'exclude_tag') {
              const next = val !== null ? excludeTags.filter((x) => x !== val) : [];
              navigate(buildURL({ exclude_tag: next }));
              return;
            }
            navigate(buildURL({ [key]: '' }));
          };
        });
        const clearAll = document.getElementById('f-clear-all');
        if (clearAll) {
          clearAll.onclick = () => navigate(libraryID ? `/libraries/${encodeURIComponent(libraryID)}` : '/libraries');
        }
        const resetBtn = document.getElementById('f-reset');
        if (resetBtn) {
          resetBtn.onclick = () => navigate(libraryID ? `/libraries/${encodeURIComponent(libraryID)}` : '/libraries');
        }
      }
      const searchFallbackDismiss = document.getElementById('shelf-search-fallback-dismiss');
      if (searchFallbackDismiss) {
        searchFallbackDismiss.onclick = () => {
          const banner = document.getElementById('shelf-search-fallback-banner');
          if (banner) {
            banner.hidden = true;
            if (typeof banner.remove === 'function') banner.remove();
          }
        };
      }
      const emptyReset = document.getElementById('empty-reset');
      if (emptyReset) {
        emptyReset.onclick = () => navigate(outOfRangePage ? buildURL({}) : (libraryID ? `/libraries/${encodeURIComponent(libraryID)}` : '/libraries'));
      }
      if (showPager) {
        for (const suffix of ['', '-top']) {
          document.getElementById(`pg-prev${suffix}`).onclick = () => navigate(buildURL({ page: page - 1 }));
          document.getElementById(`pg-next${suffix}`).onclick = () => navigate(buildURL({ page: page + 1 }));
          const form = document.getElementById(`pg-jump${suffix}`);
          const input = document.getElementById(`pg-input${suffix}`);
          input.oninput = () => input.setCustomValidity('');
          form.onsubmit = (event) => {
            event.preventDefault();
            const target = shelfJumpPage(input.value, totalPages);
            if (target === null) {
              input.setCustomValidity(_t('请输入正整数页码。'));
              input.reportValidity();
              return;
            }
            navigate(buildURL({ page: target }));
          };
        }
      }

      if (anchor) {
        restoreShelfAnchor({ ...anchor, index: infinite ? anchor.index : rawPage * anchor.size + anchor.index - page * size });
      } else if (resizeAnchor) {
        restoreShelfAnchor(resizeAnchor);
      } else if (scrollTop) {
        window.scrollTo({ top: 0, behavior: 'auto' });
      } else if (silent && typeof window !== 'undefined' && typeof window.scrollTo === 'function') {
        window.scrollTo(prevScrollX, prevScrollY);
      }

      // Infinite scroll mode: keep the address bar on the first page and append
      // subsequent pages as the sentinel below the grid becomes visible. The
      // route sequence guards against filters/navigation changing mid-request.
      if (infinite && items.length > 0) {
        const seenIDs = new Set(items.map((item) => item && item.id).filter(Boolean));
        let loadedCount = items.length;
        let currentTotal = totalElements;
        let nextPage = loadedPages;
        let loading = false;
        // Set while the error banner is showing so a stray intersection cannot
        // silently re-fire the failing request behind the "重试" button.
        let paused = false;
        let done = totalElements === 0 || nextPage >= totalPages;
        const useObserver = typeof IntersectionObserver === 'function';
        const status = document.getElementById('shelf-load-status');
        const countChip = document.getElementById('shelf-count');
        const grid = document.getElementById('library-cards');
        const sentinel = document.getElementById('shelf-sentinel');
        let observer = null;
        const restoredScrollY = window.scrollY;
        let waitingForScroll = Boolean(anchor);

        const updateCountChip = () => {
          if (countChip) {
            countChip.innerHTML = shelfCountHTML(currentTotal);
          }
        };

        const sentinelNearViewport = () => {
          if (!sentinel || !sentinel.isConnected || typeof sentinel.getBoundingClientRect !== 'function') return false;
          const viewH = window.innerHeight || document.documentElement?.clientHeight || 0;
          return sentinel.getBoundingClientRect().top <= viewH + 800;
        };

        const stopObserver = () => {
          if (!observer) return;
          // Only clear the shared reference if it is still ours: a delayed
          // callback from an old route must not blank the new route's observer.
          if (state.shelfObserver === observer) state.shelfObserver = null;
          try { observer.disconnect(); } catch (_) {}
          observer = null;
        };

        const pauseObserver = () => {
          paused = true;
          if (observer && sentinel && typeof observer.unobserve === 'function') {
            try { observer.unobserve(sentinel); } catch (_) {}
          }
        };

        const resumeObserver = () => {
          paused = false;
          if (!observer || done) return;
          if (sentinel && typeof observer.observe === 'function') {
            try { observer.observe(sentinel); } catch (_) {}
          }
        };

        const showLoaded = () => {
          if (!status) return;
          const topBtn = nextPage > 1
            ? `<button type="button" class="btn btn-sm shelf-top-btn" id="shelf-back-top">${esc(_t('↑ 回到顶部'))}</button>`
            : '';
          if (done) {
            const doneText = esc(_t('已加载全部 {n} 部作品', { n: '__N__' })).replace('__N__', `<strong>${loadedCount.toLocaleString()}</strong>`);
            status.innerHTML = `<span class="shelf-status-pill">${doneText}</span>${topBtn}`;
          } else if (useObserver) {
            const obsText = esc(_t('已加载 {loaded} / {total} 部作品 · 继续下滑自动加载', { loaded: '__L__', total: currentTotal.toLocaleString() })).replace('__L__', `<strong>${loadedCount.toLocaleString()}</strong>`);
            status.innerHTML = `<span class="shelf-status-pill">${obsText}</span>${topBtn}`;
          } else {
            const manText = esc(_t('已加载 {loaded} / {total} 部作品', { loaded: '__L__', total: currentTotal.toLocaleString() })).replace('__L__', `<strong>${loadedCount.toLocaleString()}</strong>`);
            status.innerHTML = `<span class="shelf-status-pill">${manText}</span><button type="button" class="btn btn-sm" id="shelf-load-more">${esc(_t('加载更多'))}</button>${topBtn}`;
            const moreBtn = document.getElementById('shelf-load-more');
            if (moreBtn) moreBtn.onclick = loadMore;
          }
          const backTop = document.getElementById('shelf-back-top');
          if (backTop) {
            backTop.onclick = () => {
              const reduce = window.matchMedia && window.matchMedia('(prefers-reduced-motion: reduce)').matches;
              window.scrollTo({ top: 0, behavior: reduce ? 'auto' : 'smooth' });
            };
          }
        };

        const loadMore = async () => {
          if (loading || done) return;
          loading = true;
          paused = false;
          let shouldContinue = false;
          if (status) {
            status.innerHTML = `<span class="shelf-status-pill shelf-status-loading"><span class="spinner spinner-sm" aria-hidden="true"></span> ${esc(_t('正在加载更多…'))}</span>`;
          }
          try {
            const more = await readPage(nextPage);
            if (!isStillCurrent()) return;
            const moreItems = (more && more.content) || [];
            if (more && typeof more.totalElements === 'number' && Number.isFinite(more.totalElements)) {
              currentTotal = more.totalElements;
              updateCountChip();
            }
            const freshItems = moreItems.filter((item) => {
              if (!item || !item.id) return true;
              if (seenIDs.has(item.id)) return false;
              seenIDs.add(item.id);
              return true;
            });
            if (grid && freshItems.length > 0) {
              grid.insertAdjacentHTML('beforeend', freshItems.map((item) => seriesCardHTML(item, libraryID)).join(''));
              loadedCount += freshItems.length;
            }
            const morePages = more && typeof more.totalPages === 'number' ? more.totalPages : totalPages;
            nextPage += 1;
            if (moreItems.length > 0) renderedView.loadedPages = nextPage;
            done = moreItems.length === 0 || nextPage >= morePages;
            if (done) stopObserver();
            showLoaded();
            shouldContinue = !done && moreItems.length > 0 && useObserver;
          } catch (err) {
            if (!isStillCurrent() || (typeof isAbortError === 'function' && isAbortError(err))) return;
            if (status) {
              status.innerHTML = `<span class="shelf-status-error">${esc(_t('加载失败：{msg}', { msg: err.message }))}</span><button type="button" class="btn btn-sm">${esc(_t('重试'))}</button>`;
              const retry = status.querySelector('button');
              if (retry) {
                retry.onclick = () => {
                  status.innerHTML = '';
                  resumeObserver();
                  loadMore();
                };
              }
            }
            pauseObserver();
          } finally {
            loading = false;
          }
          if (shouldContinue && isStillCurrent()) {
            const scheduleNext = typeof window.requestAnimationFrame === 'function'
              ? window.requestAnimationFrame.bind(window)
              : (cb) => setTimeout(cb, 0);
            scheduleNext(() => {
              if (isStillCurrent() && !loading && !done && !paused && sentinelNearViewport()) {
                loadMore();
              }
            });
          }
        };
        showLoaded();
        if (!done && sentinel && useObserver) {
          observer = new IntersectionObserver((entries) => {
            if (!isStillCurrent()) {
              stopObserver();
              return;
            }
            // The restored viewport can already intersect the sentinel. Wait
            // for scrolling before resuming normal automatic appends.
            if (paused || waitingForScroll) return;
            if (entries.some((entry) => entry.isIntersecting)) loadMore();
          }, { rootMargin: '800px 0px' });
          observer.observe(sentinel);
          state.shelfObserver = observer;
          if (anchor) {
            const resumeAppends = (event) => {
              if (window.scrollY === restoredScrollY && !(event?.deltaY > 0) && event?.type !== 'touchmove') return;
              waitingForScroll = false;
              window.removeEventListener('scroll', resumeAppends);
              window.removeEventListener('wheel', resumeAppends);
              window.removeEventListener('touchmove', resumeAppends);
              if (isStillCurrent() && !paused && sentinelNearViewport()) loadMore();
            };
            const scrollOptions = { passive: true, signal: shelfAbort?.signal };
            window.addEventListener('scroll', resumeAppends, scrollOptions);
            window.addEventListener('wheel', resumeAppends, scrollOptions);
            window.addEventListener('touchmove', resumeAppends, scrollOptions);
          }
        }
      }
      state.shelfResizeCleanup?.();
      if (typeof window.addEventListener === 'function') {
        let timer;
        const onResize = () => {
          clearTimeout(timer);
          timer = setTimeout(() => {
            if (isStillCurrent() && alignedGridPageSize(targetSize, gridColumns()) !== size) {
              void renderLibraries(libraryID, { silent: true, resize: true });
            }
          }, 200);
        };
        const routeSig = typeof getRouteSignal === 'function' ? getRouteSignal() : undefined;
        window.addEventListener('resize', onResize, routeSig ? { signal: routeSig } : undefined);
        state.shelfResizeCleanup = () => {
          clearTimeout(timer);
          window.removeEventListener('resize', onResize);
        };
        if (alignedGridPageSize(targetSize, gridColumns()) !== size) onResize();
      }
      return true;
    } catch (err) {
      if (!isStillCurrent()) return false;
      if (throwOnError && signal && signal.aborted) throw err;
      if (typeof isAbortError === 'function' && isAbortError(err)) return false;
      if (throwOnError || (throwOnAccessError && typeof isAccessRevokedError === 'function' && isAccessRevokedError(err))) throw err;
      if (silent) return false;
      const skeleton = document.getElementById('library-skeleton');
      if (skeleton) skeleton.remove();
      const status = document.getElementById('library-list-status');
      if (status) {
        const isInitial = !document.getElementById('library-updating');
        status.className = isInitial ? 'empty-box shelf-empty-box' : 'list-status list-status-error';
        status.innerHTML = `<p>${esc(_t('列表加载失败：{msg}', { msg: err.message }))}</p><button type="button" class="btn btn-sm btn-primary">${esc(_t('重试'))}</button>`;
        status.querySelector('button').onclick = () => renderLibraries(libraryID, { scrollTop, shelfAnchor });
      }
      if (scrollTop) window.scrollTo({ top: 0, behavior: 'auto' });
      return false;
    } finally {
      if (onOuterSignalAbort && signal && typeof signal.removeEventListener === 'function') {
        signal.removeEventListener('abort', onOuterSignalAbort);
      }
      if (silent && state.shelfRefreshAbort === shelfAbort) state.shelfRefreshAbort = null;
    }
  }

  function shelfPagerHTML(page, totalPages, top = false) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const suffix = top ? '-top' : '';
    const btn = top ? 'btn btn-sm' : 'btn';
    return `
      <nav class="${top ? 'shelf-pager-top' : 'pagination'}" aria-label="${esc(top ? _t('顶部分页') : _t('底部分页'))}">
        <button type="button" class="${btn}" id="pg-prev${suffix}" aria-label="${esc(_t('上一页'))}" ${page <= 0 ? 'disabled' : ''}>← <span class="shelf-pager-label">${esc(_t('上一页'))}</span></button>
        <form class="shelf-page-jump" id="pg-jump${suffix}">
          ${top ? '' : `<label class="pagination-info" for="pg-input">${esc(_t('第'))}</label>`}
          <input type="text" inputmode="numeric" id="pg-input${suffix}" aria-label="${esc(_t('页码'))}" value="${page + 1}">
          <span class="pagination-info">${esc(top ? _t('/ 共 {total} 页', { total: totalPages }) : _t('/ {total} 页', { total: totalPages }))}</span>
          <button type="submit" class="${btn}">${esc(_t('跳转'))}</button>
        </form>
        ${top ? `<span class="pagination-info shelf-pager-position" aria-label="${esc(_t('第 {page} 页，共 {total} 页', { page: page + 1, total: totalPages }))}">${page + 1} / ${totalPages}</span>` : ''}
        <button type="button" class="${btn}" id="pg-next${suffix}" aria-label="${esc(_t('下一页'))}" ${page + 1 >= totalPages ? 'disabled' : ''}><span class="shelf-pager-label">${esc(_t('下一页'))}</span> →</button>
      </nav>`;
  }

  function shelfJumpPage(value, totalPages) {
    const digits = value.trim().replace(/^0+/, '');
    return /^\d+$/.test(digits) ? Math.min(Number(digits), totalPages) - 1 : null;
  }

  function shelfCards() {
    return Array.from(document.getElementById('library-cards')?.querySelectorAll('[data-series-id]') || []);
  }

  function captureShelfAnchor(view, seriesCard) {
    if (!view?.userId || view.userId !== state.auth?.userId || view.pathname !== location.pathname || view.search !== location.search) return null;
    const cards = shelfCards();
    const selected = cards.includes(seriesCard)
      ? seriesCard
      : cards.find((card) => card.getBoundingClientRect().bottom > 0) || cards[cards.length - 1];
    return {
      userId: view.userId, key: view.key, page: view.page, size: view.size, loadedPages: view.loadedPages,
      seriesId: selected?.getAttribute('data-series-id'), index: Math.max(0, cards.indexOf(selected)),
      offset: selected?.getBoundingClientRect().top || 0, scrollY: window.scrollY,
    };
  }

  function recordShelfAnchor(seriesCard) {
    const shelfAnchor = captureShelfAnchor(state.shelfView, seriesCard);
    if (!shelfAnchor) return;
    history.replaceState({ ...history.state, shelfAnchor }, '');
    if ('scrollRestoration' in history) history.scrollRestoration = 'manual';
  }

  function restoreShelfAnchor(anchor) {
    const cards = shelfCards();
    const selected = cards.find((card) => card.getAttribute('data-series-id') === anchor.seriesId)
      || cards[Math.min(anchor.index, cards.length - 1)];
    const top = selected ? window.scrollY + selected.getBoundingClientRect().top - anchor.offset : anchor.scrollY;
    window.scrollTo({ top: Math.max(0, top || 0), behavior: 'auto' });
  }

  let activeShelfPopoverCleanup = null;

  function closeActiveShelfPopover(restoreFocus = false) {
    if (typeof activeShelfPopoverCleanup === 'function') {
      const fn = activeShelfPopoverCleanup;
      activeShelfPopoverCleanup = null;
      fn(restoreFocus);
    }
  }

  function taxonomyTriggerSummary(includeList, excludeList) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const inc = Array.isArray(includeList) ? includeList : [];
    const exc = Array.isArray(excludeList) ? excludeList : [];
    if (inc.length === 0 && exc.length === 0) {
      const all = _t('全部');
      return { text: all, title: all, hasSelection: false, hasExclude: false };
    }
    const parts = [];
    if (inc.length === 1) parts.push(_t('含 {val}', { val: inc[0] }));
    else if (inc.length > 1) parts.push(_t('含 {n} 项', { n: inc.length }));
    if (exc.length === 1) parts.push(_t('排 {val}', { val: exc[0] }));
    else if (exc.length > 1) parts.push(_t('排 {n} 项', { n: exc.length }));
    const sep = _t('、');
    const titleParts = [];
    if (inc.length) titleParts.push(_t('包含：{items}', { items: inc.join(sep) }));
    if (exc.length) titleParts.push(_t('排除：{items}', { items: exc.join(sep) }));
    return {
      text: parts.join(' · '),
      title: titleParts.join(_t('；')),
      hasSelection: true,
      hasExclude: exc.length > 0,
    };
  }

  function toggleTaxonomySelection(includeList, excludeList, value, mode) {
    const inc = Array.isArray(includeList) ? includeList.slice() : [];
    const exc = Array.isArray(excludeList) ? excludeList.slice() : [];
    const incIdx = inc.indexOf(value);
    const excIdx = exc.indexOf(value);
    if (mode === 'include') {
      if (incIdx >= 0) {
        inc.splice(incIdx, 1);
      } else {
        inc.push(value);
        if (excIdx >= 0) exc.splice(excIdx, 1);
      }
    } else if (excIdx >= 0) {
      exc.splice(excIdx, 1);
    } else {
      exc.push(value);
      if (incIdx >= 0) inc.splice(incIdx, 1);
    }
    return { include: inc, exclude: exc };
  }

  // Dual-state (include / exclude) taxonomy popover with Top-20 hot items, 180ms
  // debounced full-library search, IME composition guard, and mid-tier Escape capture
  // (yields to confirmModal and stops propagation before openModal).
  function createTaxonomyFilterPicker({ kind, label, trigger, include = [], exclude = [], fetchStats, isStillCurrent, onChange }) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    if (!trigger) return null;
    let isOpen = false;
    let panel = null;
    let searchTimer = null;
    let fetchSeq = 0;
    let isComposing = false;
    let activeIndex = -1;
    let renderedItems = [];

    const close = (restoreFocus = false) => {
      if (!isOpen) return;
      isOpen = false;
      if (searchTimer) {
        clearTimeout(searchTimer);
        searchTimer = null;
      }
      fetchSeq += 1;
      if (typeof trigger.setAttribute === 'function') trigger.setAttribute('aria-expanded', 'false');
      if (panel && panel._cleanupListeners) panel._cleanupListeners();
      if (panel && typeof panel.remove === 'function') panel.remove();
      panel = null;
      if (restoreFocus && trigger.isConnected !== false && typeof trigger.focus === 'function') {
        try { trigger.focus({ preventScroll: true }); } catch (_) { trigger.focus(); }
      }
    };

    const positionPanel = () => {
      if (!panel || !isOpen) return;
      if (trigger.isConnected === false) {
        closeActiveShelfPopover(false);
        return;
      }
      if (typeof trigger.getBoundingClientRect !== 'function') return;
      const rect = trigger.getBoundingClientRect();
      const vw = (document.documentElement && document.documentElement.clientWidth) || (typeof window !== 'undefined' && window.innerWidth) || 1024;
      const vh = (document.documentElement && document.documentElement.clientHeight) || (typeof window !== 'undefined' && window.innerHeight) || 768;
      const margin = 8;
      const gap = 6;
      const panelW = Math.min(340, Math.max(240, vw - margin * 2));
      const left = Math.max(margin, Math.min(rect.left, vw - panelW - margin));
      panel.style.width = `${panelW}px`;
      panel.style.left = `${left}px`;
      const below = vh - rect.bottom - gap - margin;
      const above = rect.top - gap - margin;
      const openAbove = below < 220 && above > below;
      const maxH = Math.max(180, Math.min(400, openAbove ? above : below));
      panel.style.maxHeight = `${maxH}px`;
      if (openAbove) {
        panel.style.top = '';
        panel.style.bottom = `${vh - rect.top + gap}px`;
      } else {
        panel.style.bottom = '';
        panel.style.top = `${Math.max(margin, rect.bottom + gap)}px`;
      }
    };

    const open = () => {
      if (isOpen) {
        closeActiveShelfPopover(false);
        return;
      }
      closeActiveShelfPopover(false);
      if (typeof closeActionMenu === 'function') closeActionMenu(false);
      if (typeof document.createElement !== 'function') return;
      isOpen = true;
      isComposing = false;
      activeIndex = -1;
      renderedItems = [];
      if (typeof trigger.setAttribute === 'function') trigger.setAttribute('aria-expanded', 'true');

      panel = document.createElement('div');
      panel.className = 'tax-picker-popover';
      panel.setAttribute('role', 'dialog');
      panel.setAttribute('aria-label', _t('{label}筛选（支持包含与排除）', { label }));
      panel.setAttribute('data-tax-picker', kind);
      panel.innerHTML = `
        <div class="tax-picker-search-wrap">
          <input type="search" class="tax-picker-search" placeholder="${esc(_t('搜索{label}（支持繁简/全库检索）…', { label }))}" aria-label="${esc(_t('搜索{label}', { label }))}" autocomplete="off">
        </div>
        <div class="tax-picker-list" role="listbox" aria-label="${esc(_t('{label}列表', { label }))}">
          <div class="tax-picker-empty">${esc(_t('正在加载热门{label}…', { label }))}</div>
        </div>
        <div class="tax-picker-foot">
          <span class="tax-picker-meta">${esc(_t('正在统计…'))}</span>
          ${include.length + exclude.length > 0 ? `<button type="button" class="btn btn-sm tax-picker-clear-btn">${esc(_t('清空'))}</button>` : ''}
        </div>`;

      const host = (document.body && typeof document.body.appendChild === 'function') ? document.body : null;
      if (host) host.appendChild(panel);
      positionPanel();

      const searchInput = panel.querySelector('.tax-picker-search');
      const listEl = panel.querySelector('.tax-picker-list');
      const metaEl = panel.querySelector('.tax-picker-meta');
      const clearBtn = panel.querySelector('.tax-picker-clear-btn');

      const applyToggle = (value, mode) => {
        const next = toggleTaxonomySelection(include, exclude, value, mode);
        closeActiveShelfPopover(false);
        if (typeof onChange === 'function') onChange(next);
      };

      const syncHighlight = () => {
        if (!listEl || typeof listEl.querySelectorAll !== 'function') return;
        const rows = Array.from(listEl.querySelectorAll('.tax-picker-item'));
        rows.forEach((row, idx) => {
          if (row.classList && typeof row.classList.toggle === 'function') {
            row.classList.toggle('tax-picker-item-active', idx === activeIndex);
          }
        });
        if (activeIndex >= 0 && rows[activeIndex] && typeof rows[activeIndex].scrollIntoView === 'function') {
          try { rows[activeIndex].scrollIntoView({ block: 'nearest' }); } catch (_) {}
        }
      };

      const renderList = (stats, term) => {
        if (!panel || !isOpen) return;
        const apiItems = Array.isArray(stats && stats.items) ? stats.items : [];
        const totalUnique = Number((stats && stats.totalUnique) || 0);
        const truncated = Boolean(stats && stats.truncated);
        const rows = [];
        const seen = new Set();
        if (!term) {
          include.concat(exclude).forEach((val) => {
            if (seen.has(val)) return;
            const found = apiItems.find((it) => it && it.name === val);
            if (!found) {
              seen.add(val);
              rows.push({ name: val, count: null, pinned: true });
            }
          });
        }
        apiItems.forEach((it) => {
          if (!it || !it.name || seen.has(it.name)) return;
          seen.add(it.name);
          rows.push({ name: it.name, count: Number(it.count || 0), pinned: false });
        });
        renderedItems = rows;
        activeIndex = rows.length > 0 ? 0 : -1;

        if (rows.length === 0) {
          listEl.innerHTML = `<div class="tax-picker-empty">${esc(term ? _t('未找到匹配「{term}」的{label}', { term, label }) : _t('暂无可用{label}', { label }))}</div>`;
        } else {
          listEl.innerHTML = rows.map((item, idx) => {
            const isInc = include.includes(item.name);
            const isExc = exclude.includes(item.name);
            const stateCls = isInc ? ' is-included' : (isExc ? ' is-excluded' : '');
            const activeCls = idx === activeIndex ? ' tax-picker-item-active' : '';
            const countBadge = item.count !== null
              ? `<span class="tax-picker-count">${item.count.toLocaleString()}</span>`
              : `<span class="tax-picker-count">${esc(_t('已选'))}</span>`;
            return `<div class="tax-picker-item${stateCls}${activeCls}" role="option" data-tax-idx="${idx}" data-tax-name="${esc(item.name)}">
              <button type="button" class="tax-picker-name-btn" data-tax-act="include" data-tax-val="${esc(item.name)}" title="${esc(item.name)}">
                <span class="tax-picker-name">${esc(item.name)}</span>
                ${countBadge}
              </button>
              <div class="tax-picker-btns">
                <button type="button" class="tax-picker-act tax-picker-inc${isInc ? ' active' : ''}" data-tax-act="include" data-tax-val="${esc(item.name)}" aria-pressed="${isInc ? 'true' : 'false'}" title="${esc(_t('包含「{name}」', { name: item.name }))}">${esc(_t('+ 含'))}</button>
                <button type="button" class="tax-picker-act tax-picker-exc${isExc ? ' active' : ''}" data-tax-act="exclude" data-tax-val="${esc(item.name)}" aria-pressed="${isExc ? 'true' : 'false'}" title="${esc(_t('排除「{name}」', { name: item.name }))}">${esc(_t('− 排'))}</button>
              </div>
            </div>`;
          }).join('');
          listEl.querySelectorAll('button[data-tax-act]').forEach((btn) => {
            btn.onclick = (ev) => {
              if (ev && typeof ev.stopPropagation === 'function') ev.stopPropagation();
              const mode = ev && ev.shiftKey && btn.classList && btn.classList.contains('tax-picker-name-btn')
                ? 'exclude'
                : btn.getAttribute('data-tax-act');
              applyToggle(btn.getAttribute('data-tax-val'), mode === 'exclude' ? 'exclude' : 'include');
            };
          });
        }
        if (metaEl) {
          if (term) {
            metaEl.textContent = truncated
              ? _t('匹配 {n} 项（前 {n} 项） · 全库共 {total} 个{label}', { n: apiItems.length, total: totalUnique.toLocaleString(), label })
              : _t('匹配 {n} 项 · 全库共 {total} 个{label}', { n: apiItems.length, total: totalUnique.toLocaleString(), label });
          } else if (truncated) {
            metaEl.textContent = _t('热门前 {n} · 共 {total} 个{label}，可搜索全库', { n: apiItems.length, total: totalUnique.toLocaleString(), label });
          } else {
            metaEl.textContent = _t('共 {total} 个{label}', { total: totalUnique.toLocaleString(), label });
          }
        }
        positionPanel();
      };

      const runFetch = async (term) => {
        const mySeq = ++fetchSeq;
        if (listEl && term) {
          listEl.innerHTML = `<div class="tax-picker-empty">${esc(_t('正在搜索「{term}」…', { term }))}</div>`;
        }
        try {
          const stats = await fetchStats(term);
          if (!isOpen || mySeq !== fetchSeq || (typeof isStillCurrent === 'function' && !isStillCurrent())) return;
          renderList(stats, term);
        } catch (err) {
          if (!isOpen || mySeq !== fetchSeq) return;
          if (typeof isAbortError === 'function' && isAbortError(err)) return;
          if (listEl) listEl.innerHTML = `<div class="tax-picker-empty tax-picker-error">${esc(_t('加载失败：{msg}', { msg: (err && err.message) || _t('请重试') }))}</div>`;
          if (metaEl) metaEl.textContent = _t('加载失败');
        }
      };

      const scheduleSearch = () => {
        fetchSeq += 1;
        if (searchTimer) clearTimeout(searchTimer);
        const term = searchInput ? searchInput.value.trim() : '';
        searchTimer = setTimeout(() => {
          searchTimer = null;
          void runFetch(term);
        }, 180);
      };

      if (clearBtn) {
        clearBtn.onclick = () => {
          closeActiveShelfPopover(false);
          if (typeof onChange === 'function') onChange({ include: [], exclude: [] });
        };
      }
      if (searchInput && typeof searchInput.addEventListener === 'function') {
        searchInput.addEventListener('compositionstart', () => {
          isComposing = true;
          fetchSeq += 1;
          if (searchTimer) {
            clearTimeout(searchTimer);
            searchTimer = null;
          }
        });
        searchInput.addEventListener('compositionend', () => {
          isComposing = false;
          scheduleSearch();
        });
        searchInput.addEventListener('input', (ev) => {
          if (isComposing || (ev && ev.isComposing)) return;
          scheduleSearch();
        });
        searchInput.addEventListener('keydown', (ev) => {
          if (isComposing || ev.isComposing || ev.keyCode === 229) return;
          if (ev.key === 'ArrowDown') {
            ev.preventDefault();
            if (renderedItems.length > 0) {
              activeIndex = (activeIndex + 1) % renderedItems.length;
              syncHighlight();
            }
          } else if (ev.key === 'ArrowUp') {
            ev.preventDefault();
            if (renderedItems.length > 0) {
              activeIndex = activeIndex <= 0 ? renderedItems.length - 1 : activeIndex - 1;
              syncHighlight();
            }
          } else if (ev.key === 'Enter') {
            ev.preventDefault();
            const targetItem = renderedItems[activeIndex >= 0 ? activeIndex : 0];
            if (targetItem) applyToggle(targetItem.name, ev.shiftKey ? 'exclude' : 'include');
          }
        });
      }

      const onOutsideDown = (ev) => {
        if (!panel) return;
        const target = ev && ev.target;
        if (target && (panel.contains(target) || target === trigger || (typeof trigger.contains === 'function' && trigger.contains(target)))) return;
        closeActiveShelfPopover(false);
      };
      const onKeyDown = (ev) => {
        if (ev.key !== 'Escape') return;
        if (isComposing || ev.isComposing || ev.keyCode === 229) return;
        if (typeof document.getElementById === 'function' && document.getElementById('confirm-backdrop')) return;
        ev.preventDefault();
        if (typeof ev.stopImmediatePropagation === 'function') ev.stopImmediatePropagation();
        if (typeof ev.stopPropagation === 'function') ev.stopPropagation();
        closeActiveShelfPopover(true);
      };
      const onScrollOrResize = (ev) => {
        if (ev && ev.type === 'scroll' && panel && ev.target && panel.contains && panel.contains(ev.target)) return;
        positionPanel();
      };

      const routeSig = typeof getRouteSignal === 'function' ? getRouteSignal() : undefined;
      if (typeof document.addEventListener === 'function') {
        const capOpts = routeSig ? { capture: true, signal: routeSig } : true;
        document.addEventListener('pointerdown', onOutsideDown, capOpts);
        document.addEventListener('mousedown', onOutsideDown, capOpts);
        document.addEventListener('keydown', onKeyDown, capOpts);
      }
      if (typeof window !== 'undefined' && typeof window.addEventListener === 'function') {
        window.addEventListener('resize', onScrollOrResize, routeSig ? { signal: routeSig } : undefined);
        window.addEventListener('scroll', onScrollOrResize, routeSig ? { capture: true, passive: true, signal: routeSig } : { capture: true, passive: true });
      }
      panel._cleanupListeners = () => {
        if (typeof document.removeEventListener === 'function') {
          document.removeEventListener('pointerdown', onOutsideDown, true);
          document.removeEventListener('mousedown', onOutsideDown, true);
          document.removeEventListener('keydown', onKeyDown, true);
        }
        if (typeof window !== 'undefined' && typeof window.removeEventListener === 'function') {
          window.removeEventListener('resize', onScrollOrResize);
          window.removeEventListener('scroll', onScrollOrResize, { capture: true, passive: true });
        }
      };

      activeShelfPopoverCleanup = close;
      state.shelfOverlayCleanup = () => closeActiveShelfPopover(false);
      if (searchInput && typeof focusIfDesktop === 'function') focusIfDesktop(searchInput);
      void runFetch('');
    };

    trigger.onclick = (ev) => {
      if (ev && typeof ev.preventDefault === 'function') ev.preventDefault();
      open();
    };
    return { open, close };
  }

  // Desktop-only right-click / Shift+F10 management menu for individual bookshelf
  // library pills (excludes "全部书库", excludes destructive Delete per 1A, ignores
  // touch long-press, and reuses createLibraryActionController with navigateOnTaskStart:false).
  function bindShelfLibraryContextMenu({ stripEl, activeLibraryID, libraries = [], isStillCurrent, onMutated }) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    if (!stripEl || typeof stripEl.addEventListener !== 'function') return;
    const libMap = new Map((libraries || []).map((l) => [l.id, l]));
    let lastPointerType = '';

    const loadFullController = async (libID) => {
      const [allLibs, schedRes, extOverview, sweepPrefRes] = await Promise.all([
        api('/admin/api/libraries'),
        api('/admin/api/schedules').catch(() => ({ timezone: '', schedules: {} })),
        api('/admin/api/metadata/overview').catch(() => ({})),
        api('/admin/api/sweep-prefs').catch(() => ({ prefs: {} })),
      ]);
      const list = Array.isArray(allLibs) ? allLibs : [];
      const ctl = createLibraryActionController({
        allLibs: list,
        schedulesMap: (schedRes && schedRes.schedules) || {},
        sweepPrefsMap: Object.assign({}, (sweepPrefRes && sweepPrefRes.prefs) || {}),
        serverTZ: (schedRes && schedRes.timezone) || '',
        extOverview: extOverview || {},
        navigateOnTaskStart: false,
        isActive: isStillCurrent,
        onMutated,
      });
      return { ctl, adminLib: ctl.libByID.get(libID) || null };
    };

    const runAction = async (lib, act) => {
      if (!lib || typeof createLibraryActionController !== 'function') return;
      try {
        const needsFullUnionCover = act === 'cover' && lib.providerType === 'union' && !(Array.isArray(lib.unionLayers) && lib.unionLayers.length > 0);
        if (act === 'sweep' || act === 'edit' || needsFullUnionCover) {
          const { ctl, adminLib } = await loadFullController(lib.id);
          if (typeof isStillCurrent === 'function' && !isStillCurrent()) return;
          if (!adminLib) {
            if (typeof toast === 'function') toast(_t('未找到该书库或书库已被删除'), 'error');
            return;
          }
          if (act === 'sweep') {
            await ctl.triggerSweepForLibraries([adminLib]);
          } else if (act === 'cover') {
            ctl.openCoverModal(adminLib);
          } else if (adminLib.providerType === 'union') {
            ctl.openEditUnionModal(adminLib);
          } else {
            ctl.openEditLibraryModal(adminLib);
          }
          return;
        }
        const quickLib = Object.assign({ enabled: true }, lib);
        const ctl = createLibraryActionController({
          allLibs: [quickLib],
          navigateOnTaskStart: false,
          isActive: isStillCurrent,
          onMutated,
        });
        if (act === 'scan') {
          if (quickLib.providerType === 'union') await ctl.refreshUnionLibrary(quickLib);
          else await ctl.scanLibrary(quickLib);
        } else if (act === 'scrape') {
          await ctl.triggerLibScrape(null, [quickLib.id], 'incremental', false, quickLib.id);
        } else if (act === 'cover') {
          ctl.openCoverModal(quickLib);
        } else if (act === 'hide') {
          await ctl.toggleHideLibrary(quickLib, false);
        }
      } catch (err) {
        if (typeof toast === 'function') toast((err && err.message) || _t('书库操作失败'), 'error');
      }
    };

    const openMenu = (pill, anchorX, anchorY) => {
      const libID = pill && typeof pill.getAttribute === 'function' ? pill.getAttribute('data-shelf-lib-id') : '';
      const lib = libID ? libMap.get(libID) : null;
      if (!lib) return;
      closeActiveShelfPopover(false);
      if (typeof closeActionMenu === 'function') closeActionMenu(false);
      if (typeof document.createElement !== 'function') return;

      const isUnion = lib.providerType === 'union';
      const menu = document.createElement('div');
      menu.id = 'shelf-lib-context-menu';
      menu.className = 'action-menu-panel shelf-lib-ctx-menu';
      menu.setAttribute('role', 'menu');
      menu.setAttribute('aria-label', _t('书库 {name} 快捷管理', { name: lib.name }));
      menu.setAttribute('data-lib-id', lib.id);
      menu.innerHTML = `
        <div class="action-menu-group-label">${esc(lib.name)}</div>
        <button type="button" class="action-menu-item" role="menuitem" data-shelf-ctx-act="sweep">${esc(_t('一键全流程'))}</button>
        <button type="button" class="action-menu-item" role="menuitem" data-shelf-ctx-act="scan">${esc(isUnion ? _t('重建联合书库') : _t('扫描书库'))}</button>
        <button type="button" class="action-menu-item" role="menuitem" data-shelf-ctx-act="scrape">${esc(_t('元数据刮削'))}</button>
        <button type="button" class="action-menu-item" role="menuitem" data-shelf-ctx-act="cover">${esc(_t('同步封面'))}</button>
        <div class="action-menu-divider"></div>
        <button type="button" class="action-menu-item" role="menuitem" data-shelf-ctx-act="edit">${esc(_t('编辑配置'))}</button>
        <button type="button" class="action-menu-item" role="menuitem" data-shelf-ctx-act="hide">${esc(_t('隐藏此书库'))}</button>`;

      const host = (document.body && typeof document.body.appendChild === 'function') ? document.body : null;
      if (host) host.appendChild(menu);

      const vw = (document.documentElement && document.documentElement.clientWidth) || (typeof window !== 'undefined' && window.innerWidth) || 1024;
      const vh = (document.documentElement && document.documentElement.clientHeight) || (typeof window !== 'undefined' && window.innerHeight) || 768;
      const margin = 8;
      const mw = menu.offsetWidth || 180;
      const mh = menu.offsetHeight || 240;
      const left = Math.max(margin, Math.min(Number(anchorX) || margin, vw - mw - margin));
      const top = Math.max(margin, Math.min(Number(anchorY) || margin, vh - mh - margin));
      menu.style.left = `${left}px`;
      menu.style.top = `${top}px`;

      const close = (restoreFocus = false) => {
        if (menu._cleanupListeners) menu._cleanupListeners();
        if (typeof menu.remove === 'function') menu.remove();
        if (restoreFocus && pill && pill.isConnected !== false && typeof pill.focus === 'function') {
          try { pill.focus({ preventScroll: true }); } catch (_) { pill.focus(); }
        }
      };

      menu.querySelectorAll('button[data-shelf-ctx-act]').forEach((btn) => {
        btn.onclick = () => {
          const act = btn.getAttribute('data-shelf-ctx-act');
          closeActiveShelfPopover(false);
          void runAction(lib, act);
        };
      });

      const onOutsideDown = (ev) => {
        const target = ev && ev.target;
        if (target && menu.contains && menu.contains(target)) return;
        closeActiveShelfPopover(false);
      };
      const onKeyDown = (ev) => {
        if (ev.key !== 'Escape') return;
        if (typeof document.getElementById === 'function' && document.getElementById('confirm-backdrop')) return;
        ev.preventDefault();
        if (typeof ev.stopImmediatePropagation === 'function') ev.stopImmediatePropagation();
        if (typeof ev.stopPropagation === 'function') ev.stopPropagation();
        closeActiveShelfPopover(true);
      };
      const onDismissScroll = () => closeActiveShelfPopover(false);

      const routeSig = typeof getRouteSignal === 'function' ? getRouteSignal() : undefined;
      if (typeof document.addEventListener === 'function') {
        const capOpts = routeSig ? { capture: true, signal: routeSig } : true;
        document.addEventListener('pointerdown', onOutsideDown, capOpts);
        document.addEventListener('mousedown', onOutsideDown, capOpts);
        document.addEventListener('keydown', onKeyDown, capOpts);
      }
      if (typeof window !== 'undefined' && typeof window.addEventListener === 'function') {
        window.addEventListener('resize', onDismissScroll, routeSig ? { signal: routeSig } : undefined);
        window.addEventListener('scroll', onDismissScroll, routeSig ? { capture: true, passive: true, signal: routeSig } : { capture: true, passive: true });
      }
      menu._cleanupListeners = () => {
        if (typeof document.removeEventListener === 'function') {
          document.removeEventListener('pointerdown', onOutsideDown, true);
          document.removeEventListener('mousedown', onOutsideDown, true);
          document.removeEventListener('keydown', onKeyDown, true);
        }
        if (typeof window !== 'undefined' && typeof window.removeEventListener === 'function') {
          window.removeEventListener('resize', onDismissScroll);
          window.removeEventListener('scroll', onDismissScroll, { capture: true, passive: true });
        }
      };

      activeShelfPopoverCleanup = close;
      state.shelfOverlayCleanup = () => closeActiveShelfPopover(false);
      const firstItem = menu.querySelector && menu.querySelector('.action-menu-item');
      if (firstItem && typeof firstItem.focus === 'function') {
        try { firstItem.focus({ preventScroll: true }); } catch (_) {}
      }
    };

    stripEl.addEventListener('pointerdown', (ev) => {
      lastPointerType = (ev && ev.pointerType) || '';
    });
    stripEl.addEventListener('keydown', (ev) => {
      lastPointerType = '';
      if (!ev || ev.ctrlKey || ev.altKey || ev.metaKey) return;
      if (ev.key !== 'ContextMenu' && !(ev.key === 'F10' && ev.shiftKey)) return;
      const target = ev.target;
      const pill = target && typeof target.closest === 'function' ? target.closest('a.lib-pill[data-shelf-lib-id]') : null;
      if (!pill) return;
      ev.preventDefault();
      const rect = typeof pill.getBoundingClientRect === 'function' ? pill.getBoundingClientRect() : { left: 16, bottom: 80 };
      openMenu(pill, rect.left, rect.bottom + 6);
    });
    stripEl.addEventListener('contextmenu', (ev) => {
      if (!ev) return;
      if (ev.pointerType === 'touch' || lastPointerType === 'touch') return;
      if (typeof window !== 'undefined' && typeof window.matchMedia === 'function'
        && window.matchMedia('(hover: none) and (pointer: coarse)').matches) {
        return;
      }
      const target = ev.target;
      const pill = target && typeof target.closest === 'function' ? target.closest('a.lib-pill[data-shelf-lib-id]') : null;
      if (!pill) return;
      ev.preventDefault();
      openMenu(pill, ev.clientX, ev.clientY);
    });
  }

  // <shard-exports>
  Object.assign(MA.shelf, {
    renderHome, renderHomeContinueHTML, homeContinueFetchSize, alignedGridPageSize,
    pageGridColumns, alignHomeGridElement, teardownHomeGridObserver, syncHomeSlotGrid,
    normalizeSearchFallback, renderSearchFallbackBannerHTML,
    renderLibraries, recordShelfAnchor,
  });
  // </shard-exports>
})(window.__MA_INTERNAL__);
