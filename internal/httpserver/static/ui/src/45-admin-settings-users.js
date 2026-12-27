// INVARIANT(§6.1)

/** @param {MangaAlphaInternal} MA */
(function (MA) {
  'use strict';

  // <shard-imports>
  const { state } = MA;
  const {
    api, bytesToMiBInput, closeModal, confirmModal, esc, fmtBytes, fmtMiB, fmtTime,
    mibInputToBytes, openModal, providerLabel, schedulePoll, stopPolling, toast,
  } = MA.core;
  const {
    bindFeedbackTelemetryControls, bumpCoverVersion,
    bindAdminRetainedRecordsCard, renderAdminRetainedRecordsCardHTML,
  } = MA.shelf;
  const { paintAdminUpdateBanner, runAdminSubRender, jumpToSection } = MA.admin;
  // </shard-imports>

  // --- Admin Cache & Settings Tab ---

  function normalizeUpdateVersion(raw) {
    return String(raw || '').trim().replace(/^[vV]/, '');
  }

  function isSelfUpdateBusyState(stName) {
    return ['backing_up', 'downloading', 'verifying', 'extracting', 'installing', 'restarting'].includes(String(stName || ''));
  }

  function selfUpdateLayoutLabel(layout) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    switch (String(layout || '')) {
      case 'standalone': return _t('独立单文件');
      case 'symlink_current': return _t('软链接目录 (current → releases)');
      case 'docker': return _t('Docker 容器');
      case 'android': return _t('Android 客户端');
      case 'go_run': return _t('临时构建目录');
      case 'unsupported': return _t('自定义 / 不可自动替换布局');
      default: return layout ? String(layout) : _t('未检测');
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

  const pprofDownloadInFlight = new Set();

  function serverSupportsFeature(serverInfo, featureName) {
    if (!featureName) return false;
    return Boolean(
      serverInfo
      && typeof serverInfo === 'object'
      && Array.isArray(serverInfo.features)
      && serverInfo.features.includes(featureName)
    );
  }

  function extractDownloadFilename(contentDisposition, fallbackName) {
    const raw = String(contentDisposition || '');
    const utf8Match = /filename\*\s*=\s*UTF-8''([^;]+)/i.exec(raw);
    if (utf8Match && utf8Match[1]) {
      try {
        const decoded = decodeURIComponent(utf8Match[1].trim()).replace(/[/\\]/g, '_');
        if (decoded) return decoded;
      } catch (_) {}
    }
    const quotedMatch = /filename\s*=\s*"([^"]+)"/i.exec(raw) || /filename\s*=\s*([^;\s]+)/i.exec(raw);
    if (quotedMatch && quotedMatch[1]) {
      const cleaned = quotedMatch[1].trim().replace(/^["']|["']$/g, '').replace(/[/\\]/g, '_');
      if (cleaned) return cleaned;
    }
    return fallbackName;
  }

  async function downloadAdminPprofSnapshot(profile, triggerBtn) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const normalized = profile === 'goroutine' ? 'goroutine' : (profile === 'heap' ? 'heap' : '');
    if (!normalized) return false;
    if (pprofDownloadInFlight.has(normalized) || (triggerBtn && triggerBtn.disabled)) return false;

    const origText = triggerBtn ? triggerBtn.textContent : '';
    pprofDownloadInFlight.add(normalized);
    if (triggerBtn) {
      triggerBtn.disabled = true;
      if (typeof triggerBtn.setAttribute === 'function') triggerBtn.setAttribute('aria-busy', 'true');
      triggerBtn.textContent = _t('正在采集快照…');
    }

    try {
      const headers = { 'X-FK115-UI': '1' };
      const uid = state && state.auth && state.auth.authenticated && state.auth.userId ? String(state.auth.userId) : '';
      if (uid) headers['X-FK115-User-Id'] = uid;
      const resp = await fetch(`/admin/api/diagnostics/pprof?profile=${encodeURIComponent(normalized)}`, {
        method: 'GET',
        credentials: 'same-origin',
        headers,
      });
      if (!resp || !resp.ok) {
        let rawMsg = '';
        let errCode = '';
        try {
          const ct = (resp && resp.headers && typeof resp.headers.get === 'function' && resp.headers.get('content-type')) || '';
          if (ct.includes('application/json') && typeof resp.json === 'function') {
            const bodyJson = await resp.json();
            rawMsg = String((bodyJson && (bodyJson.message || bodyJson.error)) || '').trim();
            errCode = String((bodyJson && (bodyJson.code || bodyJson.error)) || '').trim();
          }
        } catch (_) {}
        const status = (resp && Number(resp.status)) || 0;
        const translated = typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.translateApiError === 'function'
          ? MA.i18n.translateApiError(errCode, rawMsg, status)
          : (rawMsg || _t('导出性能快照失败'));
        toast(translated || _t('导出性能快照失败'), 'error');
        return false;
      }

      const blob = await resp.blob();
      const cd = resp.headers && typeof resp.headers.get === 'function' ? resp.headers.get('content-disposition') : '';
      const filename = extractDownloadFilename(cd, `mangaalpha-${normalized}.pprof`);
      const urlApi = typeof URL !== 'undefined' && URL && typeof URL.createObjectURL === 'function' ? URL : null;
      if (urlApi && typeof document !== 'undefined' && typeof document.createElement === 'function') {
        const objectUrl = urlApi.createObjectURL(blob);
        try {
          const link = document.createElement('a');
          link.href = objectUrl;
          link.download = filename;
          link.style.display = 'none';
          if (document.body && typeof document.body.appendChild === 'function') {
            document.body.appendChild(link);
          }
          if (typeof link.click === 'function') link.click();
          if (typeof link.remove === 'function') link.remove();
        } finally {
          const timer = setTimeout(() => {
            try { urlApi.revokeObjectURL(objectUrl); } catch (_) {}
          }, 1000);
          if (timer && typeof timer.unref === 'function') timer.unref();
        }
      }
      toast(_t('已开始下载 {name}', { name: filename }));
      return true;
    } catch (err) {
      toast((err && err.message) || _t('导出性能快照失败'), 'error');
      return false;
    } finally {
      pprofDownloadInFlight.delete(normalized);
      if (triggerBtn && triggerBtn.isConnected !== false) {
        triggerBtn.disabled = false;
        if (typeof triggerBtn.removeAttribute === 'function') triggerBtn.removeAttribute('aria-busy');
        if (origText) triggerBtn.textContent = origText;
      }
    }
  }

  function selfUpdateProgressHTML(upd, tracker) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const t = tracker || {};
    const stName = t.active && t.phase === 'restarting'
      ? 'restarting'
      : (t.active && t.phase === 'completed' ? 'completed' : String((upd && upd.selfUpdateState) || 'idle'));
    if (!stName || stName === 'idle') return '';

    if (stName === 'failed') {
      const errText = (upd && (upd.selfUpdateError || upd.selfUpdateMessage)) || _t('自升级失败');
      return `<div class="update-notice update-notice-danger" id="upd-self-progress-box">${esc(_t('自升级失败：{err}', { err: errText }))}</div>`;
    }

    const stageLabels = {
      downloading: _t('下载安装包'),
      verifying: _t('SHA-256 校验'),
      extracting: _t('解压与版本验证'),
      backing_up: _t('备份数据库'),
      installing: _t('替换程序文件'),
      restarting: _t('平滑重启中'),
      completed: _t('升级完成'),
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
      if (!detail) detail = _t('正在下载更新包…');
    } else if (stName === 'verifying') {
      pct = 55;
    } else if (stName === 'extracting') {
      pct = 72;
    } else if (stName === 'backing_up') {
      pct = 84;
    } else if (stName === 'installing' || stName === 'restarting') {
      pct = 94;
      if (t.active && t.phase === 'restarting') {
        detail = _t('正在等待新版本 {ver} 重新上线（期间短暂断连属正常现象）…', { ver: t.targetVersion || '' });
      }
    } else if (stName === 'completed') {
      pct = 100;
      detail = _t('已升级至 {ver}，正在刷新页面…', { ver: t.targetVersion || (upd && upd.currentVersion) || '' });
    }

    return `
      <div class="update-progress-box" id="upd-self-progress-box">
        <div class="update-progress-head">
          <span><span class="badge badge-accent">${esc(badgeLabel)}</span> ${esc(detail)}</span>
          ${sizeInfo ? `<span style="color:var(--text-muted)">${esc(sizeInfo)}</span>` : ''}
        </div>
        <div class="progress-track"><span style="width:${pct}%"></span></div>
        ${upd && upd.selfUpdateBackupPath ? `<div style="font-size:12px;color:var(--text-muted)">${_t('数据库备份已保存：{path}', { path: `<code>${esc(upd.selfUpdateBackupPath)}</code>` })}</div>` : ''}
      </div>
    `;
  }

  function updateSelfUpdateProgressDOM(upd) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const slot = document.getElementById('upd-self-progress');
    if (slot) {
      slot.innerHTML = selfUpdateProgressHTML(upd, state.selfUpdateTracker);
    }
    const applyBtn = document.getElementById('upd-apply-btn');
    if (applyBtn) {
      const busy = Boolean((state.selfUpdateTracker && state.selfUpdateTracker.active) || isSelfUpdateBusyState(upd && upd.selfUpdateState));
      applyBtn.disabled = busy;
      applyBtn.textContent = busy ? _t('升级进行中…') : _t('一键下载并升级');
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
    const curSeq = (typeof state === 'object' && state ? (state.routeSeq || 0) : 0);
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
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const tracker = state.selfUpdateTracker;
    if (!isSelfUpdatePollingCurrent(tracker)) {
      if (tracker && typeof tracker.routeSeq === 'number') {
        stopSelfUpdateTick(tracker.routeSeq);
      }
      return;
    }
    const boundSeq = typeof tracker.routeSeq === 'number'
      ? tracker.routeSeq
      : ((typeof state === 'object' && state ? (state.routeSeq || 0) : 0));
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
          toast(st.selfUpdateError || _t('自升级失败'), 'error');
          return;
        }
        if (st && st.selfUpdateState === 'idle' && targetVer && normalizeUpdateVersion(st.currentVersion) === normalizeUpdateVersion(targetVer)) {
          tracker.phase = 'completed';
          tracker.active = false;
          stopSelfUpdateTick(boundSeq);
          updateSelfUpdateProgressDOM(st);
          toast(_t('已升级至 {ver}', { ver: st.currentVersion }));
          setTimeout(() => {
            const nowSeq = (typeof state === 'object' && state ? (state.routeSeq || 0) : 0);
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
        slot.innerHTML = `<div class="update-notice update-notice-warn" id="upd-self-progress-box">${esc(_t('等待服务重启超时，请手动刷新页面确认当前运行版本。'))}</div>`;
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
          toast(st.selfUpdateError || _t('自升级失败，已保留原版本运行'), 'error');
          return;
        }
        if (st && targetVer && normalizeUpdateVersion(st.currentVersion) === normalizeUpdateVersion(targetVer)) {
          tracker.phase = 'completed';
          tracker.active = false;
          stopSelfUpdateTick(boundSeq);
          paintAdminUpdateBanner(st);
          updateSelfUpdateProgressDOM(st);
          toast(_t('已升级至 {ver}', { ver: st.currentVersion }));
          setTimeout(() => {
            const nowSeq = (typeof state === 'object' && state ? (state.routeSeq || 0) : 0);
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
    const seq = (typeof state === 'object' && state ? (state.routeSeq || 0) : 0);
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
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    if (typeof openModal !== 'function') return;
    const notesRaw = String((upd && upd.releaseNotes) || '').trim();
    const notesSummary = notesRaw.length > 1200 ? (notesRaw.slice(0, 1200) + '\n…') : notesRaw;
    const dbBytes = Number((upd && upd.dbSizeBytes) || 0);
    const freeBytes = Number((upd && upd.backupFreeBytes) || 0);
    const spaceKnown = Boolean(upd && upd.backupSpaceKnown);
    const reqBytes = requiredBackupBytesEstimate(dbBytes);
    const lowSpace = spaceKnown && freeBytes < reqBytes;

    openModal({
      title: _t('一键下载并升级至 {ver}', { ver: upd.latestVersion || '' }),
      maxWidth: '580px',
      bodyHTML: `
        <div style="display:grid;gap:12px;font-size:13.5px">
          <div style="display:flex;flex-wrap:wrap;gap:8px;align-items:center">
            <span>${_t('当前版本：{ver}', { ver: `<code>${esc(upd.currentVersion || '-')}</code>` })}</span>
            <span>→</span>
            <span>${_t('目标版本：{ver}', { ver: `<span class="badge badge-accent">${esc(upd.latestVersion || '-')}</span>` })}</span>
          </div>
          <div style="display:flex;flex-wrap:wrap;gap:8px;align-items:center;font-size:12.5px;color:var(--text-secondary)">
            <span>${_t('运行平台：{platform}', { platform: `<code>${esc(upd.platform || '-')}</code>` })}</span>
            <span>${_t('部署布局：{layout}', { layout: `<span class="badge">${esc(selfUpdateLayoutLabel(upd.selfUpdateLayout))}</span>` })}</span>
          </div>
          ${notesSummary ? `
            <div>
              <div style="font-size:12.5px;color:var(--text-secondary);margin-bottom:4px">${esc(_t('更新说明摘要'))}</div>
              <pre class="diag-log-view" style="max-height:170px;margin-top:0">${esc(notesSummary)}</pre>
            </div>` : ''}
          <div style="padding:10px 12px;border-radius:var(--radius-sm);border:1px solid var(--border);background:var(--bg-input);display:grid;gap:6px">
            <label class="check-row" for="upd-backup-db-checkbox" style="font-weight:600;color:var(--text)">
              <input type="checkbox" id="upd-backup-db-checkbox">
              <span>${esc(_t('升级前备份数据库'))}</span>
            </label>
            <div id="upd-backup-space-hint" style="font-size:12px;color:var(--text-muted)">
              ${esc(_t('当前数据库（fake-komga-115.db）体积：{db} · 备份盘可用空间：{free}', { db: fmtBytes(dbBytes), free: spaceKnown ? fmtBytes(freeBytes) : _t('未知') }))}
            </div>
            ${lowSpace ? `<div class="update-notice update-notice-warn" id="upd-backup-space-warn" style="margin-bottom:0">${esc(_t('备份盘剩余空间低于建议阈值（约 {size}），勾选备份将被拦截，建议先清理磁盘或取消勾选备份。', { size: fmtBytes(reqBytes) }))}</div>` : ''}
          </div>
          <div style="font-size:12px;color:var(--text-muted)">
            ${esc(_t('升级过程会先下载并严格校验 SHA256SUMS 与新版本可执行文件，校验全部通过后才会短暂重启服务（期间页面将自动重连并刷新）。'))}
          </div>
        </div>
      `,
      footHTML: `
        <button type="button" class="btn btn-sm" id="upd-confirm-cancel">${esc(_t('取消'))}</button>
        <button type="button" class="btn btn-sm btn-primary" id="upd-confirm-submit">${esc(_t('确认并开始升级'))}</button>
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
            submitBtn.textContent = _t('启动升级中…');
            try {
              const nextSt = await api('/admin/api/update/apply', {
                method: 'POST',
                body: { version: upd.latestVersion || '', backupDb },
              });
              if (typeof closeModal === 'function') closeModal();
              state.updateStatus = nextSt;
              paintAdminUpdateBanner(nextSt);
              startSelfUpdateTracking(upd.latestVersion || (nextSt && nextSt.selfUpdateTargetVersion) || '', nextSt);
              toast(_t('已开始下载并校验新版本'));
              if (typeof onStarted === 'function') onStarted(nextSt);
            } catch (err) {
              toast(err.message, 'error');
              submitBtn.disabled = false;
              submitBtn.textContent = _t('确认并开始升级');
            }
          };
        }
      },
    });
  }

  async function renderAdminSettings(body) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const seq = (typeof state === 'object' && state ? (state.routeSeq || 0) : 0);
    const reqSeq = (state.adminSettingsReqSeq = (state.adminSettingsReqSeq || 0) + 1);
    const uid = state.auth?.userId;
    const isCurrent = () => ((typeof state === 'object' && state ? (state.routeSeq || 0) : 0)) === seq
      && reqSeq === state.adminSettingsReqSeq
      && body.isConnected !== false
      && state.auth?.userId === uid;
    const [cache, settings, diagData, updStatus, apwData, serverInfo] = await Promise.all([
      api('/admin/api/cache'),
      api('/admin/api/settings'),
      api('/admin/api/diagnostics?limit=80').catch(() => ({ status: {}, events: [] })),
      api('/admin/api/update/status').catch(() => null),
      api('/admin/api/archive-passwords').catch(() => ({ groups: [], totalPasswords: 0, totalBindings: 0 })),
      api('/api/v1/server/info').catch(() => null),
    ]);
    if (!isCurrent()) return;
    const showPprofExports = typeof serverSupportsFeature === 'function'
      ? serverSupportsFeature(serverInfo, 'admin_on_demand_pprof')
      : Boolean(serverInfo && typeof serverInfo === 'object' && Array.isArray(serverInfo.features) && serverInfo.features.includes('admin_on_demand_pprof'));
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
      cli: _t('命令行 --port'),
      env: _t('环境变量 FK115_PORT'),
      docker: _t('Docker 容器'),
      android: _t('Android 客户端'),
    };
    const portManagedNotice = (managedBy) => {
      if (managedBy === 'cli') return _t('当前监听端口由命令行参数 --port 指定，管理后台已锁定。如需修改，请调整启动参数后重启服务。');
      if (managedBy === 'env') return _t('当前监听端口由环境变量 FK115_PORT 指定，管理后台已锁定。如需修改，请更新环境变量配置后重启服务。');
      if (managedBy === 'docker') return _t('当前运行在 Docker 容器中，端口由容器映射托管（-p / FK115_PORT），管理后台已锁定。如需修改，请调整容器端口映射或环境变量后重建容器。');
      if (managedBy === 'android') return _t('当前运行在 Android 本机内置模式，管理后台已锁定。如需修改局域网服务端口，请前往「手机端设置」调整。');
      return _t('当前监听端口由运行环境托管，不支持在管理后台在线修改。');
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
      if (!events || events.length === 0) return _t('（暂无诊断事件记录）');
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
        <h3>${esc(_t('省流模式全服策略'))}</h3>
        <p class="field-hint">${esc(_t('最大宽度 1280px · JPEG 75% · 保留 /raw 原图出口'))}</p>
        <form class="inline-action-bar" id="admin-low-bandwidth-form">
          <label class="field">
            <span class="visually-hidden">${esc(_t('省流模式全服策略'))}</span>
            <select id="low-bandwidth-policy" name="low_bandwidth_policy">
              <option value="off" ${!settings.low_bandwidth_policy || settings.low_bandwidth_policy === 'off' ? 'selected' : ''}>${esc(_t('默认关闭（各账号可自行开启）'))}</option>
              <option value="default_on" ${settings.low_bandwidth_policy === 'default_on' ? 'selected' : ''}>${esc(_t('全服默认开启（各账号可自行关闭）'))}</option>
              <option value="force_on" ${settings.low_bandwidth_policy === 'force_on' ? 'selected' : ''}>${esc(_t('强制全服开启（锁定个人开关，适合窄带公网）'))}</option>
            </select>
          </label>
          <button type="submit" class="btn btn-primary btn-sm">${esc(_t('保存省流策略'))}</button>
        </form>
      </div>

      <div class="card">
        <div class="section-head" style="flex-wrap:wrap;gap:10px">
          <div>
            <h3 style="margin:0 0 4px">${esc(_t('软件版本与更新检测'))}</h3>
            <div style="font-size:12.5px;color:var(--text-secondary)">
              ${esc(_t('默认每 24 小时后台静默检查一次 GitHub Releases（自动复用「元数据刮削」页配置的网络代理；未配置则直连）。单文件与标准软链接目录部署支持后台一键下载、SHA-256 校验与平滑重启自升级；Docker / 只读 / 开发构建提供明确提示与手动下载链接。'))}
            </div>
          </div>
          <label class="check-row" style="font-weight:600;color:var(--text)">
            <input type="checkbox" id="upd-auto-check" ${upd.autoCheckEnabled !== false ? 'checked' : ''}>
            <span>${esc(_t('每 24 小时自动检查更新'))}</span>
          </label>
        </div>
        <div style="display:flex;flex-wrap:wrap;gap:10px;align-items:center;margin:10px 0;font-size:13px">
          <span>${_t('当前版本：{ver}', { ver: `<code>${esc(upd.currentVersion || '-')}</code>` })}</span>
          <span class="badge">${esc(upd.platform || '-')}</span>
          ${upd.selfUpdateLayout ? `<span class="badge" id="upd-layout-badge">${esc(selfUpdateLayoutLabel(upd.selfUpdateLayout))}</span>` : ''}
          ${upd.inDocker ? `<span class="badge badge-accent">${esc(_t('Docker 容器'))}</span>` : ''}
          ${isAndroidUA ? `<span class="badge badge-accent">${esc(_t('Android 客户端'))}</span>` : ''}
          ${upd.hasUpdate
            ? `<span class="badge badge-accent">${esc(_t('发现新版本：{ver}', { ver: upd.latestVersion }))}</span>`
            : (upd.latestVersion ? `<span class="badge badge-success">${esc(_t('已是最新版本 ({ver})', { ver: upd.latestVersion }))}</span>` : `<span class="badge">${esc(_t('尚未检查'))}</span>`)}
          ${upd.checkedAt ? `<span style="font-size:12px;color:var(--text-muted)">${esc(_t('最近检查：{time}', { time: fmtTime(upd.checkedAt) }))}</span>` : ''}
        </div>
        ${upd.hasUpdate && upd.checksumsUnavailable ? `<div class="update-notice update-notice-warn" id="upd-checksums-unavailable-banner">${upd.releaseUrl
          ? _t('已发现新版本 {ver}，但校验文件（SHA256SUMS）下载受阻，暂无法一键自升级。可在「元数据刮削」页配置代理后重试，或{link}。', { ver: `<strong>${esc(upd.latestVersion)}</strong>`, link: `<a href="${esc(upd.releaseUrl)}" target="_blank" rel="noopener noreferrer" style="color:var(--accent);font-weight:600">${esc(_t('手动前往发布页下载 ↗'))}</a>` })
          : _t('已发现新版本 {ver}，但校验文件（SHA256SUMS）下载受阻，暂无法一键自升级。可在「元数据刮削」页配置代理后重试，或手动前往发布页下载。', { ver: `<strong>${esc(upd.latestVersion)}</strong>` })}</div>` : ''}
        ${upd.lastError && !(upd.hasUpdate && upd.checksumsUnavailable) ? `<div style="font-size:12.5px;color:var(--danger);margin-bottom:10px">${esc(_t('最近检查失败：{err}（若无法直连 GitHub，可在「元数据刮削」页配置网络代理；若刚在『元数据刮削』页填写了代理，请确认已点击『保存刮削设置』而不仅是『测试代理』）', { err: upd.lastError }))}</div>` : ''}
        ${!isAndroidUA && !upd.selfUpdateSupported && upd.selfUpdateReason && !(upd.hasUpdate && upd.checksumsUnavailable) ? `<div class="update-notice" id="upd-self-update-reason">${esc(upd.selfUpdateReason)}</div>` : ''}
        ${upd.inDocker && upd.dockerCommand ? `
          <div style="display:flex;gap:8px;align-items:center;flex-wrap:wrap;margin-bottom:10px">
            <div class="code-box" style="flex:1 1 200px;min-width:0;max-width:100%">${esc(upd.dockerCommand)}</div>
            <button type="button" class="btn btn-sm btn-primary" id="upd-copy-docker">${esc(_t('复制拉取命令'))}</button>
          </div>` : ''}
        <div style="display:flex;flex-wrap:wrap;gap:8px;align-items:center">
          <button type="button" class="btn btn-sm${(canSelfUpdate || (isAndroidUA && upd.hasUpdate) || (!isAndroidUA && !upd.inDocker && upd.hasUpdate && upd.assetUrl)) ? '' : ' btn-primary'}" id="upd-check-now" ${upd.checking || selfUpdateBusy ? 'disabled' : ''}>${esc(upd.checking ? _t('检查中…') : _t('立即检查更新'))}</button>
          ${isAndroidUA && upd.hasUpdate ? `<a class="btn btn-sm btn-primary" href="/__android/settings">${esc(_t('打开手机端下载并校验安装'))}</a>` : ''}
          ${canSelfUpdate ? `<button type="button" class="btn btn-sm btn-primary" id="upd-apply-btn" ${selfUpdateBusy ? 'disabled' : ''}>${esc(selfUpdateBusy ? _t('升级进行中…') : _t('一键下载并升级'))}</button>` : ''}
          ${!isAndroidUA && !upd.inDocker && upd.hasUpdate && upd.assetUrl ? `<a class="btn btn-sm ${canSelfUpdate ? '' : 'btn-primary'}" href="${esc(upd.assetUrl)}" target="_blank" rel="noopener noreferrer">${esc(canSelfUpdate ? _t('手动下载 {name}{size}', { name: upd.assetName, size: upd.assetSize ? ` (${fmtBytes(upd.assetSize)})` : '' }) : _t('下载 {name}{size}', { name: upd.assetName, size: upd.assetSize ? ` (${fmtBytes(upd.assetSize)})` : '' }))}</a>` : ''}
          ${upd.releaseUrl ? `<a class="btn btn-sm" href="${esc(upd.releaseUrl)}" target="_blank" rel="noopener noreferrer">${esc(_t('查看 GitHub Release 页面'))}</a>` : ''}
          ${upd.hasUpdate && !upd.dismissed ? `<button type="button" class="btn btn-sm" id="upd-dismiss-ver">${esc(_t('忽略 {ver}', { ver: upd.latestVersion }))}</button>` : ''}
          ${upd.hasUpdate && upd.dismissed ? `<button type="button" class="btn btn-sm" id="upd-undismiss-ver">${esc(_t('恢复顶部提示'))}</button>` : ''}
        </div>
        <div id="upd-self-progress">${selfUpdateProgressHTML(upd, state.selfUpdateTracker)}</div>
        ${upd.releaseNotes ? `<details style="margin-top:10px" ${upd.hasUpdate ? 'open' : ''}><summary style="cursor:pointer;font-size:12.5px;color:var(--text-secondary)">${esc(_t('查看 {ver} 更新日志', { ver: upd.latestVersion || _t('最新') }))}</summary><pre class="diag-log-view" style="max-height:220px">${esc(upd.releaseNotes)}</pre></details>` : ''}
      </div>

      <div class="card">
        <div class="section-head">
          <h3>${esc(_t('磁盘与数据库缓存统计'))}</h3>
          <button type="button" class="btn btn-sm" data-clear-cache="all">${esc(_t('清空全部缓存'))}</button>
        </div>
        <div class="stat-grid">
          <div class="stat-box">
            <div class="k">${esc(_t('Range 分块缓存（115 / WebDAV）'))}</div>
            <div class="v" style="font-size:17px">${esc(_t('{size} · {count} 块', { size: fmtMiB(rangeStat.bytes), count: rangeStat.files ?? rangeStat.count ?? 0 }))}</div>
            <button type="button" class="btn btn-sm" style="margin-top:8px" data-clear-cache="range">${esc(_t('清理 Range'))}</button>
          </div>
          <div class="stat-box">
            <div class="k">${esc(_t('解压页面缓存'))}</div>
            <div class="v" style="font-size:17px">${esc(_t('{size} · {count} 页', { size: fmtMiB(pageStat.bytes), count: pageStat.files ?? pageStat.count ?? 0 }))}</div>
            <button type="button" class="btn btn-sm" style="margin-top:8px" data-clear-cache="page">${esc(_t('清理页面缓存'))}</button>
          </div>
          <div class="stat-box">
            <div class="k">${esc(_t('归档目录索引 (ZIP/RAR)'))}</div>
            <div class="v" style="font-size:17px">${esc(_t('{count} 本', { count: Number(cache.archiveIndexes || 0).toLocaleString() }))}</div>
            <button type="button" class="btn btn-sm" style="margin-top:8px" data-clear-cache="archive">${esc(_t('清理索引'))}</button>
          </div>
          <div class="stat-box">
            <div class="k">${esc(_t('首卷缩略图缓存'))}</div>
            <div class="v" style="font-size:17px">${esc(_t('{size} · {count} 张', { size: fmtMiB(thumbStat.bytes), count: thumbStat.files ?? thumbStat.count ?? 0 }))}</div>
            <button type="button" class="btn btn-sm" style="margin-top:8px" data-clear-cache="thumbnail">${esc(_t('清理首卷封面'))}</button>
          </div>
          ${koboCache ? `<div class="stat-box">
            <div class="k">${esc(_t('Kobo KePub 缓存'))}</div>
            <div class="v">${esc(_t('{used} / {max} GiB · {count} 本', { used: fmtBytes(koboCache.sizeBytes), max: koboCache.maxBytes / 1024 ** 3, count: koboCache.count }))}</div>
            <button type="button" class="btn btn-sm" data-clear-cache="kobo">${esc(_t('清理 Kobo 缓存'))}</button>
          </div>` : ''}
          <div class="stat-box">
            <div class="k">${esc(_t('Bangumi 懒加载封面缓存'))}</div>
            <div class="v" style="font-size:17px">${esc(_t('{size} · {count} 张', { size: fmtMiB(bgmThumb.bytes), count: bgmThumb.files ?? bgmThumb.count ?? 0 }))}</div>
            <button type="button" class="btn btn-sm" style="margin-top:8px" data-clear-cache="bangumi">${esc(_t('清理 Bgm 封面'))}</button>
          </div>
        </div>
      </div>

      <form class="card kobo-form" id="kobo-settings">
        <h3>${esc(_t('Kobo 转换与上传设置'))}</h3>
        <div class="grid-2">
          <label class="field">${esc(_t('Kobo 转换 QPS'))}<input name="kobo_convert_qps" type="number" min="0.001" step="any" required value="${esc(settings.kobo_convert_qps)}"></label>
          <label class="field">${esc(_t('KePub 缓存上限（GiB）'))}<input name="kobo_cache_max_gib" type="number" min="1" required value="${esc(settings.kobo_cache_max_gib)}"></label>
          <label class="field">${esc(_t('Kobo 服务基础地址'))}<input name="kobo_base_url" type="url" placeholder="${esc(_t('留空自动识别'))}" value="${esc(settings.kobo_base_url)}"></label>
          <label class="field">${esc(_t('单本 EPUB 上限（MiB）'))}<input name="kobo_upload_max_book_mib" type="number" min="1" required value="${esc(settings.kobo_upload_max_book_mib)}"></label>
          <label class="field">${esc(_t('每位用户的上传配额（GiB）'))}<input name="kobo_upload_user_quota_gib" type="number" min="1" required value="${esc(settings.kobo_upload_user_quota_gib)}"></label>
          <label class="field">${esc(_t('外部兼容主机（可选）'))}<input name="kobo_compat_host" type="url" placeholder="${esc(_t('留空使用本机自给自足桩，或填 https://kb.malpha.cc'))}" value="${esc(settings.kobo_compat_host)}"></label>
        </div>
        <label class="check-row"><input name="kobo_offline_compat_enabled" type="checkbox" ${settings.kobo_offline_compat_enabled !== 'false' ? 'checked' : ''}> ${esc(_t('启用 Kobo 离线兼容模式（默认开启，推荐）'))}</label>
        <div><button type="submit" class="btn btn-primary">${esc(_t('保存 Kobo 设置'))}</button></div>
      </form>

      <div class="card" id="admin-listen-port-card">
        <div class="section-head" style="flex-wrap:wrap;gap:8px;margin-bottom:6px">
          <h3 style="margin:0">${esc(_t('服务监听端口'))}</h3>
          <span class="badge ${portEditable ? 'badge-success' : ''}" id="admin-port-mode-badge">${esc(portEditable ? _t('可在线热切换') : _t('由{env}托管', { env: portManagedLabels[portManagedBy] || _t('运行环境') }))}</span>
        </div>
        <p class="field-hint" style="margin-top:0">${esc(portEditable
          ? _t('支持在线热切换 HTTP 监听端口（1024 ~ 65535），生效后无需重启进程；直连访问将自动跳转并重连，反向代理部署需同步更新上游转发端口。')
          : portManagedNotice(portManagedBy))}</p>
        <form class="inline-action-bar" id="admin-listen-port-form">
          <label class="field">
            <span class="visually-hidden">${esc(_t('服务监听端口'))}</span>
            <input type="number" id="admin-listen-port-input" name="port" min="1024" max="65535" step="1" required value="${esc(String(currentListenPort))}" ${portEditable ? '' : 'disabled'}>
          </label>
          <button type="submit" class="btn btn-primary btn-sm" id="admin-listen-port-submit" ${portEditable ? '' : 'disabled'}>${esc(_t('应用新端口'))}</button>
        </form>
        <div id="admin-listen-port-status" class="field-hint" style="margin-top:8px" hidden></div>
      </div>

      <form class="card" id="sys-settings-form">
        <h3>${esc(_t('运行参数与缓存策略'))}</h3>
        <div class="grid-2">
          <div class="field"><label>${esc(_t('115 API 限速 (req/s)'))}</label><input type="text" name="api_rate_per_second" value="${esc(settings.api_rate_per_second || '1')}"></div>
          <div class="field"><label>${esc(_t('115 突发请求上限 (Burst)'))}</label><input type="number" min="1" max="20" step="1" name="api_rate_burst" value="${esc(settings.api_rate_burst || '1')}"><div class="field-hint">${esc(_t('默认 1 最稳妥；风控稳定时设 2~3 可加快点开漫画时的首图响应'))}</div></div>
          <div class="field"><label>${esc(_t('下载直链缓存秒数 (downurl_ttl_seconds)'))}</label><input type="number" name="downurl_ttl_seconds" value="${esc(settings.downurl_ttl_seconds || '1200')}"></div>
          <div class="field"><label>${esc(_t('Range 分块大小 (MiB)'))}</label><input type="number" step="0.25" min="0.25" name="range_block_size_mib" value="${esc(bytesToMiBInput(settings.range_block_size, 1))}"></div>
          <div class="field"><label>${esc(_t('Range 缓存上限 (MiB)'))}</label><input type="number" step="1" min="0" name="range_cache_max_mib" value="${esc(bytesToMiBInput(settings.range_cache_max_bytes, 10240))}"></div>
          <div class="field"><label>${esc(_t('页面缓存上限 (MiB)'))}</label><input type="number" step="1" min="0" name="page_cache_max_mib" value="${esc(bytesToMiBInput(settings.page_cache_max_bytes, 5120))}"></div>
          <div class="field"><label>${esc(_t('向后预读页数 (page_prefetch_count)'))}</label><input type="number" name="page_prefetch_count" value="${esc(settings.page_prefetch_count || '2')}"></div>
          <div class="field"><label>${esc(_t('单页最大允许体积 (MiB)'))}</label><input type="number" step="1" min="1" name="max_page_size_mib" value="${esc(bytesToMiBInput(settings.max_page_size, 100))}"></div>
          <div class="field"><label>${esc(_t('下一卷索引预热阈值（剩余页数 1-100）'))}</label><input type="number" name="volume_index_prefetch_remaining_pages" value="${esc(settings.volume_index_prefetch_remaining_pages || '10')}"></div>
          <div class="field">
            <label for="sys-default-cover-policy">${esc(_t('默认封面优先级'))}</label>
            <select id="sys-default-cover-policy" name="default_cover_policy">
              <option value="metadata_first" ${(!settings.default_cover_policy || settings.default_cover_policy === 'metadata_first') ? 'selected' : ''}>${esc(_t('元数据封面优先（默认）'))}</option>
              <option value="local_first" ${settings.default_cover_policy === 'local_first' ? 'selected' : ''}>${esc(_t('本地封面优先'))}</option>
            </select>
            <div class="field-hint">${esc(_t('未提取第 1 页时自动用外源封面兜底，绝不扫库拆包。'))}</div>
          </div>
        </div>
        <div style="display:flex;flex-direction:column;gap:10px;margin:10px 0 16px">
          <label class="check-row"><input type="checkbox" name="volume_index_prefetch_enabled" ${settings.volume_index_prefetch_enabled === 'true' ? 'checked' : ''}><span>${esc(_t('启用下一卷目录索引自动预热'))}</span></label>
          <div>
            <label class="check-row"><input type="checkbox" id="sys-eink-server-offload" name="eink_server_offload_enabled" ${settings.eink_server_offload_enabled !== 'false' && settings.eink_server_offload_enabled !== false ? 'checked' : ''}><span>${esc(_t('电纸书服务端实时算力卸载（默认开启）'))}</span></label>
            <div class="field-hint" style="margin:4px 0 0 24px">${esc(_t('允许 KOReader 插件与墨水屏专版将仿 KCC 切边、抗摩尔纹与 16 级抖动卸载到服务端实时处理。'))}</div>
          </div>
          <div>
            <label class="check-row"><input type="checkbox" id="sys-allow-downstream-mount" name="allow_downstream_mount" ${settings.allow_downstream_mount === 'true' || settings.allow_downstream_mount === true ? 'checked' : ''}><span>${esc(_t('允许下游 MangaAlpha 实例挂载本机物理书库（默认关闭）'))}</span></label>
            <div class="field-hint" style="margin:4px 0 0 24px">${_t('开启后，获得「允许远端挂载」授权的下游同族 MangaAlpha 实例可将对应物理书库的整库目录元数据同步过去；具体授权请在「{link}」中逐项勾选。', { link: `<a href="/admin?tab=users" data-nav style="color:var(--accent)">${esc(_t('用户管理'))}</a>` })}</div>
          </div>
        </div>
        <p style="margin:0 0 8px;font-size:12px;color:var(--text-muted)">${esc(_t('请在「书库管理」的「定时任务」中配置定时扫库、元数据刮削与自动补封面。'))}</p>
        <p style="margin:0 0 14px;font-size:12px;color:var(--text-muted)">${_t('NSFW 访问权限请在「{usersLink}」授予，个人前台显示开关请在「{accountLink}」调整。', { usersLink: `<a href="/admin?tab=users" data-nav style="color:var(--accent)">${esc(_t('用户管理'))}</a>`, accountLink: `<a href="/account" data-nav style="color:var(--accent)">${esc(_t('账号设置'))}</a>` })}</p>
        <button type="submit" class="btn btn-primary">${esc(_t('保存系统设置'))}</button>
      </form>

      <div class="card">
        <div class="section-head" style="margin-bottom:8px">
          <h3 style="margin:0">${esc(_t('已记住的压缩包密码（全服共享 · {groups} 组 · {bindings} 本）', { groups: apwGroups.length, bindings: apwTotalBindings }))}</h3>
          ${apwGroups.length > 0 ? `<button type="button" class="btn btn-sm" id="apw-clear-all">${esc(_t('全部清空'))}</button>` : ''}
        </div>
        <p style="font-size:12.5px;color:var(--text-secondary);margin-top:0">${esc(_t('在网页阅读器打开加密 ZIP / RAR 并输入正确密码后会自动记住并绑定对应漫画，同文件夹其它文件也会自动尝试复用。删除或清空密码后将同步清理对应解密页缓存，下次打开会重新提示输入密码。'))}</p>
        ${apwGroups.length === 0 ? `<div class="empty-box" style="padding:18px">${esc(_t('暂未记住任何压缩包密码。'))}</div>` : `
          <div style="display:grid;gap:12px">
            ${apwGroups.map((g, idx) => `
              <div style="border:1px solid var(--border);border-radius:10px;padding:12px 14px;background:var(--bg-soft, var(--bg))">
                <div style="display:flex;align-items:center;justify-content:space-between;gap:10px;flex-wrap:wrap;margin-bottom:8px">
                  <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">
                    <span class="badge">${esc(_t('密码 #{num}', { num: idx + 1 }))}</span>
                    <code data-apw-text="${esc(g.id)}" data-apw-shown="0" style="font-size:13px;padding:2px 8px;border-radius:6px;background:var(--bg-input)">••••••••</code>
                    <button type="button" class="btn btn-sm" data-apw-toggle="${esc(g.id)}">${esc(_t('显示'))}</button>
                    <span style="font-size:12px;color:var(--text-muted)">${esc(_t('绑定 {count} 本 · 更新于 {time}', { count: (g.bindings || []).length, time: fmtTime(g.updatedAt) }))}</span>
                  </div>
                  <button type="button" class="btn btn-sm" data-apw-del-group="${esc(g.id)}">${esc(_t('删除此密码'))}</button>
                </div>
                ${(g.bindings || []).length === 0 ? `<div style="font-size:12px;color:var(--text-muted)">${esc(_t('暂无可见绑定条目'))}</div>` : `
                  <div class="table-wrap"><table class="data-table">
                    <thead><tr><th>${esc(_t('作品'))}</th><th>${esc(_t('卷名'))}</th><th>${esc(_t('书库'))}</th><th>${esc(_t('绑定时间'))}</th><th>${esc(_t('操作'))}</th></tr></thead>
                    <tbody>
                      ${(g.bindings || []).map((b) => `
                        <tr>
                          <td>${b.seriesId ? `<a href="/series/${encodeURIComponent(b.seriesId)}" data-nav style="color:var(--accent)">${esc(b.seriesTitle || b.seriesId)}</a>` : esc(b.seriesTitle || '—')}</td>
                          <td style="font-size:12.5px">${esc(b.bookName)}</td>
                          <td style="font-size:12px;color:var(--text-secondary)">${esc(b.libraryName || '—')}</td>
                          <td style="font-size:12px;color:var(--text-muted)">${fmtTime(b.updatedAt)}</td>
                          <td><button type="button" class="btn btn-sm" data-apw-del-binding="${esc(b.bookId)}">${esc(_t('解绑'))}</button></td>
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
            <h3 style="margin:0 0 4px">${esc(_t('脱敏诊断日志与排障导出'))}</h3>
            <div style="font-size:12.5px;color:var(--text-secondary)">
              ${esc(_t('仅按白名单记录启动、扫描、归档索引、单页读取、WebDAV/SAF 错误与耗时；自动脱敏凭据、Cookie、API Key、URL 与私人路径，本地限量轮转（上限约 2 MiB，不自动上传）。'))}
            </div>
          </div>
          <label class="check-row" style="font-weight:600;color:var(--text)">
            <input type="checkbox" id="diag-verbose-toggle" ${diagStatus.verbose ? 'checked' : ''}>
            <span>${esc(_t('详细排障模式'))}</span>
          </label>
        </div>
        <div style="display:flex;flex-wrap:wrap;gap:10px;align-items:center;margin:10px 0 8px;font-size:12.5px;color:var(--text-muted)">
          <span class="badge ${diagStatus.verbose ? 'badge-accent' : ''}">${esc(diagStatus.verbose ? _t('详细模式') : _t('精简模式（默认）'))}</span>
          <span>${esc(_t('已记录 {count} 条 · 占用 {size}', { count: Number(diagStatus.eventsCount || 0).toLocaleString(), size: fmtBytes(diagStatus.totalBytes || 0) }))}</span>
          ${diagStatus.hasAndroidLog ? `<span class="badge badge-success">${esc(_t('含 Android 原生事件'))}</span>` : ''}
          <button type="button" class="btn btn-sm" id="diag-refresh-btn">${esc(_t('刷新预览'))}</button>
          ${isAndroidUA
            ? `<a class="btn btn-sm btn-primary" href="/__android/settings">${esc(_t('前往手机端设置导出 (.txt)'))}</a>`
            : `<a class="btn btn-sm btn-primary" href="/admin/api/diagnostics/export" download>${esc(_t('导出诊断报告 (.txt)'))}</a>`}
          ${showPprofExports && !isAndroidUA ? `
            <button type="button" class="btn btn-sm" id="diag-pprof-heap-btn" data-diag-pprof="heap">${esc(_t('导出堆内存快照 (Heap pprof)'))}</button>
            <button type="button" class="btn btn-sm" id="diag-pprof-goroutine-btn" data-diag-pprof="goroutine">${esc(_t('导出协程快照 (Goroutine pprof)'))}</button>` : ''}
          <button type="button" class="btn btn-sm" id="diag-clear-btn">${esc(_t('清空日志'))}</button>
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
        if (err && err.name !== 'AbortError' && !err.recovered) toast(err.message || _t('刷新失败'), 'error');
      }));

    if (updCheckBtn) {
      updCheckBtn.onclick = async () => {
        updCheckBtn.disabled = true;
        updCheckBtn.textContent = _t('检查中…');
        try {
          const st = await api('/admin/api/update/check', { method: 'POST' });
          state.updateStatus = st;
          paintAdminUpdateBanner(st);
          if (st && st.hasUpdate && st.checksumsUnavailable) toast(_t('发现新版本 {ver}，但校验文件下载受阻', { ver: st.latestVersion }));
          else if (st && st.lastError) toast(_t('检查失败：{err}', { err: st.lastError }), 'error');
          else if (st && st.hasUpdate) toast(_t('发现新版本 {ver}', { ver: st.latestVersion }));
          else toast(_t('当前已是最新版本'));
          void refreshSettings();
        } catch (err) {
          toast(err.message, 'error');
          updCheckBtn.disabled = false;
          updCheckBtn.textContent = _t('立即检查更新');
        }
      };
    }
    const updAutoToggle = document.getElementById('upd-auto-check');
    if (updAutoToggle) {
      updAutoToggle.onchange = async (e) => {
        const autoCheckEnabled = e.target.checked;
        try {
          state.updateStatus = await api('/admin/api/update/config', { method: 'PUT', body: { autoCheckEnabled } });
          toast(autoCheckEnabled ? _t('已开启每 24 小时自动检查更新') : _t('已关闭后台自动检查更新'));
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
          toast(_t('已复制 Docker 拉取命令'));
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
          toast(_t('已忽略 {ver} 的顶部提醒', { ver: upd.latestVersion }));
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
        if (!(await confirmModal(_t('确认清理缓存 ({type})？', { type: ct }), { title: _t('清理缓存'), confirmText: _t('确认清理') }))) return;
        if (!btn.isConnected) return;
        try {
          await api(`/admin/api/cache/${encodeURIComponent(ct)}`, { method: 'DELETE' });
          bumpCoverVersion();
          toast(_t('缓存清理完成'));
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
        if (bandwidthForm.isConnected) toast(_t('省流策略已保存'));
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
        toast(_t('Kobo 设置已保存'));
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
        toast(_t('监听端口必须在 1024 到 65535 之间'), 'error');
        return;
      }
      portInput.disabled = true;
      if (portSubmit) portSubmit.disabled = true;
      const probeRouteSeq = (typeof state === 'object' && state ? (state.routeSeq || 0) : 0);
      const isProbeCurrent = () => {
        const nowSeq = (typeof state === 'object' && state ? (state.routeSeq || 0) : 0);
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
          toast(_t('监听端口保持为 {port}', { port: appliedPort }));
          return;
        }
        const browserPort = effectiveLocationPort(typeof location !== 'undefined' ? location : null);
        if (browserPort === prevPort && typeof location !== 'undefined') {
          redirecting = true;
          const targetURL = buildPortTargetURL(location, appliedPort, '/admin?tab=settings');
          const healthURL = buildPortTargetURL(location, appliedPort, '/health');
          const msg = _t('端口已热切换至 {port}，正在自动跳转并重连…', { port: appliedPort });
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
          const proxyMsg = _t('服务已在 {port} 监听生效，请同步更新反向代理上游转发端口。', { port: appliedPort });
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
        ['range_block_size', 'range_block_size_mib', _t('Range 分块大小')],
        ['range_cache_max_bytes', 'range_cache_max_mib', _t('Range 缓存上限')],
        ['page_cache_max_bytes', 'page_cache_max_mib', _t('页面缓存上限')],
        ['max_page_size', 'max_page_size_mib', _t('单页最大允许体积')],
      ];
      for (const [byteKey, mibField, label] of mibPairs) {
        const converted = mibInputToBytes(fd.get(mibField));
        if (converted === null) {
          toast(_t('{label} 请输入有效的非负数字 (MiB)', { label }), 'error');
          return;
        }
        payload[byteKey] = converted;
      }
      const rawCoverPolicy = String(fd.get('default_cover_policy') || '').trim();
      if (rawCoverPolicy === 'local_first' || rawCoverPolicy === 'metadata_first') {
        payload.default_cover_policy = rawCoverPolicy;
      } else {
        payload.default_cover_policy = 'metadata_first';
      }
      ['volume_index_prefetch_enabled']
        .forEach((k) => { payload[k] = e.target.elements[k].checked ? 'true' : 'false'; });
      const offloadEl = e.target.elements && e.target.elements.eink_server_offload_enabled;
      payload.eink_server_offload_enabled = offloadEl ? (offloadEl.checked ? 'true' : 'false') : 'true';
      const allowDownstreamEl = e.target.elements && e.target.elements.allow_downstream_mount;
      const prevAllowDownstream = settings.allow_downstream_mount === 'true' || settings.allow_downstream_mount === true;
      const nextAllowDownstream = allowDownstreamEl ? Boolean(allowDownstreamEl.checked) : prevAllowDownstream;
      if (!prevAllowDownstream && nextAllowDownstream && typeof confirmModal === 'function') {
        const confirmed = await confirmModal(
          _t('开启后，下游已获授权的同族 MangaAlpha 实例将可将你开放「允许远端挂载」的物理书库整库目录元数据同步过去（仍受用户级与书库级权限约束）。确认开启？'),
          { title: _t('开启下游远端书库挂载'), confirmText: _t('确认开启'), danger: false },
        );
        if (!confirmed) {
          if (allowDownstreamEl) allowDownstreamEl.checked = false;
          return;
        }
      }
      if (allowDownstreamEl && (Object.prototype.hasOwnProperty.call(settings, 'allow_downstream_mount') || nextAllowDownstream !== prevAllowDownstream)) {
        payload.allow_downstream_mount = nextAllowDownstream ? 'true' : 'false';
      }
      try {
        await api('/admin/api/settings', { method: 'PUT', body: payload });
        if (state.auth) state.auth.defaultCoverPolicy = payload.default_cover_policy;
        state.taxonomies.loaded = false;
        if (typeof bumpCoverVersion === 'function') bumpCoverVersion();
        toast(_t('系统设置已保存'));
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
          btn.textContent = _t('显示');
        } else {
          codeEl.textContent = apwPwMap.get(gid) || '';
          codeEl.setAttribute('data-apw-shown', '1');
          btn.textContent = _t('隐藏');
        }
      };
    });
    const apwClearBtn = document.getElementById('apw-clear-all');
    if (apwClearBtn) {
      apwClearBtn.onclick = async () => {
        if (!(await confirmModal(_t('确认清空全部已记住的压缩包密码？对应加密卷缓存也将同步清理，下次打开需重新输入密码。'), { title: _t('清空压缩包密码'), confirmText: _t('确认清空') }))) return;
        if (!apwClearBtn.isConnected) return;
        try {
          await api('/admin/api/archive-passwords', { method: 'DELETE' });
          toast(_t('已清空全部压缩包密码'));
          void refreshSettings();
        } catch (err) { toast(err.message, 'error'); }
      };
    }
    body.querySelectorAll('button[data-apw-del-group]').forEach((btn) => {
      btn.onclick = async () => {
        if (!(await confirmModal(_t('确认删除此条已记住的密码并解除名下全部漫画绑定？'), { title: _t('删除压缩包密码'), confirmText: _t('确认删除') }))) return;
        if (!btn.isConnected) return;
        try {
          await api(`/admin/api/archive-passwords/${encodeURIComponent(btn.getAttribute('data-apw-del-group'))}`, { method: 'DELETE' });
          toast(_t('压缩包密码已删除'));
          void refreshSettings();
        } catch (err) { toast(err.message, 'error'); }
      };
    });
    body.querySelectorAll('button[data-apw-del-binding]').forEach((btn) => {
      btn.onclick = async () => {
        try {
          await api(`/admin/api/archive-passwords/bindings/${encodeURIComponent(btn.getAttribute('data-apw-del-binding'))}`, { method: 'DELETE' });
          toast(_t('已解除该卷密码绑定'));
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
          toast(verbose ? _t('已开启详细诊断记录') : _t('已切换回精简诊断记录'));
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
    const pprofBtnMap = [
      ['diag-pprof-heap-btn', 'heap'],
      ['diag-pprof-goroutine-btn', 'goroutine'],
    ];
    for (const [btnId, profile] of pprofBtnMap) {
      const btn = (typeof body.querySelector === 'function' && body.querySelector(`#${btnId}`)) || document.getElementById(btnId);
      if (btn) {
        btn.onclick = () => {
          if (typeof downloadAdminPprofSnapshot === 'function') {
            void downloadAdminPprofSnapshot(profile, btn);
          }
        };
      }
    }
    const diagClearBtn = document.getElementById('diag-clear-btn');
    if (diagClearBtn) {
      diagClearBtn.onclick = async () => {
        if (!(await confirmModal(_t('确认清空当前所有本地诊断日志？'), { title: _t('清空诊断日志'), confirmText: _t('确认清空') }))) return;
        if (!diagClearBtn.isConnected) return;
        try {
          await api('/admin/api/diagnostics', { method: 'DELETE' });
          toast(_t('诊断日志已清空'));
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

  // --- Admin Multi-User Management Tab ---

  async function renderAdminUsers(body) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const seq = (typeof state === 'object' && state ? (state.routeSeq || 0) : 0);
    const reqSeq = (state.adminUsersReqSeq = (state.adminUsersReqSeq || 0) + 1);
    const uid = state.auth?.userId || '';
    const [users, libs] = await Promise.all([
      api('/admin/api/users'),
      api('/admin/api/libraries'),
    ]);
    const curSeq = (typeof state === 'object' && state ? (state.routeSeq || 0) : 0);
    if (curSeq !== seq || reqSeq !== state.adminUsersReqSeq || body?.isConnected === false || (state.auth?.userId || '') !== uid) return;
    const userList = Array.isArray(users) ? users : [];
    const topLibs = (Array.isArray(libs) ? libs : []).filter((l) => !l.unionParentId);
    const libNameMap = new Map(topLibs.map((l) => [l.id, l.name]));

    const renderLibScopeBadges = (u) => {
      const mountIds = Array.isArray(u.mountableLibraryIds) ? u.mountableLibraryIds : [];
      const mountBadge = u.role !== 'admin' && mountIds.length > 0
        ? ` <span class="badge badge-success" title="${esc(_t('允许被下游同族 MangaAlpha 远端挂载的物理书库'))}">${esc(_t('可远端挂载 {count} 库', { count: mountIds.length }))}</span>`
        : '';
      if (u.role === 'admin' || u.allLibraries) {
        return `<span class="badge badge-accent">${esc(_t('全部可见书库'))}</span>${mountBadge}`;
      }
      const ids = Array.isArray(u.allowedLibraryIds) ? u.allowedLibraryIds : [];
      if (ids.length === 0) {
        return `<span class="badge badge-danger">${esc(_t('未分配任何书库'))}</span>`;
      }
      return ids.map((lid) => `<span class="badge">${esc(libNameMap.get(lid) || lid)}</span>`).join(' ') + mountBadge;
    };

    body.innerHTML = `
      <div class="card">
        <div class="section-head" style="margin-bottom:8px">
          <h3 style="margin:0">${esc(_t('多用户与权限管理（{count} 个账号）', { count: userList.length }))}</h3>
          <button type="button" class="btn btn-primary btn-sm" id="btn-create-user">${esc(_t('+ 新建普通用户'))}</button>
        </div>
        <p style="font-size:12.5px;color:var(--text-secondary);margin-top:0;line-height:1.65">
          ${_t('每位普通用户拥有完全独立的{items}；同时支持按账号精细控制可访问的书库范围与 NSFW 权限。普通用户不可访问管理后台、不可编辑作品元数据或自行修改用户名。', { items: `<strong>${esc(_t('阅读进度、阅读历史、收藏夹、阅读列表、内置阅读器设置、API Key 与 Bangumi 进度追踪器'))}</strong>` })}
        </p>
        <div class="table-wrap"><table class="data-table">
          <thead>
            <tr>
              <th>${esc(_t('用户名'))}</th>
              <th>${esc(_t('角色 / 状态'))}</th>
              <th>${esc(_t('书库权限'))}</th>
              <th>${esc(_t('NSFW 权限'))}</th>
              <th>${esc(_t('会话 / Key'))}</th>
              <th>${esc(_t('操作'))}</th>
            </tr>
          </thead>
          <tbody>
            ${userList.map((u) => {
              const isPrimaryAdmin = u.role === 'admin';
              const nsfwBadge = isPrimaryAdmin
                ? `<span class="badge badge-accent">${esc(u.showNsfw ? _t('允许（当前开启）') : _t('允许（当前隐藏）'))}</span>`
                : (u.allowNsfw
                  ? `<span class="badge badge-success">${esc(u.showNsfw ? _t('已授权（当前开启）') : _t('已授权（当前隐藏）'))}</span>`
                  : `<span class="badge">${esc(_t('禁止'))}</span>`);
              return `
                <tr>
                  <td>
                    <strong>${esc(u.username)}</strong>
                    <div style="font-size:11.5px;color:var(--text-muted)">${esc(_t('创建于 {time}', { time: fmtTime(u.createdAt) }))}</div>
                  </td>
                  <td>
                    <span class="badge ${isPrimaryAdmin ? 'badge-accent' : ''}">${esc(isPrimaryAdmin ? _t('主管理员') : _t('普通用户'))}</span>
                    ${u.enabled ? `<span class="badge badge-success">${esc(_t('正常'))}</span>` : `<span class="badge badge-danger">${esc(_t('已停用'))}</span>`}
                  </td>
                  <td class="cell-wrap">${renderLibScopeBadges(u)}</td>
                  <td>${nsfwBadge}</td>
                  <td style="font-size:12px;color:var(--text-secondary)">${esc(_t('{sessions} 会话 · {keys} Key', { sessions: Number(u.sessionCount || 0), keys: Number(u.apiKeyCount || 0) }))}</td>
                  <td>
                    ${isPrimaryAdmin
                      ? `<a href="/admin?tab=security" data-nav class="btn btn-sm">${esc(_t('管理凭据'))}</a>`
                      : `<div class="table-actions">
                          <button type="button" class="btn btn-sm" data-usr-edit="${esc(u.id)}">${esc(_t('编辑权限'))}</button>
                          <button type="button" class="btn btn-sm" data-usr-reset="${esc(u.id)}">${esc(_t('重置密码'))}</button>
                          <button type="button" class="btn btn-sm" data-usr-toggle="${esc(u.id)}" data-usr-enabled="${u.enabled ? '1' : '0'}">${esc(u.enabled ? _t('停用') : _t('启用'))}</button>
                          <button type="button" class="btn btn-sm" data-usr-kick="${esc(u.id)}">${esc(_t('下线'))}</button>
                          <button type="button" class="btn btn-sm" data-usr-del="${esc(u.id)}">${esc(_t('删除'))}</button>
                        </div>`}
                  </td>
                </tr>`;
            }).join('')}
          </tbody>
        </table></div>
      </div>
    `;

    if (!body || !body.isConnected) return;
    const refreshUsers = () => (typeof runAdminSubRender === 'function'
      ? runAdminSubRender('users', body, () => renderAdminUsers(body))
      : renderAdminUsers(body).catch((err) => {
        if (err && err.name !== 'AbortError' && !err.recovered) toast(err.message || _t('刷新失败'), 'error');
      }));
    const userByID = new Map(userList.map((u) => [u.id, u]));

    const createBtn = body.querySelector('#btn-create-user');
    if (createBtn) {
      createBtn.onclick = () => {
        openUserFormModal(null, topLibs, refreshUsers);
      };
    }

    body.querySelectorAll('button[data-usr-edit]').forEach((btn) => {
      btn.onclick = () => {
        const u = userByID.get(btn.getAttribute('data-usr-edit'));
        if (u) openUserFormModal(u, topLibs, refreshUsers);
      };
    });

    body.querySelectorAll('button[data-usr-reset]').forEach((btn) => {
      btn.onclick = () => {
        const u = userByID.get(btn.getAttribute('data-usr-reset'));
        if (!u) return;
        openModal({
          title: _t('重置用户「{name}」的登录密码', { name: u.username }),
          maxWidth: '460px',
          bodyHTML: `
            <form id="usr-reset-form">
              <p style="font-size:12.5px;color:var(--text-secondary);margin-top:0">${esc(_t('重置密码后该用户的所有活跃浏览器会话将立即下线，需要使用新密码重新登录。'))}</p>
              <div class="field">
                <label>${esc(_t('新密码（至少 8 位）'))}</label>
                <input type="password" id="usr-reset-pw" autocomplete="new-password" required minlength="8">
              </div>
              <div class="field">
                <label>${esc(_t('确认新密码'))}</label>
                <input type="password" id="usr-reset-pw2" autocomplete="new-password" required minlength="8">
              </div>
              <button type="submit" class="btn btn-primary">${esc(_t('确认重置密码'))}</button>
            </form>`,
          onMount: () => {
            document.getElementById('usr-reset-form').onsubmit = async (e) => {
              e.preventDefault();
              const pw = document.getElementById('usr-reset-pw').value;
              const pw2 = document.getElementById('usr-reset-pw2').value;
              if (pw.length < 8) { toast(_t('密码至少需要 8 位字符'), 'error'); return; }
              if (pw !== pw2) { toast(_t('两次输入的密码不一致'), 'error'); return; }
              try {
                await api(`/admin/api/users/${encodeURIComponent(u.id)}/reset-password`, {
                  method: 'POST',
                  body: { password: pw },
                });
                closeModal();
                toast(_t('已重置「{name}」的密码', { name: u.username }));
                void refreshUsers();
              } catch (err) { toast(err.message, 'error'); }
            };
          },
        });
      };
    });

    body.querySelectorAll('button[data-usr-toggle]').forEach((btn) => {
      btn.onclick = async () => {
        const uid = btn.getAttribute('data-usr-toggle');
        const u = userByID.get(uid);
        if (!u) return;
        const nextEnabled = !u.enabled;
        if (!nextEnabled) {
          const confirmed = await confirmModal(
            _t('确认停用用户「{name}」？\n停用后将立即强制下线其所有会话，且其 API Key 与 Komga / OPDS Basic 登录将被拒绝；其阅读进度与收藏夹数据会保留，重新启用即可恢复。', { name: u.username }),
            { title: _t('停用用户'), confirmText: _t('确认停用') },
          );
          if (!confirmed || !btn.isConnected) return;
        }
        try {
          await api(`/admin/api/users/${encodeURIComponent(uid)}`, {
            method: 'PUT',
            body: { enabled: nextEnabled },
          });
          toast(nextEnabled ? _t('已启用用户「{name}」', { name: u.username }) : _t('已停用用户「{name}」', { name: u.username }));
          void refreshUsers();
        } catch (err) { toast(err.message, 'error'); }
      };
    });

    body.querySelectorAll('button[data-usr-kick]').forEach((btn) => {
      btn.onclick = async () => {
        const uid = btn.getAttribute('data-usr-kick');
        const u = userByID.get(uid);
        if (!u) return;
        if (!(await confirmModal(_t('确认将用户「{name}」的所有登录会话强制下线？', { name: u.username }), { title: _t('强制下线'), confirmText: _t('确认下线') }))) return;
        if (!btn.isConnected) return;
        try {
          const res = await api(`/admin/api/users/${encodeURIComponent(uid)}/kick`, { method: 'POST' });
          toast(_t('已下线 {count} 个会话', { count: Number(res?.kickedSessions || 0) }));
          void refreshUsers();
        } catch (err) { toast(err.message, 'error'); }
      };
    });

    body.querySelectorAll('button[data-usr-del]').forEach((btn) => {
      btn.onclick = async () => {
        const uid = btn.getAttribute('data-usr-del');
        const u = userByID.get(uid);
        if (!u) return;
        const confirmed = await confirmModal(
          _t('确认永久删除用户「{name}」？\n此操作将彻底清除该用户的阅读进度、阅读历史、收藏夹、阅读列表、API Key 与个人 Bangumi 追踪配置，且不可恢复（不会影响共享书库或其他用户）。', { name: u.username }),
          { title: _t('永久删除用户'), confirmText: _t('永久删除') },
        );
        if (!confirmed || !btn.isConnected) return;
        try {
          await api(`/admin/api/users/${encodeURIComponent(uid)}`, { method: 'DELETE' });
          toast(_t('已删除用户「{name}」', { name: u.username }));
          void refreshUsers();
        } catch (err) { toast(err.message, 'error'); }
      };
    });
  }

  function openUserFormModal(existing, topLibs, onSaved) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const isEdit = Boolean(existing);
    const curAllLibs = isEdit ? Boolean(existing.allLibraries) : true;
    const curAllowedSet = new Set(isEdit && Array.isArray(existing.allowedLibraryIds) ? existing.allowedLibraryIds : []);
    const curMountableSet = new Set(isEdit && Array.isArray(existing.mountableLibraryIds) ? existing.mountableLibraryIds : []);
    const curAllowNSFW = isEdit ? Boolean(existing.allowNsfw) : false;
    const isPhysMountableLib = (l) => Boolean(l && l.providerType !== 'union' && l.providerType !== 'remote_ma' && l.providerType !== 'suwayomi');
    const isAdminOnlyRemoteLib = (l) => Boolean(l && l.providerType === 'remote_ma');
    const physMountableLibs = topLibs.filter(isPhysMountableLib);
    const adminOnlyRemoteLibIds = new Set(topLibs.filter(isAdminOnlyRemoteLib).map((l) => l.id));

    openModal({
      title: isEdit ? _t('编辑用户「{name}」', { name: existing.username }) : _t('新建普通用户'),
      maxWidth: '580px',
      bodyHTML: `
        <form id="usr-form">
          <div class="field">
            <label>${esc(_t('用户名（2–64 个字符，普通用户不可自行修改）'))}</label>
            <input type="text" id="usr-f-name" value="${esc(isEdit ? existing.username : '')}" required minlength="2" maxlength="64" placeholder="${esc(_t('例如：alice'))}">
          </div>
          ${!isEdit ? `
            <div class="field">
              <label>${esc(_t('初始密码（至少 8 位）'))}</label>
              <input type="password" id="usr-f-pw" autocomplete="new-password" required minlength="8" placeholder="${esc(_t('至少 8 位字符'))}">
            </div>
            <div class="field">
              <label>${esc(_t('确认初始密码'))}</label>
              <input type="password" id="usr-f-pw2" autocomplete="new-password" required minlength="8" placeholder="${esc(_t('再次输入密码'))}">
            </div>` : ''}
          <div class="field">
            <label>${esc(_t('书库访问范围'))}</label>
            <div style="display:flex;gap:14px;flex-wrap:wrap;margin-bottom:8px">
              <label class="check-row"><input type="radio" name="usr-lib-mode" value="all" ${curAllLibs ? 'checked' : ''}><span>${esc(_t('全部可见书库（含未来新建书库）'))}</span></label>
              <label class="check-row"><input type="radio" name="usr-lib-mode" value="custom" ${!curAllLibs ? 'checked' : ''}><span>${esc(_t('仅允许指定书库'))}</span></label>
            </div>
            <div id="usr-all-mount-wrap" style="${curAllLibs && physMountableLibs.length > 0 ? '' : 'display:none'}">
              <div class="field-hint" style="margin-bottom:6px">${esc(_t('允许被下游同族 MangaAlpha 远端挂载的物理书库（默认全部关闭，仅显式勾选的物理书库可导出快照）：'))}</div>
              <div class="org-picker-list">
                ${physMountableLibs.map((l) => `
                  <label class="org-check-item">
                    <input type="checkbox" name="usr-all-mount" value="${esc(l.id)}" ${curMountableSet.has(l.id) ? 'checked' : ''}>
                    <span class="org-check-name">${esc(l.name)}</span>
                    <span class="badge">${esc(providerLabel(l.providerType, l.webdavAccountName || l.gdriveAccountName || ''))}</span>
                    <span class="badge badge-accent">${esc(_t('允许远端挂载'))}</span>
                  </label>`).join('')}
              </div>
            </div>
            <div id="usr-lib-picker" class="org-picker-list" style="${curAllLibs ? 'display:none' : ''}">
              ${topLibs.length === 0
                ? `<div style="font-size:12px;color:var(--text-muted);padding:8px">${esc(_t('当前暂无书库，创建书库后可回来勾选。'))}</div>`
                : topLibs.map((l) => {
                  const adminOnly = isAdminOnlyRemoteLib(l);
                  const canMountOpt = isPhysMountableLib(l);
                  const allowedChecked = !adminOnly && curAllowedSet.has(l.id);
                  const mountChecked = allowedChecked && curMountableSet.has(l.id);
                  return `
                  <div class="org-check-item" style="justify-content:space-between;gap:8px;flex-wrap:wrap${adminOnly ? ';opacity:0.65' : ''}"${adminOnly ? ' data-admin-only-lib="1"' : ''}>
                    <label style="display:flex;align-items:center;gap:8px;flex:1;min-width:160px;cursor:${adminOnly ? 'not-allowed' : 'pointer'}">
                      <input type="checkbox" ${adminOnly ? 'data-usr-lib-disabled="remote_ma" disabled' : `name="usr-lib-id"`} value="${esc(l.id)}" ${allowedChecked ? 'checked' : ''}>
                      <span class="org-check-name">${esc(l.name)}</span>
                      <span class="badge">${esc(providerLabel(l.providerType, l.webdavAccountName || l.gdriveAccountName || l.remoteAccountName || ''))}</span>
                      ${adminOnly ? `<span class="badge badge-warn">${esc(_t('仅管理员自用，禁止二次分发'))}</span>` : ''}
                      ${l.enabled === false ? `<span class="badge">${esc(_t('全局隐藏'))}</span>` : ''}
                    </label>
                    ${canMountOpt ? `
                      <label class="check-row" style="margin:0;font-size:12px">
                        <input type="checkbox" name="usr-lib-mount" data-usr-mount-for="${esc(l.id)}" value="${esc(l.id)}" ${mountChecked ? 'checked' : ''} ${allowedChecked ? '' : 'disabled'}>
                        <span>${esc(_t('允许远端挂载'))}</span>
                      </label>` : ''}
                  </div>`;
                }).join('')}
            </div>
          </div>
          <div class="field">
            <label class="check-row">
              <input type="checkbox" id="usr-f-nsfw" ${curAllowNSFW ? 'checked' : ''}>
              <span>${esc(_t('允许该用户访问 NSFW 作品（开启后用户可在「账号设置」中自行开关 NSFW 显示，默认仍关闭）'))}</span>
            </label>
          </div>
          <div style="display:flex;justify-content:flex-end;gap:8px;margin-top:14px">
            <button type="button" class="btn" id="usr-f-cancel">${esc(_t('取消'))}</button>
            <button type="submit" class="btn btn-primary" id="usr-f-submit">${esc(isEdit ? _t('保存更改') : _t('创建用户'))}</button>
          </div>
        </form>
      `,
      onMount: () => {
        document.getElementById('usr-f-cancel').onclick = closeModal;
        const picker = document.getElementById('usr-lib-picker');
        const allMountWrap = document.getElementById('usr-all-mount-wrap');
        const syncMode = () => {
          const isCustom = document.querySelector('input[name="usr-lib-mode"]:checked')?.value === 'custom';
          if (picker) picker.style.display = isCustom ? '' : 'none';
          if (allMountWrap) allMountWrap.style.display = (!isCustom && physMountableLibs.length > 0) ? '' : 'none';
        };
        document.querySelectorAll('input[name="usr-lib-mode"]').forEach((r) => {
          r.onchange = syncMode;
        });
        document.querySelectorAll('input[name="usr-lib-id"]').forEach((cb) => {
          cb.onchange = () => {
            const mountCb = Array.from(document.querySelectorAll('input[name="usr-lib-mount"]'))
              .find((m) => m.value === cb.value);
            if (!mountCb) return;
            mountCb.disabled = !cb.checked;
            if (!cb.checked) mountCb.checked = false;
          };
        });
        document.getElementById('usr-form').onsubmit = async (e) => {
          e.preventDefault();
          const username = document.getElementById('usr-f-name').value.trim();
          const allLibraries = document.querySelector('input[name="usr-lib-mode"]:checked')?.value !== 'custom';
          const visibleLibSet = new Set(topLibs.map((l) => l.id));
          const preservedHiddenGrants = isEdit
            ? Array.from(curAllowedSet).filter((lid) => !visibleLibSet.has(lid))
            : [];
          const pickedVisible = Array.from(document.querySelectorAll('input[name="usr-lib-id"]:checked'))
            .map((el) => el.value)
            .filter((lid) => !adminOnlyRemoteLibIds.has(lid));
          const allowedLibraryIds = allLibraries ? [] : Array.from(new Set([...pickedVisible, ...preservedHiddenGrants])).filter((lid) => !adminOnlyRemoteLibIds.has(lid));
          const allowedVisibleSet = new Set(pickedVisible);
          const preservedHiddenMountable = isEdit
            ? Array.from(curMountableSet).filter((lid) => !visibleLibSet.has(lid) && !adminOnlyRemoteLibIds.has(lid) && (allLibraries || preservedHiddenGrants.includes(lid)))
            : [];
          const pickedMountable = allLibraries
            ? Array.from(document.querySelectorAll('input[name="usr-all-mount"]:checked')).map((el) => el.value).filter((lid) => !adminOnlyRemoteLibIds.has(lid))
            : Array.from(document.querySelectorAll('input[name="usr-lib-mount"]:checked'))
              .map((el) => el.value)
              .filter((lid) => allowedVisibleSet.has(lid) && !adminOnlyRemoteLibIds.has(lid));
          const mountableLibraryIds = Array.from(new Set([...pickedMountable, ...preservedHiddenMountable]));
          const allowNsfw = Boolean(document.getElementById('usr-f-nsfw').checked);
          const btn = document.getElementById('usr-f-submit');
          btn.disabled = true;
          try {
            if (isEdit) {
              await api(`/admin/api/users/${encodeURIComponent(existing.id)}`, {
                method: 'PUT',
                body: { username, allLibraries, allowedLibraryIds, mountableLibraryIds, allowNsfw },
              });
              toast(_t('已更新用户「{name}」', { name: username }));
            } else {
              const password = document.getElementById('usr-f-pw').value;
              const password2 = document.getElementById('usr-f-pw2').value;
              if (password.length < 8) { toast(_t('密码至少需要 8 位字符'), 'error'); btn.disabled = false; return; }
              if (password !== password2) { toast(_t('两次输入的密码不一致'), 'error'); btn.disabled = false; return; }
              await api('/admin/api/users', {
                method: 'POST',
                body: { username, password, allLibraries, allowedLibraryIds, mountableLibraryIds, allowNsfw },
              });
              toast(_t('已创建普通用户「{name}」', { name: username }));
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

  // --- Admin Official Feedback Center Card ---

  const FEEDBACK_PORTAL_DEFAULT = 'https://malpha.cc/feedback';
  const FEEDBACK_CATEGORIES = [
    ['bug', 'Bug 报错'],
    ['eink', '墨水屏适配'],
    ['metadata', '元数据刮削'],
    ['perf', '性能与卡顿'],
    ['other', '其他问题'],
  ];
  const FEEDBACK_CATEGORY_LABELS = {
    bug: 'Bug 报错',
    eink: '墨水屏适配',
    metadata: '元数据刮削',
    perf: '性能与卡顿',
    feature: '功能建议',
    other: '其他问题',
  };
  const FEEDBACK_ALLOWED_MIME = new Set(['image/png', 'image/jpeg', 'image/webp']);
  const FEEDBACK_ALLOWED_EXT_RE = /\.(png|jpe?g|webp)$/i;
  const FEEDBACK_CODE_LEAK_RE = /MAFB-|MAFB(?:[\s._-]*[0-9A-HJKMNP-TV-Z]{6}){4}/i;

  function containsFeedbackCodeLeak(str) {
    return FEEDBACK_CODE_LEAK_RE.test(String(str || ''));
  }

  function genFeedbackIdempotencyKey() {
    const c = typeof crypto !== 'undefined' && crypto ? crypto : null;
    if (c && typeof c.randomUUID === 'function') {
      try {
        const id = c.randomUUID();
        if (id) return String(id);
      } catch (_) {}
    }
    if (c && typeof c.getRandomValues === 'function' && typeof Uint8Array === 'function') {
      try {
        const bytes = new Uint8Array(16);
        c.getRandomValues(bytes);
        bytes[6] = (bytes[6] & 0x0f) | 0x40;
        bytes[8] = (bytes[8] & 0x3f) | 0x80;
        let hex = '';
        for (let i = 0; i < 16; i += 1) {
          hex += bytes[i].toString(16).padStart(2, '0');
        }
        return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
      } catch (_) {}
    }
    const ts = (typeof Date === 'function' ? Date.now() : 0).toString(16).padStart(12, '0').slice(-12);
    let randHex = '';
    while (randHex.length < 20) {
      randHex += Math.floor(Math.random() * 0x100000000).toString(16).padStart(8, '0');
    }
    const raw = (ts + randHex).slice(0, 32);
    const v4 = '4' + raw.slice(13, 16);
    const variant = ((parseInt(raw[16], 16) & 0x3) | 0x8).toString(16) + raw.slice(17, 20);
    return `${raw.slice(0, 8)}-${raw.slice(8, 12)}-${v4}-${variant}-${raw.slice(20, 32)}`;
  }

  function safeFeedbackURL(raw, fallback = FEEDBACK_PORTAL_DEFAULT) {
    const s = String(raw || '').trim();
    if (/^https?:\/\//i.test(s)) return s;
    return fallback;
  }

  function feedbackLimitsFromStatus(fb) {
    const limits = (fb && fb.limits) || {};
    const quota = (fb && fb.quota) || {};
    const imagesDisabled = Boolean(fb && fb.imagesDisabled);
    const rawMaxImages = limits.maxImages != null ? Number(limits.maxImages) : (quota.maxImages != null ? Number(quota.maxImages) : 3);
    const maxImages = imagesDisabled ? 0 : (Number.isFinite(rawMaxImages) && rawMaxImages >= 0 ? rawMaxImages : 3);
    const rawMaxBytes = Number(limits.maxImageBytes);
    const maxImageBytes = Number.isFinite(rawMaxBytes) && rawMaxBytes > 0 ? rawMaxBytes : (3 * 1024 * 1024);
    const rawMinDesc = Number(limits.minDescChars);
    const minDescChars = Number.isFinite(rawMinDesc) && rawMinDesc > 0 ? rawMinDesc : 10;
    const rawMaxDesc = Number(limits.maxDescChars);
    const maxDescChars = Number.isFinite(rawMaxDesc) && rawMaxDesc > 0 ? rawMaxDesc : 4000;
    return { imagesDisabled, maxImages, maxImageBytes, minDescChars, maxDescChars };
  }

  function feedbackDisplayHandle(fb) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    if (!fb || typeof fb !== 'object') return _t('已绑定用户');
    const dn = String(fb.displayName || '').trim();
    if (dn) return dn;
    const gh = String(fb.githubLogin || '').trim();
    if (gh) return `@${gh}`;
    const nick = String(fb.nickname || '').trim();
    return nick || _t('已绑定用户');
  }

  function renderFeedbackPrimaryBadgeHTML(fb) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const badges = Array.isArray(fb && fb.badges) ? fb.badges.filter(Boolean) : [];
    const primary = badges.find((b) => b.isFeatured) || badges[0] || null;
    if (primary) {
      const code = String(primary.code || '').trim().toLowerCase();
      const titleAttr = primary.description ? ` title="${esc(primary.description)}"` : '';
      if (code === 'maintainer') {
        return `<span class="fb-badge fb-badge-maintainer"${titleAttr}><span class="fb-badge-mark">M</span><span>${esc(primary.label || primary.name || 'Maintainer')}</span></span>`;
      }
      if (code === 'code_contributor') {
        return `<span class="fb-badge fb-badge-contributor"${titleAttr}><span class="fb-badge-mark">C</span><span>${esc(primary.label || primary.name || 'Contributor')}</span></span>`;
      }
      if (code === 'core_user') {
        return `<span class="fb-badge fb-badge-core-user"${titleAttr}><span class="fb-badge-mark">★</span><span>${esc(primary.label || primary.name || _t('核心用户'))}</span></span>`;
      }
      const mark = String(primary.icon || '').trim().toLowerCase() === 'star'
        ? '★'
        : (primary.icon ? String(primary.icon).slice(0, 2).toUpperCase() : '★');
      return `<span class="fb-badge"${titleAttr}><span class="fb-badge-mark">${esc(mark)}</span><span>${esc(primary.label || primary.name || primary.code || _t('徽章'))}</span></span>`;
    }
    const tierText = String((fb && (fb.tierLabel || fb.tier)) || _t('已绑定')).trim();
    return `<span class="badge badge-accent">${esc(tierText)}</span>`;
  }

  function renderFeedbackTelemetryBoxHTML(fb) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const tel = fb && fb.telemetry;
    if (!tel || !tel.serverAllowed) return '';
    const enabled = Boolean(tel.effectiveEnabled);
    const lastAt = tel.localLastDailyAt || tel.lastUploadedAt || '';
    const statusLine = enabled
      ? _t('已开启：每 24 小时静默上传一次脱敏诊断与性能摘要{last}。', { last: lastAt ? _t(' · 最近上报 {time}', { time: fmtTime(lastAt) }) : '' })
      : _t('已关闭自动上传：关闭后完全保留自定义显示名、身份徽章与手动提交反馈能力。');
    return `
      <div class="fb-telemetry-box" id="fb-telemetry-box">
        <div class="fb-telemetry-row">
          <label class="check-row" style="font-weight:600;color:var(--text)">
            <input type="checkbox" id="fb-telemetry-toggle" ${enabled ? 'checked' : ''}>
            <span>${esc(_t('每日自动上传脱敏日志与性能监测'))}</span>
          </label>
          <button type="button" class="btn btn-sm" id="fb-telemetry-preview-btn">${esc(_t('预览待上传内容'))}</button>
        </div>
        <div class="fb-telemetry-meta">${esc(statusLine)}</div>
      </div>
    `;
  }

  function renderAdminFeedbackCardInnerHTML(fbStatus, lastReceipt) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const fb = (fbStatus && typeof fbStatus === 'object') ? fbStatus : {};
    const portalUrl = safeFeedbackURL(fb.portalUrl, FEEDBACK_PORTAL_DEFAULT);

    if (fb.loading) {
      return `
        <div class="fb-header-row">
          <div>
            <h3 style="margin:0 0 4px">${esc(_t('官方反馈中心'))}</h3>
            <div style="font-size:12.5px;color:var(--text-secondary)">${esc(_t('正在连接官方反馈中心…'))}</div>
          </div>
          <span class="badge">${esc(_t('连接中…'))}</span>
        </div>
      `;
    }

    if (fb.loadError) {
      return `
        <div class="fb-header-row">
          <div>
            <h3 style="margin:0 0 4px">${esc(_t('官方反馈中心'))}</h3>
            <div style="font-size:12.5px;color:var(--text-secondary)">${esc(_t('暂时无法连接官方反馈中心（不影响本地书库与诊断日志导出）。'))}</div>
          </div>
          <span class="badge badge-warn">${esc(_t('暂不可达'))}</span>
        </div>
        <div class="fb-warn-box" style="margin-bottom:12px">${esc(fb.error || _t('网络连接超时或服务暂不可用，请稍后重试。'))}</div>
        <div class="fb-actions-row">
          <button type="button" class="btn btn-sm btn-primary" id="fb-retry-btn">${esc(_t('重试连接'))}</button>
          <a class="btn btn-sm" id="fb-portal-link" href="${esc(portalUrl)}" target="_blank" rel="noopener noreferrer">${esc(_t('前往官网查看详情 ↗'))}</a>
        </div>
      `;
    }

    if (!fb.bound) {
      return `
        <div class="fb-header-row">
          <div>
            <h3 style="margin:0 0 4px">${esc(_t('官方反馈中心'))}</h3>
            <div style="font-size:12.5px;color:var(--text-secondary)">
              ${esc(_t('绑定官方反馈码后，可直接在后台一键提交 Bug 报告或改进建议，自动附带脱敏诊断日志并支持隐私剥离后的截图上传。'))}
            </div>
          </div>
          <span class="badge">${esc(_t('未绑定'))}</span>
        </div>
        <div class="fb-actions-row" style="margin-bottom:12px">
          <a class="btn btn-sm" id="fb-portal-link" href="${esc(portalUrl)}" target="_blank" rel="noopener noreferrer">${esc(_t('前往官网领取反馈码 ↗'))}</a>
        </div>
        <form id="fb-bind-form" class="inline-action-bar" autocomplete="off">
          <input type="password" id="fb-bind-code" name="code" autocomplete="off" spellcheck="false" placeholder="${esc(_t('粘贴官方反馈码（MAFB-...）'))}">
          <button type="submit" class="btn btn-sm btn-primary" id="fb-bind-submit">${esc(_t('绑定反馈码'))}</button>
        </form>
        <div class="field-hint" style="margin-top:6px">${esc(_t('反馈码仅保存在服务端配置中，提交后输入框会立即清空，界面绝不回显明文。'))}</div>
      `;
    }

    if (fb.online === false) {
      return `
        <div class="fb-header-row">
          <div>
            <h3 style="margin:0 0 4px">${esc(_t('官方反馈中心'))}</h3>
            <div style="font-size:12.5px;color:var(--text-secondary)">${esc(_t('当前已绑定官方反馈码，但暂时无法连接官方反馈服务（不影响本地书库与诊断日志导出）。'))}</div>
          </div>
          <span class="badge badge-warn">${esc(_t('已绑定 · 暂不可达'))}</span>
        </div>
        <div class="fb-warn-box" style="margin-bottom:12px">${esc(fb.error || _t('网络连接超时或服务暂不可用，请稍后重试，或直接前往官网查看反馈状态。'))}</div>
        <div class="fb-actions-row">
          <button type="button" class="btn btn-sm btn-primary" id="fb-retry-btn">${esc(_t('重试连接'))}</button>
          <a class="btn btn-sm" id="fb-portal-link" href="${esc(portalUrl)}" target="_blank" rel="noopener noreferrer">${esc(_t('前往官网查看详情 ↗'))}</a>
          <button type="button" class="btn btn-sm" id="fb-unbind-btn">${esc(_t('解绑反馈码'))}</button>
        </div>
      `;
    }

    const lim = feedbackLimitsFromStatus(fb);
    const stats = fb.stats || {};
    const totalSubmitted = Number(stats.totalSubmitted || 0);
    const acceptedCount = Number(stats.acceptedCount || 0);
    const openCount = Number(stats.openCount || 0);
    const handle = feedbackDisplayHandle(fb);
    const canSubmit = fb.canSubmitNow !== false;
    const maxImageMiB = Math.max(0.5, Math.round((lim.maxImageBytes / (1024 * 1024)) * 10) / 10);
    const recent = Array.isArray(fb.recent) ? fb.recent.slice(0, 5) : [];

    return `
      <div class="fb-header-row">
        <div>
          <h3 style="margin:0 0 6px">${esc(_t('官方反馈中心'))}</h3>
          <div class="fb-identity">
            <span class="fb-handle">${esc(handle)}</span>
            ${renderFeedbackPrimaryBadgeHTML(fb)}
            ${fb.codeTail ? `<span class="badge">${esc(_t('尾号 ····{tail}', { tail: fb.codeTail }))}</span>` : ''}
          </div>
        </div>
        <div class="fb-actions-row">
          <a class="btn btn-sm" id="fb-portal-link" href="${esc(portalUrl)}" target="_blank" rel="noopener noreferrer">${esc(_t('前往官网查看详情 ↗'))}</a>
          <button type="button" class="btn btn-sm" id="fb-unbind-btn">${esc(_t('解绑'))}</button>
        </div>
      </div>
      <div class="fb-stats-row">
        <span>${_t('累计提交 {count}', { count: `<strong>${totalSubmitted}</strong>` })}</span>
        <span>${_t('已采纳 {count}', { count: `<strong>${acceptedCount}</strong>` })}</span>
        <span>${_t('排队中 {count}', { count: `<strong>${openCount}</strong>` })}</span>
      </div>
      ${renderFeedbackTelemetryBoxHTML(fb)}
      ${!canSubmit ? `<div class="fb-warn-box" id="fb-block-reason" style="margin-bottom:12px">${esc(fb.blockReason || _t('当前暂时无法提交新反馈，请稍后再试。'))}</div>` : ''}
      <form id="fb-submit-form" class="fb-form-grid" novalidate>
        <div class="grid-2">
          <div class="field" style="margin-bottom:0">
            <label for="fb-category">${esc(_t('反馈分类'))}</label>
            <select id="fb-category" name="category">
              ${FEEDBACK_CATEGORIES.map(([val, label]) => `<option value="${esc(val)}">${esc(_t(label))}</option>`).join('')}
            </select>
            <div class="field-hint">${_t('功能建议欢迎前往 {link}', { link: `<a href="https://github.com/xJogger/MangaAlpha/issues/new?template=feature_request.yml" target="_blank" rel="noopener noreferrer" style="color:var(--accent)">${esc(_t('GitHub Issue 模板 ↗'))}</a>` })}</div>
          </div>
          <div class="field" style="margin-bottom:0">
            <label for="fb-title">${esc(_t('一句话标题（可选）'))}</label>
            <input type="text" id="fb-title" name="title" maxlength="200" placeholder="${esc(_t('可选：简明概括问题或建议'))}">
          </div>
        </div>
        <div class="field" style="margin-bottom:0">
          <label for="fb-description">${esc(_t('问题描述（必填）'))}</label>
          <textarea id="fb-description" name="description" rows="4" maxlength="${lim.maxDescChars}" placeholder="${esc(_t('请描述遇到的现象、复现步骤或期望表现（至少 {min} 字，请勿粘贴反馈码或真实凭据）', { min: lim.minDescChars }))}"></textarea>
          <div class="fb-desc-meta">
            <span id="fb-desc-counter">${esc(_t('{count} / {max}（至少 {min} 字）', { count: 0, max: lim.maxDescChars, min: lim.minDescChars }))}</span>
            <span>${esc(_t('自动脱敏保护，切勿粘贴 Token / 密码 / MAFB- 反馈码'))}</span>
          </div>
        </div>
        <div class="fb-warn-box" id="fb-desc-warn" hidden></div>
        <div class="field" style="margin-bottom:0">
          <label for="fb-images-input">${esc(_t('附带截图（可选）'))}</label>
          ${lim.imagesDisabled || lim.maxImages <= 0
            ? `<div class="field-hint">${esc(_t('当前账号暂不支持上传截图附件。'))}</div>`
            : `<input type="file" id="fb-images-input" name="images" accept="image/png,image/jpeg,image/webp" multiple>
               <div class="field-hint">${esc(_t('最多 {max} 张（PNG / JPEG / WebP，单张 ≤ {mib} MiB）；上传前自动清除 EXIF / GPS 等隐私信息。', { max: lim.maxImages, mib: maxImageMiB }))}</div>
               <div class="fb-images-list" id="fb-images-list"></div>`}
        </div>
        <div class="fb-actions-row" style="justify-content:space-between">
          <label class="check-row">
            <input type="checkbox" id="fb-include-diag" name="includeDiagnostics" checked>
            <span>${esc(_t('附带当前脱敏诊断日志'))}</span>
          </label>
          <button type="submit" class="btn btn-sm btn-primary" id="fb-submit-btn" ${canSubmit ? '' : 'disabled'}>${esc(_t('一键提交反馈'))}</button>
        </div>
      </form>
      <div class="fb-success-box" id="fb-submit-result" ${lastReceipt ? '' : 'hidden'}>
        ${lastReceipt ? _t('反馈已提交（单号 {id}） · {link}', { id: `<code>${esc(lastReceipt.id || '')}</code>`, link: `<a href="${esc(safeFeedbackURL(lastReceipt.webDetailUrl, portalUrl))}" target="_blank" rel="noopener noreferrer" style="color:var(--accent);font-weight:600">${esc(_t('前往官网查看进度 ↗'))}</a>` }) : ''}
      </div>
      ${recent.length > 0 ? `
        <details class="fb-recent-details">
          <summary>${esc(_t('最近反馈记录（{count}）', { count: recent.length }))}</summary>
          <div class="fb-recent-list">
            ${recent.map((item) => {
              const catLabel = FEEDBACK_CATEGORY_LABELS[item.category] ? _t(FEEDBACK_CATEGORY_LABELS[item.category]) : (item.category || _t('反馈'));
              const detailUrl = safeFeedbackURL(item.webDetailUrl, portalUrl);
              const issueUrl = safeFeedbackURL(item.githubIssueUrl, '');
              return `
                <div class="fb-recent-item">
                  <div class="fb-recent-item-head">
                    <div style="display:flex;align-items:center;flex-wrap:wrap;gap:6px">
                      <span class="badge">${esc(catLabel)}</span>
                      <span class="badge badge-accent">${esc(item.statusLabel || item.status || _t('待处理'))}</span>
                      <strong>${esc(item.title || item.id || _t('未命名反馈'))}</strong>
                    </div>
                    <span style="font-size:11.5px;color:var(--text-muted)">${esc(fmtTime(item.createdAt))}</span>
                  </div>
                  ${item.maintainerReply ? `<div class="fb-recent-reply">${esc(_t('维护者回复：{reply}', { reply: item.maintainerReply }))}</div>` : ''}
                  <div style="display:flex;flex-wrap:wrap;gap:10px;margin-top:6px;font-size:12px">
                    <a href="${esc(detailUrl)}" target="_blank" rel="noopener noreferrer" style="color:var(--accent)">${esc(_t('前往官网查看 ↗'))}</a>
                    ${issueUrl ? `<a href="${esc(issueUrl)}" target="_blank" rel="noopener noreferrer" style="color:var(--accent)">${esc(_t('关联 GitHub Issue ↗'))}</a>` : ''}
                  </div>
                </div>`;
            }).join('')}
          </div>
        </details>` : ''}
    `;
  }

  function renderAdminFeedbackCardHTML(fbStatus) {
    return `<div class="card" id="admin-feedback-card">${renderAdminFeedbackCardInnerHTML(fbStatus, null)}</div>`;
  }

  function bindAdminFeedbackCard(body, initialStatus, isStillCurrent) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const card = (body && typeof body.querySelector === 'function' ? body.querySelector('#admin-feedback-card') : null)
      || document.getElementById('admin-feedback-card');
    if (!card) return;
    let currentStatus = initialStatus;
    let lastReceipt = null;
    let fetchSeq = 0;
    const active = () => card.isConnected !== false && (typeof isStillCurrent !== 'function' || isStillCurrent());

    const repaint = (nextStatus, receipt) => {
      currentStatus = nextStatus;
      if (receipt !== undefined) lastReceipt = receipt;
      if (!active()) return;
      card.innerHTML = renderAdminFeedbackCardInnerHTML(currentStatus, lastReceipt);
      attach();
    };

    const attach = () => {
      const bindForm = card.querySelector('#fb-bind-form');
      if (bindForm) {
        bindForm.onsubmit = async (e) => {
          e.preventDefault();
          const input = card.querySelector('#fb-bind-code');
          const submitBtn = card.querySelector('#fb-bind-submit');
          const code = String((input && input.value) || '').trim();
          if (input) input.value = '';
          if (!code) {
            toast(_t('请输入官方反馈码'), 'error');
            return;
          }
          const myFetch = ++fetchSeq;
          if (submitBtn) submitBtn.disabled = true;
          try {
            const next = await api('/admin/api/feedback/bind', { method: 'POST', body: { code } });
            if (myFetch !== fetchSeq || !active()) return;
            toast(_t('官方反馈码已绑定'));
            repaint(next, null);
          } catch (err) {
            if (myFetch === fetchSeq && active()) {
              toast(err.message || _t('绑定反馈码失败'), 'error');
              if (submitBtn) submitBtn.disabled = false;
            }
          }
        };
      }

      const retryBtn = card.querySelector('#fb-retry-btn');
      if (retryBtn) {
        retryBtn.onclick = async () => {
          const myFetch = ++fetchSeq;
          retryBtn.disabled = true;
          try {
            const next = await api('/admin/api/feedback/status?refresh=1');
            if (myFetch !== fetchSeq || !active()) return;
            repaint(next, lastReceipt);
          } catch (err) {
            if (myFetch === fetchSeq && active()) {
              toast(err.message || _t('重试连接失败'), 'error');
              retryBtn.disabled = false;
            }
          }
        };
      }

      const unbindBtn = card.querySelector('#fb-unbind-btn');
      if (unbindBtn) {
        unbindBtn.onclick = async () => {
          if (typeof confirmModal === 'function') {
            const ok = await confirmModal(_t('确认解绑当前官方反馈码？解绑后可随时重新绑定。'), {
              title: _t('解绑反馈码'),
              confirmText: _t('确认解绑'),
            });
            if (!ok || !active()) return;
          }
          const myFetch = ++fetchSeq;
          unbindBtn.disabled = true;
          try {
            const next = await api('/admin/api/feedback/bind', { method: 'DELETE' });
            if (myFetch !== fetchSeq || !active()) return;
            toast(_t('已解绑官方反馈码'));
            repaint(next || { bound: false, portalUrl: FEEDBACK_PORTAL_DEFAULT }, null);
          } catch (err) {
            if (myFetch === fetchSeq && active()) {
              toast(err.message || _t('解绑失败'), 'error');
              unbindBtn.disabled = false;
            }
          }
        };
      }

      if (typeof bindFeedbackTelemetryControls === 'function') {
        bindFeedbackTelemetryControls(card, currentStatus, active, (next) => repaint(next, lastReceipt));
      }

      const submitForm = card.querySelector('#fb-submit-form');
      if (submitForm) {
        const lim = feedbackLimitsFromStatus(currentStatus);
        const catEl = card.querySelector('#fb-category');
        const titleEl = card.querySelector('#fb-title');
        const descEl = card.querySelector('#fb-description');
        const counterEl = card.querySelector('#fb-desc-counter');
        const warnEl = card.querySelector('#fb-desc-warn');
        const imgInput = card.querySelector('#fb-images-input');
        const imgListEl = card.querySelector('#fb-images-list');
        const diagEl = card.querySelector('#fb-include-diag');
        const submitBtn = card.querySelector('#fb-submit-btn');
        const selectedFiles = [];
        let submitting = false;
        let attachmentMutationSeq = 0;

        const snapshotDraftPayload = () => JSON.stringify({
          category: (catEl && catEl.value) || 'bug',
          title: String((titleEl && titleEl.value) || '').trim(),
          description: String((descEl && descEl.value) || '').trim(),
          includeDiagnostics: Boolean(diagEl && diagEl.checked),
          attachmentMutationSeq,
        });

        let draftIdempotencyKey = genFeedbackIdempotencyKey();
        let lastDraftSnapshot = snapshotDraftPayload();

        const rotateDraftIdempotencyKey = () => {
          const prev = draftIdempotencyKey;
          let next = genFeedbackIdempotencyKey();
          if (next === prev) next = genFeedbackIdempotencyKey();
          draftIdempotencyKey = next;
        };

        const syncDraftIdempotencyKey = () => {
          const snap = snapshotDraftPayload();
          if (snap !== lastDraftSnapshot) {
            lastDraftSnapshot = snap;
            rotateDraftIdempotencyKey();
          }
        };

        const setWarn = (msg) => {
          if (!warnEl) return;
          if (msg) {
            warnEl.textContent = msg;
            warnEl.hidden = false;
          } else {
            warnEl.textContent = '';
            warnEl.hidden = true;
          }
        };

        const syncDescHint = () => {
          const descVal = String((descEl && descEl.value) || '');
          const titleVal = String((titleEl && titleEl.value) || '');
          const count = Array.from(descVal.trim()).length;
          if (counterEl) {
            counterEl.textContent = _t('{count} / {max}（至少 {min} 字）', { count, max: lim.maxDescChars, min: lim.minDescChars });
          }
          if (containsFeedbackCodeLeak(descVal) || containsFeedbackCodeLeak(titleVal)) {
            setWarn(_t('检测到疑似官方反馈码（MAFB-），请先删除后再提交，切勿在反馈正文中粘贴反馈码。'));
          } else {
            setWarn('');
          }
          syncDraftIdempotencyKey();
        };

        const renderFilesList = () => {
          if (!imgListEl) return;
          if (!selectedFiles.length) {
            imgListEl.innerHTML = '';
            return;
          }
          imgListEl.innerHTML = selectedFiles.map((file, idx) => `
            <span class="fb-image-chip">
              <span class="fb-image-chip-name" title="${esc(file.name || '')}">${esc(file.name || `image-${idx + 1}`)}</span>
              <span>(${esc(fmtBytes(file.size || 0))})</span>
              <button type="button" class="btn btn-sm" data-fb-remove-img="${idx}" style="height:22px;padding:0 6px;font-size:11px">${esc(_t('移除'))}</button>
            </span>`).join('');
          imgListEl.querySelectorAll('button[data-fb-remove-img]').forEach((btn) => {
            btn.onclick = () => {
              const idx = Number(btn.getAttribute('data-fb-remove-img'));
              if (Number.isInteger(idx) && idx >= 0 && idx < selectedFiles.length) {
                selectedFiles.splice(idx, 1);
                attachmentMutationSeq += 1;
                syncDraftIdempotencyKey();
                renderFilesList();
              }
            };
          });
        };

        if (catEl) catEl.onchange = syncDraftIdempotencyKey;
        if (descEl) descEl.oninput = syncDescHint;
        if (titleEl) titleEl.oninput = syncDescHint;
        if (diagEl) diagEl.onchange = syncDraftIdempotencyKey;
        if (imgInput) {
          imgInput.onchange = () => {
            const incoming = Array.from(imgInput.files || []);
            imgInput.value = '';
            for (const file of incoming) {
              if (selectedFiles.length >= lim.maxImages) {
                toast(_t('最多上传 {max} 张截图', { max: lim.maxImages }), 'error');
                break;
              }
              const typeOK = FEEDBACK_ALLOWED_MIME.has(String(file.type || '').toLowerCase())
                || FEEDBACK_ALLOWED_EXT_RE.test(String(file.name || ''));
              if (!typeOK) {
                toast(_t('仅支持 PNG / JPEG / WebP 截图：{name}', { name: file.name || '' }), 'error');
                continue;
              }
              if (Number(file.size || 0) > lim.maxImageBytes) {
                toast(_t('图片超过单张大小限制：{name}', { name: file.name || '' }), 'error');
                continue;
              }
              selectedFiles.push(file);
              attachmentMutationSeq += 1;
            }
            syncDraftIdempotencyKey();
            renderFilesList();
          };
        }

        submitForm.onsubmit = async (e) => {
          e.preventDefault();
          if (submitting || (currentStatus && currentStatus.canSubmitNow === false)) return;
          const descVal = String((descEl && descEl.value) || '').trim();
          const titleVal = String((titleEl && titleEl.value) || '').trim();
          if (containsFeedbackCodeLeak(descVal) || containsFeedbackCodeLeak(titleVal)) {
            setWarn(_t('检测到疑似官方反馈码（MAFB-），已拦截提交，请移除后重试。'));
            toast(_t('请勿在反馈内容中包含反馈码（MAFB-）'), 'error');
            return;
          }
          const runeCount = Array.from(descVal).length;
          if (runeCount < lim.minDescChars) {
            setWarn(_t('问题描述至少需要 {min} 个字符（当前 {count} 字）。', { min: lim.minDescChars, count: runeCount }));
            toast(_t('问题描述至少需要 {min} 字', { min: lim.minDescChars }), 'error');
            return;
          }
          if (runeCount > lim.maxDescChars) {
            setWarn(_t('问题描述不能超过 {max} 个字符。', { max: lim.maxDescChars }));
            toast(_t('问题描述超出长度上限'), 'error');
            return;
          }
          syncDraftIdempotencyKey();
          setWarn('');
          submitting = true;
          if (submitBtn) {
            submitBtn.disabled = true;
            submitBtn.textContent = _t('提交中…');
          }
          const myFetch = ++fetchSeq;
          try {
            const fd = new FormData();
            fd.append('category', (catEl && catEl.value) || 'bug');
            if (titleVal) fd.append('title', titleVal);
            fd.append('description', descVal);
            fd.append('includeDiagnostics', diagEl && diagEl.checked ? 'true' : 'false');
            fd.append('idempotencyKey', draftIdempotencyKey);
            for (const file of selectedFiles) {
              fd.append('images', file, file.name || 'screenshot.png');
            }
            const res = await api('/admin/api/feedback/submit', { method: 'POST', body: fd });
            rotateDraftIdempotencyKey();
            lastDraftSnapshot = snapshotDraftPayload();
            if (myFetch !== fetchSeq || !active()) return;
            toast(_t('反馈已提交（{id}）', { id: (res && res.id) || _t('成功') }));
            const refreshed = await api('/admin/api/feedback/status').catch(() => currentStatus);
            if (myFetch !== fetchSeq || !active()) return;
            repaint(refreshed || currentStatus, res || { id: '' });
          } catch (err) {
            if (myFetch === fetchSeq && active()) {
              toast(err.message || _t('提交反馈失败'), 'error');
              submitting = false;
              if (submitBtn) {
                submitBtn.disabled = currentStatus && currentStatus.canSubmitNow === false;
                submitBtn.textContent = _t('一键提交反馈');
              }
            }
          }
        };
      }
    };

    attach();

    if (initialStatus && initialStatus.loading) {
      const myFetch = ++fetchSeq;
      api('/admin/api/feedback/status').then(
        (next) => {
          if (myFetch !== fetchSeq || !active()) return;
          repaint(next, lastReceipt);
        },
        (err) => {
          if (myFetch !== fetchSeq || !active()) return;
          repaint({
            loadError: true,
            error: (err && err.message) || _t('官方反馈服务暂时不可达'),
            portalUrl: FEEDBACK_PORTAL_DEFAULT,
          }, lastReceipt);
        },
      );
    }
  }

  // <shard-exports>
  Object.assign(MA.admin, {
    isSelfUpdateBusyState, openSelfUpdateConfirmModal, serverSupportsFeature,
    downloadAdminPprofSnapshot, renderAdminSettings, renderAdminUsers,
  });
  // </shard-exports>
})(window.__MA_INTERNAL__);
