// Single-library and batch first-volume cover extraction modals with force re-extract mode.
// INVARIANT(§6.1)

/** @param {MangaAlphaInternal} MA */
(function (MA) {
  'use strict';

  // <shard-imports>
  const {
    api, closeModal, confirmModal, esc, hasCloudArchiveCoverSource,
    isRemoteMountProvider, navigate, openModal, toast,
  } = MA.core;
  // </shard-imports>

  // --- Library Cover Re-extract & Batch Cover Modals ---

  /** @param {any} k @param {Record<string, any>} [v] @returns {string} */
  function translateCoverText(k, v) {
    if (typeof MA === 'object' && MA && MA.i18n && typeof MA.i18n.t === 'function') {
      return MA.i18n.t(k, v);
    }
    const raw = String(k == null ? '' : k).replace(/^[^\u0004]*\u0004/, '');
    if (!v) return raw;
    return raw.replace(/\{([a-zA-Z0-9_]+)\}/g, (m, n) => (v[n] == null ? m : String(v[n])));
  }

  /** @param {any} lib @returns {boolean} */
  function isVirtualOnlyCoverLibrary(lib) {
    if (!lib) return false;
    const isRM = (p) => (typeof isRemoteMountProvider === 'function'
      ? isRemoteMountProvider(p)
      : (p === 'remote_ma' || p === 'suwayomi'));
    if (isRM(lib.providerType)) return true;
    if (lib.providerType === 'union') {
      const layers = Array.isArray(lib.unionLayers) ? lib.unionLayers : [];
      return layers.length > 0 && layers.every((ly) => isRM(ly && ly.providerType));
    }
    return false;
  }

  /** @param {any[]} libs @returns {any[]} */
  function filterEligibleCoverLibraries(libs) {
    return (Array.isArray(libs) ? libs : []).filter(
      (lib) => Boolean(lib && lib.enabled !== false && !lib.unionParentId && !isVirtualOnlyCoverLibrary(lib))
    );
  }

  /** @param {any[]} libs @returns {number} */
  function countEligibleCoverLibraries(libs) {
    return filterEligibleCoverLibraries(libs).length;
  }

  /**
   * @param {{ isBatch: boolean, libs: any[], defaultAll: boolean, defaultLimit: number }} cfg
   * @returns {string}
   */
  function buildCoverModalBodyHTML(cfg) {
    const _t = translateCoverText;
    const batchSummary = cfg.isBatch
      ? `<div class="field-hint" id="cover-batch-summary" style="margin:0 0 10px">${esc(_t('已选书库（{count}）：{names}', {
        count: cfg.libs.length,
        names: cfg.libs.map((l) => l.name || l.id).join(_t('、')),
      }))}</div>`
      : '';
    return `${batchSummary}<p style="margin:0 0 12px;font-size:13px;color:var(--text-secondary);line-height:1.6">${esc(_t('显式读取系列首卷归档第 1 页生成系列缩略图，默认跳过已有数据库封面或缓存的系列（供书架与第 1 卷展示，并同步缓存第 1 卷单卷封面；如需逐卷补提未匹配分卷，请使用「提取归档卷封面」）；不改变元数据绑定或封面显示偏好。'))}</p>
      <label class="check-row"><input id="cover-job-force" type="checkbox"><span>${esc(_t('重新提取本库封面（丢弃旧缓存）'))}</span></label>
      <div class="field-hint" id="cover-job-force-hint" style="margin:2px 0 10px 24px">${esc(_t('勾选后将丢弃旧本地首卷缓存，全库强制重提全部系列首卷并生成高清母本（保留手动自定义封面与元数据绑定；第 2~N 卷请使用「提取归档卷封面」）。'))}</div>
      <label class="check-row"><input id="cover-unbound" type="checkbox" checked><span>${esc(_t('仅提取未匹配元数据且缺有效封面的系列（跳过已有数据库封面或缓存）'))}</span></label>
      <label class="check-row"><input id="cover-all" type="checkbox" ${cfg.defaultAll ? 'checked' : ''}><span>${esc(_t('全库处理'))}</span></label>
      <div class="field"><label for="cover-limit">${esc(_t('最多处理最近更新的系列数'))}</label>
        <input id="cover-limit" type="number" min="1" max="10000" value="${cfg.defaultLimit}" ${cfg.defaultAll ? 'disabled' : ''}></div>`;
  }

  /**
   * @param {{ forceEl: HTMLInputElement | null, unboundEl: HTMLInputElement | null, allEl: HTMLInputElement | null, limitEl: HTMLInputElement | null }} els
   * @param {{ unbound: boolean, all: boolean }} saved
   */
  function applyCoverModalForceState(els, saved) {
    const forced = Boolean(els.forceEl && els.forceEl.checked);
    if (els.unboundEl) {
      els.unboundEl.disabled = forced;
      els.unboundEl.checked = forced ? false : saved.unbound;
    }
    if (els.allEl) {
      els.allEl.disabled = forced;
      els.allEl.checked = forced ? true : saved.all;
    }
    if (els.limitEl) {
      els.limitEl.disabled = forced || Boolean(els.allEl && els.allEl.checked);
    }
  }

  /**
   * @param {{ forceEl: HTMLInputElement | null, allEl: HTMLInputElement | null, limitEl: HTMLInputElement | null }} els
   * @returns {boolean}
   */
  function validateCoverModalLimit(els) {
    const allChecked = Boolean((els.forceEl && els.forceEl.checked) || (els.allEl && els.allEl.checked));
    if (allChecked || !els.limitEl) return true;
    const valid = Boolean(els.limitEl.value) &&
      (typeof els.limitEl.checkValidity !== 'function' || els.limitEl.checkValidity());
    if (!valid && typeof els.limitEl.reportValidity === 'function') els.limitEl.reportValidity();
    return valid;
  }

  /**
   * @param {string} libraryId
   * @param {{ forceEl: HTMLInputElement | null, unboundEl: HTMLInputElement | null, allEl: HTMLInputElement | null, limitEl: HTMLInputElement | null }} els
   * @returns {Record<string, any>}
   */
  function buildCoverJobPayload(libraryId, els) {
    if (els.forceEl && els.forceEl.checked) {
      return {
        libraryId,
        force: true,
        missingUnbound: false,
        includeMatched: true,
        all: true,
        limit: 0,
      };
    }
    const missingUnbound = Boolean(els.unboundEl && els.unboundEl.checked);
    const all = Boolean(els.allEl && els.allEl.checked);
    return {
      libraryId,
      missingUnbound,
      ...(missingUnbound ? {} : { includeMatched: true }),
      all,
      limit: all ? 0 : Number(els.limitEl ? els.limitEl.value : 5),
    };
  }

  /** @param {boolean} defaultAll */
  function bindCoverModalControls(defaultAll) {
    const els = {
      forceEl: /** @type {HTMLInputElement | null} */ (document.getElementById('cover-job-force')),
      unboundEl: /** @type {HTMLInputElement | null} */ (document.getElementById('cover-unbound')),
      allEl: /** @type {HTMLInputElement | null} */ (document.getElementById('cover-all')),
      limitEl: /** @type {HTMLInputElement | null} */ (document.getElementById('cover-limit')),
    };
    const saved = {
      unbound: els.unboundEl ? Boolean(els.unboundEl.checked) : true,
      all: els.allEl ? Boolean(els.allEl.checked) : Boolean(defaultAll),
    };
    const onControlChange = () => {
      if (els.forceEl && els.forceEl.checked) return;
      if (els.unboundEl) saved.unbound = Boolean(els.unboundEl.checked);
      if (els.allEl) saved.all = Boolean(els.allEl.checked);
      if (els.limitEl) els.limitEl.disabled = saved.all;
    };
    if (els.unboundEl) els.unboundEl.onchange = onControlChange;
    if (els.allEl) els.allEl.onchange = onControlChange;
    if (els.forceEl) els.forceEl.onchange = () => applyCoverModalForceState(els, saved);
    applyCoverModalForceState(els, saved);
    return {
      validate: () => validateCoverModalLimit(els),
      readPayload: (libraryId) => buildCoverJobPayload(libraryId, els),
    };
  }

  /**
   * @param {boolean} isBatch
   * @returns {Promise<boolean>}
   */
  async function confirmRemoteCoverExtraction(isBatch) {
    const _t = translateCoverText;
    const msg = isBatch
      ? _t('所选书库包含网盘库，批量提取第 1 页需要按需拉取归档分片，可能消耗网盘流量或触发限速，确认继续？')
      : _t('网盘库批量提取第 1 页需要按需拉取归档分片，可能消耗网盘流量或触发限速，确认继续？');
    return confirmModal(msg, {
      title: _t('确认网盘库提取封面'),
      confirmText: _t('确认继续'),
    });
  }

  /**
   * @param {string} libID
   * @param {Record<string, any>} payload
   * @param {{ startBtn: HTMLButtonElement, navigateOnTaskStart: boolean, onMutated: (info: any) => void }} opts
   */
  async function submitSingleCoverJob(libID, payload, opts) {
    const _t = translateCoverText;
    try {
      await api('/admin/api/cover-jobs', { method: 'POST', body: payload });
      toast(_t('首卷封面提取任务已启动'));
      if (opts.navigateOnTaskStart) {
        navigate('/admin?tab=jobs&section=covers');
      } else {
        closeModal();
        opts.onMutated({ kind: 'cover', libraryId: libID });
      }
    } catch (err) {
      opts.startBtn.disabled = false;
      toast((err && err.message) || _t('启动首卷封面提取失败'), 'error');
    }
  }

  /** @param {any} err @returns {boolean} */
  function isCoverJobAlreadyQueuedError(err) {
    if (!err) return false;
    if (err.code === 'COVER_JOB_ALREADY_QUEUED') return true;
    return err.status === 409 && /already|queued|running|已在|排队/i.test(String(err.message || ''));
  }

  /**
   * @param {string} summary
   * @param {string} detail
   * @returns {string}
   */
  function withCoverJobErrorDetail(summary, detail) {
    return detail ? `${summary} (${detail})` : summary;
  }

  /**
   * @param {any[]} libs
   * @param {(libID: string) => Record<string, any>} readPayload
   * @returns {Promise<{ started: number, alreadyQueued: number, failed: number, firstErrorMsg: string, startedIds: string[] }>}
   */
  async function runBatchCoverJobRequests(libs, readPayload) {
    let started = 0;
    let alreadyQueued = 0;
    let failed = 0;
    let firstErrorMsg = '';
    const startedIds = [];
    for (const lib of libs) {
      try {
        await api('/admin/api/cover-jobs', { method: 'POST', body: readPayload(lib.id) });
        started += 1;
        startedIds.push(lib.id);
      } catch (err) {
        if (isCoverJobAlreadyQueuedError(err)) {
          alreadyQueued += 1;
        } else {
          failed += 1;
          if (!firstErrorMsg && err && err.message) firstErrorMsg = String(err.message);
        }
      }
    }
    return { started, alreadyQueued, failed, firstErrorMsg, startedIds };
  }

  /**
   * @param {any[]} libs
   * @param {(libID: string) => Record<string, any>} readPayload
   * @param {{ startBtn: HTMLButtonElement, navigateOnTaskStart: boolean, onMutated: (info: any) => void }} opts
   */
  async function submitBatchCoverJobs(libs, readPayload, opts) {
    const _t = translateCoverText;
    const { started, alreadyQueued, failed, firstErrorMsg, startedIds } = await runBatchCoverJobRequests(libs, readPayload);
    if (started > 0) {
      const msg = _t('已启动 {started} 个书库的首卷封面提取，已在运行 {queued} 个，失败 {failed} 个', {
        started, queued: alreadyQueued, failed,
      });
      toast(failed > 0 ? withCoverJobErrorDetail(msg, firstErrorMsg) : msg, failed > 0 ? 'error' : 'ok');
      if (opts.navigateOnTaskStart) {
        navigate('/admin?tab=jobs&section=covers');
      } else {
        closeModal();
        opts.onMutated({ kind: 'cover', libraryIds: startedIds });
      }
      return;
    }
    if (alreadyQueued > 0 && failed === 0) {
      toast(_t('所选 {count} 个书库的首卷封面提取任务已在队列或运行中', { count: alreadyQueued }));
      if (opts.navigateOnTaskStart) navigate('/admin?tab=jobs&section=covers');
      else closeModal();
      return;
    }
    opts.startBtn.disabled = false;
    const failMsg = alreadyQueued > 0
      ? _t('已启动 {started} 个书库的首卷封面提取，已在运行 {queued} 个，失败 {failed} 个', {
        started, queued: alreadyQueued, failed,
      })
      : _t('批量启动首卷封面提取失败（{failed} 个）', { failed });
    toast(withCoverJobErrorDetail(failMsg, firstErrorMsg), 'error');
  }

  /**
   * @param {{
   *   libs: any[],
   *   isBatch: boolean,
   *   isRemote: boolean,
   *   navigateOnTaskStart?: boolean,
   *   onMutated?: (info: any) => void,
   * }} opts
   */
  function openCoverExtractModalCore(opts) {
    const _t = translateCoverText;
    const libs = opts.libs;
    if (!libs || libs.length === 0) return;
    const local = !opts.isRemote;
    const title = opts.isBatch
      ? _t('批量提取首卷封面（已选 {count} 个书库）', { count: libs.length })
      : _t('提取首卷作为系列封面');
    const navigateOnTaskStart = opts.navigateOnTaskStart !== false;
    const onMutated = typeof opts.onMutated === 'function' ? opts.onMutated : () => {};

    openModal({
      title,
      maxWidth: '540px',
      bodyHTML: buildCoverModalBodyHTML({
        isBatch: opts.isBatch,
        libs,
        defaultAll: local,
        defaultLimit: local ? 50 : 5,
      }),
      footHTML: `<button type="button" class="btn btn-primary" id="cover-start">${esc(_t('开始提取'))}</button>`,
      onMount: () => {
        const ctl = bindCoverModalControls(local);
        const startBtn = /** @type {HTMLButtonElement | null} */ (document.getElementById('cover-start'));
        if (!startBtn) return;
        startBtn.onclick = async () => {
          if (startBtn.disabled || !ctl.validate()) return;
          if (opts.isRemote) {
            const confirmed = await confirmRemoteCoverExtraction(opts.isBatch);
            if (!confirmed || !startBtn.isConnected || startBtn.disabled) return;
          }
          startBtn.disabled = true;
          if (!opts.isBatch) {
            await submitSingleCoverJob(libs[0].id, ctl.readPayload(libs[0].id), {
              startBtn, navigateOnTaskStart, onMutated,
            });
            return;
          }
          await submitBatchCoverJobs(libs, ctl.readPayload, {
            startBtn, navigateOnTaskStart, onMutated,
          });
        };
      },
    });
  }

  /**
   * Opens the single-library first-volume cover extraction modal.
   * @param {{
   *   lib: any,
   *   libID: string,
   *   providerOverride?: string,
   *   libByID?: Map<string, any>,
   *   navigateOnTaskStart?: boolean,
   *   onMutated?: (info: any) => void,
   * }} opts
   */
  function openLibraryCoverModal(opts) {
    const libID = String((opts && (opts.libID || (opts.lib && opts.lib.id))) || '').trim();
    if (!libID) return;
    const lib = (opts && opts.lib) || { id: libID, name: libID, providerType: (opts && opts.providerOverride) || '' };
    const isRemote = typeof hasCloudArchiveCoverSource === 'function'
      ? hasCloudArchiveCoverSource(lib, { providerOverride: opts && opts.providerOverride, libByID: opts && opts.libByID })
      : false;
    openCoverExtractModalCore({
      libs: [lib],
      isBatch: false,
      isRemote,
      navigateOnTaskStart: opts ? opts.navigateOnTaskStart : true,
      onMutated: opts ? opts.onMutated : undefined,
    });
  }

  /**
   * Opens the multi-library batch first-volume cover extraction modal.
   * @param {{
   *   libraries: any[],
   *   libByID?: Map<string, any>,
   *   navigateOnTaskStart?: boolean,
   *   onMutated?: (info: any) => void,
   * }} opts
   */
  function openBatchLibraryCoverModal(opts) {
    const _t = translateCoverText;
    const eligible = filterEligibleCoverLibraries((opts && opts.libraries) || []);
    if (eligible.length === 0) {
      toast(_t('所选书库暂不支持首卷封面提取（请选择独立物理库或含物理子库的联合库）'), 'error');
      return;
    }
    const libByID = opts && opts.libByID;
    const isRemote = eligible.some((lib) => (
      typeof hasCloudArchiveCoverSource === 'function'
        ? hasCloudArchiveCoverSource(lib, { libByID })
        : false
    ));
    openCoverExtractModalCore({
      libs: eligible,
      isBatch: eligible.length > 1,
      isRemote,
      navigateOnTaskStart: opts ? opts.navigateOnTaskStart : true,
      onMutated: opts ? opts.onMutated : undefined,
    });
  }

  /**
   * @param {HTMLButtonElement | null} batchBtn
   * @param {any[]} selectedLibs
   * @param {boolean} busy
   */
  function syncBatchCoverButton(batchBtn, selectedLibs, busy) {
    if (!batchBtn) return;
    const _t = translateCoverText;
    const count = countEligibleCoverLibraries(selectedLibs);
    batchBtn.textContent = _t('批量提取首卷封面 ({count})…', { count });
    batchBtn.disabled = Boolean(busy) || count === 0;
  }

  /**
   * @param {HTMLButtonElement | null} batchBtn
   * @param {() => any[]} getSelectedLibs
   * @param {(libs: any[]) => void} openBatchFn
   */
  function bindBatchCoverButton(batchBtn, getSelectedLibs, openBatchFn) {
    if (!batchBtn) return;
    batchBtn.onclick = () => {
      if (!batchBtn.disabled) openBatchFn(getSelectedLibs());
    };
  }

  // <shard-exports>
  Object.assign(MA.admin, {
    countEligibleCoverLibraries,
    syncBatchCoverButton,
    bindBatchCoverButton,
    openLibraryCoverModal,
    openBatchLibraryCoverModal,
  });
  // </shard-exports>
})(window.__MA_INTERNAL__);
