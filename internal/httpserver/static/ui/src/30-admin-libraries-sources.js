  // --- Admin Console (/admin) ---

  async function renderAdmin() {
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
    document.title = '管理后台 · MangaAlpha';

    const tabs = [
      ['overview', '概览与连接'],
      ['sources', '存储源'],
      ['libraries', '书库管理'],
      ['bangumi', '元数据刮削'],
      ['jobs', '后台任务'],
      ['settings', '缓存与设置'],
      ['users', '用户管理'],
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
    const renderSeq = typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0);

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
      const curSeq = typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0);
      if (curSeq !== renderSeq || !body.isConnected || state.adminTab !== tab) return;
      const msg = (err && err.message) ? String(err.message) : '管理后台加载失败，请稍后重试。';
      toast(msg, 'error');
      body.innerHTML = `
        <div class="card">
          <h3>页面加载失败</h3>
          <p style="color:var(--text-secondary);font-size:13px;margin:8px 0 14px">${esc(msg)}</p>
          <div style="display:flex;gap:8px;flex-wrap:wrap">
            <button type="button" class="btn btn-primary" id="admin-tab-retry-btn">重新加载</button>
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
    if (!body || body.isConnected === false || typeof fn !== 'function') return;
    const renderSeq = typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0);
    const uid = typeof currentUserId === 'function' ? currentUserId() : (state?.auth?.userId || '');
    try {
      await fn();
    } catch (err) {
      if (err && (err.name === 'AbortError' || err.recovered)) return;
      const curSeq = typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0);
      const curUID = typeof currentUserId === 'function' ? currentUserId() : (state?.auth?.userId || '');
      if (curSeq !== renderSeq || body.isConnected === false || curUID !== uid || (tab && state.adminTab !== tab)) return;
      const msg = (err && err.message) ? String(err.message) : '刷新管理后台视图失败，请稍后重试。';
      toast(msg, 'error');
    }
  }

  function paintAdminUpdateBanner(st) {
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
            <span class="badge badge-accent">升级进行中</span>
            <span>${esc(st.selfUpdateMessage || `正在升级至 ${st.selfUpdateTargetVersion || st.latestVersion || '新版本'}…`)}</span>
          </div>
          <div class="update-banner-actions">
            <button type="button" class="btn btn-sm btn-primary" id="upd-banner-detail">查看升级进度</button>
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
          <span class="badge badge-accent">新版本</span>
          <span>发现 MangaAlpha <strong>${esc(st.latestVersion)}</strong>（当前 ${esc(st.currentVersion || '-')}）</span>
          ${st.inDocker && st.dockerCommand ? `<code>${esc(st.dockerCommand)}</code>` : ''}
        </div>
        <div class="update-banner-actions">
          ${isAndroid
            ? `<a class="btn btn-sm btn-primary" href="/__android/settings">手机端下载并安装</a>`
            : (canSelfUpdate
              ? `<button type="button" class="btn btn-sm btn-primary" id="upd-banner-apply">一键下载并升级</button>
                 <button type="button" class="btn btn-sm" id="upd-banner-detail">查看详情</button>`
              : `<button type="button" class="btn btn-sm btn-primary" id="upd-banner-detail">查看更新与下载</button>`)}
          <button type="button" class="btn btn-sm" id="upd-banner-dismiss">忽略此版本</button>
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
                if (err && err.name !== 'AbortError' && !err.recovered) toast(err.message || '刷新失败', 'error');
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
          toast(`已忽略 ${st.latestVersion} 的更新提示`);
        } catch (err) { toast(err.message, 'error'); }
      };
    }
  }

  async function refreshAdminUpdateBanner() {
    const seq = typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0);
    const reqSeq = (state.adminUpdateBannerReqSeq = (state.adminUpdateBannerReqSeq || 0) + 1);
    const uid = state.auth?.userId || '';
    try {
      const st = await api('/admin/api/update/status');
      const curSeq = typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0);
      if (curSeq !== seq || reqSeq !== state.adminUpdateBannerReqSeq || (state.auth?.userId || '') !== uid) return;
      state.updateStatus = st;
      paintAdminUpdateBanner(st);
    } catch (_) {}
  }

  async function renderAdminOverview(body) {
    const seq = typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0);
    const reqSeq = (state.adminOverviewReqSeq = (state.adminOverviewReqSeq || 0) + 1);
    const uid = state.auth?.userId || '';
    const st = await api('/admin/api/status');
    const curSeq = typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0);
    if (curSeq !== seq || reqSeq !== state.adminOverviewReqSeq || body?.isConnected === false || (state.auth?.userId || '') !== uid) return;
    const perf = st.performance || {};
    const addrs = st.mihonAddresses || [];
    body.innerHTML = `
      <div class="stat-grid">
        <div class="stat-box"><div class="k">有效书库数</div><div class="v">${st.libraries}${st.hiddenLibraries > 0 ? `<span class="stat-note">已隐藏 ${st.hiddenLibraries}</span>` : ''}</div></div>
        <div class="stat-box"><div class="k">漫画系列总数</div><div class="v">${Number(st.series || 0).toLocaleString()}${(!st.showNsfw && st.nsfwSeries > 0) ? `<span class="stat-note">已隐藏 NSFW ${Number(st.nsfwSeries).toLocaleString()} 部</span>` : ''}</div></div>
        <div class="stat-box"><div class="k">漫画文件总数</div><div class="v">${Number(st.books || 0).toLocaleString()}</div></div>
        <div class="stat-box"><div class="k">漫画总容量</div><div class="v">${fmtBytes(st.comicBytes)}</div></div>
        <div class="stat-box"><div class="k">元数据已匹配</div><div class="v">${Number(st.bgmMatched || 0).toLocaleString()}</div></div>
        <div class="stat-box"><div class="k">115 / WebDAV 状态</div><div class="v" style="font-size:15px">${st.configured115 ? '115 已连接' : '115 未配'} · WebDAV ${st.webdavAccounts || 0} 个</div></div>
      </div>

      <div class="grid-2">
        <div class="card">
          <h3>客户端接入地址</h3>
          <p style="color:var(--text-secondary);font-size:13px">使用账号密码登录。支持 API Key 的客户端也可使用在 <a href="/account" data-nav style="color:var(--accent)">「账号设置」</a> 中生成的个人密钥。</p>
          <div style="display:grid;gap:8px;margin-top:10px">
            <div style="font-size:12.5px;color:var(--text-secondary)">
              <a href="https://github.com/xJogger/MangaAlpha/releases/latest" target="_blank" rel="noopener noreferrer" style="color:var(--accent)"><strong>MangaAlpha 官方 Android 客户端 ↗</strong></a>（Android 首选）
              ${isAndroidClient() ? '<span class="badge badge-success">当前正在使用</span>' : ''}
              <div>首次启动时，墨水屏选「电纸书模式（连接远程服务器）」，手机或平板选「阅读器模式（连接远程服务器）」，填入下方地址并登录。要在 Android 设备上管理本机目录、115 或 WebDAV 书库，请选「服务器 + 阅读器模式（本机内嵌服务）」。</div>
              <div>第三方 Komga 客户端共用此地址，包括 <a href="https://github.com/Mister-album/Koharia" target="_blank" rel="noopener noreferrer" style="color:var(--accent)">Koharia（Android）↗</a>、<a href="https://mihon.app/" target="_blank" rel="noopener noreferrer" style="color:var(--accent)">Mihon（Android）↗</a>（装有 Komga 扩展）与 KMReader（iOS / macOS）。</div>
            </div>
            ${(addrs.length ? addrs : [st.adminUrl || location.origin]).map((u) => `<div class="code-box">${esc(u)}</div>`).join('')}
            <div style="font-size:12.5px;color:var(--text-secondary);margin-top:4px">
              <strong><a href="https://koreader.rocks/" target="_blank" rel="noopener noreferrer" style="color:var(--accent)">KOReader ↗</a> 墨水屏</strong>（封闭式墨水屏阅读器支持安装 KOReader 的设备，推荐搭配 <a href="https://github.com/hugo1120/opdsforcomic.koplugin/releases" target="_blank" rel="noopener noreferrer" style="color:var(--accent)"><code>opdsforcomic.koplugin</code> ↗</a> 插件 · 点击直读 / 章节导航 / 零提前建索引 / 双向同步进度）
            </div>
            ${(addrs.length ? addrs : [st.adminUrl || location.origin]).map((u) => `<div class="code-box">${esc(u.replace(/\/+$/, ''))}/api/opds/v1.2</div>`).join('')}
            <div style="font-size:12.5px;color:var(--text-secondary);margin-top:4px">
              <strong>标准 Komga OPDS v1.2</strong>（兼容其他标准 OPDS 阅读客户端）
            </div>
            ${(addrs.length ? addrs : [st.adminUrl || location.origin]).map((u) => `<div class="code-box">${esc(u.replace(/\/+$/, ''))}/opds/v1.2/catalog</div>`).join('')}
          </div>
          <div style="margin-top:12px;font-size:12.5px;color:var(--text-muted)">
            版本：<code>${esc(st.version)}</code> · 数据目录：<code>${esc(st.dataDir)}</code>
          </div>
        </div>

        <div class="overview-side-col">
          <div class="card">
            <h3>全局索引与流式读取统计</h3>
            <div style="display:grid;gap:8px;font-size:13px;color:var(--text-secondary)">
              <div>已建立归档索引单册：<strong>${Number(perf.indexCount ?? perf.indexedBooksCount ?? 0).toLocaleString()}</strong></div>
              <div>累计真实 Range 读取流量：<strong>${fmtBytes(perf.downloadBytes || 0)}</strong>（${Number(perf.downloadSamples || 0).toLocaleString()} 次请求）</div>
            </div>
          </div>

          <div class="card" id="admin-overview-feedback-card">
            <h3>问题反馈与需求建议</h3>
            <p style="font-size:12.5px;color:var(--text-secondary);margin:0 0 12px;line-height:1.6">
              遇到异常推荐在后台直接一键反馈（自动附带<strong>脱敏诊断日志</strong>并支持隐私剥离后的截图上传），或前往官方反馈中心追踪进度；功能建议欢迎提交 GitHub Issue。疑似安全漏洞请走私下安全通道报告，切勿公开粘贴真实凭据或反馈码。
            </p>
            <div style="display:flex;flex-wrap:wrap;gap:8px;align-items:center">
              <a class="btn btn-sm btn-primary" href="/admin?tab=settings#diagnostics" data-nav>一键反馈 Bug（附脱敏日志与截图）</a>
              <a class="btn btn-sm" href="https://malpha.cc/feedback" target="_blank" rel="noopener noreferrer">官方反馈中心 ↗</a>
              <a class="btn btn-sm" href="https://github.com/xJogger/MangaAlpha/issues/new?template=feature_request.yml" target="_blank" rel="noopener noreferrer">提交功能需求（GitHub）↗</a>
            </div>
          </div>
        </div>
      </div>
    `;
  }

  let sourcesRenderSeq = 0;

  async function renderAdminSources(body) {
    if (!body || !body.isConnected) return;
    const reqSeq = ++sourcesRenderSeq;
    const renderRouteSeq = routeSeq;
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
    if (reqSeq !== sourcesRenderSeq || renderRouteSeq !== routeSeq || !body.isConnected || uid !== currentUserId()) return;
    body.innerHTML = `
      <div class="grid-2">
        <div class="card">
          <h3>115 开放平台令牌</h3>
          <p style="font-size:12.5px;color:var(--text-muted)">状态：RefreshToken ${acc115.hasRefreshToken ? '✅ 已保存' : '❌ 未配置'} · AccessToken ${acc115.hasAccessToken ? '✅ 已保存' : '未缓存'} · 更新于 ${fmtTime(acc115.updatedAt)}</p>
          <details class="field-hint"${acc115.hasRefreshToken ? '' : ' open'}>
            <summary>如何获取 115 Token？</summary>
            <ol>
              <li>打开 <a href="https://api.oplist.org/" target="_blank" rel="noopener noreferrer">OpenList 授权工具 ↗</a>，选择 115 网盘的 OAuth2 授权登录。</li>
              <li>勾选「使用 OpenList 提供的参数」，点击获取 Token，再在弹出的窗口登录 115 并确认授权。</li>
              <li>将 <strong>Refresh Token</strong> 和 <strong>Access Token</strong>（可选）粘贴到下方同名字段，点击「保存并验证」。请勿分享或公开截图中的 Token。</li>
            </ol>
          </details>
          <div class="field">
            <label>Refresh Token（留空则保留现有）</label>
            <input type="password" id="s115-refresh" placeholder="输入新的 115 Refresh Token">
          </div>
          <div class="field">
            <label>Access Token（可选，留空自动刷新）</label>
            <input type="password" id="s115-access" placeholder="可选 Access Token">
          </div>
          <div style="display:flex;gap:8px;flex-wrap:wrap">
            <button type="button" class="btn btn-primary" id="s115-save">保存并验证</button>
            <button type="button" class="btn" id="s115-test">测试当前连接</button>
            <button type="button" class="btn" id="s115-force-refresh">强制刷新令牌</button>
          </div>
        </div>

        <div class="card">
          <h3>本地磁盘与 SMB 挂载目录说明</h3>
          <p style="color:var(--text-secondary);font-size:13px">
            本地目录存储源无需预配账号，支持服务器本地磁盘、Linux 挂载的 SMB/CIFS 共享（如 <code>/share/manga</code>、<code>/mnt/smb</code>）以及 Windows 映射网络驱动器（如 <code>Z:\</code> 或 <code>\\nas\manga</code>）。
          </p>
          <ul style="color:var(--text-muted);font-size:12.5px;padding-left:18px;line-height:1.7">
            <li>通过内核 <code>io.ReaderAt</code> 原生按偏移量随机读取，自动跳过分块磁盘缓存，零双份空间浪费，并针对 SMB 目录遍历去除了多余元数据往返。</li>
            <li>内置<strong>空挂载点防误删保护</strong>：当已有漫画数据的本地/SMB 根目录因断连变为空目录时，自动中止扫描并保留全部历史系列、元数据与阅读进度。</li>
            <li>Docker 部署时可将宿主机目录或 SMB 挂载点通过 <code>-v /share/manga:/manga:ro</code> 只读映射进容器。</li>
          </ul>
        </div>
      </div>

      <div class="card">
        <div class="section-head">
          <h3>WebDAV 账号列表（支持 OpenList / CloudDrive2 / 群晖 / Nextcloud 等）</h3>
          <button type="button" class="btn btn-primary btn-sm" id="wd-add-btn">+ 新增 WebDAV 账号</button>
        </div>
        ${(webdavs || []).length === 0
          ? `<div class="empty-box">暂未添加 WebDAV 账号。</div>`
          : `<div class="table-wrap"><table class="data-table">
              <thead><tr><th>名称</th><th>服务器地址</th><th>用户名</th><th>限速 (req/s)</th><th>TLS</th><th>操作</th></tr></thead>
              <tbody>
                ${webdavs.map((w) => `
                  <tr>
                    <td><strong>${esc(w.name)}</strong></td>
                    <td class="cell-wrap"><code>${esc(w.baseUrl)}</code></td>
                    <td>${esc(w.username || '—')}</td>
                    <td>${w.ratePerSecond || 8}</td>
                    <td>${w.insecureTls ? '<span class="badge badge-warn">跳过证书校验</span>' : '标准验证'}</td>
                    <td><div class="table-actions">
                      <button type="button" class="btn btn-sm" data-wd-test="${esc(w.id)}">测试</button>
                      <button type="button" class="btn btn-sm" data-wd-edit='${esc(JSON.stringify(w))}'>编辑</button>
                      <button type="button" class="btn btn-sm" data-wd-del="${esc(w.id)}">删除</button>
                    </div></td>
                  </tr>`).join('')}
              </tbody>
            </table></div>`}
      </div>

      <div class="card">
        <div class="section-head">
          <h3>Google Drive 账号列表（只读 OAuth / rclone Token JSON）</h3>
          <button type="button" class="btn btn-primary btn-sm" id="gd-add-btn">+ 新增 Google Drive 账号</button>
        </div>
        ${gdrivesList.length === 0
          ? `<div class="empty-box">暂未添加 Google Drive 账号。支持自建 Google Cloud OAuth 网页授权或直接粘贴 <code>rclone authorize "drive"</code> Token JSON。</div>`
          : `<div class="table-wrap"><table class="data-table">
              <thead><tr><th>名称</th><th>接入模式</th><th>账号邮箱</th><th>授权状态</th><th>限速 (req/s)</th><th>操作</th></tr></thead>
              <tbody>
                ${gdrivesList.map((g) => `
                  <tr>
                    <td><strong>${esc(g.name)}</strong>${g.teamDriveId ? `<div style="font-size:11.5px;color:var(--text-muted)">共享云盘：<code>${esc(g.teamDriveId)}</code></div>` : ''}</td>
                    <td><span class="badge">${g.authMode === 'token_json' ? 'Token JSON' : '自建 OAuth'}</span></td>
                    <td>${esc(g.email || '—')}</td>
                    <td>${g.hasToken ? '<span class="badge badge-success">已授权</span>' : '<span class="badge badge-warn">待授权</span>'}${g.tokenExpiry ? `<div style="font-size:11.5px;color:var(--text-muted)">到期：${fmtTime(g.tokenExpiry)}</div>` : ''}</td>
                    <td>${g.ratePerSecond || 8}</td>
                    <td><div class="table-actions">
                      <button type="button" class="btn btn-sm" data-gd-test="${esc(g.id)}">测试</button>
                      <button type="button" class="btn btn-sm" data-gd-edit='${esc(JSON.stringify(g))}'>编辑</button>
                      <button type="button" class="btn btn-sm" data-gd-del="${esc(g.id)}">删除</button>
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
        if (err && err.name !== 'AbortError' && !err.recovered) toast(err.message || '刷新失败', 'error');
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
        toast('115 账号保存并验证成功');
        void refreshSources();
      } catch (err) { toast(err.message, 'error'); }
    };
    document.getElementById('s115-test').onclick = async () => {
      try { await api('/admin/api/account/test', { method: 'POST' }); toast('115 连接正常'); }
      catch (err) { toast(err.message, 'error'); }
    };
    document.getElementById('s115-force-refresh').onclick = async () => {
      try { await api('/admin/api/account/refresh', { method: 'POST' }); toast('115 令牌刷新成功'); void refreshSources(); }
      catch (err) { toast(err.message, 'error'); }
    };

    document.getElementById('wd-add-btn').onclick = () => openWebDAVModal(null, () => refreshSources());
    body.querySelectorAll('button[data-wd-test]').forEach((btn) => {
      btn.onclick = async () => {
        try {
          await api('/admin/api/webdav-accounts/test', { method: 'POST', body: { id: btn.getAttribute('data-wd-test') } });
          toast('WebDAV 连接测试通过');
        } catch (err) { toast(err.message, 'error'); }
      };
    });
    body.querySelectorAll('button[data-wd-edit]').forEach((btn) => {
      btn.onclick = () => openWebDAVModal(JSON.parse(btn.getAttribute('data-wd-edit')), () => refreshSources());
    });
    body.querySelectorAll('button[data-wd-del]').forEach((btn) => {
      btn.onclick = async () => {
        if (btn.disabled) return;
        const confirmed = await confirmModal('确认删除该 WebDAV 账号？（若仍有书库使用该账号将拒绝删除）', {
          title: '删除 WebDAV 账号',
          confirmText: '确认删除',
        });
        if (!confirmed || !btn.isConnected || btn.disabled) return;
        const origText = btn.textContent;
        btn.disabled = true;
        btn.textContent = '删除中…';
        try {
          await api(`/admin/api/webdav-accounts/${encodeURIComponent(btn.getAttribute('data-wd-del'))}`, { method: 'DELETE' });
          toast('已删除 WebDAV 账号');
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
          toast(res && res.email ? `Google Drive 连接正常（${res.email}）` : 'Google Drive 连接测试通过');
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
        const confirmed = await confirmModal('确认删除该 Google Drive 账号？（若仍有书库使用该账号将拒绝删除）', {
          title: '删除 Google Drive 账号',
          confirmText: '确认删除',
        });
        if (!confirmed || !btn.isConnected || btn.disabled) return;
        const origText = btn.textContent;
        btn.disabled = true;
        btn.textContent = '删除中…';
        try {
          await api(`/admin/api/gdrive-accounts/${encodeURIComponent(btn.getAttribute('data-gd-del'))}`, { method: 'DELETE' });
          toast('已删除 Google Drive 账号');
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

  let activeGDriveOAuthMsgCleanup = null;

  function openGDriveModal(existing, onSaved) {
    if (activeGDriveOAuthMsgCleanup) activeGDriveOAuthMsgCleanup();
    const isEdit = Boolean(existing && existing.id);
    const initialMode = (existing && existing.authMode === 'token_json') ? 'token_json' : 'oauth';
    const callbackHint = `${window.location.origin}/admin/api/gdrive-accounts/oauth/callback`;
    openModal({
      title: isEdit ? `编辑 Google Drive 账号 · ${existing.name}` : '新增 Google Drive 账号',
      maxWidth: '580px',
      bodyHTML: `
        <div class="grid-2">
          <div class="field">
            <label for="gd-name">账号备注名称</label>
            <input type="text" id="gd-name" placeholder="例如：个人 Google Drive / 共享漫画盘" value="${esc(existing ? existing.name : '')}">
          </div>
          <div class="field">
            <label for="gd-mode">授权接入模式</label>
            <select id="gd-mode">
              <option value="oauth"${initialMode === 'oauth' ? ' selected' : ''}>模式 A：自建 Google Cloud OAuth 网页授权</option>
              <option value="token_json"${initialMode === 'token_json' ? ' selected' : ''}>模式 B：直接粘贴 rclone authorize Token JSON</option>
            </select>
          </div>
        </div>

        <div id="gd-oauth-guide" class="field" style="${initialMode === 'oauth' ? '' : 'display:none'}">
          <div class="field-hint">
            仅申请最小只读权限 <code>drive.readonly</code>。请在 Google Cloud Console OAuth 客户端的「已获授权的重定向 URI」添加：
            <br><code>${esc(callbackHint)}</code>
          </div>
        </div>

        <div class="grid-2">
          <div class="field">
            <label for="gd-client-id">Client ID${initialMode === 'token_json' ? '（可选，填后支持自动续期）' : ''}</label>
            <input type="text" id="gd-client-id" placeholder="xxx.apps.googleusercontent.com" value="${esc(existing ? (existing.clientId || '') : '')}">
          </div>
          <div class="field">
            <label for="gd-client-secret">Client Secret${isEdit && existing.hasClientSecret ? '（已保存，留空保持不变）' : ''}</label>
            <input type="password" id="gd-client-secret" placeholder="${isEdit && existing.hasClientSecret ? '留空不修改' : 'Google OAuth Client Secret'}">
          </div>
        </div>

        <div id="gd-token-box" class="field" style="${initialMode === 'token_json' ? '' : 'display:none'}">
          <label for="gd-token-json">rclone Token JSON${isEdit && existing.hasToken ? '（已保存，留空保持不变）' : ''}</label>
          <textarea id="gd-token-json" rows="4" placeholder='直接粘贴 rclone authorize "drive" 输出的 {"access_token":...,"refresh_token":...,"expiry":...}'></textarea>
          <div class="field-hint">凭据仅落库于 SQLite 单一 TokenStore，API 响应与诊断日志绝不回显明文 Token。</div>
        </div>

        <div class="grid-2">
          <div class="field">
            <label for="gd-team-drive">共享云盘 ID (Shared Drive / Team Drive，可选)</label>
            <input type="text" id="gd-team-drive" placeholder="留空表示“我的云端硬盘”" value="${esc(existing ? (existing.teamDriveId || '') : '')}">
          </div>
          <div class="field">
            <label for="gd-rate">双通道限速上限 (req/s，默认 8)</label>
            <input type="number" step="0.5" min="0.5" max="100" id="gd-rate" value="${existing && existing.ratePerSecond ? existing.ratePerSecond : 8}">
            <div class="field-hint">前台翻页读取自动优先插队，后台扫库/封面自动让位。</div>
          </div>
        </div>
      `,
      footHTML: `
        <button type="button" class="btn" id="gd-modal-oauth" style="${initialMode === 'oauth' ? '' : 'display:none'}">打开 Google 网页授权</button>
        <button type="button" class="btn" id="gd-modal-test">测试连接</button>
        <button type="button" class="btn btn-primary" id="gd-modal-save">保存</button>
      `,
      onMount: (modalBody) => {
        const modeSel = document.getElementById('gd-mode');
        const oauthGuide = document.getElementById('gd-oauth-guide');
        const tokenBox = document.getElementById('gd-token-box');
        const oauthBtn = document.getElementById('gd-modal-oauth');
        const clientIdLabel = (modalBody && typeof modalBody.querySelector === 'function'
          && modalBody.querySelector('label[for="gd-client-id"]'))
          || (typeof document.querySelector === 'function' ? document.querySelector('label[for="gd-client-id"]') : null);
        const syncMode = () => {
          const isOAuth = modeSel.value === 'oauth';
          if (oauthGuide) oauthGuide.style.display = isOAuth ? '' : 'none';
          if (tokenBox) tokenBox.style.display = isOAuth ? 'none' : '';
          if (oauthBtn) oauthBtn.style.display = isOAuth ? '' : 'none';
          if (clientIdLabel) clientIdLabel.textContent = isOAuth ? 'Client ID' : 'Client ID（可选，填后支持自动续期）';
        };
        modeSel.onchange = syncMode;

        const readPayload = () => ({
          name: document.getElementById('gd-name').value.trim(),
          authMode: modeSel.value,
          clientId: document.getElementById('gd-client-id').value.trim(),
          clientSecret: document.getElementById('gd-client-secret').value.trim(),
          tokenJson: document.getElementById('gd-token-json').value.trim(),
          teamDriveId: document.getElementById('gd-team-drive').value.trim(),
          ratePerSecond: parseFloat(document.getElementById('gd-rate').value) || 8,
        });

        const onOAuthMessage = (ev) => {
          if (!modalBody || modalBody.isConnected === false) {
            if (activeGDriveOAuthMsgCleanup) activeGDriveOAuthMsgCleanup();
            return;
          }
          if (ev.origin !== window.location.origin) return;
          const data = ev.data;
          if (!data || data.type !== 'mangaalpha-gdrive-oauth') return;
          if (activeGDriveOAuthMsgCleanup) activeGDriveOAuthMsgCleanup();
          if (data.ok) {
            toast(data.message || 'Google Drive 授权成功');
            closeModal();
            if (onSaved) onSaved();
          } else {
            toast(data.message || 'Google Drive 授权失败', 'error');
          }
        };
        window.addEventListener('message', onOAuthMessage);
        activeGDriveOAuthMsgCleanup = () => {
          window.removeEventListener('message', onOAuthMessage);
          activeGDriveOAuthMsgCleanup = null;
        };

        if (oauthBtn) {
          oauthBtn.onclick = async () => {
            const p = readPayload();
            try {
              const res = await api('/admin/api/gdrive-accounts/oauth/start', {
                method: 'POST',
                body: {
                  accountId: isEdit ? existing.id : '',
                  name: p.name || 'Google Drive',
                  clientId: p.clientId,
                  clientSecret: p.clientSecret,
                  teamDriveId: p.teamDriveId,
                  ratePerSecond: p.ratePerSecond,
                },
              });
              if (res && res.authorizeUrl) {
                window.open(res.authorizeUrl, 'mangaalpha-gdrive-oauth', 'width=560,height=680');
              }
            } catch (err) { toast(err.message, 'error'); }
          };
        }

        document.getElementById('gd-modal-test').onclick = async () => {
          try {
            const p = readPayload();
            const body = {
              id: isEdit ? existing.id : '',
              clientId: p.clientId,
              clientSecret: p.clientSecret,
              tokenJson: p.tokenJson,
              teamDriveId: p.teamDriveId,
              ratePerSecond: p.ratePerSecond,
            };
            const res = await api('/admin/api/gdrive-accounts/test', { method: 'POST', body });
            toast(res && res.email ? `Google Drive 连接正常（${res.email}）` : 'Google Drive 连接测试通过');
          } catch (err) { toast(err.message, 'error'); }
        };

        document.getElementById('gd-modal-save').onclick = async () => {
          const payload = readPayload();
          try {
            if (isEdit) {
              await api(`/admin/api/gdrive-accounts/${encodeURIComponent(existing.id)}`, { method: 'PUT', body: payload });
            } else {
              await api('/admin/api/gdrive-accounts', { method: 'POST', body: payload });
            }
            if (activeGDriveOAuthMsgCleanup) activeGDriveOAuthMsgCleanup();
            toast('Google Drive 账号已保存');
            closeModal();
            if (onSaved) onSaved();
          } catch (err) { toast(err.message, 'error'); }
        };
      },
    });
  }

  function renderLibraryCryptSectionHTML(prefix, existingLib = null) {
    const enabled = Boolean(existingLib && existingLib.cryptEnabled);
    const hasPw = Boolean(existingLib && existingLib.hasCryptPassword);
    const hasPw2 = Boolean(existingLib && existingLib.hasCryptPassword2);
    const fnEnc = (existingLib && existingLib.cryptFilenameEncryption) || 'standard';
    const dirEnc = existingLib && existingLib.cryptEnabled ? Boolean(existingLib.cryptDirectoryNameEncryption) : true;
    const fnEncoding = (existingLib && existingLib.cryptFilenameEncoding) || 'base32';
    const suffix = (existingLib && existingLib.cryptEncryptedSuffix) || '.bin';
    return `
      <details id="${prefix}-crypt-details" style="margin-top:12px;border:1px solid var(--border);border-radius:var(--radius-sm,8px);padding:8px 10px">
        <summary style="cursor:pointer;font-weight:600;font-size:13px">
          透明解密（Rclone / OpenList Crypt，可选）${enabled ? ' <span class="badge badge-accent">已启用</span>' : ''}
        </summary>
        <div style="margin-top:10px">
          <div class="field">
            <label class="check-row">
              <input type="checkbox" id="${prefix}-crypt-enabled"${enabled ? ' checked' : ''}>
              <span>启用 Rclone / OpenList Crypt 透明只读解密（磁盘缓存仅存密文块，零明文落盘）</span>
            </label>
          </div>
          <div id="${prefix}-crypt-fields" style="${enabled ? '' : 'display:none'}">
            <div class="grid-2">
              <div class="field">
                <label for="${prefix}-crypt-pw">主密码 (password)${hasPw ? '（已保存，留空不变）' : ''}</label>
                <input type="password" id="${prefix}-crypt-pw" placeholder="${hasPw ? '留空保持已存密码' : '输入明文、rclone obscure 或 ___Obfuscated___ 串'}">
              </div>
              <div class="field">
                <label for="${prefix}-crypt-pw2">盐密码 (password2，可选)${hasPw2 ? '（已保存，留空不变）' : ''}</label>
                <input type="password" id="${prefix}-crypt-pw2" placeholder="${hasPw2 ? '留空保持已存盐值' : '可选，与 rclone crypt 配置一致'}">
                ${hasPw2 ? `<label class="check-row" style="margin-top:4px"><input type="checkbox" id="${prefix}-crypt-clear-pw2"><span>清空盐密码</span></label>` : ''}
              </div>
            </div>
            <div class="field">
              <label class="check-row">
                <input type="checkbox" id="${prefix}-crypt-obscured">
                <span>上方输入的是已混淆密码（<code>rclone obscure</code> 密文；OpenList 导出的 <code>___Obfuscated___</code> 前缀会自动识别）</span>
              </label>
            </div>
            <div class="grid-2">
              <div class="field">
                <label for="${prefix}-crypt-fn-enc">文件名加密模式 (filename_encryption)</label>
                <select id="${prefix}-crypt-fn-enc">
                  <option value="standard"${fnEnc === 'standard' ? ' selected' : ''}>standard（标准加密，默认）</option>
                  <option value="obfuscate"${fnEnc === 'obfuscate' ? ' selected' : ''}>obfuscate（简单混淆）</option>
                  <option value="off"${fnEnc === 'off' ? ' selected' : ''}>off（仅加密内容，不加密文件名）</option>
                </select>
              </div>
              <div class="field">
                <label for="${prefix}-crypt-fn-encoding">文件名编码 (filename_encoding)</label>
                <select id="${prefix}-crypt-fn-encoding">
                  <option value="base32"${fnEncoding === 'base32' ? ' selected' : ''}>base32（原版 Rclone 默认）</option>
                  <option value="base64"${fnEncoding === 'base64' ? ' selected' : ''}>base64（OpenList Crypt 默认）</option>
                  <option value="base32768"${fnEncoding === 'base32768' ? ' selected' : ''}>base32768</option>
                </select>
                <div class="field-hint">注意：OpenList Crypt 默认使用 <code>base64</code>，原版 Rclone 默认使用 <code>base32</code>，选错将无法解密目录与文件名。</div>
              </div>
            </div>
            <div class="grid-2">
              <div class="field">
                <label class="check-row">
                  <input type="checkbox" id="${prefix}-crypt-dir-enc"${dirEnc ? ' checked' : ''}>
                  <span>加密目录名 (directory_name_encryption)</span>
                </label>
              </div>
              <div class="field" id="${prefix}-crypt-suffix-wrap" style="${fnEnc === 'off' ? '' : 'display:none'}">
                <label for="${prefix}-crypt-suffix">密文后缀 (suffix)</label>
                <input type="text" id="${prefix}-crypt-suffix" value="${esc(suffix)}" placeholder=".bin">
              </div>
            </div>
          </div>
        </div>
      </details>
    `;
  }

  function bindLibraryCryptSection(prefix, existingLib = null, onEnabledChange = null) {
    const enabledEl = document.getElementById(`${prefix}-crypt-enabled`);
    const fieldsEl = document.getElementById(`${prefix}-crypt-fields`);
    const fnEncEl = document.getElementById(`${prefix}-crypt-fn-enc`);
    const suffixWrap = document.getElementById(`${prefix}-crypt-suffix-wrap`);
    const pw2El = document.getElementById(`${prefix}-crypt-pw2`);
    const clearPw2El = document.getElementById(`${prefix}-crypt-clear-pw2`);
    if (enabledEl && fieldsEl) {
      enabledEl.onchange = () => {
        fieldsEl.style.display = enabledEl.checked ? '' : 'none';
        if (typeof onEnabledChange === 'function') onEnabledChange(Boolean(enabledEl.checked));
      };
    }
    if (fnEncEl && suffixWrap) {
      fnEncEl.onchange = () => { suffixWrap.style.display = fnEncEl.value === 'off' ? '' : 'none'; };
    }
    if (pw2El && clearPw2El) {
      pw2El.oninput = () => { if (pw2El.value) clearPw2El.checked = false; };
      clearPw2El.onchange = () => { if (clearPw2El.checked) pw2El.value = ''; };
    }
    return {
      read() {
        const isEnabled = Boolean(enabledEl && enabledEl.checked);
        const hadEnabled = Boolean(existingLib && existingLib.cryptEnabled);
        if (!isEnabled && !hadEnabled) return null;
        const pw2 = pw2El?.value || '';
        return {
          enabled: isEnabled,
          password: document.getElementById(`${prefix}-crypt-pw`)?.value || '',
          password2: pw2,
          clearPassword2: Boolean(clearPw2El && clearPw2El.checked && !pw2),
          passwordsObscured: Boolean(document.getElementById(`${prefix}-crypt-obscured`)?.checked),
          filenameEncryption: fnEncEl?.value || 'standard',
          directoryNameEncryption: Boolean(document.getElementById(`${prefix}-crypt-dir-enc`)?.checked),
          filenameEncoding: document.getElementById(`${prefix}-crypt-fn-encoding`)?.value || 'base32',
          encryptedSuffix: (document.getElementById(`${prefix}-crypt-suffix`)?.value || '.bin').trim() || '.bin',
        };
      },
    };
  }

  function openWebDAVModal(existing, onSaved) {
    const isEdit = Boolean(existing && existing.id);
    openModal({
      title: isEdit ? `编辑 WebDAV 账号 · ${existing.name}` : '新增 WebDAV 账号',
      maxWidth: '540px',
      bodyHTML: `
        <div class="field">
          <label>账号备注名称</label>
          <input type="text" id="wd-name" placeholder="例如：CloudDrive2 / OpenList / 群晖 NAS" value="${esc(existing ? existing.name : '')}">
        </div>
        <div class="field">
          <label>WebDAV 根地址 (Base URL)</label>
          <input type="url" id="wd-url" placeholder="http://127.0.0.1:19798/dav 或 https://nas.example.com:5006/dav" value="${esc(existing ? existing.baseUrl : '')}">
          <div class="field-hint">CloudDrive2 桌面/NAS 默认 <code>http://&lt;IP&gt;:19798/dav</code>；若 CloudDrive2 App 与 MangaAlpha 在同一台手机上，可用 <code>http://127.0.0.1:29798/dav</code>。OpenList 默认通常为 <code>http://&lt;IP&gt;:5244/dav</code>。</div>
        </div>
        <div class="grid-2">
          <div class="field">
            <label>用户名</label>
            <input type="text" id="wd-user" value="${esc(existing ? existing.username : '')}">
          </div>
          <div class="field">
            <label>密码${isEdit ? '（留空保持不变）' : ''}</label>
            <input type="password" id="wd-pass" placeholder="${isEdit ? '留空不修改' : '登录密码'}">
          </div>
        </div>
        <div class="field">
          <label>请求限速（每秒最大请求数，同时限制目录扫描与 Range 读取，默认 8）</label>
          <input type="number" step="0.5" min="0.5" max="100" id="wd-rate" value="${existing && existing.ratePerSecond ? existing.ratePerSecond : 8}">
          <div class="field-hint">若后端通过 CloudDrive2 / OpenList 挂载 115 等网盘，建议设为 <code>2 ~ 4</code> 以避免触发上游风控。</div>
        </div>
        <div class="field">
          <label class="check-row">
            <input type="checkbox" id="wd-insecure" ${existing && existing.insecureTls ? 'checked' : ''}>
            <span>允许局域网自签名 HTTPS 证书（跳过 TLS 校验）</span>
          </label>
        </div>
      `,
      footHTML: `
        <button type="button" class="btn" id="wd-modal-test">测试连接</button>
        <button type="button" class="btn btn-primary" id="wd-modal-save">保存</button>
      `,
      onMount: () => {
        const readConnection = () => ({
          baseUrl: document.getElementById('wd-url').value.trim(),
          username: document.getElementById('wd-user').value.trim(),
          password: document.getElementById('wd-pass').value,
          ratePerSecond: parseFloat(document.getElementById('wd-rate').value) || 8,
          insecureTls: document.getElementById('wd-insecure').checked,
        });
        document.getElementById('wd-modal-test').onclick = async () => {
          try {
            const payload = readConnection();
            if (isEdit) payload.id = existing.id;
            await api('/admin/api/webdav-accounts/test', { method: 'POST', body: payload });
            toast('WebDAV 连接验证成功！');
          } catch (err) { toast(err.message, 'error'); }
        };
        document.getElementById('wd-modal-save').onclick = async () => {
          const payload = { ...readConnection(), name: document.getElementById('wd-name').value.trim() };
          try {
            if (isEdit) {
              await api(`/admin/api/webdav-accounts/${encodeURIComponent(existing.id)}`, { method: 'PUT', body: payload });
            } else {
              await api('/admin/api/webdav-accounts', { method: 'POST', body: payload });
            }
            toast('WebDAV 账号已保存');
            closeModal();
            if (onSaved) onSaved();
          } catch (err) { toast(err.message, 'error'); }
        };
      },
    });
  }

  // --- Admin Libraries Tab ---

  async function renderAdminLibraries(body) {
    const refreshLibraries = () => (typeof runAdminSubRender === 'function'
      ? runAdminSubRender('libraries', body, () => renderAdminLibraries(body))
      : renderAdminLibraries(body).catch((err) => {
        if (err && err.name !== 'AbortError' && !err.recovered) toast(err.message || '刷新失败', 'error');
      }));
    const seq = typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0);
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
    const curSeq = typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0);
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
      ['incremental', '增量匹配（推荐）', ''],
      ['retry_unmatched', '重试未命中', ''],
      ['force', '全量重匹配', '顺延链变更时使用，大库耗时较长'],
    ];
    const onlineScrapeHTML = (attrs) => hasOnlineCapable
      ? `<div class="action-menu-divider"></div><label class="action-menu-check check-row"><input type="checkbox" ${attrs}><span>允许低速在线补全</span></label>` : '';
    const renderScrapeMenuItems = (attrFn, disabledAttr) => scrapeModes.map(([mode, label, hint]) => (
      `<button type="button" class="action-menu-item" ${attrFn(mode)} ${disabledAttr}><span>${esc(label)}</span>${hint ? ` <span class="action-menu-item-hint">${esc(hint)}</span>` : ''}</button>`
    )).join('');
    const chainBadgesHTML = (lib) => {
      const chain = extNormalizeChain(libraryChains[lib.id]?.length ? libraryChains[lib.id] : extOverview?.defaultChain);
      if (!chain.length) return '<span class="badge badge-bgm">顺延链：默认（内置 Bangumi）</span>';
      return chain.map((id, index) => {
        const source = sourcesByID.get(id);
        return `<span class="badge ${source?.enabled === false ? '' : 'badge-accent'}">#${index + 1} ${esc(source?.name || id)}</span>
          ${source?.enabled === false ? '<span class="badge badge-warn">已停用</span>' : ''}`;
      }).join('<span class="extmeta-chain-arrow">→</span>');
    };

    if (activeActionMenu && body.contains(activeActionMenu.trigger)) closeActionMenu();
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
        return `<span class="badge badge-danger"${errTitle}>实时监控异常</span>`;
      }
      if (ws && ws.initializing) {
        const initCount = Number(ws.watchCount || 0);
        const initTitle = initCount > 0 ? `已注册 ${initCount} 个监听目录，仍在递归初始化中` : '正在后台递归注册监听目录';
        return `<span class="badge badge-accent" title="${esc(initTitle)}">监控初始化中…</span>`;
      }
      const watchCount = ws ? Number(ws.watchCount || 0) : 0;
      if (watchCount > 0) {
        const watchLimit = Number(ws.watchLimit || 0);
        const title = watchLimit > 0
          ? `监听中 · ${watchCount} 个目录 / 上限 ${watchLimit}`
          : `监听中 · ${watchCount} 个目录`;
        return `<span class="badge badge-success" title="${esc(title)}">实时监控</span>`;
      }
      return '<span class="badge badge-success">实时监控</span>';
    };

    const renderWatchDegradedDetailHTML = (lib) => {
      if (!lib || lib.providerType !== 'local' || !lib.watchEnabled) return '';
      const ws = (lib.watchStatus && typeof lib.watchStatus === 'object') ? lib.watchStatus : null;
      if (!ws || !ws.degraded) return '';
      const reason = ws.lastError || '实时监控实例已停止，请检查挂载状态或系统限制。';
      return `<div style="font-size:12px;color:var(--danger);margin-top:2px;overflow-wrap:anywhere;word-break:break-word">实时监控异常：${esc(reason)}</div>`;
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
      const editLabel = isUnion ? '编辑层级' : '编辑';
      const editAttrs = isUnion ? `data-lib-edit-union="${id}"` : `data-lib-edit='${esc(JSON.stringify(l))}'`;
      const scheduleButton = `<button type="button" class="btn btn-sm" data-lib-schedule="${id}">定时任务</button>`;
      const editButton = `<button type="button" class="btn btn-sm" ${editAttrs}>${editLabel}</button>`;
      const hideAttrs = `data-lib-toggle-hide="${id}" data-lib-name="${name}"`;
      const deleteAttrs = `data-lib-del="${id}"`;
      return `
      <div class="${cardClass}" style="${!l.enabled && nested ? 'opacity:0.72;' : ''}">
        <div class="lib-card-row">
          <div class="lib-card-info">
            <div class="lib-card-title-row">
              <label class="lib-select-label"><input type="checkbox" data-lib-select="${id}" aria-label="选择书库 ${name}" ${l.enabled ? '' : 'disabled'}></label>
              ${nested ? `<span class="badge badge-accent">#${layerRank + 1}</span>` : ''}
              <strong style="font-size:${nested ? '14.5px' : '15.5px'};overflow-wrap:anywhere">${esc(l.name)}</strong>
              <span class="badge ${isUnion ? 'badge-accent' : ''}">${esc(providerLabel(l.providerType, l.webdavAccountName || l.gdriveAccountName || l.remoteAccountName || ''))}</span>
              ${l.cryptEnabled ? '<span class="badge badge-accent" title="Rclone / OpenList Crypt 透明只读解密">🔒 Crypt</span>' : ''}
              ${l.coverPolicy === 'local_first' ? '<span class="badge">本地封面优先</span>' : (l.coverPolicy === 'metadata_first' ? '<span class="badge">元数据封面优先</span>' : '')}
              ${renderWatchBadgeHTML(l)}
              ${oneshotBadges(l)}
              ${isSub && !nested ? `<span class="badge">子库 · 归属：${esc(l.unionParentName)} (#${Number(l.unionPriority || 0) + 1})</span>` : ''}
              ${!l.enabled ? `<span class="badge badge-warn">已隐藏</span>` : ''}
              ${schedText ? `<span class="badge badge-success" title="服务器本机时区：${esc(serverTZ || 'Local')}">⏰ ${esc(schedText)}</span>` : ''}
            </div>
            <div style="font-size:12px;color:var(--text-muted);margin-top:6px;overflow-wrap:anywhere;word-break:break-word">
              ${isUnion
                ? `叠加层级：${(l.unionLayers || []).map((ly, idx) => `#${idx + 1} ${esc(ly.memberLibraryName)} (${esc(providerLabel(ly.providerType, ly.webdavAccountName || ly.gdriveAccountName || ly.remoteAccountName || ''))})`).join(' → ') || '无'}`
                : `定位标识：<code>${esc(l.providerType === '115' ? `CID:${l.rootCid}` : l.remoteTargetId || l.rootPath || l.rootCid)}</code>`}
              · ${Number(l.seriesCount || 0).toLocaleString()} 系列 · ${Number(l.bookCount ?? l.booksCount ?? 0).toLocaleString()} 册 · ${fmtBytes(l.comicBytes)}
            </div>
            <div style="font-size:12px;color:var(--text-muted);margin-top:2px">
              ${isSub ? `<span>联合子库：不对前台书架与 Komga 单独暴露，扫库完成后自动刷新所属联合库 · </span>` : ''}
              ${!l.enabled ? `<span>已隐藏：保留全部数据与缓存，不参与前台书架、客户端与定时任务 · </span>` : ''}
              ${isUnion ? '最近合并' : '最近扫描'}：${esc(l.lastScanStatus || '从未')} ${l.lastScanCompletedAt ? `(${fmtTime(l.lastScanCompletedAt)})` : ''}
              ${l.lastScanError ? `<span style="color:var(--danger)"> · ${esc(l.lastScanError)}</span>` : ''}
            </div>
            ${renderWatchDegradedDetailHTML(l)}
            ${!isSub ? `<div class="extmeta-chain-badges">
              ${chainBadgesHTML(l)}
              ${chainNeedsRematchForLib(l) ? `<span class="badge badge-warn">顺延链已变更 · 需全量重匹配</span><button type="button" class="btn btn-sm" data-lib-chain-dismiss="${id}">忽略提醒</button>` : ''}
            </div>` : ''}
          </div>
          <div style="display:flex;flex-wrap:wrap;gap:6px">
            ${isSub ? `
              <button type="button" class="btn btn-sm" data-lib-scan="${id}" ${l.enabled ? '' : 'disabled'}>独立扫描</button>
              ${scheduleButton}
              ${editButton}
              <button type="button" class="btn btn-sm" disabled title="请先从所属联合库中移出后再删除">删除</button>
            ` : l.enabled ? `
              <button type="button" class="btn btn-sm btn-primary" data-lib-sweep="${id}" ${batchSubmitting ? 'disabled' : ''}>扫库</button>
              ${renderActionMenu('单独操作 ▾', `
                ${!isUnion ? `${actionMenuItem('扫描', `data-lib-scan="${id}"`)}<div class="action-menu-divider"></div>` : ''}
                <div class="action-menu-group-label">元数据刮削</div>
                ${renderScrapeMenuItems((mode) => `data-lib-scrape="${id}" data-scrape-mode="${mode}"`, batchSubmitting ? 'disabled' : '')}
                ${onlineScrapeHTML(`data-lib-scrape-online="${id}" ${prevLibOnlineChecked.has(l.id) ? 'checked' : ''}`)}
              `, `书库 ${l.name} 单独操作`)}
              <button type="button" class="btn btn-sm" data-lib-chain-edit="${id}">顺延链</button>
              ${scheduleButton}
              ${renderActionMenu('更多 ▾', `
                ${!isVirtualOnly ? `<div class="action-menu-group-label">批处理</div>
                ${actionMenuItem('提取首卷作为系列封面…', `data-lib-cover="${id}" data-provider="${esc(l.providerType)}" title="提取首卷作为系列封面（供书架与第 1 卷展示）"`)}
                ${actionMenuItem('提取归档卷封面', `data-lib-batch-covers="${id}" data-lib-name="${name}" title="提取归档卷封面（逐卷补提未匹配分卷）"`)}
                ${actionMenuItem('批量读取 ComicInfo', `data-lib-batch-comicinfo="${id}" data-lib-name="${name}"`)}
                <div class="action-menu-divider"></div>` : ''}
                <div class="action-menu-group-label">书库管理</div>
                ${actionMenuItem(editLabel, editAttrs)}
                ${actionMenuItem('隐藏', `${hideAttrs} data-lib-next-enabled="false"`)}
                <div class="action-menu-divider"></div>
                ${actionMenuItem('删除', deleteAttrs, true)}
              `)}
            ` : `
              <button type="button" class="btn btn-sm" disabled title="书库已隐藏，取消隐藏后可扫库">扫库</button>
              <button type="button" class="btn btn-sm" disabled title="书库已隐藏，取消隐藏后可单独操作">单独操作 ▾</button>
              <button type="button" class="btn btn-sm" data-lib-chain-edit="${id}">顺延链</button>
              <button type="button" class="btn btn-sm" ${hideAttrs} data-lib-next-enabled="true">取消隐藏</button>
              ${editButton}
              <button type="button" class="btn btn-sm" ${deleteAttrs}>删除</button>
            `}
          </div>
        </div>
        ${isUnion && subChildren.length > 0 ? `
          <div class="lib-union-toggle-bar">
            <button type="button" class="lib-union-toggle-btn" data-union-toggle="${esc(l.id)}" data-sub-count="${subChildren.length}" aria-expanded="false">
              ▸ 展开物理子库（${subChildren.length}）
            </button>
            <span class="badge" data-union-selected="${id}" hidden></span>
          </div>` : ''}
      </div>`;
    };

    body.innerHTML = `
      <div class="card">
        <div class="section-head">
          <h3>已配置书库（${topLibs.length}${subLibCount > 0 ? ` · 含 ${subLibCount} 个联合子库` : ''}${hiddenLibCount > 0 ? ` · 已隐藏 ${hiddenLibCount}` : ''}）</h3>
        </div>
        ${rematchLibsCount ? `<div class="extmeta-warn-banner" role="status">
          <div class="extmeta-warn-banner-body"><strong>有 ${rematchLibsCount} 个书库的顺延链已变更</strong>，请通过书库卡片「单独操作 ▾ → 全量重匹配」或多选后展开「单独操作 ▾ → 全量重匹配」使新顺延链生效。</div>
          <div class="extmeta-warn-banner-actions">
            <button type="button" class="btn btn-sm" id="lib-chain-dismiss-all">忽略全部提醒</button>
          </div>
        </div>` : ''}
        ${topLibs.length ? `
          <div class="lib-batch-bar" role="group" aria-label="批量操作已选书库">
            <div class="lib-batch-row">
              <div class="series-books-batch-actions">
                <span id="lib-batch-count" role="status">已选 0 个</span>
                <button type="button" class="btn btn-sm" id="lib-batch-select-all">全选</button>
                <button type="button" class="btn btn-sm" id="lib-batch-clear" disabled>清空选择</button>
                <button type="button" class="btn btn-sm btn-primary" id="lib-batch-sweep" aria-describedby="lib-batch-hint" disabled>扫库 (0)</button>
                ${renderActionMenu('单独操作 ▾', `
                  ${actionMenuItem('批量扫描 (0)', 'id="lib-batch-scan" aria-describedby="lib-batch-hint" disabled')}
                  <div class="action-menu-divider"></div>
                  <div class="action-menu-group-label">元数据刮削</div>
                  ${renderScrapeMenuItems((mode) => `data-lib-batch-scrape="${mode}"`, 'disabled')}
                  ${onlineScrapeHTML(`id="lib-batch-scrape-online" ${batchOnlineChecked ? 'checked' : ''}`)}
                `, '批量单独操作', 'btn-sm', 'id="lib-batch-standalone-btn" disabled')}
                <button type="button" class="btn btn-sm btn-primary lib-create-trigger" id="lib-create-open-btn">+ 新增书库</button>
              </div>
            </div>
            <div class="field-hint" id="lib-batch-hint">扫库 = 扫描书库 + 纯离线增量刮削 + 可选提取未匹配封面；单独扫描或全量重匹配请展开「单独操作 ▾」。</div>
          </div>` : ''}
        ${topLibs.length === 0
          ? `<div class="empty-box lib-empty-box">
              <p style="margin:0 0 12px">暂无书库。点击下方按钮添加你的第一个本地 / SMB、115 网盘、WebDAV 或联合书库。</p>
              <button type="button" class="btn btn-primary" id="lib-create-open-btn">+ 新增书库</button>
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
        title: '新增书库',
        maxWidth: '640px',
        bodyHTML: `
          <div class="grid-2">
            <div class="field">
              <label for="nl-provider">存储源类型</label>
              <select id="nl-provider">
                <option value="115">115 网盘目录</option>
                <option value="local">服务器本地 / SMB 挂载目录</option>
                <option value="webdav">WebDAV 远程目录（CloudDrive2 / OpenList / NAS）</option>
                <option value="gdrive">Google Drive 云盘目录（读写分离）</option>
                <option value="remote_ma">同族 MangaAlpha 远端挂载</option>
                <option value="suwayomi">Suwayomi 远端挂载</option>
                <option value="union">联合库（多物理库按优先级分层叠加）</option>
              </select>
            </div>
            <div class="field">
              <label for="nl-name">书库显示名称</label>
              <input type="text" id="nl-name" placeholder="例如：日漫连载 / 本地珍藏 / 漫画联合库">
            </div>
          </div>

          <div id="nl-115-box">
            <div class="field">
              <div class="field-label-row">
                <label for="nl-cid">115 目录 CID</label>
                <button type="button" class="btn btn-sm" id="nl-browse-115">浏览 115 文件夹</button>
              </div>
              <input type="text" id="nl-cid" placeholder="输入 115 文件夹 CID 或点击上方浏览选择">
            </div>
          </div>

          <div id="nl-local-box" style="display:none">
            <div class="field">
              <div class="field-label-row">
                <label for="nl-local-path">服务器本地或 SMB 挂载绝对路径</label>
                <button type="button" class="btn btn-sm" id="nl-browse-local">浏览目录</button>
              </div>
              <input type="text" id="nl-local-path" placeholder="例如：/share/manga、/mnt/smb/comics 或 Z:\\Manga">
            </div>
            ${typeof renderLocalWatchFieldHTML === 'function' ? renderLocalWatchFieldHTML('nl', false) : ''}
          </div>

          <div id="nl-webdav-box" style="display:none">
            <div class="grid-2">
              <div class="field">
                <label for="nl-wd-account">选择 WebDAV 账号</label>
                <select id="nl-wd-account">
                  ${(webdavs || []).map((w) => `<option value="${esc(w.id)}">${esc(w.name)} (${esc(w.baseUrl)})</option>`).join('') || '<option value="">请先在「存储源」中添加 WebDAV 账号</option>'}
                </select>
              </div>
              <div class="field">
                <div class="field-label-row">
                  <label for="nl-wd-path">WebDAV 子目录路径</label>
                  <button type="button" class="btn btn-sm" id="nl-browse-wd">浏览远程目录</button>
                </div>
                <input type="text" id="nl-wd-path" value="/" placeholder="/comics">
              </div>
            </div>
          </div>

          <div id="nl-gdrive-box" style="display:none">
            <div class="grid-2">
              <div class="field">
                <label for="nl-gd-account">选择 Google Drive 账号</label>
                <select id="nl-gd-account">
                  ${gdrivesList.map((g) => `<option value="${esc(g.id)}">${esc(g.name)}${g.email ? ` (${esc(g.email)})` : ''}</option>`).join('') || '<option value="">请先在「存储源」中添加 Google Drive 账号</option>'}
                </select>
              </div>
              <div class="field">
                <div class="field-label-row">
                  <label for="nl-gd-path">Google Drive 根目录路径</label>
                  <button type="button" class="btn btn-sm" id="nl-browse-gd">浏览云盘目录</button>
                </div>
                <input type="text" id="nl-gd-path" value="/" placeholder="/Comics">
                <input type="hidden" id="nl-gd-folder-id" value="">
              </div>
            </div>
          </div>
          ${typeof renderCreateLibraryRemoteMountBoxHTML === 'function' ? renderCreateLibraryRemoteMountBoxHTML(remoteAccounts) : ''}

          <div id="nl-union-box" style="display:none;margin-bottom:12px">
            <div class="field" style="margin-bottom:6px">
              <label>选择要纳入的物理书库并调整层优先级（#1 优先级最高，同名文件上层覆盖下层，读取失败自动回退下层）</label>
              <p style="margin:4px 0 8px;font-size:12px;color:var(--text-secondary)">
                物理库纳入联合库后自动成为子库（对前台书架与 Komga 隐藏，保留后台独立扫描）。所选物理子库的 One-Shots 模式与单篇目录名必须一致。
              </p>
              ${eligibleForNewUnion.length === 0
                ? `<div class="empty-box" style="padding:12px">暂无可纳入联合库的空闲物理书库，请先添加物理书库。</div>`
                : `<div id="nl-union-picker" class="union-layer-list"></div>
                   <p id="nl-union-rule-warning" class="union-rule-warning" role="alert" hidden></p>`}
            </div>
          </div>

          <div id="nl-browser-drawer" style="display:none;margin-bottom:14px"></div>

          <div class="field" id="nl-cover-policy-wrap" style="margin-bottom:12px">
            <label for="nl-cover-policy">封面优先级</label>
            <select id="nl-cover-policy">
              <option value="">跟随全局默认</option>
              <option value="metadata_first">元数据封面优先</option>
              <option value="local_first">本地封面优先</option>
            </select>
            <div class="field-hint" id="nl-cover-policy-hint">留空跟随系统默认封面优先级；本地优先时未提取第 1 页仍自动用外源封面兜底。</div>
          </div>

          <div id="nl-oneshots-dir-wrap" class="field" style="margin-bottom:12px">
            <div class="field-label-row">
              <label for="nl-oneshots-dir">单篇目录名 (oneshotsDirectory，可选)</label>
              <button type="button" class="btn btn-sm" id="nl-oneshots-fill">填入 _oneshots</button>
            </div>
            <input type="text" id="nl-oneshots-dir" placeholder="留空表示不启用；例如：_oneshots">
            <div class="field-hint" id="nl-oneshots-dir-hint">普通连载库中位于该子目录下的漫画文件将自动独立识别为单篇 (One-shot)。</div>
          </div>

          <label class="check-row" id="nl-oneshot-wrap">
            <input type="checkbox" id="nl-oneshot">
            <span>单本漫画库（One-Shots 模式：每个压缩包独立成为一部作品）</span>
          </label>
          <div id="nl-crypt-wrap">${renderLibraryCryptSectionHTML('nl', null)}</div>
        `,
        footHTML: `<button type="button" class="btn btn-primary" id="nl-create-btn">创建书库</button>`,
        onMount: () => {
          const checkNewUnionRules = () => {
            const warning = document.getElementById('nl-union-rule-warning');
            const mismatch = !unionRulesCompatible(newUnionSelected);
            if (warning) {
              warning.textContent = mismatch ? '所选子库的 One-Shots 模式与单篇目录名必须一致（远端挂载库仅可与连载库混排），请调整成员选择。' : '';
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
                ? '联合库按自身策略生效，不穿透子库设置。'
                : '留空跟随系统默认封面优先级；本地优先时未提取第 1 页仍自动用外源封面兜底。';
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
                ? '已勾选全库单篇（One-Shots）模式：全库所有压缩包已作为单篇处理，此处可留空。'
                : '普通连载库中位于该子目录下的漫画文件将自动独立识别为单篇 (One-shot)。';
            };
          }

          document.getElementById('nl-browse-115').onclick = () => browse115Drawer('0', [{ cid: '0', name: '115 根目录' }]);
          const browseLocal = document.getElementById('nl-browse-local');
          if (navigator.userAgent.includes('FK115Android/')) {
            localPath.readOnly = true;
            localPath.placeholder = '使用 Android 系统选择器授予目录读取权限';
            const picker = document.createElement('a');
            picker.className = browseLocal.className;
            picker.style.cssText = browseLocal.style.cssText;
            picker.href = '/__android/pick-folder';
            picker.textContent = '选择手机目录';
            browseLocal.replaceWith(picker);
          } else {
            browseLocal.onclick = () => browseLocalDrawer(localPath.value.trim() || '/');
          }
          document.getElementById('nl-browse-wd').onclick = () => {
            const acc = document.getElementById('nl-wd-account').value;
            if (!acc) { toast('请先选择 WebDAV 账号', 'error'); return; }
            browseWebDAVDrawer(acc, document.getElementById('nl-wd-path').value.trim() || '/');
          };
          const browseGDriveBtn = document.getElementById('nl-browse-gd');
          if (browseGDriveBtn) {
            browseGDriveBtn.onclick = () => {
              const acc = document.getElementById('nl-gd-account').value;
              if (!acc) { toast('请先选择 Google Drive 账号', 'error'); return; }
              browseGDriveDrawer(acc, 'root', [{ id: 'root', name: 'Google Drive 根目录' }]);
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
            if (!name) { toast('请输入书库名称', 'error'); return; }
            if (providerType === 'union') {
              if (newUnionSelected.length === 0) { toast('请至少选择一个物理书库加入联合库', 'error'); return; }
              if (!checkNewUnionRules()) return;
            }
            const origText = btn.textContent;
            btn.disabled = true;
            btn.textContent = providerType === 'union' ? '创建并合并中…' : '创建中…';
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
                toast(`联合库已创建并完成合并（${res.stats.seriesCount} 部 / ${res.stats.booksCount} 册）`);
              } else {
                toast('书库已创建');
              }
              closed = true;
              closeModal();
              void refreshLibraries();
            } catch (err) {
              toast((err && err.message) || '创建书库失败', 'error');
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
        btn.textContent = expanded ? `▾ 收起物理子库（${subCount}）` : `▸ 展开物理子库（${subCount}）`;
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
    const batchSweep = document.getElementById('lib-batch-sweep');
    const batchStandaloneBtn = document.getElementById('lib-batch-standalone-btn');
    const batchScan = document.getElementById('lib-batch-scan');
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
      const selected = selectedLibraries();
      const scrapeCount = selectedTopLevelIDs().length;
      batchCount.textContent = `已选 ${selected.length} 个`;
      batchScan.textContent = `批量扫描 (${selected.length})`;
      if (batchSweep) batchSweep.textContent = `扫库 (${selected.length})`;
      const busy = scanning || ctl.isSweeping() || Boolean(state.extMetaBatchSubmitting);
      const standaloneDisabled = busy || selected.length === 0;
      if (batchSweep) batchSweep.disabled = standaloneDisabled;
      if (batchStandaloneBtn) {
        batchStandaloneBtn.disabled = standaloneDisabled;
        if (standaloneDisabled && activeActionMenu && activeActionMenu.trigger === batchStandaloneBtn) closeActionMenu();
      }
      batchScan.disabled = standaloneDisabled;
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
      if (!selected.length) batchHint.textContent = '扫库 = 扫描书库 + 纯离线增量刮削 + 可选提取未匹配封面；单独扫描或全量重匹配请展开「单独操作 ▾」。';
      else if (!scrapeCount) batchHint.textContent = '已选联合子库：点击「扫库」将扫描子库并自动刷新所属联合库；如需刮削请选择联合库或独立物理库。';
      else batchHint.textContent = selected.some((lib) => lib.unionParentId)
        ? '扫库将依次处理已选顶层书库与联合子库；刮削仅提交已选的顶层书库，物理子库可单独扫描。'
        : '扫库 = 扫描书库 + 纯离线增量刮削 + 可选提取未匹配封面；单独扫描或全量重匹配请展开「单独操作 ▾」。';

      memberBadges.forEach((badge) => {
        const children = subsByUnion.get(badge.getAttribute('data-union-selected'));
        const count = children.filter((lib) => selectedLibIds.has(lib.id)).length;
        badge.hidden = count === 0;
        badge.textContent = count ? `已选 ${count} 个子库` : '';
      });
    };
    librarySweepButtons.forEach((btn) => {
      btn.onclick = () => {
        const lib = libByID.get(btn.getAttribute('data-lib-sweep'));
        if (!lib || !lib.enabled || lib.unionParentId) return;
        return ctl.triggerSweepForLibraries([lib]);
      };
    });
    if (batchSweep) {
      batchSweep.onclick = () => {
        if (batchSweep.disabled) return;
        return ctl.triggerSweepForLibraries(selectedLibraries());
      };
    }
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
          const unions = refreshed ? `，已刷新 ${refreshed} 个联合库合并视图` : '';
          toast(`已提交 ${started} 个书库扫描，已在队列或运行 ${alreadyQueued} 个${unions}，失败 ${failed} 个`, failed ? 'error' : 'ok');
          navigate('/admin?tab=jobs&section=scans');
        } else if (refreshed) {
          toast(`已刷新 ${refreshed} 个联合库合并视图${failed ? `，失败 ${failed} 个` : ''}`, failed ? 'error' : 'ok');
          await refreshLibraries();
        } else {
          toast(`批量扫描失败 ${failed} 个`, 'error');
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
        toast(err.message || '忽略顺延链提醒失败', 'error');
      }
    };
    const dismissAllBtn = body.querySelector('#lib-chain-dismiss-all') || document.getElementById('lib-chain-dismiss-all');
    if (dismissAllBtn) {
      dismissAllBtn.onclick = () => dismissChainReminder(dismissAllBtn, '', '已忽略全部顺延链变更提醒');
    }
    body.querySelectorAll('button[data-lib-chain-dismiss]').forEach((btn) => {
      const id = btn.getAttribute('data-lib-chain-dismiss');
      btn.onclick = () => dismissChainReminder(btn, id, '已忽略该书库的顺延链变更提醒');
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
          targetName: btn.getAttribute('data-lib-name') || '书库',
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
        targetName: btn.getAttribute('data-lib-name') || '书库',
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
          btn.textContent = '删除中…';
          try {
            const qs = (!isUnion && retainUserRecords === false) ? '?retain_user_records=0' : '';
            await api(`/admin/api/libraries/${encodeURIComponent(libId)}${qs}`, { method: 'DELETE' });
            state.libraries = [];
            toast('书库已删除');
            void refreshLibraries();
          } catch (err) {
            btn.disabled = false;
            btn.textContent = origText;
            toast(err.message, 'error');
          }
        };
        if (isUnion || typeof openModal !== 'function') {
          const confirmed = await confirmModal('确认删除该书库及其索引记录？（不会删除网盘或磁盘上的原始文件；若删除联合库，其物理子库会自动恢复独立显示）', {
            title: '删除书库',
            confirmText: '确认删除',
          });
          if (!confirmed) return;
          await execDelete(true);
          return;
        }
        const libName = (libObj && libObj.name) || libId;
        openModal({
          title: '删除书库',
          maxWidth: '500px',
          bodyHTML: `
            <p style="margin:0 0 12px;line-height:1.6">确认删除书库「<strong>${esc(libName)}</strong>」及其索引记录？（不会删除网盘或磁盘上的原始文件）</p>
            <label class="check-row" style="margin-top:8px">
              <input type="checkbox" id="lib-del-retain-records" checked>
              <span>保留该书库内的阅读记录与人工修改过的元数据（以便后续恢复）</span>
            </label>
          `,
          footHTML: `
            <button type="button" class="btn" id="lib-del-cancel">取消</button>
            <button type="button" class="btn btn-primary" id="lib-del-confirm">确认删除</button>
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

  // Shared library action controller kept as a sibling of renderAdminLibraries before
  // browse115Drawer so VM slice tests stay intact and bookshelf context menu reuses it
  // with navigateOnTaskStart: false. INVARIANT(§6.1)
  function createLibraryActionController({
    allLibs = [],
    schedulesMap = {},
    sweepPrefsMap = {},
    serverTZ = '',
    extOverview = {},
    navigateOnTaskStart = true,
    isActive = () => true,
    onMutated = (_info) => {},
    onBusyChange = () => {},
  } = {}) {
    const enabledLibs = allLibs.filter((l) => l.enabled);
    const eligibleForNewUnion = allLibs.filter((l) => l.providerType !== 'union' && !l.unionParentId);
    const libByID = new Map(allLibs.map((l) => [l.id, l]));
    const unionIDs = new Set(allLibs.filter((l) => l.providerType === 'union').map((l) => l.id));
    const subsByUnion = new Map();
    allLibs.forEach((l) => {
      if (!l.unionParentId || !unionIDs.has(l.unionParentId)) return;
      if (!subsByUnion.has(l.unionParentId)) subsByUnion.set(l.unionParentId, []);
      subsByUnion.get(l.unionParentId).push(l);
    });
    subsByUnion.forEach((list, parentID) => {
      const parent = libByID.get(parentID);
      const orderMap = new Map((parent && parent.unionLayers || []).map((ly, idx) => [ly.memberLibraryId, idx]));
      list.sort((a, b) => {
        const pa = orderMap.has(a.id) ? orderMap.get(a.id) : Number(a.unionPriority || 0);
        const pb = orderMap.has(b.id) ? orderMap.get(b.id) : Number(b.unionPriority || 0);
        return pa - pb || a.name.localeCompare(b.name);
      });
    });
    const topLibs = allLibs.filter((l) => !l.unionParentId || !unionIDs.has(l.unionParentId));
    const extSources = Array.isArray(extOverview?.sources) ? extOverview.sources : [];
    const libraryChains = extOverview?.libraryChains || {};
    const chainCandidates = extOverview?.chainCandidates || [
      { id: 'bangumi', name: '内置 Bangumi 源', kind: 'bangumi_archive', ready: Boolean(extOverview?.archive?.ready), enabled: true },
      ...extSources.filter((source) => source.kind === 'offline_sqlite'),
    ];
    const hasOnlineCapable = extOverview?.hasOnlineCapable
      ?? extSources.some((source) => source.enabled && source.onlineEnabled);
    const sourcesByID = new Map([...extSources, ...chainCandidates].map((source) => [source.id, source]));
    const resolveLib = (libOrID) => (typeof libOrID === 'string' ? libByID.get(libOrID) : (libOrID && libByID.get(libOrID.id)) || libOrID);
    const scannable = (lib) => Boolean(lib && lib.providerType !== 'union');
    const refreshUnion = (id, headers) => api(`/admin/api/libraries/${encodeURIComponent(id)}/union-refresh`, { method: 'POST', headers });
    const libLayerList = (lib, memberIDsOverride = null) => {
      if (!lib || lib.providerType !== 'union') return [];
      if (Array.isArray(memberIDsOverride)) {
        return memberIDsOverride.map((mid) => {
          const existing = (lib.unionLayers || []).find((ly) => ly.memberLibraryId === mid);
          if (existing) return existing;
          const m = libByID.get(mid);
          return m ? { memberLibraryId: m.id, memberLibraryName: m.name, providerType: m.providerType, webdavAccountName: m.webdavAccountName } : null;
        }).filter(Boolean);
      }
      return Array.isArray(lib.unionLayers) ? lib.unionLayers : [];
    };
    const libHasLocal = (lib, memberIDsOverride = null) => {
      if (!lib) return false;
      if (lib.providerType === 'union') return libLayerList(lib, memberIDsOverride).some((ly) => ly.providerType === 'local');
      return lib.providerType === 'local';
    };
    const isRMProvider = (p) => (typeof isRemoteMountProvider === 'function' ? isRemoteMountProvider(p) : (p === 'remote_ma' || p === 'suwayomi'));
    const libHasRemote = (lib, memberIDsOverride = null) => {
      if (!lib) return false;
      if (lib.providerType === 'union') return libLayerList(lib, memberIDsOverride).some((ly) => ly.providerType !== 'local' && !isRMProvider(ly.providerType));
      return lib.providerType !== 'local' && !isRMProvider(lib.providerType);
    };
    const defaultSweepMembers = (lib, memberIDsOverride = null) => {
      const layers = libLayerList(lib, memberIDsOverride);
      if (!layers.length) return [];
      const valid = new Set(layers.map((ly) => ly.memberLibraryId));
      const saved = sweepPrefsMap[lib.id];
      if (saved && saved.remembered) {
        return (Array.isArray(saved.scanMemberLibraryIds) ? saved.scanMemberLibraryIds : []).filter((id) => valid.has(id));
      }
      const sched = schedulesMap[lib.id];
      if (sched && Array.isArray(sched.scanMemberLibraryIds) && sched.scanMemberLibraryIds.length > 0) {
        return sched.scanMemberLibraryIds.filter((id) => valid.has(id));
      }
      return layers.filter((ly) => ly.providerType === 'local').map((ly) => ly.memberLibraryId);
    };
    const buildSweepCoverFieldsHTML = (prefix, { hasLocal, hasRemote, extractLocal = false, extractRemote = false, remoteLimit = 5 }) => {
      const isUnlim = Number(remoteLimit) === -1;
      const numLimit = Number(remoteLimit) > 0 ? Number(remoteLimit) : 5;
      return `
        ${hasLocal ? `<div class="field"><label class="check-row"><input type="checkbox" id="${prefix}-local" ${extractLocal ? 'checked' : ''}><span>本地库未匹配提取封面（全量处理，零网盘风控）</span></label></div>` : ''}
        ${hasRemote ? `<div class="field">
          <label class="check-row"><input type="checkbox" id="${prefix}-remote" ${extractRemote ? 'checked' : ''}><span>网络库未匹配提取封面</span></label>
          <div id="${prefix}-remote-limit-wrap" style="margin:6px 0 0 24px;display:${extractRemote ? 'flex' : 'none'};align-items:center;gap:10px;flex-wrap:wrap">
            <label for="${prefix}-remote-limit" style="font-size:12.5px;color:var(--text-secondary);margin:0">单次上限</label>
            <input type="number" id="${prefix}-remote-limit" min="1" max="10000" value="${numLimit}" style="max-width:120px" ${isUnlim ? 'disabled' : ''}>
            <label class="check-row" style="margin:0"><input type="checkbox" id="${prefix}-remote-unlimited" ${isUnlim ? 'checked' : ''}><span>不限数量（大库远程拆包可能触发网盘风控）</span></label>
          </div>
        </div>` : ''}`;
    };
    const bindSweepCoverFields = (prefix) => {
      const localCb = document.getElementById(`${prefix}-local`);
      const remoteCb = document.getElementById(`${prefix}-remote`);
      const limitWrap = document.getElementById(`${prefix}-remote-limit-wrap`);
      const limitInput = document.getElementById(`${prefix}-remote-limit`);
      const unlimCb = document.getElementById(`${prefix}-remote-unlimited`);
      const sync = () => {
        if (limitWrap && remoteCb) limitWrap.style.display = remoteCb.checked ? 'flex' : 'none';
        if (limitInput && unlimCb) limitInput.disabled = unlimCb.checked;
      };
      if (remoteCb) remoteCb.onchange = sync;
      if (unlimCb) unlimCb.onchange = sync;
      sync();
      return {
        validate: () => {
          if (!remoteCb || !remoteCb.checked || (unlimCb && unlimCb.checked)) return true;
          const n = Number(limitInput && limitInput.value);
          if (!Number.isInteger(n) || n < 1 || n > 10000) {
            if (limitInput && typeof limitInput.reportValidity === 'function') limitInput.reportValidity();
            toast('网络库提取封面上限需为 1 ~ 10000 的整数', 'error');
            return false;
          }
          return true;
        },
        read: () => {
          const extractLocalCover = Boolean(localCb && localCb.checked);
          const extractRemoteCover = Boolean(remoteCb && remoteCb.checked);
          const unlim = Boolean(unlimCb && unlimCb.checked);
          const rawNum = Number(limitInput && limitInput.value);
          const remoteCoverLimit = unlim ? -1 : (Number.isInteger(rawNum) && rawNum >= 1 && rawNum <= 10000 ? rawNum : 5);
          return { extractLocalCover, extractRemoteCover, remoteCoverLimit };
        },
      };
    };
    const oneshotRule = (lib) => ({
      oneShot: Boolean(lib.oneShot),
      oneshotsDirectory: (lib.oneshotsDirectory || '').replace(/^\p{White_Space}+|\p{White_Space}+$/gu, ''),
    });
    const sameOneshotRule = (a, b) => {
      if (a.oneShot !== b.oneShot) return false;
      if (a.oneShot) return true;
      const literal = b.oneshotsDirectory.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
      return new RegExp(`^${literal}$`, 'iu').test(a.oneshotsDirectory);
    };
    const unionRulesCompatible = (ids) => {
      const libs = ids.map((id) => libByID.get(id)).filter(Boolean);
      const phys = libs.filter((l) => !isRMProvider(l.providerType));
      if (libs.length > phys.length && phys.some((l) => Boolean(l.oneShot))) return false;
      return !phys.map((l) => oneshotRule(l)).some((r, _, arr) => !sameOneshotRule(r, arr[0]));
    };
    const firstUnionPhysical = (ids) => ids.map((id) => libByID.get(id)).find((l) => l && !isRMProvider(l.providerType)) || libByID.get(ids[0]);
    const sameOneshotFields = (a, b) => a.oneShot === b.oneShot && a.oneshotsDirectory === b.oneshotsDirectory;
    const oneshotBadges = (lib, showStandard = false) => {
      const { oneShot, oneshotsDirectory } = oneshotRule(lib);
      return `${oneShot ? '<span class="badge badge-accent">全库单篇</span>' : ''}
        ${oneshotsDirectory ? `<span class="badge badge-accent">单篇目录：${esc(oneshotsDirectory)}</span>` : ''}
        ${showStandard && !oneShot && !oneshotsDirectory ? '<span class="badge">标准连载</span>' : ''}`;
    };
    const oneshotFields = (prefix, lib) => {
      const disabled = lib.unionParentId ? 'disabled' : '';
      return `
        <div class="field"><label class="check-row">
          <input type="checkbox" id="${prefix}-oneshot" ${lib.oneShot ? 'checked' : ''} ${disabled}>
          <span>One-Shots 单本漫画库模式</span>
        </label></div>
        <div class="field">
          <div class="field-label-row">
            <label for="${prefix}-oneshots-dir">单篇目录名 (oneshotsDirectory，可选)</label>
            <button type="button" class="btn btn-sm" id="${prefix}-oneshots-fill" ${disabled}>填入 _oneshots</button>
          </div>
          <input type="text" id="${prefix}-oneshots-dir" value="${esc(lib.oneshotsDirectory || '')}" placeholder="留空表示不启用；例如：_oneshots" ${disabled}>
          <div class="field-hint" id="${prefix}-oneshots-dir-hint"></div>
        </div>`;
    };
    const bindOneshotFields = (prefix, lib, save, defaultLabel) => {
      const checkbox = document.getElementById(`${prefix}-oneshot`);
      const directory = document.getElementById(`${prefix}-oneshots-dir`);
      const hint = document.getElementById(`${prefix}-oneshots-dir-hint`);
      const original = oneshotRule(lib);
      const getRule = () => oneshotRule({ oneShot: checkbox.checked, oneshotsDirectory: directory.value });
      const sync = () => {
        if (!save.disabled) save.textContent = sameOneshotFields(original, getRule()) ? defaultLabel : '保存并重新分组…';
        const ruleHint = checkbox.checked
          ? '全库所有压缩包已作为单篇处理，单篇目录名可留空。'
          : '该子目录下的漫画文件将独立识别为单篇。';
        hint.textContent = lib.unionParentId
          ? '由所属联合库统一管理，请在联合库编辑中修改'
          : `${ruleHint}修改后将自动在本地重新分组（无需重扫存储源）。`;
      };
      document.getElementById(`${prefix}-oneshots-fill`).onclick = () => {
        if (directory.disabled) return;
        directory.value = '_oneshots';
        sync();
      };
      checkbox.onchange = directory.oninput = sync;
      sync();
      return getRule;
    };
    const reportLibraryUpdate = (res, label, defaultMessage) => {
      if (res?.regroupNeedsRescan) {
        toast(`${label}已更新，历史数据需要手动扫描一次以完成重新分组`);
      } else if (res?.regrouped) {
        const moved = Number(res.regroupMovedBooks || 0);
        toast(`${label}已更新并在本地完成重新分组${moved > 0 ? `（移动 ${moved} 册）` : ''}，无需重扫存储源`);
      } else {
        toast(defaultMessage);
      }
    };
    const renderUnionPicker = (containerEl, candidates, selectedIDs, onChange) => {
      if (!containerEl) return;
      const byID = new Map(candidates.map((c) => [c.id, c]));
      const ordered = [
        ...selectedIDs.filter((id) => byID.has(id)).map((id) => ({ lib: byID.get(id), checked: true })),
        ...candidates.filter((c) => !selectedIDs.includes(c.id)).map((c) => ({ lib: c, checked: false })),
      ];
      const activeIdx = (id) => selectedIDs.indexOf(id);
      containerEl.innerHTML = ordered.map(({ lib, checked }) => {
        const idx = activeIdx(lib.id);
        return `
          <div class="union-layer-item">
            <label class="check-row" style="margin:0;flex:1;min-width:0">
              <input type="checkbox" data-upick-id="${esc(lib.id)}" ${checked ? 'checked' : ''}>
              <span>${checked ? `<strong>#${idx + 1}</strong> ` : ''}${esc(lib.name)}</span>
              <span class="badge">${esc(providerLabel(lib.providerType, lib.webdavAccountName))}</span>
              ${oneshotBadges(lib, true)}
            </label>
            ${checked ? `
              <div style="display:flex;gap:4px">
                <button type="button" class="btn btn-sm" data-upick-move="${esc(lib.id)}" data-dir="-1" ${idx === 0 ? 'disabled' : ''}>↑</button>
                <button type="button" class="btn btn-sm" data-upick-move="${esc(lib.id)}" data-dir="1" ${idx === selectedIDs.length - 1 ? 'disabled' : ''}>↓</button>
              </div>` : ''}
          </div>`;
      }).join('');
      containerEl.querySelectorAll('input[data-upick-id]').forEach((cb) => {
        cb.onchange = () => {
          const id = cb.getAttribute('data-upick-id');
          let next = selectedIDs.slice();
          if (cb.checked) {
            if (!next.includes(id)) next.push(id);
          } else {
            next = next.filter((x) => x !== id);
          }
          onChange(next);
        };
      });
      containerEl.querySelectorAll('button[data-upick-move]').forEach((btn) => {
        btn.onclick = () => {
          const id = btn.getAttribute('data-upick-move');
          const dir = Number(btn.getAttribute('data-dir'));
          const idx = selectedIDs.indexOf(id);
          const swap = idx + dir;
          if (idx < 0 || swap < 0 || swap >= selectedIDs.length) return;
          const next = selectedIDs.slice();
          [next[idx], next[swap]] = [next[swap], next[idx]];
          onChange(next);
        };
      });
    };

    let sweeping = false;
    const submitSweep = async (payload, okPrefix) => {
      const userId = state.auth?.userId;
      if (!userId || sweeping) return false;
      const headers = { 'X-FK115-User-Id': userId };
      const active = () => isActive() && state.auth?.userId === userId;
      sweeping = true;
      onBusyChange();
      try {
        const res = await api('/admin/api/libraries/sweep', { method: 'POST', headers, body: payload });
        if (res && res.prefs && typeof res.prefs === 'object') {
          Object.assign(sweepPrefsMap, res.prefs);
        }
        if (!active()) return false;
        const started = Number((res && res.started) || 0);
        const queued = Number((res && res.alreadyQueued) || 0);
        const failed = Number((res && res.failed) || 0);
        if (started > 0 || queued > 0) {
          const parts = [];
          if (started > 0) parts.push(`${okPrefix || '已启动'} ${started} 个书库扫库`);
          if (queued > 0) parts.push(`${queued} 个已在队列或运行中`);
          if (failed > 0) parts.push(`失败 ${failed} 个`);
          toast(parts.join('，'), failed > 0 ? 'error' : 'ok');
          if (navigateOnTaskStart) navigate('/admin?tab=jobs&section=pipelines');
          else onMutated({ kind: 'sweep', res });
          return true;
        }
        toast(`扫库启动失败${failed > 0 ? `（${failed} 个）` : ''}`, 'error');
        return false;
      } catch (err) {
        if (active() && err.code !== 'USER_CONTEXT_MISMATCH') toast(err.message, 'error');
        return false;
      } finally {
        sweeping = false;
        onBusyChange();
      }
    };
    const openSweepModal = (targetLibs) => {
      const topTargets = targetLibs.filter((l) => !l.unionParentId);
      const subTargets = targetLibs.filter((l) => Boolean(l.unionParentId));
      const isSingle = targetLibs.length === 1 && topTargets.length === 1;
      const singleLib = isSingle ? topTargets[0] : null;
      const singleSaved = singleLib ? sweepPrefsMap[singleLib.id] : null;
      const unionTargets = topTargets.filter((l) => l.providerType === 'union');
      const anyLocal = topTargets.some((l) => libHasLocal(l));
      const anyRemote = topTargets.some((l) => libHasRemote(l));
      openModal({
        title: isSingle ? `扫库选项 · ${singleLib.name}` : `批量扫库选项（已选 ${targetLibs.length} 个书库）`,
        maxWidth: unionTargets.length > 0 ? '580px' : '520px',
        bodyHTML: `
          <p style="margin:0 0 12px;font-size:12.5px;color:var(--text-secondary);line-height:1.6">
            依次执行：扫描书库 → 纯离线增量刮削 → 按下方勾选补提取未匹配封面。
            ${subTargets.length > 0 ? `<br>其中 ${subTargets.length} 个联合子库将直接扫描并自动刷新所属联合库。` : ''}
          </p>
          ${unionTargets.map((uLib) => {
            const defMembers = defaultSweepMembers(uLib);
            return `
              <div class="field" data-sweep-union-box="${esc(uLib.id)}">
                <label>${unionTargets.length > 1 ? `联合库「${esc(uLib.name)}」需扫描的物理子库` : '本次扫库需要扫描的物理子库（未勾选时将直接刷新联合库）'}</label>
                <div class="union-layer-list">
                  ${(uLib.unionLayers || []).map((ly, idx) => `
                    <label class="union-layer-item" style="cursor:pointer;justify-content:flex-start">
                      <input type="checkbox" class="sweep-member-cb" data-sweep-union-id="${esc(uLib.id)}" value="${esc(ly.memberLibraryId)}" ${defMembers.includes(ly.memberLibraryId) ? 'checked' : ''}>
                      <span><strong>#${idx + 1}</strong> ${esc(ly.memberLibraryName)}</span>
                      <span class="badge">${esc(providerLabel(ly.providerType, ly.webdavAccountName))}</span>
                    </label>`).join('')}
                </div>
              </div>`;
          }).join('')}
          ${buildSweepCoverFieldsHTML('sweep', {
            hasLocal: anyLocal,
            hasRemote: anyRemote,
            extractLocal: Boolean(singleSaved && singleSaved.extractLocalCover),
            extractRemote: Boolean(singleSaved && singleSaved.extractRemoteCover),
            remoteLimit: singleSaved && Number(singleSaved.remoteCoverLimit) ? Number(singleSaved.remoteCoverLimit) : 5,
          })}
          <div id="sweep-watch-slot"></div>
          <div class="field" style="margin-bottom:0">
            <label class="check-row">
              <input type="checkbox" id="sweep-remember">
              <span>记住选择（下次点「扫库」直接按此配置执行，可在书库「${isSingle && singleLib.providerType === 'union' ? '编辑层级' : '编辑'}」中随时修改）</span>
            </label>
          </div>
        `,
        footHTML: `<button type="button" class="btn btn-primary" id="sweep-start-btn">开始扫库</button>`,
        onMount: (modalBody) => {
          const coverCtl = bindSweepCoverFields('sweep');
          const watchSlot = (modalBody && modalBody.querySelector && modalBody.querySelector('#sweep-watch-slot')) || document.getElementById('sweep-watch-slot');
          const sweepWatchState = typeof mountSweepWatchProbe === 'function'
            ? mountSweepWatchProbe({ slot: watchSlot, targetLibs, libByID })
            : null;
          const startBtn = document.getElementById('sweep-start-btn');
          const remCb = document.getElementById('sweep-remember');
          if (!startBtn) return;
          startBtn.onclick = async () => {
            if (startBtn.disabled || sweeping) return;
            if (!coverCtl.validate()) return;
            const cov = coverCtl.read();
            const overrides = {};
            topTargets.forEach((lib) => {
              const members = lib.providerType === 'union'
                ? Array.from(modalBody.querySelectorAll('.sweep-member-cb'))
                  .filter((cb) => cb.getAttribute('data-sweep-union-id') === lib.id && cb.checked)
                  .map((cb) => cb.value)
                : [];
              overrides[lib.id] = {
                scanMemberLibraryIds: members,
                extractLocalCover: libHasLocal(lib) && cov.extractLocalCover,
                extractRemoteCover: libHasRemote(lib) && cov.extractRemoteCover,
                remoteCoverLimit: cov.remoteCoverLimit,
              };
            });
            startBtn.disabled = true;
            let watchUpdatedCount = 0;
            if (sweepWatchState && typeof applySweepWatchChanges === 'function') {
              try {
                const watchRes = await applySweepWatchChanges(sweepWatchState, watchSlot, libByID);
                watchUpdatedCount = Number((watchRes && watchRes.updatedCount) || 0);
              } catch (err) {
                const partialUpdated = Number((err && err.updatedCount) || 0);
                if (partialUpdated > 0) onMutated({ kind: 'watch-partial' });
                toast((err && err.message) || '保存文件实时监控设置失败', 'error');
                if (startBtn.isConnected) startBtn.disabled = false;
                return;
              }
            }
            const ok = await submitSweep({
              libraryIds: targetLibs.map((l) => l.id),
              overrides,
              defaultOptions: {
                scanMemberLibraryIds: [],
                extractLocalCover: cov.extractLocalCover,
                extractRemoteCover: cov.extractRemoteCover,
                remoteCoverLimit: cov.remoteCoverLimit,
              },
              remember: Boolean(remCb && remCb.checked),
            }, '已启动');
            if (ok) {
              closeModal();
            } else {
              if (watchUpdatedCount > 0) onMutated({ kind: 'watch-updated' });
              if (startBtn.isConnected) startBtn.disabled = false;
            }
          };
        },
      });
    };
    const triggerSweepForLibraries = async (targetLibs) => {
      const enabledTargets = (targetLibs || []).filter((l) => l && l.enabled);
      if (enabledTargets.length === 0 || sweeping) return;
      const topTargets = enabledTargets.filter((l) => !l.unionParentId);
      const allRemembered = topTargets.every((l) => Boolean(sweepPrefsMap[l.id] && sweepPrefsMap[l.id].remembered));
      if (allRemembered) {
        const prefix = topTargets.length > 0 ? '已按记住的偏好启动' : '已启动';
        await submitSweep({ libraryIds: enabledTargets.map((l) => l.id), useSaved: true }, prefix);
        return;
      }
      openSweepModal(enabledTargets);
    };
    const openScheduleModal = (libOrID) => {
      const lib = resolveLib(libOrID);
      if (!lib) return;
      const libID = lib.id;
      const existing = schedulesMap[libID] || {
        libraryId: libID, enabled: false, frequency: 'daily', weekday: 0, timeOfDay: '03:00',
        scanMemberLibraryIds: [], autoBangumi: true, autoCoverLimit: 0,
      };
      const isUnion = lib.providerType === 'union', isSub = Boolean(lib.unionParentId);
      const isVirtualOnly = isRMProvider(lib.providerType) || (isUnion && (lib.unionLayers || []).length > 0 && (lib.unionLayers || []).every((ly) => isRMProvider(ly.providerType)));
      const allowUnlimitedCover = !isVirtualOnly && (lib.providerType === 'local' || isUnion);
      openModal({
        title: `定时任务 · ${lib.name}`,
        maxWidth: '520px',
        bodyHTML: `
          <p style="margin:0 0 12px;font-size:12.5px;color:var(--text-muted)">
            按服务器本机时区（${esc(serverTZ || 'Local')}）触发。${isSub ? '该库为联合库子库：定时扫库成功后自动刷新所属联合库。' : '若未准备可用的离线元数据索引库，将自动跳过元数据刮削；任一扫库失败则中止后续步骤。'}
          </p>
          <div class="field"><label class="check-row"><input type="checkbox" id="sch-enabled" ${existing.enabled ? 'checked' : ''}><span>启用定时任务</span></label></div>
          <div class="grid-2">
            <div class="field"><label>执行频率</label><select id="sch-freq">
              <option value="daily" ${existing.frequency !== 'weekly' ? 'selected' : ''}>每日固定时间</option>
              <option value="weekly" ${existing.frequency === 'weekly' ? 'selected' : ''}>每周固定时间</option>
            </select></div>
            <div class="field"><label>触发时间（24 小时制）</label><input type="time" id="sch-time" value="${esc(existing.timeOfDay || '03:00')}" required></div>
          </div>
          <div class="field" id="sch-weekday-wrap" style="${existing.frequency === 'weekly' ? '' : 'display:none'}">
            <label>每周触发星期</label><select id="sch-weekday">
              ${WEEKDAY_NAMES.map((name, idx) => `<option value="${idx}" ${Number(existing.weekday) === idx ? 'selected' : ''}>${name}</option>`).join('')}
            </select>
          </div>
          ${isUnion ? `<div class="field"><label>定时触发前需要扫描的子库（可只勾选最上层本地/SMB 库）</label><div class="union-layer-list">
            ${(lib.unionLayers || []).map((ly, idx) => `<label class="union-layer-item" style="cursor:pointer;justify-content:flex-start">
              <input type="checkbox" class="sch-member-cb" value="${esc(ly.memberLibraryId)}" ${(existing.scanMemberLibraryIds || []).includes(ly.memberLibraryId) ? 'checked' : ''}>
              <span><strong>#${idx + 1}</strong> ${esc(ly.memberLibraryName)}</span>
              <span class="badge">${esc(providerLabel(ly.providerType, ly.webdavAccountName || ly.gdriveAccountName || ly.remoteAccountName || ''))}</span>
            </label>`).join('')}
          </div></div>` : ''}
          ${!isSub ? `<div class="field"><label class="check-row"><input type="checkbox" id="sch-bgm" ${existing.autoBangumi !== false ? 'checked' : ''}><span>扫库成功后自动执行元数据刮削（增量匹配新作品）</span></label></div>
            ${!isVirtualOnly ? `<div class="field"><label>未匹配元数据且缺封面作品的自动补封面上限（默认 0 = 不自动补封面）</label>
              <div style="display:flex;align-items:center;gap:10px;flex-wrap:wrap">
                <input type="number" id="sch-cover-limit" min="0" max="10000" value="${existing.autoCoverLimit < 0 ? 0 : Number(existing.autoCoverLimit || 0)}" style="max-width:140px" ${existing.autoCoverLimit === -1 ? 'disabled' : ''}>
                ${allowUnlimitedCover ? `<label class="check-row" style="margin:0"><input type="checkbox" id="sch-cover-unlimited" ${existing.autoCoverLimit === -1 ? 'checked' : ''}><span>不限数量</span></label>` : ''}
              </div>
            </div>` : ''}` : ''}
        `,
        footHTML: `${!isSub ? '<button type="button" class="btn" id="sch-run">手动运行</button>' : ''}<button type="button" class="btn btn-primary" id="sch-save">保存定时配置</button>`,
        onMount: (modalBody) => {
          const freqSel = document.getElementById('sch-freq');
          const wdWrap = document.getElementById('sch-weekday-wrap');
          const enabled = document.getElementById('sch-enabled');
          const weekday = document.getElementById('sch-weekday');
          const time = document.getElementById('sch-time');
          freqSel.onchange = () => { wdWrap.style.display = freqSel.value === 'weekly' ? '' : 'none'; };
          const unlim = document.getElementById('sch-cover-unlimited');
          const limInput = document.getElementById('sch-cover-limit');
          const autoBangumi = document.getElementById('sch-bgm');
          const members = Array.from(modalBody.querySelectorAll('.sch-member-cb'));
          const saveBtn = document.getElementById('sch-save');
          const runBtn = document.getElementById('sch-run');
          const uid = state.auth?.userId;
          const isCurrent = () => saveBtn.isConnected && state.auth?.userId === uid;
          const headers = uid ? { 'X-FK115-User-Id': uid } : undefined;
          if (unlim) unlim.onchange = () => { limInput.disabled = unlim.checked; };
          const readSchedule = () => ({
            enabled: enabled.checked, frequency: freqSel.value, weekday: Number(weekday.value || 0), timeOfDay: time.value,
            scanMemberLibraryIds: members.filter((el) => el.checked).map((el) => el.value),
            autoBangumi: Boolean(autoBangumi?.checked),
            autoCoverLimit: unlim?.checked ? -1 : Number(limInput?.value || 0),
          });
          let savedSchedule = JSON.stringify(readSchedule());
          const submitSchedule = async (run) => {
            if (saveBtn.disabled || !isCurrent()) return;
            if (!time.reportValidity() || (limInput && !limInput.reportValidity())) return;
            const schedule = readSchedule();
            const snapshot = JSON.stringify(schedule);
            saveBtn.disabled = true;
            if (runBtn) runBtn.disabled = true;
            try {
              if (!run || snapshot !== savedSchedule) {
                const saved = await api(`/admin/api/libraries/${encodeURIComponent(libID)}/schedule`, { method: 'PUT', body: schedule, headers });
                if (!isCurrent()) return;
                schedulesMap[libID] = saved;
                savedSchedule = snapshot;
                toast('定时任务配置已保存');
              }
              if (run) {
                await api('/admin/api/pipelines', { method: 'POST', body: { libraryId: libID }, headers });
                if (!isCurrent()) return;
                toast('任务已启动');
                closeModal();
                if (navigateOnTaskStart) navigate('/admin?tab=jobs&section=pipelines');
                else onMutated({ kind: 'schedule-run', libraryId: libID });
              } else {
                closeModal();
                onMutated({ kind: 'schedule', libraryId: libID });
              }
            } catch (err) {
              if (isCurrent()) toast(err.message, 'error');
            } finally {
              saveBtn.disabled = false;
              if (runBtn) runBtn.disabled = false;
            }
          };
          saveBtn.onclick = () => submitSchedule(false);
          if (runBtn) runBtn.onclick = () => submitSchedule(true);
        },
      });
    };
    const normalizeCoverPolicy = (raw) => {
      const val = String(raw || '').trim().toLowerCase();
      return val === 'metadata_first' || val === 'local_first' ? val : '';
    };
    const coverPolicyFieldHTML = (prefix, currentPolicy, hint) => {
      const val = normalizeCoverPolicy(currentPolicy);
      return `<div class="field">
        <label for="${prefix}-cover-policy">封面优先级</label>
        <select id="${prefix}-cover-policy">
          <option value="" ${val === '' ? 'selected' : ''}>跟随全局默认</option>
          <option value="metadata_first" ${val === 'metadata_first' ? 'selected' : ''}>元数据封面优先</option>
          <option value="local_first" ${val === 'local_first' ? 'selected' : ''}>本地封面优先</option>
        </select>
        <div class="field-hint">${esc(hint)}</div>
      </div>`;
    };
    const isRemoteCoverProvider = (pt) => {
      const norm = String(pt || '').trim().toLowerCase();
      return norm === '115' || norm === 'webdav';
    };
    const hasRemoteCoverSource = (lib, providerOverride = '') => {
      const pt = String(providerOverride || (lib && lib.providerType) || '').trim().toLowerCase();
      if (isRemoteCoverProvider(pt)) return true;
      if (pt === 'local') return false;
      if (pt === 'union') {
        const layers = Array.isArray(lib && lib.unionLayers) ? lib.unionLayers : [];
        if (layers.length > 0) {
          return layers.some((ly) => {
            if (!ly) return false;
            if (isRemoteCoverProvider(ly.providerType)) return true;
            const mem = ly.memberLibraryId ? libByID.get(ly.memberLibraryId) : null;
            return Boolean(mem && isRemoteCoverProvider(mem.providerType));
          });
        }
        return true;
      }
      return false;
    };
    const openEditUnionModal = (libOrID) => {
      const lib = resolveLib(libOrID);
      if (!lib) return;
      const libID = lib.id;
      const origCoverPolicy = normalizeCoverPolicy(lib.coverPolicy);
      const candidates = allLibs.filter((x) => x.providerType !== 'union' && (!x.unionParentId || x.unionParentId === libID));
      let selected = (lib.unionLayers || []).map((ly) => ly.memberLibraryId);
      const originalRule = oneshotRule(lib);
      const mixedRules = !unionRulesCompatible(selected);
      const savedPref = sweepPrefsMap[libID] || {};
      const sweepDraft = {
        remembered: Boolean(savedPref.remembered),
        extractLocalCover: Boolean(savedPref.extractLocalCover),
        extractRemoteCover: Boolean(savedPref.extractRemoteCover),
        remoteCoverLimit: Number(savedPref.remoteCoverLimit) === -1 ? -1 : (Number(savedPref.remoteCoverLimit) > 0 ? Number(savedPref.remoteCoverLimit) : 5),
        scanMemberLibraryIds: defaultSweepMembers(lib, selected),
      };
      openModal({
        title: `编辑联合库 · ${lib.name}`,
        maxWidth: '540px',
        bodyHTML: `
          <div class="field"><label>联合库名称</label><input type="text" id="eu-name" value="${esc(lib.name)}"></div>
          <div class="field"><label class="check-row"><input type="checkbox" id="eu-hidden" ${!lib.enabled ? 'checked' : ''}><span>隐藏此联合库</span></label></div>
          ${coverPolicyFieldHTML('eu', origCoverPolicy, '联合库按自身策略生效，不穿透子库设置。')}
          ${oneshotFields('eu', lib)}
          ${mixedRules ? '<div class="field"><label class="check-row"><input type="checkbox" id="eu-unify-rule">将以上 One-shot 规则应用到全部成员</label></div>' : ''}
          <div class="field"><label>成员物理库与层优先级（#1 最高；移出后原物理库自动恢复独立显示）</label><div id="eu-picker" class="union-layer-list"></div></div>
          <section class="modal-form-section" id="eu-sweep-pref-section">
            <h4>手动扫库默认选项</h4>
            <div class="field"><label class="check-row"><input type="checkbox" id="eu-sweep-remember" ${sweepDraft.remembered ? 'checked' : ''}><span>记住扫库选择（点击「扫库」直接运行，不再弹窗）</span></label></div>
            <div id="eu-sweep-dynamic-wrap"></div>
          </section>
        `,
        footHTML: `<button type="button" class="btn btn-primary" id="eu-save">保存并重新合并</button>`,
        onMount: () => {
          let sweepCoverCtl = null;
          const syncDraftFromDOM = () => {
            const remEl = document.getElementById('eu-sweep-remember');
            if (remEl) sweepDraft.remembered = Boolean(remEl.checked);
            if (sweepCoverCtl) {
              const cov = sweepCoverCtl.read();
              if (document.getElementById('eu-sweep-local')) sweepDraft.extractLocalCover = cov.extractLocalCover;
              if (document.getElementById('eu-sweep-remote')) {
                sweepDraft.extractRemoteCover = cov.extractRemoteCover;
                sweepDraft.remoteCoverLimit = cov.remoteCoverLimit;
              }
            }
            const dyn = document.getElementById('eu-sweep-dynamic-wrap');
            if (dyn) {
              const cbs = Array.from(dyn.querySelectorAll('.eu-sweep-member-cb'));
              if (cbs.length > 0) sweepDraft.scanMemberLibraryIds = cbs.filter((cb) => cb.checked).map((cb) => cb.value);
            }
          };
          const paintSweepDynamic = () => {
            const dyn = document.getElementById('eu-sweep-dynamic-wrap');
            if (!dyn) return;
            const layers = libLayerList(lib, selected);
            const validSet = new Set(layers.map((ly) => ly.memberLibraryId));
            sweepDraft.scanMemberLibraryIds = sweepDraft.scanMemberLibraryIds.filter((id) => validSet.has(id));
            dyn.innerHTML = `${layers.length > 0 ? `<div class="field"><label>手动扫库默认扫描的物理子库</label><div class="union-layer-list">
              ${layers.map((ly, idx) => `<label class="union-layer-item" style="cursor:pointer;justify-content:flex-start">
                <input type="checkbox" class="eu-sweep-member-cb" value="${esc(ly.memberLibraryId)}" ${sweepDraft.scanMemberLibraryIds.includes(ly.memberLibraryId) ? 'checked' : ''}>
                <span><strong>#${idx + 1}</strong> ${esc(ly.memberLibraryName)}</span>
                <span class="badge">${esc(providerLabel(ly.providerType, ly.webdavAccountName || ly.gdriveAccountName || ly.remoteAccountName || ''))}</span>
              </label>`).join('')}</div></div>` : ''}
              ${buildSweepCoverFieldsHTML('eu-sweep', {
                hasLocal: libHasLocal(lib, selected), hasRemote: libHasRemote(lib, selected),
                extractLocal: sweepDraft.extractLocalCover, extractRemote: sweepDraft.extractRemoteCover, remoteLimit: sweepDraft.remoteCoverLimit,
              })}`;
            sweepCoverCtl = bindSweepCoverFields('eu-sweep');
          };
          const readUnionSweepPref = () => {
            syncDraftFromDOM();
            return {
              remembered: Boolean(sweepDraft.remembered),
              extractLocalCover: libHasLocal(lib, selected) && Boolean(sweepDraft.extractLocalCover),
              extractRemoteCover: libHasRemote(lib, selected) && Boolean(sweepDraft.extractRemoteCover),
              remoteCoverLimit: sweepDraft.remoteCoverLimit,
              scanMemberLibraryIds: sweepDraft.scanMemberLibraryIds.slice(),
            };
          };
          const paint = () => {
            renderUnionPicker(document.getElementById('eu-picker'), candidates, selected, (next) => {
              syncDraftFromDOM();
              selected = next;
              paint();
            });
            paintSweepDynamic();
          };
          paint();
          const initialSweepSnap = JSON.stringify(readUnionSweepPref());
          const saveBtn = document.getElementById('eu-save');
          const defaultLabel = '保存并重新合并';
          const getRule = bindOneshotFields('eu', lib, saveBtn, defaultLabel);
          saveBtn.onclick = async () => {
            if (saveBtn.disabled) return;
            if (selected.length === 0) { toast('联合库至少需要保留一个物理子库', 'error'); return; }
            const nextSweep = readUnionSweepPref();
            const sweepChanged = JSON.stringify(nextSweep) !== initialSweepSnap;
            if (sweepChanged && sweepCoverCtl && !sweepCoverCtl.validate()) return;
            const origText = saveBtn.textContent;
            saveBtn.disabled = true;
            saveBtn.textContent = origText === defaultLabel ? '保存并合并中…' : '正在重新分组…';
            try {
              const rule = getRule();
              const applyRule = !sameOneshotFields(originalRule, rule) || document.getElementById('eu-unify-rule')?.checked;
              const nextEnabled = !document.getElementById('eu-hidden').checked;
              const nextCoverPolicy = normalizeCoverPolicy(document.getElementById('eu-cover-policy')?.value);
              const coverPolicyChanged = nextCoverPolicy !== origCoverPolicy;
              const res = await api(`/admin/api/libraries/${encodeURIComponent(libID)}`, {
                method: 'PUT',
                body: {
                  name: document.getElementById('eu-name').value.trim(),
                  enabled: nextEnabled,
                  memberLibraryIds: selected,
                  ...(coverPolicyChanged ? { coverPolicy: nextCoverPolicy } : {}),
                  ...(applyRule ? rule : {}),
                },
              });
              state.libraries = [];
              if (state.taxonomies) state.taxonomies.loaded = false;
              if (coverPolicyChanged && typeof bumpCoverVersion === 'function') bumpCoverVersion();
              if (sweepChanged) {
                sweepPrefsMap[libID] = await api(`/admin/api/libraries/${encodeURIComponent(libID)}/sweep-pref`, { method: 'PUT', body: nextSweep });
              }
              reportLibraryUpdate(res, '联合库', '联合库已更新并完成重新合并');
              closeModal();
              onMutated({ kind: 'edit', libraryId: libID, hiddenLibraryId: nextEnabled ? '' : libID, enabled: nextEnabled });
            } catch (err) {
              saveBtn.disabled = false;
              saveBtn.textContent = origText;
              toast(err.message, 'error');
            }
          };
        },
      });
    };
    const openEditLibraryModal = (libOrObj) => {
      const l = resolveLib(libOrObj);
      if (!l) return;
      const isTopStandalone = !l.unionParentId;
      const isRM = l.providerType === 'remote_ma' || l.providerType === 'suwayomi';
      const origCoverPolicy = normalizeCoverPolicy(l.coverPolicy);
      const savedPref = sweepPrefsMap[l.id] || {};
      openModal({
        title: `编辑书库 · ${l.name}`,
        maxWidth: '500px',
        bodyHTML: `
          <div class="field"><label>书库名称</label><input type="text" id="el-name" value="${esc(l.name)}"></div>
          <div class="field"><label class="check-row"><input type="checkbox" id="el-hidden" ${!l.enabled ? 'checked' : ''}><span>隐藏此书库（保留全部数据，不参与展示、客户端、扫描与刮削等其余操作）</span></label></div>
          ${coverPolicyFieldHTML('el', origCoverPolicy, l.unionParentId
            ? '仅在该子库移出联合库独立展示时生效；所属联合库按自身策略生效，不穿透子库设置。'
            : '留空跟随系统默认封面优先级；本地优先时未提取第 1 页仍自动用外源封面兜底。')}
          ${isRM ? '' : oneshotFields('el', l)}
          ${l.providerType === 'local' && typeof renderLocalWatchFieldHTML === 'function' ? renderLocalWatchFieldHTML('el', Boolean(l.watchEnabled)) : ''}
          ${isRM ? '' : renderLibraryCryptSectionHTML('el', l)}
          ${isTopStandalone ? `<section class="modal-form-section" id="el-sweep-pref-section">
            <h4>手动扫库默认选项</h4>
            <div class="field"><label class="check-row"><input type="checkbox" id="el-sweep-remember" ${savedPref.remembered ? 'checked' : ''}><span>记住扫库选择（点击「扫库」直接运行，不再弹窗）</span></label></div>
            ${buildSweepCoverFieldsHTML('el-sweep', {
              hasLocal: libHasLocal(l), hasRemote: libHasRemote(l),
              extractLocal: Boolean(savedPref.extractLocalCover), extractRemote: Boolean(savedPref.extractRemoteCover),
              remoteLimit: Number(savedPref.remoteCoverLimit) === -1 ? -1 : (Number(savedPref.remoteCoverLimit) > 0 ? Number(savedPref.remoteCoverLimit) : 5),
            })}
          </section>` : ''}
        `,
        footHTML: `<button type="button" class="btn btn-primary" id="el-save">保存</button>`,
        onMount: () => {
          const save = document.getElementById('el-save');
          const getRule = isRM ? null : bindOneshotFields('el', l, save, '保存');
          const elWatchCtl = l.providerType === 'local' && typeof bindLocalWatchField === 'function'
            ? bindLocalWatchField({ prefix: 'el', getPath: () => l.rootPath || '', initialChecked: Boolean(l.watchEnabled), immediate: true, cryptBlocked: Boolean(l.cryptEnabled) })
            : null;
          const elCryptCtl = isRM ? null : bindLibraryCryptSection('el', l, (enabled) => {
            if (elWatchCtl && typeof elWatchCtl.setCryptBlocked === 'function') elWatchCtl.setCryptBlocked(enabled);
          });
          const sweepCoverCtl = isTopStandalone ? bindSweepCoverFields('el-sweep') : null;
          const readEditSweep = () => {
            const cov = sweepCoverCtl ? sweepCoverCtl.read() : { extractLocalCover: false, extractRemoteCover: false, remoteCoverLimit: 5 };
            return {
              remembered: Boolean(document.getElementById('el-sweep-remember')?.checked),
              extractLocalCover: libHasLocal(l) && cov.extractLocalCover,
              extractRemoteCover: libHasRemote(l) && cov.extractRemoteCover,
              remoteCoverLimit: cov.remoteCoverLimit,
              scanMemberLibraryIds: [],
            };
          };
          const initialSweepSnap = isTopStandalone ? JSON.stringify(readEditSweep()) : '';
          save.onclick = async () => {
            if (save.disabled) return;
            const nextSweep = isTopStandalone ? readEditSweep() : null;
            const sweepChanged = isTopStandalone && JSON.stringify(nextSweep) !== initialSweepSnap;
            if (sweepChanged && sweepCoverCtl && !sweepCoverCtl.validate()) return;
            const origText = save.textContent;
            save.disabled = true;
            save.textContent = origText === '保存' ? '保存中…' : '正在重新分组…';
            let closed = false;
            try {
              if (elWatchCtl && typeof elWatchCtl.flush === 'function') {
                await elWatchCtl.flush();
                if (save.isConnected === false) return;
              }
              const watchPatch = elWatchCtl && typeof elWatchCtl.readPatch === 'function'
                ? elWatchCtl.readPatch()
                : (elWatchCtl ? elWatchCtl.read() : undefined);
              const nextEnabled = !document.getElementById('el-hidden').checked;
              const nextCoverPolicy = normalizeCoverPolicy(document.getElementById('el-cover-policy')?.value);
              const coverPolicyChanged = nextCoverPolicy !== origCoverPolicy;
              const cryptCfg = elCryptCtl ? elCryptCtl.read() : null;
              const res = await api(`/admin/api/libraries/${encodeURIComponent(l.id)}`, {
                method: 'PUT',
                body: {
                  name: document.getElementById('el-name').value.trim(),
                  enabled: nextEnabled,
                  ...(coverPolicyChanged ? { coverPolicy: nextCoverPolicy } : {}),
                  ...(watchPatch !== undefined ? { watchEnabled: watchPatch } : {}),
                  ...(cryptCfg ? { crypt: cryptCfg } : {}),
                  ...(!l.unionParentId && getRule ? getRule() : {}),
                },
              });
              state.libraries = [];
              if (state.taxonomies) state.taxonomies.loaded = false;
              if (coverPolicyChanged && typeof bumpCoverVersion === 'function') bumpCoverVersion();
              if (sweepChanged) {
                sweepPrefsMap[l.id] = await api(`/admin/api/libraries/${encodeURIComponent(l.id)}/sweep-pref`, { method: 'PUT', body: nextSweep });
              }
              reportLibraryUpdate(res, '书库', '书库配置已更新');
              closed = true;
              closeModal();
              onMutated({ kind: 'edit', libraryId: l.id, hiddenLibraryId: nextEnabled ? '' : l.id, enabled: nextEnabled });
            } catch (err) {
              toast((err && err.message) || '保存书库配置失败', 'error');
            } finally {
              if (!closed && save.isConnected !== false) {
                save.disabled = false;
                save.textContent = origText;
              }
            }
          };
        },
      });
    };
    const toggleHideLibrary = async (libOrID, nextEnabled, triggerBtn = null, fallbackName = '') => {
      const lib = resolveLib(libOrID);
      const libID = typeof libOrID === 'string' ? libOrID : (lib && lib.id);
      if (!libID) return false;
      const libName = (lib && lib.name) || fallbackName || '';
      if (triggerBtn) triggerBtn.disabled = true;
      try {
        await api(`/admin/api/libraries/${encodeURIComponent(libID)}`, { method: 'PUT', body: { enabled: nextEnabled } });
        state.libraries = [];
        if (state.taxonomies) state.taxonomies.loaded = false;
        toast(nextEnabled
          ? `已恢复显示书库「${libName}」`
          : `已隐藏书库「${libName}」（数据完整保留，相关运行中任务已自动中止）`);
        onMutated({ kind: 'hide', libraryId: libID, hiddenLibraryId: nextEnabled ? '' : libID, enabled: nextEnabled });
        return true;
      } catch (err) {
        if (triggerBtn) triggerBtn.disabled = false;
        toast(err.message, 'error');
        return false;
      }
    };
    const scanLibrary = async (libOrID, triggerBtn = null) => {
      const lib = resolveLib(libOrID);
      const userId = state.auth?.userId;
      if (!lib || lib.enabled === false || !scannable(lib) || (triggerBtn && triggerBtn.disabled) || !userId) return false;
      const headers = { 'X-FK115-User-Id': userId };
      const active = () => (triggerBtn ? triggerBtn.isConnected !== false : isActive()) && state.auth?.userId === userId;
      if (triggerBtn) triggerBtn.disabled = true;
      try {
        await api('/admin/api/scans', { method: 'POST', headers, body: { libraryId: lib.id } });
        if (!active()) return false;
        toast('扫描任务已启动');
        if (navigateOnTaskStart) navigate('/admin?tab=jobs&section=scans');
        else onMutated({ kind: 'scan', libraryId: lib.id });
        return true;
      } catch (err) {
        if (active()) toast(err.message, 'error');
        return false;
      } finally {
        if (triggerBtn) triggerBtn.disabled = false;
      }
    };
    const refreshUnionLibrary = async (libOrID) => {
      const lib = resolveLib(libOrID);
      const userId = state.auth?.userId;
      if (!lib || lib.providerType !== 'union' || !userId) return false;
      const headers = { 'X-FK115-User-Id': userId };
      const active = () => isActive() && state.auth?.userId === userId;
      try {
        await refreshUnion(lib.id, headers);
        if (!active()) return false;
        toast(`已重建联合书库「${lib.name}」合并视图`);
        onMutated({ kind: 'union-refresh', libraryId: lib.id });
        return true;
      } catch (err) {
        if (active()) toast(err.message, 'error');
        return false;
      }
    };
    const triggerLibScrape = async (btn, libraryIds, mode, allowOnline, libraryId) => {
      const userId = state.auth?.userId;
      if (!userId || !libraryIds.length || (btn && btn.disabled) || state.extMetaBatchSubmitting) return false;
      const active = () => isActive() && state.auth?.userId === userId;
      state.extMetaBatchSubmitting = true;
      onBusyChange();
      try {
        if (mode === 'force' && !(await confirmModal(
          `按当前顺延链重新匹配所选 ${libraryIds.length} 个书库的全部作品？大库全量重匹配耗时较长，日常新增请直接点「扫库」或「增量匹配」；手动绑定与锁定字段将保留。`,
          { title: '全量重匹配', confirmText: '开始全量重匹配' },
        ))) return false;
        if (!active()) return false;
        await api('/admin/api/metadata/scrape', {
          method: 'POST',
          headers: { 'X-FK115-User-Id': userId },
          body: { libraryIds, ...(libraryId ? { libraryId } : {}), mode, allowOnline },
        });
        if (active()) {
          toast(`已启动 ${libraryIds.length} 个书库的元数据刮削`);
          if (navigateOnTaskStart) navigate('/admin?tab=jobs&section=scrapes');
          else onMutated({ kind: 'scrape', libraryIds });
        }
        return true;
      } catch (err) {
        if (active()) toast(err.message, 'error');
        return false;
      } finally {
        state.extMetaBatchSubmitting = false;
        onBusyChange();
      }
    };
    const openCoverModal = (libOrID, providerOverride = '') => {
      const lib = resolveLib(libOrID);
      const libID = typeof libOrID === 'string' ? libOrID : (lib && lib.id);
      if (!libID) return;
      const isRemote = hasRemoteCoverSource(lib, providerOverride);
      const local = !isRemote;
      openModal({
        title: '提取首卷作为系列封面',
        maxWidth: '520px',
        bodyHTML: `<p style="margin:0 0 12px;font-size:13px;color:var(--text-secondary);line-height:1.6">显式读取系列首卷归档第 1 页生成系列缩略图，默认跳过已有数据库封面或缓存的系列（供书架与第 1 卷展示，并同步缓存第 1 卷单卷封面；如需逐卷补提未匹配分卷，请使用「提取归档卷封面」）；不改变元数据绑定或封面显示偏好。</p>
          <label class="check-row"><input id="cover-unbound" type="checkbox" checked><span>仅提取未匹配元数据且缺有效封面的系列（跳过已有数据库封面或缓存）</span></label>
          <label class="check-row"><input id="cover-all" type="checkbox" ${local ? 'checked' : ''}><span>全库处理</span></label>
          <div class="field"><label for="cover-limit">最多处理最近更新的系列数</label>
            <input id="cover-limit" type="number" min="1" max="10000" value="${local ? 50 : 5}" ${local ? 'disabled' : ''}></div>`,
        footHTML: '<button type="button" class="btn btn-primary" id="cover-start">开始提取</button>',
        onMount: () => {
          const all = document.getElementById('cover-all');
          const limit = document.getElementById('cover-limit');
          const start = document.getElementById('cover-start');
          const syncLimit = () => { limit.disabled = all.checked; };
          all.onchange = syncLimit;
          syncLimit();
          start.onclick = async () => {
            if (start.disabled) return;
            if (!all.checked && (!limit.value || !limit.checkValidity())) {
              limit.reportValidity();
              return;
            }
            if (isRemote) {
              const confirmed = await confirmModal('网盘库批量提取第 1 页需要按需拉取归档分片，可能消耗网盘流量或触发限速，确认继续？', {
                title: '确认网盘库提取封面',
                confirmText: '确认继续',
              });
              if (!confirmed || !start.isConnected || start.disabled) return;
            }
            start.disabled = true;
            const missingUnbound = Boolean(document.getElementById('cover-unbound')?.checked);
            try {
              await api('/admin/api/cover-jobs', { method: 'POST', body: {
                libraryId: libID,
                missingUnbound,
                ...(missingUnbound ? {} : { includeMatched: true }),
                all: all.checked,
                limit: all.checked ? 0 : Number(limit.value),
              } });
              toast('首卷封面提取任务已启动');
              if (navigateOnTaskStart) {
                navigate('/admin?tab=jobs&section=covers');
              } else {
                closeModal();
                onMutated({ kind: 'cover', libraryId: libID });
              }
            } catch (err) { start.disabled = false; toast(err.message, 'error'); }
          };
        },
      });
    };
    const openChainModal = (libOrID) => {
      const lib = resolveLib(libOrID);
      if (!lib || typeof openLibraryChainModal !== 'function') return;
      openLibraryChainModal(lib, chainCandidates, libraryChains[lib.id]?.length ? libraryChains[lib.id] : extOverview?.defaultChain, () => onMutated({ kind: 'chain', libraryId: lib.id }));
    };
    return {
      libByID, subsByUnion, topLibs, enabledLibs, eligibleForNewUnion,
      libraryChains, chainCandidates, hasOnlineCapable, sourcesByID,
      oneshotRule, sameOneshotRule, oneshotBadges, renderUnionPicker,
      isRMProvider, unionRulesCompatible, firstUnionPhysical, scannable, refreshUnion, isSweeping: () => sweeping,
      submitSweep, openSweepModal, triggerSweepForLibraries,
      openScheduleModal, openEditUnionModal, openEditLibraryModal,
      toggleHideLibrary, scanLibrary, refreshUnionLibrary,
      triggerLibScrape, openCoverModal, openChainModal,
    };
  }

  async function browse115Drawer(cid, stack) {
    const drawer = document.getElementById('nl-browser-drawer');
    if (!drawer) return;
    const reqSeq = (drawer._browseSeq = (Number(drawer._browseSeq) || 0) + 1);
    const targetCID = String(cid || '').trim() || '0';
    const trail = Array.isArray(stack) && stack.length > 0
      ? stack.map((item) => (typeof item === 'string' ? { cid: item || '0', name: item === '0' ? '115 根目录' : item } : item))
      : [{ cid: targetCID, name: targetCID === '0' ? '115 根目录' : targetCID }];
    drawer.style.display = '';
    drawer.innerHTML = `<div class="folder-browser">正在读取 115 目录…</div>`;
    try {
      const res = await api(`/admin/api/115/folders?cid=${encodeURIComponent(targetCID)}`);
      if (reqSeq !== drawer._browseSeq || drawer.isConnected === false) return;
      const currentCID = String((res && res.cid) || targetCID).trim() || '0';
      const currentNode = trail[trail.length - 1] || { cid: currentCID, name: currentCID === '0' ? '115 根目录' : currentCID };
      const breadcrumb = trail.map((n) => n.name || n.cid).join(' / ');
      const folders = (res && Array.isArray(res.folders)) ? res.folders : [];
      drawer.innerHTML = `
        <div class="folder-browser">
          <div style="display:flex;justify-content:space-between;align-items:center;flex-wrap:wrap;gap:6px 8px;padding:4px 8px;border-bottom:1px solid var(--border)">
            <span style="font-size:12px;color:var(--text-muted);word-break:break-all;min-width:0">${esc(breadcrumb)} <code style="font-size:11.5px">(CID: ${esc(currentCID)})</code></span>
            <div style="display:flex;gap:6px;flex-wrap:wrap">
              ${trail.length > 1 ? `<button type="button" class="btn btn-sm" id="b115-up">返回上级</button>` : ''}
              <button type="button" class="btn btn-sm btn-primary" id="b115-pick-cur">选用当前目录</button>
            </div>
          </div>
          ${folders.map((f) => {
            const fid = String((f && (f.id || f.fileId)) || '').trim();
            if (!fid) return '';
            return `
              <div class="folder-item">
                <span data-b115-open="${esc(fid)}" data-b115-name="${esc(f.name)}" style="flex:1;cursor:pointer">📁 ${esc(f.name)} <small style="color:var(--text-muted)">(${esc(fid)})</small></span>
                <button type="button" class="btn btn-sm" data-b115-pick="${esc(fid)}" data-b115-name="${esc(f.name)}">选用</button>
              </div>`;
          }).join('') || `<div style="padding:12px;color:var(--text-muted)">此目录下没有子文件夹</div>`}
        </div>`;
      const up = document.getElementById('b115-up');
      if (up) {
        up.onclick = () => {
          const prevTrail = trail.slice(0, -1);
          const prev = prevTrail[prevTrail.length - 1] || { cid: '0', name: '115 根目录' };
          return browse115Drawer(prev.cid, prevTrail);
        };
      }
      const pickCur = document.getElementById('b115-pick-cur');
      if (pickCur) {
        pickCur.onclick = () => {
          document.getElementById('nl-cid').value = currentCID;
          const nameInput = document.getElementById('nl-name');
          if (nameInput && !nameInput.value.trim() && currentCID !== '0' && currentNode.name) {
            nameInput.value = currentNode.name;
          }
          drawer.style.display = 'none';
        };
      }
      drawer.querySelectorAll('[data-b115-open]').forEach((el) => {
        el.onclick = () => {
          const next = String(el.getAttribute('data-b115-open') || '').trim();
          if (!next) return;
          const nextName = el.getAttribute('data-b115-name') || next;
          return browse115Drawer(next, trail.concat({ cid: next, name: nextName }));
        };
      });
      drawer.querySelectorAll('[data-b115-pick]').forEach((btn) => {
        btn.onclick = () => {
          const picked = String(btn.getAttribute('data-b115-pick') || '').trim();
          if (!picked) return;
          document.getElementById('nl-cid').value = picked;
          const nameInput = document.getElementById('nl-name');
          if (nameInput && !nameInput.value.trim()) nameInput.value = btn.getAttribute('data-b115-name') || '';
          drawer.style.display = 'none';
        };
      });
    } catch (err) {
      if (reqSeq !== drawer._browseSeq || drawer.isConnected === false) return;
      drawer.innerHTML = `<div class="folder-browser" style="padding:10px;display:flex;justify-content:space-between;align-items:center;gap:8px;flex-wrap:wrap">
        <span style="color:var(--danger)">${esc(err.message)}</span>
        ${trail.length > 1 ? `<button type="button" class="btn btn-sm" id="b115-err-up">返回上级</button>` : ''}
      </div>`;
      const errUp = document.getElementById('b115-err-up');
      if (errUp) {
        errUp.onclick = () => {
          const prevTrail = trail.slice(0, -1);
          const prev = prevTrail[prevTrail.length - 1] || { cid: '0', name: '115 根目录' };
          return browse115Drawer(prev.cid, prevTrail);
        };
      }
    }
  }

  async function browseLocalDrawer(dirPath) {
    const drawer = document.getElementById('nl-browser-drawer');
    if (!drawer) return;
    const reqSeq = (drawer._browseSeq = (Number(drawer._browseSeq) || 0) + 1);
    drawer.style.display = '';
    drawer.innerHTML = `<div class="folder-browser">正在读取本地目录…</div>`;
    try {
      const res = await api(`/admin/api/local/folders?path=${encodeURIComponent(dirPath)}`);
      if (reqSeq !== drawer._browseSeq || drawer.isConnected === false) return;
      const folders = res.folders || [];
      drawer.innerHTML = `
        <div class="folder-browser">
          <div style="display:flex;justify-content:space-between;align-items:center;flex-wrap:wrap;padding:4px 8px;border-bottom:1px solid var(--border);gap:6px 8px">
            <code style="font-size:12px;word-break:break-all;min-width:0">${esc(res.current)}</code>
            <div style="display:flex;gap:6px;flex-wrap:wrap">
              ${res.parent && res.parent !== res.current ? `<button type="button" class="btn btn-sm" id="bloc-up">上级目录</button>` : ''}
              <button type="button" class="btn btn-sm btn-primary" id="bloc-pick-cur">选用当前目录</button>
            </div>
          </div>
          ${folders.map((f) => `
            <div class="folder-item">
              <span data-bloc-open="${esc(f.path)}" style="flex:1">📁 ${esc(f.name)}</span>
              <button type="button" class="btn btn-sm" data-bloc-pick="${esc(f.path)}" data-bloc-name="${esc(f.name)}">选用</button>
            </div>`).join('') || `<div style="padding:12px;color:var(--text-muted)">无子目录</div>`}
        </div>`;
      const up = document.getElementById('bloc-up');
      if (up) up.onclick = () => browseLocalDrawer(res.parent);
      document.getElementById('bloc-pick-cur').onclick = (ev) => {
        const localInput = document.getElementById('nl-local-path');
        if (localInput) {
          localInput.value = res.current;
          if (typeof localInput.onchange === 'function') localInput.onchange(ev);
        }
        drawer.style.display = 'none';
      };
      drawer.querySelectorAll('[data-bloc-open]').forEach((el) => {
        el.onclick = () => browseLocalDrawer(el.getAttribute('data-bloc-open'));
      });
      drawer.querySelectorAll('[data-bloc-pick]').forEach((btn) => {
        btn.onclick = (ev) => {
          const localInput = document.getElementById('nl-local-path');
          if (localInput) {
            localInput.value = btn.getAttribute('data-bloc-pick');
            if (typeof localInput.onchange === 'function') localInput.onchange(ev);
          }
          const nameInput = document.getElementById('nl-name');
          if (!nameInput.value.trim()) nameInput.value = btn.getAttribute('data-bloc-name');
          drawer.style.display = 'none';
        };
      });
    } catch (err) {
      if (reqSeq !== drawer._browseSeq || drawer.isConnected === false) return;
      drawer.innerHTML = `<div class="folder-browser" style="color:var(--danger);padding:10px">${esc(err.message)}</div>`;
    }
  }

  async function browseWebDAVDrawer(accountID, remotePath) {
    const drawer = document.getElementById('nl-browser-drawer');
    if (!drawer) return;
    const reqSeq = (drawer._browseSeq = (Number(drawer._browseSeq) || 0) + 1);
    drawer.style.display = '';
    drawer.innerHTML = `<div class="folder-browser">正在通过 PROPFIND 读取远程目录…</div>`;
    try {
      const res = await api(`/admin/api/webdav-accounts/${encodeURIComponent(accountID)}/folders?path=${encodeURIComponent(remotePath)}`);
      if (reqSeq !== drawer._browseSeq || drawer.isConnected === false) return;
      // The WebDAV API returns paths relative to the DAV base, under relPath.
      // Never turn a missing child path into a selection of the root.
      const folders = (res.folders || []).filter((folder) =>
        typeof folder?.relPath === 'string' && folder.relPath.startsWith('/') && folder.relPath !== '/');
      drawer.innerHTML = `
        <div class="folder-browser">
          <div style="display:flex;justify-content:space-between;align-items:center;flex-wrap:wrap;padding:4px 8px;border-bottom:1px solid var(--border);gap:6px 8px">
            <code style="font-size:12px;word-break:break-all;min-width:0">${esc(res.current)}</code>
            <div style="display:flex;gap:6px;flex-wrap:wrap">
              ${res.parent && res.parent !== res.current ? `<button type="button" class="btn btn-sm" id="bwd-up">上级目录</button>` : ''}
              <button type="button" class="btn btn-sm btn-primary" id="bwd-pick-cur">选用当前路径</button>
            </div>
          </div>
          ${folders.map((f) => `
            <div class="folder-item">
              <span data-bwd-open="${esc(f.relPath)}" style="flex:1">📁 ${esc(f.name)}</span>
              <button type="button" class="btn btn-sm" data-bwd-pick="${esc(f.relPath)}" data-bwd-name="${esc(f.name)}">选用</button>
            </div>`).join('') || `<div style="padding:12px;color:var(--text-muted)">无子目录</div>`}
        </div>`;
      const up = document.getElementById('bwd-up');
      if (up) up.onclick = () => browseWebDAVDrawer(accountID, res.parent);
      document.getElementById('bwd-pick-cur').onclick = () => {
        document.getElementById('nl-wd-path').value = res.current;
        drawer.style.display = 'none';
      };
      drawer.querySelectorAll('[data-bwd-open]').forEach((el) => {
        el.onclick = () => browseWebDAVDrawer(accountID, el.getAttribute('data-bwd-open'));
      });
      drawer.querySelectorAll('[data-bwd-pick]').forEach((btn) => {
        btn.onclick = () => {
          document.getElementById('nl-wd-path').value = btn.getAttribute('data-bwd-pick');
          const nameInput = document.getElementById('nl-name');
          if (!nameInput.value.trim()) nameInput.value = btn.getAttribute('data-bwd-name');
          drawer.style.display = 'none';
        };
      });
    } catch (err) {
      if (reqSeq !== drawer._browseSeq || drawer.isConnected === false) return;
      drawer.innerHTML = `<div class="folder-browser" style="color:var(--danger);padding:10px">${esc(err.message)}</div>`;
    }
  }

  async function browseGDriveDrawer(accountID, parentID, crumbs) {
    const drawer = document.getElementById('nl-browser-drawer');
    if (!drawer) return;
    const reqSeq = (drawer._browseSeq = (Number(drawer._browseSeq) || 0) + 1);
    drawer.style.display = '';
    drawer.innerHTML = `<div class="folder-browser">正在读取 Google Drive 目录…</div>`;
    try {
      const res = await api(`/admin/api/gdrive-accounts/${encodeURIComponent(accountID)}/folders?parentId=${encodeURIComponent(parentID)}`);
      if (reqSeq !== drawer._browseSeq || drawer.isConnected === false) return;
      const curPath = crumbs.length <= 1 ? '/' : '/' + crumbs.slice(1).map((c) => c.name).join('/');
      const folders = Array.isArray(res.folders) ? res.folders : [];
      drawer.innerHTML = `
        <div class="folder-browser">
          <div style="display:flex;justify-content:space-between;align-items:center;flex-wrap:wrap;padding:4px 8px;border-bottom:1px solid var(--border);gap:6px 8px">
            <code style="font-size:12px;word-break:break-all;min-width:0">${esc(curPath)}</code>
            <div style="display:flex;gap:6px;flex-wrap:wrap">
              ${crumbs.length > 1 ? `<button type="button" class="btn btn-sm" id="bgd-up">上级目录</button>` : ''}
              <button type="button" class="btn btn-sm btn-primary" id="bgd-pick-cur">选用当前目录</button>
            </div>
          </div>
          ${folders.map((f) => `
            <div class="folder-item">
              <span data-bgd-open="${esc(f.id)}" data-bgd-name="${esc(f.name)}" style="flex:1">📁 ${esc(f.name)}</span>
              <button type="button" class="btn btn-sm" data-bgd-pick="${esc(f.id)}" data-bgd-name="${esc(f.name)}">选用</button>
            </div>`).join('') || `<div style="padding:12px;color:var(--text-muted)">无子目录</div>`}
        </div>`;
      const up = document.getElementById('bgd-up');
      if (up && crumbs.length > 1) {
        up.onclick = () => {
          const prev = crumbs.slice(0, -1);
          browseGDriveDrawer(accountID, prev[prev.length - 1].id, prev);
        };
      }
      document.getElementById('bgd-pick-cur').onclick = () => {
        document.getElementById('nl-gd-path').value = curPath;
        const fid = document.getElementById('nl-gd-folder-id');
        if (fid) fid.value = parentID === 'root' ? '' : parentID;
        drawer.style.display = 'none';
      };
      drawer.querySelectorAll('[data-bgd-open]').forEach((el) => {
        el.onclick = () => {
          const fid = el.getAttribute('data-bgd-open');
          const fname = el.getAttribute('data-bgd-name');
          browseGDriveDrawer(accountID, fid, crumbs.concat([{ id: fid, name: fname }]));
        };
      });
      drawer.querySelectorAll('[data-bgd-pick]').forEach((btn) => {
        btn.onclick = () => {
          const fid = btn.getAttribute('data-bgd-pick');
          const fname = btn.getAttribute('data-bgd-name');
          const nextPath = curPath === '/' ? `/${fname}` : `${curPath}/${fname}`;
          document.getElementById('nl-gd-path').value = nextPath;
          const fidEl = document.getElementById('nl-gd-folder-id');
          if (fidEl) fidEl.value = fid;
          const nameInput = document.getElementById('nl-name');
          if (!nameInput.value.trim()) nameInput.value = fname;
          drawer.style.display = 'none';
        };
      });
    } catch (err) {
      if (reqSeq !== drawer._browseSeq || drawer.isConnected === false) return;
      drawer.innerHTML = `<div class="folder-browser" style="color:var(--danger);padding:10px">${esc(err.message)}</div>`;
    }
  }
