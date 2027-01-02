# android/AGENTS.md

> 修改官方 Android 壳层、WebView 代理、`gomobile` 桥接或原生 Mihon Compose 阅读器前，必须先查阅 [docs/INVARIANTS.md](../../docs/INVARIANTS.md) 及分片 [06-webui-eink-and-android-shell.md](../../docs/invariants/06-webui-eink-and-android-shell.md)、[07-bubble-ai-and-filters.md](../../docs/invariants/07-bubble-ai-and-filters.md)（JNI/C++ 另见 [app/src/main/jni/AGENTS.md](app/src/main/jni/AGENTS.md)）。

## 关键文件

- `app/src/main/`：双风味共享核心（`NativeReaderActivity.kt`、阅读器页流/滤镜/气泡、纯黑白原生电纸书书架与设置页 `EinkBookshelfActivity.kt`/`eink/EinkTheme.kt`/`eink/EinkSettingsScreen.kt`、`EinkRefreshHelper.kt`、`EinkDeviceProbe.kt`、`CompositeX509TrustManager.kt`/`TofuCertStore.kt`、`GitHubApkUpdater.java`/`UpdateInstaller.java`），严禁引入 `android.webkit` 与 `mobile.*`。
- `app/src/standard/`：标准版（`minSdk 26`，`arm64-v8a`）默认 4-Tab 原生壳 `mihon/StandardMihonActivity.kt`（登出/切服 `unbindScope`+`clearLastScope`+`syncRemoteCacheOwner`）与 `/admin`/`/account` 白名单 SSO 桥接 `mihon/AdminWebViewActivity.kt`、WebView 壳 `MainActivity.java`、`SettingsActivity.java`、`ReaderService.java`、`OriginWebRequests.java`、宿主桥 `FlavorEinkHostBridge.java` 与双写 `PlatformCookieStore.java`。
- `app/src/eink/`：独立墨水屏专版（`minSdk 23`，`arm64-v8a` + `armeabi-v7a`，零 WebView/零 Go/零 `.mabm`）入口 Manifest、5 档纯黑白图标、零 WebView 存根 `FlavorEinkHostBridge.kt` 与纯持久化 `PlatformCookieStore.kt`。
- `app/src/test*`：共享与分风味 JVM、Robolectric 与 Roborazzi 单元测试。

## 硬边界（7 条）

1. **`WebResourceResponse` 严禁传入 `300..399` 状态码**：
   - `OriginWebRequests` 拦截本机或非版本化资源时，须通过内存条件缓存发送 `If-None-Match` 并将服务端 `304` 透明还原为 `200` + 缓存体返回，严禁直接把 `304` 交给 Chromium WebView。
2. **`ReaderPageStore` 保持同页 HTTP `singleflight` 去重**：
   - 当前页展示与相邻页预取命中同一页时只发起一次 HTTP 下载，且取消预取协程不得打断展示页正在使用的共享下载流。
3. **`NativeReaderActivity` 保留关键 `configChanges`**：
   - `AndroidManifest.xml` 必须保留 `uiMode|smallestScreenSize`（连同 `orientation|screenSize|screenLayout|keyboardHidden`），避免系统深浅色切换或分屏/折叠屏变化销毁重建阅读器。
4. **离线阅读进度按 `(origin, userId)` 严格隔离持久化**：
   - `ReaderProgress` 离线失败队列须按服务器源与账号分桶持久化，携带单调序列头重放；遇 `404` 等不可重试错误须丢弃该条并继续重放其余条目。
5. **`reader-return.js` 自动让位与 ES5 / 命名空间隔离**：
   - `reader-return.js` 检测到 `window.__mangaalphaOnReaderReturn`（或原生标记）存在时必须立即让位，防止返回首页双跑刷新；桥接脚本保持低版本 WebView 兼容，常规（`android.reader.*`）与电纸书（`android.reader.eink.*`）设置严格隔离。
6. **双风味物理隔离与 `minSdk 23` 红线（§6.12）**：
   - `src/main/java` 与 `src/eink/java` 严禁 `android.webkit`、`import mobile.`、`LazyVerticalGrid`、`ripple(` 及未守卫 API 24+ API（`java.nio.file`、`Color.luminance(`、`.parameterCount`）；`Application.mk` 锁定 `APP_PLATFORM := android-23` / `APP_STL := none`，`Android.mk` 禁用 `-mcpu=cortex-a53`；`GitHubApkUpdater` 经 `BuildConfig.UPDATER_APK_ASSET` + `ServerHttp.publicHttpsClient()` 拉取对应风味包。
7. **本地双风味验证与云端回退**：
   - 墨水屏专版（免 `fk115.aar`）：`gradle -p android --no-daemon :app:lintEinkRelease :app:assembleEinkRelease :app:testEinkDebugUnitTest` + `bash scripts/verify-android-eink-apk.sh <apk>`；双风味全量：`gradle -p android --no-daemon :app:testStandardDebugUnitTest :app:testEinkDebugUnitTest :app:lintEinkRelease`；缺少本地 SDK 时在个人 Fork 触发 `Android` 或 `Extended Verification` 工作流。

## 关键守卫单测

- `OriginWebRequestsTest`、`ReaderPageStoreHttpDeduplicationTest`、`NativeReaderLifecycleTest`、`ReaderProgressTest`、`ReaderReturnScriptTest`、`TlsAndTofuTrustManagerTest`、`EinkRefreshHelperTest`、`EinkDeviceProbeTest`、`EinkPlatformCookieStoreTest`

## 明确不做边界与编码红线

- **Deliberately Out of Scope（明确不做）**：严禁实现或提议 `Peek` 无痕试读 / 翻满 N 页才记阅读进度、首页「继续阅读」按活跃时间窗自动隐藏陈年老书、内置重型文字型轻小说阅读器。
- **先查源码再断言**：断言 AndroidX / Compose / OkHttp / JDK 底层行为前必先查源码，严禁凭记忆臆断。
- **弹性排版与源头节流**：UI 与双语按钮/图标坚持弹性流式布局，严禁硬钉死像素宽高遮丑；下载/扫库/搜索等高频进度在数据源头节流至 `<= 10 Hz` 且必保首帧与完成帧。
- **状态收口与可退役兼容**：互斥状态强制用窄枚举替代多布尔变量，禁静默强转或吞异常；单系列局部覆写改回全局默认即物理删键并按 MRU 封顶裁剪；临时兼容层注明 `// BESTBEFORE: <触发条件>`（不做按日历炸断编译的定时炸弹）。
