// INVARIANT(§6.16)
/** @param {MangaAlphaInternal} MA */
(function (MA) {
  'use strict';
  /** @returns {Record<string, string>} */
  function getVirtualChaptersEnDict() {
    return {
      '单包多话合集 · 共 {count} 话': 'Single-Archive Multi-Chapter · {count} chapters',
      '已读 {read}/{total} 话': '{read}/{total} read',
      '合集包 · {count} 话 · 已读 {read}/{count}': 'Pack · {count} ch. · {read}/{count} read',
      '展开章节': 'View Chapters',
      '话列表（{n}）': 'Chapters ({n})',
      '{start}-{end}话': 'Ch. {start}-{end}',
      '全部 ({count})': 'All ({count})',
      '定位续读话': 'Jump to Resume',
      '继续阅读：{title}': 'Continue: {title}',
      '开始阅读：{title}': 'Start: {title}',
      '从第一话重读：{title}': 'Reread: {title}',
      '从第一话重读': 'Reread from Ch. 1',
      '解析包内章节': 'Parse Chapters',
      '重新解析章节': 'Re-parse Chapters',
      '解析中…': 'Parsing…',
      '下载整包原文件': 'Download Full Archive',
      '已解析出 {count} 个包内章节': 'Parsed {count} chapters',
      '未检测到多话子文件夹，保持单卷显示': 'No multi-chapter subfolders found; kept as single volume',
      '暂无包内章节记录。': 'No chapters found.',
      '虚拟分话共享父级压缩包，请下载整包原文件。': 'Virtual chapters share one parent archive; download the full archive.',
      '批量解析合集包章节': 'Batch Parse Pack Chapters',
      '仅读取 ZIP/CBZ 与非固实 RAR/CBR 目录头，识别多话合集并生成虚拟分话；跳过 PDF、EPUB 与已解析项。': 'Reads only ZIP/CBZ and non-solid RAR/CBR headers to generate virtual chapters; skips PDF, EPUB, and parsed items.',
      '强制重新解析全部归档': 'Force re-parse all archives',
      '该书库含远程存储，解析目录头会产生远程流量，确认继续？': 'This library uses remote storage. Reading archive headers consumes remote traffic. Continue?',
      '确认远程流量': 'Confirm Remote Traffic',
      '开始解析': 'Start Parsing',
      '取消任务': 'Cancel Task',
      '待开始': 'Idle',
      '进度：{done}/{total} ({pct}%)': 'Progress: {done}/{total} ({pct}%)',
      '多话合集：{count}': 'Packs: {count}',
      '单卷：{count}': 'Single: {count}',
      '跳过：{count}': 'Skipped: {count}',
      '失败：{count}': 'Failed: {count}',
      '当前：{name}': 'Current: {name}',
      '批量解析任务已启动': 'Batch parse started',
      '批量解析已完成': 'Batch parse completed',
      '批量解析任务已取消': 'Batch parse canceled',
      '该书库已有批量解析任务正在运行': 'Batch parse is already running',
    };
  }
  /** @returns {Record<string, string>} */
  function getVirtualChaptersErrorEnDict() {
    return {
      ALREADY_RUNNING: 'A virtual chapters parse job is already running for this library.',
      ARCHIVE_UNAVAILABLE: 'Archive service is currently unavailable. Please try again later.',
      BATCH_SERVICE_UNAVAILABLE: 'Virtual chapters batch parser service is not initialized.',
      REMOTE_TRAFFIC_CONFIRM_REQUIRED: 'This library uses remote storage. Confirm remote header traffic before starting batch parsing.',
      UNSUPPORTED_LIBRARY: 'This library type does not support local archive virtual-chapter parsing.',
      VIRTUAL_CHAPTER_FILE_UNAVAILABLE: 'Virtual chapters share a parent archive file. Download the parent book archive instead.',
    };
  }
  if (MA && MA.i18n && typeof MA.i18n.extendLocale === 'function') {
    MA.i18n.extendLocale('en', getVirtualChaptersEnDict, getVirtualChaptersErrorEnDict);
  }
})(window.__MA_INTERNAL__);
