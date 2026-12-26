// INVARIANT(§6.16)
/** @param {MangaAlphaInternal} MA */
(function (MA) {
  'use strict';

  /** @returns {Record<string, string>} */
  function getAdminEnDict() {
    return {
      '管理后台': 'Admin',
      '概览': 'Overview',
      '书库管理': 'Libraries',
      '存储源': 'Sources',
      '远端挂载': 'Remote Mounts',
      '元数据刮削': 'Metadata',
      '后台任务': 'Jobs',
      '系统设置': 'Settings',
      '用户管理': 'Users',
    };
  }

  if (MA && MA.i18n && typeof MA.i18n.extendLocale === 'function') {
    MA.i18n.extendLocale('en', getAdminEnDict);
  }
})(window.__MA_INTERNAL__);
