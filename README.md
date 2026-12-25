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

**MangaAlpha**（原名 `fake-komga-115`）是一个 **100% 纯 Go（`CGO_ENABLED=0`）单文件自包含**的 Komga 兼容漫画书库与阅读服务端，并提供支持**远端连接与本机独立运行**的**官方 Android 客户端**，内置原生阅读器。

它把 **115 网盘**、**服务器本地 / SMB 挂载目录** 与 **WebDAV（CloudDrive2 / OpenList / NAS）** 统一汇入同一个书库（支持多源分层叠加联合库），内置 **响应式网页书架与阅读历史时间线**、**电纸书服务端算力卸载与双端原生纯黑白电纸书生态（官方 Android 双风味同源原生书架与 KOReader 插件 `mangaalpha.koplugin`；原网页 `/eink` 已退役为纯黑白零 JS 静态指引页）**、**支持自动裁切白边的简体中文双页网页阅读器**、**Kobo 书库同步与发送到 Kobo（`/kobo-send`）**、**多源元数据刮削中心（内置 Bangumi 中文简介增强镜像与声明式元数据市场）**、**跨平台更新检测** 与 **AI Agent 书库治理接口**，并完整兼容 **Koharia（Android）**、**Mihon（Android，Komga 扩展）**、**KMReader（iOS / macOS）** 与 **KOReader（官方插件 + OPDS v1.2 / OPDS-PSE）** 客户端。

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/arch-overview-dark.svg">
    <img src="docs/images/arch-overview-light.svg" alt="MangaAlpha 多源只读存储与全平台阅读数据流架构图" width="920">
  </picture>
</p>

> **零隐式拆包与按需流式承诺**：启动、目录扫描、离线元数据刮削与书架/详情浏览阶段仅读取目录层级及已落库元数据，**绝不隐式打开或读取漫画归档内部字节**；仅当读者实际打开某一卷翻页、管理员显式触发维护任务，或主动触发 Kobo KePub 转换时，才按需读取对应归档字节。

---

## 核心特性

### 1. 内置简体中文阅读器（自动裁切白边 · 双页拼合 · 串流进度）

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/showcase-reader-dark.jpg">
    <img src="docs/images/showcase-reader.jpg" alt="MangaAlpha 桌面端双页对开与手机端自动裁切白边实拍" width="920">
  </picture>
</p>

- **纯前端自动裁切白边 / 黑边**：基于 `Suwayomi-WebUI`（无 GraphQL/WebSocket 纯 REST 宿主适配）打造，浏览器端本地采样边界并经 `OffscreenCanvas` 实时裁切缓存，**零服务端 CPU 占用**。手机/窄屏（`< 900px`）默认开启实现满屏沉浸阅读，桌面/宽屏（`>= 900px`）默认关闭保留原版比例，均可按全局默认或单部作品随时开关。
- **日漫友好默认体验**：默认简体中文界面、纯黑护眼画布（无初始触摸区与模式弹窗干扰）；桌面端默认日漫右翻双页对开（宽幅跨页图自动独占一屏），移动端默认单页自适应；支持条漫长图模式、跨卷无缝连读与页级阅读进度双向同步。
- **默认支持 PDF 与漫画型 EPUB / KEPUB**：115、本地 / SMB 和 WebDAV 书库均可扫描并逐页流式阅读 PDF 与无 DRM 的 `.epub` / `.kepub.epub` 漫画。PDF 常见单图扫描页按需直抽，复杂页由内置 PDFium WebAssembly 渲染并缓存（支持空用户密码权限加密）；EPUB 首次打开时按物理偏移合并读取包装文档并缓存页序、OPF 独立封面与单卷 `rtl`/`ltr` 翻页方向（放行嵌入字体混淆），若探明为重排文字型轻小说 EPUB 则自动标记 `EPUB · 文本` 并提供原文件流式下载、跨卷连读一键跳过及管理员「按图片页提取」切换兜底。
- **网络串流加载进度可视化**：在阅读 115 / WebDAV 远程归档时，实时展示首次建索引与单页拉取/解压的来源、阶段、已缓冲字节、百分比进度条与耗时；本地或缓存命中页面零额外干扰。
- **三态省流模式与 `/raw` 无损原图**：管理员可配置全服省流策略（关闭 / 默认开启 / 强制全服开启），用户可在阅读器或个人设置覆盖。开启后服务端有界重采样页图至最大宽度 `1280px`、JPEG 质量 `75%`（缓存 `5 分钟`，仅在体积更小时返回），单页耗时超过 `3.5s` 且体积不小于 `1.5 MiB` 时提示本卷临时开启省流；保留 `/raw` 原图接口供无损查看或保存。
- **公网冷开书与大库查询加速**：ZIP 建索引延迟解析局部文件头 `DataOffset`，并发 `ListPages` 经 `singleflight` 合并去重，网页阅读器并行启动；内容哈希静态前端资产启用 `immutable` 缓存；冷封面受 `4s` 前台/`20s` 后台预算约束（网页 SPA 携带 `defer=1` 时预热超时返回 `503` 并自动重试破缓存，第三方客户端继续返回占位图）；单系列、多版本与外部封面查询针对无 `sqlite_stat1` 场景强制走选择性索引，避免大库全表扫描；后台系统设置表单 6 处兜底默认值（`api_rate_per_second=1`、`downurl_ttl_seconds=1200`、`range_block_size=1 MiB`、`range_cache_max_bytes=10240 MiB`、`page_cache_max_bytes=5120 MiB`、`max_page_size=100 MiB`）与真实运行默认保持一致（同时保留显式 `0` 配置）。

### 2. 响应式书架、阅读历史时间线与客户端生态

- **全端自适应书架（`/`）、老旧 WebView（Chrome 80+）兼容与昼夜图标统一**：默认自动跟随系统日/夜模式（可手动固定），顶栏与浏览器标签页（含 `/reader/*` 阅读器）统一按书架主题切换黑底白鱼 / 白底线稿鱼标识；针对 `360px ~ 412px` 手机竖屏与老旧 Android WebView（Chromium 80+）深度适配加固，零挤压裁切，空闲状态零后台轮询。
- **书库秒开缓存与分页 / 无限滚动浏览体验**：服务端通过 `groupedShelfCache`（`32 MiB` / 最多 `32` 条目 LRU）缓存合并代表 ID 列表（覆盖 5 种常用排序升降序与全部分页尺寸/页码），配合单书库未合并总数缓存、`WITH grouped AS MATERIALIZED` 单次扫描 CTE 及启动/目录变更后自动预热全库与前 16 个已启用顶层书库（自动跳过批量写入期）。网页书架分页模式提供顶部 + 底部双分页栏与页码直跳，翻页或切库时自动滚顶；无限滚动模式追加不跳顶，从作品页浏览器返回时按卡片锚点最多回填 5 页并恢复视口位置（静默刷新保留已加载页范围）。
- **电纸书双端原生生态与退役 `/eink` 静态指引页**：服务端旧版网页 `/eink` 交互壳已正式退役，仅保留纯黑白零 JS 静态客户端指引页，并完整保留 `/api/v1/eink/probe` 与 `eink_offload_v1` 服务端实时算力卸载（倍率自适应抗摩尔纹与 16 阶抖动）；电纸书端浏览与阅读由 **官方 Android 客户端双风味同源原生纯黑白电纸书书架**（标准版支持远端与本机内嵌服务端直连并可一键切回标准彩色模式，独立专版 `mangaalpha-eink.apk` 保持零 WebView / 零 Go / 零 `.mabm`）与 **官方 KOReader 插件（`mangaalpha.koplugin`）** 承接。
- **阅读历史时间线（`/history`）**：按本机自然日分组（`今天` / `1~6 天前` / `YYYY-MM-DD`）记录阅读中与已读完卷；同一天连读同一部作品的多卷自动折叠并可一键展开「当天另有 N 卷」，支持按书名/卷名检索与分页加载。
- **收藏夹（`/collections`）与阅读列表（`/readlists`）** 支持手动排序、从作品或单卷页快捷加入，并与官方 Android 客户端、Kobo 书库同步及支持 Komga REST 的客户端同步。
- **Kobo 书库同步与发送到 Kobo（`/kobo-send`）**：按账号管理 Kobo 设备（内置 19 款黑白/彩墨 KCC 预设机型及自定义分辨率，支持根据请求头自动识别型号一键采用），按收藏夹与阅读列表勾选「同步到 Kobo（`koboSync`）」；库内 `.epub` / `.kepub.epub` 默认原样流式直传 Kobo，漫画归档（ZIP/RAR/PDF）与上传的文字 `.epub`/`.kepub.epub` 由纯 Go 转换为 KePub 推送至 Kobo 原生书架并双向同步阅读进度与未读重置；从「账号设置（`/account`）」页头或「Kobo 书库同步」卡片打开独立的 `/kobo-send` 页面，按配额上传电子书至个人全部或指定 Kobo 设备。
- **多版本切换与 Bangumi 油猴脚本**。网页书架（含官方 Android 客户端内的书架）支持按 Bangumi 排名排序及「合并相同 Bangumi ID」。无论是从全部书库、单书库入口还是遗留多版本书签进入，作品页均统一展示当前账号有权限访问的全部书库版本并支持一键切换与继续最近阅读；跨库卡片和详情页标注书库及文件来源。可从个人账号页（`/account`）安装 Bangumi 油猴脚本，在浏览 `bgm.tv` 时查询本库收录状态，并通过 `/bgm/{subjectID}` 打开作品。
- **系列分卷元数据与单篇（One-shot）详情**。Komga `booksMetadata` 汇总各卷标签、作者、最早有效发行日和按卷序首个非空简介。系列简介为空时，书架使用该分卷简介。单册单篇（One-shot）固定显示「单篇」标识，在原有 `/series/{id}` 地址提供系列与单卷一体化详情。管理员可在同一窗口编辑系列与单卷元数据，并在同一事务内保存。
- **Android 手机和平板首选官方 Android 客户端**。远端连接模式无需手机常驻本机服务，首次启动提供电纸书模式（远程）、阅读器模式（远程）与服务器 + 阅读器模式（本机内嵌服务）三选一引导，内置 Mihon 经典默认浅/深色配色原生阅读器；在移动蜂窝网络下下载 APK 或通过内嵌服务拉取离线元数据包均提供确认/跳过保护。服务端继续兼容 **Koharia（Android）**、**Mihon（Android，Komga 扩展）** 与 **KMReader（iOS / macOS）**，提供联合检索、`relevance` 排序、90 天进度重置墓碑、Komga SSE、分页作者接口与 HTTP `gzip`。
- **墨水屏与 OPDS**。开放式 Android 墨水屏推荐使用独立墨水屏专版 `mangaalpha-eink.apk` 或标准版内置「电纸书模式」（支持远端连接与本机内嵌服务端直连），直接提供零 WebView 纯黑白无动画原生书架与原生阅读器、运行时反射硬件 EPD 全刷（失败回退 `250ms` 白黑双闪消残影）、`PageUp`/`PageDown`/方向键/音量键翻页及条漫 `85%` 视口按屏步进；也可使用 Koharia 的无动画模式。支持安装 KOReader 的 Kobo / Kindle / PocketBook 墨水屏推荐使用官方 **`mangaalpha.koplugin`** 插件直连书库并开启服务端算力卸载，或搭配漫画 OPDS 插件从 `/api/opds/v1.2` 逐章阅读并同步进度。标准 Komga OPDS v1.2（`/opds/v1.2/catalog`）支持 OPDS-PSE 和 `?convert=jpeg` 按需转码。[KOReader](https://koreader.rocks/) · [`opdsforcomic.koplugin`](https://github.com/hugo1120/opdsforcomic.koplugin/releases)

### 3. 多存储源共存、分层联合库与自动化流水线

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/showcase-admin-dark.jpg">
    <img src="docs/images/showcase-admin.jpg" alt="MangaAlpha 管理后台多源联合书库与 Bangumi 中文刮削中心实景" width="920">
  </picture>
</p>

- **115 网盘直连**：基于 115 Open API 获取目录与短期 `downurl`，通过 `Range` 分块缓存按页流式读取；从 `v1.x` 原地升级可 **100% 保留原有书库 ID、系列记录、阅读进度、归档索引与封面缓存**。
- **本地磁盘与 SMB 挂载目录**：支持 Linux 本地盘 / CIFS 挂载及 Windows 盘符 / UNC 路径；通过 `io.ReaderAt` 原生随机直读（自动跳过 Range 分块磁盘缓存），去除 SMB 多余 `stat` 开销并自动忽略系统垃圾文件，内置 **空挂载点防误删保护**。
- **多账号 WebDAV（CloudDrive2 / OpenList / 群晖 / Nextcloud）**：支持多账号配置、令牌桶请求限速（同时约束 `PROPFIND` 与 `Range` 读取，平稳适配云盘挂载防风控）、根目录空条目保护与自签 TLS 选项。
- **分层叠加联合库（OverlayFS 风格）**：将多个物理库（如本地/SMB → WebDAV → 115）按优先级叠合为单一逻辑库，自动按归一化相对路径对齐、卷级互补叠加与同名上层覆盖，读取失败按层透明容灾回退；阅读进度双向回写底层副本，解散联合库无损保留进度。
- **定时流水线与一键隐藏书库**：支持按本机时区每日/每周定时串行执行「扫库（联合库可勾选指定子库）→ 联合库合并刷新 → 多源元数据增量刮削 → 缺封面未匹配作品自动补首卷封面」；支持一键隐藏任意书库（保留全部数据与缓存，前台与客户端全链路隔离返回 `404`）。

### 4. 多源元数据刮削中心、Bangumi 授权检索与 NSFW 隔离

- **声明式元数据市场与离线 Sidecar 引擎（v3.2 新增）**：
  - 支持订阅标准 `mangaalpha-repo-v1`（`repo.json`）元数据市场或手动接入本地 SQLite 源，通过纯 Go 流式解压（`.zst` / `.gz` / `.zip`）导入 `mangaalpha_meta_v1` 单表或 `gallery_v1` 通用四表离线图库，并在旁构建只读 Sidecar 索引（FTS5 + SHA-1 指纹召回）；同时支持解析归档内嵌的 `ComicInfo.xml` 与 `galleryinfo.txt` 元数据。
  - 内置中文标签翻译词典（`tag_translation_text_v1`，支持纯中文 `zh` / 双语 `bilingual` / 原文 `raw` 展示模式）；每个顶层书库（含联合书库）可自定义 `#1 → #2 → ...` **多源顺延优先级链**。
  - 所有离线源均未命中时自动由已启用的 **社区脱敏映射包（`mangaalpha_mapping_v1`）** 兜底，后台支持预览并导出严格剥离本地路径、私有 IP、凭据与 URL 的 `.ndjson` 映射包（默认严格排除 NSFW）；默认纯离线极速匹配，仅在显式开启时才允许单线程防封熔断低速在线补全。详见 [docs/METADATA_SOURCES.md](docs/METADATA_SOURCES.md)。
- **Bangumi 离线快照（默认中文简介增强镜像）+ 授权实时检索**：
  - 后台一键下载校验离线索引并本地秒级批量匹配，默认接入与官方 100% 同构的 **中文简介增强镜像（[`xJogger/bangumi-archive-zh`](https://github.com/xJogger/bangumi-archive-zh)）**，全站非 NSFW 外文简介已翻译为简体中文；也可随时切回 `bangumi/Archive` 官方原版或自定义兼容源，支持每周/每月定时检查更新并自动增量 diff 同步未锁定字段。
  - 作品详情页支持 `api.bgm.tv/v0` 实时搜索或粘贴 Subject ID / 链接精准绑定，并支持切换至已就绪的扩展离线源检索绑定；当已绑定 Bangumi OAuth / PAT 账号且开启 `show_nsfw` 时，自动携带用户授权检索 `api.bgm.tv` 的 NSFW 条目并拉取对应封面（若 Bangumi NSFW 封面因权限受限不可用且已配置就绪的扩展离线图库，可自动按只读方式从离线图库保底显示封面而不改写 Bangumi 绑定）；深度兼容双序方括号、`x` 合著作者、中英混排、扫图组噪音清洗与 `台版 / 港版 / 番外篇` 子目录父级回溯。
  - 支持独立专用代理（`http` / `https` / `socks5` / `socks5h`），统一加速 Bangumi、元数据市场/封面抓取与 GitHub 更新检测，**不影响 115 与 WebDAV 直连流量**。
- **Bangumi 单向进度追踪**在至少读完一卷或一话后触发，按账号向 Bangumi 同步卷进度（`vol_status`）和话进度（`ep_status`）。
- **NSFW 精准分级与默认隐藏**：严格依据 Bangumi 官方 `nsfw: true` 字段与扩展源分级规则（如 `gallery_v1` 严格按 `Non-H` 分类豁免，辅以未命中目录成人关键词识别与手动锁定）标记，默认隐藏；支持按用户授权与个人开关独立控制。
- **多用户分权体系、跨平台更新与自升级、官方反馈中心与 AI Agent API**。支持 1 个主管理员和多个普通用户（`argon2id` 密码哈希），按账号分配书库及 NSFW 访问权限。阅读数据、客户端设置、API Key 与 Bangumi 追踪均按账号隔离。接口支持 Session Cookie、HTTP Basic Auth、Bearer 和 `X-API-Key`；受保护真实封面在携带经核验的 `?u=<userId>&v=<coverVer>` 且非 NSFW 显示账号时返回 `private, max-age=86400, must-revalidate` 与 `ETag`（未带作用域或开启 NSFW 显示的账号返回 `private, no-cache` + `ETag`），内置阅读器正文页图在携带匹配的 `?u=<userId>` 时返回 `private, max-age=3600` + `ETag`，裸页图、`/raw` 与占位回退保持 `private, no-store`。服务端每 24 小时检测更新，支持校验 `SHA256SUMS` 后自升级，也可导出脱敏诊断日志或通过管理后台「**官方反馈中心**」（[malpha.cc/feedback](https://malpha.cc/feedback)）一键提交 Bug 报告（自动附带脱敏诊断包与纯内存剥离 EXIF 隐私后的截图）；本地与桌面端在移动蜂窝网络下同步保护远程离线包下载。管理员专属 `/api/agent/v1` 支持外部增量入库局部刷新（`POST /api/agent/v1/ingest/notify`）、查询扩展数据源、绑定元数据和调度多源刮削。[Agent API 参考手册](docs/AGENT_API.md)

---

## 尚不支持

- 固实（Solid）RAR、分卷 RAR、7z（非固实加密 ZIP / RAR4 / RAR5 已支持在网页阅读器输入并记住解压密码，同文件夹自动复用并在后台集中查看或清空）
- 设置了非空打开密码的 PDF、受 DRM（如 Adobe ADEPT / Readium LCP / FairPlay）加密的 EPUB，以及 `.mobi` / `.azw3` 格式；重排文字型 `.epub` 在线漫画阅读器不作流式文字重排渲染（已支持书库入库、封面与元数据识别、网页/OPDS 原文件下载及 Kobo 原样同步阅读）
- 对远程网盘或本地磁盘上的原始文件执行上传、删除、移动或重命名（书库始终只读访问你的漫画源文件）
- 公开自助注册（普通用户均由管理员在后台统一创建与授权）
- 上游 `downurl` 或 WebDAV 服务端不支持 HTTP `Range` 时静默整包下载（会明确返回 `501 RANGE_NOT_SUPPORTED`）

---

## 快速开始

**下载并启动 → 设置管理员 → 添加书库并扫描 → 开始阅读**

### 方式一：Windows 下载即用

1. 从 [Releases](https://github.com/xJogger/MangaAlpha/releases/latest) 下载 `_windows_amd64.zip` 压缩包（例如 `mangaalpha_v4.9.0_windows_amd64.zip`）并解压。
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
  xjogger/mangaalpha:v4.9.0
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

官方 Android 客户端按设备形态提供两个独立签名 APK（同证书不同包名，可共存安装）：

- **标准版（`mangaalpha-arm64.apk`）**：面向 Android 8.0+ ARM64 手机与平板。全新安装默认直入远端连接网页书架 + 原生 Mihon 阅读器（无需复杂引导），可在「手机端设置」按需切换至**电纸书模式**（内置与专版同源的零 WebView 原生纯黑白分页书架，远端与本机模式均支持）或**服务器 + 阅读器模式**（本机内嵌纯 Go 服务，管理手机目录 SAF / 115 / WebDAV 并可选局域网共享）；老版本覆盖升级自动保留原有运行模式。
- **独立墨水屏专版（`mangaalpha-eink.apk`）**：面向开放式 Android 墨水屏设备（向下兼容 **Android 6.0+** 及 **32 位 `armeabi-v7a` / 64 位 `arm64-v8a`**）。**零 WebView、零内嵌 Go 服务**，采用纯黑白（`#000000`/`#FFFFFF`）无动画分页原生书架、独立高对比黑白图标与原生阅读器，内置 Let's Encrypt `ISRG Root X1/X2` 证书与自签证书 TOFU 信任钉扎、多厂商 EPD 硬件全刷与免 ADB 墨水屏硬件探测。

双版本均支持应用内检查更新（蜂窝网络确认 + `SHA256SUMS` 校验 + 专版自动匹配对应 APK）与脱敏诊断日志导出。[APK 下载](https://github.com/xJogger/MangaAlpha/releases/latest) · [使用说明](docs/ANDROID.md)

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

> 无人值守首次部署另支持 `FK115_ADMIN_USERNAME`、`FK115_ADMIN_PASSWORD`，可信代理与公网部署清单详见 [docs/REVERSE_PROXY.md](docs/REVERSE_PROXY.md)。

---

## 存储源、刮削与客户端使用提示

### 配置三类存储源
1. **115 网盘**：打开 [OpenList 授权工具](https://api.oplist.org/)，选择 115 网盘 OAuth2 授权登录，勾选「使用 OpenList 提供的参数」获取 Token，将 `Refresh Token` 与 `Access Token`（可选）粘贴到「管理后台 → 存储源 → 115 开放平台令牌」保存并验证，随后在「书库管理」添加目录并扫描（切勿公开分享 Token）。详见 [OpenList 115 授权说明](https://doc.oplist.org/guide/drivers/115_open)。
2. **服务器本地 / SMB 挂载目录**：无需预配账号。Linux 推荐通过 `cifs` 挂载 NAS 共享（如 `/share/manga`），Windows 可用映射盘符（`Z:\Manga`）或 UNC 路径（`\\nas\manga`）。
3. **WebDAV（CloudDrive2 / OpenList / NAS）**：
   - **CloudDrive2** 默认 WebDAV 根地址通常为 `http://<IP>:19798/dav`；
   - **OpenList** 默认 WebDAV 根地址通常为 `http://<IP>:5244/dav`；
   - 挂载云盘时建议将 WebDAV 账号「请求限速」设为 `2 ~ 4` req/s 平稳防风控。

### 元数据刮削与 Bangumi 链接说明
- **推荐流程**：首次在「管理后台 → 元数据刮削」点击「一键下载并构建离线索引库」（默认 Bangumi 中文简介增强镜像），按需在社区元数据市场订阅并同步扩展离线源/词典/映射包，就绪后启动「批量自动刮削」；后续可用「重试未命中」补全未匹配条目。
- **路由器透明代理与显式代理**：外部元数据请求原生兼容标准透明代理 Fake-IP（`198.18.0.0/15`、`fc00::/18`）与双栈 DNS 屏蔽占位；若使用非标 Fake-IP 段或自建内网镜像，可在「元数据刮削 → 网络代理」中配置显式 HTTP / SOCKS5 代理。
- `+` 或 `&` 连接的标题仅在完整标题吻合或各部分同属一部作品正式标题/别名时才参与自动匹配，合集不会误匹配单部作品，仍可手动搜索或填条目 ID 绑定。
- **为什么个别作品点击 `bgm.tv` 链接提示“数据库中没有查询您所指定的条目”？** 这是 Bangumi 官网未登录访问限制，在浏览器登录 `bgm.tv` 账号后重新打开即可正常查看。

### 连接客户端与 AI Agent

1. **官方 Android 客户端（Android 手机、平板及墨水屏首选）**。手机/平板下载 `mangaalpha-arm64.apk`（支持网页书架、本机内嵌服务与一键切换原生纯黑白电纸书书架），开放式墨水屏可直接使用零 WebView 独立专版 `mangaalpha-eink.apk`；填入服务器地址登录后即可畅读并双向同步阅读进度与设置。[Releases](https://github.com/xJogger/MangaAlpha/releases/latest) · [使用说明](docs/ANDROID.md)
2. **Koharia（Android）、Mihon（Android）与 KMReader（iOS / macOS）（第三方 Komga 客户端）**。Koharia（Android）与 KMReader（iOS / macOS）新增 Komga 服务器时填入 `http://<服务器IP>:25600` 与账号密码，或使用个人 API Key；Mihon（Android）安装 Komga 扩展后填入同一地址与账号密码。[Koharia](https://github.com/Mister-album/Koharia) · [Mihon](https://mihon.app/)
3. **Kobo 阅读器（无线书库同步与 `/kobo-send`）**。在网页「账号设置（`/account#kobo`）」添加 Kobo 设备并选择机型或自定义分辨率，将生成的同步链接填入 Kobo 配置文件的 `[OneStoreServices]` `api_endpoint`，即可无线同步勾选了「同步到 Kobo」的收藏夹/阅读列表及 `/kobo-send` 上传的 EPUB；如需屏蔽官方固件联网检测，可参阅官网 [Kobo 离线检测补丁教程](https://malpha.cc/manual/account/kobo-offline-patch)。
4. **KOReader（封闭式墨水屏推荐）**。优先推荐使用官方 **`mangaalpha.koplugin`** 原生插件直连 MangaAlpha 书架与服务端算力卸载；亦可安装漫画 OPDS 插件，在 `OPDS catalog (Comic)` 填入 `http://<服务器IP>:25600/api/opds/v1.2` 与账号密码逐章阅读并同步进度。其他标准 OPDS 客户端可接入 `http://<服务器IP>:25600/opds/v1.2/catalog`，使用 OPDS-PSE 在线页流与 OpenSearch 搜索。[KOReader](https://koreader.rocks/) · [`opdsforcomic.koplugin`](https://github.com/hugo1120/opdsforcomic.koplugin/releases)
5. **AI Agent 治理、外部增量入库与反馈契约**。携带 `Authorization: Bearer <API_KEY>` 请求 `GET /api/agent/v1/manifest` 可发现管理能力，自动化下载/同步脚本可调用 `POST /api/agent/v1/ingest/notify` 按路径触发防抖增量刷新（无需全库重扫）；遇到 Bug 优先推荐使用管理后台「官方反馈中心」或 [malpha.cc/feedback](https://malpha.cc/feedback) 一键提交（严禁让 Agent 读取或提交 `MAFB-` 反馈码），功能建议与备选 Bug 报告继续支持配套模板（[`bug_report.yml`](.github/ISSUE_TEMPLATE/bug_report.yml) / [`feature_request.yml`](.github/ISSUE_TEMPLATE/feature_request.yml)）的脱敏 Markdown 草稿交由用户审阅发布，疑似安全漏洞遵循 [SECURITY.md](SECURITY.md) 私下报告。[Agent API 参考手册](docs/AGENT_API.md)

---

## 从 `v1.x` 升级与备份

**v2 是一次不兼容升级**：首次访问需设置管理员账号密码并在客户端补填认证信息；v1 的外部跨域（CORS）白名单已移除，请改用内置书架与阅读器；NSFW 系列默认隐藏，可在后台随时调整。

1. 停止旧服务并完整备份数据目录（Docker 为 `/data` 卷，备份含凭据请妥善保管）。
2. 以**同一个数据目录**启动 v2，首次启动自动迁移 SQLite 并保留原有 115 书库 ID、阅读进度、索引与封面，无需重扫。
3. 在网页完成管理员初始化并确认书库与进度无误后再配置客户端；若需回退，请退出 v2 后用备份恢复。

Linux systemd 升级示例：

```bash
systemctl --user stop fake-komga-115
cp -a data /path/to/backup/fake-komga-115-before-v2
# 替换二进制，保留原来的 --data-dir
systemctl --user start fake-komga-115
```

---

## 项目文档

- 官方 Android 客户端的双模式接入、原生阅读器、SAF 目录授权、局域网服务及签名构建。[docs/ANDROID.md](docs/ANDROID.md)
- [docs/AGENT_API.md](docs/AGENT_API.md)：AI Agent 专用书库管理接口（`/api/agent/v1`）参考手册
- [docs/METADATA_SOURCES.md](docs/METADATA_SOURCES.md)：开放元数据市场（`repo.json`）、离线索引规范、标签翻译词典、脱敏映射包与 SSRF 防护规范
- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)：系统架构、鉴权、多源流式读取、多源元数据中心与内置阅读器原理
- [docs/INVARIANTS.md](docs/INVARIANTS.md)：六大故障域架构不变量、隐藏假设台账与守卫单测索引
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
- **[OpenList](https://github.com/OpenListTeam/OpenList) 与 [`OpenListTeam/115-sdk-go`](https://github.com/OpenListTeam/115-sdk-go)**：提供了稳定易用的 115 开放平台 Go SDK、OAuth 授权工具以及优秀的 WebDAV 多存储聚合实践。
- **[CloudDrive2](https://www.clouddrive2.com/)**：提供了高性能的云盘挂载与标准 WebDAV 服务支持，让多种网盘通过 WebDAV 流式接入漫画书库更加便捷。
- Android 原生阅读器的 Compose 界面、分页和条漫渲染基于 Mihon `v0.21.3`、ImageDecoder 与 Subsampling Scale Image View 适配，三者均使用 Apache License 2.0。[Mihon](https://github.com/mihonapp/mihon) · [ImageDecoder](https://github.com/mihonapp/image-decoder) · [Subsampling Scale Image View](https://github.com/tachiyomiorg/subsampling-scale-image-view) · [许可与声明](docs/licenses/android-reader/)
- 感谢 Koharia 维护 Komga 客户端及相关兼容能力。[Koharia](https://github.com/Mister-album/Koharia)
- **[KOReader](https://koreader.rocks/) 与 [`opdsforcomic.koplugin`](https://github.com/hugo1120/opdsforcomic.koplugin)**（[@hugo1120](https://github.com/hugo1120)）：为墨水屏设备带来了体验极佳的 OPDS 逐页流式漫画阅读、预取低内存解码与章节导航能力。
- **Go 核心开源库**：感谢 [`modernc.org/sqlite`](https://gitlab.com/cznic/sqlite)（纯 Go 无 CGO SQLite 引擎）、[`klauspost/compress`](https://github.com/klauspost/compress)（纯 Go Zstandard 流式解压）、[`nwaples/rardecode`](https://github.com/nwaples/rardecode)（纯 Go RAR4/RAR5 解码器）、[`go-chi/chi`](https://github.com/go-chi/chi) 与 Go 标准库及 `golang.org/x` 团队。
- **PDF 阅读**由 [go-pdfium](https://github.com/klippa-app/go-pdfium)、[wazero](https://github.com/tetratelabs/wazero) 和 [PDFium](https://pdfium.googlesource.com/pdfium/) 提供支持。发行版包含[许可与声明](docs/licenses/pdf/)。
- **[霞鹜文楷 (LXGW WenKai)](https://github.com/lxgw/LxgwWenKai)**（SIL OFL 1.1）：大版本代号展示所用中文字形子集取材自霞鹜文楷开源字体。
- **[OpenCC](https://github.com/BYVoid/OpenCC)**（Apache-2.0）：繁简与日文异体字搜索折叠字表（`internal/cjk/table_data.go`）基于 OpenCC 开放词典生成。
- **原位异形气泡贴纸模型学术数据集致谢**：内置轻量级气泡分割模型 `BubbleMicroUNet v4`（`574.3 KiB` 独立训练 W8A32 三头权重，绝不二次分发任何数据集图像）训练期间参考并致谢东京大学 Aizawa-Yamasaki-Matsui Lab 的 **`Manga109-s`** 数据集以及 **`MS92 / MangaSegmentation`**（`"Copyrighted by Minshan Xie"`，Minshan Xie et al., CVPR 2025）。[完整引用与声明](docs/licenses/BUBBLE_MODEL_DATASETS.md)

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
- 气泡分割权重 `BubbleMicroUNet v2`（`web/reader/public/models/bubble_micro_unet_v2.mabm`）仅发布独立训练的参数权重，不二次分发任何学术数据集原图，详见[学术数据集致谢与声明](docs/licenses/BUBBLE_MODEL_DATASETS.md)。
