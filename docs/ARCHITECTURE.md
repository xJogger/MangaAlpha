# Architecture

## 1. 总体数据与请求流（v4）

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="images/system-layers-dark.svg">
    <img src="images/system-layers-light.svg" alt="MangaAlpha 四层系统架构与数据流图" width="920">
  </picture>
</p>

核心铁律（所有后续开发必须严格遵守，跨层契约与隐藏假设详见 [docs/INVARIANTS.md](INVARIANTS.md)）：**扫库只读目录与文件名，初始元数据与封面只从离线数据库与已缓存数据获取；严禁在启动、扫库、离线元数据刮削、书架/详情浏览、Kobo 同步清单（`library/sync`）或 `HEAD /download` 探测过程中隐式打开或读取任何漫画归档内部字节（包括本地与 SMB 挂载书库）**。一切必须读取归档内部字节才能获得的信息（页表索引、`ComicInfo.xml`、归档第 1 页封面、KePub 转换等），只在用户真正打开/阅读/下载该文件时顺带按需读取并缓存，或由管理员显式触发批量任务 / 用户主动触发 Kobo 预转换 / 主动开启可选定时选项时才执行，以保障超大型网络书库的入库与浏览速度。

## 2. 鉴权、多用户分权与会话安全

1. **初始化与强制设密**：服务端通过 `auth_admin` / `users` 表判定是否已完成主管理员初始化（`HasAdmin`）。未初始化时仅 `GET /health`、`/setup`、公开静态资源与 `POST /api/v1/claim` 可访问；初始化完成（或通过 `FK115_ADMIN_USERNAME` + `FK115_ADMIN_PASSWORD` 首次启动自动预设）后永久关闭。
2. **1 主管理员 + N 普通用户（`UserScope`）**：
   - 普通用户仅由管理员在 `/admin` 创建与授权（禁止自助注册与自行改名）；后台管理接口、元数据写操作、任务/诊断、明文加密密码本、Kobo 转换队列（`/admin/api/kobo/queue`）、系统参数配置（含 `low_bandwidth_policy` 与 `kobo_*`）及 `/api/agent/v1/*` 均由 `requireAdmin` 拦截返回 `403`。
   - `/admin/api/me/devices`、`/admin/api/me/kobo/*`（设备配置、同步链接轮换、`kobopatch` 向导与列表预转换）及 `/admin/api/kobo-send/*` 为按当前已登录用户 `UserScope` 隔离的个人端点。
   - 所有目录、搜索、详情、封面、进度、墓碑、历史、收藏夹、阅读列表、客户端设置、SSE 与 Bangumi 追踪查询均通过 `database.UserScope`（`user_id`、书库白名单 fail-closed、`allow_nsfw` / `show_nsfw`）严格隔离。
   - SPA 与内置阅读器状态变更请求附带 `X-FK115-User-Id` 校验防切号错写；受权限保护的裸页图、`/raw` 与占位封面回退（含 `u` 不匹配请求）强制携带 `Cache-Control: private, no-store`，系列、单卷、收藏夹与阅读列表真实封面在携带经服务端核验的 `?u=<userId>&v=<coverVer>` 且当前账号未开启 NSFW 显示时统一返回 `private, max-age=86400, must-revalidate` + `ETag`（未带作用域或开启 NSFW 显示的账号返回 `private, no-cache` + `ETag`），登录/登出附带 `Clear-Site-Data: "cache"`；未登录态与公开接口不暴露版本号或代号。
3. **认证凭证、Kobo 令牌与防护**：
   - **Session Cookie**：`fk115_session` 与兼容 Cookie `KOMGA-SESSION`（`HttpOnly`, `SameSite=Lax`，HTTPS 下经可信代理 `FK115_TRUSTED_PROXIES` 自动启用 `Secure`），支持滑动续期；数据库仅存 `SHA-256(token)`。
   - **API Key**：支持 `Authorization: Bearer <key>` 与 `X-API-Key: <key>`，按用户独立管理与吊销；数据库仅存 `SHA-256(key)`。
   - **HTTP Basic Auth**：兼容 Mihon、Koharia 与 KOReader OPDS；内存维护短时凭据摘要缓存避免高并发图片流重复触发 `argon2id`；登录与 Basic Auth 均具备双层 Per-IP / Per-Account 限流与退避，状态变更校验同源 CSRF。
   - **Kobo 同步令牌（`/kobo/{token}/...`）**：每个 Kobo 设备拥有独立随机令牌（`kobo_devices.token_hash` 仅存 `SHA-256` 摘要，停用账号即时拒绝访问）；路由所有响应固定 `Cache-Control: private, no-store` 与 `Referrer-Policy: no-referrer`，请求日志与数据库错误日志自动将路径脱敏为 `/kobo/{token}`。

## 3. 多存储源、联合库、加密归档与隐藏隔离

- `libraries` 表通过 `provider_type`（`115` | `local` | `webdav` | `union`）、`webdav_account_id`、`root_path`、`enabled` 区分来源与可见性：
  - **115 网盘（`115`）**：完全保留 v1 的 `id.Library` / `id.Series` / `id.Book` 公式，支持分页增量遍历与空根目录防清空保护，旧库原地升级 100% 保留进度与缓存。
  - **本地与 SMB 挂载目录（`local`）**：`root_cid` 为 `"local:" + cleanRootPath`；优先复用 `DirEntry.Info()` 减少 SMB 元数据放大；根目录返回 `0` 项且已有书籍时拒绝提交扫描；归档读取直接使用 `*os.File`（`io.ReaderAt`）跳过 Range 分块磁盘缓存。
  - **WebDAV（`webdav`）**：支持多账号配置（CloudDrive2 / OpenList / NAS），令牌桶限速同时约束 `PROPFIND` 与 `FetchRange`，支持瞬断重试、重定向 Range 保留与空根目录保护。
  - **分层叠加联合库（`union`，OverlayFS 风格）**：按优先级将多个物理子库物化叠合为单一逻辑库（`union_layers` / `union_series_sources` / `union_book_sources`），按归一化相对路径对齐、卷级互补叠加、同名上层覆盖，读取失败透明回退下层副本；物理子库对前台隐藏，子库手动扫完自动静默刷新所属联合库；阅读进度双向回写底层单册，解散无损保留；任意物理源为 NSFW 时保守继承 `is_nsfw = 1`。
  - **普通与加密归档按页流式读取（`internal/archive`）**：纯 Go 支持普通及非固实加密 ZIP（ZipCrypto / WinZip AES-128/192/256）与 RAR4/RAR5（`-p` / `-hp`），保持 HTTP Range 按页流式解密；ZIP 建索引阶段延迟解析局部文件头 `DataOffset`（索引仅记录 `ArchiveIndex` 并在读页时按需定位偏移与缓存近期目录），并发 `ListPages` 经 `singleflight` 合并去重（按版本、逻辑书库与显式密码上下文隔离）；Range 分块落盘具备 `1.5s` 写盘宽限（`rangeWriteGrace`），写盘超时时仍允许当前活跃请求使用已拉取分块；网页阅读器解锁后按同文件夹自动复用密码，明文密码本仅主管理员可在后台查看或清空。
  - **PDF 按需索引与逐页读取**：扫描仅识别扩展名。显式阅读或管理任务从文件尾部定位交叉引用，以版本化条目复用 `zip_indexes`。联合库按物理副本缓存索引和渲染页。标准 OPDS 单册详情使用已知页数，冷缓存通过独立阅读入口建索引。KOReader 章节元数据与 Komga 页列表按需建索引。
  - **PDF 图像直抽与 WebAssembly 渲染**：单图页优先直抽原始 JPEG 或解码为 PNG，空白页按原页比例生成。复杂页和空用户密码加密 PDF 使用懒初始化的 PDFium 实例池，使用 `io.ReaderAt` 回调读取，长边上限 2200 像素（并支持 `RenderPDFPages` 批量复用跨页渲染服务于 Kobo 显式转换）。渲染结果落盘在 `cache/pdf-pages`，与归档页共享缓存统计、容量和清理操作。非空打开密码返回 `PDF_PASSWORD_NOT_SUPPORTED`。
  - **EPUB / KEPUB 按需低 Range 合并解析与重排文字版分流（`internal/archive/epub.go`）**：扫库仅识别 `.epub` / `.kepub.epub` 后缀（最长后缀剥离）；首次显式阅读或维护任务从 ZIP 尾部定位中央目录，按物理偏移合并相邻小区间批量读取 `container.xml`、`encryption.xml`、`.opf` 与 `<spine>` 包装文档（放行 IDPF/Adobe 字体混淆，拦截内容 DRM 返回 `EPUB_DRM_UNSUPPORTED`），正文大图延迟至实际读页时按需解压。结合 OPF 固定版式声明与 spine 图文比例区分漫画型（`comic`）与重排文字型（`reflow`），以独立 schema 版本持久化至 `zip_indexes` 并同步 `books` 窄状态列（支持管理员 `force_images` 覆盖、OPF 独立封面缩略图缓存、OPF 书目补空与单卷 `rtl`/`ltr` 方向提示）。Komga 接口对冷态及漫画型 EPUB 投影 `DIVINA`、探明 `reflow`/`drm` 后切换为 `EPUB`，并提供受鉴权支持 `Range` 的 `/api/v1/books/{id}/file` 原文件下载与 Kobo 原样流式同步。
  - **隐藏书库（`enabled = 0`）**：保留全部数据与缓存，在前台、Komga API、OPDS、阅读器直链（统一返回 `404`）及扫库/刮削任务中彻底隔离，隐藏瞬间自动取消进行中任务。
- **SQLite 并发写入与新增表结构**：主库启用 WAL 模式并在 DSN 中配置 `_txlock=immediate`，写事务统一经 `WithTx` / `beginTx`（`internal/database/tx.go`）在固定 `*sql.Conn` 上管理并确保 `Commit` 失败时显式同连接 `ROLLBACK`；读页/流式热路径统一包裹 `WithOptionalCacheWrites`，`cache.GetFresh` 访问时间更新采用内存节流批量异步落盘（`App.Close()` 时排空）且 `RecordBookDownload` 遇写锁可降级合并；`zip_indexes` 统计与列表查询强制走 `idx_zip_indexes_summary` 覆盖索引避开 `index_json` 溢出页；联合库配置更新先短事务提交再走 `tx == nil` 分块增量刷新（纯改名跳过刷新）。新增表包含 `user_devices`（按账号电纸书设备注册表，并与 `auth_sessions.device_id` 自动关联）、`auth_client_connections`（按账号与 5 分钟节流记录 API Key 所用密钥及 HTTP Basic Auth / OPDS 客户端连接设备，支持改名、单条移除与吊销密钥级联清理）、`kobo_devices`、`kobo_device_entitlements`、`kobo_uploads`、`kobo_comic_page_maps`，并在 `users` 扩展 `low_bandwidth_mode`、`collections` 与 `readlists` 扩展 `kobo_sync`。

## 4. 多源元数据刮削中心（`internal/bangumi` + `internal/extmeta`）与 NSFW 隔离

1. **多规则漫画目录名清洗器（`parser.go` + `internal/cjk`）**：
   - 基于 OpenCC 4,543 组繁简/台湾异体字/日文新字体折叠字表做统一归一化；
   - 支持双序多方括号提取、`x` 合著切分、括号内外双标题、中英边界切分、扫图组/压制/平台尾部噪点清洗与 `台版 / 特别篇 / 单行本` 子目录父级回溯。
   - `+` / `&` 合集标题仅在完整标题吻合或各部分同属一部作品正式标题/别名时才自动匹配，防串书。
2. **内置 Bangumi 离线 SQLite 索引与实时授权客户端（`internal/bangumi`）**：
   - 默认指向与官方 100% 同构的中文简介增强镜像（`zh_cn`：`xJogger/bangumi-archive-zh`），可随时切换 `official`（`bangumi/Archive`）或 `custom` 源；支持每周/每月定时检查更新并自动增量 diff 同步未锁定字段。
   - 离线包回刷按已有 Bangumi Subject ID 更新系列，包括手动和 Agent 绑定。固定绑定的单行本仅刷新简介、发行日期和 ISBN，遵守字段锁、非空保护和多源优先级，并保留绑定与封面。
   - 启动时若 `terms_schema_version` 落后自动在事务内重建 `bgm_terms` 词表；支持匹配评分明细与 Top-3 近失候选展示。
   - `api.bgm.tv/v0` 客户端支持按关键词或 Subject ID 实时搜索绑定；当当前用户（或回退借用主管理员）已绑定 Bangumi OAuth / PAT 且满足 `EffectiveShowNSFW()` 时，携带授权检索 NSFW 条目并拉取封面（落实 5 道防泄露防线）；每用户独立 Bangumi 单向进度追踪器支持 OAuth 2.0 自动续期。
   - 单向追踪器在至少一卷或一话的阅读进度标记为 `completed = true` 后计算可同步进度。按识别出的卷或话分别更新 Bangumi 收藏的 `vol_status` 和 `ep_status`。
   - 独立网络代理配置统一作用于 Bangumi、元数据市场/离线源/封面抓取与 GitHub 更新检测，不影响 115 / WebDAV 直连流量。
3. **多源扩展元数据引擎（`internal/extmeta`）与存储模型**：
   - **声明式元数据市场与只读 Sidecar**：支持订阅 `mangaalpha-repo-v1`（`repo.json`）或接入本地/远程 SQLite（纯 Go 流式解压 `.zst`/`.gz`/`.zip`），以只读模式打开 `mangaalpha_meta_v1` 单表或 `gallery_v1` 四表上游库并在旁构建 FTS5 + 封面 SHA-1 Sidecar 索引；支持标签翻译词典（`tag_translation_text_v1`，`zh` / `bilingual` / `raw`）、已缓存的归档内嵌元数据线索（`ComicInfo.xml`，严禁刮削阶段隐式拆包读取归档）与社区脱敏映射包（`mangaalpha_mapping_v1`，兼容空包零报错同步）。
   - **三张配置表与统一任务历史**：`metadata_repos`、`metadata_sources`、`library_metadata_sources`（按顶层书库配置 `#1 → #2 → ...` 顺延链，跳过联合子库）；所有离线源未命中时由已启用映射包兜底，默认纯离线极速匹配，显式开启后才允许单线程限速防封熔断在线补全；批量刮削与任务记录统一持久化在 `bangumi_scrape_runs`（扩展多源运行以 `ext_` 前缀标识），无已就绪离线源时预检拦截。
   - **`series_metadata` 扩展字段与 `match_origin` 保护**：记录 `ext_source_id`、`ext_entry_id`、`ext_cover_url`、`ext_cover_path` 与 `match_origin`（`auto` / `mapping` / `manual` / `agent`），所有自动批量刮削与增量同步（含 `force`）均严格保护 `manual`、`agent`、升级存量绑定及 `*Lock` 锁定字段。
   - **系列层分卷元数据聚合**。从已落库的 `book_metadata` 计算 `series_books_metadata` 和 `series_book_tags`，供 Komga `booksMetadata`、书架详情及标签检索使用。聚合去重作者和标签，取最早有效发行日和按卷序首个非空简介。迁移和后续更新均在 SQLite 中完成，无需读取漫画归档。
   - **防 SSRF 网络客户端与脱敏诊断（v3.2.1）**：统一拦截字面量私网/回环/链路本地/CGNAT/Fake-IP URL 及内网主机名；直连模式下对合法公网域名的本地 DNS 解析跳过 `0.0.0.0`/`::` 占位，放行标准透明代理 Fake-IP（`198.18.0.0/15`、`fc00::/18`，双栈优先拨号非 Fake-IPv6），并拒绝混合真实私网 DNS 防 Rebinding；外部封面具备限速、并发上限 2、魔数校验、URL 版本化缓存、指数退避熔断与失败自动回退已缓存首卷缩略图或占位图（绝不在封面请求中隐式拆包）；仓库订阅、源同步与封面异常均记录脱敏 `diagnostics` 事件并返回清晰中文分类提示。详见 [docs/METADATA_SOURCES.md](METADATA_SOURCES.md)。
4. **NSFW 分级规则与按账号控制**：
   - Bangumi 命中条目严格依据官方 `nsfw == true` 标记；`gallery_v1` 仅当 `category`（忽略大小写）严格等于 `"Non-H"` 时判为非 NSFW；未匹配条目通过 `InferPathNSFW` 辅助识别显式成人目录词；支持 `nsfwLock` 手动锁定。

## 5. 内置书架、简体中文阅读器、OPDS、客户端生态与 Agent 接口

- **内置书架、退役 `/eink` 静态指引页、发送到 Kobo 与管理后台 SPA（`internal/httpserver/static/ui/src/`）**：
  - 网页 SPA 按职责拆分为多个模块化文件（`internal/httpserver/static/ui/src/00-core.js` ~ `90-cover-loader-and-init.js`，单文件 `<= 3500` 行，由 `scripts/ui-bundle.cjs --check` 与 Go 门禁校验并在服务端启动期按序拼接、生成内容哈希与 Level 9 内存 `gzip` 预压缩）；全局管理（`/admin`，7 个全局 Tab）与个人设置（`/account`，个人密码、API Key、NSFW 视图、设备与客户端连接、Kobo 设备管理、省流个人开关、书架/首页显示数量偏好、Bangumi 追踪器与油猴脚本）分离；封面 URL 统一经 `coverThumbURL` 构造（`?u=<uid>&v=<ver>&defer=1`，禁止 `_r=` 污染缓存键）并配合协议自适应 4（HTTP/1.1）/ 8（HTTP/2+）并发有界 `fetch` 预热重试与路由切换 `AbortController` 取消；所有后台轮询统一走 `schedulePoll`/`stopPolling` 并校验 `routeSeq` 与 `pollInFlight`，`/libraries` 分类维表延迟至展开高级筛选面板再加载；暴露 `window.__mangaalphaOnReaderReturn` 协调 Android 壳层避免返回首页双跑刷新；内容哈希静态资产（`/ui/app.js?v=<hash>`、`/ui/app.css?v=<hash>`、`/ui/mangaalpha-icon*.png?v=<hash>`、`/ui/codename-subset.woff2?v=<hash>` 与 `/reader/assets/*`）统一响应 `ETag`/`HEAD` 与 `Cache-Control: public, max-age=31536000, immutable`。
  - **电纸书客户端与退役 `/eink` 静态指引页（`internal/httpserver/eink.go` + `eink_offload.go`）**：服务端旧版网页 `/eink` 交互壳已正式退役，`/eink` 与 `/eink/*` 仅返回纯黑白零 `<script>` 内联静态客户端指引页（`/eink/assets/*` 与 `/ui/eink-login.*` 统一返回 `404`，`/` 与 `/login` 零 `/eink` 跳转），并完整保留 `/api/v1/eink/probe` 与 `eink_offload_v1`（`pipeline_rev=2` 倍率自适应抗摩尔纹与 16 阶抖动）服务端接口；电纸书书架与阅读全面由官方 Android 双风味同源原生纯黑白电纸书书架（标准版含本机内嵌服务端直连与独立零 WebView 专版 `mangaalpha-eink.apk`）及官方 KOReader 插件（`mangaalpha.koplugin`）承接。
  - **发送到 Kobo（`/kobo-send`）**：从账号设置（`/account`）页头或 Kobo 书库同步卡片（`/account#kobo`）打开独立上传页，支持按账号配额上传 `.epub` / `.kepub.epub`（默认单本上限 `200 MiB`、单用户配额 `5 GiB`），自动提取元数据与封面并转为 KePub 推送至个人全部或指定 Kobo 设备。
- **单篇（One-shot）详情**。单册单篇（One-shot）在原有 `/series/{id}` 上展示系列与单卷详情，继续使用同一单册的进度和权限。管理员在同一表单编辑两层元数据，后端在同一事务提交。详情只使用数据库和已缓存数据。
- **内置简体中文阅读器（`/reader/*`，`web/reader/` + `scripts/build-reader.sh`）**：基于上游 `Suwayomi/Suwayomi-WebUI`（`MPL-2.0`，锁定 `r3592`）构建，默认简体中文与纯黑画布，支持并行预加载入口数据、浏览器端自动裁切白边/黑边（手机 `< 900px` 默认开启、桌面默认关闭）、加密包弹窗解锁、以及通过 `GET /api/v1/books/{bookID}/load-status` 实时展示网络串流加载进度。
- **三态省流模式与冷封面预算控制（`internal/httpserver/low_bandwidth.go` + `internal/thumbnail`）**：
  - 支持管理员三态策略（`low_bandwidth_policy`: `off` | `default_on` | `force_on`）与用户个人开关（`users.low_bandwidth_mode`）；命中省流时由受限并发工作池（`2~4` 核、最大解码像素 `40,000,000`）重采样页图至最大宽度 `1280px`、JPEG 质量 `75%`（仅在输出更小时生效），缓存 `5 分钟` 并附带 `X-FK115-Low-Bandwidth: 1`；保留 `/api/v1/books/{bookID}/pages/{pageNumber}/raw` 输出无损原图；单页慢加载（`> 3.5s` 且 `>= 1.5 MiB`）提示本卷临时开启省流。
  - 网页 / Komga / OPDS 缩略图接口统一经单目录 Bangumi 封面缓存（`thumbnails/bangumi/bgm_<id>.jpg`，兼容旧路径只读回退，公开封面命中不回写数据库以避免触发 `shelf_revision`）与 `bgmSlotPool`（并发槽与队列满载时对 `defer=1` 快返 `503`、`Retry-After` 与 `X-FK115-Cover-Status: warming`），受 `4s` 前台 / `20s` 后台预算约束；客户端取消请求不写 `200` 占位图也不刷 `ERROR` 级日志；非 `defer=1` 客户端继续返回占位图。Kobo 原生封面同步取图不受上述 `4s` / `20s` 预算约束。
- **Kobo 无线书库同步与纯 Go KePub 按需转换引擎（`internal/kobo` + `internal/httpserver/kobo*.go`）**：
  - **设备与范围**：支持按账号管理多台 Kobo 设备（内置 19 款 KCC 黑白/彩墨预设机型、自定义分辨率、自动识别 `x-kobo-devicemodel` 一键采用、仅同步未读选项）与收藏夹/阅读列表 `koboSync` 开关；通过 `100` 条游标分页（`x-kobo-synctoken` / `x-kobo-sync: continue`）及无游标重放实现稳定全量/增量同步。`GET /kobo/{token}/v1/library/sync` 与冷态 `HEAD /kobo/{token}/v1/books/{id}/download` 严格保持零隐式拆包，不自动触发后台 KePub 转换；仅在设备发起真实 `GET /download` 或用户手动点击「预先转换」时才按需执行转换。
  - **纯 Go 转换与进度映射**：漫画归档（ZIP/RAR）与 PDF 批量渲染（`RenderPDFPages`）按设备参数裁边、切分/旋转/保留宽幅双页、调节 Gamma 与彩墨消彩虹纹后输出定版 KePub；上传文字 EPUB 通过 HTML 解析注入 `koboSpan` 并规范包结构；拆页映射持久化至 `kobo_comic_page_maps`，支持跨页双向换算阅读百分比、章节位置及 `book_read_progress_tombstones` 未读重置同步。
  - **队列与缓存**：后台 `1 QPS`（可配 `kobo_convert_qps`）转换队列在设备发起实际下载时支持即时提权抢占；成品缓存于 `<DataDir>/kobo-cache/` 并受 `10 GiB`（可配 `kobo_cache_max_gib`）LRU 上限管控，用户上传文件隔离于 `<DataDir>/kobo-uploads/`；`kobopatch` 向导与 `kobo_offline_compat_enabled`（默认 `false`）提供可选的实验性离线兼容桩。
- **大书库 SQLite 查询索引护栏与 Koharia / Mihon 深度兼容**：
  - 独立无内容 FTS5 倒排索引配合 OpenCC 4,543 组字表，实现大库繁简/日文异体字毫秒级检索且非阻塞后台分批构建；
  - **书库浏览缓存架构与后台预热（`internal/database/shelf_cache.go` + `catalog.go`）**：
    - `series` 表通过触发器维护 `books_count` / `sort_modified_at` / `sort_created_at`，`shelf_revision` 通过收窄后的元数据触发器（仅监听 `shelfSeriesMetadataColumns` / `shelfBookMetadataColumns`，排除缓存路径与纯详情列，启动时按 `sqlite_master` 全句比对自动修复漂移触发器，并在 `bulk_mode=0` 时更新）跟踪 `catalog` 与 `progress` 修订号；单用户 `show_nsfw` 与隐藏书库隔离统一走 `VisibilityCacheKey`，配合 `singleflight` 合并并发冷加载与分块 `IN` 批查消除大库慢查询；
    - **`groupedShelfCache` 合并代表 ID LRU 缓存**：进程内设置字节上限 `32 MiB`（`groupedShelfMaxBytes`）、最多 `32` 条目（`groupedShelfMaxItems`）的 LRU 缓存（单条超限则跳过不入缓存），按 `VisibilityCacheKey` + `libraryID` + 规范化排序键（`groupedShelfSort`）缓存已合并代表 `seriesID` 切片，由 `shelf_revision.catalog` 校验失效（并在 `SeriesByIDs` 回表前后二次校验修订一致），覆盖 `lastModifiedDate`、`createdDate`、`bgmRank`、`bgmScore`、`metadata.titleSort` 5 种常用排序的升/降序以及全部分页尺寸与页码；
    - **单库总数缓存与带筛选合并单次扫描 CTE**：无额外筛选条件的单书库未合并列表通过 `cachedLibrarySeriesCount` 按 `VisibilityCacheKey` + `libraryID` + `nsfwMode` 缓存总数（受 `shelf_revision.catalog` 校验并在 SQL 内复核顶层可见性）；带筛选条件或无法走代表 ID 缓存的合并查询在 `querySeriesPage` 中使用 `WITH grouped AS MATERIALIZED` 配合 `_page AS MATERIALIZED` 与 `_total` 完成单次扫描与精确总数统计（含空页与越界页）；
    - **后台防抖预热（`WarmShelf`）**：以 1 秒周期检查 `shelf_revision`，跳过批量写入期（`!rev.bulk`）并在修订稳定 1 秒后预热；启动及每次 `catalog` 变更后预热在读 `BooksPage`、全库常用排序（含合并与未合并）、前 16 个已启用顶层书库（含合并与未合并，同步填充 `groupedShelfCache` 与 `cachedLibrarySeriesCount`），以及全库计数与筛选维表。
  - **无 `sqlite_stat1` 索引护栏（`detail_query_plan_test.go`）**：强制单系列 `BooksPage` 与 `SeriesDetailSummary` 走 `idx_books_series_eff_number` 并使用 `+b.library_id` / `NOT EXISTS (... +is_nsfw=1)` 避开低选择性扫描；强制 `bookshelfVersions` 走 `idx_series_metadata_bgm_id` + `CROSS JOIN series` + `+gm.is_nsfw=0` 并以 `json_each` 驱动 `lastRead`；强制 `BooksWithExternalCover` 按 `book_cover_candidates` 主键 `book_id` 定位；
  - 递归下降检索解析器（`internal/database/search.go`）支持 `(<q>) OR tag:(<q>)`、`AND`/`OR`/`NOT` 与 `sort=relevance`；
  - `book_read_progress_tombstones`（90 天墓碑）+ HTTP `gzip` + Komga SSE（`/api/v1/sse/v1/events`）确保数十万册大库增量同步流畅。
- **双入口 OPDS v1.2 + OPDS-PSE（`internal/httpserver/opds.go`）**：提供面向 `opdsforcomic.koplugin` 的 `/api/opds/v1.2`（0-based `pse:lastRead`、零提前建索引、前后章节导航）与标准 Komga `/opds/v1.2/catalog`（1-based `pse:lastRead`、OpenSearch、`?convert=jpeg` 按需转码）。
- **定时自动化流水线（`internal/pipeline`）**：按服务器本机时区每日/每周串行执行「扫库（联合库可勾选子库）→ 联合刷新 → 多源元数据增量刮削 → 缺封面未匹配作品自动补首卷封面（自动跳过已绑定外部封面作品）」。
- **Agent 专用接口（`/api/agent/v1/*`）**。`agent.go` 提供设备授权、能力清单、概览、书库 CRUD、系列分页与最多 200 条操作的批处理。`agent_extmeta.go` 提供脱敏的扩展源及优先级链查询、候选搜索、绑定与清除，以及多源刮削任务启动和查询。`manifest` 与只读 `guide`/`playbooks` JSON 端点统一返回 `feedback` 脱敏 GitHub Issue 引导契约；任务取消沿用通用任务接口。[Agent API 参考手册](AGENT_API.md)
- **Bangumi 排名与同名合并**。`/admin/api/bookshelf/*` 按正数 `bgm_subject_id` 为网页书架分组合并，官方 Android 客户端内的书架沿用同一视图。真实 ID 与进度按原系列保存，Komga v1/v2 与 OPDS 客户端按原系列展示。

## 6. 脱敏诊断、跨平台更新、纯 Go 构建与官方 Android 客户端

- **全平台脱敏诊断（`internal/diagnostics`）**：白名单结构化事件本地轮转存储于 `<DataDir>/diagnostics/`（自动脱敏 URL、凭据、Token、Cookie、API Key、原始 IP 与私人路径；`ClassifyError` 分类前先剥离 URL 防文件名误判），覆盖扫描、归档、WebDAV、Bangumi、扩展元数据（`extmeta_repo` / `extmeta_sync` / `extmeta_cover`）、更新检测与启动失败。
- **跨平台版本更新检测与蜂窝计量保护（`internal/updater` + `internal/netguard`）**：`internal/updater` 每 24 小时检查 GitHub Releases 并复用服务端网络代理配置；桌面端（Windows 与 Linux/macOS）自更新重启自动锁定透传已解析的 `--data-dir`，Unix `symlink_current` 布局在 `releases/` 同挂载点暂存下载包防跨盘 `EXDEV` 并在根目录原子替换 `current` 软链。Android 远端模式由原生层检查并在蜂窝网络跳过自动检查、下载确认；本机模式经 `mobile.SetNetworkMetered` 将计量网络状态桥接至 `internal/netguard`，使 Bangumi 与扩展源远程离线包同步在蜂窝网络下要求手动二次确认（`409 CELLULAR_CONFIRM_REQUIRED`）并跳过定时更新。两种模式均校验 `SHA256SUMS` 后交由 `PackageInstaller` 安装。
- **纯 Go 服务端与可迁移数据目录**。桌面和服务端构建使用 `CGO_ENABLED=0`，包括 `modernc.org/sqlite`、`klauspost/compress/zstd` 和 `nwaples/rardecode`，Windows 支持系统托盘（`-H=windowsgui`）。未显式传 `--data-dir` / `FK115_DATA_DIR` 时，Windows 优先使用可写的 `<exeDir>\data`（已有 C 盘旧库时自动无损沿用，无写权限或临时构建路径时回退 `%LOCALAPPDATA%\fake-komga-115\data`），Linux/macOS 保持 `./data`，Docker 固定 `/data`。全仓 SQLite `file:` URI 统一转义 `#`/`%`/`?`，网页离线元数据上传暂存统一落在 `<DataDir>/extmeta/tmp`，缓存淘汰（`cache_entries`）、Kobo 上传（`kobo_uploads`）与扩展源 Sidecar 预览均按当前 `DataDir` 相对解析，支持整目录跨盘或跨容器无损搬家。
- **官方 Android 客户端（双风味 · 远端连接 / 本机内嵌服务架构）**。标准版（`standard`）与独立墨水屏专版（`eink`）同源共用零 WebView 原生纯黑白电纸书书架（`EinkBookshelfActivity`，标准版同时支持远端与本机内嵌服务端 `127.0.0.1` 直连并可一键切回标准彩色 WebView 模式，独立专版保持零 WebView / 零 Go / 零 `.mabm`）；标准版壳层前置检测缺失或异常的 Android System WebView 并提供原生兜底（可一键切换内置原生电纸书书架、重试或打开设置），注入桥接 `reader-return.js` 采用严格 ES5 并在新版 SPA 注册 `window.__mangaalphaOnReaderReturn` 时自动让位。`OriginWebRequests` 对本机与非版本化资源在内存中完成条件请求并将服务端 `304` 透明还原为 `200`（严禁向 `WebResourceResponse` 传入 `300..399` 状态码）。远端连接无需本机 Go 服务或前台通知；本机模式通过 `gomobile bind` 内嵌 `internal/app.App`，支持 SAF 随机读取和可选 `0.0.0.0:<端口>` 局域网监听。客户端内置 Mihon 经典浅/深色 30-token 主题与电纸书纯黑白无动画模式（硬件反射 EPD 全刷 + `250ms` 白黑双闪回退、零滚动分页设置与步进控件、点击式页码步进与数字跳页弹窗、实体键翻页、条漫 `85%` 步进），`NativeReaderActivity` 保留 `uiMode|smallestScreenSize` 配置防暗亮切换/分屏重建销毁页流，`ReaderPageStore` 对同页展示与预取实施 HTTP `singleflight` 去重，离线阅读进度在 `ReaderProgress` 中按 `(origin, userId)` 独立持久化队列并带单调序号头重放，常规与电纸书阅读器设置分别隔离保存于 `android.reader.*` 与 `android.reader.eink.*` 命名空间。[Android 使用说明](ANDROID.md)
