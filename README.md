**[English](README_EN.md) | 简体中文**

# MangaAlpha

[![CI](https://github.com/xJogger/MangaAlpha/actions/workflows/test.yml/badge.svg)](https://github.com/xJogger/MangaAlpha/actions/workflows/test.yml)
[![Release](https://img.shields.io/github/v/release/xJogger/MangaAlpha?display_name=tag)](https://github.com/xJogger/MangaAlpha/releases/latest)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/mangaalpha-banner.png">
    <img src="docs/images/mangaalpha-banner.svg" alt="MangaAlpha" width="680">
  </picture>
</p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/showcase-bookshelf-dark.jpg">
    <img src="docs/images/showcase-bookshelf.jpg" alt="MangaAlpha 网页书架首页与手机端阅读历史时间线实景" width="920">
  </picture>
</p>

**MangaAlpha**（原名 `fake-komga-115`）是一个 **100% 纯 Go（`CGO_ENABLED=0`）单文件自包含**的 Komga 兼容漫画书库与阅读服务端，支持 **50 万+ 单册级 SQLite 高性能索引**，并提供支持**远端连接与本机独立运行**的**官方 Android 双风味客户端**（内置原生阅读器与同源纯黑白原生电纸书书架）。

它把 **服务器本地 / SMB 挂载目录**、**115 网盘**、**WebDAV（CloudDrive2 / OpenList / NAS）** 与 **Google Drive（OAuth / `rclone authorize` 双模式读写分离混合源）** 统一汇入同一个书库，全源支持 **通用 `Rclone Crypt` 透明只读解密（兼容原版 rclone `base32` 与 OpenList `base64` / `base32768`）** 与 **多源分层叠加联合库**；内置 **响应式网页书架与阅读历史时间线**、**支持自动裁切白边 / 三档放大（AI 气泡点选放大 + 零 AI 普通局部放大镜）/ 三端同源倍率自适应抗摩尔纹的简体中文双页网页阅读器**、**电纸书服务端实时算力卸载（`eink_offload_v1` `pipeline_rev: 2` 16 阶抖动与抗摩尔纹）与双端原生纯黑白电纸书生态（官方 Android 双风味同源原生书架与官方 KOReader 插件 `mangaalpha.koplugin`；原网页 `/eink` 已退役为纯黑白零 JS 静态指引页）**、**Kobo 无线书库同步与发送到 Kobo（`/kobo-send`）**、**多源元数据刮削中心（内置 Bangumi 中文简介增强镜像、声明式元数据市场与 `EhTagTranslation` 画师/社团自动译日文）**、**跨平台更新检测** 与 **AI Agent 书库治理接口**，并完整兼容 **Koharia（Android）**、**Mihon（Android，Komga 扩展）**、**KMReader（iOS / macOS）** 与 **KOReader（官方插件 + OPDS v1.2 / OPDS-PSE）** 客户端。

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/arch-overview-dark.svg">
    <img src="docs/images/arch-overview-light.svg" alt="MangaAlpha 多源只读存储与全平台阅读数据流架构图" width="920">
  </picture>
</p>

> **零隐式拆包与按需流式承诺**：启动、目录扫描（含加密目录名解密）、离线元数据刮削与书架/详情浏览阶段仅读取目录层级及已落库元数据，**绝不隐式打开或读取漫画归档内部字节**；仅当读者实际打开某一卷翻页、管理员显式触发维护任务，或主动触发 Kobo KePub 转换时，才按需读取对应归档字节。

---

## 核心特性

### 1. 内置简体中文阅读器（自动裁切白边 · 三端抗摩尔纹 · 三档放大 · 串流进度）

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/showcase-reader-dark.jpg">
    <img src="docs/images/showcase-reader.jpg" alt="MangaAlpha 桌面端双页对开与手机端自动裁切白边实拍" width="920">
  </picture>
</p>

- **纯前端自动裁切白边 / 黑边**：基于 `Suwayomi-WebUI`（无 GraphQL/WebSocket 纯 REST 宿主适配）打造，浏览器端本地采样边界并经 `OffscreenCanvas` 实时裁切缓存，**零服务端 CPU 占用**。手机/窄屏（`< 900px`）默认开启实现满屏沉浸阅读，桌面/宽屏（`>= 900px`）默认关闭保留原版比例，均可按全局默认或单部作品随时开关。
- **三端同源倍率自适应抗摩尔纹与 6 重采样核**：Web、Android（C++17 JNI）与服务端 Go 统一支持 `Mitchell` / `Lanczos3` / `Spline36` / `Catmull-Rom` / `Area` / `Bilinear` 六种可分离重采样核与倍率自适应抗撞网管线——原图接近或小于屏幕显示尺寸（`r >= 0.85`）时自动平滑归零，保持 `1:1` 零模糊锐利直通；大图高倍降采样时按屏幕投影上限精准抑制高频网点摩尔纹，同时兼顾细腻文字黑度。
- **统一三档放大模式（AI 气泡点选放大 + 零 AI 普通局部放大镜）**：网页阅读器与 Android 标准版原生阅读器均提供「关闭 / 智能气泡放大 / 普通局部放大镜」三档放大，100% 复用已解码的当前页位图、零二次拉流。AI 智能气泡由单一 C++17 源码编译的 `bubble_core.wasm` / 原生 JNI 与轻量三头微模型 `BubbleMicroUNet v4` 驱动，沿真实墨线原位浮起放大；普通局部放大镜零 AI 零模型、60fps 随手检视画面任意细节（桌面热键/右键拖动+滚轮调倍率，移动端单指长按避手指拖动、双指自动让位捏合缩放），老旧浏览器与低配机型亦完整可用。
- **日漫友好默认体验**：默认简体中文界面、纯黑护眼画布（无初始触摸区与模式弹窗干扰）；桌面端默认日漫右翻双页对开（宽幅跨页图自动独占一屏），移动端默认单页自适应；支持条漫长图模式、跨卷无缝连读与页级阅读进度双向同步。
- **默认支持 PDF 与漫画型 EPUB / KEPUB**：本地 / SMB、115、WebDAV 与 Google Drive 书库（含 `Rclone Crypt` 加密库）均可扫描并逐页流式阅读 PDF 与无 DRM 的 `.epub` / `.kepub.epub` 漫画。PDF 常见单图扫描页按需直抽，复杂页由内置 PDFium WebAssembly 渲染并缓存（支持空用户密码权限加密）；EPUB 首次打开时按物理偏移合并读取包装文档并缓存页序、OPF 独立封面与单卷 `rtl`/`ltr` 翻页方向（放行嵌入字体混淆），若探明为重排文字型轻小说 EPUB 则自动标记 `EPUB · 文本` 并提供原文件流式下载、跨卷连读一键跳过及管理员「按图片页提取」切换兜底。
- **网络串流加载进度可视化与三态省流模式**：阅读远程归档时实时展示建索引与单页拉取/解压的阶段、缓冲字节与耗时；管理员可配置全服省流策略（关闭 / 默认开启 / 强制全服开启），用户可按账号或单卷覆盖（最大宽度 `1280px` / JPEG 75% 仅在更小时生效，单页超 `3.5s` 且 `>= 1.5 MiB` 提示临时开启），保留 `/raw` 原图接口供无损查看或保存。
- **公网冷开书与 50 万+ 卷大库加速**：ZIP 建索引延迟解析局部文件头 `DataOffset`，并发 `ListPages` 经 `singleflight` 去重；冷封面受前台/后台双预算约束（网页 SPA 携带 `defer=1` 预热超时返 `503` 自动重试）；SQLite 主库采用 WAL 事务、重任务独立连接大缓存（受 Linux VMA 护栏保护、用完即释放）、`zip_indexes` 冷热分离与 `O(1)` 预聚合统计，保障 10 万系列 / 50 万+ 单册级流畅响应；后台系统设置表单 6 处兜底默认值（`api_rate_per_second=1`、`downurl_ttl_seconds=1200`、`range_block_size=1 MiB`、`range_cache_max_bytes=10240 MiB`、`page_cache_max_bytes=5120 MiB`、`max_page_size=100 MiB`）与真实运行默认保持一致（同时保留显式 `0` 配置）。

### 2. 响应式书架、阅读历史时间线与全平台客户端生态

- **全端自适应书架（`/`）、手机 5-Tab 与老旧 WebView 兼容**：默认跟随系统日/夜主题（可手动固定），顶栏与浏览器标签页统一切换黑白鱼标；窄屏提供原生风格底部 5-Tab 导航（书架 / 书库 / 书单 / 历史 / 管理或我的）与输入法弹起自动避让；全面兼容老旧 Android WebView（Chromium 80+），空闲状态零后台轮询。
- **书库秒开缓存、四级封面策略与三删「用户数据保险箱」**：服务端通过 `groupedShelfCache`（`32 MiB` / `32` 条目 LRU）与单次扫描 CTE 加速合并书架；支持四级封面优先级链（手动上传 > 单项指定 > 当前库 `local_first` / `metadata_first` > 全局默认，`local_first` 缺缓存零拆包自动回退外源）；扫库缺文件、监控删目录与后台删书库三大路径自动同事务暂存非白板阅读进度、人工元数据、自定义封面与书单归属至保险箱，随时按权限隔离恢复。
- **电纸书双端原生纯黑白生态、服务端实时算力卸载与退役 `/eink` 静态指引页**：
  - 服务端旧版网页 `/eink` 交互壳已正式退役，访问 `/eink` 返回极简纯黑白零 JS 中英双语静态客户端指引页；同时完整保留 `/api/v1/eink/probe` 与 **`eink_offload_v1`（`pipeline_rev: 2`）** 服务端实时算力卸载（单阶段滑窗内存 `< 900 KiB`，支持倍率自适应抗摩尔纹、6 种重采样核与 `Floyd-Steinberg` / `Atkinson` / `Bayer` 16 阶灰度抖动）。
  - 电纸书端全面由 **官方 Android 双风味同源原生纯黑白电纸书书架**（标准版 `mangaalpha-arm64.apk` 电纸书模式同时支持远端与本机内嵌服务端直连并可一键切回标准彩色模式；独立专版 `mangaalpha-eink.apk` 保持零 WebView / 零 Go / 零 `.mabm`）与 **官方 KOReader 插件 `mangaalpha.koplugin`**（统一共同 UI 语法与抽屉排布、支持中英双语切换与软硬件抖动互斥）承接。
- **阅读历史时间线（`/history`）、收藏夹（`/collections`）与阅读列表（`/readlists`）**：按自然日分组折叠连读卷并支持检索分页；收藏夹与阅读列表支持手动排序，并与官方 Android 客户端、Kobo 同步及第三方 Komga 客户端互通。
- **Kobo 无线书库同步与发送到 Kobo（`/kobo-send`）**：按账号管理 Kobo 设备（内置 19 款黑白/彩墨预设与抗摩尔纹/16 阶灰度抖动选项），按收藏夹/阅读列表勾选 `koboSync` 无线推送（库内 `.epub`/`.kepub.epub` 原样直传，漫画归档纯 Go 滑窗预转为 `EPUB3FL` KePub 并双向同步阅读进度与未读重置）；支持通过 `/kobo-send` 上传电子书至个人设备。
- **多版本切换、Bangumi 油猴脚本与单篇（One-shot）一体化详情**：支持按 Bangumi 排名排序与「合并相同 Bangumi ID」，作品页统一展示当前账号有权访问的全部书库版本；个人账号页可安装 Bangumi 油猴脚本在 `bgm.tv` 查看本库收录并经 `/bgm/{subjectID}` 直达；单册单篇固定显示「单篇」标识，支持同窗口同事务编辑系列与单卷元数据。
- **第三方客户端全面兼容**：除官方 Android 双风味客户端与官方 KOReader 插件外，服务端完整兼容 **Koharia（Android）**、**Mihon（Android，Komga 扩展）**、**KMReader（iOS / macOS）**（提供联合检索、`relevance` 排序、90 天进度重置墓碑、Komga SSE、分页作者接口与 HTTP `gzip`）以及标准 **OPDS v1.2 / OPDS-PSE** 客户端（含 `?convert=jpeg` 与 `/api/opds/v1.2`）。[KOReader](https://koreader.rocks/) · [`opdsforcomic.koplugin`](https://github.com/hugo1120/opdsforcomic.koplugin/releases)

### 3. 多存储源共存、通用 `Rclone Crypt` 解密、分层联合库与自动化流水线

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/showcase-admin-dark.jpg">
    <img src="docs/images/showcase-admin.jpg" alt="MangaAlpha 管理后台多源联合书库与 Bangumi 中文刮削中心实景" width="920">
  </picture>
</p>

- **本地磁盘与 SMB 挂载目录**：支持 Linux 本地盘 / CIFS 挂载及 Windows 盘符 / UNC 路径；通过 `io.ReaderAt` 原生随机直读（自动跳过 Range 分块磁盘缓存），去除多余 `stat` 开销并内置 **空挂载点防误删保护**。
- **115 网盘直连**：基于 115 Open API 获取目录与短期 `downurl`，支持可热重载的 `api_rate_burst` 突发桶与 `Range` 分块缓存按页流式读取；从 `v1.x` 原地升级可 **100% 保留原有书库 ID、系列记录、阅读进度、归档索引与封面缓存**。
- **多账号 WebDAV（CloudDrive2 / OpenList / 群晖 / Nextcloud）**：支持多账号配置、令牌桶统一限速（同时约束 `PROPFIND` 与 `Range` 读取防风控）、根目录空条目保护与自签 TLS 选项。
- **Google Drive（读写分离混合存储源）**：同时支持「自建 Google Cloud `client_id` OAuth 网页授权」与「直接粘贴 `rclone authorize "drive"` Token JSON」双模式接入（最小只读 Scope `drive.readonly`，统一 SQLite `TokenStore` 单飞刷新）。扫库期按需懒加载上游 `rclone` `ListR` 批量遍历目录并自动跳过 Google 在线文档（零 `rclone.conf` 外部文件、启动零建连）；翻页阅读期完全绕开目录树寻址，直接凭 `fileId` 经 `internal/netguard` 客户端与账号双通道令牌桶实现 `O(1)` HTTP `Range` 流式直读。
- **通用 `Rclone Crypt` 透明只读解密**：以装饰器形态通吃 **本地 / SMB、115、WebDAV、Google Drive 及联合库物理成员源**，原生支持原版 rclone `base32` 与 OpenList Crypt `base64` / `base32768` 文件名编码，自动兼容明文、`rclone obscure` 与 OpenList `___Obfuscated___` 混淆密码。扫库期仅在内存中解密目录/文件名并做 Unicode `NFC` 归一化（严格零字节读取，`rawSize <= 32` 延迟至首读校准），翻页时于 `1 MiB` 密文块磁盘缓存之上纯内存流式解密，缓存盘 100% 仅落密文零明文泄露。
- **分层叠加联合库（OverlayFS 风格）与自动化流水线**：可将任意未加密/加密物理库按优先级叠合为单一逻辑库，自动卷级互补与上层覆盖、故障透明回退、阅读进度双向写回底层副本；支持每日/每周定时串行流水线（扫库 → 联合库刷新 → 多源刮削 → 缺封面补首卷封面）、外部实时监控与轻量 `watch-agent` 模式，以及一键隐藏任意书库（保留全部数据与缓存，前台与客户端全链路隔离返回 `404`）。

### 4. 多源元数据刮削中心、Bangumi 授权检索、词典译名与 NSFW 隔离

- **声明式元数据市场、离线 Sidecar 引擎与书库离线导出**：
  - 支持订阅标准 `mangaalpha-repo-v1`（`repo.json`）元数据市场或手动接入本地 SQLite 源，纯 Go 流式解压（`.zst` / `.gz` / `.zip`）导入 `mangaalpha_meta_v1` / `mangaalpha_meta_v2` 或 `gallery_v1` 离线图库，构建只读 Sidecar（FTS5 + SHA-1）索引，并支持解析归档内嵌 `ComicInfo.xml` / `galleryinfo.txt` 与流式批量导出 `ComicInfo.xml`、现有书库一键转为置顶离线源及跨物理库查重日志。
  - 每个顶层书库（含联合书库）可自定义 `#1 → #2 → ...` **多源顺延优先级链**，离线源均未命中时自动由社区脱敏映射包（`mangaalpha_mapping_v1`）兜底。详见 [docs/METADATA_SOURCES.md](docs/METADATA_SOURCES.md)。
- **社区标签库（`EhTagTranslation`）画师/社团罗马音自动译日文（零侵入 Bangumi）**：
  - 内置中文标签翻译词典（`tag_translation_text_v1`，支持 `zh` / `bilingual` / `raw` 展示模式），并针对 `gallery_v1` 等外部社区图库源拆出的 `artist:` / `group:` 罗马音自动调用词典翻译为日文/原名（未收录时安全回退解析 `title_jpn` 头部 `[社团 (日文画师)]`）。
  - 管理后台提供仅针对外部词典源的原地译名刷新入口，物理隔离全部 Bangumi 已匹配条目（`bgm_subject_id > 0`）、更高优先级源与人工锁定字段，**100% 不触碰、不影响 Bangumi 刮削与元数据**。
- **Bangumi 离线快照（默认中文简介增强镜像）+ 授权实时检索与进度追踪**：
  - 后台一键下载离线索引本地秒级匹配，默认接入与官方 100% 同构的 **中文简介增强镜像（[`xJogger/bangumi-archive-zh`](https://github.com/xJogger/bangumi-archive-zh)）**，也可切回 `bangumi/Archive` 官方原版或自定义源，支持定时增量同步未锁定字段。
  - 支持 `api.bgm.tv/v0` 实时搜索/ID 绑定、已绑定 OAuth / PAT 账号的 NSFW 授权检索与单向卷/话进度追踪；支持独立专用代理（`http` / `https` / `socks5` / `socks5h`），**不影响 115 / WebDAV / 本地直连流量**。
- **NSFW 精准分级、多用户 RBAC、跨平台自升级、官方反馈中心与 AI Agent API**：
  - 严格依据 Bangumi 官方 `nsfw: true` 字段与扩展源规则（如 `gallery_v1` 仅 `Non-H` 豁免）分级，默认隐藏并按账号独立授权；支持 `1` 主管理员 + `N` 普通用户（`argon2id` 哈希，书库白名单、阅读进度、收藏夹、阅读列表、API Key 与 Bangumi 追踪全隔离）。
  - 支持 Session Cookie、HTTP Basic Auth、Bearer 与 `X-API-Key`；受保护真实封面与正文页图按 `?u=<userId>` 严格分区私有缓存（裸页图、`/raw` 与占位回退强制 `private, no-store`）。
  - 服务端每 24 小时自动检测更新并支持 `SHA256SUMS` 校验自升级（当 GitHub 下载受阻时自动回退至官方加速镜像 `dl.malpha.cc`，强制通过编译内置的 `Ed25519` 公钥验签 `SHA256SUMS.sig` 与精确版本标签后再核验归档 SHA-256），支持导出全路径脱敏诊断日志或经管理后台「**官方反馈中心**」（[malpha.cc/feedback](https://malpha.cc/feedback)）一键提交报告；管理员专属 `/api/agent/v1` 支持增量入库通知（`POST /api/agent/v1/ingest/notify`）、扩展源检索、元数据绑定与多源刮削调度。[Agent API 参考手册](docs/AGENT_API.md)

---

## 尚不支持

- 固实（Solid）RAR、分卷 RAR、7z（非固实加密 ZIP / RAR4 / RAR5 已支持在网页阅读器与原生阅读器输入并记住解压密码，同文件夹自动复用并在后台集中管理）
- 设置了非空打开密码的 PDF、受 DRM（如 Adobe ADEPT / Readium LCP / FairPlay）加密的 EPUB，以及 `.mobi` / `.azw3` 格式；重排文字型 `.epub` 在线漫画阅读器不作流式文字重排渲染（已支持书库入库、封面与元数据识别、网页/OPDS 原文件下载及 Kobo 原样同步阅读）
- 对远程网盘或本地磁盘上的原始文件执行上传、删除、移动或重命名（书库始终只读访问你的漫画源文件）
- 公开自助注册（普通用户均由管理员在后台统一创建与授权）
- 上游 `downurl` 或 WebDAV 服务端不支持 HTTP `Range` 时静默整包下载（会明确返回 `501 RANGE_NOT_SUPPORTED`）

---

## 快速开始

**下载并启动 → 设置管理员 → 添加书库并扫描 → 开始阅读**

### 方式一：Windows 下载即用

1. 从 [GitHub Releases](https://github.com/xJogger/MangaAlpha/releases/latest) 或官方加速镜像 `dl.malpha.cc`（查看最新清单 [`SHA256SUMS`](https://dl.malpha.cc/releases/latest/SHA256SUMS) 与离线 `Ed25519` 签名 [`SHA256SUMS.sig`](https://dl.malpha.cc/releases/latest/SHA256SUMS.sig)，按清单中的精确文件名经 `https://dl.malpha.cc/releases/latest/<文件名>` 下载，例如 `mangaalpha_v4.10.0_windows_amd64.zip`）下载 `_windows_amd64.zip` 压缩包并解压。
2. 双击运行 `mangaalpha.exe`（无控制台黑窗，自动常驻系统托盘）后，默认浏览器会自动打开 `http://127.0.0.1:25600/` 并引导完成首次管理员用户名与密码设置；点击托盘小鱼图标可随时打开书架，右键菜单可打开管理后台、数据目录、运行日志（`mangaalpha.log`）或安全退出服务。如需以无托盘命令行/Windows 服务模式运行，可附加 `--no-tray` 参数。
3. **数据目录策略（v3.7.0+）**：未显式传入 `--data-dir` / `FK115_DATA_DIR` 时，全新安装默认优先在 `mangaalpha.exe` 同目录创建并使用 `data` 文件夹（避免长期占用 C 盘空间）；若安装目录无读写权限（如 `C:\Program Files\`）则自动回退至 `%LOCALAPPDATA%\fake-komga-115\data`。从旧版原地升级且 C 盘已有主库 `fake-komga-115.db` 时会自动沿用旧目录，零数据丢失；如需迁出 C 盘，右键托盘退出程序后将旧数据目录整体复制到 `mangaalpha.exe` 同目录并命名为 `data` 即可自动切换。

### 方式二：Linux / macOS 二进制运行

```bash
chmod +x mangaalpha
./mangaalpha
```

浏览器打开 `http://127.0.0.1:25600/` 设置管理员账号密码后，进入右上角「管理后台」（`/admin`）添加存储源与书库即可。

### 方式三：Docker 部署

若需读取宿主机本地磁盘或宿主机已挂载的 SMB 共享目录（如 `/share/manga`），将其以 `:ro` 只读方式映射进容器即可：

```bash
docker run -d \
  --name mangaalpha \
  --restart unless-stopped \
  -p 25600:25600 \
  -v mangaalpha-data:/data \
  -v /share/manga:/manga:ro \
  -e TZ=Asia/Shanghai \
  xjogger/mangaalpha:v4.10.0
```

> 镜像说明：主镜像仓库为 `xjogger/mangaalpha`（自 `v3.8.0` 起由发版流水线双仓自动构建同步）；旧镜像地址 `blacktal/fake-komga-115` 继续同步推送完全一致的多架构镜像，已有部署无需迁移。

### 方式四：从源码构建

完整构建（含内置 Suwayomi 阅读器静态包与 `tsc --noEmit` 校验）需要 Go 1.26+、Node.js 24+、Python 3 与 `pnpm`（或 `corepack`）：

```bash
git clone https://github.com/xJogger/MangaAlpha.git
cd MangaAlpha
make build
./mangaalpha
```

### 官方 Android 客户端（标准版 + 独立墨水屏专版，可同机共存）

官方 Android 客户端按设备形态提供两个独立签名 APK（同证书不同包名，可共存安装，共享同一套原生纯黑白电纸书书架与原生阅读器）：

- **标准版（`mangaalpha-arm64.apk`）**：面向 Android 8.0+ ARM64 手机与平板。全新安装默认直入远端连接网页书架 + 原生 Mihon 阅读器（支持三档放大与三端同源倍率自适应抗摩尔纹），可在「手机端设置」按需切换至**电纸书模式**（内置与专版同源的零 WebView 原生纯黑白分页书架，远端与本机内嵌服务均支持，并可一键切回标准彩色模式）或**服务器 + 阅读器模式**（本机内嵌纯 Go 服务，支持手机目录 SAF / 115 / WebDAV / Google Drive / Rclone Crypt 并可选局域网共享）；老版本覆盖升级自动保留原有运行模式。
- **独立墨水屏专版（`mangaalpha-eink.apk`）**：面向开放式 Android 墨水屏设备（向下兼容 **Android 6.0+** 及 **32 位 `armeabi-v7a` / 64 位 `arm64-v8a`**）。**零 WebView、零内嵌 Go 服务、零 AI 模型（`.mabm`）体积负担**，采用纯黑白（`#000000`/`#FFFFFF`）无动画分页原生书架、独立高对比黑白图标与原生阅读器，内置 Let's Encrypt `ISRG Root X1/X2` 证书与自签证书 TOFU 信任钉扎、多厂商 EPD 硬件全刷与免 ADB 墨水屏硬件探测。

双版本均支持应用内检查更新（蜂窝网络确认 + `SHA256SUMS` / `Ed25519` `SHA256SUMS.sig` 离线验签 + 专版自动匹配对应 APK）与脱敏诊断日志导出。官方加速直链：[`mangaalpha-arm64.apk`](https://dl.malpha.cc/releases/latest/mangaalpha-arm64.apk) · [`mangaalpha-eink.apk`](https://dl.malpha.cc/releases/latest/mangaalpha-eink.apk) ｜ [GitHub Releases](https://github.com/xJogger/MangaAlpha/releases/latest) · [使用说明](docs/ANDROID.md)

> 官方加速镜像 `dl.malpha.cc` 仅镜像官方自有安装包、双签名 APK 与官方 KOReader 插件（[`mangaalpha.koplugin.zip`](https://dl.malpha.cc/koplugin/latest/mangaalpha.koplugin.zip)），并强制随附 `SHA256SUMS` + `SHA256SUMS.sig`（`Ed25519` 离线签名，绑定精确仓库与版本标签，可使用 `cmd/releasesign verify` 离线复验）；不镜像任何第三方社区离线数据库。

### 命令行参数与环境变量

| 参数 | 环境变量 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `--host` | `FK115_HOST` | `0.0.0.0` | HTTP 监听地址 |
| `--port` | `FK115_PORT` | `25600` | HTTP 监听端口 |
| `--data-dir` | `FK115_DATA_DIR` | Windows: 优先 `<exeDir>\data`（已有 C 盘旧库沿用旧目录，无写权限回退 `%LOCALAPPDATA%\fake-komga-115\data`）<br>Linux / macOS: `./data`（服务部署建议显式传绝对路径）<br>Docker: `/data` | SQLite 数据库、Bangumi 索引、封面与缓存目录 |
| `--open-browser` | `FK115_OPEN_BROWSER` | Windows: `true` / 其他: `false` | 启动后是否自动打开浏览器 |
| `--no-tray` | `FK115_NO_TRAY` | `false` | 仅 Windows 生效：禁用系统托盘图标，以无界面后台模式运行 |
| `--trusted-proxies` | `FK115_TRUSTED_PROXIES` | 默认信任回环与常见私网段 | 逗号分隔的可信反向代理 IP/CIDR（传 `none` 禁用） |
| `--version` | — | — | 打印版本号并退出 |

> 无人值守首次部署另支持 `FK115_ADMIN_USERNAME`、`FK115_ADMIN_PASSWORD`，存算分离轻量监听另支持 `FK115_MODE=watch-agent`；可信代理与公网部署清单详见 [docs/REVERSE_PROXY.md](docs/REVERSE_PROXY.md)。

---

## 存储源、刮削与客户端使用提示

### 配置多类存储源
1. **服务器本地 / SMB 挂载目录**：无需预配账号。Linux 推荐通过 `cifs` 挂载 NAS 共享（如 `/share/manga`），Windows 可用映射盘符（`Z:\Manga`）或 UNC 路径（`\\nas\manga`）。
2. **115 网盘**：打开 [OpenList 授权工具](https://api.oplist.org/)，选择 115 网盘 OAuth2 授权登录，勾选「使用 OpenList 提供的参数」获取 Token，将 `Refresh Token` 与 `Access Token`（可选）粘贴到「管理后台 → 存储源 → 115 开放平台令牌」保存并验证，随后在「书库管理」添加目录并扫描（切勿公开分享 Token）。详见 [OpenList 115 授权说明](https://doc.oplist.org/guide/drivers/115_open)。
3. **WebDAV（CloudDrive2 / OpenList / NAS）**：
   - **CloudDrive2** 默认 WebDAV 根地址通常为 `http://<IP>:19798/dav`；
   - **OpenList** 默认 WebDAV 根地址通常为 `http://<IP>:5244/dav`；
   - 挂载云盘时建议将 WebDAV 账号「请求限速」设为 `2 ~ 4` req/s 平稳防风控。
4. **Google Drive**：在「管理后台 → 存储源」新增 Google Drive 账号，可选择「填入自建 Google Cloud `client_id` / `client_secret` 网页 OAuth 授权」（仅请求最小只读权限 `drive.readonly`）或「直接粘贴本地 `rclone authorize "drive"` 产出的 Token JSON」；保存后即可选择云盘/共享云端硬盘目录建库扫描。
5. **通用 `Rclone Crypt` 透明只读解密**：在任意本地 / SMB、115、WebDAV 或 Google Drive 物理书库的「新建 / 编辑书库」弹窗中展开「透明解密（Rclone / OpenList Crypt）」，填入主密码（与可选 Salt，支持明文、`rclone obscure` 及 OpenList `___Obfuscated___` 混淆串）并核对文件名编码（原版 rclone 默认 `base32`，OpenList Crypt 默认 `base64`，另支持 `base32768`）；加密与未加密物理库可自由混编进同一联合虚拟库。

### 元数据刮削与 Bangumi 链接说明
- **推荐流程**：首次在「管理后台 → 元数据刮削」点击「一键下载并构建离线索引库」（默认 Bangumi 中文简介增强镜像），按需在社区元数据市场订阅并同步扩展离线源/词典/映射包，就绪后启动「批量自动刮削」；已接入 `gallery_v1` 与 `EhTagTranslation` 词典时，可在元数据设置中一键原地刷新外部源画师/社团日文译名（自动跳过 Bangumi 已匹配与人工锁定条目）。
- **路由器透明代理与显式代理**：外部元数据请求原生兼容标准透明代理 Fake-IP（`198.18.0.0/15`、`fc00::/18`）与双栈 DNS 屏蔽占位；若使用非标 Fake-IP 段或自建内网镜像，可在「元数据刮削 → 网络代理」中配置显式 HTTP / SOCKS5 代理。
- `+` 或 `&` 连接的标题仅在完整标题吻合或各部分同属一部作品正式标题/别名时才参与自动匹配，合集不会误匹配单部作品，仍可手动搜索或填条目 ID 绑定。
- **为什么个别作品点击 `bgm.tv` 链接提示“数据库中没有查询您所指定的条目”？** 这是 Bangumi 官网未登录访问限制，在浏览器登录 `bgm.tv` 账号后重新打开即可正常查看。

### 连接客户端与 AI Agent

1. **官方 Android 客户端（Android 手机、平板及墨水屏首选）**。手机/平板下载 `mangaalpha-arm64.apk`（支持网页书架、本机内嵌服务与一键切换原生纯黑白电纸书书架），开放式墨水屏可直接使用零 WebView 独立专版 `mangaalpha-eink.apk`；填入服务器地址登录后即可畅读并双向同步阅读进度与设置。[Releases](https://github.com/xJogger/MangaAlpha/releases/latest) · [使用说明](docs/ANDROID.md)
2. **Koharia（Android）、Mihon（Android）与 KMReader（iOS / macOS）（第三方 Komga 客户端）**。Koharia（Android）与 KMReader（iOS / macOS）新增 Komga 服务器时填入 `http://<服务器IP>:25600` 与账号密码，或使用个人 API Key；Mihon（Android）安装 Komga 扩展后填入同一地址与账号密码。[Koharia](https://github.com/Mister-album/Koharia) · [Mihon](https://mihon.app/)
3. **Kobo 阅读器（无线书库同步与 `/kobo-send`）**。在网页「账号设置（`/account#kobo`）」添加 Kobo 设备并选择机型或自定义分辨率，将生成的同步链接填入 Kobo 配置文件的 `[OneStoreServices]` `api_endpoint`，即可无线同步勾选了「同步到 Kobo」的收藏夹/阅读列表及 `/kobo-send` 上传的 EPUB；如需屏蔽官方固件联网检测，可参阅官网 [Kobo 离线检测补丁教程](https://malpha.cc/manual/account/kobo-offline-patch)。
4. **KOReader（封闭式墨水屏推荐）**。优先推荐使用官方 **`mangaalpha.koplugin`** 原生插件直连 MangaAlpha 书架并开启服务端 `eink_offload_v1`（`pipeline_rev: 2`）实时 16 阶抖动与倍率自适应抗摩尔纹卸载；亦可安装漫画 OPDS 插件，在 `OPDS catalog (Comic)` 填入 `http://<服务器IP>:25600/api/opds/v1.2` 与账号密码逐章阅读并同步进度。其他标准 OPDS 客户端可接入 `http://<服务器IP>:25600/opds/v1.2/catalog`，使用 OPDS-PSE 在线页流与 OpenSearch 搜索。[KOReader](https://koreader.rocks/) · [`opdsforcomic.koplugin`](https://github.com/hugo1120/opdsforcomic.koplugin/releases)
5. **AI Agent 治理、外部增量入库与反馈契约**。携带 `Authorization: Bearer <API_KEY>` 请求 `GET /api/agent/v1/manifest` 可发现管理能力，自动化下载/同步脚本可调用 `POST /api/agent/v1/ingest/notify` 按路径触发防抖增量刷新（无需全库重扫）；遇到 Bug 优先推荐使用管理后台「官方反馈中心」或 [malpha.cc/feedback](https://malpha.cc/feedback) 一键提交（严禁让 Agent 读取或提交 `MAFB-` 反馈码），功能建议与备选 Bug 报告继续支持配套模板（[`bug_report.yml`](.github/ISSUE_TEMPLATE/bug_report.yml) / [`feature_request.yml`](.github/ISSUE_TEMPLATE/feature_request.yml)）的脱敏 Markdown 草稿交由用户审阅发布，疑似安全漏洞遵循 [SECURITY.md](SECURITY.md) 私下报告。[Agent API 参考手册](docs/AGENT_API.md)

---

## 从 `v1.x` 升级与备份

**v2 是一次不兼容升级**：首次访问需设置管理员账号密码并在客户端补填认证信息；v1 的外部跨域（CORS）白名单已移除，请改用内置书架与阅读器；NSFW 系列默认隐藏，可在后台随时调整。

1. 停止旧服务并完整备份数据目录（Docker 为 `/data` 卷，备份含凭据请妥善保管）。
2. 以**同一个数据目录**启动新版，首次启动自动迁移 SQLite 并保留原有 115 书库 ID、阅读进度、索引与封面，无需重扫。
3. 在网页完成管理员初始化并确认书库与进度无误后再配置客户端；若需回退，请退出新版后用备份恢复。

Linux systemd 升级示例：

```bash
systemctl --user stop fake-komga-115
cp -a data /path/to/backup/fake-komga-115-before-v2
# 替换二进制，保留原来的 --data-dir
systemctl --user start fake-komga-115
```

---

## 项目文档

- **官方文档站**：[https://malpha.cc](https://malpha.cc)（提供完整中文与英文手册）
- [docs/ANDROID.md](docs/ANDROID.md)：官方 Android 双风味客户端接入、原生阅读器、原生电纸书模式、SAF 授权、局域网服务与签名构建
- [docs/AGENT_API.md](docs/AGENT_API.md)：AI Agent 专用书库管理接口（`/api/agent/v1`）参考手册
- [docs/METADATA_SOURCES.md](docs/METADATA_SOURCES.md)：开放元数据市场（`repo.json`）、离线索引规范、标签翻译词典、脱敏映射包与 SSRF 防护规范
- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)：系统架构、鉴权、多源流式读取、多源元数据中心与内置阅读器原理
- [docs/INVARIANTS.md](docs/INVARIANTS.md)：跨层架构不变量总纲、B 树活页故障域分册与守卫单测索引
- [docs/REVERSE_PROXY.md](docs/REVERSE_PROXY.md)：公网部署安全清单与 Caddy / Nginx / NPM / Cloudflare Tunnel HTTPS 反向代理示例
- [docs/RELEASING.md](docs/RELEASING.md)：维护者的发版、性能回归校验、产物验证与 Docker `latest` 切换流程
- [scripts/perf/README.md](scripts/perf/README.md)：纯合成大库（最高 50 万卷）三层性能回归测试套件与弱网跨版本对比说明
- [CONTRIBUTING.md](CONTRIBUTING.md)：PR 贡献规范、本地自检命令及免配环境的个人 Fork GitHub Actions 指南
- [AGENTS.md](AGENTS.md)：面向开发者与 AI 编程助手的仓库规范与构建指引
- [SECURITY.md](SECURITY.md)：安全模型与敏感信息保护边界

---

## 致谢上游与开源生态

**MangaAlpha** 站在众多优秀开源项目与开放社区的肩膀上，在此向所有上游作者与维护者致以诚挚的感谢：

- **[Suwayomi / Suwayomi-WebUI](https://github.com/Suwayomi/Suwayomi-WebUI)**（MPL-2.0）：提供了体验极其出色的现代化漫画 Web 阅读器前端实现，本项目的内置阅读器（`/reader/*`）基于其源码适配构建。
- **[Komga](https://komga.org/)（[@gotson](https://github.com/gotson)）**：定义了清晰、成熟的漫画数字书库领域模型与 REST API 规范，让跨客户端生态互联成为可能。
- **[Bangumi 番组计划](https://bgm.tv/) 与 [`bangumi/Archive`](https://github.com/bangumi/Archive)**：感谢 Sai 与全体番组计划维基编辑者多年积累的高质量中文 ACGN 资料库，以及官方持续开放的离线数据快照与 Open API。
- **[rclone](https://rclone.org/)**（MIT）：提供成熟可靠的 `backend/crypt` 与 `backend/drive` 纯 Go 实现，为 MangaAlpha 的通用只读透明解密层与 Google Drive `ListR` 扫库提供坚实基础。
- **[EhTagTranslation/Database](https://github.com/EhTagTranslation/Database)**：提供高质量社区标签、画师与社团翻译词典，助力外部社区图库源实现中文标签与画师/社团日文原名还原。
- **[OpenList](https://github.com/OpenListTeam/OpenList) 与 [`OpenListTeam/115-sdk-go`](https://github.com/OpenListTeam/115-sdk-go)**：提供了稳定易用的 115 开放平台 Go SDK、OAuth 授权工具以及优秀的 WebDAV 多存储聚合实践。
- **[CloudDrive2](https://www.clouddrive2.com/)**：提供了高性能的云盘挂载与标准 WebDAV 服务支持，让多种网盘通过 WebDAV 流式接入漫画书库更加便捷。
- Android 原生阅读器的 Compose 界面、分页和条漫渲染基于 Mihon `v0.21.3`、ImageDecoder 与 Subsampling Scale Image View 适配，三者均使用 Apache License 2.0。[Mihon](https://github.com/mihonapp/mihon) · [ImageDecoder](https://github.com/mihonapp/image-decoder) · [Subsampling Scale Image View](https://github.com/tachiyomiorg/subsampling-scale-image-view) · [许可与声明](docs/licenses/android-reader/)
- 感谢 Koharia 维护 Komga 客户端及相关兼容能力。[Koharia](https://github.com/Mister-album/Koharia)
- **[KOReader](https://koreader.rocks/) 与 [`opdsforcomic.koplugin`](https://github.com/hugo1120/opdsforcomic.koplugin)**（[@hugo1120](https://github.com/hugo1120)）：为墨水屏设备带来了体验极佳的漫画阅读底座与 OPDS 逐页流式阅读能力。
- **Go 核心开源库**：感谢 [`modernc.org/sqlite`](https://gitlab.com/cznic/sqlite)（纯 Go 无 CGO SQLite 引擎）、[`klauspost/compress`](https://github.com/klauspost/compress)（纯 Go Zstandard 流式解压）、[`nwaples/rardecode`](https://github.com/nwaples/rardecode)（纯 Go RAR4/RAR5 解码器）、[`go-chi/chi`](https://github.com/go-chi/chi) 与 Go 标准库及 `golang.org/x` 团队。
- **PDF 阅读**由 [go-pdfium](https://github.com/klippa-app/go-pdfium)、[wazero](https://github.com/tetratelabs/wazero) 和 [PDFium](https://pdfium.googlesource.com/pdfium/) 提供支持。发行版包含[许可与声明](docs/licenses/pdf/)。
- **[霞鹜文楷 (LXGW WenKai)](https://github.com/lxgw/LxgwWenKai)**（SIL OFL 1.1）：大版本代号展示所用中文字形子集取材自霞鹜文楷开源字体。
- **[OpenCC](https://github.com/BYVoid/OpenCC)**（Apache-2.0）：繁简与日文异体字搜索折叠字表（`internal/cjk/table_data.go`）基于 OpenCC 开放词典生成。
- **原位异形气泡贴纸模型学术数据集致谢**：内置双档轻量级气泡分割模型 `BubbleMicroUNet v4`（Web 极速档 `v4-Web-Fast` `1.03 MiB` / Android 标准版 `v4-App-Pro` `2.19 MiB` / 墨水屏专版 `0 B` 物理隔离；独立训练 W8A32 三头权重，绝不二次分发任何数据集图像）训练期间参考并致谢东京大学 Aizawa-Yamasaki-Matsui Lab 的 **`Manga109-s`** 数据集以及 **`MS92 / MangaSegmentation`**（`"Copyrighted by Minshan Xie"`，Minshan Xie et al., CVPR 2025）。[完整引用与声明](docs/licenses/BUBBLE_MODEL_DATASETS.md)

<p align="center">
  <img src="docs/images/mangaalpha-stamp.png" alt="MangaAlpha 的 Café Alpha 风格线稿小鱼印章" width="96">
</p>

---

## 开源许可

- 主服务代码、内置书架与管理后台前端遵循 [MIT License](LICENSE) 开源。
- 内置网页阅读器（`web/reader/` 与 `/reader/*` 构建产物）基于上游 [Suwayomi-WebUI](https://github.com/Suwayomi/Suwayomi-WebUI) 修改集成，该子模块与衍生适配文件遵循 [Mozilla Public License 2.0 (MPL-2.0)](web/reader/LICENSE)。
- Android 原生阅读器中的 Mihon `v0.21.3` Compose 界面和分页、条漫渲染适配，以及 ImageDecoder 与 Subsampling Scale Image View，均遵循 Apache License 2.0。[第三方许可全文与组件来源](docs/licenses/android-reader/)
- 内嵌的大版本代号字形子集（`internal/httpserver/static/ui/codename-subset.woff2`）源自 [LXGW WenKai](https://github.com/lxgw/LxgwWenKai)，遵循 [SIL Open Font License 1.1](internal/httpserver/static/ui/LICENSE-LXGW-WenKai-OFL.txt)。
- CJK 繁简与日文异体字折叠字表（`internal/cjk/table_data.go`）源自 [OpenCC](https://github.com/BYVoid/OpenCC) 开源词典，遵循 Apache License 2.0。
- 气泡分割权重 `BubbleMicroUNet`（`*.mabm`，如 `web/reader/public/models/bubble_micro_unet_v2.mabm`）仅发布独立训练的纯数值参数权重，不二次分发任何学术数据集原图，详见[学术数据集致谢与声明](docs/licenses/BUBBLE_MODEL_DATASETS.md)。
- **预训练模型权重独立许可（[models/LICENSE-WEIGHTS](models/LICENSE-WEIGHTS)）**：仓库全部 MangaAlpha 源代码（含 C++17 / WASM / Kotlin / TypeScript 推理引擎）遵循上述 MIT 等开源许可，与随附预训练二进制权重文件（`*.mabm`）显式解耦；预训练权重独立适用 **CC-BY-NC-4.0** 非商业开源许可，商业分发可自由使用 MIT 推理核加载自训权重。
