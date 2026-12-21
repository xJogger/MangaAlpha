  // --- Admin Multi-User Management Tab ---

  async function renderAdminUsers(body) {
    const seq = typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0);
    const reqSeq = (state.adminUsersReqSeq = (state.adminUsersReqSeq || 0) + 1);
    const uid = state.auth?.userId || '';
    const [users, libs] = await Promise.all([
      api('/admin/api/users'),
      api('/admin/api/libraries'),
    ]);
    const curSeq = typeof routeSeq === 'number' ? routeSeq : (state?.routeSeq || 0);
    if (curSeq !== seq || reqSeq !== state.adminUsersReqSeq || body?.isConnected === false || (state.auth?.userId || '') !== uid) return;
    const userList = Array.isArray(users) ? users : [];
    const topLibs = (Array.isArray(libs) ? libs : []).filter((l) => !l.unionParentId);
    const libNameMap = new Map(topLibs.map((l) => [l.id, l.name]));

    const renderLibScopeBadges = (u) => {
      if (u.role === 'admin' || u.allLibraries) {
        return `<span class="badge badge-accent">全部可见书库</span>`;
      }
      const ids = Array.isArray(u.allowedLibraryIds) ? u.allowedLibraryIds : [];
      if (ids.length === 0) {
        return `<span class="badge badge-danger">未分配任何书库</span>`;
      }
      return ids.map((lid) => `<span class="badge">${esc(libNameMap.get(lid) || lid)}</span>`).join(' ');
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
    const curAllowNSFW = isEdit ? Boolean(existing.allowNsfw) : false;

    openModal({
      title: isEdit ? `编辑用户「${existing.username}」` : '新建普通用户',
      maxWidth: '560px',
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
            <div id="usr-lib-picker" class="org-picker-list" style="${curAllLibs ? 'display:none' : ''}">
              ${topLibs.length === 0
                ? `<div style="font-size:12px;color:var(--text-muted);padding:8px">当前暂无书库，创建书库后可回来勾选。</div>`
                : topLibs.map((l) => `
                  <label class="org-check-item">
                    <input type="checkbox" name="usr-lib-id" value="${esc(l.id)}" ${curAllowedSet.has(l.id) ? 'checked' : ''}>
                    <span class="org-check-name">${esc(l.name)}</span>
                    <span class="badge">${esc(providerLabel(l.providerType, l.webdavAccountName))}</span>
                    ${l.enabled === false ? `<span class="badge">全局隐藏</span>` : ''}
                  </label>`).join('')}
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
        document.querySelectorAll('input[name="usr-lib-mode"]').forEach((r) => {
          r.onchange = () => {
            if (picker) picker.style.display = r.value === 'custom' && r.checked ? '' : (document.querySelector('input[name="usr-lib-mode"]:checked')?.value === 'custom' ? '' : 'none');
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
          const pickedVisible = Array.from(document.querySelectorAll('input[name="usr-lib-id"]:checked')).map((el) => el.value);
          const allowedLibraryIds = allLibraries ? [] : Array.from(new Set([...pickedVisible, ...preservedHiddenGrants]));
          const allowNsfw = Boolean(document.getElementById('usr-f-nsfw').checked);
          const btn = document.getElementById('usr-f-submit');
          btn.disabled = true;
          try {
            if (isEdit) {
              await api(`/admin/api/users/${encodeURIComponent(existing.id)}`, {
                method: 'PUT',
                body: { username, allLibraries, allowedLibraryIds, allowNsfw },
              });
              toast(`已更新用户「${username}」`);
            } else {
              const password = document.getElementById('usr-f-pw').value;
              const password2 = document.getElementById('usr-f-pw2').value;
              if (password.length < 8) { toast('密码至少需要 8 位字符', 'error'); btn.disabled = false; return; }
              if (password !== password2) { toast('两次输入的密码不一致', 'error'); btn.disabled = false; return; }
              await api('/admin/api/users', {
                method: 'POST',
                body: { username, password, allLibraries, allowedLibraryIds, allowNsfw },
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

    const syncIdentityState = (nextStatus) => {
      if (typeof state === 'object' && state && nextStatus && !nextStatus.loading && !nextStatus.loadError) {
        state.feedbackStatus = nextStatus;
        state.feedbackStatusUserId = (state.auth && state.auth.userId) || '';
      }
      if (typeof paintAdminFeedbackTopbarBadge === 'function') {
        paintAdminFeedbackTopbarBadge(nextStatus);
      }
    };

    const repaint = (nextStatus, receipt) => {
      currentStatus = nextStatus;
      if (receipt !== undefined) lastReceipt = receipt;
      syncIdentityState(currentStatus);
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

  const coverRetryDelays = [1200, 2000, 3000, 4000, 5000, 5000];
  const COVER_WARM_MAX_CONCURRENCY = 4;
  const coverRetries = new WeakMap();
  const coverEmptySrcs = new WeakMap();
  const coverActiveRetries = new Set();
  const coverWarmQueue = [];
  const coverWarmActive = new Set();

  function findCoverWarmFrame(img) {
    if (!img) return null;
    if (typeof img.closest === 'function') {
      return img.closest('.poster-thumb, .continue-thumb, .detail-cover, .history-cover, .org-header-cover') || img.parentElement || null;
    }
    return img.parentElement || null;
  }

  function setCoverWarmingClass(img, active) {
    if (!img) return;
    if (img.classList) {
      if (active) img.classList.add('cover-warming');
      else img.classList.remove('cover-warming');
    }
    const frame = findCoverWarmFrame(img);
    if (frame && frame.classList) {
      if (active) frame.classList.add('cover-warming-frame');
      else frame.classList.remove('cover-warming-frame');
    }
  }

  function parseCoverRetryAfterMs(resp, fallbackMs) {
    const raw = resp && resp.headers && typeof resp.headers.get === 'function'
      ? resp.headers.get('Retry-After')
      : null;
    if (raw != null && String(raw).trim() !== '') {
      const secs = Number(String(raw).trim());
      if (Number.isFinite(secs) && secs >= 0) {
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
    if (retry.timer != null) {
      clearTimeout(retry.timer);
      retry.timer = null;
    }
    if (retry.controller) {
      try { retry.controller.abort(); } catch (_) {}
      retry.controller = null;
    }
    if (retry.queued) {
      const idx = coverWarmQueue.indexOf(retry);
      if (idx >= 0) coverWarmQueue.splice(idx, 1);
      retry.queued = false;
    }
    if (retry.inFlight) {
      retry.inFlight = false;
      coverWarmActive.delete(retry);
    }
    if (retry.objectUrl) {
      if (typeof URL !== 'undefined' && typeof URL.revokeObjectURL === 'function') {
        try { URL.revokeObjectURL(retry.objectUrl); } catch (_) {}
      }
      retry.objectUrl = '';
    }
    coverActiveRetries.delete(retry);
    if (img && coverRetries.get(img) === retry) {
      coverRetries.delete(img);
    }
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
    while (coverWarmActive.size < COVER_WARM_MAX_CONCURRENCY && coverWarmQueue.length > 0) {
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
      const nextDelay = parseCoverRetryAfterMs(resp, coverRetryDelays[retry.attempt]);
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
      unreadBadge.setAttribute('title', `${unread} 册未读`);
    } else if (unreadBadge) {
      removeEl(unreadBadge);
    }

    let pendingBadge = thumb.querySelector('.poster-badge-bottom-right');
    if (hasPendingSync && typeof document !== 'undefined' && typeof document.createElement === 'function') {
      if (!pendingBadge) {
        pendingBadge = document.createElement('span');
        pendingBadge.className = 'poster-badge-bottom-right';
        pendingBadge.setAttribute('data-pending-sync-series', String(seriesObj.id || ''));
        pendingBadge.textContent = '待同步';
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
      progressBar.setAttribute('title', `已读 ${read} / ${total} 册`);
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
      const label = completed ? '重新阅读' : `继续阅读（第 ${page} 页）`;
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
      badge.textContent = completed ? '已读完' : `阅读中 · 第 ${page}${total > 0 ? ` / ${total}` : ''} 页`;
    }
  }

  async function handleReaderReturn(detail, { failOnAccessError = false, timeoutMs = 0, skipReplay = false } = {}) {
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
          countChip.innerHTML = `共 <strong>${res.totalElements.toLocaleString()}</strong> 部作品`;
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
          message: '连接超时，无法刷新页面内容',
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
    state.taxonomies = { loaded: false, genres: [], tags: [], publishers: [] };
    state.historyView = null;
    state.shelfView = null;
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

  function createTimeoutError(code = 'REQUEST_TIMEOUT', message = '连接超时，请稍后重试') {
    const err = new Error(message || '连接超时，请稍后重试');
    err.code = code || 'REQUEST_TIMEOUT';
    err.isTimeout = true;
    return err;
  }

  async function withRequestTimeout(taskOrFn, {
    timeoutMs = 8000,
    controller = null,
    code = 'REQUEST_TIMEOUT',
    message = '连接超时，请稍后重试',
  } = {}) {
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
        const timeoutErr = createTimeoutError(code, message);
        if (activeController && typeof activeController.abort === 'function') {
          try { activeController.abort(); } catch (_) { /* ignore */ }
        }
        reject(timeoutErr);
      }, ms);
    });
    const taskPromise = runTask().catch((err) => {
      if (timedOut) {
        throw createTimeoutError(code, message);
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
      isAdmin: false,
      allowNsfw: false,
      showNsfw: false,
      ...(recovered ? { recoveredUnauthorized: true } : {}),
    };
  }

  function isAdminAuth(auth) {
    return Boolean(auth && (auth.isAdmin === true || auth.role === 'admin'));
  }

  function isReaderReturnCoveredPath(pathname) {
    const p = String(pathname || '/');
    return p === '/' || p === '' || p === '/libraries' || p.startsWith('/libraries/') ||
      /^\/(series|collections|readlists)\/[^/]+$/.test(p) || /^\/books?\/[^/]+$/.test(p) || p === '/history';
  }

  function renderRetryActionsLock(retryBtn, run) {
    if (!retryBtn) return;
    let busy = false;
    retryBtn.disabled = false;
    retryBtn.textContent = '重试';
    retryBtn.onclick = () => {
      if (busy || retryBtn.disabled) return;
      busy = true;
      retryBtn.disabled = true;
      retryBtn.textContent = '重试中…';
      return Promise.resolve(run()).finally(() => {
        busy = false;
        if (retryBtn.isConnected !== false) {
          retryBtn.disabled = false;
          retryBtn.textContent = '重试';
        }
      });
    };
  }

  async function fetchBfcacheAuthStatus(authTimeoutMs) {
    const hasExplicit = Number(authTimeoutMs) > 0 || (typeof state !== 'undefined' && Number(state?.authTimeoutMs) > 0);
    const ms = hasExplicit ? resolveAuthTimeoutMs(authTimeoutMs) : (typeof AbortController === 'function' ? resolveAuthTimeoutMs() : 0);
    if (ms <= 0) return api('/admin/api/auth/status', { allow401: true });
    return withRequestTimeout(
      (signal) => api('/admin/api/auth/status', signal ? { allow401: true, signal } : { allow401: true }),
      { timeoutMs: ms, code: 'AUTH_STATUS_TIMEOUT', message: '登录状态复核超时，请稍后重试。' },
    );
  }

  function renderBfcacheVisibilityRetry(err, authTimeoutMs) {
    const isTimeout = Boolean(err && (err.isTimeout || err.code === 'BFCACHE_REFRESH_TIMEOUT' || err.code === 'REQUEST_TIMEOUT'));
    const rawMsg = isTimeout ? '连接超时，请稍后重试' : (err?.message ? String(err.message) : '网络异常');
    const safeMsg = typeof esc === 'function' ? esc(rawMsg) : rawMsg;
    const body = `
      <section class="section">
        <div class="empty-box">
          <p style="margin:0 0 12px">暂时无法验证当前页面的最新内容与访问权限：${safeMsg}</p>
          <div style="display:flex;justify-content:center;flex-wrap:wrap;gap:8px">
            <button type="button" class="btn btn-primary btn-sm" id="btn-bfcache-retry">重试</button>
            <a href="/" data-nav class="btn btn-sm">返回书架首页</a>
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
    const isTimeout = Boolean(err && (err.isTimeout || err.code === 'AUTH_STATUS_TIMEOUT' || err.code === 'REQUEST_TIMEOUT'));
    const msg = isTimeout
      ? '登录状态复核超时，请稍后重试。'
      : '暂时无法验证登录状态，请检查网络或稍后重试。';
    const appEl = typeof document !== 'undefined' ? document.getElementById('app') : null;
    if (appEl) {
      appEl.innerHTML = `
        <div class="auth-screen">
          <div class="auth-card">
            <h2 style="margin:0 0 8px">登录状态复核失败</h2>
            <p style="margin:0 0 16px;color:var(--text-secondary)">${msg}</p>
            <div style="display:flex;flex-wrap:wrap;gap:8px">
              <button type="button" class="btn btn-primary" id="btn-bfcache-retry">重试</button>
              <a href="/" data-nav class="btn">返回首页</a>
              <a href="/login" data-nav class="btn">前往登录</a>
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
      retryBtn.textContent = '重试';
      retryBtn.onclick = async () => {
        if (busy || retryBtn.disabled) return;
        busy = true;
        retryBtn.disabled = true;
        retryBtn.textContent = '复核中…';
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
    const prevIsAdmin = isAdminAuth(prevAuthObj);
    const prevAllowNsfw = Boolean(prevAuthObj.allowNsfw);
    const prevShowNsfw = Boolean(prevAuthObj.showNsfw);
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
    const permChanged = isAdminAuth(st) !== prevIsAdmin || Boolean(st.allowNsfw) !== prevAllowNsfw || Boolean(st.showNsfw) !== prevShowNsfw;
    const routeUncovered = typeof location !== 'undefined' && typeof location?.pathname === 'string' && !isReaderReturnCoveredPath(location.pathname);
    state.auth = st;
    state.authCheckedAt = Date.now();
    if (permChanged || routeUncovered) {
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
    const prevIsAdmin = isAdminAuth(prevAuthObj);
    const prevAllowNsfw = Boolean(prevAuthObj.allowNsfw);
    const prevShowNsfw = Boolean(prevAuthObj.showNsfw);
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
      const downgraded = isAdminAuth(st) !== prevIsAdmin || Boolean(st.allowNsfw) !== prevAllowNsfw || Boolean(st.showNsfw) !== prevShowNsfw;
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

  let routeSeq = 0;
  async function route({ reuseAuth = false, scrollTop = false, shelfAnchor = undefined, authTimeoutMs = undefined } = {}) {
    if (shelfAnchor === undefined) {
      try {
        shelfAnchor = (typeof history !== 'undefined' && history.state) ? (history.state.shelfAnchor ?? null) : null;
      } catch (_) {
        shelfAnchor = null;
      }
    }
    const seq = ++routeSeq;
    if (typeof state === 'object' && state) state.routeSeq = seq;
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
    const prevUserId = (state.auth && state.auth.userId) || '';
    const prevAuthenticated = Boolean(state.auth && state.auth.authenticated);
    const prevShowNsfw = Boolean(state.auth?.showNsfw);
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
          const mkTimeout = () => Object.assign(new Error('登录状态复核超时，请稍后重试。'), { code: 'AUTH_STATUS_TIMEOUT', isTimeout: true });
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
            ? '连接超时，请稍后重试。'
            : '暂时无法验证登录状态，请检查网络或稍后重试。';
          const appEl = typeof document !== 'undefined' ? document.getElementById('app') : null;
          if (appEl) {
            appEl.innerHTML = `<div class="auth-screen"><div class="auth-card"><h2>登录状态复核失败</h2><p>${msg}</p><button type="button" class="btn btn-primary" id="btn-bfcache-retry">重试</button><a href="/" data-nav class="btn">返回首页</a></div></div>`;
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
                btn.textContent = '复核中…';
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
    const nextUserId = (state.auth && state.auth.userId) || '';
    if (nextUserId) {
      const savedRating = localStorage.getItem(`fk115_cover_nsfw_${nextUserId}`);
      const showNsfw = Boolean(state.auth.showNsfw);
      const previousCoverUserId = prevUserId || localStorage.getItem('fk115_cover_user_id');
      if ((previousCoverUserId && nextUserId !== previousCoverUserId) ||
          (prevUserId === nextUserId && prevShowNsfw !== showNsfw) ||
          (savedRating !== null && savedRating !== String(showNsfw))) {
        bumpCoverVersion();
      } else {
        loadCoverVersion();
      }
    }
    if (nextUserId !== prevUserId || prevAuthenticated !== Boolean(state.auth.authenticated)) {
      if (document.getElementById('modal-root')?.firstElementChild) closeModal();
      state.seriesBooks = null;
      state.libraries = [];
      state.taxonomies = { loaded: false, genres: [], tags: [], publishers: [] };
      resetDisplayPrefs();
      const appEl = document.getElementById('app');
      if (appEl && appEl.innerHTML) {
        appEl.innerHTML = '';
      }
    }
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
        if (state.auth.einkDevice && new URLSearchParams(location.search).get('standard') !== '1') {
          let standard = false;
          try { standard = sessionStorage.getItem('fk115_standard:' + state.auth.userId) === '1'; } catch (_) {}
          if (!standard) {
            location.replace('/eink');
            return;
          }
        }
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
      if (p === '/collections') {
        await renderCollections();
        return;
      }
      if (p.startsWith('/collections/')) {
        const cid = decodeURIComponent(p.slice('/collections/'.length));
        await renderCollectionDetail(cid);
        return;
      }
      if (p === '/readlists') {
        await renderReadLists();
        return;
      }
      if (p.startsWith('/readlists/')) {
        const rid = decodeURIComponent(p.slice('/readlists/'.length));
        await renderReadListDetail(rid);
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

      renderShell('', `<div class="empty-box">页面不存在（404） · <a href="/" data-nav style="color:var(--accent)">返回书架首页</a></div>`);
    } catch (err) {
      if (err && (err.name === 'AbortError' || err.recovered)) return;
      if (seq !== routeSeq) return;
      const msg = (err && err.message) ? String(err.message) : '页面加载失败，请稍后重试。';
      if (typeof toast === 'function') toast(msg, 'error');
      const appEl = typeof document !== 'undefined' ? document.getElementById('app') : null;
      if (appEl && typeof renderShell === 'function') {
        renderShell('', `<div class="card"><h3>页面加载失败</h3><p style="color:var(--text-secondary);font-size:13px;margin:8px 0 14px">${esc(msg)}</p><div style="display:flex;gap:8px;flex-wrap:wrap"><button type="button" class="btn btn-primary" id="route-retry-btn">重新加载</button></div></div>`);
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
    if (typeof input.onchange === 'function') input.onchange();
  }
});

