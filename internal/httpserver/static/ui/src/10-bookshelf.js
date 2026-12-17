  // --- Home View (/) ---

  function renderHome() {
    document.title = '书架 · MangaAlpha';
    const seq = routeSeq;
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
          <div class="section-head"><h2>最近更新</h2></div>
          ${posterSkeletonGridHTML(skeletonCount)}
        </div>` : ''}</section>
      <section id="home-added" aria-live="polite"></section>
      <section id="home-empty" aria-live="polite"></section>`);
    function load(slot, fetchData, render, afterRender) {
      fetchData().then((data) => {
        if (seq !== routeSeq) return;
        const target = document.getElementById(slot);
        if (target) {
          target.innerHTML = render(data);
          if (typeof afterRender === 'function') afterRender(target, data);
        }
      }).catch((err) => {
        if (seq !== routeSeq) return;
        const target = document.getElementById(slot);
        if (!target) return;
        target.innerHTML = `<div class="empty-box">${esc(err.message)} <button type="button" class="btn btn-sm">重试</button></div>`;
        target.querySelector('button').onclick = () => load(slot, fetchData, render, afterRender);
      });
    }
    const seriesURL = mergedWorks() ? '/admin/api/bookshelf/series?merge_bangumi=1&' : '/api/v1/series?';
    let initialLibsPromise = api('/api/v1/libraries');
    const libsReady = initialLibsPromise.then((libs) => {
      if (seq === routeSeq) {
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
              <h2>当前已隐藏全部已授权书库</h2>
              <p style="color:var(--text-secondary);max-width:540px;margin:8px auto 18px">
                你在「账号设置」中已将全部已授权书库设为隐藏，因此书架、历史与外部客户端暂不展示任何书库。可前往账号设置恢复显示。
              </p>
              <a href="/account" data-nav class="btn btn-primary">前往账号设置恢复显示</a>
            </div>`;
        } else {
          html += isAdminUser() ? `
            <div class="card" style="text-align:center;padding:38px 20px">
              <h2>欢迎来到 MangaAlpha 书架</h2>
              <p style="color:var(--text-secondary);max-width:540px;margin:8px auto 18px">
                当前暂无可展示的书库（尚未创建书库，或所有书库均已设为隐藏）。支持挂载 <strong>115 网盘目录</strong>、<strong>本地 / SMB 挂载目录</strong> 与 <strong>WebDAV 远程目录（CloudDrive2 / OpenList / NAS）</strong>，并支持 Bangumi 中文元数据刮削与内置简体中文双页阅读器。
              </p>
              <a href="/admin?tab=libraries" data-nav class="btn btn-primary">前往管理后台管理书库</a>
            </div>` : `
            <div class="card" style="text-align:center;padding:38px 20px">
              <h2>欢迎来到 MangaAlpha 书架</h2>
              <p style="color:var(--text-secondary);max-width:540px;margin:8px auto 18px">
                当前账号暂无可访问的书库。请联系管理员在「用户管理」中为你分配书库访问权限。
              </p>
              <a href="/account" data-nav class="btn btn-primary">查看账号设置</a>
            </div>`;
        }
      } else if (emptyEl) {
        emptyEl.innerHTML = allDisabled ? `
          <div class="card" style="text-align:center;padding:38px 20px;max-width:560px;margin:18px auto 0">
            <h2>首页展示板块已全部关闭</h2>
            <p style="color:var(--text-secondary);max-width:460px;margin:8px auto 18px">
              「继续阅读」「最近更新」「最新入库」当前均已关闭，可在账号设置中随时重新开启。
            </p>
            <div style="display:flex;justify-content:center;flex-wrap:wrap;gap:10px">
              <a href="/libraries" data-nav class="btn btn-primary">浏览书库</a>
              <a href="/account" data-nav class="btn">账号设置</a>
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
                <h2>最近更新</h2>
                <a href="/libraries?sort=lastModifiedDate,desc" data-nav class="more-link">更多 →</a>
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
                <h2>最新入库</h2>
                <a href="/libraries?sort=createdDate,desc" data-nav class="more-link">更多 →</a>
              </div>
              <div class="poster-grid" data-home-grid="poster" data-home-target="${esc(String(addedSize))}">${addedList.map((x) => seriesCardHTML(x)).join('')}</div>
            </section>`;
        }

        return html;
      }, (target) => syncHomeSlotGrid(target, seq));
    }
  }

  function renderHomeContinueHTML(res, targetSize = null) {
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
          <h2>继续阅读</h2>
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
            const seriesTitle = b.seriesTitle || b.name || '未命名';
            const bookTitle = (b.metadata && b.metadata.title) ? b.metadata.title : b.name;
            const otherInProgress = Number((g && g.otherInProgressCount) || 0);
            const statusBadge = completed
              ? '<span class="badge badge-success">已读完</span>'
              : (rp && rp.page > 0)
                ? `<span class="badge badge-accent">第 ${pg}${totalPg > 0 ? ` / ${totalPg}` : ''} 页</span>`
                : '<span class="badge">未读</span>';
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
                    ${b._pendingSync ? `<span class="badge badge-warn" data-pending-sync-book="${esc(b.id)}">待同步</span>` : ''}
                    ${otherInProgress > 0 ? `<span class="badge" title="同作品还有 ${otherInProgress} 卷正在阅读，点击系列名查看全部卷">另有 ${otherInProgress} 卷在读</span>` : ''}
                  </div>
                </div>
                <a href="${readerURL}" class="btn btn-primary btn-sm">${completed ? '重读' : '继续读'}</a>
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
    if (expectedSeq !== routeSeq) return false;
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
      if (seq !== routeSeq) teardownHomeGridObserver();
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
        window.addEventListener('resize', homeGridResizeHandler);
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

  async function renderLibraries(libraryID, { silent = false, scrollTop = false, shelfAnchor = null, resize = false, throwOnAccessError = false, throwOnError = false, signal = null } = {}) {
    const seq = routeSeq;
    const reqSeq = (state.shelfReqSeq = (state.shelfReqSeq || 0) + 1);
    const startPathname = location.pathname || '';
    let startSearch = location.search || '';
    const previousView = state.shelfView;
    let renderedView = null;
    const shelfUserId = (state.auth && state.auth.userId) || '';
    const isStillCurrent = () => seq === routeSeq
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
      ['f-genre', 'f-tag', 'f-pub'].forEach((id) => {
        const el = document.getElementById(id);
        if (el && !el.disabled && el.innerHTML) {
          prevSelectSnapshots.set(id, { html: el.innerHTML, value: el.value });
        }
      });
      state.shelfRefreshAbort?.abort();
    } else {
      teardownShelfObserver();
    }
    const sp = new URLSearchParams(location.search);
    const q = sp.get('q') || '';
    const readStatus = sp.get('read_status') || '';
    const scrapeStatus = sp.get('scrape_status') || '';
    const oneshot = sp.get('oneshot') || '';
    const seriesStatus = sp.get('status') || '';
    const genre = sp.get('genre') || '';
    const tag = sp.get('tag') || '';
    const publisher = sp.get('publisher') || '';
    const author = sp.get('author') || '';
    const sort = sp.get('sort') || 'lastModifiedDate,desc';
    // Match the backend (`strings.Contains(strings.ToLower(strings.TrimSpace(sort)), "random")`)
    // so variants like `Random` or `random,desc` also use `ORDER BY RANDOM()`.
    // Such sorts reshuffle on every request, so appending pages would silently
    // drop works that were never sampled while the footer still claimed
    // "loaded everything". Random roaming stays on plain pagination. (INVARIANT(§6.1))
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
        if (v === '' || v === null || v === undefined) nextSp.delete(k);
        else nextSp.set(k, String(v));
      });
      if (overrides.page === undefined) nextSp.delete('page');
      const qs = nextSp.toString();
      return qs ? `${base}?${qs}` : base;
    };

    document.title = '浏览书库 · MangaAlpha';
    if (!silent) {
      // Cards already in the DOM were rendered for one specific account. A sibling
      // tab can switch users, so reuse them only for that same user and fall back
      // to the skeleton otherwise — never hand another account's titles over. (INVARIANT(§6.1))
      const oldList = document.getElementById('library-cards');
      const staleList = document.getElementById('library-updating');
      const cardsOwner = oldList?.getAttribute('data-user-id') ?? staleList?.getAttribute('data-user-id') ?? null;
      // Fail closed on an empty userId: an old `data-user-id=""` grid is not a
      // safe preview for any account. (INVARIANT(§6.1))
      const currentCards = Boolean(shelfUserId) && cardsOwner === shelfUserId
        ? (oldList?.innerHTML || staleList?.innerHTML || '')
        : '';
      renderShell('libraries', currentCards
        ? `<p id="library-list-status" class="list-status" role="status">正在更新列表…</p><div id="library-updating" class="poster-grid poster-grid-stale" data-user-id="${esc(shelfUserId)}" inert>${currentCards}</div>`
        : `<p id="library-list-status" class="visually-hidden" role="status">正在加载漫画列表…</p><div id="library-skeleton" class="poster-grid" aria-hidden="true">${posterSkeletonHTML(12)}</div>`, q);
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
      if (genre) apiParams.set('genre', genre);
      if (tag) apiParams.set('tag', tag);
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
      const filterSpecs = [
        ['f-genre', '/api/v1/genres', 'genres', genre],
        ['f-tag', '/api/v1/tags', 'tags', tag],
        ['f-pub', '/api/v1/publishers', 'publishers', publisher],
      ];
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
        genre,
        tag,
        publisher,
        author,
      ].filter((v) => String(v || '').trim() !== '').length;
      const outOfRangePage = !infinite && items.length === 0 && totalElements > 0 && page > 0;
      const showPager = !infinite && items.length > 0 && totalPages > 1;
      const libraryTitle = activeLib ? activeLib.name : '浏览书库';
      const modeLabel = infinite
        ? '无限滚动'
        : (isRandomSort && infiniteEnabled ? '随机漫游 · 分页浏览' : '分页浏览');
      const resizeAnchor = resize && infinite && matchingView(previousView) ? captureShelfAnchor(previousView) : null;
      const prevScrollX = silent ? window.scrollX : 0;
      const prevScrollY = silent ? window.scrollY : 0;
      const browseSubText = `${chipsHTML ? (activeLib ? '当前书库筛选结果' : '全部书库筛选结果') : (activeLib ? '当前书库内的全部作品' : '全部已启用书库')} · 每页 ${size} 部 · ${modeLabel}`;
      const resultsHTML = `
        <div class="shelf-toolbar">
          <span class="browse-count" id="shelf-count">共 <strong>${totalElements.toLocaleString()}</strong> 部作品</span>
          ${showPager ? shelfPagerHTML(page, totalPages, true) : ''}
        </div>
        ${items.length > 0
          ? `<div class="poster-grid" id="library-cards" data-user-id="${esc(shelfUserId)}">${items.map((item) => seriesCardHTML(item, libraryID)).join('')}</div>
             ${infinite
               ? '<div class="shelf-status" id="shelf-load-status" role="status" aria-live="polite"></div><div class="shelf-sentinel" id="shelf-sentinel" aria-hidden="true"></div>'
               : (showPager ? shelfPagerHTML(page, totalPages) : '')}`
          : (allAuthorizedHidden && !outOfRangePage
              ? `<div class="card" style="text-align:center;padding:38px 20px">
                  <h2>当前已隐藏全部已授权书库</h2>
                  <p style="color:var(--text-secondary);max-width:540px;margin:8px auto 18px">
                    你在「账号设置」中已将全部已授权书库设为隐藏，因此书架暂不展示任何作品。可前往账号设置恢复显示。
                  </p>
                  <div style="display:flex;gap:10px;justify-content:center;flex-wrap:wrap">
                    <a href="/account" data-nav class="btn btn-primary">前往账号设置恢复显示</a>
                    ${chipsHTML ? '<button type="button" class="btn" id="empty-reset">清除筛选条件</button>' : ''}
                  </div>
                </div>`
              : `<div class="empty-box shelf-empty-box">
                  <p>${outOfRangePage
                    ? '当前页码超出范围，可返回第一页查看作品。'
                    : chipsHTML
                      ? '没有找到符合筛选条件的漫画作品，试试放宽筛选条件。'
                      : (activeLib ? `「${esc(activeLib.name)}」暂无可展示的漫画作品。` : '当前书架暂无可展示的漫画作品。')}</p>
                  ${outOfRangePage
                    ? '<button type="button" class="btn btn-sm btn-primary" id="empty-reset">返回第一页</button>'
                    : (chipsHTML ? '<button type="button" class="btn btn-sm" id="empty-reset">清除筛选条件</button>' : '')}
                </div>`)}`;
      const existingFilterForm = document.getElementById('filter-form');
      const existingResultsRegion = document.getElementById('shelf-results-region');
      const partialResizeUpdate = Boolean(resize && silent && existingFilterForm && existingResultsRegion);
      if (partialResizeUpdate) {
        const subEl = document.getElementById('shelf-browse-sub');
        if (subEl) subEl.textContent = browseSubText;
        existingResultsRegion.innerHTML = resultsHTML;
      } else {
        content.innerHTML = `
          <div class="browse-head">
            <div class="browse-heading">
              <div class="browse-title-row">
                <h1 class="browse-title">${esc(libraryTitle)}</h1>
              </div>
              <p class="browse-sub" id="shelf-browse-sub">${browseSubText}</p>
            </div>
            <div class="lib-strip" role="navigation" aria-label="书库切换">
              <a href="${esc(buildURL({ libraryID: '' }))}" data-nav class="lib-pill ${!libraryID ? 'active' : ''}">全部书库</a>
              ${state.libraries.map((l) => `
                <a href="${esc(buildURL({ libraryID: l.id }))}" data-nav class="lib-pill ${libraryID === l.id ? 'active' : ''}">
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
                <input type="search" id="f-q" class="filter-search-input" aria-label="搜索书名、原文件夹名、别名或作者" placeholder="搜索书名、原文件夹名、别名或作者…" value="${esc(q)}" autocomplete="off">
              </label>
              <label class="filter-field filter-field-sort">
                <span class="visually-hidden">排序</span>
                <select id="f-sort" aria-label="排序方式">
                  <option value="lastModifiedDate,desc" ${sort === 'lastModifiedDate,desc' ? 'selected' : ''}>最近更新</option>
                  <option value="createdDate,desc" ${sort === 'createdDate,desc' ? 'selected' : ''}>最新入库</option>
                  <option value="metadata.titleSort,asc" ${sort === 'metadata.titleSort,asc' ? 'selected' : ''}>标题 A-Z</option>
                  <option value="metadata.titleSort,desc" ${sort === 'metadata.titleSort,desc' ? 'selected' : ''}>标题 Z-A</option>
                  <option value="bgmRank,asc" ${sort === 'bgmRank,asc' ? 'selected' : ''}>Bangumi 排名</option>
                  <option value="bgmScore,desc" ${sort === 'bgmScore,desc' ? 'selected' : ''}>Bangumi 评分</option>
                  <option value="random" ${isRandomSort ? 'selected' : ''}>随机漫游</option>
                </select>
              </label>
              <label class="filter-field filter-field-size">
                <span class="visually-hidden">卡片大小</span>
                <select id="f-card-size" aria-label="封面卡片大小" data-card-size-select title="封面卡片大小（仅当前浏览器）">
                  <option value="compact" ${currentCardSize === 'compact' ? 'selected' : ''}>紧凑卡片</option>
                  <option value="standard" ${currentCardSize === 'standard' ? 'selected' : ''}>标准卡片</option>
                  <option value="large" ${currentCardSize === 'large' ? 'selected' : ''}>宽松卡片</option>
                </select>
              </label>
              <button type="button" class="btn filter-adv-toggle${advActiveCount > 0 ? ' filter-adv-active' : ''}" id="f-adv-toggle" aria-expanded="${shouldOpenAdv ? 'true' : 'false'}" aria-controls="filter-advanced-panel">${advActiveCount > 0 ? `高级筛选 (${advActiveCount}) ${shouldOpenAdv ? '▴' : '▾'}` : `高级筛选 ${shouldOpenAdv ? '▴' : '▾'}`}</button>
              <div class="filter-actions">
                <button type="submit" class="btn btn-primary" id="f-apply">筛选</button>
                <button type="button" class="btn" id="f-reset">重置</button>
              </div>
              <label class="pref-toggle pref-toggle-inline filter-merge-toggle" for="f-merge-bgm" title="仅网页书架生效，第三方客户端仍独立展示，不改卷列表与阅读进度">
                <span class="pref-toggle-text">
                  <strong class="filter-merge-label-full">合并相同 Bangumi ID</strong>
                  <strong class="filter-merge-label-short" aria-hidden="true">合并同条目</strong>
                </span>
                <span class="switch">
                  <input type="checkbox" id="f-merge-bgm" aria-label="合并相同 Bangumi ID" ${mergedWorks() ? 'checked' : ''}>
                  <span class="switch-track" aria-hidden="true"></span>
                </span>
              </label>
            </div>
            <div class="filter-advanced" id="filter-advanced-panel"${shouldOpenAdv ? '' : ' hidden'}>
              <div class="filter-grid">
                <label class="filter-field">
                  <span class="filter-label">阅读</span>
                  <select id="f-read">
                    <option value="">全部</option>
                    <option value="UNREAD" ${readStatus === 'UNREAD' ? 'selected' : ''}>未读</option>
                    <option value="IN_PROGRESS" ${readStatus === 'IN_PROGRESS' ? 'selected' : ''}>阅读中</option>
                    <option value="READ" ${readStatus === 'READ' ? 'selected' : ''}>已读完</option>
                  </select>
                </label>
                <label class="filter-field">
                  <span class="filter-label">匹配</span>
                  <select id="f-scrape">
                    <option value="">全部</option>
                    <option value="matched" ${scrapeStatus === 'matched' ? 'selected' : ''}>已匹配</option>
                    <option value="manual" ${scrapeStatus === 'manual' ? 'selected' : ''}>手动指定</option>
                    <option value="ambiguous" ${scrapeStatus === 'ambiguous' ? 'selected' : ''}>同名待确认</option>
                    <option value="unmatched" ${scrapeStatus === 'unmatched' ? 'selected' : ''}>未匹配</option>
                    <option value="none" ${(scrapeStatus === 'none' || scrapeStatus === 'pending') ? 'selected' : ''}>尚未刮削</option>
                  </select>
                </label>
                <label class="filter-field">
                  <span class="filter-label">形态</span>
                  <select id="f-oneshot">
                    <option value="">全部</option>
                    <option value="false" ${oneshot === 'false' ? 'selected' : ''}>多卷系列</option>
                    <option value="true" ${oneshot === 'true' ? 'selected' : ''}>单本 One-Shot</option>
                  </select>
                </label>
                <label class="filter-field">
                  <span class="filter-label">连载</span>
                  <select id="f-status">
                    <option value="">全部</option>
                    <option value="ONGOING" ${seriesStatus === 'ONGOING' ? 'selected' : ''}>连载中</option>
                    <option value="ENDED" ${seriesStatus === 'ENDED' ? 'selected' : ''}>已完结</option>
                    <option value="HIATUS" ${seriesStatus === 'HIATUS' ? 'selected' : ''}>休刊</option>
                    <option value="ABANDONED" ${seriesStatus === 'ABANDONED' ? 'selected' : ''}>中止</option>
                  </select>
                </label>
                <label class="filter-field">
                  <span class="filter-label">类型</span>
                  <select id="f-genre" disabled>
                    <option value="">全部</option>
                    ${genre ? `<option value="${esc(genre)}" selected>${esc(genre)}</option>` : ''}
                  </select>
                </label>
                <label class="filter-field">
                  <span class="filter-label">标签</span>
                  <select id="f-tag" disabled>
                    <option value="">全部</option>
                    ${tag ? `<option value="${esc(tag)}" selected>${esc(tag)}</option>` : ''}
                  </select>
                </label>
                <label class="filter-field">
                  <span class="filter-label">出版社</span>
                  <select id="f-pub" disabled>
                    <option value="">全部</option>
                    ${publisher ? `<option value="${esc(publisher)}" selected>${esc(publisher)}</option>` : ''}
                  </select>
                </label>
                <label class="filter-field">
                  <span class="filter-label">作者</span>
                  <input type="text" id="f-author" class="filter-author-input" placeholder="全部作者" value="${esc(author)}" autocomplete="off">
                </label>
              </div>
            </div>
            ${chipsHTML ? `<div class="filter-foot"><div class="filter-chips" id="f-active">${chipsHTML}</div></div>` : '<div class="filter-chips" id="f-active"></div>'}
          </form>

          <div id="shelf-results-region">${resultsHTML}</div>
        `;

        const applyFilters = () => {
          navigate(buildURL({
            q: document.getElementById('f-q').value.trim(),
            sort: document.getElementById('f-sort').value,
            read_status: document.getElementById('f-read').value,
            scrape_status: document.getElementById('f-scrape').value,
            oneshot: document.getElementById('f-oneshot').value,
            status: document.getElementById('f-status').value,
            genre: document.getElementById('f-genre').value,
            tag: document.getElementById('f-tag').value,
            publisher: document.getElementById('f-pub').value,
            author: document.getElementById('f-author').value.trim(),
          }));
        };
        const taxCache = (state.taxonomies && typeof state.taxonomies === 'object')
          ? state.taxonomies
          : (state.taxonomies = { loaded: false, key: '', genres: [], tags: [], publishers: [] });
        const hasCachedTaxonomies = () => Boolean(
          taxCache.loaded &&
          taxCache.key === scopeKey &&
          Array.isArray(taxCache.genres) &&
          Array.isArray(taxCache.tags) &&
          Array.isArray(taxCache.publishers)
        );
        const populateTaxonomySelect = (id, values, selected, failed = false) => {
          const select = document.getElementById(id);
          if (!select) return;
          const choices = (Array.isArray(values) ? values : []).slice(0, id === 'f-genre' ? undefined : 150);
          if (selected && !choices.includes(selected)) choices.unshift(selected);
          select.innerHTML = `<option value="">${failed ? '加载失败' : '全部'}</option>` +
            choices.map((v) => `<option value="${esc(v)}" ${v === selected ? 'selected' : ''}>${esc(v)}</option>`).join('');
          select.disabled = Boolean(failed && !selected);
        };
        let taxonomiesLoadedInView = false;
        let taxonomiesFetchInFlight = false;
        const loadTaxonomies = async () => {
          if (taxonomiesLoadedInView || taxonomiesFetchInFlight) return;
          if (hasCachedTaxonomies()) {
            taxonomiesLoadedInView = true;
            for (const [id, , field, selected] of filterSpecs) {
              if (prevSelectSnapshots?.has(id)) continue;
              populateTaxonomySelect(id, taxCache[field], selected, false);
            }
            return;
          }
          taxonomiesFetchInFlight = true;
          let allOk = true;
          const fetched = {};
          await Promise.all(filterSpecs.map(async ([id, path, field, selected]) => {
            if (prevSelectSnapshots?.has(id)) {
              allOk = false;
              return;
            }
            let values;
            let failed = false;
            try {
              values = await api(path, apiOpts);
            } catch (_) {
              failed = true;
              allOk = false;
            }
            if (!isStillCurrent()) return;
            const list = Array.isArray(values) ? values : [];
            fetched[field] = list;
            populateTaxonomySelect(id, list, selected, failed);
          }));
          taxonomiesFetchInFlight = false;
          if (allOk && isStillCurrent()) {
            taxCache.loaded = true;
            taxCache.key = scopeKey;
            taxCache.genres = fetched.genres || [];
            taxCache.tags = fetched.tags || [];
            taxCache.publishers = fetched.publishers || [];
            taxonomiesLoadedInView = true;
          }
        };

        const filterForm = document.getElementById('filter-form');
        if (filterForm) filterForm.onsubmit = (e) => { e.preventDefault(); applyFilters(); };
        const advToggle = document.getElementById('f-adv-toggle');
        const advPanel = document.getElementById('filter-advanced-panel');
        if (advToggle && advPanel) {
          if (shouldOpenAdv) {
            advPanel.hidden = false;
            advToggle.setAttribute('aria-expanded', 'true');
            advToggle.textContent = advActiveCount > 0 ? `高级筛选 (${advActiveCount}) ▴` : '高级筛选 ▴';
          }
          advToggle.onclick = () => {
            const nextOpen = Boolean(advPanel.hidden);
            advPanel.hidden = !nextOpen;
            advToggle.setAttribute('aria-expanded', nextOpen ? 'true' : 'false');
            advToggle.textContent = advActiveCount > 0
              ? `高级筛选 (${advActiveCount}) ${nextOpen ? '▴' : '▾'}`
              : `高级筛选 ${nextOpen ? '▴' : '▾'}`;
            if (nextOpen) void loadTaxonomies();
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
        ['f-sort', 'f-read', 'f-scrape', 'f-oneshot', 'f-status', 'f-genre', 'f-tag', 'f-pub'].forEach((id) => {
          const select = document.getElementById(id);
          if (select) select.onchange = applyFilters;
        });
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
            if (seq === routeSeq && state.shelfView) {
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
        if (hasCachedTaxonomies() || shouldOpenAdv || Boolean(genre || tag || publisher)) {
          void loadTaxonomies();
        }
        content.querySelectorAll('[data-filter-clear]').forEach((button) => {
          button.onclick = () => navigate(buildURL({ [button.getAttribute('data-filter-clear')]: '' }));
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
              input.setCustomValidity('请输入正整数页码。');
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
            countChip.innerHTML = `共 <strong>${currentTotal.toLocaleString()}</strong> 部作品`;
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
          // callback from an old route must not blank the new route's observer. (INVARIANT(§6.2))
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
            ? '<button type="button" class="btn btn-sm shelf-top-btn" id="shelf-back-top">↑ 回到顶部</button>'
            : '';
          if (done) {
            status.innerHTML = `<span class="shelf-status-pill">已加载全部 <strong>${loadedCount.toLocaleString()}</strong> 部作品</span>${topBtn}`;
          } else if (useObserver) {
            status.innerHTML = `<span class="shelf-status-pill">已加载 <strong>${loadedCount.toLocaleString()}</strong> / ${currentTotal.toLocaleString()} 部作品 · 继续下滑自动加载</span>${topBtn}`;
          } else {
            status.innerHTML = `<span class="shelf-status-pill">已加载 <strong>${loadedCount.toLocaleString()}</strong> / ${currentTotal.toLocaleString()} 部作品</span><button type="button" class="btn btn-sm" id="shelf-load-more">加载更多</button>${topBtn}`;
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
            status.innerHTML = '<span class="shelf-status-pill shelf-status-loading"><span class="spinner spinner-sm" aria-hidden="true"></span> 正在加载更多…</span>';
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
              status.innerHTML = `<span class="shelf-status-error">加载失败：${esc(err.message)}</span><button type="button" class="btn btn-sm">重试</button>`;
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
        window.addEventListener('resize', onResize);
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
        status.innerHTML = `<p>列表加载失败：${esc(err.message)}</p><button type="button" class="btn btn-sm btn-primary">重试</button>`;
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
    const suffix = top ? '-top' : '';
    const btn = top ? 'btn btn-sm' : 'btn';
    return `
      <nav class="${top ? 'shelf-pager-top' : 'pagination'}" aria-label="${top ? '顶部分页' : '底部分页'}">
        <button type="button" class="${btn}" id="pg-prev${suffix}" aria-label="上一页" ${page <= 0 ? 'disabled' : ''}>← <span class="shelf-pager-label">上一页</span></button>
        <form class="shelf-page-jump" id="pg-jump${suffix}">
          ${top ? '' : '<label class="pagination-info" for="pg-input">第</label>'}
          <input type="text" inputmode="numeric" id="pg-input${suffix}" aria-label="页码" value="${page + 1}">
          <span class="pagination-info">/ ${top ? '共 ' : ''}${totalPages} 页</span>
          <button type="submit" class="${btn}">跳转</button>
        </form>
        ${top ? `<span class="pagination-info shelf-pager-position" aria-label="第 ${page + 1} 页，共 ${totalPages} 页">${page + 1} / ${totalPages}</span>` : ''}
        <button type="button" class="${btn}" id="pg-next${suffix}" aria-label="下一页" ${page + 1 >= totalPages ? 'disabled' : ''}><span class="shelf-pager-label">下一页</span> →</button>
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
