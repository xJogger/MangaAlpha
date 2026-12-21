# 06 · 前端模块化、阅读器滤镜、电纸书与 Android 壳层双风味契约

> 返回总纲：[docs/INVARIANTS.md](../INVARIANTS.md) ｜ 关联就近指南：[internal/httpserver/AGENTS.md](../../internal/httpserver/AGENTS.md)、[web/reader/AGENTS.md](../../web/reader/AGENTS.md)、[android/AGENTS.md](../../android/AGENTS.md)

## 6. 前端模块化、阅读器与 Android 桥接契约

### 6.1 模块化 `static/ui/src/*.js` 双层行数契约、老旧 WebView（Chrome 80+）兼容与条件面板边界
- **契约红线**：
  - **模块化行数与语法红线**：SPA 拆为 6~8 个 `internal/httpserver/static/ui/src/*.js` 模块（架构上限 `<= 3500` 行，均衡 `1200..3000` 行，严禁恢复单体 `static/ui/app.js`；设置页「已移除作品与单卷的用户历史记录」卡片与详情页恢复横幅助手放在 `25-detail-modals-book.js` 并由 `40-admin-scrape-jobs-settings-users.js` 轻量非阻塞挂载以防突破 3000 行上限）。SPA 与 `eink.js` 严禁直调未降级 `Object.hasOwn`/`Object.groupBy`/`AbortSignal.any`，SPA 禁 ES2021 逻辑赋值（`??=`/`||=`/`&&=`）；`reader-return.js` 守纯 ES5（`§6.6`）。
  - **CSS 兼容与双主题红线**：`app.css` 禁裸写未受 `@supports` 保护的 `:where(`/`:has(`/`color-mix(`，禁合并 `:hover` 与 `:focus-visible` 同条选择器（Chrome < 86 整条丢弃）；`.field input:not(...):focus` 特异性不低于基础规则；`.app-root` 仅用 `overflow-x: clip;` 禁 `overflow-x: hidden;`（保 Chrome 80–89 `position: sticky`），经 `@supports not (overflow-x: clip)` 兜底 `body`；物理属性替代逻辑属性，`100dvh`/`aspect-ratio` 配回退；`.cover-warming-frame,` 后禁硬编码颜色字面量。
  - **Android `WebViewCompat` 内核探测**：必先从 UA 提取 `Chrome/<major>.`（兼容华为 ArkWeb 低 `versionName` 实为 Chromium 99+），仅 stock 白名单包回退读 `versionName`，未知一律 fail-open（`-1`），`getCurrentWebViewPackage() == null` 时禁调 `getDefaultUserAgent`；Chromium `>= 80` 遇 `/ui/app.js` `SyntaxError` 须二次校验挂载态，`legacyWebViewBypassed` 全分支生效并经 `onSaveInstanceState` 持久。
  - **跨账号 DOM 隔离、随机分页、配对 `#fragment` 与后台错误边界**：书架 DOM 复用必验 `#library-cards` 的 `data-user-id === shelfUserId`（空串 fail-closed）防切号闪现他号 NSFW 书；`FILTER_CHIP_DEFS` 走 `hasOwnProperty`；随机排序前后端对齐并强制切普通分页防无限滚动漏样；视图级 `#f-nsfw` 仅 `allowNsfw && showNsfw` 可见且不改全局设置；`bindBackdropDismiss` 须按下/松开/点击均在遮罩才关，多层 `Escape` 守 `confirmModal > 浮层菜单 > openModal` 栈序；油猴配对 Key 仅走 `#fragment`（严禁 `?key=`），读后即 `history.replaceState` 擦除并仅同源 `postMessage`。条件面板按数据渲染（空入库日志不增分区）；书库管理仅提供经 `localfs/probe` 实测的本地监控开关（探测报错留原 `watchEnabled`），**严禁放置外部入库 Token/Webhook 或 Docker Compose 生成器**；CD2 卡片非阻塞加载、禁明文 Token、排除联合库。`renderAdmin` 经 `try/catch` 兜底展示可重试错误卡片防永久 `.spinner`，子页写后重绘与 OAuth 回调经 `runAdminSubRender` 守卫 `routeSeq`/`isConnected`/`currentUserId()`/`adminTab`。
- **易踩坑与破坏面**：超限或未守卫 JS/CSS 致旧 WebView 白屏/吸顶失效；盲信 `versionName` 误拦华为 ArkWeb；漏 `data-user-id`/`#fragment`/`runAdminSubRender` 致切号闪 NSFW、Key 入日志或后台卡死。
- **守卫单测**：`internal/httpserver/invariants_gate_test.go`、`scripts/ui-bundle.cjs`、`scripts/invariants-gate.test.cjs`、`scripts/shelf-ui.test.cjs`、`scripts/ui-series-and-covers.test.cjs`、`scripts/ui-libraries-sweep-and-watch.test.cjs`、`scripts/ui-admin-selfupdate-and-feedback.test.cjs`、`scripts/admin-error-boundary.test.cjs`、`android/app/src/testStandard/java/io/github/xjogger/fakekomga115/ReaderReturnScriptTest.java`、`android/app/src/testStandard/java/io/github/xjogger/fakekomga115/shell/WebViewCompatTest.java`、`android/app/src/testStandard/java/io/github/xjogger/fakekomga115/WebViewCompatUiTest.java`。

### 6.2 后台轮询 `routeSeq`/`pollInFlight` 与书架观测器/请求中止契约
- **契约红线**：全部定时轮询统一经 `schedulePoll`/`stopPolling` 管理，绑定 `routeSeq` 与 `pollInFlight` 且仅在活跃任务与前台可见时触发，杜绝未捕获 Promise 拒绝。切路由必调 `teardownShelfObserver()` 断开观测器并中止在途请求，延迟回调校验 `state.shelfObserver === observer`；`api()` 在 `fetch` 返回与读取响应体之后**均须执行 `throwIfAborted()`**，阻断过时响应覆写新页或误触发 `401` 跳登录。
- **易踩坑与破坏面**：裸定时器、漏停观测器或漏双 `throwIfAborted()` 会致僵尸轮询、过时响应覆写视图或误踢登录。
- **守卫单测**：`scripts/invariants-gate.test.cjs`、`scripts/ui-series-and-covers.test.cjs`、`scripts/ui-admin-selfupdate-and-feedback.test.cjs`、`scripts/shelf-ui.test.cjs`。

### 6.3 阅读器与 Android 同页下载 `singleflight`、用户态重试与无痕/预取边界
- **契约红线**：
  - 网页 `RequestManager`（`ImageSingleflight.ts`）与 Android `ReaderPageStore` 同页并发加载/预取复用单次 HTTP 下载，预取取消不得打断在展页，`LAZY` 任务经 `invokeOnCompletion` 防未启动取消挂起；移动端裁白边必走 `useReaderPageURL`。
  - `/api/v2/users/me` 瞬断**严禁回退 `'admin'`**（清 `userContextPromise` 允许重试）；`revalidateUserContext` 身份失配中止进度并刷新，瞬态异常禁 flush 旧进度；无痕模式（`?incognito=1`）禁写且不触碰进度存储。`prepareEntry` 触发邻卷 `/previous`/`/next` 预取前必先 `await pages` 落定，避免与首图争抢 HTTP/1.1 6 连接槽。
- **易踩坑与破坏面**：绕过 `useReaderPageURL` 或误杀展示页致双倍流量/挂起；错退 `'admin'`、无痕落盘或抢发预取致串写进度、泄痕或首图卡顿。
- **守卫单测**：`scripts/reader-settings.test.cjs`、`web/reader/progress.e2e.py`、`android/app/src/test/java/io/github/xjogger/fakekomga115/reader/data/ReaderPageStoreHttpDeduplicationTest.kt`、`android/app/src/test/java/io/github/xjogger/fakekomga115/reader/data/ReaderPageStoreTest.kt`。

### 6.4 Android `WebResourceResponse` 禁 `300..399` 状态码与条件缓存隔离契约
- **契约红线**：`WebViewClient.shouldInterceptRequest` 构造 `WebResourceResponse` **严禁传入 `300..399`（含 `304`）**；`OriginWebRequests` 经内存条件缓存发 `If-None-Match` 并将 `304` 透明还原为 `200`；owner 或 `sharedOwnerVersion` 变化（含 `syncRemoteCacheOwner()`）无条件清 `revalidationCache`，收到 `200 no-store` 或无校验头即驱逐旧条目。
- **易踩坑与破坏面**：透传 `304` 空响应体直接触发 Chromium 白屏/裂图；漏清或漏驱逐缓存致切号后陈旧校验头串读。
- **守卫单测**：`android/app/src/testStandard/java/io/github/xjogger/fakekomga115/shell/OriginWebRequestsTest.java`。

### 6.5 `NativeReaderActivity` 配置变更保留、`ReaderWrites` 串行写与离线进度隔离契约
- **契约红线**：`NativeReaderActivity` 的 `android:configChanges` 必留 `uiMode` 与 `smallestScreenSize`（连同屏幕/旋转/键盘项），防暗亮切换或分屏销毁重建丢页流；跨窗口设置与进度写经 `ReaderWrites` 全局 `Mutex` 串行化；`ReaderProgress` 按 `(origin, userId)` 分桶带单调序号，`ReaderProgressReplayer.replayIfPending` 按 `(originKey, userId)` 合并在途重放。
- **易踩坑与破坏面**：删 `configChanges`、并发写或合并全局单 key 会致切暗色重开、进度互覆或切号/切服串写。
- **守卫单测**：`android/app/src/test/java/io/github/xjogger/fakekomga115/NativeReaderLifecycleTest.kt`、`android/app/src/test/java/io/github/xjogger/fakekomga115/reader/data/ReaderProgressTest.kt`、`android/app/src/test/java/io/github/xjogger/fakekomga115/reader/model/NativeReaderSettingsTest.kt`、`android/app/src/test/java/io/github/xjogger/fakekomga115/reader/AndroidInvariantsGateTest.kt`。

### 6.6 `reader-return.js` 纯 ES5 兼容、网页阅读器规范直连路由、离线进度对账与返回栈契约
- **契约红线**：
  - `android/app/src/main/assets/reader-return.js` 保持纯 ES5（禁 `const`/`let`/`=>`/`?.`/`??`），缺 `url.searchParams` 时正则回退，封面 URL 对齐 `?u=<uid>[&v=<ver>]&defer=1&placeholder=1`，检出 `window.__mangaalphaOnReaderReturn` 即让位。
  - 网页阅读器主路由直挂 `/series/:seriesId/book/:bookId/*`（按规范 ID 原地 `replace`）；彻底移除 `fk115_reader_series_map_v2` `localStorage` 持久化（仅当前页纯内存表、启动静默清旧键），**严禁对字符串 ID 调 `Number(...)` 产 `NaN`**；旧 `/manga/:mangaId/chapter/:chapterSourceOrder/*` 命中内存表无感 `replace`，冷打开展示中文引导卡片禁白屏或错书。
  - 待同步进度强制以规范 `canonicalBookId` 为键，SPA 首屏检出非 13 位 TSID 旧键即 `flushPendingProgress()` 落库清理后再渲染；电纸书壳直链 `/reader/series/<seriesId>/book/<bookId>?page=<n>`。无 `document.referrer` 直达清 `READER_ENTRY_ORIGIN_KEY`；无 Navigation API 的 WebKit 若 `onPopState` 仅消耗 `#hash` 仍留 `/reader/*`，立即 `location.replace(fallbackUrl)` 退出。
- **易踩坑与破坏面**：恢复持久化映射或 `Number(...)` 致新标签错书/`NaN` 死锁；漏冲旧键丢离线草稿；ES6+ 语法或漏让位令旧 WebView 报错/双跑；漏 `#hash` 兜底困死返回键。
- **守卫单测**：`android/app/src/testStandard/java/io/github/xjogger/fakekomga115/ReaderReturnScriptTest.java`、`scripts/invariants-gate.test.cjs`、`scripts/reader-settings.test.cjs`、`scripts/eink-ui.test.cjs`、`web/reader/progress.e2e.py`、`web/reader/swipe.e2e.py`、`web/reader/eink.e2e.py`。

### 6.7 网页漫画滤镜烘焙缓存键、单 WebGL2 上下文、移动兼容与省流失效契约
- **契约红线**：
  - 缓存键严守 `(inputSrc, filterSignature, targetWidth, targetHeight)`（排除 DOM `rgba` 与未启用子项）；LRU `120` 配 `pinnedUrls` 引用计数归零才 `URL.revokeObjectURL`，`createObjectURL` 后每 `await` 检 `bake.cancelled` 即 revoke 防孤儿 blob。
  - 进程内单离屏 WebGL2 上下文串行队列；超 `min(MAX_TEXTURE_SIZE, 2048)` 分块计重叠、`fitsTileLimit` 预判退 Canvas2D，`try/finally` 回收纹理/FBO，`releaseCanvas` 归零；`contextLost` 许 **6 次** 自愈再永降 Canvas2D（响应 `AbortSignal` + 预乘 alpha）。
  - 复用 `requestManager.requestImage` + `useReaderPageURL`，`subscribeLowBandwidthInvalidation` 清缓存并中止在途烘焙；目标尺寸受 `8192` / `32M` 像素与 `DPR <= 3.0` 约束（含关闭 `antiMoire`）；翻页 **`0ms`** 烘焙、缩放 **`>= 1.15`** 无变色回切原图。公式与黄金对拍见 `07 §6.10`；`customFilter` 仅按系列作用域；`reader-compat-polyfill.js` **`< 1.8 KB`** 内联 `<head>` 先于 ES 模块且不可枚举（禁 `Map.groupBy`），`KomgaHostBridge.ts` 禁直调 `Object.hasOwn`。
- **易踩坑与破坏面**：混入 `rgba`、多 WebGL 上下文、漏分块重叠/回收、提前 revoke 或绕过 `useReaderPageURL` 致缓存风暴、GPU 耗尽、接缝亮线、OOM 或旧 Chromium 白屏。
- **守卫单测**：`scripts/export-filter-golden.cjs`、`scripts/reader-filter.test.cjs`、`scripts/invariants-gate.test.cjs`、`web/reader/progress.e2e.py`。

### 6.8 Android Shizuku 外部更新安装器、掌阅水波纹加固与墨水屏硬件探测三端契约
- **契约红线**：
  - `file_paths.xml` 保留 `<cache-path name="updates" path="updates/" />` 供 `FileProvider` 授权 `ACTION_VIEW` + `ClipData` + `FLAG_GRANT_READ_URI_PERMISSION`；`UpdateInstaller` 守 6 小时窗口严禁删活跃或同名已校验 APK；后台下载暂存 `pendingInstallApk` 待 `onResume()` 拉起；仅系统默认/专用/Shizuku 标推荐（排通用文件管理器）。`SmartOsWaterRipple.send` 追加 `epdc-force-next-post-mode 1000063` 并裹于**独立 `runCatching`**，绝不影响主命令或旧固件。
  - `EinkDeviceProbe` 走真白名单 + 敏感黑名单（拦 `device_name`/`android_id`/`http_proxy`/`wifi_*`/`serial*` 及 `/data/app/`）；`RE_FOUR_PART_NUM` 脱敏 IPv4 与凭据（仅 `allowVersionEscape = true` 留固件版本号）；系统 APK/JAR 用 `ZipFile` 随机读（**禁 `ZipInputStream`**，单文件 `<= 16 MiB`、总预算 `8s`、`deadlineMs`、`getprop` `<= 1500ms` watchdog `destroyForcibly()`）；三端容量严格对齐：**客户端 `<= 56 KiB`、HTTP `<= 64 KiB`、服务端单条 `<= 56 KiB`・总计 `<= 192 KiB`（最多 3 台）**。
- **易踩坑与破坏面**：误删活跃 APK、后台直拉安装、合并掌阅异常块、退回 `ZipInputStream` 或破坏容量对齐，致安装失败、旧固件失灵、OOM 阻塞或泄隐私。
- **守卫单测**：`android/app/src/test/java/io/github/xjogger/fakekomga115/updater/UpdateInstallerTest.java`、`android/app/src/test/java/io/github/xjogger/fakekomga115/reader/ui/SmartOsWaterRippleTest.kt`、`android/app/src/test/java/io/github/xjogger/fakekomga115/reader/ui/EinkWaterRippleTest.kt`、`android/app/src/test/java/io/github/xjogger/fakekomga115/shell/EinkDeviceProbeTest.kt`、`internal/diagnostics/diagnostics_test.go`、`internal/httpserver/eink_probe_test.go`、`scripts/invariants-gate.test.cjs`。

### 6.12 Android 双风味物理隔离（`standard` / `eink`）、`minSdk 23` 边界与无 GPU 纯黑白原生书架契约
- **契约红线**：
  - **双风味分源与 `minSdk 23` NDK/API/seccomp 边界**：`edition` 分离 `standard`（`minSdk 26`/`arm64-v8a`/链 `fk115.aar` + `.mabm`）与 `eink`（`minSdk 23`/`arm64-v8a` + `armeabi-v7a`/零 WebView/Go/`.mabm`）；`src/main/java` 与 `src/eink/java` 禁 `android.webkit` 与 `import mobile.`，`build-eink` 产物零 `libgojni.so`/`libc++_shared.so`/`.mabm`。`Application.mk` 锁 `APP_PLATFORM := android-23`、`APP_STL := none`；`Android.mk` 6 `.cpp` 合入 `libmangaresample.so`，`armeabi-v7a` 用 `-march=armv7-a -mfpu=neon -mfloat-abi=softfp` + `4096` 对齐（禁 `-mcpu=cortex-a53` 与 `sdiv`/`udiv`/`vfma`，质心除法必用 `double` 禁 `__aeabi_ldivmod`），64 位守 `16384` 页对齐；`src/main`/`src/eink` 禁未守卫 API 24+ 调用且 `lintEinkRelease` 将 `NewApi`/`InlinedApi` 设为错误。`mobile/sqlite_vfs_android_amd64.go` 在白名单内经 `func init()` 与 `unsafe.Pointer` 通过 SQLite Unix VFS `FxSetSystemCall` 将 Android `x86_64` seccomp 拦截的旧路径系统调用（`access`/`open`/`stat`/`lstat`/`unlink`/`readlink`/`mkdir`/`rmdir`）改写为 `*at` 变体，防止 SQLite 在 Android `x86_64` 模拟器与设备触发 `SIGSYS` 崩溃。
  - **TLS/TOFU、公网更新隔离与内存/Cookie 生命周期**：`CompositeX509TrustManager` 仅实现 API 1+ 接口并留 Conscrypt 3 参重载，内嵌 `isrg_root_x1/x2` 与 `gts_root_r1/r4` 应对 Android 6/7 CA 轮换；自建服 `ServerHttp.client()` 按 `origin` TOFU 钉扎，公网更新 `publicHttpsClient()` 严禁 TOFU 并绑定 `BuildConfig.UPDATER_APK_ASSET`。`GitHubApkUpdater` 遵循 `05 §5.12` 三级发现与主机物理隔离（`releaseAsset`/`assetRequest` 严锁 `github.com` 禁 `malpha.cc`，零隐私 UA，探测限 `12s` 读超时），`AutoUpdateChecker` 先检 `NET_CAPABILITY_INTERNET`（离线不记退避）且仅对可安装新版（`apk != null && checksums != null`）弹非阻塞提示。`eink` 专版 `PlatformCookieStore` 持久化无过期会话 Cookie 抗 512 MB LMK 杀后台掉登录（切服/切号主动清旧）；`EinkBookshelfActivity` **所有进 `NativeReaderActivity` 入口及 `onStop()` 必调 `EinkCoverLoader.evictMemoryForReader()`** 腾空位图防 OOM，`onConfigurationChanged` 递增 `layoutEpoch` 取消在途 `loadJob` 并由 `handlePageSizeMeasured` 兜底防同格数死锁。
  - **无 GPU 纯黑白 UI 与 VeraDroid 刷新序**：`eink` 备齐 5 档非 `-v26` 纯黑白位图图标；原生 UI 守 `#000000`/`#FFFFFF`、零 `ripple(`/`shadow(`/`alpha(<1f)`/`LazyVerticalGrid`，`EinkModalSheet` 测高探针必须 `clearAndSetSemantics {}` 且绝不 `place`；`EinkRefreshHelper.vendorProbes()` 将 VeraDroid `EpdHint.refresh(0x12)` 注册在 **`onyxFrameworkRefresh()` 之后、`onyxRegionRefresh()` 之前**。
- **易踩坑与破坏面**：混入 WebView/API 24+、`-mcpu=cortex-a53`/64 位整除、破 `x86_64` VFS 覆写、公网开 TOFU 或 `malpha.cc` 下 APK、漏调 `evictMemoryForReader()` 或颠倒探针序，致包体暴涨、Android 6/7 或 `x86_64`/Cortex-A9 崩溃、512 MB OOM 或掉登录。
- **守卫单测**：`scripts/invariants-gate.test.cjs`、`scripts/extended-workflows.test.cjs`、`scripts/verify-android-eink-apk.sh`、`android/app/src/test/java/io/github/xjogger/fakekomga115/shell/TlsAndTofuTrustManagerTest.kt`、`android/app/src/test/java/io/github/xjogger/fakekomga115/updater/GitHubApkUpdaterTest.java`、`android/app/src/test/java/io/github/xjogger/fakekomga115/updater/AutoUpdateCheckerTest.java`、`android/app/src/testEink/java/io/github/xjogger/fakekomga115/shell/EinkPlatformCookieStoreTest.kt`、`android/app/src/testEink/java/io/github/xjogger/fakekomga115/eink/EinkCoverLoaderTest.kt`、`android/app/src/test/java/io/github/xjogger/fakekomga115/reader/ui/EinkRefreshHelperTest.kt`、`android/app/src/test/java/io/github/xjogger/fakekomga115/shell/EinkDeviceProbeTest.kt`、`android/app/src/testEink/java/io/github/xjogger/fakekomga115/eink/EinkBookshelfLifecycleTest.kt`。
