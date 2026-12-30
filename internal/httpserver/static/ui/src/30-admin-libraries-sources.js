/** @param {MangaAlphaInternal} MA */
(function (MA) {
  'use strict';

  // <shard-imports>
  const { state } = MA;
  const {
    actionMenuItem, api, applySweepWatchChanges, bindCD2WatchCard, bindLocalWatchField,
    closeActionMenu, closeModal, confirmModal, esc, fmtBytes, fmtTime,
    formatScheduleSummary, html, isAdminUser, isRemoteMountProvider, mountSweepWatchProbe,
    navigate, openModal, providerLabel, rawHtml, renderActionMenu, renderCD2WatchCardHTML,
    renderLocalWatchFieldHTML, renderShell, toast,
  } = MA.core;
  const { bumpCoverVersion, currentUserId, openBatchMaintModal } = MA.shelf;
  /** @type {MAAdminNamespace['openGDriveModal']} */
  const openGDriveModal = (...args) => MA.admin.openGDriveModal(...args);
  /** @type {MAAdminNamespace['renderLibraryCryptSectionHTML']} */
  const renderLibraryCryptSectionHTML = (...args) => MA.admin.renderLibraryCryptSectionHTML(...args);
  /** @type {MAAdminNamespace['bindLibraryCryptSection']} */
  const bindLibraryCryptSection = (...args) => MA.admin.bindLibraryCryptSection(...args);
  /** @type {MAAdminNamespace['openWebDAVModal']} */
  const openWebDAVModal = (...args) => MA.admin.openWebDAVModal(...args);
  /** @type {MAAdminNamespace['createLibraryActionController']} */
  const createLibraryActionController = (...args) => MA.admin.createLibraryActionController(...args);
  /** @type {MAAdminNamespace['browse115Drawer']} */
  const browse115Drawer = (...args) => MA.admin.browse115Drawer(...args);
  /** @type {MAAdminNamespace['browseLocalDrawer']} */
  const browseLocalDrawer = (...args) => MA.admin.browseLocalDrawer(...args);
  /** @type {MAAdminNamespace['browseWebDAVDrawer']} */
  const browseWebDAVDrawer = (...args) => MA.admin.browseWebDAVDrawer(...args);
  /** @type {MAAdminNamespace['browseGDriveDrawer']} */
  const browseGDriveDrawer = (...args) => MA.admin.browseGDriveDrawer(...args);
  /** @type {MAAdminNamespace['applyCreateLibraryRemoteMountPayload']} */
  const applyCreateLibraryRemoteMountPayload = (...args) => MA.admin.applyCreateLibraryRemoteMountPayload(...args);
  /** @type {MAAdminNamespace['bindRemoteAccountsCard']} */
  const bindRemoteAccountsCard = (...args) => MA.admin.bindRemoteAccountsCard(...args);
  /** @type {MAAdminNamespace['renderCreateLibraryRemoteMountBoxHTML']} */
  const renderCreateLibraryRemoteMountBoxHTML = (...args) => MA.admin.renderCreateLibraryRemoteMountBoxHTML(...args);
  /** @type {MAAdminNamespace['renderRemoteAccountsCardHTML']} */
  const renderRemoteAccountsCardHTML = (...args) => MA.admin.renderRemoteAccountsCardHTML(...args);
  /** @type {MAAdminNamespace['syncCreateLibraryRemoteMountUI']} */
  const syncCreateLibraryRemoteMountUI = (...args) => MA.admin.syncCreateLibraryRemoteMountUI(...args);
  /** @type {MAAdminNamespace['extNormalizeChain']} */
  const extNormalizeChain = (...args) => MA.admin.extNormalizeChain(...args);
  /** @type {MAAdminNamespace['renderAdminBangumi']} */
  const renderAdminBangumi = (...args) => MA.admin.renderAdminBangumi(...args);
  /** @type {MAAdminNamespace['renderAdminJobs']} */
  const renderAdminJobs = (...args) => MA.admin.renderAdminJobs(...args);
  /** @type {MAAdminNamespace['isSelfUpdateBusyState']} */
  const isSelfUpdateBusyState = (...args) => MA.admin.isSelfUpdateBusyState(...args);
  /** @type {MAAdminNamespace['openSelfUpdateConfirmModal']} */
  const openSelfUpdateConfirmModal = (...args) => MA.admin.openSelfUpdateConfirmModal(...args);
  /** @type {MAAdminNamespace['renderAdminSettings']} */
  const renderAdminSettings = (...args) => MA.admin.renderAdminSettings(...args);
  /** @type {MAAdminNamespace['renderAdminUsers']} */
  const renderAdminUsers = (...args) => MA.admin.renderAdminUsers(...args);
  /** @type {MACoreNamespace['isAndroidClient']} */
  const isAndroidClient = (...args) => MA.core.isAndroidClient(...args);
  /** @type {MACoreNamespace['route']} */
  const route = (...args) => MA.core.route(...args);
  // </shard-imports>

  // --- Admin Console (/admin) ---

  async function renderAdmin() {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/^[^\u0004]*\u0004/, '').replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k).replace(/^[^\u0004]*\u0004/, '')));
    if (!isAdminUser()) {
      navigate('/account', true);
      return;
    }
    const sp = new URLSearchParams(location.search);
    const requestedTab = sp.get('tab') || state.adminTab || 'overview';
    if (requestedTab === 'security') {
      const pk = (sp.get('presetKey') || '').trim();
      navigate(pk ? `/account?presetKey=${encodeURIComponent(pk)}` : '/account', true);
      return;
    }
    const tab = requestedTab === 'metadata' ? 'bangumi' : requestedTab;
    state.adminTab = tab;
    document.title = _t('管理后台 · MangaAlpha');

    const tabs = [
      ['overview', _t('概览与连接')],
      ['sources', _t('存储源')],
      ['libraries', _t('书库管理')],
      ['bangumi', _t('admin_tab\u0004元数据刮削')],
      ['jobs', _t('后台任务')],
      ['settings', _t('缓存与设置')],
      ['users', _t('用户管理')],
    ];

    renderShell('admin', `
      <div id="admin-update-banner"></div>
      <div class="admin-tabs">
        ${tabs.map(([id, label]) => `<button type="button" data-admin-tab="${id}" class="${tab === id ? 'active' : ''}">${esc(label)}</button>`).join('')}
      </div>
      <div id="admin-tab-body"><div class="boot-splash" style="min-height:35vh"><div class="spinner"></div></div></div>
    `);

    refreshAdminUpdateBanner();

    document.querySelectorAll('button[data-admin-tab]').forEach((btn) => {
      if (btn.classList.contains('active') && btn.scrollIntoView) {
        requestAnimationFrame(() => {
          try { btn.scrollIntoView({ inline: 'center', block: 'nearest' }); } catch (_) {}
        });
      }
      btn.onclick = () => {
        const next = btn.getAttribute('data-admin-tab');
        state.adminTab = next;
        navigate(`/admin?tab=${encodeURIComponent(next)}`, true);
      };
    });

    const body = document.getElementById('admin-tab-body');
    if (!body) return;
    const renderSeq = (typeof state === 'object' && state ? (state.routeSeq || 0) : 0);

    try {
      switch (tab) {
        case 'sources': await renderAdminSources(body); break;
        case 'libraries': await renderAdminLibraries(body); break;
        case 'bangumi': await renderAdminBangumi(body); break;
        case 'jobs': await renderAdminJobs(body); break;
        case 'settings': await renderAdminSettings(body); break;
        case 'users': await renderAdminUsers(body); break;
        default: await renderAdminOverview(body); break;
      }
    } catch (err) {
      if (err && (err.name === 'AbortError' || err.recovered)) return;
      const curSeq = (typeof state === 'object' && state ? (state.routeSeq || 0) : 0);
      if (curSeq !== renderSeq || !body.isConnected || state.adminTab !== tab) return;
      const msg = (err && err.message) ? String(err.message) : _t('管理后台加载失败，请稍后重试。');
      toast(msg, 'error');
      body.innerHTML = html`
        <div class="card">
          <h3>${_t('页面加载失败')}</h3>
          <p style="color:var(--text-secondary);font-size:13px;margin:8px 0 14px">${msg}</p>
          <div style="display:flex;gap:8px;flex-wrap:wrap">
            <button type="button" class="btn btn-primary" id="admin-tab-retry-btn">${_t('重新加载')}</button>
          </div>
        </div>
      `;
      const retryBtn = (body.querySelector && body.querySelector('#admin-tab-retry-btn')) || document.getElementById('admin-tab-retry-btn');
      if (retryBtn) {
        retryBtn.onclick = () => {
          void route({ reuseAuth: true });
        };
      }
    }
  }

  async function runAdminSubRender(tab, body, fn) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    if (!body || body.isConnected === false || typeof fn !== 'function') return;
    const renderSeq = (typeof state === 'object' && state ? (state.routeSeq || 0) : 0);
    const uid = typeof currentUserId === 'function' ? currentUserId() : (state?.auth?.userId || '');
    try {
      await fn();
    } catch (err) {
      if (err && (err.name === 'AbortError' || err.recovered)) return;
      const curSeq = (typeof state === 'object' && state ? (state.routeSeq || 0) : 0);
      const curUID = typeof currentUserId === 'function' ? currentUserId() : (state?.auth?.userId || '');
      if (curSeq !== renderSeq || body.isConnected === false || curUID !== uid || (tab && state.adminTab !== tab)) return;
      const msg = (err && err.message) ? String(err.message) : _t('刷新管理后台视图失败，请稍后重试。');
      toast(msg, 'error');
    }
  }

  function paintAdminUpdateBanner(st) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const slot = document.getElementById('admin-update-banner');
    if (!slot) return;
    if (!st) {
      slot.innerHTML = '';
      return;
    }
    const isAndroid = navigator.userAgent.includes('FK115Android/');
    const busy = typeof isSelfUpdateBusyState === 'function' && isSelfUpdateBusyState(st.selfUpdateState);
    if (busy) {
      slot.innerHTML = `
        <div class="update-banner">
          <div class="update-banner-main">
            <span class="badge badge-accent">${esc(_t('升级进行中'))}</span>
            <span>${esc(st.selfUpdateMessage || _t('正在升级至 {version}…', { version: st.selfUpdateTargetVersion || st.latestVersion || _t('新版本') }))}</span>
          </div>
          <div class="update-banner-actions">
            <button type="button" class="btn btn-sm btn-primary" id="upd-banner-detail">${esc(_t('查看升级进度'))}</button>
          </div>
        </div>
      `;
      const detailBtn = document.getElementById('upd-banner-detail');
      if (detailBtn) {
        detailBtn.onclick = () => {
          state.adminTab = 'settings';
          navigate('/admin?tab=settings', true);
        };
      }
      return;
    }
    if (!st.hasUpdate || st.dismissed || !st.latestVersion) {
      slot.innerHTML = '';
      return;
    }
    const canSelfUpdate = !isAndroid && Boolean(st.selfUpdateSupported) && !st.checksumsUnavailable;
    slot.innerHTML = `
      <div class="update-banner">
        <div class="update-banner-main">
          <span class="badge badge-accent">${esc(_t('新版本'))}</span>
          <span>${_t('发现 MangaAlpha {latest}（当前 {current}）', { latest: `<strong>${esc(st.latestVersion)}</strong>`, current: esc(st.currentVersion || '-') })}</span>
          ${st.inDocker && st.dockerCommand ? `<code>${esc(st.dockerCommand)}</code>` : ''}
        </div>
        <div class="update-banner-actions">
          ${isAndroid
            ? `<a class="btn btn-sm btn-primary" href="/__android/settings">${esc(_t('手机端下载并安装'))}</a>`
            : (canSelfUpdate
              ? `<button type="button" class="btn btn-sm btn-primary" id="upd-banner-apply">${esc(_t('一键下载并升级'))}</button>
                 <button type="button" class="btn btn-sm" id="upd-banner-detail">${esc(_t('查看详情'))}</button>`
              : `<button type="button" class="btn btn-sm btn-primary" id="upd-banner-detail">${esc(_t('查看更新与下载'))}</button>`)}
          <button type="button" class="btn btn-sm" id="upd-banner-dismiss">${esc(_t('忽略此版本'))}</button>
        </div>
      </div>
    `;
    const applyBtn = document.getElementById('upd-banner-apply');
    if (applyBtn && typeof openSelfUpdateConfirmModal === 'function') {
      applyBtn.onclick = () => {
        openSelfUpdateConfirmModal(st, () => {
          const tabBody = document.getElementById('admin-tab-body');
          if (state.adminTab === 'settings' && tabBody) {
            if (typeof runAdminSubRender === 'function') {
              void runAdminSubRender('settings', tabBody, () => renderAdminSettings(tabBody));
            } else {
              void renderAdminSettings(tabBody).catch((err) => {
                if (err && err.name !== 'AbortError' && !err.recovered) toast(err.message || _t('刷新失败'), 'error');
              });
            }
          } else {
            state.adminTab = 'settings';
            navigate('/admin?tab=settings', true);
          }
        });
      };
    }
    const detailBtn = document.getElementById('upd-banner-detail');
    if (detailBtn) {
      detailBtn.onclick = () => {
        state.adminTab = 'settings';
        navigate('/admin?tab=settings', true);
      };
    }
    const dismissBtn = document.getElementById('upd-banner-dismiss');
    if (dismissBtn) {
      dismissBtn.onclick = async () => {
        try {
          state.updateStatus = await api('/admin/api/update/config', {
            method: 'PUT',
            body: { dismissVersion: st.latestVersion },
          });
          paintAdminUpdateBanner(state.updateStatus);
          toast(_t('已忽略 {version} 的更新提示', { version: st.latestVersion }));
        } catch (err) { toast(err.message, 'error'); }
      };
    }
  }

  async function refreshAdminUpdateBanner() {
    const seq = (typeof state === 'object' && state ? (state.routeSeq || 0) : 0);
    const reqSeq = (state.adminUpdateBannerReqSeq = (state.adminUpdateBannerReqSeq || 0) + 1);
    const uid = state.auth?.userId || '';
    try {
      const st = await api('/admin/api/update/status');
      const curSeq = (typeof state === 'object' && state ? (state.routeSeq || 0) : 0);
      if (curSeq !== seq || reqSeq !== state.adminUpdateBannerReqSeq || (state.auth?.userId || '') !== uid) return;
      state.updateStatus = st;
      paintAdminUpdateBanner(st);
    } catch (_) {}
  }

  async function renderAdminOverview(body) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const seq = (typeof state === 'object' && state ? (state.routeSeq || 0) : 0);
    const reqSeq = (state.adminOverviewReqSeq = (state.adminOverviewReqSeq || 0) + 1);
    const uid = state.auth?.userId || '';
    const st = await api('/admin/api/status');
    const curSeq = (typeof state === 'object' && state ? (state.routeSeq || 0) : 0);
    if (curSeq !== seq || reqSeq !== state.adminOverviewReqSeq || body?.isConnected === false || (state.auth?.userId || '') !== uid) return;
    const perf = st.performance || {};
    const addrs = st.mihonAddresses || [];
    body.innerHTML = `
      <div class="stat-grid">
        <div class="stat-box"><div class="k">${esc(_t('有效书库数'))}</div><div class="v">${st.libraries}${st.hiddenLibraries > 0 ? `<span class="stat-note">${esc(_t('已隐藏 {count}', { count: st.hiddenLibraries }))}</span>` : ''}</div></div>
        <div class="stat-box"><div class="k">${esc(_t('漫画系列总数'))}</div><div class="v">${Number(st.series || 0).toLocaleString()}${(!st.showNsfw && st.nsfwSeries > 0) ? `<span class="stat-note">${esc(_t('已隐藏 NSFW {count} 部', { count: Number(st.nsfwSeries).toLocaleString() }))}</span>` : ''}</div></div>
        <div class="stat-box"><div class="k">${esc(_t('漫画文件总数'))}</div><div class="v">${Number(st.books || 0).toLocaleString()}</div></div>
        <div class="stat-box"><div class="k">${esc(_t('漫画总容量'))}</div><div class="v">${fmtBytes(st.comicBytes)}</div></div>
        ${`<div class="stat-box"><div class="k">元数据已匹配</div><div class="v">${Number(st.bgmMatched || 0).toLocaleString()}</div></div>`.replace('>元数据已匹配<', `>${esc(_t('元数据已匹配'))}<`)}
        <div class="stat-box"><div class="k">${esc(_t('115 / WebDAV 状态'))}</div><div class="v" style="font-size:15px">${esc(st.configured115 ? _t('115 已连接') : _t('115 未配'))} · ${esc(_t('WebDAV {count} 个', { count: st.webdavAccounts || 0 }))}</div></div>
      </div>

      <div class="grid-2">
        <div class="card">
          <h3>${esc(_t('客户端接入地址'))}</h3>
          <p style="color:var(--text-secondary);font-size:13px">${_t('使用账号密码登录。支持 API Key 的客户端也可使用在 {link} 中生成的个人密钥。', { link: `<a href="/account" data-nav style="color:var(--accent)">${esc(_t('「账号设置」'))}</a>` })}</p>
          <div style="display:grid;gap:8px;margin-top:10px">
            <div style="font-size:12.5px;color:var(--text-secondary)">
              <a href="https://github.com/xJogger/MangaAlpha/releases/latest" target="_blank" rel="noopener noreferrer" style="color:var(--accent)"><strong>${esc(_t('MangaAlpha 官方 Android 客户端 ↗'))}</strong></a>${esc(_t('（Android 首选）'))}
              ${isAndroidClient() ? `<span class="badge badge-success">${esc(_t('当前正在使用'))}</span>` : ''}
              <div>${esc(_t('首次启动时，墨水屏选「电纸书模式（连接远程服务器）」，手机或平板选「阅读器模式（连接远程服务器）」，填入下方地址并登录。要在 Android 设备上管理本机目录、115 或 WebDAV 书库，请选「服务器 + 阅读器模式（本机内嵌服务）」。'))}</div>
              <div>${_t('第三方 Komga 客户端共用此地址，包括 {koharia}、{mihon}（装有 Komga 扩展）与 KMReader（iOS / macOS）。', {
                koharia: `<a href="https://github.com/Mister-album/Koharia" target="_blank" rel="noopener noreferrer" style="color:var(--accent)">${esc(_t('Koharia（Android）↗'))}</a>`,
                mihon: `<a href="https://mihon.app/" target="_blank" rel="noopener noreferrer" style="color:var(--accent)">${esc(_t('Mihon（Android）↗'))}</a>`,
              })}</div>
            </div>
            ${(addrs.length ? addrs : [st.adminUrl || location.origin]).map((u) => `<div class="code-box">${esc(u)}</div>`).join('')}
            <div style="font-size:12.5px;color:var(--text-secondary);margin-top:4px">
              ${_t('{koreader}（封闭式墨水屏阅读器支持安装 KOReader 的设备，推荐搭配 {plugin} 插件 · 点击直读 / 章节导航 / 零提前建索引 / 双向同步进度）', {
                koreader: `<strong><a href="https://koreader.rocks/" target="_blank" rel="noopener noreferrer" style="color:var(--accent)">KOReader ↗</a> ${esc(_t('墨水屏'))}</strong>`,
                plugin: '<a href="https://github.com/hugo1120/opdsforcomic.koplugin/releases" target="_blank" rel="noopener noreferrer" style="color:var(--accent)"><code>opdsforcomic.koplugin</code> ↗</a>',
              })}
            </div>
            ${(addrs.length ? addrs : [st.adminUrl || location.origin]).map((u) => `<div class="code-box">${esc(u.replace(/\/+$/, ''))}/api/opds/v1.2</div>`).join('')}
            <div style="font-size:12.5px;color:var(--text-secondary);margin-top:4px">
              <strong>${esc(_t('标准 Komga OPDS v1.2'))}</strong>${esc(_t('（兼容其他标准 OPDS 阅读客户端）'))}
            </div>
            ${(addrs.length ? addrs : [st.adminUrl || location.origin]).map((u) => `<div class="code-box">${esc(u.replace(/\/+$/, ''))}/opds/v1.2/catalog</div>`).join('')}
          </div>
          <div style="margin-top:12px;font-size:12.5px;color:var(--text-muted)">
            ${_t('版本：{version} · 数据目录：{dataDir}', { version: `<code>${esc(st.version)}</code>`, dataDir: `<code>${esc(st.dataDir)}</code>` })}
          </div>
        </div>

        <div class="overview-side-col">
          <div class="card">
            <h3>${esc(_t('全局索引与流式读取统计'))}</h3>
            <div style="display:grid;gap:8px;font-size:13px;color:var(--text-secondary)">
              <div>${_t('已建立归档索引单册：{count}', { count: `<strong>${Number(perf.indexCount ?? perf.indexedBooksCount ?? 0).toLocaleString()}</strong>` })}</div>
              <div>${_t('累计真实 Range 读取流量：{bytes}（{requests} 次请求）', { bytes: `<strong>${fmtBytes(perf.downloadBytes || 0)}</strong>`, requests: Number(perf.downloadSamples || 0).toLocaleString() })}</div>
            </div>
          </div>

          <div class="card" id="admin-overview-feedback-card">
            <h3>${esc(_t('问题反馈与需求建议'))}</h3>
            <p style="font-size:12.5px;color:var(--text-secondary);margin:0 0 12px;line-height:1.6">
              ${_t('遇到异常推荐在后台直接一键反馈（自动附带{diag}并支持隐私剥离后的截图上传），或前往官方反馈中心追踪进度；功能建议欢迎提交 GitHub Issue。疑似安全漏洞请走私下安全通道报告，切勿公开粘贴真实凭据或反馈码。', { diag: `<strong>${esc(_t('脱敏诊断日志'))}</strong>` })}
            </p>
            <div style="display:flex;flex-wrap:wrap;gap:8px;align-items:center">
              <a class="btn btn-sm btn-primary" href="/admin?tab=settings#diagnostics" data-nav>${esc(_t('一键反馈 Bug（附脱敏日志与截图）'))}</a>
              <a class="btn btn-sm" href="https://malpha.cc/feedback" target="_blank" rel="noopener noreferrer">${esc(_t('官方反馈中心 ↗'))}</a>
              <a class="btn btn-sm" href="https://github.com/xJogger/MangaAlpha/issues/new?template=feature_request.yml" target="_blank" rel="noopener noreferrer">${esc(_t('提交功能需求（GitHub）↗'))}</a>
            </div>
          </div>
        </div>
      </div>
    `;
  }

  let sourcesRenderSeq = 0;

  async function renderAdminSources(body) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    if (!body || !body.isConnected) return;
    const reqSeq = ++sourcesRenderSeq;
    const renderRouteSeq = (typeof state === 'object' && state ? state.routeSeq : 0);
    const uid = currentUserId();
    const [acc115, webdavs, gdrives, remoteAccounts, cd2WatchCfg, allLibs] = await Promise.all([
      api('/admin/api/account'),
      api('/admin/api/webdav-accounts'),
      api('/admin/api/gdrive-accounts').catch(() => []),
      api('/admin/api/remote-accounts').catch(() => []),
      api('/admin/api/cd2-watch').catch(() => null),
      api('/admin/api/libraries').catch(() => []),
    ]);
    const gdrivesList = Array.isArray(gdrives) ? gdrives : [];
    if (reqSeq !== sourcesRenderSeq || renderRouteSeq !== (typeof state === 'object' && state ? state.routeSeq : 0) || !body.isConnected || uid !== currentUserId()) return;
    body.innerHTML = `
      <div class="grid-2">
        <div class="card">
          <h3>${esc(_t('115 开放平台令牌'))}</h3>
          <p style="font-size:12.5px;color:var(--text-muted)">${esc(_t('状态：RefreshToken {refresh} · AccessToken {access} · 更新于 {time}', {
            refresh: acc115.hasRefreshToken ? _t('✅ 已保存') : _t('❌ 未配置'),
            access: acc115.hasAccessToken ? _t('✅ 已保存') : _t('未缓存'),
            time: fmtTime(acc115.updatedAt),
          }))}</p>
          <details class="field-hint"${acc115.hasRefreshToken ? '' : ' open'}>
            <summary>${esc(_t('如何获取 115 Token？'))}</summary>
            <ol>
              <li>${_t('打开 {link}，选择 115 网盘的 OAuth2 授权登录。', { link: `<a href="https://api.oplist.org/" target="_blank" rel="noopener noreferrer">${esc(_t('OpenList 授权工具 ↗'))}</a>` })}</li>
              <li>${esc(_t('勾选「使用 OpenList 提供的参数」，点击获取 Token，再在弹出的窗口登录 115 并确认授权。'))}</li>
              <li>${_t('将 {refresh} 和 {access}（可选）粘贴到下方同名字段，点击「保存并验证」。请勿分享或公开截图中的 Token。', { refresh: '<strong>Refresh Token</strong>', access: '<strong>Access Token</strong>' })}</li>
            </ol>
          </details>
          <div class="field">
            <label>${esc(_t('Refresh Token（留空则保留现有）'))}</label>
            <input type="password" id="s115-refresh" placeholder="${esc(_t('输入新的 115 Refresh Token'))}">
          </div>
          <div class="field">
            <label>${esc(_t('Access Token（可选，留空自动刷新）'))}</label>
            <input type="password" id="s115-access" placeholder="${esc(_t('可选 Access Token'))}">
          </div>
          <div style="display:flex;gap:8px;flex-wrap:wrap">
            <button type="button" class="btn btn-primary" id="s115-save">${esc(_t('保存并验证'))}</button>
            <button type="button" class="btn" id="s115-test">${esc(_t('测试当前连接'))}</button>
            <button type="button" class="btn" id="s115-force-refresh">${esc(_t('强制刷新令牌'))}</button>
          </div>
        </div>

        <div class="card">
          <h3>${esc(_t('本地磁盘与 SMB 挂载目录说明'))}</h3>
          <p style="color:var(--text-secondary);font-size:13px">
            ${_t('本地目录存储源无需预配账号，支持服务器本地磁盘、Linux 挂载的 SMB/CIFS 共享（如 {linux1}、{linux2}）以及 Windows 映射网络驱动器（如 {win1} 或 {win2}）。', {
              linux1: '<code>/share/manga</code>',
              linux2: '<code>/mnt/smb</code>',
              win1: '<code>Z:\\</code>',
              win2: '<code>\\\\nas\\manga</code>',
            })}
          </p>
          <ul style="color:var(--text-muted);font-size:12.5px;padding-left:18px;line-height:1.7">
            <li>${_t('通过内核 {reader} 原生按偏移量随机读取，自动跳过分块磁盘缓存，零双份空间浪费，并针对 SMB 目录遍历去除了多余元数据往返。', { reader: '<code>io.ReaderAt</code>' })}</li>
            <li>${_t('内置{guard}：当已有漫画数据的本地/SMB 根目录因断连变为空目录时，自动中止扫描并保留全部历史系列、元数据与阅读进度。', { guard: `<strong>${esc(_t('空挂载点防误删保护'))}</strong>` })}</li>
            <li>${_t('Docker 部署时可将宿主机目录或 SMB 挂载点通过 {mount} 只读映射进容器。', { mount: '<code>-v /share/manga:/manga:ro</code>' })}</li>
          </ul>
        </div>
      </div>

      <div class="card">
        <div class="section-head">
          <h3>${esc(_t('WebDAV 账号列表（支持 OpenList / CloudDrive2 / 群晖 / Nextcloud 等）'))}</h3>
          <button type="button" class="btn btn-primary btn-sm" id="wd-add-btn">${esc(_t('+ 新增 WebDAV 账号'))}</button>
        </div>
        ${(webdavs || []).length === 0
          ? `<div class="empty-box">${esc(_t('暂未添加 WebDAV 账号。'))}</div>`
          : `<div class="table-wrap"><table class="data-table">
              <thead><tr><th>${esc(_t('名称'))}</th><th>${esc(_t('服务器地址'))}</th><th>${esc(_t('用户名'))}</th><th>${esc(_t('限速 (req/s)'))}</th><th>TLS</th><th>${esc(_t('操作'))}</th></tr></thead>
              <tbody>
                ${webdavs.map((w) => `
                  <tr>
                    <td><strong>${esc(w.name)}</strong></td>
                    <td class="cell-wrap"><code>${esc(w.baseUrl)}</code></td>
                    <td>${esc(w.username || '—')}</td>
                    <td>${w.ratePerSecond || 8}</td>
                    <td>${w.insecureTls ? `<span class="badge badge-warn">${esc(_t('跳过证书校验'))}</span>` : esc(_t('标准验证'))}</td>
                    <td><div class="table-actions">
                      <button type="button" class="btn btn-sm" data-wd-test="${esc(w.id)}">${esc(_t('测试'))}</button>
                      <button type="button" class="btn btn-sm" data-wd-edit='${esc(JSON.stringify(w))}'>${esc(_t('编辑'))}</button>
                      <button type="button" class="btn btn-sm" data-wd-del="${esc(w.id)}">${esc(_t('删除'))}</button>
                    </div></td>
                  </tr>`).join('')}
              </tbody>
            </table></div>`}
      </div>

      <div class="card">
        <div class="section-head">
          <h3>${esc(_t('Google Drive 账号列表（只读 OAuth / rclone Token JSON）'))}</h3>
          <button type="button" class="btn btn-primary btn-sm" id="gd-add-btn">${esc(_t('+ 新增 Google Drive 账号'))}</button>
        </div>
        ${gdrivesList.length === 0
          ? `<div class="empty-box">${_t('暂未添加 Google Drive 账号。支持自建 Google Cloud OAuth 网页授权或直接粘贴 {cmd} Token JSON。', { cmd: '<code>rclone authorize "drive"</code>' })}</div>`
          : `<div class="table-wrap"><table class="data-table">
              <thead><tr><th>${esc(_t('名称'))}</th><th>${esc(_t('接入模式'))}</th><th>${esc(_t('账号邮箱'))}</th><th>${esc(_t('授权状态'))}</th><th>${esc(_t('限速 (req/s)'))}</th><th>${esc(_t('操作'))}</th></tr></thead>
              <tbody>
                ${gdrivesList.map((g) => `
                  <tr>
                    <td><strong>${esc(g.name)}</strong>${g.teamDriveId ? `<div style="font-size:11.5px;color:var(--text-muted)">${esc(_t('共享云盘：'))}<code>${esc(g.teamDriveId)}</code></div>` : ''}</td>
                    <td><span class="badge">${g.authMode === 'token_json' ? 'Token JSON' : esc(_t('自建 OAuth'))}</span> ${g.useProxy === false ? `<span class="badge" data-gd-proxy-badge="direct">${esc(_t('直连'))}</span>` : `<span class="badge badge-accent" data-gd-proxy-badge="proxy">${esc(_t('代理'))}</span>`}</td>
                    <td>${esc(g.email || '—')}</td>
                    <td>${g.hasToken ? `<span class="badge badge-success">${esc(_t('已授权'))}</span>` : `<span class="badge badge-warn">${esc(_t('待授权'))}</span>`}${g.tokenExpiry ? `<div style="font-size:11.5px;color:var(--text-muted)">${esc(_t('到期：{time}', { time: fmtTime(g.tokenExpiry) }))}</div>` : ''}</td>
                    <td>${g.ratePerSecond || 8}</td>
                    <td><div class="table-actions">
                      <button type="button" class="btn btn-sm" data-gd-test="${esc(g.id)}">${esc(_t('测试'))}</button>
                      <button type="button" class="btn btn-sm" data-gd-edit='${esc(JSON.stringify(g))}'>${esc(_t('编辑'))}</button>
                      <button type="button" class="btn btn-sm" data-gd-del="${esc(g.id)}">${esc(_t('删除'))}</button>
                    </div></td>
                  </tr>`).join('')}
              </tbody>
            </table></div>`}
      </div>
      ${typeof renderRemoteAccountsCardHTML === 'function' ? renderRemoteAccountsCardHTML(remoteAccounts) : ''}
      ${typeof renderCD2WatchCardHTML === 'function' ? renderCD2WatchCardHTML(cd2WatchCfg, allLibs) : ''}
    `;

    const refreshSources = () => (typeof runAdminSubRender === 'function'
      ? runAdminSubRender('sources', body, () => renderAdminSources(body))
      : renderAdminSources(body).catch((err) => {
        if (err && err.name !== 'AbortError' && !err.recovered) toast(err.message || _t('刷新失败'), 'error');
      }));
    if (typeof bindRemoteAccountsCard === 'function') {
      bindRemoteAccountsCard(body, remoteAccounts, refreshSources);
    }
    if (typeof bindCD2WatchCard === 'function') {
      bindCD2WatchCard(body, cd2WatchCfg, allLibs);
    }

    document.getElementById('s115-save').onclick = async () => {
      try {
        await api('/admin/api/account', {
          method: 'PUT',
          body: {
            refreshToken: document.getElementById('s115-refresh').value.trim(),
            accessToken: document.getElementById('s115-access').value.trim(),
          },
        });
        toast(_t('115 账号保存并验证成功'));
        void refreshSources();
      } catch (err) { toast(err.message, 'error'); }
    };
    document.getElementById('s115-test').onclick = async () => {
      try { await api('/admin/api/account/test', { method: 'POST' }); toast(_t('115 连接正常')); }
      catch (err) { toast(err.message, 'error'); }
    };
    document.getElementById('s115-force-refresh').onclick = async () => {
      try { await api('/admin/api/account/refresh', { method: 'POST' }); toast(_t('115 令牌刷新成功')); void refreshSources(); }
      catch (err) { toast(err.message, 'error'); }
    };

    document.getElementById('wd-add-btn').onclick = () => openWebDAVModal(null, () => refreshSources());
    body.querySelectorAll('button[data-wd-test]').forEach((btn) => {
      btn.onclick = async () => {
        try {
          await api('/admin/api/webdav-accounts/test', { method: 'POST', body: { id: btn.getAttribute('data-wd-test') } });
          toast(_t('WebDAV 连接测试通过'));
        } catch (err) { toast(err.message, 'error'); }
      };
    });
    body.querySelectorAll('button[data-wd-edit]').forEach((btn) => {
      btn.onclick = () => openWebDAVModal(JSON.parse(btn.getAttribute('data-wd-edit')), () => refreshSources());
    });
    body.querySelectorAll('button[data-wd-del]').forEach((btn) => {
      btn.onclick = async () => {
        if (btn.disabled) return;
        const confirmed = await confirmModal(_t('确认删除该 WebDAV 账号？（若仍有书库使用该账号将拒绝删除）'), {
          title: _t('删除 WebDAV 账号'),
          confirmText: _t('确认删除'),
        });
        if (!confirmed || !btn.isConnected || btn.disabled) return;
        const origText = btn.textContent;
        btn.disabled = true;
        btn.textContent = _t('删除中…');
        try {
          await api(`/admin/api/webdav-accounts/${encodeURIComponent(btn.getAttribute('data-wd-del'))}`, { method: 'DELETE' });
          toast(_t('已删除 WebDAV 账号'));
        } catch (err) {
          btn.disabled = false;
          btn.textContent = origText;
          toast(err.message, 'error');
          return;
        }
        if (!body.isConnected) return;
        await refreshSources();
      };
    });

    const gdAddBtn = document.getElementById('gd-add-btn');
    if (gdAddBtn) gdAddBtn.onclick = () => openGDriveModal(null, () => refreshSources());
    body.querySelectorAll('button[data-gd-test]').forEach((btn) => {
      btn.onclick = async () => {
        try {
          const res = await api('/admin/api/gdrive-accounts/test', { method: 'POST', body: { id: btn.getAttribute('data-gd-test') } });
          toast(res && res.email ? _t('Google Drive 连接正常（{email}）', { email: res.email }) : _t('Google Drive 连接测试通过'));
          if (res && res.email) void refreshSources();
        } catch (err) { toast(err.message, 'error'); }
      };
    });
    body.querySelectorAll('button[data-gd-edit]').forEach((btn) => {
      btn.onclick = () => openGDriveModal(JSON.parse(btn.getAttribute('data-gd-edit')), () => refreshSources());
    });
    body.querySelectorAll('button[data-gd-del]').forEach((btn) => {
      btn.onclick = async () => {
        if (btn.disabled) return;
        const confirmed = await confirmModal(_t('确认删除该 Google Drive 账号？（若仍有书库使用该账号将拒绝删除）'), {
          title: _t('删除 Google Drive 账号'),
          confirmText: _t('确认删除'),
        });
        if (!confirmed || !btn.isConnected || btn.disabled) return;
        const origText = btn.textContent;
        btn.disabled = true;
        btn.textContent = _t('删除中…');
        try {
          await api(`/admin/api/gdrive-accounts/${encodeURIComponent(btn.getAttribute('data-gd-del'))}`, { method: 'DELETE' });
          toast(_t('已删除 Google Drive 账号'));
        } catch (err) {
          btn.disabled = false;
          btn.textContent = origText;
          toast(err.message, 'error');
          return;
        }
        if (!body.isConnected) return;
        await refreshSources();
      };
    });
  }

  // --- Admin Libraries Tab ---

  async function renderAdminLibraries(body) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const refreshLibraries = () => (typeof runAdminSubRender === 'function'
      ? runAdminSubRender('libraries', body, () => renderAdminLibraries(body))
      : renderAdminLibraries(body).catch((err) => {
        if (err && err.name !== 'AbortError' && !err.recovered) toast(err.message || _t('刷新失败'), 'error');
      }));
    const seq = (typeof state === 'object' && state ? (state.routeSeq || 0) : 0);
    const reqSeq = (state.adminLibrariesReqSeq = (state.adminLibrariesReqSeq || 0) + 1);
    const uid = state.auth?.userId || '';
    const [libs, webdavs, gdrives, remoteAccounts, schedRes, extOverview, sweepPrefRes] = await Promise.all([
      api('/admin/api/libraries'),
      api('/admin/api/webdav-accounts'),
      api('/admin/api/gdrive-accounts').catch(() => []),
      api('/admin/api/remote-accounts').catch(() => []),
      api('/admin/api/schedules').catch(() => ({ timezone: '', schedules: {} })),
      api('/admin/api/metadata/overview').catch((err) => err && err.status === 404
        ? api('/admin/api/ext-meta/overview').catch(() => ({}))
        : ({})),
      api('/admin/api/sweep-prefs').catch(() => ({ prefs: {} })),
    ]);
    const curSeq = (typeof state === 'object' && state ? (state.routeSeq || 0) : 0);
    if (curSeq !== seq || reqSeq !== state.adminLibrariesReqSeq || body?.isConnected === false || (state.auth?.userId || '') !== uid) return;
    const allLibs = libs || [];
    const gdrivesList = Array.isArray(gdrives) ? gdrives : [];
    const schedulesMap = (schedRes && schedRes.schedules) || {};
    const sweepPrefsMap = Object.assign({}, (sweepPrefRes && sweepPrefRes.prefs) || {});
    const serverTZ = (schedRes && schedRes.timezone) || '';
    const hiddenLibCount = allLibs.filter((l) => !l.enabled && !l.unionParentId).length;
    const subLibCount = allLibs.filter((l) => Boolean(l.unionParentId)).length;
    const ctl = createLibraryActionController({
      allLibs,
      schedulesMap,
      sweepPrefsMap,
      serverTZ,
      extOverview,
      navigateOnTaskStart: true,
      isActive: () => body.isConnected !== false && (state.auth?.userId || '') === uid,
      onMutated: () => { void refreshLibraries(); },
      onBusyChange: () => { body.syncLibraryBatch?.(); },
    });
    const {
      libByID, subsByUnion, topLibs, enabledLibs, eligibleForNewUnion,
      libraryChains, chainCandidates, hasOnlineCapable, sourcesByID,
      oneshotRule, sameOneshotRule, oneshotBadges, renderUnionPicker,
      isRMProvider, unionRulesCompatible, firstUnionPhysical, scannable, refreshUnion,
    } = ctl;
    const chainNeedsRematchForLib = (lib) => Boolean(lib && lib.enabled !== false && lib.metadataChainNeedsRematch);
    const rematchLibsCount = topLibs.filter((lib) => !lib.unionParentId && lib.enabled !== false && chainNeedsRematchForLib(lib)).length;
    const scrapeModes = [
      ['incremental', _t('增量匹配（推荐）'), ''],
      ['retry_unmatched', _t('重试未命中'), ''],
      ['force', _t('全量重匹配'), _t('顺延链变更时使用，大库耗时较长')],
    ];
    const onlineScrapeHTML = (attrs) => hasOnlineCapable
      ? `<div class="action-menu-divider"></div><label class="action-menu-check check-row"><input type="checkbox" ${attrs}><span>${esc(_t('允许低速在线补全'))}</span></label>` : '';
    const renderScrapeMenuItems = (attrFn, disabledAttr) => scrapeModes.map(([mode, label, hint]) => (
      `<button type="button" class="action-menu-item" ${attrFn(mode)} ${disabledAttr}><span>${esc(label)}</span>${hint ? ` <span class="action-menu-item-hint">${esc(hint)}</span>` : ''}</button>`
    )).join('');
    const chainBadgesHTML = (lib) => {
      const chain = extNormalizeChain(libraryChains[lib.id]?.length ? libraryChains[lib.id] : extOverview?.defaultChain);
      if (!chain.length) return `<span class="badge badge-bgm">${esc(_t('顺延链：默认（内置 Bangumi）'))}</span>`;
      return chain.map((id, index) => {
        const source = sourcesByID.get(id);
        return `<span class="badge ${source?.enabled === false ? '' : 'badge-accent'}">#${index + 1} ${esc(source?.name || id)}</span>
          ${source?.enabled === false ? `<span class="badge badge-warn">${esc(_t('已停用'))}</span>` : ''}`;
      }).join('<span class="extmeta-chain-arrow">→</span>');
    };

    if (state.activeActionMenu && body.contains(state.activeActionMenu.trigger)) closeActionMenu();
    const selectedLibIds = new Set(Array.from(body.querySelectorAll('input[data-lib-select]'))
      .filter((box) => box.checked && libByID.get(box.getAttribute('data-lib-select'))?.enabled)
      .map((box) => box.getAttribute('data-lib-select')));
    const batchOnlineChecked = Boolean(body.querySelector('#lib-batch-scrape-online')?.checked);
    const prevLibOnlineChecked = new Set(Array.from(body.querySelectorAll('input[data-lib-scrape-online]'))
      .filter((box) => box.checked)
      .map((box) => box.getAttribute('data-lib-scrape-online')));

    const renderWatchBadgeHTML = (lib) => {
      if (!lib || lib.providerType !== 'local' || !lib.watchEnabled) return '';
      const ws = (lib.watchStatus && typeof lib.watchStatus === 'object') ? lib.watchStatus : null;
      if (ws && ws.degraded) {
        const errTitle = ws.lastError ? ` title="${esc(ws.lastError)}"` : '';
        return `<span class="badge badge-danger"${errTitle}>${esc(_t('实时监控异常'))}</span>`;
      }
      if (ws && ws.initializing) {
        const initCount = Number(ws.watchCount || 0);
        const initTitle = initCount > 0 ? _t('已注册 {count} 个监听目录，仍在递归初始化中', { count: initCount }) : _t('正在后台递归注册监听目录');
        return `<span class="badge badge-accent" title="${esc(initTitle)}">${esc(_t('监控初始化中…'))}</span>`;
      }
      const watchCount = ws ? Number(ws.watchCount || 0) : 0;
      if (watchCount > 0) {
        const watchLimit = Number(ws.watchLimit || 0);
        const title = watchLimit > 0
          ? _t('监听中 · {count} 个目录 / 上限 {limit}', { count: watchCount, limit: watchLimit })
          : _t('监听中 · {count} 个目录', { count: watchCount });
        return `<span class="badge badge-success" title="${esc(title)}">${esc(_t('实时监控'))}</span>`;
      }
      return `<span class="badge badge-success">${esc(_t('实时监控'))}</span>`;
    };

    const renderWatchDegradedDetailHTML = (lib) => {
      if (!lib || lib.providerType !== 'local' || !lib.watchEnabled) return '';
      const ws = (lib.watchStatus && typeof lib.watchStatus === 'object') ? lib.watchStatus : null;
      if (!ws || !ws.degraded) return '';
      const reason = ws.lastError || _t('实时监控实例已停止，请检查挂载状态或系统限制。');
      return `<div style="font-size:12px;color:var(--danger);margin-top:2px;overflow-wrap:anywhere;word-break:break-word">${esc(_t('实时监控异常：{reason}', { reason }))}</div>`;
    };

    const renderMountAccessSummaryHTML = (lib) => {
      if (!lib || lib.unionParentId || lib.providerType === 'union' || isRMProvider(lib.providerType)) return '';
      const summary = lib.mountAccessSummary;
      if (!summary || typeof summary !== 'object') return '';
      const viewers = Array.isArray(summary.viewers) ? summary.viewers.filter(Boolean) : [];
      const mounters = Array.isArray(summary.mounters) ? summary.mounters.filter(Boolean) : [];
      const sep = _t('、');
      const viewText = viewers.length ? viewers.join(sep) : _t('仅管理员');
      const mountText = mounters.length ? mounters.join(sep) : _t('无');
      return html`<div class="lib-mount-access-summary" data-lib-mount-summary="${lib.id}" style="display:flex;flex-wrap:wrap;align-items:center;gap:6px;margin-top:6px;font-size:12px">
        <a href="/admin?tab=users" data-nav class="badge" title="${_t('点击前往用户管理调整浏览与远端挂载权限')}">${_t('可浏览：{viewers} · 可远端挂载：{mounters}', { viewers: viewText, mounters: mountText })}</a>
      </div>`;
    };

    const renderLibCardHTML = (l, nested = false, layerRank = 0) => {
      const isUnion = l.providerType === 'union', isSub = Boolean(l.unionParentId);
      const isVirtualOnly = isRMProvider(l.providerType) || (isUnion && (l.unionLayers || []).length > 0 && (l.unionLayers || []).every((ly) => isRMProvider(ly.providerType)));
      const batchSubmitting = Boolean(state.extMetaBatchSubmitting);
      const sched = schedulesMap[l.id];
      const schedText = formatScheduleSummary(sched);
      const subChildren = isUnion ? (subsByUnion.get(l.id) || []) : [];
      const cardClass = nested ? 'lib-card lib-sub-card' : `lib-card${!l.enabled ? ' lib-card-hidden' : ''}`;
      const id = esc(l.id);
      const name = esc(l.name);
      const editLabel = isUnion ? _t('编辑层级') : _t('编辑');
      const editAttrs = isUnion ? `data-lib-edit-union="${id}"` : `data-lib-edit='${esc(JSON.stringify(l))}'`;
      const scheduleButton = `<button type="button" class="btn btn-sm" data-lib-schedule="${id}">${esc(_t('定时任务'))}</button>`;
      const editButton = `<button type="button" class="btn btn-sm" ${editAttrs}>${esc(editLabel)}</button>`;
      const hideAttrs = `data-lib-toggle-hide="${id}" data-lib-name="${name}"`;
      const deleteAttrs = `data-lib-del="${id}"`;
      return `
      <div class="${cardClass}" style="${!l.enabled && nested ? 'opacity:0.72;' : ''}">
        <div class="lib-card-row">
          <div class="lib-card-info">
            <div class="lib-card-title-row">
              <label class="lib-select-label"><input type="checkbox" data-lib-select="${id}" aria-label="${esc(_t('选择书库 {name}', { name: l.name }))}" ${l.enabled ? '' : 'disabled'}></label>
              ${nested ? `<span class="badge badge-accent">#${layerRank + 1}</span>` : ''}
              <strong style="font-size:${nested ? '14.5px' : '15.5px'};overflow-wrap:anywhere">${esc(l.name)}</strong>
              <span class="badge ${isUnion ? 'badge-accent' : ''}">${esc(providerLabel(l.providerType, l.webdavAccountName || l.gdriveAccountName || l.remoteAccountName || ''))}</span>
              ${l.cryptEnabled ? `<span class="badge badge-accent" title="${esc(_t('Rclone / OpenList Crypt 透明只读解密'))}">🔒 Crypt</span>` : ''}
              ${l.coverPolicy === 'local_first' ? `<span class="badge">${esc(_t('本地封面优先'))}</span>` : (l.coverPolicy === 'metadata_first' ? `<span class="badge">${esc(_t('元数据封面优先'))}</span>` : '')}
              ${renderWatchBadgeHTML(l)}
              ${oneshotBadges(l)}
              ${isSub && !nested ? `<span class="badge">${esc(_t('子库 · 归属：{parent} (#{rank})', { parent: l.unionParentName, rank: Number(l.unionPriority || 0) + 1 }))}</span>` : ''}
              ${!l.enabled ? `<span class="badge badge-warn">${esc(_t('已隐藏'))}</span>` : ''}
              ${schedText ? `<span class="badge badge-success" title="${esc(_t('服务器本机时区：{tz}', { tz: serverTZ || 'Local' }))}">⏰ ${esc(schedText)}</span>` : ''}
            </div>
            <div style="font-size:12px;color:var(--text-muted);margin-top:6px;overflow-wrap:anywhere;word-break:break-word">
              ${isUnion
                ? _t('叠加层级：{layers}', { layers: (l.unionLayers || []).map((ly, idx) => `#${idx + 1} ${esc(ly.memberLibraryName)} (${esc(providerLabel(ly.providerType, ly.webdavAccountName || ly.gdriveAccountName || ly.remoteAccountName || ''))})`).join(' → ') || esc(_t('无')) })
                : _t('定位标识：{locator}', { locator: `<code>${esc(l.providerType === '115' ? `CID:${l.rootCid}` : l.remoteTargetId || l.rootPath || l.rootCid)}</code>` })}
              · ${esc(_t('{series} 系列 · {books} 册 · {bytes}', { series: Number(l.seriesCount || 0).toLocaleString(), books: Number(l.bookCount ?? l.booksCount ?? 0).toLocaleString(), bytes: fmtBytes(l.comicBytes) }))}
            </div>
            <div style="font-size:12px;color:var(--text-muted);margin-top:2px">
              ${isSub ? `<span>${esc(_t('联合子库：不对前台书架与 Komga 单独暴露，扫库完成后自动刷新所属联合库 · '))}</span>` : ''}
              ${!l.enabled ? `<span>${esc(_t('已隐藏：保留全部数据与缓存，不参与前台书架、客户端与定时任务 · '))}</span>` : ''}
              ${esc(isUnion ? _t('最近合并：{status}', { status: l.lastScanStatus || _t('从未') }) : _t('最近扫描：{status}', { status: l.lastScanStatus || _t('从未') }))} ${l.lastScanCompletedAt ? `(${fmtTime(l.lastScanCompletedAt)})` : ''}
              ${l.lastScanError ? `<span style="color:var(--danger)"> · ${esc(l.lastScanError)}</span>` : ''}
            </div>
            ${renderWatchDegradedDetailHTML(l)}
            ${renderMountAccessSummaryHTML(l)}
            ${!isSub ? `<div class="extmeta-chain-badges">
              ${chainBadgesHTML(l)}
              ${chainNeedsRematchForLib(l) ? `<span class="badge badge-warn">${esc(_t('顺延链已变更 · 需全量重匹配'))}</span><button type="button" class="btn btn-sm" data-lib-chain-dismiss="${id}">${esc(_t('忽略提醒'))}</button>` : ''}
            </div>` : ''}
          </div>
          <div style="display:flex;flex-wrap:wrap;gap:6px">
            ${isSub ? `
              <button type="button" class="btn btn-sm" data-lib-scan="${id}" ${l.enabled ? '' : 'disabled'}>${esc(_t('独立扫描'))}</button>
              ${scheduleButton}
              ${editButton}
              <button type="button" class="btn btn-sm" disabled title="${esc(_t('请先从所属联合库中移出后再删除'))}">${esc(_t('删除'))}</button>
            ` : l.enabled ? `
              <button type="button" class="btn btn-sm btn-primary" data-lib-sweep="${id}" ${batchSubmitting ? 'disabled' : ''}>${esc(_t('扫库'))}</button>
              ${renderActionMenu(_t('单独操作 ▾'), `
                ${!isUnion ? `${actionMenuItem(_t('扫描'), `data-lib-scan="${id}"`)}<div class="action-menu-divider"></div>` : ''}
                <div class="action-menu-group-label">${esc(_t('元数据刮削'))}</div>
                ${renderScrapeMenuItems((mode) => `data-lib-scrape="${id}" data-scrape-mode="${mode}"`, batchSubmitting ? 'disabled' : '')}
                ${onlineScrapeHTML(`data-lib-scrape-online="${id}" ${prevLibOnlineChecked.has(l.id) ? 'checked' : ''}`)}
              `, _t('书库 {name} 单独操作', { name: l.name }))}
              <button type="button" class="btn btn-sm" data-lib-chain-edit="${id}">${esc(_t('顺延链'))}</button>
              ${scheduleButton}
              ${renderActionMenu(_t('更多 ▾'), `
                ${!isVirtualOnly ? `<div class="action-menu-group-label">${esc(_t('批处理'))}</div>
                ${actionMenuItem(_t('提取首卷作为系列封面…'), `data-lib-cover="${id}" data-provider="${esc(l.providerType)}" title="${esc(_t('提取首卷作为系列封面（供书架与第 1 卷展示）'))}"`)}
                ${actionMenuItem(_t('提取归档卷封面'), `data-lib-batch-covers="${id}" data-lib-name="${name}" title="${esc(_t('提取归档卷封面（逐卷补提未匹配分卷）'))}"`)}
                ${actionMenuItem(_t('批量读取 ComicInfo'), `data-lib-batch-comicinfo="${id}" data-lib-name="${name}"`)}
                <div class="action-menu-divider"></div>` : ''}
                <div class="action-menu-group-label">${esc(_t('书库管理'))}</div>
                ${actionMenuItem(editLabel, editAttrs)}
                ${actionMenuItem(_t('隐藏'), `${hideAttrs} data-lib-next-enabled="false"`)}
                <div class="action-menu-divider"></div>
                ${actionMenuItem(_t('删除'), deleteAttrs, true)}
              `)}
            ` : `
              <button type="button" class="btn btn-sm" disabled title="${esc(_t('书库已隐藏，取消隐藏后可扫库'))}">${esc(_t('扫库'))}</button>
              <button type="button" class="btn btn-sm" disabled title="${esc(_t('书库已隐藏，取消隐藏后可单独操作'))}">${esc(_t('单独操作 ▾'))}</button>
              <button type="button" class="btn btn-sm" data-lib-chain-edit="${id}">${esc(_t('顺延链'))}</button>
              <button type="button" class="btn btn-sm" ${hideAttrs} data-lib-next-enabled="true">${esc(_t('取消隐藏'))}</button>
              ${editButton}
              <button type="button" class="btn btn-sm" ${deleteAttrs}>${esc(_t('删除'))}</button>
            `}
          </div>
        </div>
        ${isUnion && subChildren.length > 0 ? `
          <div class="lib-union-toggle-bar">
            <button type="button" class="lib-union-toggle-btn" data-union-toggle="${esc(l.id)}" data-sub-count="${subChildren.length}" aria-expanded="false">
              ${esc(_t('▸ 展开物理子库（{count}）', { count: subChildren.length }))}
            </button>
            <span class="badge" data-union-selected="${id}" hidden></span>
          </div>` : ''}
      </div>`;
    };

    const libCountExtra = `${subLibCount > 0 ? _t(' · 含 {count} 个联合子库', { count: subLibCount }) : ''}${hiddenLibCount > 0 ? _t(' · 已隐藏 {count}', { count: hiddenLibCount }) : ''}`;
    body.innerHTML = `
      <div class="card">
        <div class="section-head">
          <h3>${esc(_t('已配置书库（{count}{extra}）', { count: topLibs.length, extra: libCountExtra }))}</h3>
        </div>
        ${rematchLibsCount ? `<div class="extmeta-warn-banner" role="status">
          <div class="extmeta-warn-banner-body">${_t('{lead}，请通过书库卡片「单独操作 ▾ → 全量重匹配」或多选后展开「单独操作 ▾ → 全量重匹配」使新顺延链生效。', { lead: `<strong>${esc(_t('有 {count} 个书库的顺延链已变更', { count: rematchLibsCount }))}</strong>` })}</div>
          <div class="extmeta-warn-banner-actions">
            <button type="button" class="btn btn-sm" id="lib-chain-dismiss-all">${esc(_t('忽略全部提醒'))}</button>
          </div>
        </div>` : ''}
        ${topLibs.length ? `
          <div class="lib-batch-bar" role="group" aria-label="${esc(_t('批量操作已选书库'))}">
            <div class="lib-batch-row">
              <div class="series-books-batch-actions">
                <span id="lib-batch-count" role="status">${esc(_t('已选 {count} 个', { count: 0 }))}</span>
                <button type="button" class="btn btn-sm" id="lib-batch-select-all">${esc(_t('全选'))}</button>
                <button type="button" class="btn btn-sm" id="lib-batch-clear" disabled>${esc(_t('清空选择'))}</button>
                <button type="button" class="btn btn-sm btn-primary" id="lib-batch-sweep" aria-describedby="lib-batch-hint" disabled>${esc(_t('扫库 ({count})', { count: 0 }))}</button>
                ${renderActionMenu(_t('单独操作 ▾'), `
                  ${actionMenuItem(_t('批量扫描 ({count})', { count: 0 }), 'id="lib-batch-scan" aria-describedby="lib-batch-hint" disabled')}
                  ${actionMenuItem(_t('批量提取首卷封面 ({count})…', { count: 0 }), 'id="lib-batch-cover" aria-describedby="lib-batch-hint" disabled')}
                  <div class="action-menu-divider"></div>
                  <div class="action-menu-group-label">${esc(_t('元数据刮削'))}</div>
                  ${renderScrapeMenuItems((mode) => `data-lib-batch-scrape="${mode}"`, 'disabled')}
                  ${onlineScrapeHTML(`id="lib-batch-scrape-online" ${batchOnlineChecked ? 'checked' : ''}`)}
                `, _t('批量单独操作'), 'btn-sm', 'id="lib-batch-standalone-btn" disabled')}
                <button type="button" class="btn btn-sm btn-primary lib-create-trigger" id="lib-create-open-btn">${esc(_t('+ 新增书库'))}</button>
              </div>
            </div>
            <div class="field-hint" id="lib-batch-hint">${esc(_t('扫库 = 扫描书库 + 纯离线增量刮削 + 可选提取未匹配封面；单独扫描或全量重匹配请展开「单独操作 ▾」。'))}</div>
          </div>` : ''}
        ${topLibs.length === 0
          ? `<div class="empty-box lib-empty-box">
              <p style="margin:0 0 12px">${esc(_t('暂无书库。点击下方按钮添加你的第一个本地 / SMB、115 网盘、WebDAV 或联合书库。'))}</p>
              <button type="button" class="btn btn-primary" id="lib-create-open-btn">${esc(_t('+ 新增书库'))}</button>
            </div>`
          : `<div style="display:grid;gap:12px">
              ${topLibs.map((l) => {
                const isUnion = l.providerType === 'union';
                const subChildren = isUnion ? (subsByUnion.get(l.id) || []) : [];
                if (!isUnion || subChildren.length === 0) {
                  return renderLibCardHTML(l, false, 0);
                }
                return `
                <div class="lib-union-group">
                  ${renderLibCardHTML(l, false, 0)}
                  <div class="lib-sub-tree" data-union-children="${esc(l.id)}" hidden>
                    ${subChildren.map((sub, idx) => renderLibCardHTML(sub, true, idx)).join('')}
                  </div>
                </div>`;
              }).join('')}
            </div>`}
      </div>
    `;

    const openCreateLibraryModal = () => {
      let newUnionSelected = [];
      openModal({
        title: _t('新增书库'),
        maxWidth: '640px',
        bodyHTML: `
          <div class="grid-2">
            <div class="field">
              <label for="nl-provider">${esc(_t('存储源类型'))}</label>
              <select id="nl-provider">
                <option value="115">${esc(_t('115 网盘目录'))}</option>
                <option value="local">${esc(_t('服务器本地 / SMB 挂载目录'))}</option>
                <option value="webdav">${esc(_t('WebDAV 远程目录（CloudDrive2 / OpenList / NAS）'))}</option>
                <option value="gdrive">${esc(_t('Google Drive 云盘目录（读写分离）'))}</option>
                <option value="remote_ma">${esc(_t('同族 MangaAlpha 远端挂载'))}</option>
                <option value="suwayomi">${esc(_t('Suwayomi 远端挂载'))}</option>
                <option value="union">${esc(_t('联合库（多物理库按优先级分层叠加）'))}</option>
              </select>
            </div>
            <div class="field">
              <label for="nl-name">${esc(_t('书库显示名称'))}</label>
              <input type="text" id="nl-name" placeholder="${esc(_t('例如：日漫连载 / 本地珍藏 / 漫画联合库'))}">
            </div>
          </div>

          <div id="nl-115-box">
            <div class="field">
              <div class="field-label-row">
                <label for="nl-cid">${esc(_t('115 目录 CID'))}</label>
                <button type="button" class="btn btn-sm" id="nl-browse-115">${esc(_t('浏览 115 文件夹'))}</button>
              </div>
              <input type="text" id="nl-cid" placeholder="${esc(_t('输入 115 文件夹 CID 或点击上方浏览选择'))}">
            </div>
          </div>

          <div id="nl-local-box" style="display:none">
            <div class="field">
              <div class="field-label-row">
                <label for="nl-local-path">${esc(_t('服务器本地或 SMB 挂载绝对路径'))}</label>
                <button type="button" class="btn btn-sm" id="nl-browse-local">${esc(_t('浏览目录'))}</button>
              </div>
              <input type="text" id="nl-local-path" placeholder="${esc(_t('例如：/share/manga、/mnt/smb/comics 或 Z:\\Manga'))}">
            </div>
            ${typeof renderLocalWatchFieldHTML === 'function' ? renderLocalWatchFieldHTML('nl', false) : ''}
          </div>

          <div id="nl-webdav-box" style="display:none">
            <div class="grid-2">
              <div class="field">
                <label for="nl-wd-account">${esc(_t('选择 WebDAV 账号'))}</label>
                <select id="nl-wd-account">
                  ${(webdavs || []).map((w) => `<option value="${esc(w.id)}">${esc(w.name)} (${esc(w.baseUrl)})</option>`).join('') || `<option value="">${esc(_t('请先在「存储源」中添加 WebDAV 账号'))}</option>`}
                </select>
              </div>
              <div class="field">
                <div class="field-label-row">
                  <label for="nl-wd-path">${esc(_t('WebDAV 子目录路径'))}</label>
                  <button type="button" class="btn btn-sm" id="nl-browse-wd">${esc(_t('浏览远程目录'))}</button>
                </div>
                <input type="text" id="nl-wd-path" value="/" placeholder="/comics">
              </div>
            </div>
          </div>

          <div id="nl-gdrive-box" style="display:none">
            <div class="grid-2">
              <div class="field">
                <label for="nl-gd-account">${esc(_t('选择 Google Drive 账号'))}</label>
                <select id="nl-gd-account">
                  ${gdrivesList.map((g) => `<option value="${esc(g.id)}">${esc(g.name)}${g.email ? ` (${esc(g.email)})` : ''}</option>`).join('') || `<option value="">${esc(_t('请先在「存储源」中添加 Google Drive 账号'))}</option>`}
                </select>
              </div>
              <div class="field">
                <div class="field-label-row">
                  <label for="nl-gd-path">${esc(_t('Google Drive 根目录路径'))}</label>
                  <button type="button" class="btn btn-sm" id="nl-browse-gd">${esc(_t('浏览云盘目录'))}</button>
                </div>
                <input type="text" id="nl-gd-path" value="/" placeholder="/Comics">
                <input type="hidden" id="nl-gd-folder-id" value="">
              </div>
            </div>
          </div>
          ${typeof renderCreateLibraryRemoteMountBoxHTML === 'function' ? renderCreateLibraryRemoteMountBoxHTML(remoteAccounts) : ''}

          <div id="nl-union-box" style="display:none;margin-bottom:12px">
            <div class="field" style="margin-bottom:6px">
              <label>${esc(_t('选择要纳入的物理书库并调整层优先级（#1 优先级最高，同名文件上层覆盖下层，读取失败自动回退下层）'))}</label>
              <p style="margin:4px 0 8px;font-size:12px;color:var(--text-secondary)">
                ${esc(_t('物理库纳入联合库后自动成为子库（对前台书架与 Komga 隐藏，保留后台独立扫描）。所选物理子库的 One-Shots 模式与单篇目录名必须一致。'))}
              </p>
              ${eligibleForNewUnion.length === 0
                ? `<div class="empty-box" style="padding:12px">${esc(_t('暂无可纳入联合库的空闲物理书库，请先添加物理书库。'))}</div>`
                : `<div id="nl-union-picker" class="union-layer-list"></div>
                   <p id="nl-union-rule-warning" class="union-rule-warning" role="alert" hidden></p>`}
            </div>
          </div>

          <div id="nl-browser-drawer" style="display:none;margin-bottom:14px"></div>

          <div class="field" id="nl-cover-policy-wrap" style="margin-bottom:12px">
            <label for="nl-cover-policy">${esc(_t('封面优先级'))}</label>
            <select id="nl-cover-policy">
              <option value="">${esc(_t('跟随全局默认'))}</option>
              <option value="metadata_first">${esc(_t('元数据封面优先'))}</option>
              <option value="local_first">${esc(_t('本地封面优先'))}</option>
            </select>
            <div class="field-hint" id="nl-cover-policy-hint">${esc(_t('留空跟随系统默认封面优先级；本地优先时未提取第 1 页仍自动用外源封面兜底。'))}</div>
          </div>

          <div id="nl-oneshots-dir-wrap" class="field" style="margin-bottom:12px">
            <div class="field-label-row">
              <label for="nl-oneshots-dir">${esc(_t('单篇目录名 (oneshotsDirectory，可选)'))}</label>
              <button type="button" class="btn btn-sm" id="nl-oneshots-fill">${esc(_t('填入 _oneshots'))}</button>
            </div>
            <input type="text" id="nl-oneshots-dir" placeholder="${esc(_t('留空表示不启用；例如：_oneshots'))}">
            <div class="field-hint" id="nl-oneshots-dir-hint">${esc(_t('普通连载库中位于该子目录下的漫画文件将自动独立识别为单篇 (One-shot)。'))}</div>
          </div>

          <label class="check-row" id="nl-oneshot-wrap">
            <input type="checkbox" id="nl-oneshot">
            <span>${esc(_t('单本漫画库（One-Shots 模式：每个压缩包独立成为一部作品）'))}</span>
          </label>
          <div id="nl-crypt-wrap">${renderLibraryCryptSectionHTML('nl', null)}</div>
        `,
        footHTML: `<button type="button" class="btn btn-primary" id="nl-create-btn">${esc(_t('创建书库'))}</button>`,
        onMount: () => {
          const checkNewUnionRules = () => {
            const warning = document.getElementById('nl-union-rule-warning');
            const mismatch = !unionRulesCompatible(newUnionSelected);
            if (warning) {
              warning.textContent = mismatch ? _t('所选物理子库的 One-Shots 模式与单篇目录名必须一致，请调整成员选择。') : '';
              warning.hidden = !mismatch;
            }
            return !mismatch;
          };

          const refreshNewUnionPicker = () => {
            renderUnionPicker(document.getElementById('nl-union-picker'), eligibleForNewUnion, newUnionSelected, (next) => {
              newUnionSelected = next;
              refreshNewUnionPicker();
            });
            checkNewUnionRules();
          };
          refreshNewUnionPicker();

          const localPath = document.getElementById('nl-local-path');
          const nlWatchCtl = typeof bindLocalWatchField === 'function'
            ? bindLocalWatchField({ prefix: 'nl', getPath: () => localPath.value.trim(), initialChecked: false, debounceMs: 400 })
            : null;
          if (localPath && nlWatchCtl) {
            localPath.oninput = () => nlWatchCtl.trigger(false);
            localPath.onchange = () => nlWatchCtl.trigger(true);
          }
          const provSel = document.getElementById('nl-provider');
          const nlCryptCtl = bindLibraryCryptSection('nl', null, (enabled) => {
            if (nlWatchCtl && typeof nlWatchCtl.setCryptBlocked === 'function') nlWatchCtl.setCryptBlocked(enabled);
          });
          provSel.onchange = () => {
            const v = provSel.value;
            document.getElementById('nl-115-box').style.display = v === '115' ? '' : 'none';
            document.getElementById('nl-local-box').style.display = v === 'local' ? '' : 'none';
            document.getElementById('nl-webdav-box').style.display = v === 'webdav' ? '' : 'none';
            document.getElementById('nl-gdrive-box').style.display = v === 'gdrive' ? '' : 'none';
            document.getElementById('nl-union-box').style.display = v === 'union' ? '' : 'none';
            document.getElementById('nl-oneshot-wrap').style.display = v === 'union' ? 'none' : '';
            const cryptWrap = document.getElementById('nl-crypt-wrap');
            if (cryptWrap) cryptWrap.style.display = v === 'union' ? 'none' : '';
            const oneshotsDirWrap = document.getElementById('nl-oneshots-dir-wrap');
            if (oneshotsDirWrap) oneshotsDirWrap.style.display = v === 'union' ? 'none' : '';
            const nlCoverHint = document.getElementById('nl-cover-policy-hint');
            if (nlCoverHint) {
              nlCoverHint.textContent = v === 'union'
                ? _t('联合库按自身策略生效，不穿透子库设置。')
                : _t('留空跟随系统默认封面优先级；本地优先时未提取第 1 页仍自动用外源封面兜底。');
            }
            const drawer = document.getElementById('nl-browser-drawer');
            if (drawer) {
              drawer._browseSeq = (Number(drawer._browseSeq) || 0) + 1;
              drawer.style.display = 'none';
              drawer.innerHTML = '';
            }
            if (nlWatchCtl) {
              if (v === 'local') nlWatchCtl.trigger(true);
              else nlWatchCtl.cancel();
            }
            if (typeof syncCreateLibraryRemoteMountUI === 'function') syncCreateLibraryRemoteMountUI(v, remoteAccounts, nlWatchCtl);
          };

          const nlOneshotsFill = document.getElementById('nl-oneshots-fill');
          const nlOneshotsInput = document.getElementById('nl-oneshots-dir');
          const nlOneshotsHint = document.getElementById('nl-oneshots-dir-hint');
          const nlOneshotCb = document.getElementById('nl-oneshot');
          if (nlOneshotsFill && nlOneshotsInput) {
            nlOneshotsFill.onclick = () => {
              nlOneshotsInput.value = '_oneshots';
            };
          }
          if (nlOneshotCb && nlOneshotsHint) {
            nlOneshotCb.onchange = () => {
              nlOneshotsHint.textContent = nlOneshotCb.checked
                ? _t('已勾选全库单篇（One-Shots）模式：全库所有压缩包已作为单篇处理，此处可留空。')
                : _t('普通连载库中位于该子目录下的漫画文件将自动独立识别为单篇 (One-shot)。');
            };
          }

          document.getElementById('nl-browse-115').onclick = () => browse115Drawer('0', [{ cid: '0', name: _t('115 根目录') }]);
          const browseLocal = document.getElementById('nl-browse-local');
          if (navigator.userAgent.includes('FK115Android/')) {
            localPath.readOnly = true;
            localPath.placeholder = _t('使用 Android 系统选择器授予目录读取权限');
            const picker = document.createElement('a');
            picker.className = browseLocal.className;
            picker.style.cssText = browseLocal.style.cssText;
            picker.href = '/__android/pick-folder';
            picker.textContent = _t('选择手机目录');
            browseLocal.replaceWith(picker);
          } else {
            browseLocal.onclick = () => browseLocalDrawer(localPath.value.trim() || '/');
          }
          document.getElementById('nl-browse-wd').onclick = () => {
            const acc = document.getElementById('nl-wd-account').value;
            if (!acc) { toast(_t('请先选择 WebDAV 账号'), 'error'); return; }
            browseWebDAVDrawer(acc, document.getElementById('nl-wd-path').value.trim() || '/');
          };
          const browseGDriveBtn = document.getElementById('nl-browse-gd');
          if (browseGDriveBtn) {
            browseGDriveBtn.onclick = () => {
              const acc = document.getElementById('nl-gd-account').value;
              if (!acc) { toast(_t('请先选择 Google Drive 账号'), 'error'); return; }
              browseGDriveDrawer(acc, 'root', [{ id: 'root', name: _t('Google Drive 根目录') }]);
            };
          }
          const nlGdPathInput = document.getElementById('nl-gd-path');
          if (nlGdPathInput) {
            nlGdPathInput.oninput = () => {
              const fid = document.getElementById('nl-gd-folder-id');
              if (fid) fid.value = '';
            };
          }

          const createBtn = document.getElementById('nl-create-btn');
          createBtn.onclick = async (ev) => {
            const btn = (ev && ev.currentTarget) || createBtn;
            if (btn.disabled) return;
            const providerType = provSel.value;
            const name = document.getElementById('nl-name').value.trim();
            const oneShot = document.getElementById('nl-oneshot').checked;
            if (!name) { toast(_t('请输入书库名称'), 'error'); return; }
            if (providerType === 'union') {
              if (newUnionSelected.length === 0) { toast(_t('请至少选择一个物理书库加入联合库'), 'error'); return; }
              if (!checkNewUnionRules()) return;
            }
            const origText = btn.textContent;
            btn.disabled = true;
            btn.textContent = providerType === 'union' ? _t('创建并合并中…') : _t('创建中…');
            let closed = false;
            try {
              if (providerType === 'local' && nlWatchCtl && typeof nlWatchCtl.flush === 'function') {
                await nlWatchCtl.flush();
                if (btn.isConnected === false) return;
              }
              const payload = { name, providerType, oneShot, enabled: true };
              const rawNlCoverPolicy = String(document.getElementById('nl-cover-policy')?.value || '').trim();
              if (rawNlCoverPolicy === 'metadata_first' || rawNlCoverPolicy === 'local_first') {
                payload.coverPolicy = rawNlCoverPolicy;
              }
              const isRM = providerType === 'remote_ma' || providerType === 'suwayomi';
              if (providerType !== 'union' && !isRM) {
                payload.oneshotsDirectory = (document.getElementById('nl-oneshots-dir')?.value || '').trim();
              }
              if (providerType === '115') payload.rootCid = document.getElementById('nl-cid').value.trim();
              else if (providerType === 'local') {
                payload.rootPath = document.getElementById('nl-local-path').value.trim();
                if (nlWatchCtl) payload.watchEnabled = nlWatchCtl.read();
              } else if (providerType === 'webdav') {
                payload.webdavAccountId = document.getElementById('nl-wd-account').value;
                payload.rootPath = document.getElementById('nl-wd-path').value.trim() || '/';
              } else if (providerType === 'gdrive') {
                payload.gdriveAccountId = document.getElementById('nl-gd-account').value;
                payload.rootPath = document.getElementById('nl-gd-path').value.trim() || '/';
                const gdFolderId = (document.getElementById('nl-gd-folder-id')?.value || '').trim();
                if (gdFolderId) payload.rootFolderId = gdFolderId;
              } else if (isRM) {
                if (typeof applyCreateLibraryRemoteMountPayload === 'function' && !applyCreateLibraryRemoteMountPayload(providerType, payload)) return;
              } else if (providerType === 'union') {
                Object.assign(payload, oneshotRule(firstUnionPhysical(newUnionSelected)));
                payload.memberLibraryIds = newUnionSelected;
              }
              if (providerType !== 'union' && !isRM) {
                const cryptCfg = nlCryptCtl.read();
                if (cryptCfg) payload.crypt = cryptCfg;
              }
              const res = await api('/admin/api/libraries', { method: 'POST', body: payload });
              state.libraries = [];
              if (payload.coverPolicy && typeof bumpCoverVersion === 'function') bumpCoverVersion();
              if (providerType === 'union' && res && res.stats) {
                toast(_t('联合库已创建并完成合并（{series} 部 / {books} 册）', { series: res.stats.seriesCount, books: res.stats.booksCount }));
              } else {
                toast(_t('书库已创建'));
              }
              closed = true;
              closeModal();
              void refreshLibraries();
            } catch (err) {
              toast((err && err.message) || _t('创建书库失败'), 'error');
            } finally {
              if (!closed && btn.isConnected !== false) {
                btn.disabled = false;
                btn.textContent = origText;
              }
            }
          };
        },
      });
    };

    const openCreateBtn = document.getElementById('lib-create-open-btn');
    if (openCreateBtn) openCreateBtn.onclick = openCreateLibraryModal;

    body.querySelectorAll('button[data-union-toggle]').forEach((btn) => {
      btn.onclick = () => {
        const unionID = btn.getAttribute('data-union-toggle');
        const subCount = btn.getAttribute('data-sub-count') || '0';
        const tree = body.querySelector(`[data-union-children="${CSS.escape(unionID)}"]`);
        if (!tree) return;
        const expanded = tree.hasAttribute('hidden');
        if (expanded) {
          tree.removeAttribute('hidden');
        } else {
          tree.setAttribute('hidden', '');
        }
        btn.setAttribute('aria-expanded', expanded ? 'true' : 'false');
        btn.textContent = expanded ? _t('▾ 收起物理子库（{count}）', { count: subCount }) : _t('▸ 展开物理子库（{count}）', { count: subCount });
      };
    });

    body.querySelectorAll('button[data-lib-schedule]').forEach((btn) => {
      btn.onclick = () => ctl.openScheduleModal(btn.getAttribute('data-lib-schedule'));
    });

    body.querySelectorAll('button[data-lib-edit-union]').forEach((btn) => {
      btn.onclick = () => ctl.openEditUnionModal(btn.getAttribute('data-lib-edit-union'));
    });

    body.querySelectorAll('button[data-lib-toggle-hide]').forEach((btn) => {
      btn.onclick = () => ctl.toggleHideLibrary(
        btn.getAttribute('data-lib-toggle-hide'),
        btn.getAttribute('data-lib-next-enabled') === 'true',
        btn,
        btn.getAttribute('data-lib-name') || '',
      );
    });

    body.querySelectorAll('button[data-lib-scan]').forEach((btn) => {
      btn.onclick = () => ctl.scanLibrary(btn.getAttribute('data-lib-scan'), btn);
    });
    const batchSweep = document.getElementById('lib-batch-sweep'), batchStandaloneBtn = document.getElementById('lib-batch-standalone-btn');
    const batchScan = document.getElementById('lib-batch-scan'), batchCover = document.getElementById('lib-batch-cover');
    const batchScrapeButtons = Array.from(body.querySelectorAll('button[data-lib-batch-scrape]'));
    const libraryScrapeButtons = Array.from(body.querySelectorAll('button[data-lib-scrape]'));
    const librarySweepButtons = Array.from(body.querySelectorAll('button[data-lib-sweep]'));
    const batchOnline = document.getElementById('lib-batch-scrape-online');
    const libOnlineByID = new Map(Array.from(body.querySelectorAll('input[data-lib-scrape-online]'))
      .map((box) => [box.getAttribute('data-lib-scrape-online'), box]));
    const batchSelectAll = document.getElementById('lib-batch-select-all');
    const batchClear = document.getElementById('lib-batch-clear');
    const batchCount = document.getElementById('lib-batch-count');
    const batchHint = document.getElementById('lib-batch-hint');
    const libraryBoxes = Array.from(body.querySelectorAll('input[data-lib-select]'));
    const memberBadges = Array.from(body.querySelectorAll('[data-union-selected]'));
    let scanning = false;
    const selectedLibraries = () => Array.from(selectedLibIds, (id) => libByID.get(id)).filter((lib) => lib.enabled);
    const selectedTopLevelIDs = () => selectedLibraries().filter((lib) => !lib.unionParentId).map((lib) => lib.id);
    const syncLibBatch = () => {
      if (!batchScan) return;
      const selected = selectedLibraries(), scrapeCount = selectedTopLevelIDs().length;
      batchCount.textContent = _t('已选 {count} 个', { count: selected.length });
      batchScan.textContent = _t('批量扫描 ({count})', { count: selected.length });
      if (batchSweep) batchSweep.textContent = _t('扫库 ({count})', { count: selected.length });
      const busy = scanning || ctl.isSweeping() || Boolean(state.extMetaBatchSubmitting), standaloneDisabled = busy || selected.length === 0;
      if (batchSweep) batchSweep.disabled = standaloneDisabled;
      if (batchStandaloneBtn) {
        batchStandaloneBtn.disabled = standaloneDisabled;
        if (standaloneDisabled && state.activeActionMenu && state.activeActionMenu.trigger === batchStandaloneBtn) closeActionMenu();
      }
      batchScan.disabled = standaloneDisabled;
      ctl.syncBatchCoverBtn(batchCover, selected, busy);
      batchScrapeButtons.forEach((btn) => { btn.disabled = busy || scrapeCount === 0; });
      libraryScrapeButtons.forEach((btn) => { btn.disabled = busy; });
      librarySweepButtons.forEach((btn) => { btn.disabled = busy; });
      if (batchOnline) batchOnline.disabled = busy || scrapeCount === 0;
      batchSelectAll.disabled = busy || selected.length === enabledLibs.length;
      batchClear.disabled = busy || selected.length === 0;
      libraryBoxes.forEach((box) => {
        const id = box.getAttribute('data-lib-select');
        box.checked = selectedLibIds.has(id);
        box.disabled = busy || !libByID.get(id).enabled;
      });
      if (!selected.length) batchHint.textContent = _t('扫库 = 扫描书库 + 纯离线增量刮削 + 可选提取未匹配封面；单独扫描或全量重匹配请展开「单独操作 ▾」。');
      else if (!scrapeCount) batchHint.textContent = _t('已选联合子库：点击「扫库」将扫描子库并自动刷新所属联合库；如需刮削请选择联合库或独立物理库。');
      else batchHint.textContent = selected.some((lib) => lib.unionParentId)
        ? _t('扫库将依次处理已选顶层书库与联合子库；刮削仅提交已选的顶层书库，物理子库可单独扫描。')
        : _t('扫库 = 扫描书库 + 纯离线增量刮削 + 可选提取未匹配封面；单独扫描或全量重匹配请展开「单独操作 ▾」。');

      memberBadges.forEach((badge) => {
        const children = subsByUnion.get(badge.getAttribute('data-union-selected'));
        const count = children.filter((lib) => selectedLibIds.has(lib.id)).length;
        badge.hidden = count === 0;
        badge.textContent = count ? _t('已选 {count} 个子库', { count }) : '';
      });
    };
    librarySweepButtons.forEach((btn) => {
      btn.onclick = () => {
        const lib = libByID.get(btn.getAttribute('data-lib-sweep'));
        if (!lib || !lib.enabled || lib.unionParentId) return;
        return ctl.triggerSweepForLibraries([lib]);
      };
    });
    ctl.bindBatchCoverBtn(batchCover, selectedLibraries);
    if (batchSweep) batchSweep.onclick = () => { if (!batchSweep.disabled) return ctl.triggerSweepForLibraries(selectedLibraries()); };
    libraryBoxes.forEach((box) => {
      box.onchange = () => {
        if (box.disabled) return;
        const id = box.getAttribute('data-lib-select');
        if (box.checked) selectedLibIds.add(id);
        else selectedLibIds.delete(id);
        syncLibBatch();
      };
    });
    if (batchSelectAll) batchSelectAll.onclick = () => {
      if (batchSelectAll.disabled) return;
      enabledLibs.forEach((lib) => selectedLibIds.add(lib.id));
      syncLibBatch();
    };
    if (batchClear) batchClear.onclick = () => {
      if (batchClear.disabled) return;
      selectedLibIds.clear();
      syncLibBatch();
    };
    if (batchScan) batchScan.onclick = async () => {
      const userId = state.auth?.userId;
      if (batchScan.disabled || !userId) return;
      const libraries = selectedLibraries();
      const headers = { 'X-FK115-User-Id': userId };
      const active = () => batchScan.isConnected && state.auth?.userId === userId;
      scanning = true;
      syncLibBatch();
      try {
        const physicalIDs = libraries.filter(scannable).map((lib) => lib.id);
        const batch = physicalIDs.length
          ? await api('/admin/api/scans', { method: 'POST', headers, body: { libraryIds: physicalIDs } })
          : {};
        const { started = 0, alreadyQueued = 0 } = batch;
        let failed = batch.failed ?? 0;
        let refreshed = 0;
        for (const lib of libraries.filter((item) => !scannable(item))) {
          if (!active()) return;
          try {
            await refreshUnion(lib.id, headers);
            refreshed += 1;
          } catch (_) {
            failed += 1;
          }
        }
        if (!active()) return;
        if (started || alreadyQueued) {
          const unions = refreshed ? _t('，已刷新 {count} 个联合库合并视图', { count: refreshed }) : '';
          toast(_t('已提交 {started} 个书库扫描，已在队列或运行 {queued} 个{unions}，失败 {failed} 个', { started, queued: alreadyQueued, unions, failed }), failed ? 'error' : 'ok');
          navigate('/admin?tab=jobs&section=scans');
        } else if (refreshed) {
          toast(failed ? _t('已刷新 {refreshed} 个联合库合并视图，失败 {failed} 个', { refreshed, failed }) : _t('已刷新 {refreshed} 个联合库合并视图', { refreshed }), failed ? 'error' : 'ok');
          await refreshLibraries();
        } else {
          toast(_t('批量扫描失败 {failed} 个', { failed }), 'error');
        }
      } catch (err) {
        if (active() && err.code !== 'USER_CONTEXT_MISMATCH') toast(err.message, 'error');
      } finally {
        scanning = false;
        syncLibBatch();
      }
    };

    batchScrapeButtons.forEach((btn) => {
      btn.onclick = () => ctl.triggerLibScrape(btn, selectedTopLevelIDs(), btn.getAttribute('data-lib-batch-scrape'), Boolean(batchOnline?.checked));
    });
    libraryScrapeButtons.forEach((btn) => {
      const id = btn.getAttribute('data-lib-scrape');
      btn.onclick = () => {
        const onlineBox = libOnlineByID.get(id) || (typeof btn.closest === 'function' ? btn.closest('.action-menu-panel')?.querySelector('[data-lib-scrape-online]') : null);
        return ctl.triggerLibScrape(btn, [id], btn.getAttribute('data-scrape-mode'), Boolean(hasOnlineCapable && onlineBox?.checked), id);
      };
    });
    body.querySelectorAll('button[data-lib-chain-edit]').forEach((btn) => {
      const id = btn.getAttribute('data-lib-chain-edit');
      btn.onclick = () => ctl.openChainModal(id);
    });
    const dismissChainReminder = async (btn, libraryId, okMsg) => {
      if (!btn || btn.disabled) return;
      btn.disabled = true;
      try {
        const payload = libraryId ? { libraryId } : {};
        await api('/admin/api/metadata/chain-reminder/dismiss', { method: 'POST', body: payload });
        toast(okMsg);
        void refreshLibraries();
      } catch (err) {
        btn.disabled = false;
        toast(err.message || _t('忽略顺延链提醒失败'), 'error');
      }
    };
    const dismissAllBtn = body.querySelector('#lib-chain-dismiss-all') || document.getElementById('lib-chain-dismiss-all');
    if (dismissAllBtn) {
      dismissAllBtn.onclick = () => dismissChainReminder(dismissAllBtn, '', _t('已忽略全部顺延链变更提醒'));
    }
    body.querySelectorAll('button[data-lib-chain-dismiss]').forEach((btn) => {
      const id = btn.getAttribute('data-lib-chain-dismiss');
      btn.onclick = () => dismissChainReminder(btn, id, _t('已忽略该书库的顺延链变更提醒'));
    });
    body.syncLibraryBatch = syncLibBatch;
    syncLibBatch();
    body.querySelectorAll('button[data-lib-cover]').forEach((btn) => {
      btn.onclick = () => ctl.openCoverModal(btn.dataset.libCover, btn.dataset.provider);
    });
    body.querySelectorAll('button[data-lib-batch-covers]').forEach((btn) => {
      btn.onclick = () => {
        const lid = btn.getAttribute('data-lib-batch-covers');
        return openBatchMaintModal({
          operation: 'batch_book_covers',
          targetType: 'library',
          targetId: lid,
          targetName: btn.getAttribute('data-lib-name') || _t('书库'),
          library: libByID.get(lid) || null,
          libByID,
          onStarted: () => navigate('/admin?tab=jobs&section=covers'),
        });
      };
    });
    body.querySelectorAll('button[data-lib-batch-comicinfo]').forEach((btn) => {
      btn.onclick = () => openBatchMaintModal({
        operation: 'batch_comicinfo',
        targetType: 'library',
        targetId: btn.getAttribute('data-lib-batch-comicinfo'),
        targetName: btn.getAttribute('data-lib-name') || _t('书库'),
        onStarted: () => navigate('/admin?tab=jobs&section=maint'),
      });
    });
    body.querySelectorAll('button[data-lib-edit]').forEach((btn) => {
      btn.onclick = () => ctl.openEditLibraryModal(JSON.parse(btn.getAttribute('data-lib-edit')));
    });
    body.querySelectorAll('button[data-lib-del]').forEach((btn) => {
      btn.onclick = async () => {
        if (btn.disabled) return;
        const libId = btn.getAttribute('data-lib-del');
        const libObj = libByID.get(libId);
        const isUnion = Boolean(libObj && libObj.providerType === 'union');
        const execDelete = async (retainUserRecords) => {
          if (!btn.isConnected || btn.disabled) return;
          const origText = btn.textContent;
          btn.disabled = true;
          btn.textContent = _t('删除中…');
          try {
            const qs = (!isUnion && retainUserRecords === false) ? '?retain_user_records=0' : '';
            await api(`/admin/api/libraries/${encodeURIComponent(libId)}${qs}`, { method: 'DELETE' });
            state.libraries = [];
            toast(_t('书库已删除'));
            void refreshLibraries();
          } catch (err) {
            btn.disabled = false;
            btn.textContent = origText;
            toast(err.message, 'error');
          }
        };
        if (isUnion || typeof openModal !== 'function') {
          const confirmed = await confirmModal(_t('确认删除该书库及其索引记录？（不会删除网盘或磁盘上的原始文件；若删除联合库，其物理子库会自动恢复独立显示）'), {
            title: _t('删除书库'),
            confirmText: _t('确认删除'),
          });
          if (!confirmed) return;
          await execDelete(true);
          return;
        }
        const libName = (libObj && libObj.name) || libId;
        openModal({
          title: _t('删除书库'),
          maxWidth: '500px',
          bodyHTML: `
            <p style="margin:0 0 12px;line-height:1.6">${_t('确认删除书库「{name}」及其索引记录？（不会删除网盘或磁盘上的原始文件）', { name: `<strong>${esc(libName)}</strong>` })}</p>
            <label class="check-row" style="margin-top:8px">
              <input type="checkbox" id="lib-del-retain-records" checked>
              <span>${esc(_t('保留该书库内的阅读记录与人工修改过的元数据（以便后续恢复）'))}</span>
            </label>
          `,
          footHTML: `
            <button type="button" class="btn" id="lib-del-cancel">${esc(_t('取消'))}</button>
            <button type="button" class="btn btn-primary" id="lib-del-confirm">${esc(_t('确认删除'))}</button>
          `,
          onMount: () => {
            const cancelBtn = document.getElementById('lib-del-cancel');
            const confirmBtn = document.getElementById('lib-del-confirm');
            if (cancelBtn) cancelBtn.onclick = closeModal;
            if (confirmBtn) {
              confirmBtn.onclick = () => {
                const retainEl = document.getElementById('lib-del-retain-records');
                const retain = retainEl ? Boolean(retainEl.checked) : true;
                closeModal();
                void execDelete(retain);
              };
            }
          },
        });
      };
    });
  }

  // <shard-exports>
  Object.assign(MA.admin, { renderAdmin, runAdminSubRender, paintAdminUpdateBanner });
  // </shard-exports>
})(window.__MA_INTERNAL__);
