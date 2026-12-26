/** @param {MangaAlphaInternal} MA */
(function (MA) {
  'use strict';

  // <shard-imports>
  const { api, closeModal, confirmModal, esc, html, openModal, rawHtml, toast } = MA.core;
  // </shard-imports>

  // --- Admin Remote Mount Accounts & Virtual Library Form Extensions ---

  function remoteAccountKindLabel(kind) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    switch (String(kind || '').trim().toLowerCase()) {
      case 'mangaalpha': return _t('同族 MangaAlpha');
      case 'suwayomi': return 'Suwayomi';
      default: return String(kind || _t('远端挂载'));
    }
  }

  function remoteAuthModeLabel(mode) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    switch (String(mode || '').trim().toLowerCase()) {
      case 'none': return _t('无认证');
      case 'api_key': return 'API Key';
      case 'basic': return 'HTTP Basic';
      case 'bearer': return 'Bearer Token';
      case 'simple_login': return _t('简单登录');
      default: return String(mode || '—');
    }
  }

  function renderRemoteAccountsCardHTML(remoteAccounts) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/^[^\u0004]*\u0004/, '').replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k).replace(/^[^\u0004]*\u0004/, '')));
    const list = Array.isArray(remoteAccounts) ? remoteAccounts : [];
    return `
      <div class="card" id="admin-remote-accounts-card">
        <div class="section-head">
          <h3>${esc(_t('远端挂载源账号（同族 MangaAlpha / Suwayomi）'))}</h3>
          <button type="button" class="btn btn-primary btn-sm" id="rm-add-btn">${esc(_t('+ 新增远端账号'))}</button>
        </div>
        ${list.length === 0
          ? `<div class="empty-box">${esc(_t('暂未添加远端挂载源账号。支持挂载另一台同族 MangaAlpha 服务器或 Suwayomi 服务器（内置防自挂载与防环路校验）。'))}</div>`
          : `<div class="table-wrap"><table class="data-table">
              <thead><tr><th>${esc(_t('名称'))}</th><th>${esc(_t('remote_account\u0004类型'))}</th><th>${esc(_t('服务器地址'))}</th><th>${esc(_t('认证方式'))}</th><th>${esc(_t('实例 ID / 特性'))}</th><th>${esc(_t('限速 (req/s)'))}</th><th>${esc(_t('操作'))}</th></tr></thead>
              <tbody>
                ${list.map((rm) => {
                  const instID = String(rm.remoteInstanceId || '').trim();
                  const shortInst = instID.length > 12 ? `${instID.slice(0, 8)}…` : instID;
                  const metaBadges = [];
                  if (rm.kind === 'mangaalpha') {
                    metaBadges.push(instID
                      ? `<span class="badge badge-success" title="${esc(_t('已锁定上游实例 ID：{id}', { id: instID }))}">${esc(shortInst)}</span>`
                      : `<span class="badge">${esc(_t('待探测'))}</span>`);
                  } else {
                    metaBadges.push('<span class="badge">GraphQL</span>');
                  }
                  if (rm.insecureTls) metaBadges.push(`<span class="badge badge-warn">${esc(_t('跳过 TLS'))}</span>`);
                  return html`
                    <tr>
                      <td><strong>${rm.name}</strong></td>
                      <td><span class="badge ${rm.kind === 'mangaalpha' ? 'badge-accent' : ''}">${remoteAccountKindLabel(rm.kind)}</span></td>
                      <td class="cell-wrap"><code>${rm.baseUrl}</code></td>
                      <td>
                        <span>${remoteAuthModeLabel(rm.authMode)}</span>
                        ${rm.hasSecret ? rawHtml(`<span class="badge badge-success">${esc(_t('已存密钥'))}</span>`) : ''}
                      </td>
                      <td>${rawHtml(metaBadges.join(' '))}</td>
                      <td>${Number(rm.ratePerSecond || 6)}</td>
                      <td><div class="table-actions">
                        <button type="button" class="btn btn-sm" data-rm-test="${rm.id}">${_t('测试')}</button>
                        <button type="button" class="btn btn-sm" data-rm-edit="${rm.id}">${_t('编辑')}</button>
                        <button type="button" class="btn btn-sm" data-rm-del="${rm.id}">${_t('删除')}</button>
                      </div></td>
                    </tr>`;
                }).join('')}
              </tbody>
            </table></div>`}
      </div>`;
  }

  function bindRemoteAccountsCard(body, remoteAccounts, refreshSources) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    if (!body) return;
    const list = Array.isArray(remoteAccounts) ? remoteAccounts : [];
    const byID = new Map(list.map((item) => [item.id, item]));
    const addBtn = (body.querySelector && body.querySelector('#rm-add-btn')) || document.getElementById('rm-add-btn');
    if (addBtn) {
      addBtn.onclick = () => openRemoteAccountModal(null, () => {
        if (typeof refreshSources === 'function') void refreshSources();
      });
    }
    body.querySelectorAll('button[data-rm-test]').forEach((btn) => {
      btn.onclick = async () => {
        if (btn.disabled) return;
        const origText = btn.textContent;
        btn.disabled = true;
        btn.textContent = _t('探测中…');
        try {
          const res = await api('/admin/api/remote-accounts/test', {
            method: 'POST',
            body: { id: btn.getAttribute('data-rm-test') },
          });
          if (res && res.instanceId) {
            toast(_t('同族 MangaAlpha 连接正常（实例 {id}…）', { id: String(res.instanceId).slice(0, 8) }));
            if (typeof refreshSources === 'function') void refreshSources();
          } else {
            toast(_t('远端挂载源连接测试通过'));
          }
        } catch (err) {
          toast((err && err.message) || _t('远端挂载源连接测试失败'), 'error');
        } finally {
          if (btn.isConnected !== false) {
            btn.disabled = false;
            btn.textContent = origText;
          }
        }
      };
    });
    body.querySelectorAll('button[data-rm-edit]').forEach((btn) => {
      btn.onclick = () => {
        const acct = byID.get(btn.getAttribute('data-rm-edit'));
        if (!acct) return;
        openRemoteAccountModal(acct, () => {
          if (typeof refreshSources === 'function') void refreshSources();
        });
      };
    });
    body.querySelectorAll('button[data-rm-del]').forEach((btn) => {
      btn.onclick = async () => {
        if (btn.disabled) return;
        const confirmed = await confirmModal(_t('确认删除该远端挂载源账号？（若仍有书库使用该账号将拒绝删除）'), {
          title: _t('删除远端挂载源账号'),
          confirmText: _t('确认删除'),
        });
        if (!confirmed || !btn.isConnected || btn.disabled) return;
        const origText = btn.textContent;
        btn.disabled = true;
        btn.textContent = _t('删除中…');
        try {
          await api(`/admin/api/remote-accounts/${encodeURIComponent(btn.getAttribute('data-rm-del'))}`, { method: 'DELETE' });
          toast(_t('已删除远端挂载源账号'));
        } catch (err) {
          btn.disabled = false;
          btn.textContent = origText;
          toast((err && err.message) || _t('删除远端挂载源账号失败'), 'error');
          return;
        }
        if (!body.isConnected) return;
        if (typeof refreshSources === 'function') await refreshSources();
      };
    });
  }

  function openRemoteAccountModal(existing, onSaved) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const isEdit = Boolean(existing && existing.id);
    const initKind = isEdit ? String(existing.kind || 'mangaalpha') : 'mangaalpha';
    const initAuth = isEdit ? String(existing.authMode || (initKind === 'suwayomi' ? 'none' : 'api_key')) : 'api_key';
    const initRate = existing && existing.ratePerSecond ? existing.ratePerSecond : 6;
    openModal({
      title: isEdit ? _t('编辑远端挂载账号 · {name}', { name: existing.name }) : _t('新增远端挂载源账号'),
      maxWidth: '560px',
      bodyHTML: `
        <div class="grid-2">
          <div class="field">
            <label for="rm-name">${esc(_t('账号备注名称'))}</label>
            <input type="text" id="rm-name" placeholder="${esc(_t('例如：主站 MangaAlpha / 家用 Suwayomi'))}" value="${esc(existing ? existing.name : '')}">
          </div>
          <div class="field">
            <label for="rm-kind">${esc(_t('上游服务类型'))}</label>
            <select id="rm-kind"${isEdit ? ' disabled' : ''}>
              <option value="mangaalpha" ${initKind === 'mangaalpha' ? 'selected' : ''}>${esc(_t('同族 MangaAlpha'))}</option>
              <option value="suwayomi" ${initKind === 'suwayomi' ? 'selected' : ''}>Suwayomi</option>
            </select>
          </div>
        </div>
        <div class="field">
          <label for="rm-url">${esc(_t('上游服务器根地址 (Base URL)'))}</label>
          <input type="url" id="rm-url" placeholder="${esc(_t('https://upstream.example.com 或 http://nas.example.local:25600'))}" value="${esc(existing ? existing.baseUrl : '')}">
          <div class="field-hint" id="rm-url-hint">${_t('禁止指向本机自身实例或云元数据地址；保存或测试时会自动校验上游 {header} 防止自挂载与多跳环路。', { header: '<code>X-MA-Instance-ID</code>' })}</div>
        </div>
        <div class="grid-2">
          <div class="field">
            <label for="rm-auth-mode">${esc(_t('认证方式'))}</label>
            <select id="rm-auth-mode">
              <option value="api_key" ${initAuth === 'api_key' ? 'selected' : ''}>${esc(_t('API Key（推荐同族 MangaAlpha）'))}</option>
              <option value="basic" ${initAuth === 'basic' ? 'selected' : ''}>${esc(_t('HTTP Basic（用户名 + 密码）'))}</option>
              <option value="bearer" ${initAuth === 'bearer' ? 'selected' : ''}>Bearer Token</option>
              <option value="simple_login" ${initAuth === 'simple_login' ? 'selected' : ''}>${esc(_t('简单登录（Suwayomi）'))}</option>
              <option value="none" ${initAuth === 'none' ? 'selected' : ''}>${esc(_t('无认证（局域网开放实例）'))}</option>
            </select>
          </div>
          <div class="field">
            <label for="rm-rate">${esc(_t('请求限速（req/s，范围 0.5 ~ 60，默认 6）'))}</label>
            <input type="number" id="rm-rate" min="0.5" max="60" step="0.5" value="${initRate}">
          </div>
        </div>
        <div class="grid-2">
          <div class="field" id="rm-user-wrap">
            <label for="rm-user">${esc(_t('用户名'))}</label>
            <input type="text" id="rm-user" autocomplete="off" value="${esc(existing ? existing.username || '' : '')}" placeholder="${esc(_t('登录用户名'))}">
          </div>
          <div class="field" id="rm-secret-wrap">
            <label for="rm-secret">${esc(isEdit && existing.hasSecret ? _t('凭据密钥（API Key / 密码 / Token）（已保存，留空保留）') : _t('凭据密钥（API Key / 密码 / Token）'))}</label>
            <input type="password" id="rm-secret" autocomplete="off" value="" placeholder="${esc(isEdit && existing.hasSecret ? _t('留空保持已存密钥') : _t('输入 API Key、密码或 Token'))}">
            ${isEdit && existing.hasSecret ? `
              <label class="check-row" style="margin-top:6px">
                <input type="checkbox" id="rm-clear-secret">
                <span>${esc(_t('清空已保存密钥'))}</span>
              </label>` : ''}
          </div>
        </div>
        <div class="field">
          <label class="check-row">
            <input type="checkbox" id="rm-insecure" ${existing && existing.insecureTls ? 'checked' : ''}>
            <span>${esc(_t('跳过 TLS 证书校验（局域网自签名 HTTPS 可选）'))}</span>
          </label>
        </div>
        <div id="rm-test-result" class="field-hint" style="display:none;margin-top:8px"></div>
      `,
      footHTML: `
        <button type="button" class="btn" id="rm-modal-test">${esc(_t('测试连接'))}</button>
        <button type="button" class="btn btn-primary" id="rm-modal-save">${esc(_t('保存'))}</button>
      `,
      onMount: () => {
        const kindSel = document.getElementById('rm-kind');
        const urlInput = document.getElementById('rm-url');
        const authSel = document.getElementById('rm-auth-mode');
        const userWrap = document.getElementById('rm-user-wrap');
        const secretWrap = document.getElementById('rm-secret-wrap');
        const secretInput = document.getElementById('rm-secret');
        const clearSecretCb = document.getElementById('rm-clear-secret');
        const urlHint = document.getElementById('rm-url-hint');
        const testResultEl = document.getElementById('rm-test-result');
        let probedInstanceID = isEdit ? String(existing.remoteInstanceId || '') : '';

        const clearProbeState = () => {
          probedInstanceID = '';
          if (testResultEl) {
            testResultEl.style.display = 'none';
            testResultEl.textContent = '';
          }
        };

        const syncVisibility = () => {
          const kind = kindSel ? kindSel.value : initKind;
          const simpleOpt = authSel && authSel.querySelector ? authSel.querySelector('option[value="simple_login"]') : null;
          if (simpleOpt) {
            const allowSimple = kind === 'suwayomi';
            simpleOpt.hidden = !allowSimple;
            simpleOpt.disabled = !allowSimple;
          }
          if (kind === 'mangaalpha' && authSel && authSel.value === 'simple_login') {
            authSel.value = 'api_key';
          }
          const auth = authSel ? authSel.value : initAuth;
          if (userWrap) userWrap.style.display = (auth === 'basic' || auth === 'simple_login') ? '' : 'none';
          if (secretWrap) secretWrap.style.display = auth === 'none' ? 'none' : '';
          if (urlHint) {
            urlHint.innerHTML = kind === 'suwayomi'
              ? _t('填写 Suwayomi 服务器地址（如 {example}），测试连接将探测 {endpoint}。', { example: '<code>http://nas.example.local:4567</code>', endpoint: '<code>/api/graphql</code>' })
              : _t('禁止指向本机自身实例或云元数据地址；测试连接将探测 {endpoint} 并锁定上游实例 ID 防环路。', { endpoint: '<code>/api/v1/instance-identity</code>' });
          }
        };
        syncVisibility();
        if (urlInput) {
          urlInput.oninput = clearProbeState;
        }
        if (kindSel) {
          kindSel.onchange = () => {
            if (!isEdit && authSel) {
              authSel.value = kindSel.value === 'suwayomi' ? 'none' : 'api_key';
            }
            clearProbeState();
            syncVisibility();
          };
        }
        if (authSel) authSel.onchange = syncVisibility;
        if (secretInput && clearSecretCb) {
          secretInput.oninput = () => { if (secretInput.value) clearSecretCb.checked = false; };
          clearSecretCb.onchange = () => { if (clearSecretCb.checked) secretInput.value = ''; };
        }

        const readForm = () => {
          const kind = kindSel ? kindSel.value : initKind;
          const authMode = authSel ? authSel.value : initAuth;
          const rateRaw = parseFloat(document.getElementById('rm-rate')?.value || '6');
          const clearSecret = Boolean(clearSecretCb && clearSecretCb.checked);
          return {
            name: String(document.getElementById('rm-name')?.value || '').trim(),
            kind,
            baseUrl: String(document.getElementById('rm-url')?.value || '').trim(),
            authMode,
            username: String(document.getElementById('rm-user')?.value || '').trim(),
            secret: clearSecret ? '' : String(secretInput?.value || ''),
            clearSecret,
            insecureTls: Boolean(document.getElementById('rm-insecure')?.checked),
            ratePerSecond: Number.isFinite(rateRaw) ? rateRaw : 6,
            remoteInstanceId: kind === 'mangaalpha' ? probedInstanceID : '',
          };
        };

        const testBtn = document.getElementById('rm-modal-test');
        if (testBtn) {
          testBtn.onclick = async () => {
            if (testBtn.disabled) return;
            const payload = readForm();
            if (!payload.baseUrl) { toast(_t('请先输入上游服务器根地址'), 'error'); return; }
            if (payload.kind === 'mangaalpha' && payload.authMode === 'simple_login') {
              toast(_t('同族 MangaAlpha 不支持简单登录认证，请改用 API Key / HTTP Basic / Bearer Token'), 'error');
              return;
            }
            const testBody = {
              kind: payload.kind,
              baseUrl: payload.baseUrl,
              authMode: payload.authMode,
              username: payload.username,
              secret: payload.secret,
              clearSecret: payload.clearSecret,
              insecureTls: payload.insecureTls,
              ratePerSecond: payload.ratePerSecond,
            };
            if (isEdit) testBody.id = existing.id;
            const origText = testBtn.textContent;
            testBtn.disabled = true;
            testBtn.textContent = _t('探测中…');
            try {
              const res = await api('/admin/api/remote-accounts/test', { method: 'POST', body: testBody });
              if (res && res.instanceId) probedInstanceID = String(res.instanceId);
              if (testResultEl) {
                testResultEl.style.display = '';
                testResultEl.style.color = 'var(--success)';
                testResultEl.textContent = res && res.instanceId
                  ? _t('连接通过 · 上游实例 ID：{id}', { id: res.instanceId })
                  : _t('连接测试通过');
              }
              toast(_t('远端挂载源连接测试通过'));
            } catch (err) {
              if (testResultEl) {
                testResultEl.style.display = '';
                testResultEl.style.color = 'var(--danger)';
                testResultEl.textContent = (err && err.message) || _t('连接测试失败');
              }
              toast((err && err.message) || _t('连接测试失败'), 'error');
            } finally {
              if (testBtn.isConnected !== false) {
                testBtn.disabled = false;
                testBtn.textContent = origText;
              }
            }
          };
        }

        const saveBtn = document.getElementById('rm-modal-save');
        if (saveBtn) {
          saveBtn.onclick = async () => {
            if (saveBtn.disabled) return;
            const payload = readForm();
            if (!payload.name) { toast(_t('请输入账号备注名称'), 'error'); return; }
            if (!payload.baseUrl) { toast(_t('请输入上游服务器根地址'), 'error'); return; }
            if (payload.kind === 'mangaalpha' && payload.authMode === 'simple_login') {
              toast(_t('同族 MangaAlpha 不支持简单登录认证，请改用 API Key / HTTP Basic / Bearer Token'), 'error');
              return;
            }
            if (!(payload.ratePerSecond > 0 && payload.ratePerSecond <= 60)) {
              toast(_t('请求限速需在 0.5 ~ 60 req/s 之间'), 'error');
              return;
            }
            saveBtn.disabled = true;
            try {
              if (isEdit) {
                await api(`/admin/api/remote-accounts/${encodeURIComponent(existing.id)}`, { method: 'PUT', body: payload });
              } else {
                await api('/admin/api/remote-accounts', { method: 'POST', body: payload });
              }
              toast(_t('远端挂载源账号已保存'));
              closeModal();
              if (typeof onSaved === 'function') onSaved();
            } catch (err) {
              saveBtn.disabled = false;
              toast((err && err.message) || _t('保存远端挂载源账号失败'), 'error');
            }
          };
        }
      },
    });
  }

  let remoteMountTargetLoadSeq = 0;

  function formatRemoteTargetOptionLabel(target) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    if (!target || typeof target !== 'object') return '';
    const id = String(target.id || '').trim();
    const name = String(target.name || id).trim() || id;
    const seriesCount = Number(target.seriesCount || 0);
    const bookCount = Number(target.bookCount || 0);
    if (String(target.kind || '').trim().toLowerCase() === 'mangaalpha' || bookCount > 0) {
      return _t('{name} ({series} 系列 / {books} 册)', { name, series: seriesCount, books: bookCount });
    }
    if (seriesCount > 0) {
      return _t('{name} ({series} 系列)', { name, series: seriesCount });
    }
    return id && id !== name ? `${name} (${id})` : name;
  }

  function resetRemoteMountTargetSelect(placeholderText) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const targetSel = document.getElementById('nl-rm-target-select');
    const statusEl = document.getElementById('nl-rm-targets-status');
    const hint = placeholderText || _t('点击「加载上游书库/分类」或手动输入');
    if (targetSel) {
      targetSel.innerHTML = `<option value="">${esc(hint)}</option>`;
      targetSel.value = '';
    }
    if (statusEl) {
      statusEl.style.display = 'none';
      statusEl.textContent = '';
      statusEl.style.color = '';
    }
  }

  async function loadRemoteMountTargets(opts) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const explicit = Boolean(opts && opts.explicit);
    const acctSel = document.getElementById('nl-rm-account');
    const targetSel = document.getElementById('nl-rm-target-select');
    const loadBtn = document.getElementById('nl-rm-load-targets-btn');
    const targetInput = document.getElementById('nl-rm-target');
    const statusEl = document.getElementById('nl-rm-targets-status');
    const accountID = String(acctSel && acctSel.value ? acctSel.value : '').trim();
    if (!accountID) {
      resetRemoteMountTargetSelect(_t('请先选择远端挂载账号'));
      if (explicit && typeof toast === 'function') toast(_t('请先选择远端挂载账号'), 'error');
      return;
    }
    if (typeof api !== 'function') return;

    remoteMountTargetLoadSeq += 1;
    const seq = remoteMountTargetLoadSeq;
    const origText = loadBtn ? loadBtn.textContent : _t('加载上游书库/分类');
    if (loadBtn) {
      loadBtn.disabled = true;
      loadBtn.textContent = _t('加载中…');
    }
    if (statusEl) {
      statusEl.style.display = '';
      statusEl.style.color = '';
      statusEl.textContent = _t('正在加载上游书库/分类列表…');
    }
    try {
      const res = await api(`/admin/api/remote-accounts/${encodeURIComponent(accountID)}/targets`);
      if (seq !== remoteMountTargetLoadSeq) return;
      if (acctSel && String(acctSel.value || '').trim() !== accountID) return;
      if (targetSel && targetSel.isConnected === false) return;

      const targets = Array.isArray(res && res.targets) ? res.targets : [];
      if (targets.length === 0) {
        if (targetSel) {
          targetSel.innerHTML = `<option value="">${esc(_t('未发现可挂载目标（仍可手动输入）'))}</option>`;
          targetSel.value = '';
        }
        if (statusEl) {
          statusEl.style.display = '';
          statusEl.style.color = '';
          statusEl.textContent = _t('上游未返回可挂载的书库或分类，可直接在下方手动输入目标标识。');
        }
        if (explicit && typeof toast === 'function') {
          toast(_t('上游未返回可挂载的书库或分类，可手动输入目标标识'), 'error');
        }
        return;
      }

      if (targetSel) {
        const optionRows = targets.map((t) => `<option value="${esc(t.id)}">${esc(formatRemoteTargetOptionLabel(t))}</option>`).join('');
        targetSel.innerHTML = `<option value="">${esc(_t('选择上游书库 / 分类（共 {count} 项）', { count: targets.length }))}</option>${optionRows}`;
        const curVal = String(targetInput && targetInput.value ? targetInput.value : '').trim();
        if (curVal && targets.some((t) => t && String(t.id) === curVal)) {
          targetSel.value = curVal;
        } else if (!curVal) {
          const firstID = String(targets[0].id || '').trim();
          targetSel.value = firstID;
          if (targetInput && firstID) targetInput.value = firstID;
        } else {
          targetSel.value = '';
        }
      }
      if (statusEl) {
        statusEl.style.display = '';
        statusEl.style.color = 'var(--success)';
        statusEl.textContent = _t('已加载 {count} 个上游目标，选择后将自动填入目标标识（仍支持手动修改）。', { count: targets.length });
      }
    } catch (err) {
      if (seq !== remoteMountTargetLoadSeq) return;
      if (targetSel && targetSel.isConnected === false) return;
      const msg = (err && err.message) || _t('加载上游书库/分类失败');
      if (targetSel) {
        targetSel.innerHTML = `<option value="">${esc(_t('加载失败，可重试或手动输入'))}</option>`;
        targetSel.value = '';
      }
      if (statusEl) {
        statusEl.style.display = '';
        statusEl.style.color = 'var(--danger)';
        statusEl.textContent = msg;
      }
      if (typeof toast === 'function') toast(msg, 'error');
    } finally {
      if (seq === remoteMountTargetLoadSeq && loadBtn && loadBtn.isConnected !== false) {
        loadBtn.disabled = false;
        loadBtn.textContent = origText;
      }
    }
  }

  function renderCreateLibraryRemoteMountBoxHTML(remoteAccounts) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const list = Array.isArray(remoteAccounts) ? remoteAccounts : [];
    const maOptions = list
      .filter((a) => a && a.kind === 'mangaalpha')
      .map((a) => `<option value="${esc(a.id)}">${esc(a.name)} (${esc(a.baseUrl)})</option>`)
      .join('');
    return `
      <div id="nl-remote-mount-box" style="display:none">
        <div class="grid-2">
          <div class="field">
            <label for="nl-rm-account">${esc(_t('选择远端挂载账号'))}</label>
            <select id="nl-rm-account">${maOptions || `<option value="">${esc(_t('请先在「存储源」中添加对应远端账号'))}</option>`}</select>
          </div>
          <div class="field">
            <label for="nl-rm-target-select">${esc(_t('上游书库 / 分类选择'))}</label>
            <div style="display:flex;gap:8px;align-items:center;flex-wrap:wrap">
              <select id="nl-rm-target-select" style="flex:1 1 160px;min-width:0">
                <option value="">${esc(_t('点击「加载上游书库/分类」或手动输入'))}</option>
              </select>
              <button type="button" class="btn btn-sm" id="nl-rm-load-targets-btn" style="flex:0 0 auto">${esc(_t('加载上游书库/分类'))}</button>
            </div>
          </div>
        </div>
        <div class="field">
          <label for="nl-rm-target">${esc(_t('上游目标标识 (remoteTargetId)'))}</label>
          <input type="text" id="nl-rm-target" placeholder="${esc(_t('上游书库 ID（或 Suwayomi 分类如 category:1 / all）'))}">
          <div class="field-hint" id="nl-rm-targets-status" style="display:none"></div>
        </div>
        <div class="field-hint" id="nl-rm-target-hint" style="margin-bottom:10px">${esc(_t('填写上游 MangaAlpha 书库公开 ID（需上游账号具备该库的「允许远端挂载」权限）。远端虚拟挂载库不持有物理归档文件，已自动关闭 Rclone Crypt 与实时目录监听。'))}</div>
      </div>`;
  }

  function syncCreateLibraryRemoteMountUI(providerType, remoteAccounts, nlWatchCtl = null) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const isRM = providerType === 'remote_ma' || providerType === 'suwayomi';
    const box = document.getElementById('nl-remote-mount-box');
    if (box) box.style.display = isRM ? '' : 'none';
    remoteMountTargetLoadSeq += 1;

    const cryptWrap = document.getElementById('nl-crypt-wrap');
    const oneshotWrap = document.getElementById('nl-oneshot-wrap');
    const oneshotsDirWrap = document.getElementById('nl-oneshots-dir-wrap');

    if (isRM) {
      const wantKind = providerType === 'remote_ma' ? 'mangaalpha' : 'suwayomi';
      const list = (Array.isArray(remoteAccounts) ? remoteAccounts : []).filter((a) => a && a.kind === wantKind);
      const acctSel = document.getElementById('nl-rm-account');
      if (acctSel) {
        acctSel.innerHTML = list.length > 0
          ? list.map((a) => `<option value="${esc(a.id)}">${esc(a.name)} (${esc(a.baseUrl)})</option>`).join('')
          : `<option value="">${esc(wantKind === 'mangaalpha' ? _t('请先在「存储源」中添加同族 MangaAlpha 账号') : _t('请先在「存储源」中添加 Suwayomi 账号'))}</option>`;
        if (list.length > 0) acctSel.value = list[0].id;
        else acctSel.value = '';
      }
      resetRemoteMountTargetSelect(list.length > 0 ? _t('点击「加载上游书库/分类」或手动输入') : _t('请先添加对应远端账号'));
      const targetInput = document.getElementById('nl-rm-target');
      const targetSel = document.getElementById('nl-rm-target-select');
      const loadBtn = document.getElementById('nl-rm-load-targets-btn');
      if (loadBtn) {
        loadBtn.disabled = list.length === 0;
        loadBtn.textContent = _t('加载上游书库/分类');
        loadBtn.onclick = () => { void loadRemoteMountTargets({ explicit: true }); };
      }
      if (targetSel) {
        targetSel.onchange = () => {
          const picked = String(targetSel.value || '').trim();
          if (picked && targetInput) targetInput.value = picked;
        };
      }
      if (acctSel) {
        acctSel.onchange = () => {
          remoteMountTargetLoadSeq += 1;
          resetRemoteMountTargetSelect(_t('点击「加载上游书库/分类」或手动输入'));
          if (String(acctSel.value || '').trim()) {
            void loadRemoteMountTargets({ explicit: false });
          }
        };
      }
      const targetHint = document.getElementById('nl-rm-target-hint');
      if (targetInput) {
        targetInput.placeholder = wantKind === 'suwayomi'
          ? _t('all（全部在库漫画）或 category:<分类ID>')
          : _t('上游 MangaAlpha 书库公开 ID');
        if (wantKind === 'suwayomi' && !String(targetInput.value || '').trim()) {
          targetInput.value = 'all';
        } else if (wantKind === 'mangaalpha' && String(targetInput.value || '').trim() === 'all') {
          targetInput.value = '';
        }
      }
      if (targetHint) {
        targetHint.textContent = wantKind === 'suwayomi'
          ? _t('填写 all 挂载全部在库漫画，或填写 category:<ID> 挂载指定 Suwayomi 分类。远端虚拟挂载库已自动关闭 Rclone Crypt、One-Shot 重组与实时目录监听。')
          : _t('填写上游 MangaAlpha 书库公开 ID（需上游账号具备该库的「允许远端挂载」权限）。远端虚拟挂载库已自动关闭 Rclone Crypt、One-Shot 重组与实时目录监听。');
      }

      // Hard UI linkage: hide & clear Rclone Crypt, local Watch, and One-Shot regroup controls.
      if (cryptWrap) cryptWrap.style.display = 'none';
      if (oneshotWrap) oneshotWrap.style.display = 'none';
      if (oneshotsDirWrap) oneshotsDirWrap.style.display = 'none';
      const cryptEnabled = document.getElementById('nl-crypt-enabled');
      if (cryptEnabled) cryptEnabled.checked = false;
      const cryptFields = document.getElementById('nl-crypt-fields');
      if (cryptFields) cryptFields.style.display = 'none';
      const cryptDetails = document.getElementById('nl-crypt-details');
      if (cryptDetails) cryptDetails.open = false;
      const cryptPw = document.getElementById('nl-crypt-pw');
      if (cryptPw) cryptPw.value = '';
      const cryptPw2 = document.getElementById('nl-crypt-pw2');
      if (cryptPw2) cryptPw2.value = '';
      const cryptClearPw2 = document.getElementById('nl-crypt-clear-pw2');
      if (cryptClearPw2) cryptClearPw2.checked = false;
      const cryptObscured = document.getElementById('nl-crypt-obscured');
      if (cryptObscured) cryptObscured.checked = false;
      const watchEnabled = document.getElementById('nl-watch-enabled');
      if (watchEnabled) watchEnabled.checked = false;
      if (nlWatchCtl) {
        if (typeof nlWatchCtl.cancel === 'function') nlWatchCtl.cancel();
        if (typeof nlWatchCtl.setCryptBlocked === 'function') nlWatchCtl.setCryptBlocked(false);
      }
      const oneshotCb = document.getElementById('nl-oneshot');
      if (oneshotCb) oneshotCb.checked = false;
      const oneshotsDir = document.getElementById('nl-oneshots-dir');
      if (oneshotsDir) oneshotsDir.value = '';
      const coverHint = document.getElementById('nl-cover-policy-hint');
      if (coverHint) {
        coverHint.textContent = _t('远端挂载书库封面按需走上游代理缓存，不会对虚拟章节执行全库批量拆包。');
      }
    } else if (providerType !== 'union') {
      if (cryptWrap) cryptWrap.style.display = '';
      if (oneshotWrap) oneshotWrap.style.display = '';
      if (oneshotsDirWrap) oneshotsDirWrap.style.display = '';
    }
  }

  function applyCreateLibraryRemoteMountPayload(providerType, payload) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k)));
    const accountID = String(document.getElementById('nl-rm-account')?.value || '').trim();
    const targetID = String(document.getElementById('nl-rm-target')?.value || '').trim();
    if (!accountID) {
      toast(_t('请先选择远端挂载账号'), 'error');
      return false;
    }
    if (!targetID) {
      toast(providerType === 'suwayomi' ? _t('请输入 Suwayomi 挂载目标（如 all 或 category:1）') : _t('请输入上游 MangaAlpha 书库公开 ID'), 'error');
      return false;
    }
    payload.remoteAccountId = accountID;
    payload.remoteTargetId = targetID;
    payload.oneShot = false;
    payload.watchEnabled = false;
    delete payload.oneshotsDirectory;
    delete payload.crypt;
    return true;
  }

  // <shard-exports>
  Object.assign(MA.admin, {
    renderRemoteAccountsCardHTML, bindRemoteAccountsCard,
    renderCreateLibraryRemoteMountBoxHTML, syncCreateLibraryRemoteMountUI,
    applyCreateLibraryRemoteMountPayload,
  });
  // </shard-exports>
})(window.__MA_INTERNAL__);
