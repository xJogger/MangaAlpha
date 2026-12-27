/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// INVARIANT(§6.16)

export const READER_HOST_EN_DICT: Record<string, string> = {
    // Common & Navigation
    '阅读器 · MangaAlpha': 'Reader · MangaAlpha',
    '返回书架': 'Back to Bookshelf',
    '返回阅读': 'Back to Reader',
    '返回账号设置': 'Back to Account Settings',
    '返回详情页': 'Back to Series',
    '全局阅读器设置': 'Global Reader Settings',
    '关闭': 'Off',
    '取消': 'Cancel',
    '确认': 'Confirm',
    '重试': 'Retry',
    '重置': 'Reset',
    '跳转': 'Jump',
    '忽略': 'Dismiss',
    '更多': 'More',
    '收起': 'Collapse',
    '展开': 'Expand',
    '跨设备进度提示': 'Cross-device progress notice',
    '其他设备已读到第 {page} 页': 'Other device reached page {page}',

    // Page Favorites Toolbar Control
    '收藏本页': 'Favorite Page',
    '取消收藏本页': 'Remove Page Favorite',
    '收藏当前双页': 'Favorite Spread Pages',
    '☆ 收藏左页（第 {page} 页）': '☆ Favorite Left Page (Page {page})',
    '★ 取消左页收藏（第 {page} 页）': '★ Unfavorite Left Page (Page {page})',
    '☆ 收藏右页（第 {page} 页）': '☆ Favorite Right Page (Page {page})',
    '★ 取消右页收藏（第 {page} 页）': '★ Unfavorite Right Page (Page {page})',
    '已收藏第 {page} 页': 'Favorited page {page}',
    '已取消第 {page} 页收藏': 'Removed page {page} favorite',
    '单页收藏操作失败': 'Failed to update page favorite',

    // Reader entry, legacy route & encrypted archive unlock (KomgaReaderApp)
    '无法打开阅读器': 'Unable to Open Reader',
    '旧版阅读链接已失效': 'Legacy Reader Link Expired',
    '该地址使用旧版临时编号，刷新或在新标签页中直接打开无法定位对应漫画卷。请返回书架重新进入。':
        'This URL uses a legacy temporary ID and cannot resolve the volume after reload or in a new tab. Please reopen it from the bookshelf.',
    '之前保存的密码未能解压此文件，请重新输入密码。':
        'The saved password could not extract this archive. Please enter the password again.',
    '请输入解压密码': 'Please enter the archive password',
    '解压密码验证失败，请重试': 'Archive password verification failed. Please try again.',
    '压缩包已加密，请输入解压密码': 'Encrypted Archive — Enter Password',
    '解压密码': 'Archive Password',
    '输入此压缩包的解压密码': 'Enter password for this archive',
    '验证通过后将自动记住并与该漫画绑定，同文件夹其它加密文件会自动尝试复用。':
        'Once verified, this password is saved for this manga and automatically reused for other encrypted files in the same folder.',
    '隐藏密码': 'Hide password',
    '显示密码': 'Show password',
    '正在验证…': 'Verifying…',
    '解锁并记住': 'Unlock & Remember',

    // Bridge errors (KomgaGraphqlShim / ReaderPageUrlPolicy)
    '未找到该系列下的漫画卷': 'Volume not found in this series',
    '未找到对应的漫画系列上下文，请从书架重新打开':
        'Series context not found. Please reopen from the bookshelf.',
    '未找到章节缓存 (#{chapterId})': 'Chapter cache not found (#{chapterId})',
    '已取消输入压缩包密码': 'Archive password entry canceled',
    '请重新打开阅读器后再试': 'Please reopen the reader and try again',
    '请求失败': 'Request failed',

    // Low-Bandwidth Setting
    '省流模式': 'Low-Bandwidth Mode',
    '管理员已全服强制开启省流模式': 'Enforced globally by the administrator',
    '当前卷已临时开启省流模式，取消勾选将关闭并恢复原图。':
        'Temporarily enabled for this volume; uncheck to restore original images.',
    '页面最大宽度 1280px，JPEG 75%。': 'Max width 1280px, JPEG 75%.',
    '保存省流模式失败': 'Failed to save low-bandwidth setting',

    // Settings Host Patch (double spreads / per-series scope)
    '默认调整双页错位': 'Offset double spreads by default',
    '跟随全局': 'Global default',
    '跟随全局默认': 'Following Global Default',
    '本漫画单独设置': 'Per-Series Override',
    '恢复跟随全局': 'Follow Global',
    '设为全局默认': 'Set as Global',

    // Manga Filters & Anti-Moire (MangaFilterSettings / ReaderFilterTypes / ReaderFilterQuickControl)
    '漫画滤镜': 'Manga Filters',
    '漫画滤镜与抗撞网': 'Manga Filters & Anti-Moire',
    'GPU 烘焙：去网纹、缩放、锐化与调色一次完成':
        'GPU-baked: descreen, scale, sharpen, and tone in one pass',
    '全局默认滤镜': 'Global Default Filter',
    '未单独设置滤镜的作品都会使用这里的配置。':
        'All series without custom filter settings use this configuration.',
    '修改任意选项后会为本漫画创建独立配置。':
        'Changing any option creates an independent configuration for this series.',
    '当前配置只影响本漫画，不会改动全局默认。':
        'These settings apply only to this series and will not alter global defaults.',
    '预设': 'Presets',
    '原图关闭': 'Original (Off)',
    '纯净抗撞网': 'Pure Anti-Moire',
    '面向高清数字原稿：仅做 Mitchell 抗撞网缩放，不模糊、不锐化、不改色':
        'For high-res digital masters: Mitchell anti-moire scaling only, no blur, sharpen, or color shift',
    '抗撞网清晰': 'Crisp Anti-Moire',
    '强力去网': 'Strong Descreen',
    '黑白漫提纯': 'Clean B&W',
    '护眼暖纸': 'Warm Paper',
    '暗夜柔光': 'Soft Night',
    'Lanczos3（锐利）': 'Lanczos3 (Sharp)',
    'Spline36（平稳）': 'Spline36 (Balanced)',
    'Mitchell（柔和去网）': 'Mitchell (Soft Descreen)',
    'Bicubic（经典）': 'Bicubic (Classic)',
    'Bilinear（最快）': 'Bilinear (Fastest)',
    'Area（区域平均）': 'Area (Box Average)',
    '纯白': 'Pure White',
    '暖米': 'Warm Cream',
    '羊皮': 'Parchment',
    '浅绿': 'Soft Green',
    '抗撞网 / 去网纹': 'Anti-Moire / Descreen',
    '缩放插值': 'Resampling Filter',
    '去网强度': 'Descreen Strength',
    '仅大图缩小时自适应生效（推荐）': 'Scale-adaptive for downscaling only (recommended)',
    '不放大超过原图分辨率': 'Do not upscale beyond native resolution',
    'USM 锐化': 'USM Sharpen',
    '锐化强度': 'Sharpen Amount',
    '锐化半径': 'Sharpen Radius',
    '锐化阈值': 'Sharpen Threshold',
    '色阶（Levels）': 'Levels',
    '黑场': 'Black Point',
    '白场': 'White Point',
    '中间调': 'Midtones',
    '输出黑场': 'Output Black',
    '输出白场': 'Output White',
    '单色 / 纸张着色': 'Monochrome / Paper Tint',
    '单色强度': 'Monochrome Strength',
    '纸张颜色': 'Paper Color',
    '纸张颜色 {label}': 'Paper color {label}',
    '自定义纸张颜色': 'Custom paper color',
    '色彩基调': 'Color Tone',
    '启用色彩基调': 'Enable Color Tone',
    '暗部颜色': 'Shadow Color',
    '亮部颜色': 'Highlight Color',
    '基调强度': 'Tone Strength',
    '去色程度': 'Desaturation',
    'HSV 与色彩选择': 'HSV & Selective Color',
    '启用 HSV 调整': 'Enable HSV',
    '色相旋转': 'Hue Shift',
    '饱和度调整': 'Saturation',
    '明度调整': 'Value / Brightness',
    '启用色彩选择': 'Enable Selective Color',
    '目标色相': 'Target Hue',
    '色彩范围': 'Color Range',
    '过渡曲线': 'Falloff Curve',
    '去网 {amount}%': 'Descreen {amount}%',
    '锐化 {amount}%': 'Sharpen {amount}%',
    '色阶': 'Levels',
    '单色': 'Mono',
    '色彩调整': 'Color Adjust',
    '原图': 'Original',
    '抗撞网已开启': 'Anti-Moire On',
    '一键抗撞网清晰': 'Quick Anti-Moire',
    '调色与抗撞网': 'Filters & Moire',

    // Bubble Magnifier & Free Loupe
    '放大镜': 'Magnifier',
    '智能气泡放大': 'Smart Bubble Magnifier',
    '智能气泡': 'Smart Bubble',
    '局部放大镜': 'Loupe Magnifier',
    '放大镜 · {summary}': 'Magnifier · {summary}',
    '局部放大镜 · {zoom}': 'Loupe · {zoom}',
    '智能气泡 · 自动': 'Smart Bubble · Auto',
    '智能气泡 · {zoom}x': 'Smart Bubble · {zoom}x',
    '气泡放大': 'Bubble Magnifier',
    '放大的气泡': 'Magnified speech bubble',
    '上一个气泡': 'Previous bubble',
    '下一个气泡': 'Next bubble',
    '局部': 'Local',
    '关闭气泡放大': 'Close bubble magnifier',
    '当前浏览器或设备硬件不支持气泡放大（需现代浏览器 WebAssembly SIMD 支持）':
        'This browser or device does not support Smart Bubble magnification (requires WebAssembly SIMD).',
    '{message}（智能气泡已灰显，仍可自由切换并使用局部放大镜）':
        '{message} (Smart Bubble is disabled; Loupe Magnifier remains available.)',
    '智能气泡需要浏览器支持 WASM SIMD': 'Smart Bubble requires browser WASM SIMD support',
    '智能气泡需要浏览器支持 WASM SIMD，可直接使用局部放大镜':
        'Smart Bubble requires WASM SIMD; Loupe Magnifier works directly.',
    'PC 端按住 {keyLabel} 键可临时启用局部放大镜':
        'Hold {keyLabel} on desktop to use Loupe temporarily',
    'PC 端按住 {keyLabel} 键可随时临时启用局部放大镜':
        'Hold {keyLabel} on desktop anytime to use Loupe temporarily',
    '可选择「智能气泡」自动识别对白框浮起放大，或切换零 AI / 零 WASM 依赖的「局部放大镜」自由查看页面细节。':
        'Use Smart Bubble to detect and pop out speech bubbles automatically, or switch to the zero-AI Loupe Magnifier for freehand detail zoom.',
    '放大模式': 'Magnifier Mode',
    '已关闭放大功能，不拦截页面点击、右键、长按或快捷键。':
        'Magnification is off; page taps, right-clicks, long presses, and shortcuts are untouched.',
    '显示识别轮廓': 'Show detected outlines',
    '桌面悬停自动放大': 'Auto-zoom on desktop hover',
    '开启后鼠标悬停气泡 80ms 自动弹出原位贴纸，移出气泡自动收起（默认关闭）。':
        'Pop up the cutout sticker after hovering a bubble for 80ms and close on leave (off by default).',
    '展示样式': 'Display Style',
    '气泡展示样式': 'Bubble display style',
    '原位异形贴纸（推荐）': 'In-Place Cutout Sticker (Recommended)',
    '经典浮窗卡片': 'Classic Floating Card',
    '原位异形贴纸沿漫画气泡墨线透明抠图浮起，双击贴纸可循环切换倍率；也可切回经典矩形卡片。':
        'Cutout sticker traces speech bubble ink lines cleanly; double-click to cycle zoom, or switch to the classic card.',
    '放大倍数': 'Zoom Level',
    '气泡放大倍数': 'Bubble zoom level',
    '自适应': 'Auto',
    '1.5 倍': '1.5x',
    '2 倍': '2x',
    '2.5 倍': '2.5x',
    '3 倍': '3x',
    '自适应会尽量填满可用空间；手动倍数会在不超出屏幕的前提下自动收敛。方向键顺序跟随当前阅读方向。':
        'Auto fills available space; manual zoom clamps to fit the viewport. Arrow keys follow the reading direction.',
    '默认倍率': 'Default Zoom',
    '局部放大默认倍率': 'Default loupe zoom',
    '视窗尺寸': 'Loupe Size',
    '紧凑': 'Compact',
    '标准': 'Medium',
    '大窗': 'Large',
    'PC 按住快捷键': 'Desktop Hold Hotkey',
    '请按单键（Esc 取消）': 'Press a key (Esc to cancel)',
    '当前：{keyLabel}（点击修改）': 'Current: {keyLabel} (Click to change)',
    '重置默认 Z': 'Reset to Z',
    '请按单个按键，不要搭配 Ctrl / Alt / Meta 组合键':
        'Press a single key without Ctrl, Alt, or Meta modifiers',
    '该按键已与阅读器快捷键冲突，请更换其他按键':
        'This key conflicts with a reader hotkey. Choose another key.',
    '该按键为翻页或系统保留键，请更换其他单键':
        'This key is reserved for navigation or system controls. Choose another key.',
    '暂不支持该按键，请选择字母、数字或常用符号键':
        'Unsupported key. Choose a letter, number, or common symbol key.',
    'PC 端：按住 {keyLabel} 键或右键拖动即可跟手放大，滚轮实时调节 1.5x~4.0x 倍率；Shift + 右键保留浏览器原生菜单。':
        'Desktop: hold {keyLabel} or right-drag to magnify, scroll wheel adjusts 1.5x–4.0x; Shift + right-click opens browser menu.',
    '手机端：单指长按漫画页面约 350ms 后拖动即可放大（自动上移避开手指），双指触屏立即取消并让位双指缩放。':
        'Mobile: long-press a page for ~350ms and drag to magnify (auto-offset above finger); two fingers cancel for pinch-zoom.',

    // Streaming Load Status & EPUB Cards
    '页面较大，本次临时开启省流模式': 'Large page — enable Low-Bandwidth for this volume',
    '115 网盘串流': '115 Cloud Stream',
    'WebDAV 串流': 'WebDAV Stream',
    'Google Drive 串流': 'Google Drive Stream',
    '远端 MangaAlpha 串流': 'Remote MangaAlpha Stream',
    'Suwayomi 串流': 'Suwayomi Stream',
    '本地归档': 'Local Archive',
    '联合书库': 'Union Library',
    '正在解析归档目录索引…': 'Parsing archive index…',
    '正在读取归档目录索引…': 'Reading archive index…',
    '正在解析归档目录…': 'Parsing archive directory…',
    '正在从网络源拉取数据分块…': 'Streaming data chunks from remote…',
    '正在准备远程页面数据…': 'Preparing remote page data…',
    '正在拉取分块…': 'Fetching chunks…',
    '正在解压漫画页面…': 'Decompressing comic page…',
    '正在解压页面图像…': 'Decompressing page image…',
    '正在解压页面…': 'Decompressing page…',
    '正在渲染 PDF 页面…': 'Rendering PDF page…',
    '正在打开漫画章节…': 'Opening volume…',
    '正在缓冲图像数据…': 'Buffering image data…',
    '正在从 Google Drive 流式拉取数据分块…': 'Streaming chunks from Google Drive…',
    '正在向 115 网盘请求直链并拉取数据分块…': 'Requesting 115 link and fetching chunks…',
    '正在从 WebDAV 流式拉取数据分块…': 'Streaming chunks from WebDAV…',
    '当前存储层读取失败，正在自动切换备用层…': 'Primary storage failed; switching to fallback layer…',
    '当前存储层读取失败，正在切换备用层重试…': 'Primary storage failed; retrying fallback layer…',
    '正在获取远端书库页面目录…': 'Fetching page list from remote library…',
    '正在从远端书库拉取页面图像…': 'Streaming page image from remote library…',
    '已读取 {size}': 'Read {size}',
    '已发现 {count} 页': '{count} pages found',
    '已耗时 {seconds}s': 'Elapsed {seconds}s',
    '第 {page} 页 · 正在接收图像…': 'Page {page} · Receiving image…',
    '第 {page} 页 · {status}': 'Page {page} · {status}',
    '已缓冲 {size}': 'Buffered {size}',
    'EPUB · 文本': 'EPUB · Text',
    '该文件为文字排版型 EPUB，不支持漫画按页阅读':
        'Reflowable text EPUB is not supported in the comic page viewer',
    '可下载原 EPUB 文件至电子书阅读器打开，或通过 Kobo 无线同步原样阅读。':
        'Download the original EPUB to open in an e-reader, or sync it wirelessly via Kobo.',
    'EPUB · DRM': 'EPUB · DRM',
    '该 EPUB 受 DRM 加密保护，暂不支持在线阅读':
        'This EPUB is DRM-protected and cannot be read online',
    '受版权加密保护的 EPUB 无法在线解析图片页面，可下载原文件至已授权的阅读器打开。':
        'DRM-encrypted EPUB pages cannot be extracted online. Download the original file for an authorized reader.',
    'EPUB 解析失败': 'EPUB Parse Error',
    'EPUB 文件结构损坏或无法解析': 'Unable to parse this EPUB file',
    '无法读取该 EPUB 的目录或页面结构，请检查源文件是否完整。':
        'Could not read the spine or page structure. Verify that the source file is intact.',
    '当前分卷：{bookName}': 'Volume: {bookName}',
    '下载原 EPUB': 'Download EPUB',
    '跳至：{name}': 'Jump to: {name}',
    '正在切换…': 'Switching…',
    '跳过此卷，阅读下一卷': 'Skip to Next Volume',
    '当前已是该系列的最后一卷。': 'This is the last volume in the series.',
};

export const READER_HOST_EN_ERROR_CODES: Record<string, string> = {
    // Archive encryption & password unlock
    ARCHIVE_PASSWORD_REQUIRED: 'This archive is encrypted. Enter a password to unlock it.',
    ARCHIVE_PASSWORD_INVALID: 'Incorrect archive password. Please verify and try again.',
    EMPTY_PASSWORD: 'Password cannot be empty.',
    PASSWORD_REQUIRED: 'A password is required to continue.',
    INVALID_PASSWORD: 'Password is incorrect or does not meet requirements.',
    ENCRYPTED_ARCHIVE: 'The archive is encrypted and requires a valid password to read.',
    VIRTUAL_UNLOCK_UNSUPPORTED:
        'Upstream encrypted archive password proxy unlock is not supported for this virtual library provider.',
    VIRTUAL_BOOK_NO_ARCHIVE_FILE:
        'Virtual remote mount books do not have an underlying physical archive stream for physical-only operations.',

    // Rate limiting, auth & permissions
    TOO_MANY_REQUESTS: 'Too many requests. Please wait a moment and try again.',
    RATE_LIMITED: 'Rate limited by the upstream service. Please try again later.',
    NOT_FOUND: 'The requested resource was not found or is not accessible.',
    FORBIDDEN: 'You do not have permission to perform this action.',
    UNAUTHORIZED: 'Authentication required or session expired. Please sign in.',
    CSRF_REJECTED: 'Cross-origin write request was rejected by CSRF protection. Reload and retry.',
    USER_CONTEXT_MISMATCH: 'Active user context changed. Reload the page and try again.',
    NSFW_BLOCKED: 'This content is rated NSFW and blocked by the current policy.',
    LIBRARY_HIDDEN: 'The target library is hidden or disabled and cannot be used for this action.',
    SESSION_ERROR: 'Failed to create or verify the login session. Please sign in again.',

    // Request validation & archive/page errors
    INVALID_REQUEST: 'Invalid request parameters. Check your input and try again.',
    INVALID_JSON: 'Malformed JSON request body.',
    INVALID_PAGE: 'Invalid page number. Page numbers start at 1.',
    INVALID_PROGRESS: 'Invalid reading progress payload, ordering header, or timestamp.',
    INVALID_PROVIDER: 'Unsupported library storage provider type.',
    INVALID_ARCHIVE: 'The archive is corrupted or malformed and cannot be parsed.',
    EMPTY_ARCHIVE: 'No readable image pages were found inside this archive.',
    UNSUPPORTED_ARCHIVE: 'Unsupported archive format.',
    UNSUPPORTED_MEDIA_TYPE: 'Unsupported media type.',
    INVALID_ZIP: 'The ZIP/CBZ archive is corrupted or malformed and cannot be parsed.',
    INVALID_RAR: 'The RAR archive is corrupted or malformed and cannot be parsed.',
    SOLID_RAR_NOT_SUPPORTED: 'Solid RAR archives are not supported for streaming reads. Repack as non-solid RAR or CBZ.',
    MULTI_VOLUME_RAR_NOT_SUPPORTED: 'Multi-volume RAR archives are not supported for streaming reads.',
    INVALID_PDF: 'The PDF file is corrupted or cannot be parsed.',
    PDF_PASSWORD_NOT_SUPPORTED: 'Password-protected PDF files are not supported for online reading.',
    INVALID_EPUB: 'The EPUB file is malformed or corrupted and cannot be parsed.',
    EPUB_REFLOW_UNSUPPORTED: 'Reflowable text EPUB is not supported in the comic reader. Download the file or use Kobo/OPDS.',
    EPUB_DRM_UNSUPPORTED: 'This EPUB is DRM-protected and cannot be read online. Download the original file instead.',
    PAGE_TOO_LARGE: 'The requested page image exceeds the maximum safe size limit.',
    PAYLOAD_TOO_LARGE: 'Request payload exceeds the maximum allowed size.',
    REQUEST_TOO_LARGE: 'The request body exceeds the maximum allowed size.',
    RANGE_NOT_SUPPORTED: 'The upstream storage server does not support HTTP Range requests required for streaming reads.',

    // Remote mount & upstream/server status
    REMOTE_MOUNT_DISABLED: 'Downstream library mounting is disabled on the upstream server.',
    MOUNT_FORBIDDEN: 'This account lacks mount permission for the target library, or the library cannot be exported.',
    REMOTE_SELF_MOUNT_LOOP: 'Cannot mount this MangaAlpha instance onto itself.',
    REMOTE_MOUNT_CYCLE_DETECTED: 'Remote mount cycle detected or maximum 3-hop chain depth exceeded.',
    REMOTE_READ_FAILED: 'Failed to read data from remote storage. Check connectivity and try again.',
    UPSTREAM_UNAVAILABLE: 'The upstream server is temporarily unavailable. Please try again later.',
    REQUEST_CANCELED: 'The request was canceled by the client.',
    REQUEST_TIMEOUT: 'The request timed out. Check network or upstream responsiveness and retry.',
    SEARCH_INDEX_UNAVAILABLE: 'The full-text search index is currently rebuilding. Please retry shortly.',
    DATABASE_ERROR: 'A database error occurred. Please retry or check the diagnostics log.',
    DB_UNAVAILABLE: 'The database service is temporarily unavailable.',
    METHOD_NOT_ALLOWED: 'HTTP method not allowed for this endpoint.',
    BAD_GATEWAY: 'Bad gateway while contacting the upstream service. Please try again later.',
    GATEWAY_TIMEOUT: 'Gateway timed out while waiting for the upstream service.',
    INTERNAL_ERROR: 'An internal server error occurred. Please try again later.',
    SERVICE_UNAVAILABLE: 'The service is temporarily unavailable. Please try again later.',
};
