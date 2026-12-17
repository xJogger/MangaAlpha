# 06 · 前端模块化、阅读器滤镜、电纸书与 Android 壳层双风味契约

> 返回总纲：[docs/INVARIANTS.md](../INVARIANTS.md) ｜ 关联就近指南：[internal/httpserver/AGENTS.md](../../internal/httpserver/AGENTS.md)、[web/reader/AGENTS.md](../../web/reader/AGENTS.md)、[android/AGENTS.md](../../android/AGENTS.md)

## 6. 前端模块化、阅读器与 Android 桥接契约

### 6.1 模块化 `static/ui/src/*.js` 双层行数契约、老旧 WebView（Chrome 80+）兼容与条件面板边界
- **契约红线**：
  - **模块化行数与语法红线**：书架与后台 SPA 拆为按字典序拼接的 6~8 个 `internal/httpserver/static/ui/src/*.js` 模块（架构硬上限 `<= 3500` 行，均衡门禁 `1200..3000` 行，严禁重新提交单体 `static/ui/app.js`）。SPA 与 `static/eink/eink.js` 严禁直调未降级的 `Object.hasOwn`、`Object.groupBy`、`AbortSignal.any`，SPA 严禁使用 ES2021 逻辑赋值（`??=`/`||=`/`&&=`）；`android/app/src/main/assets/reader-return.js` 保持纯 ES5（详见 §6.6）。
  - **CSS 兼容与双主题红线**：`static/ui/app.css` 禁裸写未受 `@supports` 保护的 `:where(`、`:has(`、`color-mix(`，禁将 `:hover` 与 `:focus-visible` 合并同条逗号选择器（Chrome < 86 整条丢弃）；`.field input:not(...):focus` 特异性不得低于基础规则；`.app-root` 仅声明 `overflow-x: clip;` 严禁 `overflow-x: hidden;`（防 Chrome 80–89 破坏 `.topbar`/`.jobs-subnav` 的 `position: sticky`），经 `@supports not (overflow-x: clip) { body { overflow-x: hidden; } }` 兜底防横滚；物理属性替代 `inset`/逻辑属性，`100dvh`/`aspect-ratio` 配 Chrome 80 回退（`.org-header-cover` 固定 `height` 禁 `padding-top: 150%`）；`.cover-warming-frame,` 之后禁硬编码 `#hex`/`rgb(`/ `rgba(`。
  - **Android `WebViewCompat` 内核探测与绕过持久化**：`WebViewCompat` 必先从 UA 提取 `Chrome/<major>.`（兼容华为 ArkWeb `com.huawei.webview` `versionName 14.x/15.x` 实为 Chromium 99+），仅 stock 白名单包（`com.google.android.webview`/`com.android.webview`/`com.android.chrome`）回退解析 `versionName`，未知一律 fail-open（`UNKNOWN_CHROMIUM_MAJOR = -1`），且 `WebView.getCurrentWebViewPackage() == null` 时禁调 `WebSettings.getDefaultUserAgent`；`MainActivity` 在已测 Chromium `>= 80` 收到 `/ui/app.js` `SyntaxError` 须经 `verifySpaAppMountedAfterSyntaxError` 二次校验，`legacyWebViewBypassed` 全分支生效并经 `onSaveInstanceState`（`STATE_LEGACY_WEBVIEW_BYPASSED`）跨重建持久。
  - **书架安全隔离、油猴配对与随机排序分页**：书架 DOM 复用必检 `#library-cards` 的 `data-user-id === shelfUserId`（空串 fail-closed）防切号闪现他号 NSFW 书；`FILTER_CHIP_DEFS` 查值走 `Object.prototype.hasOwnProperty.call`；随机排序前后端判定对齐（`sort.trim().toLowerCase().includes('random')`）并强制禁用无限滚动切普通分页防漏样；油猴配对 Key（`/bgm/userscript/pair`）仅走 URL `#fragment`（严禁 `?key=`），读取后立即 `history.replaceState` 擦除并仅经同源 `postMessage` 通知。
  - **条件面板、实时监控/CD2 与管理后台错误边界**：`renderAdminJobs` 仅在 `/admin/api/ingest-logs` 非空时渲染第 7 胶囊与 `#job-sec-ingest`，空态零渲染保持 6 分区。书库管理页仅提供经 `POST /admin/api/localfs/probe` 实测驱动的本地实时监控开关（含 `openSweepModal` `watchSupported === true` 复选框，即使未勾「记住选择」也先 `PUT /admin/api/libraries/{id}` 持久化 `watchEnabled`；编辑探测瞬态报错须保留原 `watchEnabled`，`readPatch()` 返回 `undefined` 省略字段），**严禁放置外部入库 URL/Token/Webhook 或 Docker Compose 生成器**；跨机配置统一外链 `https://malpha.cc/guide/realtime-watch`；CD2 订阅卡片默认折叠置于「存储源」Tab 底部、非阻塞容错加载、禁回显明文 Token 且排除联合库。`renderAdmin` 以 `try/catch` 兜底 `switch (tab)`，丢弃 `AbortError`/过时/已卸载响应，异常弹 `toast(..., 'error')` 并以双主题错误卡片替换 `.spinner`（`#admin-tab-retry-btn` 调 `route({ reuseAuth: true })`）；全部后台子页写后重绘与 `MANGAALPHA_BGM_OAUTH_DONE` OAuth `postMessage` 回调经 `runAdminSubRender(tab, body, fn)` 包装（校验 `routeSeq`/`body.isConnected`/`currentUserId()`/`state.adminTab`），`renderAdminSources` 校验 `uid === currentUserId()`，顶层 `route()` 兜底未捕获拒绝。
- **易踩坑与破坏面**：单文件突破行数上限、直提单体 `app.js`、误用 ES2021+ 语法或未守卫 CSS 会导致老旧 WebView（Chrome 80–89）启动白屏、样式整条丢弃或吸顶栏失效；盲信厂商 `versionName` 误拦华为 ArkWeb，或跳过 `data-user-id` / `#fragment` / `runAdminSubRender` 会造成切号闪现 NSFW 书、配对 Key 入日志、随机滚动丢书或后台永久卡死在 `.spinner`。
- **守卫单测**：`TestInvariantSourceChokePoints`、`TestInvariantV451Gates`（`internal/httpserver/invariants_gate_test.go`）、`scripts/ui-bundle.cjs --check`、`scripts/invariants-gate.test.cjs`、`scripts/shelf-ui.test.cjs`、`scripts/ui-series-and-covers.test.cjs`、`scripts/ui-libraries-sweep-and-watch.test.cjs`、`scripts/ui-admin-selfupdate-and-feedback.test.cjs`、`scripts/admin-error-boundary.test.cjs`、`ReaderReturnScriptTest`、`WebViewCompatTest`、`WebViewCompatUiTest`。

### 6.2 后台轮询 `routeSeq`/`pollInFlight` 与书架观测器/请求中止契约
- **契约红线**：
  - 全部定时轮询（任务进度、更新横幅、Agent 授权、自更新、端口热切换探测）统一经 `schedulePoll` / `stopPolling` 管理，绑定 `routeSeq` 与 `pollInFlight` 互斥标记且仅在存在活跃任务与页面前台可见时触发；`schedulePoll` 杜绝未捕获 Promise 拒绝并在活跃任务瞬断后退避续轮询。
  - 切路由必调 `teardownShelfObserver()` 断开无限滚动/封面观测器并中止在途书架请求，延迟回调须校验 `state.shelfObserver === observer`；`api()` 在 `fetch` 返回与读取响应体（JSON/text）之后**均须执行 `throwIfAborted()`**，彻底阻断已中止或切号/切页后的过时响应覆写新视图或误触发全局 `401` 跳登录。
- **易踩坑与破坏面**：裸写 `setInterval`/`setTimeout`、漏调 `teardownShelfObserver()` 或漏检 `throwIfAborted()`，会导致息屏亮屏或快切路由后僵尸轮询叠加、过时响应覆盖新页面或误把当前会话踢回登录页。
- **守卫单测**：`scripts/invariants-gate.test.cjs`、`scripts/ui-series-and-covers.test.cjs`、`scripts/ui-admin-selfupdate-and-feedback.test.cjs`、`scripts/shelf-ui.test.cjs`。

### 6.3 阅读器与 Android 同页下载 `singleflight`、用户态重试与无痕/预取边界
- **契约红线**：
  - **同页 `singleflight` 与裁白边 URL**：网页 `RequestManager`（`web/reader/host/ImageSingleflight.ts`）与 Android `ReaderPageStore` 对同页并发加载/预取复用单次 HTTP 下载，预取取消不得打断正在展示页，`LAZY` 任务经 `invokeOnCompletion` 保证未启动即取消时唤醒等待方不挂起；移动端裁白边必须经 `useReaderPageURL` 解析最终 URL。
  - **用户上下文重试与无痕零落盘**：`/api/v2/users/me` 瞬断**严禁回退 `'admin'`**（清 `userContextPromise` 允许重试）；`revalidateUserContext` 检出身份失配须中止在途进度并刷新，遇瞬态异常严禁 flush 旧进度；无痕模式（`?incognito=1`）禁止写入并清空/不触碰 `sessionStorage`/`localStorage` 中的待补发进度队列与返回提示。
  - **邻卷预取避让首屏连接槽**：`prepareEntry` 触发邻卷 `/previous`/`/next` 预取前必须 `await pages` 落定后再发，防止在 HTTP/1.1 6 连接池下与页表和首图争抢连接槽。
- **易踩坑与破坏面**：绕过 `useReaderPageURL` 裸 `fetch`、在共享下载流上误杀展示页或漏 `LAZY` 唤醒会导致 2× 流量/绕过 `low_bw=1`/永久挂起；`/users/me` 错退 `'admin'`、无痕落盘或过早抢发 `/previous`/`/next` 会引发跨号串写进度、无痕泄痕或首图排队卡顿。
- **守卫单测**：`scripts/reader-settings.test.cjs`、`web/reader/progress.e2e.py`（`mobile_autocrop_singleflight_and_low_bw_cache_isolation`）、`ReaderPageStoreHttpDeduplicationTest`、`ReaderPageStoreTest`。

### 6.4 Android `WebResourceResponse` 禁 `300..399` 状态码与条件缓存隔离契约
- **契约红线**：Android `WebViewClient.shouldInterceptRequest` 构造 `WebResourceResponse` **严禁传入 `300..399`（含 `304`）**；`OriginWebRequests` 持内存条件缓存发送 `If-None-Match` 并将服务端 `304` 透明还原为完整 `200` 响应；凡本地 owner 变更或 `sharedOwnerVersion` 变化（含 `syncRemoteCacheOwner()` 先行触发）无条件清空 `revalidationCache`，收到 `200 no-store` 或无校验头响应时主动驱逐旧条目。
- **易踩坑与破坏面**：透传 OkHttp `304` 空响应体给 `WebResourceResponse` 会直接触发 Chromium 白屏/裂图；漏清 `revalidationCache` 或不驱逐 `no-store` 旧条目会在跨号重登或降级占位后复发陈旧校验头。
- **守卫单测**：`OriginWebRequestsTest`（`android/app/src/test/.../shell/OriginWebRequestsTest.java`）。

### 6.5 `NativeReaderActivity` 配置变更保留、`ReaderWrites` 串行写与离线进度隔离契约
- **契约红线**：`AndroidManifest.xml` 中 `NativeReaderActivity` 的 `android:configChanges` 必须保留 `uiMode` 与 `smallestScreenSize`（连同屏幕/旋转/键盘项），防止系统暗亮切换或分屏销毁重建丢失页流；跨阅读器窗口的设置与进度写操作统一经 `ReaderWrites` 全局 `Mutex`（`settings` / `progress`）串行化；离线进度在 `ReaderProgress` 按 `(origin, userId)` 独立分桶持久化并携带单调序号头，`ReaderProgressReplayer.replayIfPending` 按 `(originKey, userId)` 合并在途重放任务。
- **易踩坑与破坏面**：删减 `configChanges`、绕过 `ReaderWrites` 并发写或合并为全局单 key 队列，会导致切暗色/折叠屏展开闪退重开、跨窗设置/进度互相覆盖，或切号/切服后串写进度与并发重复重放。
- **守卫单测**：`NativeReaderLifecycleTest`、`ReaderProgressTest`、`NativeReaderSettingsTest`、`AndroidInvariantsGateTest`。

### 6.6 `reader-return.js` 纯 ES5 兼容、自动让位与网页阅读器返回栈契约
- **契约红线**：
  - **纯 ES5 与自动让位**：Android 注入脚本 `android/app/src/main/assets/reader-return.js` 保持纯 ES5（无 `const`/`let`/`=>`/`?.`/`??`），在无 `url.searchParams`（Android 6 Chromium 44）时走正则回退跳过 `?incognito` 并更新 `?page=`，封面 URL 对齐 `?u=<uid>[&v=<ver>]&defer=1&placeholder=1`；启动及刷新前检测到新版 SPA（`90-cover-loader-and-init.js`）已注册 `window.__mangaalphaOnReaderReturn` 即立即让位（仅服务未升级旧服务端）。
  - **网页阅读器来源清除与 WebKit 返回兜底**：无 `document.referrer` 的全新导航（如地址栏直贴 URL）必须清除 `sessionStorage` 中的 `READER_ENTRY_ORIGIN_KEY` 防继承旧标签来源；在无 Navigation API 的 WebKit 环境下，若 `onPopState` 仅消耗页内 `#hash` 仍停留在 `/reader/*`，必须立即中止等待并 `location.replace(fallbackUrl)` 退出。
- **易踩坑与破坏面**：在 `reader-return.js` 引入 ES6+ 语法、裸 `?placeholder=1` 或移除 `hasNativeReaderReturnHandler()` 会导致老 WebView 报错、封面失缓存或返回首页双跑请求覆写 DOM；直贴 URL 残留来源或 WebKit `#hash` 拦截缺失会让用户按返回键困在阅读器内无法退回书架。
- **守卫单测**：`ReaderReturnScriptTest`、`scripts/invariants-gate.test.cjs`、`scripts/reader-settings.test.cjs`。

### 6.7 网页漫画滤镜烘焙缓存键、单 WebGL2 上下文、移动兼容与省流失效契约
- **契约红线**：
  - **烘焙缓存键与引用计数释放**：缓存键严格为 `(inputSrc, filterSignature, targetWidth, targetHeight)`；`filterSignature` 仅纳改变像素的启用参数，排除 DOM 覆盖层 `rgba` 与未启用子模块；LRU 上限 `120`，经 `pinnedUrls` 保护当前展示 `<img>`，淘汰或省流清空仅标记逐出，待 `unpinUrl` 归零后才 `URL.revokeObjectURL`；`URL.createObjectURL` 后每个 `await`（含 `decoded.decode()`）检 `bake.cancelled` 即刻 revoke 防孤儿 blob。
  - **单 WebGL2 上下文、分块安全与降级**：进程内仅持单个离屏 WebGL2 上下文（`WebGLFilterRenderer.ts`）串行队列；超 `MAX_TEXTURE_SIZE` 安全上限（`min(max, 2048)`）按目标空间分块，`maxCoreWidth/Height` 计入 `2 * padTarget * scale` 与插值支撑/USM 重叠（`>= sharpenRadius + 1`，支持 `scale <= 8` 及边界与 `sharpenRadius <= 6px`），循环前先 `fitsTileLimit` 预判极端缩放提前落回 Canvas2D，`renderTile` 以 `try/finally` 回收纹理与 FBO；临时 2D Canvas 经 `releaseCanvas` 归零释放；`contextLost` 允许 **6 次** 瞬态自愈再永降 Canvas2D（同 sigma 可分离去网 + 1D 可分离 USM `applyCpuUnsharpMask` 响应 `AbortSignal` + 预乘 alpha 透明保护）；WebP 质量固定 `0.96`。
  - **取图隔离、尺寸上限与防抖回切**：复用 `requestManager.requestImage` + `useReaderPageURL`（`blob:`/`data:` 仅本地解码），`subscribeLowBandwidthInvalidation` 清全缓存并中止在途烘焙；目标尺寸受 `MAX_TARGET_DIMENSION = 8192`、`MAX_TARGET_PIXELS = 32_000_000` 与 `DPR <= 3.0` 约束（含关闭 `antiMoire` 时先从源尺寸套上限防超长条 OOM），遵守 `getReaderImageStyling` / `shouldApplyReaderWidth` 与 `roundTo8` 夹紧；首次未就绪/失败（最多短退避 2 次）保留基础 CSS 滤镜；翻页 **`0ms`** 立即烘焙（滑块 `75ms` 防抖），双指缩放 **`>= 1.15`** 无变色时回切高分原图。
  - **色彩一致、系列作用域与 `< 1.8 KB` 垫片**：NeeView HSV / `ColorSelect` / GLSL 色相矩阵数学公式与双端精度基线详见 `07 §6.10`（改动须同步 `tests/fixtures/manga-filter-golden.json` 并过 `scripts/export-filter-golden.cjs --check`）；`customFilter` 归属 `IReaderSettingsManga` 按系列作用域，绝不隐式写全局；`web/reader/host/reader-compat-polyfill.js` 严格 **`< 1.8 KB`**、由 `apply-host.py` 内联 `<head>` 先于 ES 模块执行且垫片不可枚举（不注入 `Map.groupBy`），Vite 目标 `['es2022', 'chrome95', 'safari15.4']`，`KomgaHostBridge.ts` 禁直调 `Object.hasOwn`。
- **易踩坑与破坏面**：混入 `rgba`/禁项、每页新建 WebGL 上下文、分块漏重叠/漏 `try/finally`、提前 revoke 展示中 blob、绕过 `useReaderPageURL` 或改公式不跑黄金校验，会导致缓存风暴、GPU 耗尽、长条漫裂图/OOM、接缝亮线、双端观感漂移或旧版 Chromium 115 启动白屏。
- **守卫单测**：`scripts/export-filter-golden.cjs --check`、`scripts/reader-filter.test.cjs`、`scripts/invariants-gate.test.cjs`、`web/reader/progress.e2e.py`（`manga_filters_moire_levels_and_per_series_scope`）。

### 6.8 Android Shizuku 外部更新安装器、掌阅水波纹加固与墨水屏硬件探测三端契约
- **契约红线**：
  - **外部更新安装器**：`res/xml/file_paths.xml` 保留 `<cache-path name="updates" path="updates/" />` 供 `FileProvider` 授权 `ACTION_VIEW` + `ClipData` + `FLAG_GRANT_READ_URI_PERMISSION`；`UpdateInstaller` 持久化活跃 APK 6 小时窗口，仅清理超 6 小时陈旧无关 `.apk` 且**严禁删活跃或同名已校验 APK**；后台下载完成（`!activityResumed`）暂存 `pendingInstallApk` 待 `onResume()` 拉起；仅系统默认或命中已知专用/Shizuku 安装器标「（推荐）」并跳过未知来源预检，排除通用文件管理器。
  - **掌阅水波纹加固**：`SmartOsWaterRipple.send` 在主命令后追加 `epdc-force-next-post-mode 1000063` 并包裹于**独立 `runCatching`**，绝不影响主命令或旧固件。
  - **墨水屏硬件探测（免 ADB/Root）**：`EinkDeviceProbe` 走真白名单 + 敏感黑名单（拦截 `device_name`/`android_id`/`http_proxy`/`wifi_*`/`serial*` 及 `/data/app/`）；`RE_FOUR_PART_NUM` 用 `(?<![0-9.])`/`(?![0-9.])` 准确脱敏粘连/带端口/私有/CGNAT/链路本地 IPv4 与凭据键，仅 `allowVersionEscape = true` 保留固件版本号并保护已有 `v1.2.3.4`；系统 APK/JAR 用 `ZipFile` 随机读匹配 `.dex`/`AndroidManifest.xml`/`lib/*.so`（单文件 `<= 16 MiB`、总预算 `8s`、逐条 `runCatching`），`collectServiceGetters` 守 `deadlineMs`，`getprop` 挂 `<= 1500ms` watchdog `destroyForcibly()`；三端容量严格对齐：**客户端上报 `<= 56 KiB`、HTTP `POST /api/v1/eink/probe` `<= 64 KiB`、服务端单条 `<= 56 KiB`・总计 `<= 192 KiB`（最多 3 台）**。
- **易踩坑与破坏面**：误删活跃 APK、后台直调 `startActivity`、把文件管理器当推荐安装器、合并掌阅异常块、探测退回 `ZipInputStream` 或破坏三端 `56/64/192 KiB` 容量对齐，会导致安装器读包失败/卡死、旧固件翻页失效、探测 OOM/阻塞或泄露隐私/截断符号。
- **守卫单测**：`UpdateInstallerTest`、`SmartOsWaterRippleTest`、`EinkWaterRippleTest`、`EinkDeviceProbeTest`、`TestSanitizeMultilineTextRedactsAndPreservesNewlines`、`TestRecorderEinkProbeRotationExportAndClear`、`TestPostEinkProbeAuthCSRFSizeLimitAndExport`、`scripts/invariants-gate.test.cjs`。

### 6.12 Android 双风味物理隔离（`standard` / `eink`）、`minSdk 23` 边界与无 GPU 纯黑白原生书架契约
- **契约红线**：
  - **双风味分源与零 WebView/Go/`.mabm` 隔离**：`edition` 维度共存 `standard`（`minSdk 26`，`arm64-v8a`，`mangaalpha-arm64.apk`，链 `fk115.aar` + `src/standard/assets/bubble_micro_unet_v2.mabm`）与 `eink`（`minSdk 23`，`arm64-v8a` + `armeabi-v7a`，`mangaalpha-eink.apk`，无 WebView/Go/`.mabm`）；`src/main/java` 与 `src/eink/java` 严禁 `android.webkit` 与 `import mobile.`，`build-eink` 免 Node/Go/`gomobile`，产物零 `libgojni.so`/`libc++_shared.so`/`.mabm`/`Landroid/webkit/`/`Lmobile/`。
  - **`minSdk 23` NDK、ARMv7 Cortex-A9 与 API 兼容红线**：`Application.mk` 锁 `APP_PLATFORM := android-23`、`APP_STL := none`；`Android.mk` 显式列出 6 个 `.cpp` 合入单一 `libmangaresample.so`，`armeabi-v7a` 用 `-march=armv7-a -mfpu=neon -mfloat-abi=softfp` + `4096` 对齐（禁 `-mcpu=cortex-a53`，零 `sdiv`/`udiv`/`vfma`；`bubble_micro_unet_core.cpp` 质心除法必用 `double` 浮点除法禁退化为 64 位软整数除法 `__aeabi_ldivmod`），64 位维持 `16384` 页对齐；`src/main`/`src/eink` 禁未守卫 API 24+ 调用（`java.nio.file`/`Color.luminance(`/`parameterCount`/`Iterable.forEach`），`lintEinkRelease` 将 `NewApi`/`InlinedApi` 设为构建错误。
  - **TLS/TOFU、Session Cookie 持久与内存腾空**：`CompositeX509TrustManager` 仅实现 API 1+ `X509TrustManager`（保留 Conscrypt 3 参重载），内嵌 `isrg_root_x1.pem`/`isrg_root_x2.pem` 裁剪过期 `DST Root CA X3`；自建服走 `ServerHttp.client()`（按 `origin` TOFU 钉扎 + `CompositeHostnameVerifier`），公网更新走 `ServerHttp.publicHttpsClient()`（`allowTofu = false`）与 `BuildConfig.UPDATER_APK_ASSET`；`eink` 专版 `PlatformCookieStore` 刻意持久化无 `Expires`/`Max-Age` 会话 Cookie 抗 512 MB 电纸书 LMK 杀后台掉登录，`connectAndCheckOrigin` 切服/切号时主动清理旧 Cookie 与缓存；`EinkBookshelfActivity` **所有进入 `NativeReaderActivity` 的入口前均须调用 `EinkCoverLoader.evictMemoryForReader()`** 腾空内存位图防 OOM。
  - **无 GPU 纯黑白 UI、`EinkModalSheet` 与 VeraDroid 刷新顺序**：`eink` 备齐 5 档非 `-v26` 纯黑白位图图标；原生 UI 严守 `#000000`/`#FFFFFF`、零 `ripple(`/`shadow(`/`alpha(<1f)`/`LazyVerticalGrid`，保留 `EinkSettingsScreen` 9 参契约；`EinkModalSheet` 的 `SubcomposeLayout` 测高探针必须 `clearAndSetSemantics {}` 且绝不 `place`（防无障碍重复朗读）；`EinkRefreshHelper.vendorProbes()` 将 VeraDroid `android.eink.EpdHint.refresh(0x12)`（`Strategy.HARDWARE_VERADROID`）注册在 **`onyxFrameworkRefresh()` 之后、`onyxRegionRefresh()` 之前**，`EinkDeviceProbe` 同步纳管 `EpdHint`/`EinkConfig`/`OecConfig`。
- **易踩坑与破坏面**：混入 WebView/API 24+ 调用、启用 `-mcpu=cortex-a53` 或引入 64 位整型除法、硬编码更新包名、切入阅读器漏调 `evictMemoryForReader()`、不持久会话 Cookie 或颠倒 VeraDroid 探针顺序，会导致 `eink` 体积暴涨、Android 6/7 启动崩溃、Cortex-A9 `SIGILL`/链接失败、512 MB 电纸书 OOM 或杀后台掉登录。
- **守卫单测**：`scripts/invariants-gate.test.cjs`、`scripts/extended-workflows.test.cjs`、`scripts/verify-android-eink-apk.sh`、`TlsAndTofuTrustManagerTest`、`EinkPlatformCookieStoreTest`、`EinkCoverLoaderTest`、`EinkRefreshHelperTest`、`EinkDeviceProbeTest`、`EinkBookshelfLifecycleTest`、`gradle -p android --no-daemon :app:lintEinkRelease :app:testStandardDebugUnitTest :app:testEinkDebugUnitTest`。
