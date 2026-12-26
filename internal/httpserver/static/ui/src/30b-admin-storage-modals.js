/** @param {MangaAlphaInternal} MA */
(function (MA) {
  'use strict';

  // <shard-imports>
  const { state } = MA;
  const {
    WEEKDAY_NAMES, api, applySweepWatchChanges, bindLocalWatchField, closeModal,
    confirmModal, esc, getModalSignal, isRemoteMountProvider, mountSweepWatchProbe,
    navigate, openModal, providerLabel, renderLocalWatchFieldHTML, toast,
  } = MA.core;
  const { bumpCoverVersion } = MA.shelf;
  /** @type {MAAdminNamespace['openLibraryChainModal']} */
  const openLibraryChainModal = (...args) => MA.admin.openLibraryChainModal(...args);
  // </shard-imports>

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
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/^[^\u0004]*\u0004/, '').replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k).replace(/^[^\u0004]*\u0004/, '')));
    const enabledLibs = allLibs.filter((l) => l.enabled);
    const isRMProvider = (p) => (typeof isRemoteMountProvider === 'function' ? isRemoteMountProvider(p) : (p === 'remote_ma' || p === 'suwayomi'));
    const eligibleForNewUnion = allLibs.filter((l) => l.providerType !== 'union' && !l.unionParentId && !isRMProvider(l.providerType));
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
      { id: 'bangumi', name: _t('内置 Bangumi 源'), kind: 'bangumi_archive', ready: Boolean(extOverview?.archive?.ready), enabled: true },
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
        ${hasLocal ? `<div class="field"><label class="check-row"><input type="checkbox" id="${prefix}-local" ${extractLocal ? 'checked' : ''}><span>${esc(_t('本地库未匹配提取封面（全量处理，零网盘风控）'))}</span></label></div>` : ''}
        ${hasRemote ? `<div class="field">
          <label class="check-row"><input type="checkbox" id="${prefix}-remote" ${extractRemote ? 'checked' : ''}><span>${esc(_t('网络库未匹配提取封面'))}</span></label>
          <div id="${prefix}-remote-limit-wrap" style="margin:6px 0 0 24px;display:${extractRemote ? 'flex' : 'none'};align-items:center;gap:10px;flex-wrap:wrap">
            <label for="${prefix}-remote-limit" style="font-size:12.5px;color:var(--text-secondary);margin:0">${esc(_t('单次上限'))}</label>
            <input type="number" id="${prefix}-remote-limit" min="1" max="10000" value="${numLimit}" style="max-width:120px" ${isUnlim ? 'disabled' : ''}>
            <label class="check-row" style="margin:0"><input type="checkbox" id="${prefix}-remote-unlimited" ${isUnlim ? 'checked' : ''}><span>${esc(_t('不限数量（大库远程拆包可能触发网盘风控）'))}</span></label>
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
            toast(_t('网络库提取封面上限需为 1 ~ 10000 的整数'), 'error');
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
      if (libs.some((l) => isRMProvider(l.providerType))) return false;
      return !libs.map((l) => oneshotRule(l)).some((r, _, arr) => !sameOneshotRule(r, arr[0]));
    };
    const firstUnionPhysical = (ids) => ids.map((id) => libByID.get(id)).find((l) => l && !isRMProvider(l.providerType)) || libByID.get(ids[0]);
    const sameOneshotFields = (a, b) => a.oneShot === b.oneShot && a.oneshotsDirectory === b.oneshotsDirectory;
    const oneshotBadges = (lib, showStandard = false) => {
      const { oneShot, oneshotsDirectory } = oneshotRule(lib);
      return `${oneShot ? `<span class="badge badge-accent">${esc(_t('全库单篇'))}</span>` : ''}
        ${oneshotsDirectory ? `<span class="badge badge-accent">${esc(_t('单篇目录：{dir}', { dir: oneshotsDirectory }))}</span>` : ''}
        ${showStandard && !oneShot && !oneshotsDirectory ? `<span class="badge">${esc(_t('标准连载'))}</span>` : ''}`;
    };
    const oneshotFields = (prefix, lib) => {
      const disabled = lib.unionParentId ? 'disabled' : '';
      return `
        <div class="field"><label class="check-row">
          <input type="checkbox" id="${prefix}-oneshot" ${lib.oneShot ? 'checked' : ''} ${disabled}>
          <span>${esc(_t('One-Shots 单本漫画库模式'))}</span>
        </label></div>
        <div class="field">
          <div class="field-label-row">
            <label for="${prefix}-oneshots-dir">${esc(_t('单篇目录名 (oneshotsDirectory，可选)'))}</label>
            <button type="button" class="btn btn-sm" id="${prefix}-oneshots-fill" ${disabled}>${esc(_t('填入 _oneshots'))}</button>
          </div>
          <input type="text" id="${prefix}-oneshots-dir" value="${esc(lib.oneshotsDirectory || '')}" placeholder="${esc(_t('留空表示不启用；例如：_oneshots'))}" ${disabled}>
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
        if (!save.disabled) save.textContent = sameOneshotFields(original, getRule()) ? defaultLabel : _t('保存并重新分组…');
        hint.textContent = lib.unionParentId
          ? _t('由所属联合库统一管理，请在联合库编辑中修改')
          : (checkbox.checked
            ? _t('全库所有压缩包已作为单篇处理，单篇目录名可留空。修改后将自动在本地重新分组（无需重扫存储源）。')
            : _t('该子目录下的漫画文件将独立识别为单篇。修改后将自动在本地重新分组（无需重扫存储源）。'));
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
        toast(_t('{label}已更新，历史数据需要手动扫描一次以完成重新分组', { label }));
      } else if (res?.regrouped) {
        const moved = Number(res.regroupMovedBooks || 0);
        toast(moved > 0
          ? _t('{label}已更新并在本地完成重新分组（移动 {moved} 册），无需重扫存储源', { label, moved })
          : _t('{label}已更新并在本地完成重新分组，无需重扫存储源', { label }));
      } else {
        toast(defaultMessage);
      }
    };
    const renderUnionPicker = (containerEl, candidates, selectedIDs, onChange) => {
      if (!containerEl) return;
      const byID = new Map(candidates.map((c) => [c.id, c]));
      const cleanSelected = selectedIDs.filter((id) => byID.has(id));
      const ordered = [
        ...cleanSelected.map((id) => ({ lib: byID.get(id), checked: true })),
        ...candidates.filter((c) => !cleanSelected.includes(c.id)).map((c) => ({ lib: c, checked: false })),
      ];
      const activeIdx = (id) => cleanSelected.indexOf(id);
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
                <button type="button" class="btn btn-sm" data-upick-move="${esc(lib.id)}" data-dir="1" ${idx === cleanSelected.length - 1 ? 'disabled' : ''}>↓</button>
              </div>` : ''}
          </div>`;
      }).join('');
      containerEl.querySelectorAll('input[data-upick-id]').forEach((cb) => {
        cb.onchange = () => {
          const id = cb.getAttribute('data-upick-id');
          let next = cleanSelected.slice();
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
          const idx = cleanSelected.indexOf(id);
          const swap = idx + dir;
          if (idx < 0 || swap < 0 || swap >= cleanSelected.length) return;
          const next = cleanSelected.slice();
          [next[idx], next[swap]] = [next[swap], next[idx]];
          onChange(next);
        };
      });
    };

    let sweeping = false;
    const submitSweep = async (payload, useSavedPrefix = false) => {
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
          if (started > 0) {
            parts.push(useSavedPrefix
              ? _t('已按记住的偏好启动 {count} 个书库扫库', { count: started })
              : _t('已启动 {count} 个书库扫库', { count: started }));
          }
          if (queued > 0) parts.push(_t('{count} 个已在队列或运行中', { count: queued }));
          if (failed > 0) parts.push(_t('失败 {count} 个', { count: failed }));
          toast(parts.join(_t('，')), failed > 0 ? 'error' : 'ok');
          if (navigateOnTaskStart) navigate('/admin?tab=jobs&section=pipelines');
          else onMutated({ kind: 'sweep', res });
          return true;
        }
        toast(failed > 0 ? _t('扫库启动失败（{failed} 个）', { failed }) : _t('扫库启动失败'), 'error');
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
        title: isSingle ? _t('扫库选项 · {name}', { name: singleLib.name }) : _t('批量扫库选项（已选 {count} 个书库）', { count: targetLibs.length }),
        maxWidth: unionTargets.length > 0 ? '580px' : '520px',
        bodyHTML: `
          <p style="margin:0 0 12px;font-size:12.5px;color:var(--text-secondary);line-height:1.6">
            ${esc(_t('依次执行：扫描书库 → 纯离线增量刮削 → 按下方勾选补提取未匹配封面。'))}
            ${subTargets.length > 0 ? `<br>${esc(_t('其中 {count} 个联合子库将直接扫描并自动刷新所属联合库。', { count: subTargets.length }))}` : ''}
          </p>
          ${unionTargets.map((uLib) => {
            const defMembers = defaultSweepMembers(uLib);
            return `
              <div class="field" data-sweep-union-box="${esc(uLib.id)}">
                <label>${esc(unionTargets.length > 1 ? _t('联合库「{name}」需扫描的物理子库', { name: uLib.name }) : _t('本次扫库需要扫描的物理子库（未勾选时将直接刷新联合库）'))}</label>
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
              <span>${esc(_t('记住选择（下次点「扫库」直接按此配置执行，可在书库「{action}」中随时修改）', { action: isSingle && singleLib.providerType === 'union' ? _t('编辑层级') : _t('编辑') }))}</span>
            </label>
          </div>
        `,
        footHTML: `<button type="button" class="btn btn-primary" id="sweep-start-btn">${esc(_t('开始扫库'))}</button>`,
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
                toast((err && err.message) || _t('保存文件实时监控设置失败'), 'error');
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
            }, false);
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
        await submitSweep({ libraryIds: enabledTargets.map((l) => l.id), useSaved: true }, topTargets.length > 0);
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
        title: _t('定时任务 · {name}', { name: lib.name }),
        maxWidth: '520px',
        bodyHTML: `
          <p style="margin:0 0 12px;font-size:12.5px;color:var(--text-muted)">
            ${esc(isSub
              ? _t('按服务器本机时区（{tz}）触发。该库为联合库子库：定时扫库成功后自动刷新所属联合库。', { tz: serverTZ || 'Local' })
              : _t('按服务器本机时区（{tz}）触发。若未准备可用的离线元数据索引库，将自动跳过元数据刮削；任一扫库失败则中止后续步骤。', { tz: serverTZ || 'Local' }))}
          </p>
          <div class="field"><label class="check-row"><input type="checkbox" id="sch-enabled" ${existing.enabled ? 'checked' : ''}><span>${esc(_t('启用定时任务'))}</span></label></div>
          <div class="grid-2">
            <div class="field"><label>${esc(_t('执行频率'))}</label><select id="sch-freq">
              <option value="daily" ${existing.frequency !== 'weekly' ? 'selected' : ''}>${esc(_t('每日固定时间'))}</option>
              <option value="weekly" ${existing.frequency === 'weekly' ? 'selected' : ''}>${esc(_t('每周固定时间'))}</option>
            </select></div>
            <div class="field"><label>${esc(_t('触发时间（24 小时制）'))}</label><input type="time" id="sch-time" value="${esc(existing.timeOfDay || '03:00')}" required></div>
          </div>
          <div class="field" id="sch-weekday-wrap" style="${existing.frequency === 'weekly' ? '' : 'display:none'}">
            <label>${esc(_t('每周触发星期'))}</label><select id="sch-weekday">
              ${WEEKDAY_NAMES.map((name, idx) => `<option value="${idx}" ${Number(existing.weekday) === idx ? 'selected' : ''}>${esc(_t(name))}</option>`).join('')}
            </select>
          </div>
          ${isUnion ? `<div class="field"><label>${esc(_t('定时触发前需要扫描的子库（可只勾选最上层本地/SMB 库）'))}</label><div class="union-layer-list">
            ${(lib.unionLayers || []).map((ly, idx) => `<label class="union-layer-item" style="cursor:pointer;justify-content:flex-start">
              <input type="checkbox" class="sch-member-cb" value="${esc(ly.memberLibraryId)}" ${(existing.scanMemberLibraryIds || []).includes(ly.memberLibraryId) ? 'checked' : ''}>
              <span><strong>#${idx + 1}</strong> ${esc(ly.memberLibraryName)}</span>
              <span class="badge">${esc(providerLabel(ly.providerType, ly.webdavAccountName || ly.gdriveAccountName || ly.remoteAccountName || ''))}</span>
            </label>`).join('')}
          </div></div>` : ''}
          ${!isSub ? `<div class="field"><label class="check-row"><input type="checkbox" id="sch-bgm" ${existing.autoBangumi !== false ? 'checked' : ''}><span>${esc(_t('扫库成功后自动执行元数据刮削（增量匹配新作品）'))}</span></label></div>
            ${!isVirtualOnly ? `<div class="field"><label>${esc(_t('未匹配元数据且缺封面作品的自动补封面上限（默认 0 = 不自动补封面）'))}</label>
              <div style="display:flex;align-items:center;gap:10px;flex-wrap:wrap">
                <input type="number" id="sch-cover-limit" min="0" max="10000" value="${existing.autoCoverLimit < 0 ? 0 : Number(existing.autoCoverLimit || 0)}" style="max-width:140px" ${existing.autoCoverLimit === -1 ? 'disabled' : ''}>
                ${allowUnlimitedCover ? `<label class="check-row" style="margin:0"><input type="checkbox" id="sch-cover-unlimited" ${existing.autoCoverLimit === -1 ? 'checked' : ''}><span>${esc(_t('不限数量'))}</span></label>` : ''}
              </div>
            </div>` : ''}` : ''}
        `,
        footHTML: `${!isSub ? `<button type="button" class="btn" id="sch-run">${esc(_t('手动运行'))}</button>` : ''}<button type="button" class="btn btn-primary" id="sch-save">${esc(_t('保存定时配置'))}</button>`,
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
                toast(_t('定时任务配置已保存'));
              }
              if (run) {
                await api('/admin/api/pipelines', { method: 'POST', body: { libraryId: libID }, headers });
                if (!isCurrent()) return;
                toast(_t('任务已启动'));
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
        <label for="${prefix}-cover-policy">${esc(_t('封面优先级'))}</label>
        <select id="${prefix}-cover-policy">
          <option value="" ${val === '' ? 'selected' : ''}>${esc(_t('跟随全局默认'))}</option>
          <option value="metadata_first" ${val === 'metadata_first' ? 'selected' : ''}>${esc(_t('元数据封面优先'))}</option>
          <option value="local_first" ${val === 'local_first' ? 'selected' : ''}>${esc(_t('本地封面优先'))}</option>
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
      const candidates = allLibs.filter((x) => x.providerType !== 'union' && !isRMProvider(x.providerType) && (!x.unionParentId || x.unionParentId === libID));
      const candidateIDs = new Set(candidates.map((c) => c.id));
      let selected = (lib.unionLayers || []).map((ly) => ly.memberLibraryId).filter((id) => candidateIDs.has(id));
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
        title: _t('编辑联合库 · {name}', { name: lib.name }),
        maxWidth: '540px',
        bodyHTML: `
          <div class="field"><label>${esc(_t('联合库名称'))}</label><input type="text" id="eu-name" value="${esc(lib.name)}"></div>
          <div class="field"><label class="check-row"><input type="checkbox" id="eu-hidden" ${!lib.enabled ? 'checked' : ''}><span>${esc(_t('隐藏此联合库'))}</span></label></div>
          ${coverPolicyFieldHTML('eu', origCoverPolicy, _t('联合库按自身策略生效，不穿透子库设置。'))}
          ${oneshotFields('eu', lib)}
          ${mixedRules ? `<div class="field"><label class="check-row"><input type="checkbox" id="eu-unify-rule">${esc(_t('将以上 One-shot 规则应用到全部成员'))}</label></div>` : ''}
          <div class="field"><label>${esc(_t('成员物理库与层优先级（#1 最高；移出后原物理库自动恢复独立显示）'))}</label><div id="eu-picker" class="union-layer-list"></div></div>
          <section class="modal-form-section" id="eu-sweep-pref-section">
            <h4>${esc(_t('手动扫库默认选项'))}</h4>
            <div class="field"><label class="check-row"><input type="checkbox" id="eu-sweep-remember" ${sweepDraft.remembered ? 'checked' : ''}><span>${esc(_t('记住扫库选择（点击「扫库」直接运行，不再弹窗）'))}</span></label></div>
            <div id="eu-sweep-dynamic-wrap"></div>
          </section>
        `,
        footHTML: `<button type="button" class="btn btn-primary" id="eu-save">${esc(_t('保存并重新合并'))}</button>`,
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
            dyn.innerHTML = `${layers.length > 0 ? `<div class="field"><label>${esc(_t('手动扫库默认扫描的物理子库'))}</label><div class="union-layer-list">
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
          const defaultLabel = _t('保存并重新合并');
          const getRule = bindOneshotFields('eu', lib, saveBtn, defaultLabel);
          saveBtn.onclick = async () => {
            if (saveBtn.disabled) return;
            if (selected.length === 0) { toast(_t('联合库至少需要保留一个物理子库'), 'error'); return; }
            const nextSweep = readUnionSweepPref();
            const sweepChanged = JSON.stringify(nextSweep) !== initialSweepSnap;
            if (sweepChanged && sweepCoverCtl && !sweepCoverCtl.validate()) return;
            const origText = saveBtn.textContent;
            saveBtn.disabled = true;
            saveBtn.textContent = origText === defaultLabel ? _t('保存并合并中…') : _t('正在重新分组…');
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
              reportLibraryUpdate(res, _t('union_toast\u0004联合库'), _t('联合库已更新并完成重新合并'));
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
      const defaultSaveLabel = _t('保存');
      openModal({
        title: _t('编辑书库 · {name}', { name: l.name }),
        maxWidth: '500px',
        bodyHTML: `
          <div class="field"><label>${esc(_t('书库名称'))}</label><input type="text" id="el-name" value="${esc(l.name)}"></div>
          <div class="field"><label class="check-row"><input type="checkbox" id="el-hidden" ${!l.enabled ? 'checked' : ''}><span>${esc(_t('隐藏此书库（保留全部数据，不参与展示、客户端、扫描与刮削等其余操作）'))}</span></label></div>
          ${coverPolicyFieldHTML('el', origCoverPolicy, l.unionParentId
            ? _t('仅在该子库移出联合库独立展示时生效；所属联合库按自身策略生效，不穿透子库设置。')
            : _t('留空跟随系统默认封面优先级；本地优先时未提取第 1 页仍自动用外源封面兜底。'))}
          ${isRM ? '' : oneshotFields('el', l)}
          ${l.providerType === 'local' && typeof renderLocalWatchFieldHTML === 'function' ? renderLocalWatchFieldHTML('el', Boolean(l.watchEnabled)) : ''}
          ${isRM ? '' : renderLibraryCryptSectionHTML('el', l)}
          ${isTopStandalone ? `<section class="modal-form-section" id="el-sweep-pref-section">
            <h4>${esc(_t('手动扫库默认选项'))}</h4>
            <div class="field"><label class="check-row"><input type="checkbox" id="el-sweep-remember" ${savedPref.remembered ? 'checked' : ''}><span>${esc(_t('记住扫库选择（点击「扫库」直接运行，不再弹窗）'))}</span></label></div>
            ${buildSweepCoverFieldsHTML('el-sweep', {
              hasLocal: libHasLocal(l), hasRemote: libHasRemote(l),
              extractLocal: Boolean(savedPref.extractLocalCover), extractRemote: Boolean(savedPref.extractRemoteCover),
              remoteLimit: Number(savedPref.remoteCoverLimit) === -1 ? -1 : (Number(savedPref.remoteCoverLimit) > 0 ? Number(savedPref.remoteCoverLimit) : 5),
            })}
          </section>` : ''}
        `,
        footHTML: `<button type="button" class="btn btn-primary" id="el-save">${esc(defaultSaveLabel)}</button>`,
        onMount: () => {
          const save = document.getElementById('el-save');
          const getRule = isRM ? null : bindOneshotFields('el', l, save, defaultSaveLabel);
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
            save.textContent = origText === defaultSaveLabel ? _t('保存中…') : _t('正在重新分组…');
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
              reportLibraryUpdate(res, _t('书库'), _t('书库配置已更新'));
              closed = true;
              closeModal();
              onMutated({ kind: 'edit', libraryId: l.id, hiddenLibraryId: nextEnabled ? '' : l.id, enabled: nextEnabled });
            } catch (err) {
              toast((err && err.message) || _t('保存书库配置失败'), 'error');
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
          ? _t('已恢复显示书库「{name}」', { name: libName })
          : _t('已隐藏书库「{name}」（数据完整保留，相关运行中任务已自动中止）', { name: libName }));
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
        toast(_t('扫描任务已启动'));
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
        toast(_t('已重建联合书库「{name}」合并视图', { name: lib.name }));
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
          _t('按当前顺延链重新匹配所选 {count} 个书库的全部作品？大库全量重匹配耗时较长，日常新增请直接点「扫库」或「增量匹配」；手动绑定与锁定字段将保留。', { count: libraryIds.length }),
          { title: _t('全量重匹配'), confirmText: _t('开始全量重匹配') },
        ))) return false;
        if (!active()) return false;
        await api('/admin/api/metadata/scrape', {
          method: 'POST',
          headers: { 'X-FK115-User-Id': userId },
          body: { libraryIds, ...(libraryId ? { libraryId } : {}), mode, allowOnline },
        });
        if (active()) {
          toast(_t('已启动 {count} 个书库的元数据刮削', { count: libraryIds.length }));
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
        title: _t('提取首卷作为系列封面'),
        maxWidth: '520px',
        bodyHTML: `<p style="margin:0 0 12px;font-size:13px;color:var(--text-secondary);line-height:1.6">${esc(_t('显式读取系列首卷归档第 1 页生成系列缩略图，默认跳过已有数据库封面或缓存的系列（供书架与第 1 卷展示，并同步缓存第 1 卷单卷封面；如需逐卷补提未匹配分卷，请使用「提取归档卷封面」）；不改变元数据绑定或封面显示偏好。'))}</p>
          <label class="check-row"><input id="cover-unbound" type="checkbox" checked><span>${esc(_t('仅提取未匹配元数据且缺有效封面的系列（跳过已有数据库封面或缓存）'))}</span></label>
          <label class="check-row"><input id="cover-all" type="checkbox" ${local ? 'checked' : ''}><span>${esc(_t('全库处理'))}</span></label>
          <div class="field"><label for="cover-limit">${esc(_t('最多处理最近更新的系列数'))}</label>
            <input id="cover-limit" type="number" min="1" max="10000" value="${local ? 50 : 5}" ${local ? 'disabled' : ''}></div>`,
        footHTML: `<button type="button" class="btn btn-primary" id="cover-start">${esc(_t('开始提取'))}</button>`,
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
              const confirmed = await confirmModal(_t('网盘库批量提取第 1 页需要按需拉取归档分片，可能消耗网盘流量或触发限速，确认继续？'), {
                title: _t('确认网盘库提取封面'),
                confirmText: _t('确认继续'),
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
              toast(_t('首卷封面提取任务已启动'));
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
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/^[^\u0004]*\u0004/, '').replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k).replace(/^[^\u0004]*\u0004/, '')));
    const drawer = document.getElementById('nl-browser-drawer');
    if (!drawer) return;
    const reqSeq = (drawer._browseSeq = (Number(drawer._browseSeq) || 0) + 1);
    const targetCID = String(cid || '').trim() || '0';
    const trail = Array.isArray(stack) && stack.length > 0
      ? stack.map((item) => (typeof item === 'string' ? { cid: item || '0', name: item === '0' ? _t('115 根目录') : item } : item))
      : [{ cid: targetCID, name: targetCID === '0' ? _t('115 根目录') : targetCID }];
    drawer.style.display = '';
    drawer.innerHTML = `<div class="folder-browser">${esc(_t('正在读取 115 目录…'))}</div>`;
    try {
      const res = await api(`/admin/api/115/folders?cid=${encodeURIComponent(targetCID)}`);
      if (reqSeq !== drawer._browseSeq || drawer.isConnected === false) return;
      const currentCID = String((res && res.cid) || targetCID).trim() || '0';
      const currentNode = trail[trail.length - 1] || { cid: currentCID, name: currentCID === '0' ? _t('115 根目录') : currentCID };
      const breadcrumb = trail.map((n) => n.name || n.cid).join(' / ');
      const folders = (res && Array.isArray(res.folders)) ? res.folders : [];
      drawer.innerHTML = `
        <div class="folder-browser">
          <div style="display:flex;justify-content:space-between;align-items:center;flex-wrap:wrap;gap:6px 8px;padding:4px 8px;border-bottom:1px solid var(--border)">
            <span style="font-size:12px;color:var(--text-muted);word-break:break-all;min-width:0">${esc(breadcrumb)} <code style="font-size:11.5px">(CID: ${esc(currentCID)})</code></span>
            <div style="display:flex;gap:6px;flex-wrap:wrap">
              ${trail.length > 1 ? `<button type="button" class="btn btn-sm" id="b115-up">${esc(_t('返回上级'))}</button>` : ''}
              <button type="button" class="btn btn-sm btn-primary" id="b115-pick-cur">${esc(_t('选用当前目录'))}</button>
            </div>
          </div>
          ${folders.map((f) => {
            const fid = String((f && (f.id || f.fileId)) || '').trim();
            if (!fid) return '';
            return `
              <div class="folder-item">
                <span data-b115-open="${esc(fid)}" data-b115-name="${esc(f.name)}" style="flex:1;cursor:pointer">📁 ${esc(f.name)} <small style="color:var(--text-muted)">(${esc(fid)})</small></span>
                <button type="button" class="btn btn-sm" data-b115-pick="${esc(fid)}" data-b115-name="${esc(f.name)}">${esc(_t('选用'))}</button>
              </div>`;
          }).join('') || `<div style="padding:12px;color:var(--text-muted)">${esc(_t('此目录下没有子文件夹'))}</div>`}
        </div>`;
      const up = document.getElementById('b115-up');
      if (up) {
        up.onclick = () => {
          const prevTrail = trail.slice(0, -1);
          const prev = prevTrail[prevTrail.length - 1] || { cid: '0', name: _t('115 根目录') };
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
        ${trail.length > 1 ? `<button type="button" class="btn btn-sm" id="b115-err-up">${esc(_t('返回上级'))}</button>` : ''}
      </div>`;
      const errUp = document.getElementById('b115-err-up');
      if (errUp) {
        errUp.onclick = () => {
          const prevTrail = trail.slice(0, -1);
          const prev = prevTrail[prevTrail.length - 1] || { cid: '0', name: _t('115 根目录') };
          return browse115Drawer(prev.cid, prevTrail);
        };
      }
    }
  }

  async function browseLocalDrawer(dirPath) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/^[^\u0004]*\u0004/, '').replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k).replace(/^[^\u0004]*\u0004/, '')));
    const drawer = document.getElementById('nl-browser-drawer');
    if (!drawer) return;
    const reqSeq = (drawer._browseSeq = (Number(drawer._browseSeq) || 0) + 1);
    drawer.style.display = '';
    drawer.innerHTML = `<div class="folder-browser">${esc(_t('正在读取本地目录…'))}</div>`;
    try {
      const res = await api(`/admin/api/local/folders?path=${encodeURIComponent(dirPath)}`);
      if (reqSeq !== drawer._browseSeq || drawer.isConnected === false) return;
      const folders = res.folders || [];
      drawer.innerHTML = `
        <div class="folder-browser">
          <div style="display:flex;justify-content:space-between;align-items:center;flex-wrap:wrap;padding:4px 8px;border-bottom:1px solid var(--border);gap:6px 8px">
            <code style="font-size:12px;word-break:break-all;min-width:0">${esc(res.current)}</code>
            <div style="display:flex;gap:6px;flex-wrap:wrap">
              ${res.parent && res.parent !== res.current ? `<button type="button" class="btn btn-sm" id="bloc-up">${esc(_t('上级目录'))}</button>` : ''}
              <button type="button" class="btn btn-sm btn-primary" id="bloc-pick-cur">${esc(_t('选用当前目录'))}</button>
            </div>
          </div>
          ${folders.map((f) => `
            <div class="folder-item">
              <span data-bloc-open="${esc(f.path)}" style="flex:1">📁 ${esc(f.name)}</span>
              <button type="button" class="btn btn-sm" data-bloc-pick="${esc(f.path)}" data-bloc-name="${esc(f.name)}">${esc(_t('选用'))}</button>
            </div>`).join('') || `<div style="padding:12px;color:var(--text-muted)">${esc(_t('无子目录'))}</div>`}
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
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/^[^\u0004]*\u0004/, '').replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k).replace(/^[^\u0004]*\u0004/, '')));
    const drawer = document.getElementById('nl-browser-drawer');
    if (!drawer) return;
    const reqSeq = (drawer._browseSeq = (Number(drawer._browseSeq) || 0) + 1);
    drawer.style.display = '';
    drawer.innerHTML = `<div class="folder-browser">${esc(_t('正在通过 PROPFIND 读取远程目录…'))}</div>`;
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
              ${res.parent && res.parent !== res.current ? `<button type="button" class="btn btn-sm" id="bwd-up">${esc(_t('上级目录'))}</button>` : ''}
              <button type="button" class="btn btn-sm btn-primary" id="bwd-pick-cur">${esc(_t('选用当前路径'))}</button>
            </div>
          </div>
          ${folders.map((f) => `
            <div class="folder-item">
              <span data-bwd-open="${esc(f.relPath)}" style="flex:1">📁 ${esc(f.name)}</span>
              <button type="button" class="btn btn-sm" data-bwd-pick="${esc(f.relPath)}" data-bwd-name="${esc(f.name)}">${esc(_t('选用'))}</button>
            </div>`).join('') || `<div style="padding:12px;color:var(--text-muted)">${esc(_t('无子目录'))}</div>`}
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
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/^[^\u0004]*\u0004/, '').replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k).replace(/^[^\u0004]*\u0004/, '')));
    const drawer = document.getElementById('nl-browser-drawer');
    if (!drawer) return;
    const reqSeq = (drawer._browseSeq = (Number(drawer._browseSeq) || 0) + 1);
    drawer.style.display = '';
    drawer.innerHTML = `<div class="folder-browser">${esc(_t('正在读取 Google Drive 目录…'))}</div>`;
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
              ${crumbs.length > 1 ? `<button type="button" class="btn btn-sm" id="bgd-up">${esc(_t('上级目录'))}</button>` : ''}
              <button type="button" class="btn btn-sm btn-primary" id="bgd-pick-cur">${esc(_t('选用当前目录'))}</button>
            </div>
          </div>
          ${folders.map((f) => `
            <div class="folder-item">
              <span data-bgd-open="${esc(f.id)}" data-bgd-name="${esc(f.name)}" style="flex:1">📁 ${esc(f.name)}</span>
              <button type="button" class="btn btn-sm" data-bgd-pick="${esc(f.id)}" data-bgd-name="${esc(f.name)}">${esc(_t('选用'))}</button>
            </div>`).join('') || `<div style="padding:12px;color:var(--text-muted)">${esc(_t('无子目录'))}</div>`}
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

  // --- Admin Storage Source & Crypt Modals ---

  let activeGDriveOAuthMsgCleanup = null;

  function openGDriveModal(existing, onSaved) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/^[^\u0004]*\u0004/, '').replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k).replace(/^[^\u0004]*\u0004/, '')));
    if (activeGDriveOAuthMsgCleanup) activeGDriveOAuthMsgCleanup();
    const isEdit = Boolean(existing && existing.id);
    const initialMode = (existing && existing.authMode === 'token_json') ? 'token_json' : 'oauth';
    const initialUseProxy = !(existing && existing.useProxy === false);
    const callbackHint = `${window.location.origin}/admin/api/gdrive-accounts/oauth/callback`;
    openModal({
      title: isEdit ? _t('编辑 Google Drive 账号 · {name}', { name: existing.name }) : _t('新增 Google Drive 账号'),
      maxWidth: '580px',
      bodyHTML: `
        <div class="grid-2">
          <div class="field">
            <label for="gd-name">${esc(_t('账号备注名称'))}</label>
            <input type="text" id="gd-name" placeholder="${esc(_t('例如：个人 Google Drive / 共享漫画盘'))}" value="${esc(existing ? existing.name : '')}">
          </div>
          <div class="field">
            <label for="gd-mode">${esc(_t('授权接入模式'))}</label>
            <select id="gd-mode">
              <option value="oauth"${initialMode === 'oauth' ? ' selected' : ''}>${esc(_t('模式 A：自建 Google Cloud OAuth 网页授权'))}</option>
              <option value="token_json"${initialMode === 'token_json' ? ' selected' : ''}>${esc(_t('模式 B：直接粘贴 rclone authorize Token JSON'))}</option>
            </select>
          </div>
        </div>

        <div id="gd-oauth-guide" class="field" style="${initialMode === 'oauth' ? '' : 'display:none'}">
          <div class="field-hint">
            ${_t('仅申请最小只读权限 {scope}。请在 Google Cloud Console OAuth 客户端的「已获授权的重定向 URI」添加：', { scope: '<code>drive.readonly</code>' })}
            <br><code>${esc(callbackHint)}</code>
          </div>
        </div>

        <div class="grid-2">
          <div class="field">
            <label for="gd-client-id">${esc(initialMode === 'token_json' ? _t('Client ID（可选，填后支持自动续期）') : 'Client ID')}</label>
            <input type="text" id="gd-client-id" placeholder="xxx.apps.googleusercontent.com" value="${esc(existing ? (existing.clientId || '') : '')}">
          </div>
          <div class="field">
            <label for="gd-client-secret">${esc(isEdit && existing.hasClientSecret ? _t('Client Secret（已保存，留空保持不变）') : 'Client Secret')}</label>
            <input type="password" id="gd-client-secret" placeholder="${esc(isEdit && existing.hasClientSecret ? _t('留空不修改') : 'Google OAuth Client Secret')}">
          </div>
        </div>

        <div id="gd-token-box" class="field" style="${initialMode === 'token_json' ? '' : 'display:none'}">
          <label for="gd-token-json">${esc(isEdit && existing.hasToken ? _t('rclone Token JSON（已保存，留空保持不变）') : 'rclone Token JSON')}</label>
          <textarea id="gd-token-json" rows="4" placeholder='${esc(_t('直接粘贴 rclone authorize "drive" 输出的 {"access_token":...,"refresh_token":...,"expiry":...}'))}'></textarea>
          <div class="field-hint">${esc(_t('凭据仅落库于 SQLite 单一 TokenStore，API 响应与诊断日志绝不回显明文 Token。'))}</div>
        </div>

        <div class="grid-2">
          <div class="field">
            <label for="gd-team-drive">${esc(_t('共享云盘 ID (Shared Drive / Team Drive，可选)'))}</label>
            <input type="text" id="gd-team-drive" placeholder="${esc(_t('留空表示“我的云端硬盘”'))}" value="${esc(existing ? (existing.teamDriveId || '') : '')}">
          </div>
          <div class="field">
            <label for="gd-rate">${esc(_t('双通道限速上限 (req/s，默认 8)'))}</label>
            <input type="number" step="0.5" min="0.5" max="100" id="gd-rate" value="${existing && existing.ratePerSecond ? existing.ratePerSecond : 8}">
            <div class="field-hint">${esc(_t('前台翻页读取自动优先插队，后台扫库/封面自动让位。'))}</div>
          </div>
        </div>

        <div class="field">
          <label class="check-row">
            <input type="checkbox" id="gd-use-proxy"${initialUseProxy ? ' checked' : ''}>
            <span>${esc(_t('使用「元数据刮削」页面配置的出站代理'))}</span>
          </label>
          <div class="field-hint">${esc(_t('默认开启；若元数据刮削页未配置代理则自动直连。海外服务器或透明网关环境可取消勾选以直连。'))}</div>
          <div class="field-hint" id="gd-proxy-status-hint" style="display:none;margin-top:4px"></div>
        </div>
      `,
      footHTML: `
        <button type="button" class="btn" id="gd-modal-oauth" style="${initialMode === 'oauth' ? '' : 'display:none'}">${esc(_t('打开 Google 网页授权'))}</button>
        <button type="button" class="btn" id="gd-modal-test">${esc(_t('测试连接'))}</button>
        <button type="button" class="btn btn-primary" id="gd-modal-save">${esc(_t('保存'))}</button>
      `,
      onMount: (modalBody) => {
        const modeSel = document.getElementById('gd-mode');
        const oauthGuide = document.getElementById('gd-oauth-guide');
        const tokenBox = document.getElementById('gd-token-box');
        const oauthBtn = document.getElementById('gd-modal-oauth');
        const proxyStatusHint = document.getElementById('gd-proxy-status-hint');
        const clientIdLabel = (modalBody && typeof modalBody.querySelector === 'function'
          && modalBody.querySelector('label[for="gd-client-id"]'))
          || (typeof document.querySelector === 'function' ? document.querySelector('label[for="gd-client-id"]') : null);
        const syncMode = () => {
          const isOAuth = modeSel.value === 'oauth';
          if (oauthGuide) oauthGuide.style.display = isOAuth ? '' : 'none';
          if (tokenBox) tokenBox.style.display = isOAuth ? 'none' : '';
          if (oauthBtn) oauthBtn.style.display = isOAuth ? '' : 'none';
          if (clientIdLabel) clientIdLabel.textContent = isOAuth ? 'Client ID' : _t('Client ID（可选，填后支持自动续期）');
        };
        modeSel.onchange = syncMode;

        if (proxyStatusHint && typeof api === 'function') {
          try {
            Promise.resolve(api('/admin/api/bangumi/status')).then((st) => {
              if (!proxyStatusHint || proxyStatusHint.isConnected === false || (modalBody && modalBody.isConnected === false)) return;
              if (!st || typeof st.proxyUrl !== 'string') return;
              const trimmed = st.proxyUrl.trim();
              proxyStatusHint.style.display = '';
              proxyStatusHint.textContent = trimmed
                ? _t('当前刮削代理：已配置（{proxy}）', { proxy: trimmed })
                : _t('当前刮削代理：未配置（自动直连）');
            }).catch(() => {});
          } catch (_) {}
        }

        const readPayload = () => {
          const useProxyEl = document.getElementById('gd-use-proxy');
          return {
            name: document.getElementById('gd-name').value.trim(),
            authMode: modeSel.value,
            clientId: document.getElementById('gd-client-id').value.trim(),
            clientSecret: document.getElementById('gd-client-secret').value.trim(),
            tokenJson: document.getElementById('gd-token-json').value.trim(),
            teamDriveId: document.getElementById('gd-team-drive').value.trim(),
            ratePerSecond: parseFloat(document.getElementById('gd-rate').value) || 8,
            useProxy: Boolean(useProxyEl ? useProxyEl.checked : initialUseProxy),
          };
        };

        const onOAuthMessage = (ev) => {
          if (!modalBody || modalBody.isConnected === false) {
            if (activeGDriveOAuthMsgCleanup) activeGDriveOAuthMsgCleanup();
            return;
          }
          if (ev.origin !== window.location.origin) return;
          const data = ev.data;
          if (!data || data.type !== 'mangaalpha-gdrive-oauth') return;
          if (activeGDriveOAuthMsgCleanup) activeGDriveOAuthMsgCleanup();
          const resolveOAuthToast = (fallback) => (
            typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.localizeCallbackMessage === 'function'
              ? MA.i18n.localizeCallbackMessage(data, fallback)
              : (data.message || fallback)
          );
          if (data.ok) {
            toast(resolveOAuthToast(_t('Google Drive 授权成功')));
            closeModal();
            if (onSaved) onSaved();
          } else {
            toast(resolveOAuthToast(_t('Google Drive 授权失败')), 'error');
          }
        };
        const modalSig = typeof getModalSignal === 'function' ? getModalSignal() : undefined;
        window.addEventListener('message', onOAuthMessage, modalSig ? { signal: modalSig } : undefined);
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
                  useProxy: p.useProxy,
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
              useProxy: p.useProxy,
            };
            const res = await api('/admin/api/gdrive-accounts/test', { method: 'POST', body });
            toast(res && res.email ? _t('Google Drive 连接正常（{email}）', { email: res.email }) : _t('Google Drive 连接测试通过'));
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
            toast(_t('Google Drive 账号已保存'));
            closeModal();
            if (onSaved) onSaved();
          } catch (err) { toast(err.message, 'error'); }
        };
      },
    });
  }

  function renderLibraryCryptSectionHTML(prefix, existingLib = null) {
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/^[^\u0004]*\u0004/, '').replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k).replace(/^[^\u0004]*\u0004/, '')));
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
          ${esc(_t('透明解密（Rclone / OpenList Crypt，可选）'))}${enabled ? ` <span class="badge badge-accent">${esc(_t('已启用'))}</span>` : ''}
        </summary>
        <div style="margin-top:10px">
          <div class="field">
            <label class="check-row">
              <input type="checkbox" id="${prefix}-crypt-enabled"${enabled ? ' checked' : ''}>
              <span>${esc(_t('启用 Rclone / OpenList Crypt 透明只读解密（磁盘缓存仅存密文块，零明文落盘）'))}</span>
            </label>
          </div>
          <div id="${prefix}-crypt-fields" style="${enabled ? '' : 'display:none'}">
            <div class="grid-2">
              <div class="field">
                <label for="${prefix}-crypt-pw">${esc(hasPw ? _t('主密码 (password)（已保存，留空不变）') : _t('主密码 (password)'))}</label>
                <input type="password" id="${prefix}-crypt-pw" placeholder="${esc(hasPw ? _t('留空保持已存密码') : _t('输入明文、rclone obscure 或 ___Obfuscated___ 串'))}">
              </div>
              <div class="field">
                <label for="${prefix}-crypt-pw2">${esc(hasPw2 ? _t('盐密码 (password2，可选)（已保存，留空不变）') : _t('盐密码 (password2，可选)'))}</label>
                <input type="password" id="${prefix}-crypt-pw2" placeholder="${esc(hasPw2 ? _t('留空保持已存盐值') : _t('可选，与 rclone crypt 配置一致'))}">
                ${hasPw2 ? `<label class="check-row" style="margin-top:4px"><input type="checkbox" id="${prefix}-crypt-clear-pw2"><span>${esc(_t('清空盐密码'))}</span></label>` : ''}
              </div>
            </div>
            <div class="field">
              <label class="check-row">
                <input type="checkbox" id="${prefix}-crypt-obscured">
                <span>${_t('上方输入的是已混淆密码（{cmd} 密文；OpenList 导出的 {prefix} 前缀会自动识别）', { cmd: '<code>rclone obscure</code>', prefix: '<code>___Obfuscated___</code>' })}</span>
              </label>
            </div>
            <div class="grid-2">
              <div class="field">
                <label for="${prefix}-crypt-fn-enc">${esc(_t('文件名加密模式 (filename_encryption)'))}</label>
                <select id="${prefix}-crypt-fn-enc">
                  <option value="standard"${fnEnc === 'standard' ? ' selected' : ''}>${esc(_t('standard（标准加密，默认）'))}</option>
                  <option value="obfuscate"${fnEnc === 'obfuscate' ? ' selected' : ''}>${esc(_t('obfuscate（简单混淆）'))}</option>
                  <option value="off"${fnEnc === 'off' ? ' selected' : ''}>${esc(_t('off（仅加密内容，不加密文件名）'))}</option>
                </select>
              </div>
              <div class="field">
                <label for="${prefix}-crypt-fn-encoding">${esc(_t('文件名编码 (filename_encoding)'))}</label>
                <select id="${prefix}-crypt-fn-encoding">
                  <option value="base32"${fnEncoding === 'base32' ? ' selected' : ''}>${esc(_t('base32（原版 Rclone 默认）'))}</option>
                  <option value="base64"${fnEncoding === 'base64' ? ' selected' : ''}>${esc(_t('base64（OpenList Crypt 默认）'))}</option>
                  <option value="base32768"${fnEncoding === 'base32768' ? ' selected' : ''}>base32768</option>
                </select>
                <div class="field-hint">${_t('注意：OpenList Crypt 默认使用 {b64}，原版 Rclone 默认使用 {b32}，选错将无法解密目录与文件名。', { b64: '<code>base64</code>', b32: '<code>base32</code>' })}</div>
              </div>
            </div>
            <div class="grid-2">
              <div class="field">
                <label class="check-row">
                  <input type="checkbox" id="${prefix}-crypt-dir-enc"${dirEnc ? ' checked' : ''}>
                  <span>${esc(_t('加密目录名 (directory_name_encryption)'))}</span>
                </label>
              </div>
              <div class="field" id="${prefix}-crypt-suffix-wrap" style="${fnEnc === 'off' ? '' : 'display:none'}">
                <label for="${prefix}-crypt-suffix">${esc(_t('密文后缀 (suffix)'))}</label>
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
    const _t = (k, v = undefined) => (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function' ? MA.i18n.t(k, v) : (v ? String(k).replace(/^[^\u0004]*\u0004/, '').replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n]))) : String(k).replace(/^[^\u0004]*\u0004/, '')));
    const isEdit = Boolean(existing && existing.id);
    openModal({
      title: isEdit ? _t('编辑 WebDAV 账号 · {name}', { name: existing.name }) : _t('新增 WebDAV 账号'),
      maxWidth: '540px',
      bodyHTML: `
        <div class="field">
          <label>${esc(_t('账号备注名称'))}</label>
          <input type="text" id="wd-name" placeholder="${esc(_t('例如：CloudDrive2 / OpenList / 群晖 NAS'))}" value="${esc(existing ? existing.name : '')}">
        </div>
        <div class="field">
          <label>${esc(_t('WebDAV 根地址 (Base URL)'))}</label>
          <input type="url" id="wd-url" placeholder="${esc(_t('http://127.0.0.1:19798/dav 或 https://nas.example.com:5006/dav'))}" value="${esc(existing ? existing.baseUrl : '')}">
          <div class="field-hint">${_t('CloudDrive2 桌面/NAS 默认 {cd2}；若 CloudDrive2 App 与 MangaAlpha 在同一台手机上，可用 {cd2Mobile}。OpenList 默认通常为 {openlist}。', { cd2: '<code>http://&lt;IP&gt;:19798/dav</code>', cd2Mobile: '<code>http://127.0.0.1:29798/dav</code>', openlist: '<code>http://&lt;IP&gt;:5244/dav</code>' })}</div>
        </div>
        <div class="grid-2">
          <div class="field">
            <label>${esc(_t('用户名'))}</label>
            <input type="text" id="wd-user" value="${esc(existing ? existing.username : '')}">
          </div>
          <div class="field">
            <label>${esc(isEdit ? _t('密码（留空保持不变）') : _t('密码'))}</label>
            <input type="password" id="wd-pass" placeholder="${esc(isEdit ? _t('留空不修改') : _t('登录密码'))}">
          </div>
        </div>
        <div class="field">
          <label>${esc(_t('请求限速（每秒最大请求数，同时限制目录扫描与 Range 读取，默认 8）'))}</label>
          <input type="number" step="0.5" min="0.5" max="100" id="wd-rate" value="${existing && existing.ratePerSecond ? existing.ratePerSecond : 8}">
          <div class="field-hint">${_t('若后端通过 CloudDrive2 / OpenList 挂载 115 等网盘，建议设为 {range} 以避免触发上游风控。', { range: '<code>2 ~ 4</code>' })}</div>
        </div>
        <div class="field">
          <label class="check-row">
            <input type="checkbox" id="wd-insecure" ${existing && existing.insecureTls ? 'checked' : ''}>
            <span>${esc(_t('允许局域网自签名 HTTPS 证书（跳过 TLS 校验）'))}</span>
          </label>
        </div>
      `,
      footHTML: `
        <button type="button" class="btn" id="wd-modal-test">${esc(_t('测试连接'))}</button>
        <button type="button" class="btn btn-primary" id="wd-modal-save">${esc(_t('保存'))}</button>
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
            toast(_t('WebDAV 连接验证成功！'));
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
            toast(_t('WebDAV 账号已保存'));
            closeModal();
            if (onSaved) onSaved();
          } catch (err) { toast(err.message, 'error'); }
        };
      },
    });
  }

  // <shard-exports>
  Object.assign(MA.admin, {
    openGDriveModal, renderLibraryCryptSectionHTML, bindLibraryCryptSection,
    openWebDAVModal, createLibraryActionController, browse115Drawer,
    browseLocalDrawer, browseWebDAVDrawer, browseGDriveDrawer,
  });
  // </shard-exports>
})(window.__MA_INTERNAL__);
