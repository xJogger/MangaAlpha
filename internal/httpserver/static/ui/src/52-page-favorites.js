/** @param {MangaAlphaInternal} MA */
(function (MA) {
  'use strict';

  // <shard-imports>
  const { state } = MA;
  const {
    api, closeModal, esc, fmtBytes, getModalSignal, getRouteSignal,
    isAbortError, navigate, openModal, renderShell, toast,
  } = MA.core;
  const { currentUserId } = MA.shelf;
  // </shard-imports>

  const PAGE_FAVORITES_SIZE = 48;

  /**
   * @param {string} k
   * @param {Record<string, any>=} v
   * @returns {string}
   */
  function _t(k, v) {
    if (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function') {
      return MA.i18n.t(k, v);
    }
    const raw = k == null ? '' : String(k);
    if (!v) return raw;
    return raw.replace(/\{(\w+)\}/g, (m, n) => (
      Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m
    ));
  }

  /** @returns {number} */
  function currentRouteSeq() {
    return typeof state === 'object' && state && typeof state.routeSeq === 'number' ? state.routeSeq : 0;
  }

  /**
   * Allows only same-origin root-relative paths to prevent protocol injection.
   * @param {any} raw
   * @returns {string}
   */
  function safeSameOriginPath(raw) {
    const val = typeof raw === 'string' ? raw.trim() : '';
    if (!val || !val.startsWith('/') || val.startsWith('//') || /[\r\n\0]/.test(val)) return '';
    return val;
  }

  /**
   * @param {any} width
   * @param {any} height
   * @returns {{ width: number, height: number, ratioText: string, padText: string }}
   */
  function resolveAspectRatio(width, height) {
    const w = Math.floor(Number(width));
    const h = Math.floor(Number(height));
    if (Number.isFinite(w) && Number.isFinite(h) && w > 0 && h > 0) {
      const pct = Math.min(400, Math.max(25, (h / w) * 100));
      return { width: w, height: h, ratioText: `${w} / ${h}`, padText: `${pct.toFixed(2)}%` };
    }
    return { width: 0, height: 0, ratioText: '2 / 3', padText: '150.00%' };
  }

  /** @returns {{ search: string, pageOneBased: number, pageIndex: number }} */
  function parsePageFavoritesQuery() {
    const sp = new URLSearchParams(location.search);
    const search = (sp.get('search') || '').trim();
    const parsedPage = parseInt(sp.get('page') || '1', 10);
    const pageOneBased = Number.isFinite(parsedPage) && parsedPage >= 1 ? parsedPage : 1;
    return { search, pageOneBased, pageIndex: pageOneBased - 1 };
  }

  /**
   * @param {string} search
   * @param {number} pageOneBased
   * @returns {string}
   */
  function buildPageFavoritesRoute(search, pageOneBased) {
    const qs = new URLSearchParams();
    if (search) qs.set('search', search);
    if (pageOneBased > 1) qs.set('page', String(pageOneBased));
    const query = qs.toString();
    return query ? `/page-favorites?${query}` : '/page-favorites';
  }

  /**
   * @param {any} res
   * @param {number} fallbackPageIndex
   * @returns {{ items: PageFavoriteDTO[], totalElements: number, totalPages: number, number: number, size: number }}
   */
  function normalizePageFavoritesResponse(res, fallbackPageIndex) {
    /** @type {PageFavoriteDTO[]} */
    const items = Array.isArray(res && res.content)
      ? res.content
      : (Array.isArray(res && res.items) ? res.items : []);
    const totalElements = res && typeof res.totalElements === 'number' && Number.isFinite(res.totalElements)
      ? Math.max(0, Math.floor(res.totalElements))
      : items.length;
    const size = res && typeof res.size === 'number' && res.size > 0
      ? Math.floor(res.size)
      : PAGE_FAVORITES_SIZE;
    const totalPages = res && typeof res.totalPages === 'number' && Number.isFinite(res.totalPages)
      ? Math.max(0, Math.floor(res.totalPages))
      : Math.max(items.length > 0 ? 1 : 0, Math.ceil(totalElements / size));
    const number = res && typeof res.number === 'number' && res.number >= 0
      ? Math.floor(res.number)
      : fallbackPageIndex;
    return { items, totalElements, totalPages, number, size };
  }

  /**
   * @param {PageFavoriteDTO} item
   * @returns {number}
   */
  function resolvePageNumber(item) {
    const n = Math.floor(Number(item && item.pageNumber));
    return Number.isFinite(n) && n >= 1 ? n : 1;
  }

  /**
   * @param {PageFavoriteDTO} item
   * @returns {string}
   */
  function resolveItemTitle(item) {
    const seriesTitle = item && typeof item.seriesTitle === 'string' ? item.seriesTitle.trim() : '';
    if (seriesTitle) return seriesTitle;
    const bookTitle = item && typeof item.bookTitle === 'string' ? item.bookTitle.trim() : '';
    if (bookTitle) return bookTitle;
    return _t('未命名作品');
  }

  /**
   * @param {PageFavoriteDTO} item
   * @returns {string}
   */
  function formatFavoritePageMeta(item) {
    const page = resolvePageNumber(item);
    const vol = item && typeof item.bookNumberLabel === 'string' ? item.bookNumberLabel.trim() : '';
    if (vol) return _t('第 {vol} 卷 · 第 {page} 页', { vol, page });
    return _t('第 {page} 页', { page });
  }

  /**
   * @param {string} seriesId
   * @param {string} bookId
   * @param {number} pageNumber
   * @returns {string}
   */
  function buildReaderJumpURL(seriesId, bookId, pageNumber) {
    return `/reader/series/${encodeURIComponent(seriesId)}/book/${encodeURIComponent(bookId)}?page=${pageNumber}`;
  }

  /**
   * @param {PageFavoriteDTO} item
   * @returns {string}
   */
  function resolveDownloadURL(item) {
    const explicit = safeSameOriginPath(item && item.downloadUrl);
    if (explicit) return explicit;
    const imgUrl = safeSameOriginPath(item && item.imageUrl);
    if (!imgUrl) return '';
    return `${imgUrl}${imgUrl.includes('?') ? '&' : '?'}download=1`;
  }

  /** @returns {string} */
  function renderBooklistSwitchHTML() {
    return `
      <div class="org-booklist-switch" role="tablist" aria-label="${esc(_t('书单类型切换'))}">
        <a href="/collections" data-nav role="tab" aria-selected="false" class="org-booklist-tab" data-booklist-tab="collections">${esc(_t('收藏夹'))}</a>
        <a href="/readlists" data-nav role="tab" aria-selected="false" class="org-booklist-tab" data-booklist-tab="readlists">${esc(_t('阅读列表'))}</a>
        <a href="/page-favorites" data-nav role="tab" aria-selected="true" class="org-booklist-tab active" data-booklist-tab="page-favorites">${esc(_t('单页收藏'))}</a>
      </div>`;
  }

  /**
   * @param {PageFavoriteDTO} item
   * @returns {string}
   */
  function renderFavoriteCardHTML(item) {
    const title = resolveItemTitle(item);
    const pageMeta = formatFavoritePageMeta(item);
    const thumbSrc = safeSameOriginPath(item.thumbnailUrl);
    const aspect = resolveAspectRatio(item.width, item.height);
    const offline = item.sourceAvailable === false;
    const imgHTML = thumbSrc
      ? `<img loading="lazy" src="${esc(thumbSrc)}" alt="${esc(title)}">`
      : '';
    const offlineBadge = offline
      ? `<span class="pf-offline-badge">${esc(_t('原书离线'))}</span>`
      : '';
    return `
      <article class="pf-card" data-pf-card="${esc(item.id)}" role="button" tabindex="0" aria-label="${esc(_t('查看单页收藏：{title}', { title }))}">
        <div class="pf-card-thumb" style="aspect-ratio: ${aspect.ratioText}; --pf-ar-pad: ${aspect.padText}">
          ${imgHTML}
          ${offlineBadge}
        </div>
        <div class="pf-card-body">
          <div class="pf-card-title" title="${esc(title)}">${esc(title)}</div>
          <div class="pf-card-meta">${esc(pageMeta)}</div>
        </div>
      </article>`;
  }

  /**
   * @param {number} pageOneBased
   * @param {number} totalPages
   * @returns {string}
   */
  function renderPaginationHTML(pageOneBased, totalPages) {
    if (totalPages <= 1) return '';
    return `
      <div class="pagination" id="pf-pagination">
        <button type="button" class="btn btn-sm" id="pf-prev-page"${pageOneBased <= 1 ? ' disabled' : ''}>${esc(_t('上一页'))}</button>
        <span class="pagination-info">${esc(_t('第 {page} / {total} 页', { page: pageOneBased, total: totalPages }))}</span>
        <button type="button" class="btn btn-sm" id="pf-next-page"${pageOneBased >= totalPages ? ' disabled' : ''}>${esc(_t('下一页'))}</button>
      </div>`;
  }

  /**
   * @param {string} search
   * @returns {string}
   */
  function renderEmptyBoxHTML(search) {
    const msg = search
      ? _t('没有找到匹配的单页收藏。')
      : _t('还没有收藏任何漫画单页。在阅读漫画时点击工具栏星标，即可永久保存该页独立原图副本。');
    const clearBtn = search
      ? `<button type="button" class="btn btn-sm" id="pf-clear-search">${esc(_t('清空筛选'))}</button>`
      : '';
    return `
      <div class="empty-box" id="pf-empty-box">
        <p style="margin:0 0 12px">${esc(msg)}</p>
        ${clearBtn}
      </div>`;
  }

  /**
   * @param {PageFavoriteDTO} item
   * @returns {string}
   */
  function renderLightboxSpecsHTML(item) {
    const parts = [];
    const bookTitle = item && typeof item.bookTitle === 'string' ? item.bookTitle.trim() : '';
    if (bookTitle) parts.push(bookTitle);
    parts.push(_t('第 {page} 页', { page: resolvePageNumber(item) }));
    const aspect = resolveAspectRatio(item.width, item.height);
    if (aspect.width > 0 && aspect.height > 0) {
      parts.push(`${aspect.width} × ${aspect.height}`);
    }
    if (Number(item && item.byteSize) > 0) {
      parts.push(fmtBytes(item.byteSize));
    }
    return parts.map((p) => `<span class="pf-lightbox-spec">${esc(p)}</span>`).join('');
  }

  /**
   * @param {PageFavoriteDTO} item
   * @returns {string}
   */
  function renderLightboxJumpActionHTML(item) {
    const pageNum = resolvePageNumber(item);
    const label = esc(_t('跳回原书第 {page} 页', { page: pageNum }));
    const canJump = item.sourceAvailable === true && Boolean(item.bookId);
    if (!canJump) {
      return `<button type="button" id="pf-lightbox-jump-btn" class="btn btn-sm" disabled aria-disabled="true">${label}</button>`;
    }
    if (item.seriesId) {
      const href = buildReaderJumpURL(item.seriesId, item.bookId, pageNum);
      return `<a id="pf-lightbox-jump-btn" class="btn btn-primary btn-sm" href="${esc(href)}">${label}</a>`;
    }
    return `<button type="button" id="pf-lightbox-jump-btn" class="btn btn-primary btn-sm">${label}</button>`;
  }

  /**
   * @param {PageFavoriteDTO} item
   * @returns {Promise<boolean>}
   */
  async function resolveAndJumpToBook(item) {
    const signal = typeof getModalSignal === 'function' ? getModalSignal() : undefined;
    const book = await api(`/api/v1/books/${encodeURIComponent(item.bookId)}`, signal ? { signal } : {});
    const sid = book && typeof book.seriesId === 'string' ? book.seriesId.trim() : '';
    if (!sid) {
      toast(_t('无法定位原漫画'), 'error');
      return false;
    }
    location.assign(buildReaderJumpURL(sid, item.bookId, resolvePageNumber(item)));
    return true;
  }

  /**
   * @param {PageFavoriteDTO} item
   * @param {HTMLElement | null} jumpBtn
   */
  function bindDeferredBookJump(item, jumpBtn) {
    if (!jumpBtn || jumpBtn.tagName !== 'BUTTON' || jumpBtn.disabled || !item.bookId) return;
    let jumping = false;
    jumpBtn.onclick = async () => {
      if (jumping) return;
      jumping = true;
      jumpBtn.disabled = true;
      try {
        const jumped = await resolveAndJumpToBook(item);
        if (!jumped) {
          jumping = false;
          if (jumpBtn.isConnected !== false) jumpBtn.disabled = false;
        }
      } catch (err) {
        if (isAbortError(err)) return;
        toast((err && err.message) || _t('无法定位原漫画'), 'error');
        jumping = false;
        if (jumpBtn.isConnected !== false) jumpBtn.disabled = false;
      }
    };
  }

  /** @param {PageFavoriteDTO} item */
  function buildLightboxMarkup(item) {
    const title = resolveItemTitle(item);
    const imgSrc = safeSameOriginPath(item.imageUrl);
    const downloadSrc = resolveDownloadURL(item);
    const offline = item.sourceAvailable === false || !item.bookId;
    const offlineNoticeHTML = offline
      ? `<div class="pf-lightbox-offline-note" id="pf-lightbox-offline-note">${esc(_t('原漫画当前不在库，独立收藏原图仍永久可用'))}</div>`
      : '';
    const stageImgHTML = imgSrc
      ? `<img id="pf-lightbox-img" class="pf-lightbox-img" src="${esc(imgSrc)}" alt="${esc(title)}">`
      : '';
    const bodyHTML = `
      <div class="pf-lightbox" id="pf-lightbox" role="region" aria-label="${esc(_t('单页收藏预览'))}">
        <div class="pf-lightbox-stage">${stageImgHTML}</div>
        <div class="pf-lightbox-specs">${renderLightboxSpecsHTML(item)}</div>
        ${offlineNoticeHTML}
      </div>`;
    const downloadBtnHTML = downloadSrc
      ? `<a id="pf-lightbox-download-btn" class="btn btn-sm" href="${esc(downloadSrc)}" download>${esc(_t('下载原图'))}</a>`
      : `<button type="button" id="pf-lightbox-download-btn" class="btn btn-sm" disabled>${esc(_t('下载原图'))}</button>`;
    const footHTML = `
      <div class="pf-lightbox-actions">
        ${renderLightboxJumpActionHTML(item)}
        ${downloadBtnHTML}
        <button type="button" id="pf-lightbox-delete-btn" class="btn btn-sm pf-delete-btn">${esc(_t('取消收藏'))}</button>
      </div>`;
    return { title, bodyHTML, footHTML };
  }

  function linkLightboxCloseToRouteAbort() {
    const routeSig = typeof getRouteSignal === 'function' ? getRouteSignal() : undefined;
    if (!routeSig || typeof routeSig.addEventListener !== 'function') return;
    const onRouteAbort = () => closeModal();
    routeSig.addEventListener('abort', onRouteAbort, { once: true });
    const modalSig = typeof getModalSignal === 'function' ? getModalSignal() : undefined;
    if (!modalSig || typeof modalSig.addEventListener !== 'function') return;
    modalSig.addEventListener('abort', () => {
      if (typeof routeSig.removeEventListener === 'function') {
        routeSig.removeEventListener('abort', onRouteAbort);
      }
    }, { once: true });
  }

  /**
   * @param {PageFavoriteDTO} item
   * @param {HTMLElement | null} delBtn
   * @param {(id: string) => void} onDeleted
   */
  function bindLightboxDeleteButton(item, delBtn, onDeleted) {
    if (!delBtn) return;
    let deleting = false;
    delBtn.onclick = async () => {
      if (deleting) return;
      deleting = true;
      delBtn.disabled = true;
      try {
        const signal = typeof getModalSignal === 'function' ? getModalSignal() : undefined;
        await api(`/api/v1/page-favorites/${encodeURIComponent(item.id)}`, {
          method: 'DELETE',
          ...(signal ? { signal } : {}),
        });
        closeModal();
        onDeleted(item.id);
        toast(_t('已取消单页收藏'));
      } catch (err) {
        if (isAbortError(err)) return;
        toast((err && err.message) || _t('取消收藏失败'), 'error');
        deleting = false;
        if (delBtn.isConnected !== false) delBtn.disabled = false;
      }
    };
  }

  /**
   * @param {PageFavoriteDTO} item
   * @param {(id: string) => void} onDeleted
   */
  function openPageFavoriteLightbox(item, onDeleted) {
    const { title, bodyHTML, footHTML } = buildLightboxMarkup(item);
    openModal({
      title,
      bodyHTML,
      footHTML,
      maxWidth: '960px',
      onMount() {
        linkLightboxCloseToRouteAbort();
        bindDeferredBookJump(item, document.getElementById('pf-lightbox-jump-btn'));
        bindLightboxDeleteButton(item, document.getElementById('pf-lightbox-delete-btn'), onDeleted);
      },
    });
  }

  /**
   * @param {HTMLElement} content
   * @param {{ search: string, pageOneBased: number, totalElements: number, totalPages: number, items: PageFavoriteDTO[] }} view
   */
  function paintPageFavoritesView(content, view) {
    const bodyHTML = view.items.length > 0
      ? `<div class="pf-masonry" id="pf-masonry-grid">${view.items.map(renderFavoriteCardHTML).join('')}</div>${renderPaginationHTML(view.pageOneBased, view.totalPages)}`
      : renderEmptyBoxHTML(view.search);
    content.innerHTML = `
      <section class="section" id="page-favorites-section" data-user-id="${esc(currentUserId())}">
        ${renderBooklistSwitchHTML()}
        <div class="section-head" style="flex-wrap:wrap;gap:10px">
          <h2 id="pf-heading">${esc(_t('单页收藏（{count}）', { count: view.totalElements }))}</h2>
          <div class="org-toolbar">
            <form id="page-favorites-filter-form" class="org-search-form">
              <input type="text" id="page-favorites-search-input" value="${esc(view.search)}" placeholder="${esc(_t('筛选作品名、卷名或文件名…'))}">
              <button type="submit" class="btn btn-sm">${esc(_t('搜索'))}</button>
            </form>
          </div>
        </div>
        ${bodyHTML}
      </section>`;
  }

  /** @param {{ search: string, pageOneBased: number, totalPages: number }} view */
  function bindSearchAndPagerControls(view) {
    const form = document.getElementById('page-favorites-filter-form');
    if (form) {
      form.onsubmit = (e) => {
        e.preventDefault();
        const inputEl = document.getElementById('page-favorites-search-input');
        const val = inputEl ? String(inputEl.value || '').trim() : '';
        navigate(buildPageFavoritesRoute(val, 1));
      };
    }
    const clearBtn = document.getElementById('pf-clear-search');
    if (clearBtn) clearBtn.onclick = () => navigate('/page-favorites');

    const prevBtn = document.getElementById('pf-prev-page');
    if (prevBtn && view.pageOneBased > 1) {
      prevBtn.onclick = () => navigate(buildPageFavoritesRoute(view.search, view.pageOneBased - 1));
    }
    const nextBtn = document.getElementById('pf-next-page');
    if (nextBtn && view.pageOneBased < view.totalPages) {
      nextBtn.onclick = () => navigate(buildPageFavoritesRoute(view.search, view.pageOneBased + 1));
    }
  }

  /**
   * @param {Element} card
   * @param {PageFavoriteDTO} item
   * @param {(id: string) => void} onDeleted
   */
  function bindSingleFavoriteCard(card, item, onDeleted) {
    card.onclick = () => openPageFavoriteLightbox(item, onDeleted);
    card.onkeydown = (e) => {
      if (!e || (e.key !== 'Enter' && e.key !== ' ')) return;
      e.preventDefault();
      openPageFavoriteLightbox(item, onDeleted);
    };
  }

  /**
   * @param {HTMLElement} content
   * @param {{ search: string, pageOneBased: number, totalElements: number, totalPages: number, items: PageFavoriteDTO[] }} view
   * @param {string} deletedId
   */
  function applyFavoriteDeletion(content, view, deletedId) {
    const targetId = String(deletedId || '');
    const idx = view.items.findIndex((it) => String(it && it.id) === targetId);
    if (idx >= 0) view.items.splice(idx, 1);
    view.totalElements = Math.max(0, view.totalElements - 1);
    if (view.items.length === 0 && view.pageOneBased > 1) {
      navigate(buildPageFavoritesRoute(view.search, view.pageOneBased - 1));
      return;
    }
    if (view.totalPages > 1) {
      void renderPageFavorites();
      return;
    }
    view.totalPages = view.items.length > 0 ? 1 : 0;
    if (state.pageFavoritesView === view) {
      state.pageFavoritesView = { ...view, items: view.items.slice() };
    }
    if (!content.isConnected) return;
    paintPageFavoritesView(content, view);
    bindPageFavoritesInteractions(content, view);
  }

  /**
   * @param {HTMLElement} content
   * @param {{ search: string, pageOneBased: number, totalElements: number, totalPages: number, items: PageFavoriteDTO[] }} view
   */
  function bindPageFavoritesInteractions(content, view) {
    bindSearchAndPagerControls(view);
    const byId = new Map();
    for (const item of view.items) {
      if (item && item.id) byId.set(String(item.id), item);
    }
    const handleDeleted = (deletedId) => applyFavoriteDeletion(content, view, deletedId);
    const cards = typeof content.querySelectorAll === 'function'
      ? Array.from(content.querySelectorAll('[data-pf-card]'))
      : [];
    for (const card of cards) {
      const cardId = typeof card.getAttribute === 'function' ? card.getAttribute('data-pf-card') : '';
      const matched = cardId ? byId.get(cardId) : null;
      if (matched) bindSingleFavoriteCard(card, matched, handleDeleted);
    }
  }

  async function renderPageFavorites() {
    const seq = currentRouteSeq();
    const uid = currentUserId();
    const { search, pageOneBased, pageIndex } = parsePageFavoritesQuery();
    document.title = _t('单页收藏 · MangaAlpha');
    renderShell(
      'collections',
      `<div class="boot-splash" style="min-height:40vh"><div class="spinner"></div><p>${esc(_t('正在加载单页收藏…'))}</p></div>`,
    );

    const qs = new URLSearchParams({
      page: String(pageIndex),
      size: String(PAGE_FAVORITES_SIZE),
    });
    if (search) qs.set('search', search);

    try {
      const signal = typeof getRouteSignal === 'function' ? getRouteSignal() : undefined;
      const res = await api(`/api/v1/page-favorites?${qs.toString()}`, signal ? { signal } : {});
      if (seq !== currentRouteSeq() || uid !== currentUserId()) return;
      const page = normalizePageFavoritesResponse(res, pageIndex);
      const content = document.getElementById('page-content');
      if (!content) return;
      const view = {
        userId: uid,
        search,
        pageOneBased: page.number + 1,
        totalElements: page.totalElements,
        totalPages: page.totalPages,
        items: page.items.slice(),
      };
      state.pageFavoritesView = view;
      paintPageFavoritesView(content, view);
      bindPageFavoritesInteractions(content, view);
    } catch (err) {
      if (isAbortError(err)) return;
      if (seq !== currentRouteSeq() || uid !== currentUserId()) return;
      toast((err && err.message) || _t('加载单页收藏失败'), 'error');
    }
  }

  // <shard-exports>
  Object.assign(MA.shelf, { renderPageFavorites });
  // </shard-exports>
})(window.__MA_INTERNAL__);
