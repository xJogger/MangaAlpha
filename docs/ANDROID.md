# 官方 Android 客户端

MangaAlpha 官方 Android 客户端按设备形态拆分为两个独立共存的构建风味（同签名证书、不同包名，可同机并存）：

- **标准版（`standard`）**：包名 `io.github.xjogger.mangaalpha`，发布资产 `mangaalpha-arm64.apk`，支持 Android 8.0+（`minSdk 26`）`arm64-v8a` 手机与平板。全新安装默认直入远端连接阅读器（网页壳 + 原生阅读器），可在「手机端设置」按需切换至**本机内嵌服务模式**或**电纸书模式**（与独立墨水屏专版同源共用零 WebView 原生纯黑白分页书架 `EinkBookshelfActivity`，支持远端与本机内嵌服务端直连）；从旧版服务器模式原地升级自动保留原有本机服务模式。
- **独立墨水屏专版（`eink`）**：包名 `io.github.xjogger.mangaalpha.eink`（桌面名「MangaAlpha 墨水屏」），发布资产 `mangaalpha-eink.apk`，支持 Android 6.0+（`minSdk 23`）`arm64-v8a` + `armeabi-v7a` 墨水屏设备。**零 WebView、零内嵌 Go 服务、零 AI 模型体积负担**，采用纯黑白（`#000000`/`#FFFFFF`）无动画分页原生书架与设置页，内嵌官方 Let's Encrypt `ISRG Root X1/X2` 证书与按源 TOFU 自签证书钉扎、纯黑白原位异形气泡贴纸及跨服务器切换彻底清理，并支持专版自更新与免 ADB 硬件探测。

## 下载与安装

1. 按设备下载官方签名包（支持官方加速直链免代理直连与 [GitHub Releases](https://github.com/xJogger/MangaAlpha/releases/latest) 官方源兜底，校验清单见同目录 `SHA256SUMS` 与离线 `Ed25519` 签名 `SHA256SUMS.sig`）：
   - 手机 / 平板 / 需本机内嵌服务：`mangaalpha-arm64.apk`（[官方加速直链](https://dl.malpha.cc/releases/latest/mangaalpha-arm64.apk) ｜ [GitHub Releases](https://github.com/xJogger/MangaAlpha/releases/latest)）
   - 开放式 Android 墨水屏（含老旧 Android 6/7 或 32 位 ARMv7 机型）：`mangaalpha-eink.apk`（[官方加速直链](https://dl.malpha.cc/releases/latest/mangaalpha-eink.apk) ｜ [GitHub Releases](https://github.com/xJogger/MangaAlpha/releases/latest)）
   - 开发分支的双包签名预览工件可从 **Android APK preview** 工作流的 `mangaalpha-android-signed` 取得。
2. 同一风味使用相同包名、相同签名证书且版本更高的 APK 可直接覆盖安装并保留应用数据；标准版与墨水屏专版彼此数据独立，可共存安装。卸载会删除对应应用内的数据库、缓存和设置。
3. 标准版新装直接进入远端连接配置（需要本机内嵌服务或电纸书模式时在「手机端设置」切换）；墨水屏专版启动后直接进入纯黑白原生书架与远端连接配置。

## 运行架构与模式切换

### 1. 远端连接架构（电纸书模式 / 阅读器模式）

远端连接不启动手机本地 Go 服务，也不显示常驻前台通知，按设备屏幕与交互特点提供两种入口：

- **电纸书模式（原生纯黑白零 WebView 书架）**：面向开放式 Android 墨水屏设备。服务端旧版网页 `/eink` 已退役为纯黑白零 JS 静态指引页，标准版「电纸书模式」（同时支持远端服务器与本机内嵌服务端直连）与独立墨水屏专版（`mangaalpha-eink.apk`）均直接启动双风味同源的原生纯黑白零滚动分页书架 `EinkBookshelfActivity` 及内置原生阅读器（标准版可在设置页一键「返回标准彩色模式」或「打开手机端设置」）。实体键 `PageUp` / `PageDown`、左右方向键与音量键可直接驱动书架与阅读器翻页，配合服务端 `eink_offload_v1` 提供倍率自适应抗摩尔纹与 16 阶抖动卸载。
- **阅读器模式（连接远程服务器）**：面向手机与平板。填入家庭 NAS、服务器或反向代理地址（支持局域网 HTTP 如 `http://<服务器IP>:25600` 与公网 HTTPS）即可使用完整全屏 WebView 书架（支持 Bangumi 同名合并、多版本切换、单篇一体化详情与加密包解锁）及内置原生阅读器。管理后台按账号权限开放，个人账号页可配置 Bangumi 追踪器与 Kobo 设备同步。
- 两种远端入口均通过 Komga REST 与服务端按当前账号同步阅读进度、收藏夹、阅读列表、省流偏好与原生阅读器设置（`android.reader.*` / `android.reader.eink.*` 命名空间）。

### 2. 本机内嵌服务架构（服务器 + 阅读器模式）

适合在手机或无 WebView 国产墨水屏上独立管理书库。应用通过 `gomobile bind` 运行内嵌的纯 Go 服务，无需另行部署服务器。首次使用本机服务时设置管理员，可添加手机目录（SAF）、115 网盘或 WebDAV（如 CloudDrive2 / OpenList）。手机本地书库可以离线阅读，并可在「手机端设置」直接切换为「以电纸书原生纯黑白书架打开本机书库」（保持回环 `127.0.0.1` 本机服务常驻在线，随时可切回标准彩色模式）。

- **手机目录授权**。在「管理后台 → 书库 → 本地」点「选择手机目录」。应用保存系统选择器授予的目录 URI。若权限被撤销，重新选择同一目录即可恢复访问。
- **局域网服务默认关闭**。内嵌服务默认只监听 `127.0.0.1`，应用通过内部凭据隔离回环访问。完成管理员密码初始化后，可在「手机端设置」开启「局域网访问」，额外监听 `0.0.0.0:<端口>`（默认端口 `25600`）。同局域网的浏览器和兼容客户端可使用有权限的账号访问。
- 应用会保留局域网开关和端口；端口冲突时设备上的回环服务仍可使用。本机服务可在锁屏或离开界面后借助前台服务继续运行，可从通知或管理员后台停止。系统仍可能结束进程，应用不随系统开机启动。

## 内置 Mihon 原生阅读器

原生阅读器基于 Mihon `v0.21.3` 的 Compose 界面与分页、条漫渲染适配。第三方许可见 [Android 原生阅读器第三方许可](licenses/android-reader/)。

- **界面、Mihon 主题与导航**。Jetpack Compose Material 3 界面默认采用 Mihon 经典浅/深色 30-token 调色板（`ReaderMihonLightColors` / `ReaderMihonDarkColors`），提供半透明滑入式上下栏、圆角胶囊水平进度条、可选左侧或右侧竖向步进滑块、描边页码及点击区引导；电纸书模式下自动切换纯黑白无动画主题（`ReaderEinkColors`）。切卷过渡页随深浅背景、电纸书模式及反色设置调整。
- **电纸书模式专项优化**。
  - **硬件反射 EPD 全刷与软件双闪回退**：`EinkRefreshHelper` 在运行时通过反射探测并调用硬件全刷接口（覆盖 Onyx `EpdController` / `ViewUpdateHelper`、VeraDroid `android.eink.EpdHint.refresh(0x12)`、Rockchip `requestEpdMode`、NTX 及通用 `EinkManager` 等），硬件调用不可用或失败时自动回退为 `250ms` 白黑双闪（`125ms` 白 + `125ms` 黑）软件消残影；默认每 5 次翻页触发一次全刷，可在设置中自定义 `1–10` 页间隔。
  - **实体键翻页与条漫 85% 步进**：支持 `PageUp` / `PageDown`、方向键与音量键翻页（电纸书模式下默认启用音量键翻页并支持反转）。条漫模式在电纸书模式下禁用平滑滚动与滑动惯性，上滑/下滑手势及翻页热区统一按 `85%` 视口高度步进翻页（接近切卷过渡页时精确补齐剩余距离），减少屏幕拖动残影。
- **阅读方向与缩放**。支持默认、从左向右、从右向左、纵向分页、无缝条漫和连续纵向 6 种模式。缩放有适应屏幕、拉伸填满、适应宽度、适应高度、原始大小和智能适应 6 种方式，起始位置可选自动、靠左、靠右或居中。支持横屏缩放和点击优先平移，并提供 `stb_image_resize2`（Mitchell / 区域平均 / Catmull-Rom / Lanczos3）抗摩尔纹降采样。
- **页面布局与非电纸书闪屏**。支持自动裁切白边、宽幅双页拆分与旋转适配、平板或横屏并排合并两张单页（可将首页单独显示以调整配对）。背景可选纯黑、深灰、纯白或自动采样页面边缘色。非电纸书模式也可按需开启纯黑、纯白或白黑双闪消残影，自定义每 `1–10` 页刷新、时长 `100–1500 ms`。
- **省流模式、慢加载提示与 `/raw` 无损操作**。阅读器设置支持联动账号省流开关（`1280px` / JPEG 75%；管理员开启全服强制省流时锁定）。在远端连接模式下，当单页加载耗时超过 `3.5s` 且页面大小不小于 `1.5 MiB` 时，若尚未开启省流且本卷未忽略提示，界面会提示可为本卷临时开启省流模式。长按页面弹出操作表（保存到相册、分享图片、复制到剪贴板、管理员设为本卷封面），其中保存、分享与复制始终请求 `/api/v1/books/{id}/pages/{page}/raw` 获取无损原图。
- **色彩、三层漫画滤镜与原位异形气泡贴纸**。支持 `-75%～100%` 自定义亮度（负值使用暗色遮罩）、RGBA 四通道滤镜（6 种混合模式）、灰度和反色，以及与网页端黄金向量对齐的三层正交漫画滤镜引擎（空间层 5 档抗摩尔纹 + 去网纹 + USM 锐化 → 颜色层色阶/亮对比/饱和度/色相/反色/单色，Android 13+ 走 AGSL 硬件加速、全版本兜底纯 C++17 零 STL 1D/33³ 四面体 3D LUT → 视口层）。内置零隐式拉流的**原位异形漫画气泡贴纸**（复用当前已解码显示位图，点击/长按气泡沿真实墨线原位浮起放大，点击贴纸循环切换倍率，亦可切回经典矩形卡片）：标准版内嵌仅 `215 KB` 的纯 C++17 零 STL 离线微模型 `BubbleMicroUNet v1` + 快速导向滤波（Android 13+ 双层阴影/前景分离与 AGSL 去白边，学术数据集零再分发致谢见 [BUBBLE_MODEL_DATASETS.md](licenses/BUBBLE_MODEL_DATASETS.md)）；独立墨水屏专版与低内存设备保持物理零模型体积（`0 B`），墨水屏自动启用 `0ms` 纯黑白「白护城河 + 黑描边」异形贴纸。原生解码支持 JPEG、PNG、GIF、WebP、AVIF、HEIF 和 JXL，并可分块渲染。加密归档可在弹窗输入密码。非电纸书模式下仍可通过阅读器菜单或「手机端设置」切换至内置网页阅读器。

## 手机端设置、更新、蜂窝保护与诊断

- **设置入口**。移除原有的 `44dp` 原生顶栏后，网页铺满 WebView 视口并适配系统状态栏和安全区。应用内的个人设置（`/account`）、管理后台（`/admin`）、登录（`/login`）及初始化（`/setup`）顶栏显示「手机端设置」。本机模式下管理员可在后台顶栏点击「停止服务」。
- **断连和通知入口**。无法连接服务器时可从状态页打开「手机端设置」，也可长按桌面应用图标选择同名快捷方式。本机模式另有常驻通知入口。在 MIUI / HyperOS 等系统中，下拉或长按折叠的通知即可展开设置与停止按钮。
- **应用内更新、三域加速回退与蜂窝流量保护**。两种模式均可在原生「手机端设置」检查新版本、查看更新说明和下载进度。远端模式由 Android 原生层经三域物理隔离机制执行：① `malpha.cc/releases/latest.json` 仅作只读版本发现（绝不托管 APK）；② 优先从官方 GitHub Releases 拉取当前风味对应的 `mangaalpha-arm64.apk` / `mangaalpha-eink.apk` 与 `SHA256SUMS`（同目录存在 `SHA256SUMS.sig` 时同步执行离线验签）；③ 当 GitHub 主通道超时、断连、被限流（`403`/`429`）或返回 `5xx` 时，自动切换至官方加速镜像 `https://dl.malpha.cc/releases/<tag>/`（严格白名单仅放行 `<= 160 MiB` 官方安装包与校验文件），**强制要求同时下载 `SHA256SUMS` 与 `SHA256SUMS.sig`，通过客户端内置的纯 Java `BigInteger` + `SHA-512` `Ed25519Verifier`（兼容 `minSdk 23`，零外部加密库依赖）验证官方公钥 `ma-rel-2026-01`、仓库与目标版本号绑定，再核验流式下载 APK 的 `SHA-256`**；任何签名缺失、篡改、跨版本重放、域名重定向越界或摘要失配都会立即中止并清理临时文件，绝不触发安装。运行中的本机模式可复用内嵌服务的更新检测及元数据代理。移动蜂窝计量网络下会自动跳过非手动的后台更新检查，用户点击下载更新 APK 前弹出流量确认框；更新 APK 通过校验后交由系统 `PackageInstaller` 确认覆盖安装，首次从应用内安装需要系统授予「允许安装未知应用」权限。本机内嵌服务模式还会通过 `mobile.SetNetworkMetered` 实时向 Go 服务同步系统计量网络状态，在蜂窝网络下对 Bangumi 与扩展元数据离线包下载实施手动二次确认（`409 CELLULAR_CONFIRM_REQUIRED`）和定时自动跳过。
- **脱敏诊断**。在「手机端设置 → 脱敏诊断日志与导出」可保存或分享报告。本机模式可开启详细排障。日志按白名单记录关键事件，在本地限量轮转，不自动上传，报告会过滤凭据、下载链接、原始地址和私人文件路径。
- **老旧系统 WebView（Chromium 80+）兼容加固与分级提示**。
  - 网页书架 SPA 与样式已全面向下兼容至 **Chromium 80+**（移除 ES2021 逻辑赋值、`app.css` 全量提供 `color-mix()` / `:where()` / `:has()` / `aspect-ratio` / `100dvh` 回退），原生注入脚本 `reader-return.js` 保持纯 ES5 语法，避免老旧 Android 8~11 手机及平板启动白屏或错位。
  - 客户端 `WebViewCompat` 优先从 WebView User-Agent 提取真实 `Chrome/<major>` 主版本号，仅对标准 Google/AOSP WebView 包名回退读取 `versionName`（避免将华为 ArkWeb 等厂商自有版本号误判为低版本），无法判定时按 fail-open 放行。
  - 当检测到系统 WebView 内核 **低于 Chromium 80**（或加载主界面脚本触发致命 `SyntaxError` / 设备缺失 WebView 组件）时，自动弹出友好降级提示，引导一键切换内置原生纯黑白零 WebView 电纸书书架（远端与本机模式均支持）或升级系统 WebView；当内核 **低于 Chromium 95** 时，在「手机端设置」及网页阅读器入口给出明确兼容提示，推荐继续使用内置 Mihon 原生阅读器或升级系统 WebView。

## SAF 与 WebDAV 运行约束

- 手机目录始终只读。扫描只列举文件和目录及其大小、修改时间。打开阅读或执行显式维护任务时，才通过系统文件描述符随机读归档，支持文档 ID 缓存、`EXTRA_LOADING` 瞬态重试、按实际文件描述符校准大小与 ZIP/RAR 魔数回退。无法随机读的文件提供方不会触发整包复制，可改用支持随机读的本机目录或 WebDAV。
- WebDAV 支持瞬断及 `429` / `5xx` 有限退避重试、重定向时保留 Range 并对跨主机请求脱敏，以及文件大小为零时的校准。使用同机 CloudDrive2 扫描大库或长时间阅读时，可将 CloudDrive2 和 MangaAlpha 的系统后台权限设为「无限制」，避免被省电策略中断。
- 本机数据库、封面、Range 和页面缓存保存在应用私有目录，SQLite 临时文件写入应用私有缓存目录。可按手机可用空间调整缓存上限。

## 开发、验证与签名

代码按双风味目录组织：`android/app/src/main/` 为双风味共享核心（双风味同源纯黑白零 WebView 原生电纸书书架 `EinkBookshelfActivity` 及 `eink/*.kt`、原生阅读器、TLS/TOFU、硬件全刷与探测、更新安装器，零 WebView / 零 `mobile.*`），`android/app/src/standard/` 承载 WebView 壳、`gomobile` 本机服务、标准版 `FlavorEinkHostBridge` 及 `.mabm` 模型资产，`android/app/src/eink/` 承载独立墨水屏专版入口 Manifest、零 WebView Cookie 存储与 `FlavorEinkHostBridge` 空桩（保持零 WebView / 零 Go / 零 `.mabm`）。服务端二进制与镜像保持 `CGO_ENABLED=0`，独立于 Android 工具链。打包步骤见 [Android 打包流程](../.github/workflows/android-package.yml)。

- **本地双风味单测、Lint 与专版 APK 验核**：
  - 独立墨水屏专版（**无需 `fk115.aar`、Node 或 Go**）：运行 `gradle -p android --no-daemon :app:lintEinkRelease :app:assembleEinkRelease :app:testEinkDebugUnitTest`，并使用 `bash scripts/verify-android-eink-apk.sh android/app/build/outputs/apk/eink/release/app-eink-release-unsigned.apk` 执行 `.so` 白名单、16KB/4KB 对齐与零 `sdiv`/`udiv`/`vfma`、DEX 零 `WebView`/`mobile` 引用及 `minSdk 23` 四重门禁。
  - 标准版（需 `android/app/libs/fk115.aar`）：先构建 `/reader` 静态包并用 `gomobile bind` 生成 AAR，随后运行 `gradle -p android --no-daemon :app:testStandardDebugUnitTest`（或并行跑双风味 `:app:testStandardDebugUnitTest :app:testEinkDebugUnitTest :app:lintEinkRelease`）。Roborazzi 截图按变体输出至 `android/app/build/outputs/roborazzi/{standard-debug,eink-debug}`。
  - 若需标准版模拟器双架构调试，可将同时含 `arm64-v8a` + `x86_64` 的 Go AAR 置于 `android/app/libs/fk115-debug.aar`（`standardRelease` 仍仅保留 `arm64-v8a`）。
- **`release` 与并行签名**：CI 并行构建 `build-standard`（`mangaalpha-arm64.apk`，`arm64-v8a`，16 KB 页对齐）与 `build-eink`（`mangaalpha-eink.apk`，`arm64-v8a` + `armeabi-v7a`，免 Node/Go/`gomobile`），由受保护的 `sign-android`（`android-signing` 环境）使用同一证书连续签出并统一上传至 `mangaalpha-android-signed`，正式发布由 `release.yml` 统一生成含双 APK 的 `SHA256SUMS`。推送 `feat/v*` 分支触发签名预览，正式版由 `v*` 标签触发。
