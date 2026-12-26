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
    const seq = (typeof state === 'object' && state ? (state.routeSeq || 0) : 0);
    const reqSeq = (state.adminSettingsReqSeq = (state.adminSettingsReqSeq || 0) + 1);
    const uid = state.auth?.userId;
    const isCurrent = () => ((typeof state === 'object' && state ? (state.routeSeq || 0) : 0)) === seq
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
          <div class="field">
            <label for="sys-default-cover-policy">默认封面优先级</label>
            <select id="sys-default-cover-policy" name="default_cover_policy">
              <option value="metadata_first" ${(!settings.default_cover_policy || settings.default_cover_policy === 'metadata_first') ? 'selected' : ''}>元数据封面优先（默认）</option>
              <option value="local_first" ${settings.default_cover_policy === 'local_first' ? 'selected' : ''}>本地封面优先</option>
            </select>
            <div class="field-hint">未提取第 1 页时自动用外源封面兜底，绝不扫库拆包。</div>
          </div>
        </div>
        <div style="display:flex;flex-direction:column;gap:10px;margin:10px 0 16px">
          <label class="check-row"><input type="checkbox" name="volume_index_prefetch_enabled" ${settings.volume_index_prefetch_enabled === 'true' ? 'checked' : ''}><span>启用下一卷目录索引自动预热</span></label>
          <div>
            <label class="check-row"><input type="checkbox" id="sys-eink-server-offload" name="eink_server_offload_enabled" ${settings.eink_server_offload_enabled !== 'false' && settings.eink_server_offload_enabled !== false ? 'checked' : ''}><span>电纸书服务端实时算力卸载（默认开启）</span></label>
            <div class="field-hint" style="margin:4px 0 0 24px">允许 KOReader 插件与墨水屏专版将仿 KCC 切边、抗摩尔纹与 16 级抖动卸载到服务端实时处理。</div>
          </div>
          <div>
            <label class="check-row"><input type="checkbox" id="sys-allow-downstream-mount" name="allow_downstream_mount" ${settings.allow_downstream_mount === 'true' || settings.allow_downstream_mount === true ? 'checked' : ''}><span>允许下游 MangaAlpha 实例挂载本机物理书库（默认关闭）</span></label>
            <div class="field-hint" style="margin:4px 0 0 24px">开启后，获得「允许远端挂载」授权的下游同族 MangaAlpha 实例可将对应物理书库的整库目录元数据同步过去；具体授权请在「<a href="/admin?tab=users" data-nav style="color:var(--accent)">用户管理</a>」中逐项勾选。</div>
          </div>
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
          '开启后，下游已获授权的同族 MangaAlpha 实例将可将你开放「允许远端挂载」的物理书库整库目录元数据同步过去（仍受用户级与书库级权限约束）。确认开启？',
          { title: '开启下游远端书库挂载', confirmText: '确认开启', danger: false },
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

  // --- Admin Multi-User Management Tab ---

  async function renderAdminUsers(body) {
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
        ? ` <span class="badge badge-success" title="允许被下游同族 MangaAlpha 远端挂载的物理书库">可远端挂载 ${mountIds.length} 库</span>`
        : '';
      if (u.role === 'admin' || u.allLibraries) {
        return `<span class="badge badge-accent">全部可见书库</span>${mountBadge}`;
      }
      const ids = Array.isArray(u.allowedLibraryIds) ? u.allowedLibraryIds : [];
      if (ids.length === 0) {
        return `<span class="badge badge-danger">未分配任何书库</span>`;
      }
      return ids.map((lid) => `<span class="badge">${esc(libNameMap.get(lid) || lid)}</span>`).join(' ') + mountBadge;
    };

    body.innerHTML = `
      <div class="card">
        <div class="section-head" style="margin-bottom:8px">
          <h3 style="margin:0">多用户与权限管理（${userList.length} 个账号）</h3>
          <button type="button" class="btn btn-primary btn-sm" id="btn-create-user">+ 新建普通用户</button>
        </div>
        <p style="font-size:12.5px;color:var(--text-secondary);margin-top:0;line-height:1.65">
          每位普通用户拥有完全独立的<strong>阅读进度、阅读历史、收藏夹、阅读列表、内置阅读器设置、API Key 与 Bangumi 进度追踪器</strong>；同时支持按账号精细控制可访问的书库范围与 NSFW 权限。普通用户不可访问管理后台、不可编辑作品元数据或自行修改用户名。
        </p>
        <div class="table-wrap"><table class="data-table">
          <thead>
            <tr>
              <th>用户名</th>
              <th>角色 / 状态</th>
              <th>书库权限</th>
              <th>NSFW 权限</th>
              <th>会话 / Key</th>
              <th>操作</th>
            </tr>
          </thead>
          <tbody>
            ${userList.map((u) => {
              const isPrimaryAdmin = u.role === 'admin';
              const nsfwBadge = isPrimaryAdmin
                ? `<span class="badge badge-accent">允许${u.showNsfw ? '（当前开启）' : '（当前隐藏）'}</span>`
                : (u.allowNsfw
                  ? `<span class="badge badge-success">已授权${u.showNsfw ? '（当前开启）' : '（当前隐藏）'}</span>`
                  : `<span class="badge">禁止</span>`);
              return `
                <tr>
                  <td>
                    <strong>${esc(u.username)}</strong>
                    <div style="font-size:11.5px;color:var(--text-muted)">创建于 ${esc(fmtTime(u.createdAt))}</div>
                  </td>
                  <td>
                    <span class="badge ${isPrimaryAdmin ? 'badge-accent' : ''}">${isPrimaryAdmin ? '主管理员' : '普通用户'}</span>
                    ${u.enabled ? `<span class="badge badge-success">正常</span>` : `<span class="badge badge-danger">已停用</span>`}
                  </td>
                  <td class="cell-wrap">${renderLibScopeBadges(u)}</td>
                  <td>${nsfwBadge}</td>
                  <td style="font-size:12px;color:var(--text-secondary)">${Number(u.sessionCount || 0)} 会话 · ${Number(u.apiKeyCount || 0)} Key</td>
                  <td>
                    ${isPrimaryAdmin
                      ? `<a href="/admin?tab=security" data-nav class="btn btn-sm">管理凭据</a>`
                      : `<div class="table-actions">
                          <button type="button" class="btn btn-sm" data-usr-edit="${esc(u.id)}">编辑权限</button>
                          <button type="button" class="btn btn-sm" data-usr-reset="${esc(u.id)}">重置密码</button>
                          <button type="button" class="btn btn-sm" data-usr-toggle="${esc(u.id)}" data-usr-enabled="${u.enabled ? '1' : '0'}">${u.enabled ? '停用' : '启用'}</button>
                          <button type="button" class="btn btn-sm" data-usr-kick="${esc(u.id)}">下线</button>
                          <button type="button" class="btn btn-sm" data-usr-del="${esc(u.id)}">删除</button>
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
        if (err && err.name !== 'AbortError' && !err.recovered) toast(err.message || '刷新失败', 'error');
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
          title: `重置用户「${u.username}」的登录密码`,
          maxWidth: '460px',
          bodyHTML: `
            <form id="usr-reset-form">
              <p style="font-size:12.5px;color:var(--text-secondary);margin-top:0">重置密码后该用户的所有活跃浏览器会话将立即下线，需要使用新密码重新登录。</p>
              <div class="field">
                <label>新密码（至少 8 位）</label>
                <input type="password" id="usr-reset-pw" autocomplete="new-password" required minlength="8">
              </div>
              <div class="field">
                <label>确认新密码</label>
                <input type="password" id="usr-reset-pw2" autocomplete="new-password" required minlength="8">
              </div>
              <button type="submit" class="btn btn-primary">确认重置密码</button>
            </form>`,
          onMount: () => {
            document.getElementById('usr-reset-form').onsubmit = async (e) => {
              e.preventDefault();
              const pw = document.getElementById('usr-reset-pw').value;
              const pw2 = document.getElementById('usr-reset-pw2').value;
              if (pw.length < 8) { toast('密码至少需要 8 位字符', 'error'); return; }
              if (pw !== pw2) { toast('两次输入的密码不一致', 'error'); return; }
              try {
                await api(`/admin/api/users/${encodeURIComponent(u.id)}/reset-password`, {
                  method: 'POST',
                  body: { password: pw },
                });
                closeModal();
                toast(`已重置「${u.username}」的密码`);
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
            `确认停用用户「${u.username}」？\n停用后将立即强制下线其所有会话，且其 API Key 与 Komga / OPDS Basic 登录将被拒绝；其阅读进度与收藏夹数据会保留，重新启用即可恢复。`,
            { title: '停用用户', confirmText: '确认停用' },
          );
          if (!confirmed || !btn.isConnected) return;
        }
        try {
          await api(`/admin/api/users/${encodeURIComponent(uid)}`, {
            method: 'PUT',
            body: { enabled: nextEnabled },
          });
          toast(nextEnabled ? `已启用用户「${u.username}」` : `已停用用户「${u.username}」`);
          void refreshUsers();
        } catch (err) { toast(err.message, 'error'); }
      };
    });

    body.querySelectorAll('button[data-usr-kick]').forEach((btn) => {
      btn.onclick = async () => {
        const uid = btn.getAttribute('data-usr-kick');
        const u = userByID.get(uid);
        if (!u) return;
        if (!(await confirmModal(`确认将用户「${u.username}」的所有登录会话强制下线？`, { title: '强制下线', confirmText: '确认下线' }))) return;
        if (!btn.isConnected) return;
        try {
          const res = await api(`/admin/api/users/${encodeURIComponent(uid)}/kick`, { method: 'POST' });
          toast(`已下线 ${Number(res?.kickedSessions || 0)} 个会话`);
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
          `确认永久删除用户「${u.username}」？\n此操作将彻底清除该用户的阅读进度、阅读历史、收藏夹、阅读列表、API Key 与个人 Bangumi 追踪配置，且不可恢复（不会影响共享书库或其他用户）。`,
          { title: '永久删除用户', confirmText: '永久删除' },
        );
        if (!confirmed || !btn.isConnected) return;
        try {
          await api(`/admin/api/users/${encodeURIComponent(uid)}`, { method: 'DELETE' });
          toast(`已删除用户「${u.username}」`);
          void refreshUsers();
        } catch (err) { toast(err.message, 'error'); }
      };
    });
  }

  function openUserFormModal(existing, topLibs, onSaved) {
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
      title: isEdit ? `编辑用户「${existing.username}」` : '新建普通用户',
      maxWidth: '580px',
      bodyHTML: `
        <form id="usr-form">
          <div class="field">
            <label>用户名（2–64 个字符，普通用户不可自行修改）</label>
            <input type="text" id="usr-f-name" value="${esc(isEdit ? existing.username : '')}" required minlength="2" maxlength="64" placeholder="例如：alice">
          </div>
          ${!isEdit ? `
            <div class="field">
              <label>初始密码（至少 8 位）</label>
              <input type="password" id="usr-f-pw" autocomplete="new-password" required minlength="8" placeholder="至少 8 位字符">
            </div>
            <div class="field">
              <label>确认初始密码</label>
              <input type="password" id="usr-f-pw2" autocomplete="new-password" required minlength="8" placeholder="再次输入密码">
            </div>` : ''}
          <div class="field">
            <label>书库访问范围</label>
            <div style="display:flex;gap:14px;flex-wrap:wrap;margin-bottom:8px">
              <label class="check-row"><input type="radio" name="usr-lib-mode" value="all" ${curAllLibs ? 'checked' : ''}><span>全部可见书库（含未来新建书库）</span></label>
              <label class="check-row"><input type="radio" name="usr-lib-mode" value="custom" ${!curAllLibs ? 'checked' : ''}><span>仅允许指定书库</span></label>
            </div>
            <div id="usr-all-mount-wrap" style="${curAllLibs && physMountableLibs.length > 0 ? '' : 'display:none'}">
              <div class="field-hint" style="margin-bottom:6px">允许被下游同族 MangaAlpha 远端挂载的物理书库（默认全部关闭，仅显式勾选的物理书库可导出快照）：</div>
              <div class="org-picker-list">
                ${physMountableLibs.map((l) => `
                  <label class="org-check-item">
                    <input type="checkbox" name="usr-all-mount" value="${esc(l.id)}" ${curMountableSet.has(l.id) ? 'checked' : ''}>
                    <span class="org-check-name">${esc(l.name)}</span>
                    <span class="badge">${esc(providerLabel(l.providerType, l.webdavAccountName || l.gdriveAccountName || ''))}</span>
                    <span class="badge badge-accent">允许远端挂载</span>
                  </label>`).join('')}
              </div>
            </div>
            <div id="usr-lib-picker" class="org-picker-list" style="${curAllLibs ? 'display:none' : ''}">
              ${topLibs.length === 0
                ? `<div style="font-size:12px;color:var(--text-muted);padding:8px">当前暂无书库，创建书库后可回来勾选。</div>`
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
                      ${adminOnly ? '<span class="badge badge-warn">仅管理员自用，禁止二次分发</span>' : ''}
                      ${l.enabled === false ? `<span class="badge">全局隐藏</span>` : ''}
                    </label>
                    ${canMountOpt ? `
                      <label class="check-row" style="margin:0;font-size:12px">
                        <input type="checkbox" name="usr-lib-mount" data-usr-mount-for="${esc(l.id)}" value="${esc(l.id)}" ${mountChecked ? 'checked' : ''} ${allowedChecked ? '' : 'disabled'}>
                        <span>允许远端挂载</span>
                      </label>` : ''}
                  </div>`;
                }).join('')}
            </div>
          </div>
          <div class="field">
            <label class="check-row">
              <input type="checkbox" id="usr-f-nsfw" ${curAllowNSFW ? 'checked' : ''}>
              <span>允许该用户访问 NSFW 作品（开启后用户可在「账号设置」中自行开关 NSFW 显示，默认仍关闭）</span>
            </label>
          </div>
          <div style="display:flex;justify-content:flex-end;gap:8px;margin-top:14px">
            <button type="button" class="btn" id="usr-f-cancel">取消</button>
            <button type="submit" class="btn btn-primary" id="usr-f-submit">${isEdit ? '保存更改' : '创建用户'}</button>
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
              toast(`已更新用户「${username}」`);
            } else {
              const password = document.getElementById('usr-f-pw').value;
              const password2 = document.getElementById('usr-f-pw2').value;
              if (password.length < 8) { toast('密码至少需要 8 位字符', 'error'); btn.disabled = false; return; }
              if (password !== password2) { toast('两次输入的密码不一致', 'error'); btn.disabled = false; return; }
              await api('/admin/api/users', {
                method: 'POST',
                body: { username, password, allLibraries, allowedLibraryIds, mountableLibraryIds, allowNsfw },
              });
              toast(`已创建普通用户「${username}」`);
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
    if (!fb || typeof fb !== 'object') return '已绑定用户';
    const dn = String(fb.displayName || '').trim();
    if (dn) return dn;
    const gh = String(fb.githubLogin || '').trim();
    if (gh) return `@${gh}`;
    const nick = String(fb.nickname || '').trim();
    return nick || '已绑定用户';
  }

  function renderFeedbackPrimaryBadgeHTML(fb) {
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
        return `<span class="fb-badge fb-badge-core-user"${titleAttr}><span class="fb-badge-mark">★</span><span>${esc(primary.label || primary.name || '核心用户')}</span></span>`;
      }
      const mark = String(primary.icon || '').trim().toLowerCase() === 'star'
        ? '★'
        : (primary.icon ? String(primary.icon).slice(0, 2).toUpperCase() : '★');
      return `<span class="fb-badge"${titleAttr}><span class="fb-badge-mark">${esc(mark)}</span><span>${esc(primary.label || primary.name || primary.code || '徽章')}</span></span>`;
    }
    const tierText = String((fb && (fb.tierLabel || fb.tier)) || '已绑定').trim();
    return `<span class="badge badge-accent">${esc(tierText)}</span>`;
  }

  function renderFeedbackTelemetryBoxHTML(fb) {
    const tel = fb && fb.telemetry;
    if (!tel || !tel.serverAllowed) return '';
    const enabled = Boolean(tel.effectiveEnabled);
    const lastAt = tel.localLastDailyAt || tel.lastUploadedAt || '';
    const statusLine = enabled
      ? `已开启：每 24 小时静默上传一次脱敏诊断与性能摘要${lastAt ? ` · 最近上报 ${fmtTime(lastAt)}` : ''}。`
      : '已关闭自动上传：关闭后完全保留自定义显示名、身份徽章与手动提交反馈能力。';
    return `
      <div class="fb-telemetry-box" id="fb-telemetry-box">
        <div class="fb-telemetry-row">
          <label class="check-row" style="font-weight:600;color:var(--text)">
            <input type="checkbox" id="fb-telemetry-toggle" ${enabled ? 'checked' : ''}>
            <span>每日自动上传脱敏日志与性能监测</span>
          </label>
          <button type="button" class="btn btn-sm" id="fb-telemetry-preview-btn">预览待上传内容</button>
        </div>
        <div class="fb-telemetry-meta">${esc(statusLine)}</div>
      </div>
    `;
  }

  function renderAdminFeedbackCardInnerHTML(fbStatus, lastReceipt) {
    const fb = (fbStatus && typeof fbStatus === 'object') ? fbStatus : {};
    const portalUrl = safeFeedbackURL(fb.portalUrl, FEEDBACK_PORTAL_DEFAULT);

    if (fb.loading) {
      return `
        <div class="fb-header-row">
          <div>
            <h3 style="margin:0 0 4px">官方反馈中心</h3>
            <div style="font-size:12.5px;color:var(--text-secondary)">正在连接官方反馈中心…</div>
          </div>
          <span class="badge">连接中…</span>
        </div>
      `;
    }

    if (fb.loadError) {
      return `
        <div class="fb-header-row">
          <div>
            <h3 style="margin:0 0 4px">官方反馈中心</h3>
            <div style="font-size:12.5px;color:var(--text-secondary)">暂时无法连接官方反馈中心（不影响本地书库与诊断日志导出）。</div>
          </div>
          <span class="badge badge-warn">暂不可达</span>
        </div>
        <div class="fb-warn-box" style="margin-bottom:12px">${esc(fb.error || '网络连接超时或服务暂不可用，请稍后重试。')}</div>
        <div class="fb-actions-row">
          <button type="button" class="btn btn-sm btn-primary" id="fb-retry-btn">重试连接</button>
          <a class="btn btn-sm" id="fb-portal-link" href="${esc(portalUrl)}" target="_blank" rel="noopener noreferrer">前往官网查看详情 ↗</a>
        </div>
      `;
    }

    if (!fb.bound) {
      return `
        <div class="fb-header-row">
          <div>
            <h3 style="margin:0 0 4px">官方反馈中心</h3>
            <div style="font-size:12.5px;color:var(--text-secondary)">
              绑定官方反馈码后，可直接在后台一键提交 Bug 报告或改进建议，自动附带脱敏诊断日志并支持隐私剥离后的截图上传。
            </div>
          </div>
          <span class="badge">未绑定</span>
        </div>
        <div class="fb-actions-row" style="margin-bottom:12px">
          <a class="btn btn-sm" id="fb-portal-link" href="${esc(portalUrl)}" target="_blank" rel="noopener noreferrer">前往官网领取反馈码 ↗</a>
        </div>
        <form id="fb-bind-form" class="inline-action-bar" autocomplete="off">
          <input type="password" id="fb-bind-code" name="code" autocomplete="off" spellcheck="false" placeholder="粘贴官方反馈码（MAFB-...）">
          <button type="submit" class="btn btn-sm btn-primary" id="fb-bind-submit">绑定反馈码</button>
        </form>
        <div class="field-hint" style="margin-top:6px">反馈码仅保存在服务端配置中，提交后输入框会立即清空，界面绝不回显明文。</div>
      `;
    }

    if (fb.online === false) {
      return `
        <div class="fb-header-row">
          <div>
            <h3 style="margin:0 0 4px">官方反馈中心</h3>
            <div style="font-size:12.5px;color:var(--text-secondary)">当前已绑定官方反馈码，但暂时无法连接官方反馈服务（不影响本地书库与诊断日志导出）。</div>
          </div>
          <span class="badge badge-warn">已绑定 · 暂不可达</span>
        </div>
        <div class="fb-warn-box" style="margin-bottom:12px">${esc(fb.error || '网络连接超时或服务暂不可用，请稍后重试，或直接前往官网查看反馈状态。')}</div>
        <div class="fb-actions-row">
          <button type="button" class="btn btn-sm btn-primary" id="fb-retry-btn">重试连接</button>
          <a class="btn btn-sm" id="fb-portal-link" href="${esc(portalUrl)}" target="_blank" rel="noopener noreferrer">前往官网查看详情 ↗</a>
          <button type="button" class="btn btn-sm" id="fb-unbind-btn">解绑反馈码</button>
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
          <h3 style="margin:0 0 6px">官方反馈中心</h3>
          <div class="fb-identity">
            <span class="fb-handle">${esc(handle)}</span>
            ${renderFeedbackPrimaryBadgeHTML(fb)}
            ${fb.codeTail ? `<span class="badge">尾号 ····${esc(fb.codeTail)}</span>` : ''}
          </div>
        </div>
        <div class="fb-actions-row">
          <a class="btn btn-sm" id="fb-portal-link" href="${esc(portalUrl)}" target="_blank" rel="noopener noreferrer">前往官网查看详情 ↗</a>
          <button type="button" class="btn btn-sm" id="fb-unbind-btn">解绑</button>
        </div>
      </div>
      <div class="fb-stats-row">
        <span>累计提交 <strong>${totalSubmitted}</strong></span>
        <span>已采纳 <strong>${acceptedCount}</strong></span>
        <span>排队中 <strong>${openCount}</strong></span>
      </div>
      ${renderFeedbackTelemetryBoxHTML(fb)}
      ${!canSubmit ? `<div class="fb-warn-box" id="fb-block-reason" style="margin-bottom:12px">${esc(fb.blockReason || '当前暂时无法提交新反馈，请稍后再试。')}</div>` : ''}
      <form id="fb-submit-form" class="fb-form-grid" novalidate>
        <div class="grid-2">
          <div class="field" style="margin-bottom:0">
            <label for="fb-category">反馈分类</label>
            <select id="fb-category" name="category">
              ${FEEDBACK_CATEGORIES.map(([val, label]) => `<option value="${esc(val)}">${esc(label)}</option>`).join('')}
            </select>
            <div class="field-hint">功能建议欢迎前往 <a href="https://github.com/xJogger/MangaAlpha/issues/new?template=feature_request.yml" target="_blank" rel="noopener noreferrer" style="color:var(--accent)">GitHub Issue 模板 ↗</a></div>
          </div>
          <div class="field" style="margin-bottom:0">
            <label for="fb-title">一句话标题（可选）</label>
            <input type="text" id="fb-title" name="title" maxlength="200" placeholder="可选：简明概括问题或建议">
          </div>
        </div>
        <div class="field" style="margin-bottom:0">
          <label for="fb-description">问题描述（必填）</label>
          <textarea id="fb-description" name="description" rows="4" maxlength="${lim.maxDescChars}" placeholder="请描述遇到的现象、复现步骤或期望表现（至少 ${lim.minDescChars} 字，请勿粘贴反馈码或真实凭据）"></textarea>
          <div class="fb-desc-meta">
            <span id="fb-desc-counter">0 / ${lim.maxDescChars}（至少 ${lim.minDescChars} 字）</span>
            <span>自动脱敏保护，切勿粘贴 Token / 密码 / MAFB- 反馈码</span>
          </div>
        </div>
        <div class="fb-warn-box" id="fb-desc-warn" hidden></div>
        <div class="field" style="margin-bottom:0">
          <label for="fb-images-input">附带截图（可选）</label>
          ${lim.imagesDisabled || lim.maxImages <= 0
            ? `<div class="field-hint">当前账号暂不支持上传截图附件。</div>`
            : `<input type="file" id="fb-images-input" name="images" accept="image/png,image/jpeg,image/webp" multiple>
               <div class="field-hint">最多 ${lim.maxImages} 张（PNG / JPEG / WebP，单张 ≤ ${maxImageMiB} MiB）；上传前自动清除 EXIF / GPS 等隐私信息。</div>
               <div class="fb-images-list" id="fb-images-list"></div>`}
        </div>
        <div class="fb-actions-row" style="justify-content:space-between">
          <label class="check-row">
            <input type="checkbox" id="fb-include-diag" name="includeDiagnostics" checked>
            <span>附带当前脱敏诊断日志</span>
          </label>
          <button type="submit" class="btn btn-sm btn-primary" id="fb-submit-btn" ${canSubmit ? '' : 'disabled'}>一键提交反馈</button>
        </div>
      </form>
      <div class="fb-success-box" id="fb-submit-result" ${lastReceipt ? '' : 'hidden'}>
        ${lastReceipt ? `反馈已提交（单号 <code>${esc(lastReceipt.id || '')}</code>） · <a href="${esc(safeFeedbackURL(lastReceipt.webDetailUrl, portalUrl))}" target="_blank" rel="noopener noreferrer" style="color:var(--accent);font-weight:600">前往官网查看进度 ↗</a>` : ''}
      </div>
      ${recent.length > 0 ? `
        <details class="fb-recent-details">
          <summary>最近反馈记录（${recent.length}）</summary>
          <div class="fb-recent-list">
            ${recent.map((item) => {
              const catLabel = FEEDBACK_CATEGORY_LABELS[item.category] || item.category || '反馈';
              const detailUrl = safeFeedbackURL(item.webDetailUrl, portalUrl);
              const issueUrl = safeFeedbackURL(item.githubIssueUrl, '');
              return `
                <div class="fb-recent-item">
                  <div class="fb-recent-item-head">
                    <div style="display:flex;align-items:center;flex-wrap:wrap;gap:6px">
                      <span class="badge">${esc(catLabel)}</span>
                      <span class="badge badge-accent">${esc(item.statusLabel || item.status || '待处理')}</span>
                      <strong>${esc(item.title || item.id || '未命名反馈')}</strong>
                    </div>
                    <span style="font-size:11.5px;color:var(--text-muted)">${esc(fmtTime(item.createdAt))}</span>
                  </div>
                  ${item.maintainerReply ? `<div class="fb-recent-reply">维护者回复：${esc(item.maintainerReply)}</div>` : ''}
                  <div style="display:flex;flex-wrap:wrap;gap:10px;margin-top:6px;font-size:12px">
                    <a href="${esc(detailUrl)}" target="_blank" rel="noopener noreferrer" style="color:var(--accent)">前往官网查看 ↗</a>
                    ${issueUrl ? `<a href="${esc(issueUrl)}" target="_blank" rel="noopener noreferrer" style="color:var(--accent)">关联 GitHub Issue ↗</a>` : ''}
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
            toast('请输入官方反馈码', 'error');
            return;
          }
          const myFetch = ++fetchSeq;
          if (submitBtn) submitBtn.disabled = true;
          try {
            const next = await api('/admin/api/feedback/bind', { method: 'POST', body: { code } });
            if (myFetch !== fetchSeq || !active()) return;
            toast('官方反馈码已绑定');
            repaint(next, null);
          } catch (err) {
            if (myFetch === fetchSeq && active()) {
              toast(err.message || '绑定反馈码失败', 'error');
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
              toast(err.message || '重试连接失败', 'error');
              retryBtn.disabled = false;
            }
          }
        };
      }

      const unbindBtn = card.querySelector('#fb-unbind-btn');
      if (unbindBtn) {
        unbindBtn.onclick = async () => {
          if (typeof confirmModal === 'function') {
            const ok = await confirmModal('确认解绑当前官方反馈码？解绑后可随时重新绑定。', {
              title: '解绑反馈码',
              confirmText: '确认解绑',
            });
            if (!ok || !active()) return;
          }
          const myFetch = ++fetchSeq;
          unbindBtn.disabled = true;
          try {
            const next = await api('/admin/api/feedback/bind', { method: 'DELETE' });
            if (myFetch !== fetchSeq || !active()) return;
            toast('已解绑官方反馈码');
            repaint(next || { bound: false, portalUrl: FEEDBACK_PORTAL_DEFAULT }, null);
          } catch (err) {
            if (myFetch === fetchSeq && active()) {
              toast(err.message || '解绑失败', 'error');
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
            counterEl.textContent = `${count} / ${lim.maxDescChars}（至少 ${lim.minDescChars} 字）`;
          }
          if (containsFeedbackCodeLeak(descVal) || containsFeedbackCodeLeak(titleVal)) {
            setWarn('检测到疑似官方反馈码（MAFB-），请先删除后再提交，切勿在反馈正文中粘贴反馈码。');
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
              <button type="button" class="btn btn-sm" data-fb-remove-img="${idx}" style="height:22px;padding:0 6px;font-size:11px">移除</button>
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
                toast(`最多上传 ${lim.maxImages} 张截图`, 'error');
                break;
              }
              const typeOK = FEEDBACK_ALLOWED_MIME.has(String(file.type || '').toLowerCase())
                || FEEDBACK_ALLOWED_EXT_RE.test(String(file.name || ''));
              if (!typeOK) {
                toast(`仅支持 PNG / JPEG / WebP 截图：${file.name || ''}`, 'error');
                continue;
              }
              if (Number(file.size || 0) > lim.maxImageBytes) {
                toast(`图片超过单张大小限制：${file.name || ''}`, 'error');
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
            setWarn('检测到疑似官方反馈码（MAFB-），已拦截提交，请移除后重试。');
            toast('请勿在反馈内容中包含反馈码（MAFB-）', 'error');
            return;
          }
          const runeCount = Array.from(descVal).length;
          if (runeCount < lim.minDescChars) {
            setWarn(`问题描述至少需要 ${lim.minDescChars} 个字符（当前 ${runeCount} 字）。`);
            toast(`问题描述至少需要 ${lim.minDescChars} 字`, 'error');
            return;
          }
          if (runeCount > lim.maxDescChars) {
            setWarn(`问题描述不能超过 ${lim.maxDescChars} 个字符。`);
            toast(`问题描述超出长度上限`, 'error');
            return;
          }
          syncDraftIdempotencyKey();
          setWarn('');
          submitting = true;
          if (submitBtn) {
            submitBtn.disabled = true;
            submitBtn.textContent = '提交中…';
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
            toast(`反馈已提交（${(res && res.id) || '成功'}）`);
            const refreshed = await api('/admin/api/feedback/status').catch(() => currentStatus);
            if (myFetch !== fetchSeq || !active()) return;
            repaint(refreshed || currentStatus, res || { id: '' });
          } catch (err) {
            if (myFetch === fetchSeq && active()) {
              toast(err.message || '提交反馈失败', 'error');
              submitting = false;
              if (submitBtn) {
                submitBtn.disabled = currentStatus && currentStatus.canSubmitNow === false;
                submitBtn.textContent = '一键提交反馈';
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
            error: (err && err.message) || '官方反馈服务暂时不可达',
            portalUrl: FEEDBACK_PORTAL_DEFAULT,
          }, lastReceipt);
        },
      );
    }
  }

  // <shard-exports>
  Object.assign(MA.admin, {
    isSelfUpdateBusyState, openSelfUpdateConfirmModal, renderAdminSettings, renderAdminUsers,
  });
  // </shard-exports>
})(window.__MA_INTERNAL__);
