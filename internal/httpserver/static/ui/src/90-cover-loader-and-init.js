(function () {
  'use strict';

  // <shard-imports>
  /** @type {MangaAlphaInternal} */
  const MA = window.__MA_INTERNAL__;
  const { state } = MA;
  const {
    api, closeActionMenu, closeConfirmModal, closeModal, displayPref, ensureDisplayPrefs,
    esc, fmtTime, html, isAdminUser, mergedWorks, navigate, recoverUnauthorized,
    renderLogin, renderSetup, renderShell, resetDisplayPrefs, resetRouteAbortController,
    safeRedirectTarget, seriesCardHTML, stopPolling, teardownShelfObserver, toast,
  } = MA.core;
  const {
    homeContinueFetchSize, renderHome, renderHomeContinueHTML, renderLibraries,
    syncHomeSlotGrid, teardownHomeGridObserver,
    bumpCoverVersion, currentUserId, isSeriesPath, loadCoverVersion, renderSeriesDetail,
    syncCatalogRevision, renderBookDetail,
    renderAccountPage, renderCollectionDetail, renderCollections, renderHistory,
    renderKoboSend, renderPageFavorites, renderReadListDetail, renderReadLists,
  } = MA.shelf;
  const { renderAdmin, runAdminSubRender, renderAdminBangumi } = MA.admin;
  // </shard-imports>

  // --- AI Agent One-Click Authorization Page (/agent-auth/:requestID) ---

  async function renderAgentAuthPage(requestID) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const seq = typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0);
    const reqSeq = (state.agentAuthReqSeq = (state.agentAuthReqSeq || 0) + 1);
    const uid = state.auth?.userId || '';
    const isAgentAuthCurrent = (el) => {
      const curSeq = typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0);
      return curSeq === seq && reqSeq === state.agentAuthReqSeq && (state.auth?.userId || '') === uid && (!el || el.isConnected !== false);
    };
    if (!isAdminUser()) {
      document.title = _t('权限不足 · MangaAlpha');
      renderShell('account', `
        <div class="card" style="max-width:520px;margin:24px auto;text-align:center">
          <h2 style="margin:0 0 8px">${esc(_t('需要管理员权限'))}</h2>
          <p style="font-size:13px;color:var(--text-secondary);margin:0 0 16px">${esc(_t('AI Agent 管理授权仅限管理员账号批准。请切换为管理员账号后再访问此链接。'))}</p>
          <a href="/" data-nav class="btn btn-primary">${esc(_t('返回书架首页'))}</a>
        </div>`);
      return;
    }
    document.title = _t('AI Agent 授权确认 · MangaAlpha');
    renderShell('admin', `<div class="boot-splash" style="min-height:40vh"><div class="spinner"></div><p>${esc(_t('正在加载授权请求…'))}</p></div>`);
    const content = document.getElementById('page-content');
    if (!content) return;

    const copySafe = async (txt) => {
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

    try {
      const req = await api(`/admin/api/agent/auth-requests/${encodeURIComponent(requestID)}`);
      if (!isAgentAuthCurrent(content)) return;
      const isPending = req.status === 'pending';
      const defaultKeyName = `AI Agent · ${req.clientName || 'Assistant'}`;
      const accountKeyLink = `<a href="/account" data-nav style="color:var(--accent)">${esc(_t('「账号设置 → 我的 API Key」'))}</a>`;
      content.innerHTML = `
        <div class="card" style="max-width:560px;margin:24px auto">
          <div class="section-head" style="margin-bottom:10px">
            <h2 style="margin:0;font-size:20px">${esc(_t('AI Agent 授权确认'))}</h2>
            <span id="agent-auth-status-badge" class="badge ${req.status === 'approved' || req.status === 'consumed' ? 'badge-success' : req.status === 'rejected' ? 'badge-danger' : 'badge-accent'}">
              ${esc(req.status === 'pending' ? _t('等待批准') : req.status === 'approved' ? _t('已批准（等待 Agent 领取）') : req.status === 'consumed' ? _t('已批准并已被领取') : _t('已拒绝'))}
            </span>
          </div>
          <div style="padding:14px 16px;border-radius:10px;background:var(--bg-input);border:1px solid var(--border);text-align:center;margin-bottom:14px">
            <div style="font-size:12px;color:var(--text-muted);margin-bottom:4px">${esc(_t('安全核对码（请确认与 AI Agent 对话中展示的完全一致）'))}</div>
            <div style="font-size:28px;font-weight:800;letter-spacing:4px;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;color:var(--accent)">${esc(req.verificationCode)}</div>
          </div>
          <div style="display:grid;gap:6px;font-size:13px;color:var(--text-secondary);margin-bottom:14px">
            <div>${esc(_t('申请客户端：'))}<strong style="color:var(--text)">${esc(req.clientName)}</strong></div>
            <div>${esc(_t('申请用途：'))}<strong style="color:var(--text)">${esc(req.purpose)}</strong></div>
            <div>${_t('请求来源 IP：{ip} · 过期时间：{expires}', { ip: `<code>${esc(req.clientIp || '—')}</code>`, expires: esc(fmtTime(req.expiresAt)) })}</div>
          </div>
          <div style="font-size:12px;color:var(--text-muted);line-height:1.6;padding:8px 10px;border-radius:8px;background:var(--bg-input);border:1px solid var(--border);margin-bottom:14px">
            ${_t('批准后将自动签发一个专属 API Key 并一次性交付给该 AI Agent（不暴露你的登录密码）。你随时可以在 {link} 查看或吊销。', { link: accountKeyLink })}
          </div>
          ${isPending ? `
            <div class="field" style="margin-bottom:14px">
              <label>${esc(_t('API Key 备注名称（方便后续在「账号设置」识别与吊销）'))}</label>
              <input type="text" id="agent-auth-key-name" value="${esc(defaultKeyName)}" maxlength="80">
            </div>
            <div style="display:flex;flex-wrap:wrap;gap:10px;align-items:center">
              <button type="button" class="btn btn-primary" id="agent-auth-approve">${esc(_t('批准授权并签发 API Key'))}</button>
              <button type="button" class="btn" id="agent-auth-reject">${esc(_t('拒绝请求'))}</button>
              <a href="/admin?tab=bangumi" data-nav class="btn">${esc(_t('返回管理后台'))}</a>
            </div>
          ` : `
            <div style="display:flex;flex-wrap:wrap;gap:10px;align-items:center">
              <a href="/account" data-nav class="btn btn-primary">${esc(_t('查看 / 管理 API Key'))}</a>
              <a href="/admin?tab=bangumi" data-nav class="btn">${esc(_t('返回元数据刮削'))}</a>
            </div>
          `}
          <div id="agent-auth-result" style="margin-top:14px"></div>
        </div>
      `;

      if (isPending) {
        const approveBtn = document.getElementById('agent-auth-approve');
        const rejectBtn = document.getElementById('agent-auth-reject');
        const resultBox = document.getElementById('agent-auth-result');
        approveBtn.onclick = async () => {
          approveBtn.disabled = true;
          rejectBtn.disabled = true;
          const keyName = (document.getElementById('agent-auth-key-name')?.value || '').trim() || defaultKeyName;
          try {
            const res = await api(`/admin/api/agent/auth-requests/${encodeURIComponent(requestID)}/approve`, {
              method: 'POST',
              body: { keyName },
            });
            if (!isAgentAuthCurrent(content)) return;
            toast(_t('已批准授权并签发 API Key'));
            const stBadge = document.getElementById('agent-auth-status-badge');
            if (stBadge) {
              stBadge.className = 'badge badge-success';
              stBadge.textContent = _t('已批准（等待 Agent 领取）');
            }
            if (resultBox) {
              resultBox.innerHTML = `
                <div style="padding:12px 14px;border-radius:10px;background:var(--success-soft);border:1px solid var(--success)">
                  <div style="font-size:13px;font-weight:700;color:var(--success);margin-bottom:6px">${esc(_t('✅ 授权已批准！支持自动轮询的 AI Agent 正在自动领取密钥并开始匹配。'))}</div>
                  <div style="font-size:12px;color:var(--text-secondary);margin-bottom:8px">${esc(_t('如果你的 Agent 处于纯网页对话环境不支持自动轮询，也可点击下方按钮手动复制密钥发回对话（此完整密钥仅显示一次）：'))}</div>
                  <div style="display:flex;flex-wrap:wrap;gap:8px;align-items:center">
                    <code class="code-box" style="flex:1;min-width:200px;margin:0;user-select:all">${esc(res.key)}</code>
                    <button type="button" class="btn btn-sm btn-primary" id="agent-auth-copy-key">${esc(_t('复制密钥'))}</button>
                  </div>
                  <div style="margin-top:10px;font-size:12px">
                    <a href="/account" data-nav style="color:var(--accent)">${esc(_t('前往「账号设置」查看 / 随时吊销 →'))}</a>
                  </div>
                </div>`;
              const copyBtn = document.getElementById('agent-auth-copy-key');
              if (copyBtn) {
                copyBtn.onclick = async () => {
                  const ok = await copySafe(res.key);
                  toast(ok ? _t('已复制 API Key') : _t('请手动选中复制'), ok ? 'info' : 'error');
                };
              }
            }
          } catch (err) {
            if (!isAgentAuthCurrent(content)) return;
            toast(err.message || _t('批准失败'), 'error');
            approveBtn.disabled = false;
            rejectBtn.disabled = false;
          }
        };
        rejectBtn.onclick = async () => {
          approveBtn.disabled = true;
          rejectBtn.disabled = true;
          try {
            await api(`/admin/api/agent/auth-requests/${encodeURIComponent(requestID)}/reject`, { method: 'POST' });
            if (!isAgentAuthCurrent(content)) return;
            toast(_t('已拒绝该授权请求'));
            renderAgentAuthPage(requestID);
          } catch (err) {
            if (!isAgentAuthCurrent(content)) return;
            toast(err.message || _t('操作失败'), 'error');
            approveBtn.disabled = false;
            rejectBtn.disabled = false;
          }
        };
      }
    } catch (err) {
      if (!isAgentAuthCurrent(content)) return;
      content.innerHTML = `
        <div class="card" style="max-width:520px;margin:24px auto;text-align:center">
          <h2 style="margin:0 0 8px">${esc(_t('授权请求不可用'))}</h2>
          <p style="font-size:13px;color:var(--text-secondary);margin:0 0 16px">${esc(err.message || _t('授权请求不存在或已过期，请让 AI Agent 重新发起申请。'))}</p>
          <a href="/account" data-nav class="btn btn-primary">${esc(_t('前往「账号设置」'))}</a>
          <a href="/admin?tab=bangumi" data-nav class="btn" style="margin-left:8px">${esc(_t('返回元数据刮削'))}</a>
        </div>`;
    }
  }

  window.addEventListener('message', (event) => {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    if (event.origin !== location.origin) return;
    const data = event.data;
    if (!data) return;
    if (data.type === 'MANGAALPHA_USERSCRIPT_PAIRED' && data.ok) {
      toast(_t('油猴脚本已自动接收并保存专属 Key'));
      const stEl = document.getElementById('bgm-us-status');
      if (stEl) {
        stEl.innerHTML = `<span style="color:var(--success)">${esc(_t('✅ 油猴脚本已成功保存服务器地址与专属 Key，现在打开任意 Bangumi 条目页即可生效。'))}</span>`;
      }
      return;
    }
    if (data.type !== 'MANGAALPHA_BGM_OAUTH_DONE') return;
    const fallbackToast = data.ok ? _t('Bangumi OAuth 授权成功') : _t('Bangumi OAuth 授权失败');
    const oauthToast = typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.localizeCallbackMessage === 'function'
      ? MA.i18n.localizeCallbackMessage(data, fallbackToast)
      : (data.message || fallbackToast);
    toast(oauthToast, data.ok ? 'ok' : 'error');
    if (location.pathname === '/account' || location.pathname === '/account/') {
      renderAccountPage();
      return;
    }
    const target = state.bgmOAuthRefreshTarget || document.getElementById('admin-tab-body');
    if (target && state.adminTab === 'bangumi') {
      if (typeof runAdminSubRender === 'function') {
        void runAdminSubRender('bangumi', target, () => renderAdminBangumi(target));
      } else {
        renderAdminBangumi(target).catch((err) => {
          if (err && err.name !== 'AbortError' && !err.recovered) toast(err.message || _t('刷新失败'), 'error');
        });
      }
    }
  });

  const coverRetryDelays = [600, 1000, 1600, 2500, 3500, 5000];
  const COVER_WARM_MAX_CONCURRENCY_H1 = 4;
  const COVER_WARM_MAX_CONCURRENCY_H2 = 8;
  const coverRetries = new WeakMap();
  const coverEmptySrcs = new WeakMap();
  const coverActiveRetries = new Set();
  const coverWarmQueue = [];
  const coverWarmActive = new Set();

  function coverWarmMaxConcurrency() {
    const nav = typeof performance !== 'undefined' && typeof performance.getEntriesByType === 'function' ? performance.getEntriesByType('navigation')?.[0] : null;
    const proto = String(nav && nav.nextHopProtocol || '').toLowerCase();
    return (proto === 'h2' || proto === 'h3' || proto.startsWith('h3-')) ? COVER_WARM_MAX_CONCURRENCY_H2 : COVER_WARM_MAX_CONCURRENCY_H1;
  }

  function findCoverWarmFrame(img) {
    if (!img) return null;
    return (typeof img.closest === 'function' && img.closest('.poster-thumb, .continue-thumb, .detail-cover, .history-cover, .org-header-cover')) || img.parentElement || null;
  }

  function setCoverWarmingClass(img, active) {
    if (!img) return;
    img.classList?.toggle('cover-warming', Boolean(active));
    findCoverWarmFrame(img)?.classList?.toggle('cover-warming-frame', Boolean(active));
  }

  function parseCoverRetryAfterMs(resp, fallbackMs, attempt) {
    const headers = resp && resp.headers && typeof resp.headers.get === 'function' ? resp.headers : null;
    const raw = headers ? headers.get('Retry-After') : null;
    if (raw != null && String(raw).trim() !== '') {
      const secs = Number(String(raw).trim());
      if (Number.isFinite(secs) && secs >= 0) {
        if (attempt === 1 && secs <= 1 && headers.get('X-FK115-Cover-Status') === 'warming') return Math.min(fallbackMs, coverRetryDelays[0]);
        return Math.max(fallbackMs, Math.min(10000, Math.round(secs * 1000)));
      }
    }
    return fallbackMs;
  }

  function isCoverRetryValid(retry) {
    if (!retry || retry.cancelled) return false;
    const img = retry.img;
    if (!img || !img.isConnected || img.src !== retry.src) return false;
    if (retry.owner !== null && retry.owner !== currentUserId()) return false;
    return coverRetries.get(img) === retry;
  }

  function clearCoverRetry(img, retry) {
    if (!retry) return;
    retry.cancelled = true;
    if (retry.timer != null) { clearTimeout(retry.timer); retry.timer = null; }
    if (retry.controller) { try { retry.controller.abort(); } catch (_) {} retry.controller = null; }
    if (retry.queued) {
      const idx = coverWarmQueue.indexOf(retry);
      if (idx >= 0) coverWarmQueue.splice(idx, 1);
      retry.queued = false;
    }
    if (retry.inFlight) { retry.inFlight = false; coverWarmActive.delete(retry); }
    if (retry.objectUrl) {
      if (typeof URL !== 'undefined' && typeof URL.revokeObjectURL === 'function') { try { URL.revokeObjectURL(retry.objectUrl); } catch (_) {} }
      retry.objectUrl = '';
    }
    coverActiveRetries.delete(retry);
    if (img && coverRetries.get(img) === retry) coverRetries.delete(img);
    setCoverWarmingClass(img, false);
  }

  function abortCoverWarmers() {
    for (const retry of Array.from(coverActiveRetries)) {
      clearCoverRetry(retry.img, retry);
    }
    coverWarmQueue.length = 0;
    coverWarmActive.clear();
    coverActiveRetries.clear();
  }

  function applyCoverFallback(img, retry) {
    if (!img || !retry) return;
    clearCoverRetry(img, retry);
    if (img.classList) img.classList.add('cover-empty');
    if (img.src) coverEmptySrcs.set(img, img.src);
  }

  function scheduleCoverWarm(retry, delayMs) {
    if (!isCoverRetryValid(retry)) {
      clearCoverRetry(retry.img, retry);
      return;
    }
    retry.timer = setTimeout(() => {
      retry.timer = null;
      if (!isCoverRetryValid(retry)) {
        clearCoverRetry(retry.img, retry);
        return;
      }
      enqueueCoverWarm(retry);
    }, delayMs);
  }

  function enqueueCoverWarm(retry) {
    if (!isCoverRetryValid(retry) || retry.queued || retry.inFlight) return;
    retry.queued = true;
    coverWarmQueue.push(retry);
    drainCoverWarmQueue();
  }

  function drainCoverWarmQueue() {
    const cap = coverWarmMaxConcurrency();
    while (coverWarmActive.size < cap && coverWarmQueue.length > 0) {
      const retry = coverWarmQueue.shift();
      retry.queued = false;
      if (!isCoverRetryValid(retry)) {
        clearCoverRetry(retry.img, retry);
        continue;
      }
      retry.inFlight = true;
      coverWarmActive.add(retry);
      void probeCover(retry);
    }
  }

  async function probeCover(retry) {
    const releaseSlot = () => {
      retry.controller = null;
      if (retry.inFlight) {
        retry.inFlight = false;
        coverWarmActive.delete(retry);
      }
      drainCoverWarmQueue();
    };
    if (!isCoverRetryValid(retry)) {
      clearCoverRetry(retry.img, retry);
      releaseSlot();
      return;
    }
    if (typeof fetch !== 'function') {
      releaseSlot();
      applyCoverFallback(retry.img, retry);
      return;
    }
    retry.attempt += 1;
    const controller = typeof AbortController === 'function' ? new AbortController() : null;
    retry.controller = controller;
    let resp;
    try {
      resp = await fetch(
        retry.cleanUrl,
        controller ? { credentials: 'same-origin', signal: controller.signal } : { credentials: 'same-origin' },
      );
    } catch (_) {
      const aborted = Boolean(retry.cancelled || controller?.signal?.aborted || !isCoverRetryValid(retry));
      releaseSlot();
      if (aborted) clearCoverRetry(retry.img, retry);
      else applyCoverFallback(retry.img, retry);
      return;
    }
    if (retry.cancelled || controller?.signal?.aborted || !isCoverRetryValid(retry)) {
      releaseSlot();
      clearCoverRetry(retry.img, retry);
      return;
    }
    if (resp && resp.status === 200) {
      if (typeof resp.blob === 'function' && typeof URL !== 'undefined' && typeof URL.createObjectURL === 'function') {
        let blob;
        try {
          blob = await resp.blob();
        } catch (_) {
          releaseSlot();
          if (isCoverRetryValid(retry)) applyCoverFallback(retry.img, retry);
          else clearCoverRetry(retry.img, retry);
          return;
        }
        releaseSlot();
        if (!isCoverRetryValid(retry)) {
          clearCoverRetry(retry.img, retry);
          return;
        }
        const objUrl = URL.createObjectURL(blob);
        retry.objectUrl = objUrl;
        retry.applied = true;
        retry.img.src = objUrl;
        retry.src = retry.img.src;
        return;
      }
      releaseSlot();
      if (!isCoverRetryValid(retry)) {
        clearCoverRetry(retry.img, retry);
        return;
      }
      if (typeof retry.img.removeAttribute === 'function') retry.img.removeAttribute('src');
      retry.applied = true;
      retry.img.src = retry.cleanUrl;
      retry.src = retry.img.src;
      return;
    }
    if (resp && resp.status === 503) {
      releaseSlot();
      if (!isCoverRetryValid(retry)) {
        clearCoverRetry(retry.img, retry);
        return;
      }
      if (retry.attempt >= coverRetryDelays.length) {
        applyCoverFallback(retry.img, retry);
        return;
      }
      const nextDelay = parseCoverRetryAfterMs(resp, coverRetryDelays[retry.attempt], retry.attempt);
      scheduleCoverWarm(retry, nextDelay);
      return;
    }
    releaseSlot();
    if (isCoverRetryValid(retry)) applyCoverFallback(retry.img, retry);
    else clearCoverRetry(retry.img, retry);
  }

  function handleCoverEvent({ target: img, type }) {
    if (!img || img.tagName !== 'IMG') return;
    let retry = coverRetries.get(img);
    if (type === 'load') {
      coverEmptySrcs.delete(img);
      if (img.classList) img.classList.remove('cover-empty');
      if (retry) clearCoverRetry(img, retry);
      return;
    }
    if (retry && (retry.src !== img.src || retry.fallback)) {
      clearCoverRetry(img, retry);
      retry = undefined;
    }
    if (type !== 'error' || !img.isConnected || !img.src) return;
    if (coverEmptySrcs.get(img) === img.src) {
      if (retry) clearCoverRetry(img, retry);
      return;
    }
    if (coverEmptySrcs.has(img)) {
      coverEmptySrcs.delete(img);
      if (img.classList) img.classList.remove('cover-empty');
    }

    if (retry && retry.applied) {
      applyCoverFallback(img, retry);
      return;
    }

    let url;
    try {
      url = new URL(img.src);
    } catch (_) {
      if (retry) clearCoverRetry(img, retry);
      return;
    }
    const owner = url.searchParams.get('u');
    if (owner !== null && owner !== currentUserId()) {
      if (retry) clearCoverRetry(img, retry);
      return;
    }
    if (retry && (retry.timer != null || retry.queued || retry.inFlight)) return;
    if (url.origin !== location.origin || !/^\/api\/v1\/(series|books|collections|readlists)\/[^/]+\/thumbnail$/.test(url.pathname) ||
        url.searchParams.get('defer') !== '1') return;

    if (!retry) {
      retry = {
        img,
        cleanUrl: url.href,
        src: img.src,
        owner,
        attempt: 0,
        timer: null,
        controller: null,
        queued: false,
        inFlight: false,
        fallback: false,
        applied: false,
        cancelled: false,
        objectUrl: '',
      };
      coverRetries.set(img, retry);
      coverActiveRetries.add(retry);
      setCoverWarmingClass(img, true);
    }
    scheduleCoverWarm(retry, coverRetryDelays[0]);
  }

  document.addEventListener('error', handleCoverEvent, true);
  document.addEventListener('load', handleCoverEvent, true);

  // --- Reader Return Silent Refresh ---

  let readerReturnSeq = 0;
  let readerReturnRecheckTimer = null;

  function isAccessRevokedError(err) {
    return Boolean(err && (err.status === 403 || err.status === 404 ||
      err.code === 'FORBIDDEN' || err.code === 'NOT_FOUND'));
  }

  function libraryIdSetChanged(previous, next) {
    const prev = Array.isArray(previous)
      ? previous.map((lib) => String(lib && lib.id)).sort() : [];
    const curr = Array.isArray(next)
      ? next.map((lib) => String(lib && lib.id)).sort() : [];
    if (prev.length !== curr.length) return true;
    return curr.some((id, index) => id !== prev[index]);
  }

  const PENDING_PROGRESS_PREFIX = 'fk115_reader_pending_progress_v1:';
  const PENDING_WRITER_PREFIX = 'fk115_reader_progress_writer_v1:';
  const CANONICAL_TSID_RE = /^[0-9A-HJKMNP-TV-Z]{13}$/;
  const PENDING_MAX = 50;
  const PENDING_GRACE_MS = 500;
  const PENDING_BEACON_BADGE_GRACE_MS = 1500;
  const PENDING_SERVER_BASELINE_TOLERANCE_MS = 1000;
  const PENDING_SERVER_NEWER_TOLERANCE_MS = 2000;
  const PENDING_MAX_SAFE_DATE_MS = 8.64e15;
  const pendingInFlight = new Map();
  let pendingGraceTimer = null;

  function isSafePendingDateMs(ms) {
    return Number.isFinite(ms) && ms > 0 && ms <= PENDING_MAX_SAFE_DATE_MS;
  }

  function pendingProgressStorageKey(uid) {
    return uid ? `${PENDING_PROGRESS_PREFIX}${encodeURIComponent(String(uid))}` : '';
  }

  function isValidPendingRecord(r, bid) {
    return Boolean(
      r && typeof r === 'object' && !Array.isArray(r) &&
      typeof r.bookId === 'string' && r.bookId && (bid === undefined || r.bookId === bid) &&
      typeof r.seriesId === 'string' && typeof r.writerId === 'string' && /^[a-f0-9]{32}$/i.test(r.writerId) &&
      Number.isSafeInteger(r.sequence) && r.sequence > 0 && typeof r.completed === 'boolean' &&
      (r.deleted ? r.page === 0 : (Number.isSafeInteger(r.page) && r.page > 0)),
    );
  }

  function writePendingProgressMap(uid, map) {
    const key = pendingProgressStorageKey(uid);
    if (!key || typeof localStorage === 'undefined') return;
    const entries = Object.entries(map || {}).filter(([bid, r]) => isValidPendingRecord(r, bid));
    try {
      if (!entries.length) {
        if (typeof localStorage.removeItem === 'function') localStorage.removeItem(key);
        else localStorage.setItem?.(key, '{}');
        return;
      }
      if (entries.length > PENDING_MAX) {
        entries.sort(([, a], [, b]) => (Number(b.updatedAt || 0) - Number(a.updatedAt || 0)) || (b.sequence - a.sequence));
        entries.length = PENDING_MAX;
      }
      localStorage.setItem?.(key, JSON.stringify(Object.fromEntries(entries)));
    } catch (_) {}
  }

  function readPendingProgressMap(uid = currentUserId()) {
    const key = pendingProgressStorageKey(uid);
    if (!key) return {};
    const out = {};
    try {
      const parsed = typeof localStorage !== 'undefined' ? JSON.parse(localStorage.getItem?.(key) || 'null') : null;
      if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
        for (const [bid, r] of Object.entries(parsed)) {
          if (isValidPendingRecord(r, bid)) out[bid] = { ...r, writerId: r.writerId.toLowerCase() };
        }
      }
    } catch (_) {}
    if (typeof sessionStorage !== 'undefined') {
      const pfx = `${key}:`;
      try {
        const keys = typeof sessionStorage.key === 'function'
          ? Array.from({ length: sessionStorage.length || 0 }, (_, i) => sessionStorage.key(i))
          : Object.keys(sessionStorage);
        let migrated = false;
        let writer = '';
        for (const k of keys) {
          if (!k || !k.startsWith(pfx)) continue;
          try {
            const leg = JSON.parse(sessionStorage.getItem(k) || 'null');
            const bookId = decodeURIComponent(k.slice(pfx.length));
            const p = leg?.payload;
            if (bookId && Number.isSafeInteger(leg?.sequence) && leg.sequence > 0 &&
              (p === null || (p && Number.isSafeInteger(p.page) && p.page > 0 && typeof p.completed === 'boolean'))) {
              if (!writer) {
                const swRaw = sessionStorage.getItem?.(`${PENDING_WRITER_PREFIX}${encodeURIComponent(String(uid))}`) || '';
                let parsedWriter = '';
                if (/^[a-f0-9]{32}$/i.test(swRaw)) {
                  parsedWriter = swRaw;
                } else if (swRaw) {
                  try {
                    const swObj = JSON.parse(swRaw);
                    if (typeof swObj?.id === 'string' && /^[a-f0-9]{32}$/i.test(swObj.id)) parsedWriter = swObj.id;
                  } catch (_) {}
                }
                writer = (parsedWriter || Array.from({ length: 32 }, () => Math.floor(Math.random() * 16).toString(16)).join('')).toLowerCase();
              }
              if (!out[bookId] || out[bookId].sequence < leg.sequence) {
                out[bookId] = {
                  bookId,
                  seriesId: '',
                  page: p ? p.page : 0,
                  totalPages: 0,
                  completed: Boolean(p?.completed),
                  writerId: writer,
                  sequence: leg.sequence,
                  updatedAt: Number(leg.updatedAt) || Date.now(),
                  ...(p === null ? { deleted: true } : {}),
                };
                migrated = true;
              }
            }
          } catch (_) {}
          sessionStorage.removeItem?.(k);
        }
        if (migrated) writePendingProgressMap(uid, out);
      } catch (_) {}
    }
    return out;
  }

  function serverProgressMatchesPending(rp, p) {
    if (!p) return true;
    if (p.deleted) return !rp || (!rp.completed && !(Number(rp.page) > 0));
    return Boolean(rp && Number(rp.page || 0) === p.page && Boolean(rp.completed) === p.completed);
  }

  function parsePendingTimestampMs(raw) {
    if (typeof raw !== 'string') return 0;
    const trimmed = raw.trim();
    if (!trimmed) return 0;
    const ms = Date.parse(trimmed);
    return Number.isFinite(ms) ? ms : 0;
  }

  function serverProgressTimestampMs(rp) {
    if (!rp || typeof rp !== 'object') return 0;
    const raw = rp.lastModified || rp.readDate || '';
    return parsePendingTimestampMs(raw);
  }

  function isServerProgressNewerThanPending(rp, p) {
    if (!p || !rp) return false;
    const serverMs = serverProgressTimestampMs(rp);
    if (!(serverMs > 0)) return false;
    const baselineMs = parsePendingTimestampMs(p.serverBaselineUpdatedAt);
    if (baselineMs > 0) {
      return serverMs > baselineMs + PENDING_SERVER_BASELINE_TOLERANCE_MS;
    }
    const pendingMs = Number(p.updatedAt || 0);
    if (!(pendingMs > 0)) return false;
    const clockOffsetMs = typeof p.serverClockOffsetMs === 'number' && Number.isFinite(p.serverClockOffsetMs)
      ? p.serverClockOffsetMs : 0;
    const adjustedUpdatedAt = pendingMs + clockOffsetMs;
    return serverMs > adjustedUpdatedAt + PENDING_SERVER_NEWER_TOLERANCE_MS;
  }

  function isPendingInBeaconGrace(p, now = Date.now()) {
    if (!p) return false;
    const queuedAt = Number(p.beaconQueuedAt || 0);
    return queuedAt > 0 && now - queuedAt >= 0 && now - queuedAt < PENDING_BEACON_BADGE_GRACE_MS;
  }

  function mergePendingBookProgress(book, uid = currentUserId()) {
    if (!book?.id) return book;
    const bookId = String(book.id);
    const p = readPendingProgressMap(uid)[bookId];
    if (!p) return book;
    if (serverProgressMatchesPending(book.readProgress, p) || isServerProgressNewerThanPending(book.readProgress, p)) {
      removePendingIfUnchanged(uid, bookId, p.writerId, p.sequence);
      return book;
    }
    const suppressPendingBadge = isPendingInBeaconGrace(p);
    if (p.deleted) {
      return suppressPendingBadge
        ? { ...book, readProgress: null, _pendingMerged: true }
        : { ...book, readProgress: null, _pendingSync: true, _pendingMerged: true };
    }
    const totalPages = Number(book.media?.pagesCount || p.totalPages || 0);
    const rawReadDateMs = Number(p.updatedAt);
    const merged = {
      ...book,
      ...(totalPages > 0 && !book.media?.pagesCount ? { media: { ...(book.media || {}), pagesCount: totalPages } } : {}),
      readProgress: {
        ...(book.readProgress || {}),
        page: p.page,
        completed: p.completed,
        readDate: new Date(isSafePendingDateMs(rawReadDateMs) ? rawReadDateMs : Date.now()).toISOString(),
      },
      _pendingMerged: true,
    };
    if (!suppressPendingBadge) merged._pendingSync = true;
    return merged;
  }

  function pendingSeriesCardOverlay(s, uid = currentUserId()) {
    if (!s?.id) return null;
    const list = Object.values(readPendingProgressMap(uid)).filter((r) => r?.seriesId === String(s.id));
    if (!list.length) return null;
    const total = Number(s.booksCount || 0);
    let read = Number(s.booksReadCount || 0);
    let unread = Number(s.booksUnreadCount || 0);
    if (total === 1) {
      list.sort((a, b) => (Number(b.updatedAt || 0) - Number(a.updatedAt || 0)) || (b.sequence - a.sequence));
      read = (!list[0].deleted && list[0].completed) ? 1 : 0;
      unread = 1 - read;
    } else if (total > 1) {
      const done = list.filter((r) => !r.deleted && r.completed).length;
      if (done > 0 && read < done) {
        read = Math.min(total, done);
        unread = Math.max(0, total - read);
      }
    }
    return { unread, read, hasPending: list.some((r) => !isPendingInBeaconGrace(r)) };
  }

  function mergePendingSeriesDetailTarget(seriesID, books, rawBooks, startTarget, readBooksCount, booksTotal, hasMoreBooks) {
    if (!Array.isArray(books) || !books.some((b) => b?._pendingSync || b?._pendingMerged)) return { startTarget, readBooksCount };
    const pMap = readPendingProgressMap(currentUserId());
    let delta = 0;
    for (let i = 0; i < books.length; i += 1) {
      if (Boolean(books[i]?.readProgress?.completed) !== Boolean(rawBooks[i]?.readProgress?.completed)) {
        delta += books[i]?.readProgress?.completed ? 1 : -1;
      }
    }
    const nextRead = !hasMoreBooks
      ? books.filter((b) => b?.readProgress?.completed).length
      : Math.max(0, Math.min(Number(booksTotal || books.length), Number(readBooksCount || 0) + delta));
    const pendingBooks = books.filter((b) => (b?._pendingSync || b?._pendingMerged) && pMap[String(b.id)])
      .sort((a, b) => (Number(pMap[String(b.id)].updatedAt || 0) - Number(pMap[String(a.id)].updatedAt || 0)) || (pMap[String(b.id)].sequence - pMap[String(a.id)].sequence));
    if (!pendingBooks.length) return { startTarget, readBooksCount: nextRead };
    const latest = pendingBooks[0];
    const rec = pMap[String(latest.id)];
    const label = (b) => b.metadata?.title || b.name || '';
    const inProg = (!rec.deleted && latest.readProgress && !latest.readProgress.completed && Number(latest.readProgress.page) > 0)
      ? latest
      : books.find((b) => b?.readProgress && !b.readProgress.completed && Number(b.readProgress.page) > 0);
    let nextTarget = startTarget;
    if (inProg) {
      nextTarget = { bookId: inProg.id, bookName: label(inProg), page: Number(inProg.readProgress.page), completed: false, inProgress: true };
    } else {
      const nextUnread = books.slice(Math.max(0, books.indexOf(latest))).find((b) => b && !b.readProgress?.completed)
        || books.find((b) => b && !b.readProgress?.completed);
      if (nextUnread) {
        nextTarget = { bookId: nextUnread.id, bookName: label(nextUnread), page: 1, completed: false, inProgress: false };
      } else if (books.length && !hasMoreBooks) {
        nextTarget = { bookId: books[0].id, bookName: label(books[0]), page: 1, completed: true, inProgress: false };
      }
    }
    return { startTarget: nextTarget, readBooksCount: nextRead };
  }

  function syncPendingProgressBadgesInDom(uid = currentUserId()) {
    if (typeof document === 'undefined' || typeof document.querySelectorAll !== 'function') return;
    const pMap = uid ? readPendingProgressMap(uid) : {};
    const now = Date.now();
    const pSeries = new Set(Object.values(pMap).filter((r) => r && !isPendingInBeaconGrace(r, now)).map((r) => r.seriesId).filter(Boolean));
    const drop = (el) => (el.parentNode?.removeChild ? el.parentNode.removeChild(el) : el.remove?.());
    document.querySelectorAll('[data-pending-sync-book]').forEach((el) => {
      const bid = el.getAttribute?.('data-pending-sync-book');
      if (!bid || !pMap[bid] || isPendingInBeaconGrace(pMap[bid], now)) drop(el);
    });
    document.querySelectorAll('[data-pending-sync-series]').forEach((el) => {
      const sid = el.getAttribute?.('data-pending-sync-series');
      if (!sid || !pSeries.has(sid)) drop(el);
    });
  }

  function clearPendingProgress(uid, { bookIds = [], seriesId = '' } = {}) {
    const id = uid ? String(uid) : currentUserId();
    if (!id) return;
    const bSet = new Set(bookIds.map((x) => String(x || '')).filter(Boolean));
    const map = readPendingProgressMap(id);
    let changed = false;
    for (const [bid, rec] of Object.entries(map)) {
      if (bSet.has(bid) || (seriesId && rec?.seriesId === String(seriesId))) {
        delete map[bid];
        changed = true;
      }
    }
    if (changed) writePendingProgressMap(id, map);
    if (typeof sessionStorage !== 'undefined' && typeof sessionStorage.removeItem === 'function') {
      const pfx = `${pendingProgressStorageKey(id)}:`;
      bSet.forEach((bid) => {
        try { sessionStorage.removeItem(pfx + encodeURIComponent(bid)); } catch (_) {}
      });
    }
    syncPendingProgressBadgesInDom(id);
  }

  function clearPendingProgressForBook(uid, bookId) { clearPendingProgress(uid, { bookIds: [bookId] }); }
  function clearPendingProgressForBooks(uid, bookIds) { clearPendingProgress(uid, { bookIds }); }
  function clearPendingProgressForSeries(uid, seriesId, bookIds = []) { clearPendingProgress(uid, { bookIds, seriesId }); }

  function removePendingIfUnchanged(uid, bookId, writerId, sequence) {
    const map = readPendingProgressMap(uid);
    const cur = map[bookId];
    if (!cur || cur.writerId !== String(writerId || '').toLowerCase() || cur.sequence > Number(sequence || 0)) return false;
    delete map[bookId];
    writePendingProgressMap(uid, map);
    syncPendingProgressBadgesInDom(uid);
    return true;
  }

  function isCanonicalTSID(id) {
    return typeof id === 'string' && CANONICAL_TSID_RE.test(id);
  }

  function hasLegacyPendingProgressKeys(uid = currentUserId()) {
    if (!uid) return false;
    const map = readPendingProgressMap(uid);
    const keys = Object.keys(map);
    for (let i = 0; i < keys.length; i += 1) {
      const bid = keys[i];
      const rec = map[bid];
      if (!isCanonicalTSID(bid) || (rec && rec.seriesId && !isCanonicalTSID(rec.seriesId))) {
        return true;
      }
    }
    return false;
  }

  async function replayPendingProgressQueue({ immediate = false, skipReturnRefresh = false } = {}) {
    const uid = currentUserId();
    if (!uid || !state?.auth?.authenticated) return 0;
    if (typeof navigator !== 'undefined' && navigator.onLine === false) return 0;
    const recs = Object.values(readPendingProgressMap(uid))
      .filter((r) => r?.bookId)
      .sort((a, b) => (Number(a.updatedAt || 0) - Number(b.updatedAt || 0)) || (a.sequence - b.sequence));
    if (!recs.length) return 0;
    const now = Date.now();
    let minDelay = 0;
    const ready = recs.filter((r) => {
      const hasBeacon = Number(r.beaconQueuedAt) > 0;
      const graceMs = hasBeacon ? PENDING_BEACON_BADGE_GRACE_MS : PENDING_GRACE_MS;
      const refTime = hasBeacon ? Number(r.beaconQueuedAt) : Number(r.updatedAt);
      const age = refTime > 0 ? now - refTime : graceMs;
      if (!immediate && age >= 0 && age < graceMs) {
        const w = graceMs - age;
        if (!minDelay || w < minDelay) minDelay = w;
        return false;
      }
      return true;
    });
    if (minDelay > 0 && typeof setTimeout === 'function') {
      if (pendingGraceTimer !== null && typeof clearTimeout === 'function') clearTimeout(pendingGraceTimer);
      pendingGraceTimer = setTimeout(() => {
        pendingGraceTimer = null;
        if (currentUserId() === uid) void replayPendingProgressQueue({ immediate: true });
      }, minDelay);
    }
    let synced = 0;
    let lastRec = null;
    for (const r of ready) {
      if (currentUserId() !== uid || !state.auth?.authenticated) break;
      const key = `${uid}:${r.bookId}`;
      if (pendingInFlight.get(key)) {
        await pendingInFlight.get(key);
        continue;
      }
      const job = (async () => {
        const headers = { 'X-FK115-User-Id': uid, 'X-FK115-Progress-Order': `${r.writerId}:${r.sequence}` };
        if (parsePendingTimestampMs(r.serverBaselineUpdatedAt) > 0) {
          headers['X-FK115-Progress-Baseline-Updated-At'] = String(r.serverBaselineUpdatedAt).trim();
        }
        if (Number(r.updatedAt) > 0) {
          const clockOffsetMs = typeof r.serverClockOffsetMs === 'number' && Number.isFinite(r.serverClockOffsetMs)
            ? r.serverClockOffsetMs : 0;
          const calibratedMs = Number(r.updatedAt) + clockOffsetMs;
          if (isSafePendingDateMs(calibratedMs)) {
            headers['X-FK115-Progress-Client-Updated-At'] = new Date(calibratedMs).toISOString();
          }
        }
        try {
          await api(`/api/v1/books/${encodeURIComponent(r.bookId)}/read-progress`, r.deleted
            ? { method: 'DELETE', headers }
            : { method: 'PATCH', body: { page: r.page, completed: Boolean(r.completed) }, headers });
          if (currentUserId() === uid) {
            removePendingIfUnchanged(uid, r.bookId, r.writerId, r.sequence);
            synced += 1;
            lastRec = r;
          }
        } catch (err) {
          if (err?.status === 404 || err?.status === 400) removePendingIfUnchanged(uid, r.bookId, r.writerId, r.sequence);
          else if (err?.status === 401 || err?.status === 403 || err?.recovered) throw err;
        }
      })();
      const settled = job.finally(() => {
        if (pendingInFlight.get(key) === settled) pendingInFlight.delete(key);
      });
      pendingInFlight.set(key, settled);
      try {
        await settled;
      } catch (_) {
        break;
      }
    }
    if (synced > 0 && !skipReturnRefresh && currentUserId() === uid && typeof handleReaderReturn === 'function') {
      syncPendingProgressBadgesInDom(uid);
      if (lastRec) void handleReaderReturn({ userId: uid, seriesId: lastRec.seriesId || '', bookId: lastRec.bookId || '' }, { skipReplay: true });
    }
    return synced;
  }

  function flushPendingProgress(opts = {}) {
    return replayPendingProgressQueue({ immediate: true, ...(opts || {}) });
  }

  function patchSeriesCardProgress(cardEl, seriesObj) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    if (!cardEl || !seriesObj) return;
    const thumb = cardEl.querySelector('.poster-thumb');
    if (!thumb) return;
    const removeEl = (el) => {
      if (!el) return;
      if (el.parentNode && typeof el.parentNode.removeChild === 'function') {
        el.parentNode.removeChild(el);
      } else if (typeof el.remove === 'function') {
        el.remove();
      }
    };
    const pendingOverlay = pendingSeriesCardOverlay(seriesObj);
    const unread = pendingOverlay ? pendingOverlay.unread : Number(seriesObj.booksUnreadCount || 0);
    const total = Number(seriesObj.booksCount || 0);
    const read = pendingOverlay ? pendingOverlay.read : Number(seriesObj.booksReadCount || 0);
    const hasPendingSync = Boolean(pendingOverlay && pendingOverlay.hasPending);
    const pct = total > 0 ? Math.min(100, Math.round((read / total) * 100)) : 0;

    let unreadBadge = thumb.querySelector('.poster-badge-top-right');
    if (unread > 0) {
      if (!unreadBadge) {
        unreadBadge = document.createElement('span');
        unreadBadge.className = 'poster-badge-top-right';
        thumb.appendChild(unreadBadge);
      }
      unreadBadge.textContent = String(unread);
      unreadBadge.setAttribute('title', _t('{count} 册未读', { count: unread }));
    } else if (unreadBadge) {
      removeEl(unreadBadge);
    }

    let pendingBadge = thumb.querySelector('.poster-badge-bottom-right');
    if (hasPendingSync && typeof document !== 'undefined' && typeof document.createElement === 'function') {
      if (!pendingBadge) {
        pendingBadge = document.createElement('span');
        pendingBadge.className = 'poster-badge-bottom-right';
        pendingBadge.setAttribute('data-pending-sync-series', String(seriesObj.id || ''));
        pendingBadge.textContent = _t('待同步');
        thumb.appendChild(pendingBadge);
      }
    } else if (pendingBadge) {
      removeEl(pendingBadge);
    }

    let progressBar = thumb.querySelector('.poster-progress-bar');
    if (read > 0) {
      if (!progressBar) {
        progressBar = document.createElement('div');
        progressBar.className = 'poster-progress-bar';
        const fill = document.createElement('span');
        progressBar.appendChild(fill);
        thumb.appendChild(progressBar);
      }
      progressBar.setAttribute('title', _t('已读 {read} / {total} 册', { read, total }));
      let fill = progressBar.querySelector('span');
      if (!fill) {
        fill = document.createElement('span');
        progressBar.appendChild(fill);
      }
      fill.style.width = `${pct}%`;
    } else if (progressBar) {
      removeEl(progressBar);
    }
  }

  function applyOptimisticOneShotProgress(detail) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const hero = document.querySelector('.detail-hero[data-oneshot-detail="1"]');
    if (!hero) return;
    const bookId = hero.getAttribute('data-oneshot-book-id') || '';
    const entries = Array.isArray(detail?.progress) ? detail.progress : [];
    const entry = entries.find((p) => p && String(p.bookId) === bookId)
      || (detail && String(detail.bookId || '') === bookId ? { bookId, page: Number(detail.page || 0), total: Number(detail.total || 0) } : null);
    if (!entry || !(Number(entry.page) > 0)) return;
    const page = Number(entry.page);
    const total = Number(entry.total || 0);
    const completed = entry.completed ?? (total > 0 && page >= total);
    const link = hero.querySelector('[data-oneshot-read-link]');
    if (link) {
      const label = completed ? _t('重新阅读') : _t('继续阅读（第 {page} 页）', { page });
      link.setAttribute('title', label);
      link.innerHTML = `<span class="btn-part-fixed">▶\u00a0${esc(label)}</span>`;
      const href = link.getAttribute('href') || '';
      if (href) {
        link.setAttribute('href', href.replace(/([?&])page=\d+/, `$1page=${completed ? 1 : page}`));
      }
    }
    const badge = hero.querySelector('[data-oneshot-read-badge]');
    if (badge) {
      badge.className = completed ? 'badge badge-success' : 'badge badge-accent';
      badge.textContent = completed ? _t('已读完') : (total > 0 ? _t('阅读中 · 第 {page} / {total} 页', { page, total }) : _t('阅读中 · 第 {page} 页', { page }));
    }
  }

  async function handleReaderReturn(detail, { failOnAccessError = false, timeoutMs = 0, skipReplay = false } = {}) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const uid = currentUserId();
    if (!uid) return;
    const payload = detail && typeof detail === 'object' ? detail : {};
    if (payload.userId && String(payload.userId) !== uid) return;
    if (!skipReplay && typeof replayPendingProgressQueue === 'function') {
      void replayPendingProgressQueue();
    }

    const rrSeq = ++readerReturnSeq;
    const seq = routeSeq;
    const pathname = location.pathname;
    const isStillCurrent = () => rrSeq === readerReturnSeq && seq === routeSeq && currentUserId() === uid && location.pathname === pathname;
    const explicitTimeoutMs = Number(timeoutMs) > 0
      ? Number(timeoutMs)
      : (failOnAccessError && typeof AbortController === 'function'
        ? (typeof resolveAuthTimeoutMs === 'function' ? resolveAuthTimeoutMs() : 8000)
        : 0);
    const timeoutController = explicitTimeoutMs > 0 && typeof AbortController === 'function' ? new AbortController() : null;
    const opts = timeoutController
      ? { headers: { 'X-FK115-User-Id': uid }, signal: timeoutController.signal }
      : { headers: { 'X-FK115-User-Id': uid } };
    const prevScrollX = typeof window !== 'undefined' && typeof window.scrollX === 'number' ? window.scrollX : 0;
    const prevScrollY = typeof window !== 'undefined' && typeof window.scrollY === 'number' ? window.scrollY : 0;
    const restoreScroll = () => {
      if (typeof window !== 'undefined' && typeof window.scrollTo === 'function') {
        window.scrollTo(prevScrollX, prevScrollY);
      }
    };
    const findSeriesCards = (sid) => {
      if (!sid) return [];
      return Array.from(document.querySelectorAll('[data-series-id]'))
        .filter((el) => el.getAttribute('data-series-id') === sid);
    };
    const resolveTargetSeriesId = async () => {
      if (payload.seriesId) return String(payload.seriesId);
      const bookId = payload.bookId || (Array.isArray(payload.progress) && payload.progress[0]?.bookId) || '';
      if (!bookId) return '';
      try {
        const book = await api(`/api/v1/books/${encodeURIComponent(bookId)}`, opts);
        return book && book.seriesId ? String(book.seriesId) : '';
      } catch (err) {
        if (failOnAccessError || isAccessRevokedError(err)) throw err;
        return '';
      }
    };
    const silentOpts = failOnAccessError
      ? { silent: true, ...(timeoutController ? { signal: timeoutController.signal } : {}), throwOnAccessError: true, throwOnError: true }
      : { silent: true, throwOnAccessError: true };
    let failedClosed = false;
    const scheduleSyncRecheck = () => {
      if (payload.syncPending !== true) return;
      if (readerReturnRecheckTimer !== null) clearTimeout(readerReturnRecheckTimer);
      const expectedSeq = routeSeq;
      const expectedPath = location.pathname;
      const expectedSearch = location.search;
      const expectedUid = currentUserId();
      readerReturnRecheckTimer = setTimeout(() => {
        readerReturnRecheckTimer = null;
        if (routeSeq !== expectedSeq || currentUserId() !== expectedUid) return;
        if (location.pathname !== expectedPath || location.search !== expectedSearch) return;
        if (typeof document !== 'undefined' && document.visibilityState === 'hidden') return;
        void handleReaderReturn({ ...payload, syncPending: false }, { failOnAccessError });
      }, 450);
    };

    const runReaderReturnTasks = async () => {
      // 1. Home (/): silently refresh Continue Reading + matching poster cards without resetting scroll
      if (pathname === '/' || pathname === '') {
        if (failOnAccessError) {
          const libs = await api('/api/v1/libraries', opts);
          if (!isStillCurrent()) return;
          if (libraryIdSetChanged(state.libraries, libs)) {
            await renderHome();
            return;
          }
          state.libraries = Array.isArray(libs) ? libs : [];
        }
        const tasks = [];
        const continueSize = displayPref('homeContinueSize');
        const contEl = document.getElementById('home-continue');
        if (continueSize > 0 && contEl) {
          const fetchSize = typeof homeContinueFetchSize === 'function' ? homeContinueFetchSize(continueSize) : continueSize;
          tasks.push(
            api(`/admin/api/bookshelf/continue-reading?size=${fetchSize}&merge_bangumi=${mergedWorks() ? '1' : '0'}`, opts)
              .then((res) => {
                if (!isStillCurrent()) return;
                const slot = document.getElementById('home-continue');
                if (slot) {
                  slot.innerHTML = renderHomeContinueHTML(res, continueSize);
                  if (typeof syncHomeSlotGrid === 'function') syncHomeSlotGrid(slot, seq);
                }
              })
              .catch((err) => {
                if (failOnAccessError) throw err;
              }),
          );
        }
        tasks.push(
          resolveTargetSeriesId().then(async (targetSid) => {
            if (!targetSid || !isStillCurrent()) return;
            const cards = findSeriesCards(targetSid);
            if (cards.length === 0) return;
            const updatedSeries = await api(`/api/v1/series/${encodeURIComponent(targetSid)}`, opts);
            if (!isStillCurrent() || !updatedSeries) return;
            findSeriesCards(targetSid).forEach((card) => patchSeriesCardProgress(card, updatedSeries));
          }).catch((err) => {
            if (failOnAccessError || isAccessRevokedError(err)) throw err;
          }),
        );
        await Promise.all(tasks);
        if (isStillCurrent()) restoreScroll();
        return;
      }

      // 2. Series / One-Shot Detail (/series/:id): silent in-place refresh keeping scroll & list state
      const seriesMatch = pathname.match(/^\/series\/([^/]+)$/);
      if (seriesMatch) {
        const currentSeriesID = decodeURIComponent(seriesMatch[1]);
        const expectedReqSeq = (state.seriesDetailReqSeq || 0) + 1;
        const refreshed = await renderSeriesDetail(currentSeriesID, silentOpts);
        if (!refreshed && isStillCurrent() && state.seriesDetailReqSeq === expectedReqSeq && !failOnAccessError) {
          applyOptimisticOneShotProgress(payload);
          restoreScroll();
        }
        return;
      }

      // 3. Book Detail (/book/:id or /books/:id): silent in-place refresh keeping scroll
      const bookMatch = pathname.match(/^\/books?\/([^/]+)$/);
      if (bookMatch) {
        const currentBookID = decodeURIComponent(bookMatch[1]);
        await renderBookDetail(currentBookID, silentOpts);
        return;
      }

      // 4. Libraries Browse (/libraries or /libraries/:id): patch matching card(s) or silently refresh filtered grid
      if (pathname === '/libraries' || pathname.startsWith('/libraries/')) {
        const libraryID = pathname.startsWith('/libraries/') ? decodeURIComponent(pathname.slice('/libraries/'.length)) : '';
        const sp = new URLSearchParams(location.search);
        const hasReadStatusFilter = Boolean((sp.get('read_status') || '').trim());
        const targetSid = await resolveTargetSeriesId();
        if (!isStillCurrent()) return;
        if (failOnAccessError) {
          const libs = await api('/api/v1/libraries', opts);
          if (!isStillCurrent()) return;
          const nextLibraries = Array.isArray(libs) ? libs : [];
          if (libraryID && !nextLibraries.some((lib) => String(lib && lib.id) === libraryID)) {
            failedClosed = true;
            clearProtectedDom();
            await route();
            return;
          }
          const changed = libraryIdSetChanged(state.libraries, nextLibraries);
          state.libraries = nextLibraries;
          if (changed || (!targetSid && (pathname === '/libraries' || libraryID))) {
            await renderLibraries(libraryID, silentOpts);
            return;
          }
        }
        const matchedCards = targetSid ? findSeriesCards(targetSid) : [];
        if (!hasReadStatusFilter && matchedCards.length > 0) {
          const updatedSeries = await api(`/api/v1/series/${encodeURIComponent(targetSid)}`, opts);
          if (!isStillCurrent() || !updatedSeries) return;
          findSeriesCards(targetSid).forEach((card) => patchSeriesCardProgress(card, updatedSeries));
          restoreScroll();
          return;
        }
        const grid = document.getElementById('library-cards');
        const hasShelfView = Boolean(grid || (typeof document.querySelector === 'function' && document.querySelector('.shelf-empty-box')));
        if (!hasShelfView || (!hasReadStatusFilter && !mergedWorks())) return;
        const sort = sp.get('sort') || 'lastModifiedDate,desc';
        const isRandomSort = sort.trim().toLowerCase().includes('random');
        const infinite = Boolean(displayPref('shelfInfiniteScroll')) && !isRandomSort;
        if (typeof renderLibraries === 'function') {
          await renderLibraries(libraryID, silentOpts);
          return;
        }
        const rawPage = Math.max(0, parseInt(sp.get('page') || '0', 10) || 0);
        const page = infinite ? 0 : rawPage;
        const size = state.shelfView?.size || displayPref('shelfPageSize');
        const apiParams = new URLSearchParams();
        apiParams.set('page', String(page));
        apiParams.set('size', String(size));
        apiParams.set('sort', sort);
        if (libraryID) apiParams.set('library_id', libraryID);
        if (sp.get('q')) apiParams.set('search', sp.get('q'));
        if (sp.get('read_status')) apiParams.set('read_status', sp.get('read_status'));
        if (sp.get('scrape_status')) apiParams.set('scrape_status', sp.get('scrape_status'));
        if (sp.get('oneshot') !== null && sp.get('oneshot') !== '') apiParams.set('oneshot', sp.get('oneshot'));
        if (sp.get('status')) apiParams.set('status', sp.get('status'));
        if (sp.get('genre')) apiParams.set('genre', sp.get('genre'));
        if (sp.get('tag')) apiParams.set('tag', sp.get('tag'));
        if (sp.get('publisher')) apiParams.set('publisher', sp.get('publisher'));
        if (sp.get('author')) apiParams.set('author', sp.get('author'));
        const seriesPath = mergedWorks() ? '/admin/api/bookshelf/series' : '/api/v1/series';
        if (mergedWorks()) apiParams.set('merge_bangumi', '1');
        const res = await api(`${seriesPath}?${apiParams.toString()}`, opts);
        if (!isStillCurrent()) return;
        const items = (res && res.content) || [];
        const liveGrid = document.getElementById('library-cards');
        if (liveGrid) {
          liveGrid.innerHTML = items.map((item) => seriesCardHTML(item, libraryID)).join('');
        }
        const countChip = document.getElementById('shelf-count');
        if (countChip && res && typeof res.totalElements === 'number') {
          countChip.innerHTML = _t('共 {count} 部作品', { count: `<strong>${res.totalElements.toLocaleString()}</strong>` });
        }
        restoreScroll();
        return;
      }

      // 5. Collection Detail (/collections/:id): patch matching series cards in-place
      if (pathname.startsWith('/collections/')) {
        const cid = decodeURIComponent(pathname.slice('/collections/'.length));
        if (failOnAccessError) {
          const seriesPage = await api(`/api/v1/collections/${encodeURIComponent(cid)}/series?unpaged=true`, opts);
          if (!isStillCurrent()) return;
          const visibleIds = new Set(
            ((seriesPage && seriesPage.content) || [])
              .map((item) => (item && item.id != null ? String(item.id) : ''))
              .filter(Boolean),
          );
          const renderedCards = typeof document !== 'undefined' && typeof document.querySelectorAll === 'function'
            ? Array.from(document.querySelectorAll('[data-series-id]'))
            : [];
          const hasStaleCard = renderedCards.some((card) => {
            const sid = card && typeof card.getAttribute === 'function' ? card.getAttribute('data-series-id') : '';
            return Boolean(sid) && !visibleIds.has(sid);
          });
          if (hasStaleCard && typeof renderCollectionDetail === 'function') {
            await renderCollectionDetail(cid, {
              ...(timeoutController ? { signal: timeoutController.signal } : {}),
              throwOnAccessError: true,
              throwOnError: true,
            });
            restoreScroll();
            return;
          }
        }
        const targetSid = await resolveTargetSeriesId();
        if (!targetSid || !isStillCurrent()) return;
        if (findSeriesCards(targetSid).length === 0) return;
        const updatedSeries = await api(`/api/v1/series/${encodeURIComponent(targetSid)}`, opts);
        if (!isStillCurrent() || !updatedSeries) return;
        findSeriesCards(targetSid).forEach((card) => patchSeriesCardProgress(card, updatedSeries));
        restoreScroll();
        return;
      }

      // 6. ReadList Detail (/readlists/:id): silently refresh progress and keep scroll
      const readListMatch = pathname.match(/^\/readlists\/([^/]+)$/);
      if (readListMatch) {
        await renderReadListDetail(decodeURIComponent(readListMatch[1]), silentOpts);
        return;
      }

      // 7. Reading History (/history): silently refresh the timeline and keep scroll
      if (pathname === '/history') {
        await renderHistory(silentOpts);
        return;
      }
    };

    try {
      if (explicitTimeoutMs > 0 && typeof withRequestTimeout === 'function') {
        await withRequestTimeout(runReaderReturnTasks, {
          timeoutMs: explicitTimeoutMs,
          controller: timeoutController,
          code: 'BFCACHE_REFRESH_TIMEOUT',
          message: _t('连接超时，无法刷新页面内容'),
        });
      } else {
        await runReaderReturnTasks();
      }
    } catch (err) {
      if (!isStillCurrent()) return;
      const isSessionRecovery = Boolean(
        err && (
          err.status === 401 ||
          err.recovered ||
          (err.status === 409 && err.code === 'USER_CONTEXT_MISMATCH')
        ),
      );
      if (isSessionRecovery) return;
      if (isAccessRevokedError(err)) {
        failedClosed = true;
        clearProtectedDom();
        await route();
        return;
      }
      if (failOnAccessError) {
        failedClosed = true;
        clearProtectedDom();
        renderBfcacheVisibilityRetry(err, explicitTimeoutMs);
        return;
      }
      // Silent refresh must never disrupt reading flow with error toasts.
    } finally {
      if (!failedClosed && isStillCurrent()) scheduleSyncRecheck();
    }
  }

  function consumeWebReaderReturnHint(expectedUserId) {
    try {
      const raw = sessionStorage.getItem('fk115_web_reader_return_v1');
      if (!raw) return null;
      sessionStorage.removeItem('fk115_web_reader_return_v1');
      const parsed = JSON.parse(raw);
      if (!parsed || typeof parsed !== 'object') return null;
      const ts = Number(parsed.ts);
      if (!Number.isFinite(ts) || Date.now() - ts > 10 * 60 * 1000) return null;
      if (String(parsed.userId || '') !== String(expectedUserId || '')) return null;
      if (parsed.entryPathname !== undefined &&
          (typeof parsed.entryPathname !== 'string' || (parsed.entryPathname && !parsed.entryPathname.startsWith('/')))) {
        return null;
      }
      return parsed;
    } catch (_) {
      return null;
    }
  }

  function maskApp() {
    const appEl = typeof document !== 'undefined' ? document.getElementById('app') : null;
    if (!appEl) return;
    if (appEl.style) appEl.style.visibility = 'hidden';
    if (typeof appEl.setAttribute === 'function') appEl.setAttribute('inert', '');
  }

  function unmaskApp() {
    const appEl = typeof document !== 'undefined' ? document.getElementById('app') : null;
    if (!appEl) return;
    if (appEl.style) appEl.style.visibility = '';
    if (typeof appEl.removeAttribute === 'function') appEl.removeAttribute('inert');
  }

  function clearProtectedDom() {
    try {
      const modalRoot = typeof document !== 'undefined' ? document.getElementById('modal-root') : null;
      if (modalRoot && modalRoot.firstElementChild && typeof closeModal === 'function') closeModal();
    } catch (_) { /* modal teardown must never block the fail-closed path */ }
    if (typeof closeConfirmModal === 'function') {
      try { closeConfirmModal(false); } catch (_) { /* ignore */ }
    }
    if (typeof closeActionMenu === 'function') {
      try { closeActionMenu(false); } catch (_) { /* ignore */ }
    }
    if (typeof stopPolling === 'function') {
      try { stopPolling(); } catch (_) { /* ignore */ }
    }
    if (typeof teardownShelfObserver === 'function') {
      try { teardownShelfObserver(); } catch (_) { /* ignore */ }
    }
    if (typeof teardownHomeGridObserver === 'function') {
      try { teardownHomeGridObserver(); } catch (_) { /* ignore */ }
    }
    state.seriesBooks = null;
    state.libraries = [];
    state.taxonomies = { loaded: false, key: '', genres: [], tags: [], publishers: [] };
    state.historyView = null;
    state.shelfView = null;
    state.pageFavoritesView = null;
    if (typeof resetDisplayPrefs === 'function') {
      try { resetDisplayPrefs(); } catch (_) { /* ignore */ }
    }
    const appEl = typeof document !== 'undefined' ? document.getElementById('app') : null;
    if (appEl) {
      appEl.innerHTML = '';
      if (appEl.style) appEl.style.visibility = '';
      if (typeof appEl.removeAttribute === 'function') appEl.removeAttribute('inert');
    }
    if (typeof document !== 'undefined') document.title = 'MangaAlpha';
  }

  let bfcacheMaskSeq = 0;

  function resolveAuthTimeoutMs(overrideMs) {
    if (Number(overrideMs) > 0) return Number(overrideMs);
    if (typeof state !== 'undefined' && state && Number(state.authTimeoutMs) > 0) {
      return Number(state.authTimeoutMs);
    }
    return 8000;
  }

  function createTimeoutError(code = 'REQUEST_TIMEOUT', message = '') {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const err = new Error(message || _t('连接超时，请稍后重试'));
    err.code = code || 'REQUEST_TIMEOUT';
    err.isTimeout = true;
    return err;
  }

  async function withRequestTimeout(taskOrFn, {
    timeoutMs = 8000,
    controller = null,
    code = 'REQUEST_TIMEOUT',
    message = '',
  } = {}) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const msg = message || _t('连接超时，请稍后重试');
    const ms = Number(timeoutMs) > 0 ? Number(timeoutMs) : 0;
    const activeController = controller || (ms > 0 && typeof AbortController === 'function' ? new AbortController() : null);
    const signal = activeController ? activeController.signal : undefined;
    const runTask = () => {
      try {
        return Promise.resolve(typeof taskOrFn === 'function' ? taskOrFn(signal) : taskOrFn);
      } catch (err) {
        return Promise.reject(err);
      }
    };
    if (ms <= 0 || typeof setTimeout !== 'function') {
      return runTask();
    }
    let timer = null;
    let timedOut = false;
    const timeoutPromise = new Promise((_, reject) => {
      timer = setTimeout(() => {
        timedOut = true;
        const timeoutErr = createTimeoutError(code, msg);
        if (activeController && typeof activeController.abort === 'function') {
          try { activeController.abort(); } catch (_) { /* ignore */ }
        }
        reject(timeoutErr);
      }, ms);
    });
    const taskPromise = runTask().catch((err) => {
      if (timedOut) {
        throw createTimeoutError(code, msg);
      }
      throw err;
    });
    try {
      return await Promise.race([taskPromise, timeoutPromise]);
    } finally {
      if (timer !== null && typeof clearTimeout === 'function') clearTimeout(timer);
    }
  }

  function unauthAuthState(claimed, recovered) {
    return {
      claimed: Boolean(claimed),
      authenticated: false,
      userId: '',
      username: '',
      role: '',
      isAdmin: false,
      allowNsfw: false,
      showNsfw: false,
      allLibraries: false,
      authorizedLibrariesCount: 0,
      hasHiddenLibraries: false,
      version: '',
      codename: '',
      codenameQuote: '',
      ...(recovered ? { recoveredUnauthorized: true } : {}),
    };
  }

  function isAdminAuth(auth) {
    return Boolean(auth && (auth.isAdmin === true || auth.role === 'admin'));
  }

  /** @param {any} raw */
  function normalizeAuthLibCount(raw) {
    if (raw === undefined || raw === null) return null;
    const n = Number(raw);
    return Number.isFinite(n) && n >= 0 ? n : -1;
  }

  /**
   * @param {Record<string, any> | null | undefined} prevAuth
   * @param {Record<string, any> | null | undefined} nextAuth
   */
  function hasAuthScopeChanged(prevAuth, nextAuth) {
    const prev = prevAuth || {};
    const next = nextAuth || {};
    if (
      isAdminAuth(next) !== isAdminAuth(prev) ||
      Boolean(next.allowNsfw) !== Boolean(prev.allowNsfw) ||
      Boolean(next.showNsfw) !== Boolean(prev.showNsfw) ||
      Boolean(next.allLibraries) !== Boolean(prev.allLibraries)
    ) {
      return true;
    }
    const prevCount = normalizeAuthLibCount(prev.authorizedLibrariesCount);
    const nextCount = normalizeAuthLibCount(next.authorizedLibrariesCount);
    if ((prevCount !== null || nextCount !== null) && nextCount !== prevCount) return true;
    if ((prev.hasHiddenLibraries !== undefined || next.hasHiddenLibraries !== undefined) &&
        Boolean(next.hasHiddenLibraries) !== Boolean(prev.hasHiddenLibraries)) {
      return true;
    }
    if ((prev.canMount !== undefined || next.canMount !== undefined) &&
        Boolean(next.canMount) !== Boolean(prev.canMount)) {
      return true;
    }
    return false;
  }

  function isReaderReturnCoveredPath(pathname) {
    const p = String(pathname || '/');
    return p === '/' || p === '' || p === '/libraries' || p.startsWith('/libraries/') ||
      /^\/(series|collections|readlists)\/[^/]+$/.test(p) || /^\/books?\/[^/]+$/.test(p) || p === '/history';
  }

  function renderRetryActionsLock(retryBtn, run) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    if (!retryBtn) return;
    let busy = false;
    retryBtn.disabled = false;
    retryBtn.textContent = _t('重试');
    retryBtn.onclick = () => {
      if (busy || retryBtn.disabled) return;
      busy = true;
      retryBtn.disabled = true;
      retryBtn.textContent = _t('重试中…');
      return Promise.resolve(run()).finally(() => {
        busy = false;
        if (retryBtn.isConnected !== false) {
          retryBtn.disabled = false;
          retryBtn.textContent = _t('重试');
        }
      });
    };
  }

  async function fetchBfcacheAuthStatus(authTimeoutMs) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const hasExplicit = Number(authTimeoutMs) > 0 || (typeof state !== 'undefined' && Number(state?.authTimeoutMs) > 0);
    const ms = hasExplicit ? resolveAuthTimeoutMs(authTimeoutMs) : (typeof AbortController === 'function' ? resolveAuthTimeoutMs() : 0);
    if (ms <= 0) return api('/admin/api/auth/status', { allow401: true });
    return withRequestTimeout(
      (signal) => api('/admin/api/auth/status', signal ? { allow401: true, signal } : { allow401: true }),
      { timeoutMs: ms, code: 'AUTH_STATUS_TIMEOUT', message: _t('登录状态复核超时，请稍后重试。') },
    );
  }

  function renderBfcacheVisibilityRetry(err, authTimeoutMs) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const isTimeout = Boolean(err && (err.isTimeout || err.code === 'BFCACHE_REFRESH_TIMEOUT' || err.code === 'REQUEST_TIMEOUT'));
    const rawMsg = isTimeout ? _t('连接超时，请稍后重试') : (err?.message ? String(err.message) : _t('网络异常'));
    const safeMsg = typeof esc === 'function' ? esc(rawMsg) : rawMsg;
    const body = `
      <section class="section">
        <div class="empty-box">
          <p style="margin:0 0 12px">${typeof esc === 'function' ? esc(_t('暂时无法验证当前页面的最新内容与访问权限：{error}', { error: rawMsg })) : _t('暂时无法验证当前页面的最新内容与访问权限：{error}', { error: safeMsg })}</p>
          <div style="display:flex;justify-content:center;flex-wrap:wrap;gap:8px">
            <button type="button" class="btn btn-primary btn-sm" id="btn-bfcache-retry">${typeof esc === 'function' ? esc(_t('重试')) : _t('重试')}</button>
            <a href="/" data-nav class="btn btn-sm">${typeof esc === 'function' ? esc(_t('返回书架首页')) : _t('返回书架首页')}</a>
          </div>
        </div>
      </section>`;
    if (typeof renderShell === 'function' && state.auth?.authenticated) {
      renderShell('', body);
    } else {
      const appEl = typeof document !== 'undefined' ? document.getElementById('app') : null;
      if (appEl) {
        appEl.innerHTML = `<div class="auth-screen"><div class="auth-card">${body}</div></div>`;
      }
      unmaskApp();
    }
    if (typeof document !== 'undefined') document.title = 'MangaAlpha';
    renderRetryActionsLock(
      typeof document !== 'undefined' ? document.getElementById('btn-bfcache-retry') : null,
      () => (Number(authTimeoutMs) > 0 ? route({ reuseAuth: false, authTimeoutMs }) : route()),
    );
  }

  function redirectUnauthLocation(claimed) {
    if (typeof navigate === 'function' && typeof location !== 'undefined' && location) {
      const target = claimed
        ? (location.pathname !== '/login' ? `/login?redirect=${encodeURIComponent((location.pathname || '/') + (location.search || ''))}` : '/login')
        : '/setup';
      navigate(target, true);
    } else {
      return route();
    }
  }

  function renderBfcacheAuthRetry(err, authTimeoutMs, expectedSeq) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    const isTimeout = Boolean(err && (err.isTimeout || err.code === 'AUTH_STATUS_TIMEOUT' || err.code === 'REQUEST_TIMEOUT'));
    const msg = isTimeout
      ? _t('登录状态复核超时，请稍后重试。')
      : _t('暂时无法验证登录状态，请检查网络或稍后重试。');
    const appEl = typeof document !== 'undefined' ? document.getElementById('app') : null;
    if (appEl) {
      appEl.innerHTML = `
        <div class="auth-screen">
          <div class="auth-card">
            <h2 style="margin:0 0 8px">${typeof esc === 'function' ? esc(_t('登录状态复核失败')) : _t('登录状态复核失败')}</h2>
            <p style="margin:0 0 16px;color:var(--text-secondary)">${typeof esc === 'function' ? esc(msg) : msg}</p>
            <div style="display:flex;flex-wrap:wrap;gap:8px">
              <button type="button" class="btn btn-primary" id="btn-bfcache-retry">${typeof esc === 'function' ? esc(_t('重试')) : _t('重试')}</button>
              <a href="/" data-nav class="btn">${typeof esc === 'function' ? esc(_t('返回首页')) : _t('返回首页')}</a>
              <a href="/login" data-nav class="btn">${typeof esc === 'function' ? esc(_t('前往登录')) : _t('前往登录')}</a>
            </div>
          </div>
        </div>`;
    }
    unmaskApp();
    if (typeof document !== 'undefined') document.title = 'MangaAlpha';
    const retryBtn = typeof document !== 'undefined' ? document.getElementById('btn-bfcache-retry') : null;
    if (retryBtn) {
      let busy = false;
      retryBtn.disabled = false;
      retryBtn.textContent = _t('重试');
      retryBtn.onclick = async () => {
        if (busy || retryBtn.disabled) return;
        busy = true;
        retryBtn.disabled = true;
        retryBtn.textContent = _t('复核中…');
        try {
          const st = await fetchBfcacheAuthStatus(authTimeoutMs);
          if (expectedSeq !== routeSeq) return;
          if (st && typeof st === 'object') {
            state.auth = st;
            state.authCheckedAt = Date.now();
            if (st.authenticated && typeof bumpCoverVersion === 'function') bumpCoverVersion();
          }
          clearProtectedDom();
          await route({ reuseAuth: true, ...(Number(authTimeoutMs) > 0 ? { authTimeoutMs } : {}) });
        } catch (retryErr) {
          if (expectedSeq !== routeSeq) return;
          state.authCheckedAt = 0;
          const isAuthDenied = Boolean(retryErr && (retryErr.status === 401 || retryErr.status === 403));
          state.auth = unauthAuthState(state.auth?.claimed, isAuthDenied);
          clearProtectedDom();
          if (isAuthDenied) return redirectUnauthLocation(state.auth.claimed);
          renderBfcacheAuthRetry(retryErr, authTimeoutMs, expectedSeq);
        } finally {
          busy = false;
        }
      };
    }
  }

  async function handleBfcacheReturn({ authTimeoutMs } = {}) {
    const effectiveTimeoutMs = Number(authTimeoutMs) > 0 || (typeof state !== 'undefined' && Number(state?.authTimeoutMs) > 0)
      ? resolveAuthTimeoutMs(authTimeoutMs)
      : (typeof AbortController === 'function' ? resolveAuthTimeoutMs() : 0);
    const seq = routeSeq;
    const prevUid = currentUserId();
    const prevAuthObj = state?.auth || {};
    const prevSnapshot = { ...prevAuthObj };
    const prevCoverVer = state.coverVer || 0;
    const returnHint = prevUid ? consumeWebReaderReturnHint(prevUid) : null;
    state.authCheckedAt = 0;
    if (!prevAuthObj.authenticated) {
      clearProtectedDom();
      await route();
      return;
    }
    const maskToken = ++bfcacheMaskSeq;
    // Synchronously hide the old bfcache DOM until the account and permissions are re-verified.
    maskApp();
    let st;
    try {
      st = await fetchBfcacheAuthStatus(effectiveTimeoutMs);
    } catch (err) {
      if (seq !== routeSeq || maskToken !== bfcacheMaskSeq) {
        if (maskToken === bfcacheMaskSeq) unmaskApp();
        return;
      }
      clearProtectedDom();
      state.authCheckedAt = 0;
      if (err?.status === 401 || err?.status === 403) {
        state.auth = unauthAuthState(prevAuthObj.claimed, true);
        await redirectUnauthLocation(state.auth.claimed);
        return;
      }
      state.auth = unauthAuthState(prevAuthObj.claimed);
      renderBfcacheAuthRetry(err, effectiveTimeoutMs, seq);
      return;
    }
    if (seq !== routeSeq || maskToken !== bfcacheMaskSeq) {
      if (maskToken === bfcacheMaskSeq) unmaskApp();
      return;
    }
    if (!st?.claimed || !st?.authenticated || String(st.userId || '') !== prevUid) {
      state.auth = (st && typeof st === 'object') ? st : unauthAuthState(false);
      if (st?.authenticated && typeof bumpCoverVersion === 'function') bumpCoverVersion();
      clearProtectedDom();
      await route();
      return;
    }
    const permChanged = hasAuthScopeChanged(prevSnapshot, st);
    const routeUncovered = typeof location !== 'undefined' && typeof location?.pathname === 'string' && !isReaderReturnCoveredPath(location.pathname);
    state.auth = st;
    state.authCheckedAt = Date.now();
    const catalogBumped = Boolean(
      (typeof syncCatalogRevision === 'function' && syncCatalogRevision(st)) ||
      (state.coverVer || 0) !== prevCoverVer,
    );
    if (permChanged || routeUncovered || catalogBumped) {
      if (permChanged && typeof bumpCoverVersion === 'function') bumpCoverVersion();
      clearProtectedDom();
      if (typeof replayPendingProgressQueue === 'function') void replayPendingProgressQueue();
      await route({ reuseAuth: true });
      return;
    }
    try {
      await handleReaderReturn(returnHint || {}, effectiveTimeoutMs > 0 ? { failOnAccessError: true, timeoutMs: effectiveTimeoutMs } : { failOnAccessError: true });
    } finally {
      if (maskToken === bfcacheMaskSeq) unmaskApp();
    }
  }

  let lastVisibilityAuthCheckAt = 0;
  let visibilityAuthCheckInFlight = null;

  async function handleVisibilityAuthCheck({ authTimeoutMs, minIntervalMs = 5000 } = {}) {
    if (typeof document !== 'undefined' && document.visibilityState && document.visibilityState !== 'visible') return;
    const prevAuthObj = state?.auth || {};
    const prevUid = currentUserId();
    if (!prevAuthObj.authenticated || !prevUid) return;
    if (typeof location !== 'undefined' && /^\/(login|setup)\/?$/.test(location?.pathname || '')) return;
    if (visibilityAuthCheckInFlight) return visibilityAuthCheckInFlight;
    const now = Date.now();
    const gap = Number(minIntervalMs) >= 0 ? Number(minIntervalMs) : 5000;
    if (gap > 0 && lastVisibilityAuthCheckAt > 0 && (now - lastVisibilityAuthCheckAt) < gap) return;
    lastVisibilityAuthCheckAt = now;
    const seq = routeSeq;
    const prevSnapshot = { ...prevAuthObj };
    const prevCoverVer = state.coverVer || 0;
    const runCheck = (async () => {
      let st;
      try {
        st = await fetchBfcacheAuthStatus(authTimeoutMs);
      } catch (err) {
        if (seq !== routeSeq || !err || err.status !== 401) return;
        clearProtectedDom();
        if (err.recovered) return;
        if (typeof recoverUnauthorized === 'function') {
          recoverUnauthorized({ error: err.code || 'UNAUTHORIZED' });
          return;
        }
        state.auth = unauthAuthState(prevAuthObj.claimed);
        await route();
        return;
      }
      if (seq !== routeSeq) return;
      const unauthOrSwitched = !st?.claimed || !st?.authenticated || String(st.userId || '') !== prevUid;
      const downgraded = hasAuthScopeChanged(prevSnapshot, st);
      if (unauthOrSwitched || downgraded) {
        state.authCheckedAt = unauthOrSwitched ? 0 : Date.now();
        state.auth = (!st?.claimed || !st?.authenticated) ? unauthAuthState(st?.claimed, true) : st;
        if (st?.authenticated && typeof bumpCoverVersion === 'function') bumpCoverVersion();
        clearProtectedDom();
        await route({ reuseAuth: Boolean(st?.authenticated) });
        return;
      }
      state.auth = st;
      state.authCheckedAt = Date.now();
      const catalogBumped = Boolean(
        (typeof syncCatalogRevision === 'function' && syncCatalogRevision(st)) ||
        (state.coverVer || 0) !== prevCoverVer,
      );
      if (catalogBumped) {
        await route({ reuseAuth: true });
        return;
      }
    })();
    visibilityAuthCheckInFlight = runCheck;
    try {
      await runCheck;
    } finally {
      if (visibilityAuthCheckInFlight === runCheck) visibilityAuthCheckInFlight = null;
    }
  }

  if (typeof window !== 'undefined') {
    if (typeof window.addEventListener === 'function') {
      window.addEventListener('mangaalpha:reader-return', (event) => {
        handleReaderReturn(event && event.detail ? event.detail : {});
      });
      window.addEventListener('pageshow', (event) => {
        if (event && event.persisted) {
          void handleBfcacheReturn();
        } else if (typeof replayPendingProgressQueue === 'function') {
          if (typeof hasLegacyPendingProgressKeys === 'function' && hasLegacyPendingProgressKeys()) {
            void flushPendingProgress();
          } else {
            void replayPendingProgressQueue();
          }
        }
      });
    }
    window.__mangaalphaOnReaderReturn = (detail) => handleReaderReturn(detail || {});
  }

  // <shard-exports>
  Object.assign(MA.core, {
    clearProtectedDom, unmaskApp, isAccessRevokedError, resolveAuthTimeoutMs,
    withRequestTimeout, hasAuthScopeChanged, handleVisibilityAuthCheck, route,
  });
  Object.assign(MA.shelf, {
    mergePendingBookProgress, pendingSeriesCardOverlay, mergePendingSeriesDetailTarget,
    syncPendingProgressBadgesInDom, clearPendingProgressForBook,
    clearPendingProgressForBooks, clearPendingProgressForSeries, replayPendingProgressQueue,
  });
  try { delete window.__MA_INTERNAL__; } catch (_) { window.__MA_INTERNAL__ = undefined; }
  Object.freeze(MA.core); Object.freeze(MA.i18n); Object.freeze(MA.shelf);
  Object.freeze(MA.admin); if (MA.androidDownload) Object.freeze(MA.androidDownload);
  Object.freeze(MA);
  // </shard-exports>

  // --- Router ---

  function updateFooterVersion(auth) {
    const el = document.getElementById('site-footer-version');
    const sep = document.getElementById('site-footer-sep');
    if (!el) return;
    const raw = (auth && auth.authenticated && typeof auth.version === 'string') ? auth.version.trim() : '';
    if (!raw) {
      el.hidden = true;
      if (sep) sep.hidden = true;
      el.innerHTML = '';
      el.removeAttribute('href');
      el.removeAttribute('title');
      return;
    }
    const stableMatch = /^v\d+\.\d+\.\d+$/.test(raw);
    const previewMatch = raw.match(/^(v\d+\.\d+\.\d+)-(?:local-)?preview\b/i);
    const verLabel = previewMatch ? `${previewMatch[1]}-preview` : raw;
    const codename = (typeof auth.codename === 'string') ? auth.codename.trim() : '';
    const quote = (typeof auth.codenameQuote === 'string') ? auth.codenameQuote.trim() : '';
    el.innerHTML = `<span class="site-footer-ver-num">${esc(verLabel)}</span>${codename ? `<span class="site-footer-codename">${esc(codename)}</span>` : ''}`;
    let tip = raw;
    if (codename) tip += ` · ${codename}`;
    if (quote) tip += `\n${quote}`;
    el.title = tip;
    el.href = stableMatch
      ? `https://github.com/xJogger/MangaAlpha/releases/tag/${encodeURIComponent(raw)}`
      : 'https://github.com/xJogger/MangaAlpha/releases';
    el.hidden = false;
    if (sep) sep.hidden = false;
  }

  /** @param {boolean} resetPrefsAndDom */
  function clearScopedAuthCaches(resetPrefsAndDom) {
    if (document.getElementById('modal-root')?.firstElementChild) closeModal();
    state.seriesBooks = null;
    state.libraries = [];
    state.librariesScopeKey = '';
    state.taxonomies = { loaded: false, key: '', genres: [], tags: [], publishers: [] };
    state.historyView = null;
    state.shelfView = null;
    state.pageFavoritesView = null;
    if (!resetPrefsAndDom) return;
    resetDisplayPrefs();
    const appEl = document.getElementById('app');
    if (appEl && appEl.innerHTML) appEl.innerHTML = '';
  }

  /**
   * @param {Record<string, any> | null} prevAuthSnapshot
   * @param {boolean} prevAuthenticated
   */
  function reconcileRouteAuthScope(prevAuthSnapshot, prevAuthenticated) {
    const prevUserId = (prevAuthSnapshot && prevAuthSnapshot.userId) || '';
    const prevShowNsfw = Boolean(prevAuthSnapshot && prevAuthSnapshot.showNsfw);
    const nextAuth = state.auth || {};
    const nextUserId = nextAuth.userId || '';
    const nextAuthenticated = Boolean(nextAuth.authenticated);
    const sameUserScopeChanged = prevAuthenticated && nextAuthenticated &&
      Boolean(nextUserId) && nextUserId === prevUserId &&
      hasAuthScopeChanged(prevAuthSnapshot, nextAuth);
    if (nextUserId) {
      const savedRating = localStorage.getItem(`fk115_cover_nsfw_${nextUserId}`);
      const showNsfw = Boolean(nextAuth.showNsfw);
      const previousCoverUserId = prevUserId || localStorage.getItem('fk115_cover_user_id');
      const switchedUser = Boolean(previousCoverUserId && nextUserId !== previousCoverUserId);
      const toggledNsfw = (prevUserId === nextUserId && prevShowNsfw !== showNsfw) ||
        (savedRating !== null && savedRating !== String(showNsfw));
      if (sameUserScopeChanged || switchedUser || toggledNsfw) bumpCoverVersion();
      else loadCoverVersion();
      if (typeof syncCatalogRevision === 'function') syncCatalogRevision(nextAuth);
    }
    if (nextUserId !== prevUserId || prevAuthenticated !== nextAuthenticated) {
      clearScopedAuthCaches(true);
    } else if (sameUserScopeChanged) {
      clearScopedAuthCaches(false);
    }
  }

  /**
   * @param {string} p
   * @returns {Promise<boolean>}
   */
  async function dispatchBooklistRoute(p) {
    if (p === '/collections') {
      await renderCollections();
      return true;
    }
    if (p.startsWith('/collections/')) {
      const cid = decodeURIComponent(p.slice('/collections/'.length));
      await renderCollectionDetail(cid);
      return true;
    }
    if (p === '/readlists') {
      await renderReadLists();
      return true;
    }
    if (p.startsWith('/readlists/')) {
      const rid = decodeURIComponent(p.slice('/readlists/'.length));
      await renderReadListDetail(rid);
      return true;
    }
    if (p === '/page-favorites' || p === '/page-favorites/') {
      await renderPageFavorites();
      return true;
    }
    return false;
  }

  let routeSeq = 0;
  async function route({ reuseAuth = false, scrollTop = false, shelfAnchor = undefined, authTimeoutMs = undefined } = {}) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (k == null ? '' : String(k)).replace(/\{(\w+)\}/g, (m, n) => (v && Object.prototype.hasOwnProperty.call(v, n) && v[n] != null ? String(v[n]) : m)));
    if (shelfAnchor === undefined) {
      try {
        shelfAnchor = (typeof history !== 'undefined' && history.state) ? (history.state.shelfAnchor ?? null) : null;
      } catch (_) {
        shelfAnchor = null;
      }
    }
    const seq = ++routeSeq;
    if (typeof state === 'object' && state) state.routeSeq = seq;
    if (typeof resetRouteAbortController === 'function') resetRouteAbortController();
    if (typeof abortCoverWarmers === 'function') abortCoverWarmers();
    const maskedApp = typeof document !== 'undefined' ? document.getElementById('app') : null;
    if (maskedApp && ((maskedApp.style && maskedApp.style.visibility === 'hidden') ||
        (typeof maskedApp.hasAttribute === 'function' && maskedApp.hasAttribute('inert')))) {
      if (typeof clearProtectedDom === 'function') {
        clearProtectedDom();
      } else {
        maskedApp.innerHTML = '';
        if (maskedApp.style) maskedApp.style.visibility = '';
        if (typeof maskedApp.removeAttribute === 'function') maskedApp.removeAttribute('inert');
        if (typeof document !== 'undefined') document.title = 'MangaAlpha';
      }
    }
    closeActionMenu();
    if (state.pollFn) stopPolling();
    teardownShelfObserver();
    if (typeof teardownHomeGridObserver === 'function') teardownHomeGridObserver();
    closeConfirmModal(false);
    const prevAuthSnapshot = state.auth ? { ...state.auth } : null;
    const prevAuthenticated = Boolean(prevAuthSnapshot && prevAuthSnapshot.authenticated);
    const p = location.pathname;
    const needsAuth = !reuseAuth || !prevAuthenticated || !state.authCheckedAt ||
      Date.now() - state.authCheckedAt >= 60000 || /^\/(login|setup|account|admin)\/?$/.test(p);
    if (needsAuth) {
      let authErr = null;
      const wasUnauthRecovery = Boolean(state.auth?.recoveredUnauthorized);
      if (state.auth?.recoveredUnauthorized) delete state.auth.recoveredUnauthorized;
      const ms = Number(authTimeoutMs) > 0
        ? Number(authTimeoutMs)
        : (Number(state?.authTimeoutMs) > 0 ? Number(state.authTimeoutMs) : (typeof AbortController === 'function' ? 8000 : 0));
      try {
        let st;
        if (typeof fetchBfcacheAuthStatus === 'function' && ms > 0) {
          st = await fetchBfcacheAuthStatus(ms);
        } else if (ms > 0 && typeof setTimeout === 'function') {
          const ctrl = typeof AbortController === 'function' ? new AbortController() : null;
          let timer = null;
          let timedOut = false;
          const mkTimeout = () => Object.assign(new Error(_t('登录状态复核超时，请稍后重试。')), { code: 'AUTH_STATUS_TIMEOUT', isTimeout: true });
          const tp = new Promise((_, rej) => {
            timer = setTimeout(() => {
              timedOut = true;
              ctrl?.abort?.();
              rej(mkTimeout());
            }, ms);
          });
          const rp = Promise.resolve(api('/admin/api/auth/status', ctrl ? { allow401: true, signal: ctrl.signal } : { allow401: true }))
            .catch((e) => {
              if (timedOut) throw mkTimeout();
              throw e;
            });
          try {
            st = await Promise.race([rp, tp]);
          } finally {
            if (timer !== null && typeof clearTimeout === 'function') clearTimeout(timer);
          }
        } else {
          st = await api('/admin/api/auth/status', { allow401: true });
        }
        if (seq !== routeSeq) return;
        state.auth = st || { claimed: false, authenticated: false, username: '' };
        state.authCheckedAt = Date.now();
      } catch (err) {
        if (seq !== routeSeq) return;
        state.authCheckedAt = 0;
        if (err?.status === 401 || err?.status === 403) {
          state.auth = typeof unauthAuthState === 'function'
            ? unauthAuthState(state.auth?.claimed)
            : { claimed: Boolean(state.auth?.claimed), authenticated: false, userId: '', username: '' };
        } else if (!(p === '/login' && state.auth?.claimed === true && !state.auth.authenticated && wasUnauthRecovery)) {
          authErr = err;
        }
      }
      if (seq !== routeSeq) return;
      if (authErr) {
        if (typeof clearProtectedDom === 'function') clearProtectedDom();
        state.auth = typeof unauthAuthState === 'function'
          ? unauthAuthState(state.auth?.claimed)
          : { claimed: Boolean(state.auth?.claimed), authenticated: false, userId: '', username: '' };
        if (typeof renderBfcacheAuthRetry === 'function') {
          renderBfcacheAuthRetry(authErr, ms || 8000, seq);
        } else {
          const msg = (authErr.isTimeout || authErr.code === 'AUTH_STATUS_TIMEOUT' || authErr.code === 'REQUEST_TIMEOUT')
            ? _t('连接超时，请稍后重试。')
            : _t('暂时无法验证登录状态，请检查网络或稍后重试。');
          const appEl = typeof document !== 'undefined' ? document.getElementById('app') : null;
          if (appEl) {
            appEl.innerHTML = `<div class="auth-screen"><div class="auth-card"><h2>${typeof esc === 'function' ? esc(_t('登录状态复核失败')) : _t('登录状态复核失败')}</h2><p>${typeof esc === 'function' ? esc(msg) : msg}</p><button type="button" class="btn btn-primary" id="btn-bfcache-retry">${typeof esc === 'function' ? esc(_t('重试')) : _t('重试')}</button><a href="/" data-nav class="btn">${typeof esc === 'function' ? esc(_t('返回首页')) : _t('返回首页')}</a></div></div>`;
            if (appEl.style) appEl.style.visibility = '';
            appEl.removeAttribute?.('inert');
          }
          if (typeof document !== 'undefined') document.title = 'MangaAlpha';
          const btn = typeof document !== 'undefined' ? document.getElementById('btn-bfcache-retry') : null;
          if (btn) {
            let busy = false;
            btn.disabled = false;
            btn.onclick = () => {
              if (!busy && !btn.disabled) {
                busy = true;
                btn.disabled = true;
                btn.textContent = _t('复核中…');
                return Promise.resolve(route({ reuseAuth: false, scrollTop, shelfAnchor, authTimeoutMs })).finally(() => {
                  busy = false;
                });
              }
            };
          }
        }
        return;
      }
    }

    if (seq !== routeSeq) return;
    closeConfirmModal(false);
    reconcileRouteAuthScope(prevAuthSnapshot, prevAuthenticated);
    const nextUserId = (state.auth && state.auth.userId) || '';
    updateFooterVersion(state.auth);
    if (state.auth.authenticated && nextUserId && typeof consumeWebReaderReturnHint === 'function') {
      let pendingReturnHint = null;
      try {
        pendingReturnHint = consumeWebReaderReturnHint(nextUserId);
      } catch (_) {
        pendingReturnHint = null;
      }
      if (pendingReturnHint && pendingReturnHint.syncPending === true &&
          typeof handleReaderReturn === 'function' && typeof setTimeout === 'function') {
        const hint = { ...pendingReturnHint, syncPending: false };
        const hintSeq = seq;
        setTimeout(() => {
          if (hintSeq !== routeSeq) return;
          if (String((state.auth && state.auth.userId) || '') !== nextUserId) return;
          if (typeof document !== 'undefined' && document.visibilityState === 'hidden') return;
          void handleReaderReturn(hint);
        }, 450);
      }
    }
    if (state.auth && state.auth.authenticated && nextUserId && typeof replayPendingProgressQueue === 'function') {
      // Flush legacy non-TSID pending progress keys immediately before first shelf render
      // so upgraded 13-char TSID DTOs observe server progress and drop old keys. INVARIANT(§6.6)
      if (typeof hasLegacyPendingProgressKeys === 'function' && hasLegacyPendingProgressKeys(nextUserId)) {
        await flushPendingProgress({ skipReturnRefresh: true });
        if (seq !== routeSeq || currentUserId() !== nextUserId) return;
      } else {
        void replayPendingProgressQueue();
      }
    }
    if (state.seriesBooks && !isSeriesPath(state.seriesBooks.seriesId)) state.seriesBooks = null;
    if (!state.auth.claimed) {
      state.seriesBooksViewOverride = { seriesId: '', mode: '' };
      if (p !== '/setup') {
        history.replaceState(null, '', '/setup');
      }
      renderSetup();
      return;
    }

    if (p === '/setup') {
      state.seriesBooksViewOverride = { seriesId: '', mode: '' };
      navigate(state.auth.authenticated ? '/' : '/login', true);
      return;
    }

    if (p === '/login') {
      state.seriesBooksViewOverride = { seriesId: '', mode: '' };
      if (state.auth.authenticated) {
        const redir = new URLSearchParams(location.search).get('redirect') || '/';
        navigate(safeRedirectTarget(redir), true);
        return;
      }
      renderLogin();
      return;
    }

    if (!state.auth.authenticated) {
      state.seriesBooksViewOverride = { seriesId: '', mode: '' };
      const redir = encodeURIComponent(p + location.search);
      history.replaceState(null, '', `/login?redirect=${redir}`);
      renderLogin();
      return;
    }

    void ensureDisplayPrefs();

    if (p.startsWith('/series/')) {
      const targetSid = decodeURIComponent(p.slice('/series/'.length));
      if (!state.seriesBooksViewOverride || state.seriesBooksViewOverride.seriesId !== targetSid) {
        state.seriesBooksViewOverride = { seriesId: '', mode: '' };
      }
    } else if (!p.startsWith('/book/') && !p.startsWith('/books/') && !p.startsWith('/reader/')) {
      state.seriesBooksViewOverride = { seriesId: '', mode: '' };
    }

    try {
      if (p === '/' || p === '') {
        await renderHome();
        return;
      }
      if (p === '/libraries') {
        await renderLibraries('', { scrollTop, shelfAnchor });
        return;
      }
      if (p.startsWith('/libraries/')) {
        const libID = decodeURIComponent(p.slice('/libraries/'.length));
        await renderLibraries(libID, { scrollTop, shelfAnchor });
        return;
      }
      if (await dispatchBooklistRoute(p)) {
        return;
      }
      if (p === '/history') {
        await renderHistory();
        return;
      }
      if (p.startsWith('/series/')) {
        const sid = decodeURIComponent(p.slice('/series/'.length));
        await renderSeriesDetail(sid);
        if (scrollTop && seq === routeSeq) window.scrollTo({ top: 0, behavior: 'auto' });
        return;
      }
      if (p.startsWith('/book/')) {
        const bid = decodeURIComponent(p.slice('/book/'.length));
        await renderBookDetail(bid);
        if (scrollTop && seq === routeSeq) window.scrollTo({ top: 0, behavior: 'auto' });
        return;
      }
      if (p.startsWith('/books/')) {
        const bid = decodeURIComponent(p.slice('/books/'.length));
        await renderBookDetail(bid);
        if (scrollTop && seq === routeSeq) window.scrollTo({ top: 0, behavior: 'auto' });
        return;
      }
      if (p.startsWith('/agent-auth/')) {
        const rid = decodeURIComponent(p.slice('/agent-auth/'.length));
        await renderAgentAuthPage(rid);
        return;
      }
      if (p === '/kobo-send') {
        await renderKoboSend();
        return;
      }
      if (p === '/account' || p === '/account/') {
        await renderAccountPage();
        return;
      }
      if (p === '/admin' || p === '/admin/') {
        await renderAdmin();
        return;
      }

      renderShell('', `<div class="empty-box">${esc(_t('页面不存在（404）'))} · <a href="/" data-nav style="color:var(--accent)">${esc(_t('返回书架首页'))}</a></div>`);
    } catch (err) {
      if (err && (err.name === 'AbortError' || err.recovered)) return;
      if (seq !== routeSeq) return;
      const msg = (err && err.message) ? String(err.message) : _t('页面加载失败，请稍后重试。');
      if (typeof toast === 'function') toast(msg, 'error');
      const appEl = typeof document !== 'undefined' ? document.getElementById('app') : null;
      if (appEl && typeof renderShell === 'function') {
        renderShell('', html`<div class="card"><h3>${_t('页面加载失败')}</h3><p style="color:var(--text-secondary);font-size:13px;margin:8px 0 14px">${msg}</p><div style="display:flex;gap:8px;flex-wrap:wrap"><button type="button" class="btn btn-primary" id="route-retry-btn">${_t('重新加载')}</button></div></div>`);
        const retryBtn = document.getElementById('route-retry-btn');
        if (retryBtn) {
          retryBtn.onclick = () => {
            void route({ reuseAuth: false, scrollTop, shelfAnchor, authTimeoutMs });
          };
        }
      }
    }
  }

  route();
})();

window.addEventListener('fk115-folder', (event) => {
  const input = document.getElementById('nl-local-path');
  if (input && typeof event.detail === 'string') {
    input.value = event.detail;
    if (typeof input.onchange === 'function') input.onchange(event);
  }
});

