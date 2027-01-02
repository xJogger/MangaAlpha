// Virtual chapters UI (#25): Case 1 flat pack, Case 2 stacked pack & drawer,
// single-book parse, /file 409 parent guidance, admin batch modal (SSE + poll).
// INVARIANT(§5.17, §6.1)

/** @typedef {any} A */
/** @param {MangaAlphaInternal} MA */
(function (MA) {
  'use strict';

  // <shard-imports>
  const { state } = MA;
  const {
    api, closeModal, confirmModal, esc, getModalSignal, hasCloudArchiveCoverSource,
    isRemoteMountProvider, openModal, schedulePoll, stopPolling, toast,
  } = MA.core;
  /** @type {MAShelfNamespace['clearPendingProgressForBook']} */
  const clearPendingProgressForBook = (...args) => MA.shelf.clearPendingProgressForBook(...args);
  /** @type {MAShelfNamespace['coverThumbURL']} */
  const coverThumbURL = (...args) => MA.shelf.coverThumbURL(...args);
  /** @type {MAShelfNamespace['currentUserId']} */
  const currentUserId = (...args) => MA.shelf.currentUserId(...args);
  // </shard-imports>

  const SEG = 50, NO_VC_EXT = /\.(pdf|epub|7z|cb7)$/i, enc = encodeURIComponent;
  /** @param {string} id */
  const $ = (id) => document.getElementById(id);
  /** @param {A} k @param {Record<string, A>} [v] */
  const _t = (k, v) => (MA.i18n ? MA.i18n.t(k, v) : String(k || ''));
  /** @param {A} e */
  const errMsg = (e) => (e && e.message) || _t('操作失败');
  /** @param {A[]} books @param {number} total */
  const isSingleVirtualPackSeries = (books, total) =>
    Number(total) === 1 && Array.isArray(books) && books.length === 1 && Boolean(books[0] && books[0].isVirtualPack);
  /** @param {A} b */
  const isUnparsedVirtualCandidate = (b) =>
    Boolean(b && !b.isVirtualPack && b.virtualPackParseState === 'unparsed' && !NO_VC_EXT.test(String(b.name || '')));
  /** @param {A} b */
  const titleOf = (b) => String((b && b.metadata && b.metadata.title) || (b && b.name) || '');
  /** @param {string} id @param {string} [suf] */
  const bookURL = (id, suf = '') => `/api/v1/books/${enc(id)}${suf}`;
  /** @param {string} id @param {string} [suf] */
  const libURL = (id, suf = '') => `/api/v1/libraries/${enc(id)}/virtual-chapters/parse${suf}`;
  /** @param {string} sid @param {string} bid @param {number} [pg] */
  const rdrURL = (sid, bid, pg) => `/reader/series/${enc(sid)}/book/${enc(bid)}${pg ? `?page=${pg}` : ''}`;
  /** @param {string} sid @param {A} vc */
  const vcRdrURL = (sid, vc) => {
    const rp = vc && vc.readProgress;
    return rdrURL(sid, vc.id, rp && !rp.completed && Number(rp.page) > 0 ? Number(rp.page) : 1);
  };
  /** @param {string} c @param {string} t @param {string} [a] */
  const bdg = (c, t, a = '') => `<span class="badge${c ? ` ${c}` : ''}"${a}>${esc(t)}</span>`;
  /** @param {string} c @param {string} a @param {string} t */
  const btn = (c, a, t) => `<button type="button" class="btn${c ? ` ${c}` : ''}" ${a}>${esc(t)}</button>`;
  /** @param {string} t */
  const emptyBox = (t) => `<div class="empty-box">${esc(t)}</div>`;
  /** @param {number} c @param {number} r */
  const packSummary = (c, r) => `📦 ${_t('合集包 · {count} 话 · 已读 {read}/{count}', { count: c, read: r })}`;

  /** @param {A} o */
  function cardHTML(o) {
    return `<div class="poster-card book-poster-card${o.cls || ''}" ${o.attrs}><div class="poster-thumb">${o.thumb}${o.sel || ''}${o.left || ''}${o.right || ''}${o.pct > 0 ? `<div class="poster-progress-bar"><span style="width:${o.pct}%"></span></div>` : ''}</div><div class="poster-body">${o.titleEl}<div class="poster-sub"${o.subAttr || ''}>${o.sub}</div><div class="book-poster-actions">${o.acts}</div></div></div>`;
  }

  /** @param {A} target @param {A} st @param {A[]} [books] */
  function findVirtualPackBook(target, st, books) {
    const bk = target && target.book;
    const bid = String((st && st.bookId) || (bk && bk.id) || '').trim();
    if (bid && Array.isArray(books)) {
      const hit = books.find((b) => b && String(b.id) === bid);
      if (hit && hit.isVirtualPack) return hit;
    }
    return bk && bk.isVirtualPack ? bk : null;
  }

  /** @param {A} st @param {A} packBook @param {number} [readBooksCount] */
  function hasVirtualResumeProgress(st, packBook, readBooksCount) {
    if (st && st.inProgress) return true;
    if (Number(readBooksCount) > 0) return true;
    if (Number(packBook && packBook.virtualChaptersReadCount) > 0) return true;
    const rp = packBook && packBook.readProgress;
    return Boolean(rp && !rp.completed && Number(rp.page) > 0);
  }

  /** @param {A} target @param {A} st @param {string} sid @param {A[]} [books] @param {number} [readBooksCount] */
  function resolveVirtualStartTarget(target, st, sid, books, readBooksCount) {
    const packBook = findVirtualPackBook(target, st, books);
    const vcID = String((st && st.virtualResumeChapterId) || (packBook && packBook.virtualResumeChapterId) || '').trim();
    if (!vcID) return null;
    const title = String((st && st.virtualResumeChapterTitle) || (packBook && packBook.virtualResumeChapterTitle) || '').trim();
    const href = rdrURL(sid, vcID);
    if (st && st.allRead) {
      const lbl = title ? _t('从第一话重读：{title}', { title }) : _t('从第一话重读');
      return { href, prefix: lbl, middle: '', suffix: '', fullLabel: lbl };
    }
    const res = hasVirtualResumeProgress(st, packBook, readBooksCount);
    const verb = res ? _t('继续阅读') : _t('开始阅读');
    return { href, prefix: title ? `${verb} ·\u00a0` : verb, middle: title, suffix: '', fullLabel: title ? _t(res ? '继续阅读：{title}' : '开始阅读：{title}', { title }) : verb };
  }

  /** @param {A[]} list */
  function mergeChapters(list) {
    const arr = Array.isArray(list) ? list : [];
    const merge = MA.shelf && typeof MA.shelf.mergePendingBookProgress === 'function' ? MA.shelf.mergePendingBookProgress : null;
    return merge ? arr.map((vc) => merge(vc)) : arr;
  }

  /** @param {A} vc @param {A} rp */
  function progressTimestamp(vc, rp) {
    const raw = vc && vc._pendingMerged ? (rp.readDate || rp.lastModified) : (rp.lastModified || rp.readDate);
    const ts = Date.parse(String(raw || ''));
    return Number.isNaN(ts) ? -Infinity : ts;
  }

  /** @param {A[]} list */
  function summarize(list) {
    let read = 0, pIdx = -1, pTs = -Infinity, uIdx = -1;
    for (let i = 0; i < list.length; i += 1) {
      const rp = list[i] && list[i].readProgress;
      if (rp && rp.completed) { read += 1; continue; }
      if (uIdx < 0) uIdx = i;
      if (rp && Number(rp.page) > 0) {
        const sc = progressTimestamp(list[i], rp);
        if (pIdx < 0 || sc > pTs) { pIdx = i; pTs = sc; }
      }
    }
    const idx = pIdx >= 0 ? pIdx : (uIdx >= 0 ? uIdx : 0);
    return { chapter: list[idx] || null, index: list.length ? idx : -1, readCount: read };
  }

  /** @param {A} vc */
  function vcBadge(vc) {
    const rp = vc && vc.readProgress, pg = Number((vc && vc.media && vc.media.pagesCount) || 0);
    if (rp && rp.completed) return bdg('badge-success', _t('已读'));
    if (rp && Number(rp.page) > 0) return bdg('badge-accent', pg > 0 ? _t('第 {page} / {total} 页', { page: rp.page, total: pg }) : _t('第 {page} 页', { page: rp.page }));
    return bdg('', _t('未读'));
  }

  /** @param {A} vc @param {string} attr */
  const toggleBtn = (vc, attr) => {
    const done = Boolean(vc && vc.readProgress && vc.readProgress.completed);
    return btn('btn-sm', `${attr}="${esc(vc.id)}" data-vc-read-next="${done ? '0' : '1'}"`, _t(done ? '标未读' : '标已读'));
  };

  /** @param {number} n @param {string | number} seg @param {number} rIdx */
  function pillsHTML(n, seg, rIdx) {
    if (n <= SEG) return '';
    let h = `<button type="button" class="vc-range-pill${seg === 'all' ? ' active' : ''}" data-vc-seg="all">${esc(_t('全部 ({count})', { count: n }))}</button>`;
    for (let s = 0, i = 0; s < n; s += SEG, i += 1) {
      h += `<button type="button" class="vc-range-pill${seg === i ? ' active' : ''}" data-vc-seg="${i}">${esc(_t('{start}-{end}话', { start: s + 1, end: Math.min(n, s + SEG) }))}</button>`;
    }
    if (rIdx >= 0) h += `<button type="button" class="vc-range-pill vc-range-pill-resume" data-vc-jump-resume="1">${esc(_t('定位续读话'))}</button>`;
    return `<div class="vc-range-pills" role="group" aria-label="${esc(_t('话列表（{n}）', { n }))}">${h}</div>`;
  }

  /** @param {A[]} list @param {string | number} seg */
  const sliceSeg = (list, seg) => (seg === 'all' || list.length <= SEG || !Number.isInteger(Number(seg)) || Number(seg) < 0)
    ? list : list.slice(Number(seg) * SEG, (Number(seg) + 1) * SEG);

  /** @param {A} root @param {A} st @param {number} rIdx @param {(sc: boolean) => void} redraw */
  function bindPills(root, st, rIdx, redraw) {
    if (!root) return;
    root.querySelectorAll('button[data-vc-seg]').forEach((b) => {
      b.onclick = () => { const v = b.getAttribute('data-vc-seg'); st.activeSeg = v === 'all' ? 'all' : Number(v); redraw(false); };
    });
    const j = root.querySelector('button[data-vc-jump-resume]');
    if (j) j.onclick = () => { if (rIdx >= 0 && st.chapters.length > SEG) st.activeSeg = Math.floor(rIdx / SEG); redraw(true); };
  }

  /** @param {A} el @param {string} attr @param {A[]} list @param {() => boolean} alive @param {() => void} redraw @param {(() => A) | undefined} onMut */
  async function toggleRead(el, attr, list, alive, redraw, onMut) {
    const id = el.getAttribute(attr);
    if (!id || el.disabled) return;
    const done = el.getAttribute('data-vc-read-next') === '1', uid = currentUserId();
    el.disabled = true;
    if (uid) clearPendingProgressForBook(uid, id);
    try {
      await api(bookURL(id, '/read-progress'), { method: done ? 'PATCH' : 'DELETE', body: done ? { completed: true } : undefined, isCurrent: alive });
      if (uid) clearPendingProgressForBook(uid, id);
      if (!alive()) return;
      const hit = list.find((c) => c && String(c.id) === id);
      if (hit) hit.readProgress = done ? { completed: true, page: Number(hit.media && hit.media.pagesCount) || 1 } : null;
      redraw();
      if (onMut) void onMut();
    } catch (e) {
      if (alive()) toast(errMsg(e), 'error');
      if (el.isConnected !== false) el.disabled = false;
    }
  }

  /** @param {A} root @param {string} attr @param {A[]} list @param {() => boolean} alive @param {() => void} redraw @param {(() => A) | undefined} onMut */
  const bindToggles = (root, attr, list, alive, redraw, onMut) => {
    if (root) root.querySelectorAll(`button[${attr}]`).forEach((el) => { el.onclick = () => { void toggleRead(el, attr, list, alive, redraw, onMut); }; });
  };

  /** @param {string} packID @param {A} sig @param {() => boolean} alive @param {(a: A[], s: string | number) => void} onOK @param {(m: string) => void} onErr */
  function fetchChapters(packID, sig, alive, onOK, onErr) {
    void api(bookURL(packID, '/virtual-chapters'), sig ? { signal: sig, isCurrent: alive } : { isCurrent: alive })
      .then((list) => {
        if (!alive()) return;
        const arr = mergeChapters(list);
        onOK(arr, arr.length > SEG ? Math.floor(Math.max(0, summarize(arr).index) / SEG) : 'all');
      })
      .catch((e) => { if (alive()) onErr(errMsg(e)); });
  }

  /** @param {string} sid @param {A} vc @param {boolean} isRes @param {boolean} cover */
  function flatItemHTML(sid, vc, isRes, cover) {
    const title = titleOf(vc), rp = vc && vc.readProgress, href = vcRdrURL(sid, vc), pg = Number((vc && vc.media && vc.media.pagesCount) || 0);
    const done = Boolean(rp && rp.completed), inProg = Boolean(rp && !done && Number(rp.page) > 0);
    const acts = `<a href="${esc(href)}" class="btn btn-primary btn-sm">${esc(_t(inProg ? '继续读' : '阅读'))}</a>${toggleBtn(vc, 'data-vc-read-toggle')}`;
    if (!cover) {
      return `<div class="volume-row${isRes ? ' is-selected' : ''}" data-vc-chapter-row="${esc(vc.id)}"><div class="volume-info"><div class="volume-title"><a href="${esc(href)}">${esc(title)}</a></div><div class="volume-meta">${vcBadge(vc)}${pg > 0 ? `<span>${esc(_t('{n} 页', { n: pg }))}</span>` : ''}</div></div><div class="volume-actions">${acts}</div></div>`;
    }
    const pct = done ? 100 : (inProg ? (pg > 0 ? Math.min(100, Math.round((Number(rp.page) / pg) * 100)) : 15) : 0);
    const right = done ? `<span class="poster-badge-top-right is-read">${esc(_t('已读'))}</span>`
      : (inProg ? `<span class="poster-badge-top-right">${esc(pg > 0 ? `${rp.page}/${pg}` : _t('{page}页', { page: rp.page }))}</span>` : '');
    return cardHTML({
      cls: isRes ? ' is-selected' : '', attrs: `data-vc-chapter-card="${esc(vc.id)}"`,
      thumb: `<a href="${esc(href)}" class="book-poster-link"><img class="book-cover-lazy" data-src="${coverThumbURL('books', vc.id)}" loading="lazy" alt="${esc(title)}"></a>`,
      left: vc.packChapterIndex ? `<span class="poster-badge-top-left book-vol-badge">#${esc(String(vc.packChapterIndex))}</span>` : '',
      right, pct, titleEl: `<a href="${esc(href)}" class="poster-title" title="${esc(title)}">${esc(title)}</a>`,
      sub: pg > 0 ? esc(_t('{n} 页', { n: pg })) : '', acts,
    });
  }

  /** @param {A} view @param {boolean} sc */
  function paintSinglePack(view, sc) {
    const { opts, chapters } = view, { seriesID, pack, booksBody, headingEl, isCurrent, bindCovers, onSeriesMutated } = opts;
    if (!isCurrent() || !booksBody.isConnected) return;
    const sum = summarize(chapters);
    if (headingEl) headingEl.textContent = _t('话列表（{n}）', { n: chapters.length });
    if (!chapters.length) { booksBody.innerHTML = emptyBox(_t('暂无包内章节记录。')); return; }
    const rID = sum.chapter ? String(sum.chapter.id) : '', cov = opts.viewMode === 'cover';
    const banner = `<div class="vc-single-pack-banner" data-vc-single-pack="${esc(pack.id)}"><div class="vc-single-pack-info"><span class="vc-single-pack-title">📦 ${esc(_t('单包多话合集 · 共 {count} 话', { count: chapters.length }))}</span>${bdg('badge-accent', _t('已读 {read}/{total} 话', { read: sum.readCount, total: chapters.length }))}</div><div class="vc-single-pack-actions">${btn('btn-sm', 'id="btn-vc-single-reparse"', _t('重新解析章节'))}<a href="${esc(bookURL(pack.id, '/file'))}" download class="btn btn-sm" id="btn-vc-single-download">${esc(_t('下载整包原文件'))}</a></div></div>`;
    booksBody.innerHTML = banner + pillsHTML(chapters.length, view.activeSeg, sum.index)
      + `<div class="${cov ? 'poster-grid series-books-cover-grid' : 'volume-list'}">${sliceSeg(chapters, view.activeSeg).map((vc) => flatItemHTML(seriesID, vc, String(vc.id) === rID, cov)).join('')}</div>`;
    if (cov && bindCovers) bindCovers(booksBody);
    bindPills(booksBody, view, sum.index, (s) => paintSinglePack(view, s));
    bindToggles(booksBody, 'data-vc-read-toggle', chapters, isCurrent, () => paintSinglePack(view, false), onSeriesMutated);
    const re = booksBody.querySelector('#btn-vc-single-reparse');
    if (re) re.onclick = () => { void parseSingleBookVirtualChapters(pack, { triggerBtn: re, force: true, isCurrent, onParsed: onSeriesMutated, onSingle: onSeriesMutated }); };
    if (sc && rID) {
      const el = booksBody.querySelector(`[data-vc-chapter-row="${CSS.escape(rID)}"],[data-vc-chapter-card="${CSS.escape(rID)}"]`);
      if (el && el.scrollIntoView) el.scrollIntoView({ block: 'center' });
    }
  }

  /** @param {A} opts */
  function renderSinglePackVirtualChapters(opts) {
    const { pack, booksBody, headingEl, batchToggleBtn, isCurrent } = opts;
    if (!booksBody || !pack) return;
    if (batchToggleBtn && batchToggleBtn.style) batchToggleBtn.style.display = 'none';
    if (headingEl && Number(pack.virtualChapterCount) > 0) headingEl.textContent = _t('话列表（{n}）', { n: Number(pack.virtualChapterCount) });
    booksBody.innerHTML = emptyBox(_t('加载中…'));
    const view = { opts, chapters: /** @type {A[]} */ ([]), activeSeg: /** @type {string | number} */ ('all') };
    fetchChapters(pack.id, null, () => Boolean(isCurrent() && booksBody.isConnected),
      (a, s) => { view.chapters = a; view.activeSeg = s; paintSinglePack(view, false); },
      (m) => { booksBody.innerHTML = emptyBox(_t('加载失败：{msg}', { msg: m })); });
  }

  /** @param {A} b @param {A} o */
  const packMeta = (b, o) => {
    const c = Number(b.virtualChapterCount || 0), r = Number(b.virtualChaptersReadCount || 0);
    return { title: titleOf(b), id: esc(b.id), c, r, all: c > 0 && r >= c, batch: Boolean(o && o.batchSelectMode), sel: Boolean(o && o.isSelected) };
  };

  /** @param {A} book @param {A} opts */
  function renderVirtualPackRowInnerHTML(book, opts) {
    const m = packMeta(book, opts);
    const st = m.all ? bdg('badge-success', _t('已读')) : (m.r > 0 || (book.readProgress && Number(book.readProgress.page) > 0) ? bdg('badge-accent', _t('阅读中')) : bdg('', _t('未读')));
    const chk = m.batch ? `<label class="book-row-check"><input type="checkbox" data-book-select="${m.id}" ${m.sel ? 'checked' : ''}></label>` : '';
    return `${chk}<div class="volume-info"><div class="volume-title"><button type="button" class="vc-pack-trigger" data-vc-open-pack="${m.id}">${esc(m.title)}</button></div><div class="volume-meta">${bdg('badge-accent', packSummary(m.c, m.r), ` data-vc-pack-badge="${m.id}"`)}${st}${book.size ? `<span>${esc(book.size)}</span>` : ''}</div></div><div class="volume-actions">${btn('btn-primary btn-sm', `data-vc-open-pack="${m.id}"`, _t('展开章节'))}${btn('btn-sm', `${m.all ? 'data-book-unread' : 'data-book-read'}="${m.id}"`, _t(m.all ? '标未读' : '标已读'))}</div>`;
  }

  /** @param {A} book @param {A} opts */
  function renderVirtualPackCardHTML(book, opts) {
    const m = packMeta(book, opts);
    return cardHTML({
      cls: ` vc-pack-card${m.sel ? ' is-selected' : ''}`, attrs: `data-book-card="${m.id}" data-vc-pack="${m.id}"`,
      thumb: `<button type="button" class="book-poster-link vc-pack-trigger vc-pack-cover-btn" data-vc-open-pack="${m.id}"><img class="book-cover-lazy" data-src="${coverThumbURL('books', book.id)}" loading="lazy" alt="${esc(m.title)}"></button>`,
      sel: m.batch ? `<label class="book-poster-select"><input type="checkbox" data-book-select="${m.id}" ${m.sel ? 'checked' : ''}></label>` : '',
      left: `<span class="poster-badge-top-left book-vol-badge${m.batch ? ' has-batch-check' : ''}">📦 ${esc(String(m.c))}</span>`,
      right: `<span class="poster-badge-top-right${m.all ? ' is-read' : ''}">${esc(m.all ? _t('已读') : `${m.r}/${m.c}`)}</span>`,
      pct: m.c > 0 ? Math.min(100, Math.round((m.r / m.c) * 100)) : 0,
      titleEl: `<button type="button" class="poster-title vc-pack-trigger" data-vc-open-pack="${m.id}" title="${esc(m.title)}">${esc(m.title)}</button>`,
      subAttr: ` data-vc-pack-badge="${m.id}"`, sub: esc(packSummary(m.c, m.r)),
      acts: btn('btn-primary btn-sm', `data-vc-open-pack="${m.id}"`, _t('展开章节')),
    });
  }

  /** @param {string} id @param {string} t @param {boolean} p @param {boolean} all @param {string} href */
  const resumeBtn = (id, t, p, all, href) => !id ? ''
    : `<a href="${esc(href)}" class="btn btn-primary vc-drawer-resume-btn" id="vc-drawer-resume-btn">▶ ${esc(_t(all ? '从第一话重读：{title}' : (p ? '继续阅读：{title}' : '开始阅读：{title}'), { title: t }))}</a>`;

  /** @param {A} ctx */
  function paintDrawer(ctx) {
    if (!ctx.alive()) return;
    const sum = summarize(ctx.chapters), sub = $('vc-drawer-subhead'), rSlot = $('vc-drawer-resume-slot'), pSlot = $('vc-drawer-range-slot'), gSlot = $('vc-drawer-grid-slot');
    if (sub) sub.textContent = packSummary(ctx.chapters.length, sum.readCount);
    if (rSlot && sum.chapter) {
      const rp = sum.chapter.readProgress;
      rSlot.innerHTML = resumeBtn(String(sum.chapter.id), titleOf(sum.chapter), Boolean(sum.readCount > 0 || (rp && Number(rp.page) > 0)), ctx.chapters.length > 0 && sum.readCount >= ctx.chapters.length, vcRdrURL(ctx.seriesID, sum.chapter));
    }
    if (pSlot) { pSlot.innerHTML = pillsHTML(ctx.chapters.length, ctx.activeSeg, sum.index); bindPills(pSlot, ctx, sum.index, () => paintDrawer(ctx)); }
    if (!gSlot) return;
    if (!ctx.chapters.length) { gSlot.innerHTML = emptyBox(_t('暂无包内章节记录。')); return; }
    const rID = sum.chapter ? String(sum.chapter.id) : '';
    gSlot.innerHTML = `<div class="vc-chapter-grid">${sliceSeg(ctx.chapters, ctx.activeSeg).map((vc) => {
      const title = titleOf(vc), pg = Number((vc && vc.media && vc.media.pagesCount) || 0);
      return `<div class="vc-chapter-card${String(vc.id) === rID ? ' is-resume' : ''}${vc && vc.readProgress && vc.readProgress.completed ? ' is-read' : ''}" data-vc-drawer-chapter="${esc(vc.id)}"><a href="${esc(vcRdrURL(ctx.seriesID, vc))}" class="vc-chapter-link" title="${esc(title)}">${esc(title)}</a><div class="vc-chapter-meta">${vcBadge(vc)}${pg > 0 ? `<span>${esc(_t('{n} 页', { n: pg }))}</span>` : ''}${toggleBtn(vc, 'data-vc-drawer-toggle')}</div></div>`;
    }).join('')}</div>`;
    bindToggles(gSlot, 'data-vc-drawer-toggle', ctx.chapters, ctx.alive, () => paintDrawer(ctx), ctx.onMutated);
  }

  /** @param {A} body @param {A} opts */
  function mountDrawer(body, opts) {
    const sig = getModalSignal(), alive = () => Boolean(body && body.isConnected !== false && !(sig && sig.aborted));
    const ctx = { seriesID: opts.seriesID, pack: opts.pack, onMutated: opts.onMutated, sig, alive, chapters: /** @type {A[]} */ ([]), activeSeg: /** @type {string | number} */ ('all') };
    const c = $('vc-drawer-close'), r = $('vc-drawer-reparse');
    if (c) c.onclick = () => closeModal();
    if (r) r.onclick = () => {
      void parseSingleBookVirtualChapters(opts.pack, {
        triggerBtn: r, force: true, isCurrent: alive,
        onParsed: (res) => { ctx.chapters = Array.isArray(res && res.chapters) ? res.chapters : []; paintDrawer(ctx); if (opts.onMutated) void opts.onMutated(); },
        onSingle: () => { closeModal(); if (opts.onMutated) void opts.onMutated(); },
      });
    };
    fetchChapters(opts.pack.id, sig, alive,
      (a, s) => { ctx.chapters = a; ctx.activeSeg = s; paintDrawer(ctx); },
      (m) => { const g = $('vc-drawer-grid-slot'); if (g) g.innerHTML = emptyBox(_t('加载失败：{msg}', { msg: m })); });
  }

  /** @param {{ seriesID: string, pack: A, onMutated?: () => Promise<A> | void }} opts */
  function openVirtualPackDrawer(opts) {
    const { seriesID, pack, onMutated } = opts;
    if (!pack || !pack.id) return;
    const m = packMeta(pack, null), rID = String(pack.virtualResumeChapterId || '').trim(), rTitle = String(pack.virtualResumeChapterTitle || m.title).trim();
    openModal({
      title: m.title, maxWidth: '720px', anchored: true, stable: true,
      subheadHTML: `<div id="vc-drawer-subhead" class="vc-batch-current">${esc(packSummary(m.c, m.r))}</div>`,
      bodyHTML: `<div class="vc-drawer-head-cta" id="vc-drawer-resume-slot">${resumeBtn(rID, rTitle, m.r > 0, m.all, rID ? rdrURL(seriesID, rID) : '#')}</div><div id="vc-drawer-range-slot"></div><div id="vc-drawer-grid-slot">${emptyBox(_t('加载中…'))}</div>`,
      footHTML: `${btn('btn-sm', 'id="vc-drawer-reparse"', _t('重新解析章节'))}<a href="${esc(bookURL(pack.id, '/file'))}" download class="btn btn-sm" id="vc-drawer-download">${esc(_t('下载整包原文件'))}</a>${btn('btn-sm', 'id="vc-drawer-close"', _t('关闭'))}`,
      onMount: (b) => mountDrawer(b, { seriesID, pack, onMutated }),
    });
  }

  /** @param {A} book @param {A} res @param {A} cfg */
  async function handleSingleParseResult(book, res, cfg) {
    if (res && res.state === 'parsed') {
      if (Array.isArray(res.chapters)) res.chapters = mergeChapters(res.chapters);
      const count = Number(res.chapterCount || (res.chapters && res.chapters.length) || 0);
      toast(_t('已解析出 {count} 个包内章节', { count }));
      if (cfg.onParsed) await cfg.onParsed(res);
      return;
    }
    book.virtualPackParseState = 'single';
    toast(_t('未检测到多话子文件夹，保持单卷显示'));
    if (cfg.onSingle) await cfg.onSingle(res);
  }

  /** @param {A} book @param {A} [opts] */
  async function parseSingleBookVirtualChapters(book, opts) {
    const cfg = opts || {}, el = cfg.triggerBtn || null;
    if (!book || !book.id || (el && el.disabled)) return null;
    const isCurrent = typeof cfg.isCurrent === 'function' ? cfg.isCurrent : () => true;
    const prev = el ? String(el.textContent || '') : '';
    if (el) { el.disabled = true; el.textContent = _t('解析中…'); }
    try {
      const res = await api(bookURL(book.id, '/virtual-chapters/parse'), { method: 'POST', body: cfg.force ? { force: true } : {}, isCurrent });
      if (isCurrent()) await handleSingleParseResult(book, res, cfg);
      return res;
    } catch (e) { if (isCurrent()) toast(errMsg(e), 'error'); return null; }
    finally { if (el && el.isConnected !== false) { el.disabled = false; el.textContent = prev; } }
  }

  /** @param {{ parentBookId?: string, parentBookName?: string, parentFileUrl?: string }} info */
  function openVirtualChapterFileNotice(info) {
    const pid = String((info && info.parentBookId) || '').trim();
    const rawUrl = String((info && info.parentFileUrl) || '').trim();
    const url = /^\/(?!\/)/.test(rawUrl) ? rawUrl : (pid ? bookURL(pid, '/file') : '');
    const name = String((info && info.parentBookName) || '').trim();
    openModal({
      title: _t('下载整包原文件'), maxWidth: '480px',
      bodyHTML: `<p>${esc(_t('虚拟分话共享父级压缩包，请下载整包原文件。'))}</p>${name ? `<div class="field-hint">${esc(name)}</div>` : ''}`,
      footHTML: `${url ? `<a href="${esc(url)}" download class="btn btn-primary" id="vc-parent-file-dl">${esc(_t('下载整包原文件'))}</a>` : ''}${btn('', 'id="vc-parent-file-close"', _t('关闭'))}`,
      onMount: () => { const c = $('vc-parent-file-close'); if (c) c.onclick = () => closeModal(); },
    });
  }

  /** @param {number} status */
  function downloadHttpErrorMsg(status) {
    const codeStatus = status > 0 ? status : undefined;
    const translated = MA.i18n && typeof MA.i18n.translateApiError === 'function'
      ? MA.i18n.translateApiError('', '', codeStatus) : '';
    return translated || _t('操作失败');
  }

  /** @param {string} url @param {A} fallback */
  async function fetchVirtualChapterFileConflict(url, fallback) {
    try {
      const g = await fetch(url, { credentials: 'same-origin' });
      const p = g && g.status === 409 ? await g.json() : null;
      if (p && p.code === 'VIRTUAL_CHAPTER_FILE_UNAVAILABLE') return p;
    } catch (_) {}
    return fallback || {};
  }

  /** @param {string} url */
  function triggerFileDownload(url) {
    const bridge = MA.androidDownload;
    if (bridge && typeof bridge.downloadGet === 'function' && bridge.downloadGet(url, '')) return true;
    if (window.location) window.location.assign(url);
    return true;
  }

  /** @param {A} bookOrId @param {{ parentBookId?: string, parentBookName?: string }} [opts] */
  async function downloadBookFileOrGuideParent(bookOrId, opts) {
    const isObj = Boolean(bookOrId && typeof bookOrId === 'object');
    const id = isObj ? String(bookOrId.id || '') : String(bookOrId || '');
    if (!id) return false;
    if (isObj && bookOrId.virtualChapter && bookOrId.parentBookId) { openVirtualChapterFileNotice(bookOrId); return false; }
    const url = bookURL(id, '/file');
    try {
      const r = await fetch(url, { method: 'HEAD', credentials: 'same-origin' });
      if (r && r.status === 409) {
        openVirtualChapterFileNotice(await fetchVirtualChapterFileConflict(url, opts));
        return false;
      }
      if (!r || !r.ok) {
        toast(downloadHttpErrorMsg(Number((r && r.status) || 0)), 'error');
        return false;
      }
      return triggerFileDownload(url);
    } catch (e) { toast(errMsg(e), 'error'); return false; }
  }

  /** @param {A} status */
  function batchHTML(status) {
    const st = status || {}, total = Number(st.total || 0), done = Number(st.done || 0);
    const packs = Number(st.parsedPacks || 0), singles = Number(st.singleBooks || 0), failed = Number(st.failed || 0), skip = Math.max(0, done - packs - singles - failed);
    const pct = total > 0 ? Math.min(100, Math.round((done / total) * 100)) : (st.finishedAt && !st.running ? 100 : 0);
    const mode = st.running ? 'running' : (st.canceled ? 'canceled' : (st.finishedAt ? 'done' : 'idle'));
    const sb = mode === 'running' ? bdg('badge-accent', _t('运行中'))
      : (mode === 'canceled' ? bdg('badge-warn', _t('已取消')) : (mode === 'done' ? bdg('badge-success', _t('已完成')) : bdg('', _t('待开始'))));
    return `<div class="vc-batch-box" data-vc-batch-state="${mode}"><div class="vc-batch-head">${sb}<span>${esc(_t('进度：{done}/{total} ({pct}%)', { done, total, pct }))}</span></div><div class="progress-track"><span style="width:${pct}%"></span></div><div class="vc-batch-stats">${bdg('badge-accent', _t('多话合集：{count}', { count: packs }))}${bdg('', _t('单卷：{count}', { count: singles }))}${skip > 0 ? bdg('', _t('跳过：{count}', { count: skip })) : ''}${failed > 0 ? bdg('badge-danger', _t('失败：{count}', { count: failed })) : ''}</div>${st.currentBookName ? `<div class="vc-batch-current">${esc(_t('当前：{name}', { name: st.currentBookName }))}</div>` : ''}${st.lastError ? `<div class="vc-batch-current vc-batch-err">${esc(st.lastError)}</div>` : ''}</div>`;
  }

  /** @param {A} ctl */
  const stopBatch = (ctl) => {
    ctl.stateEpoch = (ctl.stateEpoch || 0) + 1;
    if (ctl.sse) { try { ctl.sse.close(); } catch (_) {} ctl.sse = null; }
    stopPolling(ctl.boundSeq);
  };

  /** @param {A} ctl @param {A} st */
  function applyBatch(ctl, st) {
    if (!ctl.alive()) { stopBatch(ctl); return; }
    const run = Boolean(st && st.running);
    if (ctl.progressEl) ctl.progressEl.innerHTML = batchHTML(st);
    if (ctl.startBtn) ctl.startBtn.disabled = run;
    if (ctl.forceEl) ctl.forceEl.disabled = run;
    if (ctl.cancelBtn) { ctl.cancelBtn.hidden = !run; ctl.cancelBtn.disabled = !run; }
    if (run) { ctl.wasRunning = true; trackBatch(ctl); return; }
    stopBatch(ctl);
    if (ctl.wasRunning) { ctl.wasRunning = false; toast(st && st.canceled ? _t('批量解析任务已取消') : _t('批量解析已完成')); if (ctl.onFinished) ctl.onFinished(st); }
  }

  /** @param {A} ctl */
  async function pollBatch(ctl) {
    if (!ctl.alive()) { stopBatch(ctl); return; }
    const epoch = ctl.stateEpoch;
    try {
      const st = await api(libURL(ctl.libID, '-status'), { signal: ctl.sig, isCurrent: ctl.alive });
      if (!ctl.alive() || epoch !== ctl.stateEpoch) return;
      applyBatch(ctl, st);
    } catch (_) {
      if (epoch === ctl.stateEpoch && ctl.alive() && ctl.wasRunning) schedulePoll(() => pollBatch(ctl), 3000, ctl.boundSeq);
    }
  }

  /** @param {A} ctl */
  function trackBatch(ctl) {
    if (!ctl.sse && typeof EventSource === 'function') {
      try {
        const es = new EventSource('/sse/v1/events', { withCredentials: true });
        es.addEventListener('VirtualChaptersParseProgress', (ev) => {
          if (!ctl.alive()) { stopBatch(ctl); return; }
          try {
            const d = JSON.parse(String((ev && ev.data) || '{}'));
            if (d && String(d.libraryId || '') === ctl.libID) { ctl.stateEpoch += 1; applyBatch(ctl, d); }
          } catch (_) {}
        });
        ctl.sse = es;
      } catch (_) {}
    }
    schedulePoll(() => pollBatch(ctl), 2000, ctl.boundSeq);
  }

  /** @param {A} ctl @param {boolean} confirmRemote */
  async function submitBatch(ctl, confirmRemote) {
    const force = Boolean(ctl.forceEl && ctl.forceEl.checked);
    if (ctl.startBtn) ctl.startBtn.disabled = true;
    ctl.stateEpoch += 1;
    try {
      const st = await api(libURL(ctl.libID), { method: 'POST', body: confirmRemote ? { force, confirmRemoteTraffic: true } : { force }, signal: ctl.sig, isCurrent: ctl.alive });
      if (ctl.alive()) { ctl.stateEpoch += 1; toast(_t('批量解析任务已启动')); applyBatch(ctl, st); }
    } catch (e) {
      if (!ctl.alive()) return;
      if (e && e.status === 409 && e.code === 'REMOTE_TRAFFIC_CONFIRM_REQUIRED' && !confirmRemote) {
        if (ctl.startBtn) ctl.startBtn.disabled = false;
        if (await confirmModal(_t('该书库含远程存储，解析目录头会产生远程流量，确认继续？'), { title: _t('确认远程流量'), confirmText: _t('确认继续') }) && ctl.alive()) await submitBatch(ctl, true);
        return;
      }
      if (e && e.status === 409 && e.code === 'ALREADY_RUNNING') { toast(_t('该书库已有批量解析任务正在运行')); await pollBatch(ctl); return; }
      if (ctl.startBtn) ctl.startBtn.disabled = false;
      toast(errMsg(e), 'error');
    }
  }

  /** @param {A} ctl */
  async function cancelBatch(ctl) {
    if (!ctl.cancelBtn || ctl.cancelBtn.disabled) return;
    ctl.cancelBtn.disabled = true;
    ctl.stateEpoch += 1;
    try {
      const res = await api(libURL(ctl.libID), { method: 'DELETE', signal: ctl.sig, isCurrent: ctl.alive });
      if (!ctl.alive()) return;
      ctl.stateEpoch += 1;
      if (res && res.status) applyBatch(ctl, res.status);
      else { stopBatch(ctl); ctl.wasRunning = false; toast(_t('批量解析任务已取消')); }
    } catch (e) { if (ctl.alive()) { ctl.cancelBtn.disabled = false; toast(errMsg(e), 'error'); } }
  }

  /** @param {A} body @param {string} libID @param {number} boundSeq @param {((st: A) => void) | undefined} onFinished */
  function mountBatchModal(body, libID, boundSeq, onFinished) {
    const sig = getModalSignal();
    const ctl = {
      libID, sig, boundSeq, sse: null, wasRunning: false, stateEpoch: 0, onFinished,
      alive: () => Boolean(body && body.isConnected !== false && !(sig && sig.aborted) && (!state || Number(state.routeSeq || 0) === boundSeq)),
      startBtn: /** @type {HTMLButtonElement | null} */ ($('vc-batch-start')),
      cancelBtn: /** @type {HTMLButtonElement | null} */ ($('vc-batch-cancel')),
      forceEl: /** @type {HTMLInputElement | null} */ ($('vc-batch-force')),
      progressEl: $('vc-batch-progress'),
    };
    const c = $('vc-batch-close');
    if (c) c.onclick = () => closeModal();
    if (sig) sig.addEventListener('abort', () => stopBatch(ctl), { once: true });
    if (ctl.startBtn) ctl.startBtn.onclick = () => { void submitBatch(ctl, false); };
    if (ctl.cancelBtn) ctl.cancelBtn.onclick = () => { void cancelBatch(ctl); };
    void pollBatch(ctl);
  }

  /** @param {{ lib?: A, libID?: string, libName?: string, libByID?: Map<string, A> | null, onFinished?: (status: A) => void }} opts */
  function openLibraryVirtualChaptersParseModal(opts) {
    const lib = (opts && opts.lib) || null, libID = String((opts && opts.libID) || (lib && lib.id) || '').trim();
    if (!libID) return;
    const libName = String((opts && opts.libName) || (lib && lib.name) || libID);
    const isRemote = Boolean(lib && hasCloudArchiveCoverSource(lib, { libByID: opts && opts.libByID }));
    const boundSeq = state ? Number(state.routeSeq || 0) : 0;
    openModal({
      title: `${_t('批量解析合集包章节')} · ${libName}`, maxWidth: '540px',
      bodyHTML: `<p class="vc-batch-current">${esc(_t('仅读取 ZIP/CBZ 与非固实 RAR/CBR 目录头，识别多话合集并生成虚拟分话；跳过 PDF、EPUB 与已解析项。'))}</p>${isRemote ? `<div class="field-hint">${esc(_t('该书库含远程存储，解析目录头会产生远程流量，确认继续？'))}</div>` : ''}<label class="check-row"><input id="vc-batch-force" type="checkbox"><span>${esc(_t('强制重新解析全部归档'))}</span></label><div id="vc-batch-progress">${batchHTML({})}</div>`,
      footHTML: `${btn('btn-primary', 'id="vc-batch-start"', _t('开始解析'))}${btn('', 'id="vc-batch-cancel" hidden', _t('取消任务'))}${btn('', 'id="vc-batch-close"', _t('关闭'))}`,
      onMount: (b) => mountBatchModal(b, libID, boundSeq, opts && opts.onFinished),
    });
  }

  /** @param {A} target @param {A} st @param {string} sid @param {string} fallbackHTML @param {A[]} [books] @param {number} [readBooksCount] */
  function virtualPrimaryActionHTML(target, st, sid, fallbackHTML, books, readBooksCount) {
    const vt = resolveVirtualStartTarget(target, st, sid, books, readBooksCount);
    if (!vt) return fallbackHTML;
    return `<a href="${esc(vt.href)}" class="btn btn-primary btn-cta-read" title="${esc(vt.fullLabel)}"><span class="btn-part-fixed">▶\u00a0${esc(vt.prefix)}</span>${vt.middle ? `<span class="btn-part-ellipsis">${esc(vt.middle)}</span>` : ''}${vt.suffix ? `<span class="btn-part-fixed">${esc(vt.suffix)}</span>` : ''}</a>`;
  }

  /** @param {A} book @param {string} attrs @param {string} [cls] */
  const virtualParseActionButtonHTML = (book, attrs, cls = 'btn-sm') =>
    (isUnparsedVirtualCandidate(book) ? btn(cls, attrs, _t('解析包内章节')) : '');

  /** @param {A} opts */
  function tryRenderSingleVirtualPackSeries(opts) {
    if (!isSingleVirtualPackSeries(opts.books, opts.booksTotal)) return false;
    renderSinglePackVirtualChapters(Object.assign({}, opts, { pack: opts.books[0] }));
    return true;
  }

  /** @param {A} b @param {A} opts @param {(book: A) => string} fallback */
  const renderBookCardOrPackHTML = (b, opts, fallback) =>
    (b && b.isVirtualPack ? renderVirtualPackCardHTML(b, opts) : fallback(b));

  /** @param {A} b @param {A} opts @param {(book: A) => string} fallback */
  function renderBookRowOrPackHTML(b, opts, fallback) {
    const pack = Boolean(b && b.isVirtualPack), id = esc(b.id);
    const cls = `volume-row${opts && opts.isSelected ? ' is-selected' : ''}${pack ? ' vc-pack-row' : ''}`;
    return `<div class="${cls}" data-book-row="${id}"${pack ? ` data-vc-pack="${id}"` : ''}>${pack ? renderVirtualPackRowInnerHTML(b, opts) : fallback(b)}</div>`;
  }

  /** @param {A} root @param {A} opts */
  function bindSeriesVirtualChapterControls(root, opts) {
    if (!root || typeof root.querySelectorAll !== 'function') return;
    const byId = new Map((opts.books || []).map((b) => [String(b.id), b]));
    const openPack = (pid) => {
      const pack = pid ? byId.get(pid) : null;
      if (pack) openVirtualPackDrawer({ seriesID: opts.seriesID, pack, onMutated: opts.onMutated });
    };
    root.querySelectorAll('button[data-vc-open-pack]').forEach((el) => {
      el.onclick = () => openPack(el.getAttribute('data-vc-open-pack'));
    });
    root.querySelectorAll('.vc-pack-row[data-vc-pack]').forEach((row) => {
      row.onclick = (ev) => {
        const tgt = ev && ev.target;
        if (tgt && typeof tgt.closest === 'function' && tgt.closest('button,a,input,label')) return;
        openPack(row.getAttribute('data-vc-pack'));
      };
    });
    root.querySelectorAll('button[data-book-parse-vc]').forEach((el) => {
      el.onclick = () => {
        const bk = byId.get(String(el.getAttribute('data-book-parse-vc') || ''));
        if (bk) void parseSingleBookVirtualChapters(bk, { triggerBtn: el, isCurrent: opts.isCurrent, onParsed: opts.onMutated, onSingle: opts.onSingle || opts.onMutated });
      };
    });
  }

  /** @param {A} lib */
  const shelfContextParseVCItemHTML = (lib) =>
    (lib && !isRemoteMountProvider(lib.providerType)
      ? `<button type="button" class="action-menu-item" role="menuitem" data-shelf-ctx-act="parse-vc">${esc(_t('批量解析合集包章节'))}</button>` : '');

  /** @param {A} body @param {Map<string, A>} libByID */
  function bindAdminLibraryParseVCButtons(body, libByID) {
    if (!body || typeof body.querySelectorAll !== 'function') return;
    body.querySelectorAll('button[data-lib-parse-vc]').forEach((el) => {
      el.onclick = () => {
        const lid = String(el.getAttribute('data-lib-parse-vc') || '');
        openLibraryVirtualChaptersParseModal({ lib: libByID ? libByID.get(lid) || null : null, libID: lid, libName: el.getAttribute('data-lib-name') || '', libByID });
      };
    });
  }

  // <shard-exports>
  Object.assign(MA.shelf, {
    isSingleVirtualPackSeries, isUnparsedVirtualCandidate, resolveVirtualStartTarget,
    virtualPrimaryActionHTML, virtualParseActionButtonHTML, tryRenderSingleVirtualPackSeries,
    renderSinglePackVirtualChapters, renderVirtualPackRowInnerHTML, renderVirtualPackCardHTML,
    renderBookCardOrPackHTML, renderBookRowOrPackHTML, bindSeriesVirtualChapterControls,
    parseSingleBookVirtualChapters, openVirtualPackDrawer, openVirtualChapterFileNotice,
    downloadBookFileOrGuideParent,
  });
  Object.assign(MA.admin, {
    openLibraryVirtualChaptersParseModal, shelfContextParseVCItemHTML, bindAdminLibraryParseVCButtons,
  });
  // </shard-exports>
})(window.__MA_INTERNAL__);
