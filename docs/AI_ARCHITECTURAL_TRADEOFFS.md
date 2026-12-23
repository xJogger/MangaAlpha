# AI 工程权衡台账（Architectural Tradeoffs Ledger）

> 本文档与 [docs/INVARIANTS.md](INVARIANTS.md) 严格区分：
> - **`docs/INVARIANTS.md` 是维护者主权红线**：涉及数据安全、RBAC/CSRF、零隐式拆包、事务锁序与跨端契约，AI 严禁擅自削弱、绕过或篡改。
> - **本文档记录 10 项历史 AI 工程与资源权衡**：系实现过程中为避免 OOM、磁盘写放大或上游风控所设的经验阈值与取舍。
> - 每项透明列出 **当前数值与代码位置**、**当初适用前提与防爆意图**、**何时允许调整/松绑**，供维护者按目标硬件或产品定位重新评估。
> - 调整以下任意阈值前，须同步复核关联的不变量红线与性能回归基线。

## 1. SQLite 主库常驻页缓存 `16 MiB` vs 重任务独立连接动态内存预算
- **当前数值与代码位置**：常驻 8 连接池全程锁死 `defaultSQLiteCacheSizeKB = -16384`（`internal/database/store.go`）；重任务独立临时单连接（`withHeavyTaskConn`/`withHeavyTaskDB`，`internal/database/heavy_conn.go`，以及 Bangumi/Extmeta 侧车全量构建）通过 `AcquireHeavySQLiteCacheBudget()` / `ComputeHeavySQLiteCacheKB()` 按宿主机可用空闲内存与容器 cgroup 剩余上限最小值的 `15%` 动态分配页缓存（服务端硬下限 `32 MiB` / 硬上限 `512 MiB`，Android 内嵌封顶 `48 MiB`），并在 Linux 上追加 `/proc/sys/vm/max_map_count` `35%` VMA 安全护栏（按 `28 KiB/VMA` 折算，极小容器硬封顶至 `max(16 MiB, vmaCapKB)`）且多并发任务均分共享同一进程 RAM/VMA 上限，退出 `defer` 强制执行 `PRAGMA shrink_memory` + 物理销毁临时连接 + `debug.FreeOSMemory()`。
- **当初适用前提与防爆意图**：避免多连接常驻池拔高 `cache_size` 导致 `modernc.org/sqlite` 虚拟 C 堆长期滞留内存引发小内存 NAS/容器 OOM，同时计入 `modernc.org/memory` `64 KiB` 对齐 `mmap` 仅容 `7 × 4 KiB`（`28 KiB/VMA`、`~2.28×` RSS 放大）的物理特性，防止大库升级撞穿默认 `vm.max_map_count = 65530` 报 `SQLITE_NOMEM (7)`，并为大库升级、FTS 重建、删库、大联合刷新与侧车构建释放充裕临时内存。
- **何时允许调整/松绑**：可按目标硬件微调 `15%` 比例或 `[32 MiB, 512 MiB]`/`48 MiB` 上下限，但必须保持常驻连接池零触碰、Linux `vm.max_map_count` VMA 护栏（在切换脱离 `modernc.org/memory` 64 KiB VMA 模型前严禁盲目放回 `2 GiB`）与重任务用完物理销毁归还 OS（遵守 `02 §2.5`）。

## 2. 书架分组内存缓存 `32 MiB` 上限
- **当前数值与代码位置**：`groupedShelfMaxBytes = 32 << 20`、`groupedShelfMaxItems = 32`、常规缓存 `shelfCacheMaxItems = 256`（`internal/database/shelf_cache.go`）。
- **当初适用前提与防爆意图**：防止多用户、多书库与多筛选组合持续堆高进程内书架切片缓存，撑爆常驻内存。
- **何时允许调整/松绑**：面向高内存主机或大并发多用户部署时可评估放宽字节与条目上限，但仍须保留硬上限与核心汇总 `pinned` 保护（`02 §2.7`）。

## 3. `zip_indexes` 大字段宽表溢出页写放大与冷热分离原则
- **当前数值与代码位置**：`zip_indexes.index_json` 落大字段溢出页，非读正文查询强制走覆盖索引 `idx_zip_indexes_summary`（`internal/database/schema.go` 及全仓 `INDEXED BY idx_zip_indexes_summary` 门禁）。
- **当初适用前提与防爆意图**：单册页表 JSON 可达数万字节，避免列表/统计回表扫溢出页，并禁止无内存前置过滤的原地盲目 `UPDATE` 引发整行溢出页重写与机械盘写放大。
- **何时允许调整/松绑**：若未来将页表正文拆至独立冷表或外部块存储并验证全套查询计划，可重新评估索引与存储布局；在此之前严禁移除覆盖索引门禁（`02 §2.3`）。

## 4. 主库 `8` 连接池上限与读页 `250ms` 可选缓存写降级
- **当前数值与代码位置**：主库连接池 `db.SetMaxOpenConns(8)`（`internal/database/store.go`）；读页热路径包裹 `WithOptionalCacheWrites`（`internal/database/busy_retry.go`）；缓存访问时间与下载统计写库宽限 `accessTouchBusyGrace = 250ms`（`internal/cache/cache.go`）、`downloadStatsBusyGrace = 250ms`（`internal/database/performance.go`）。
- **当初适用前提与防爆意图**：SQLite WAL 仅允许单写者，收紧连接池可降低锁竞争与内存开销；遇扫库/刮削持写锁时优先保障翻页流畅，可降级跳过辅助统计写盘。
- **何时允许调整/松绑**：多核高并发纯读场景可实测微调读连接池规模或后台刷盘窗口，但不可取消热路径可选写降级语义（`02 §2.2`）。

## 5. 不分页接口 `2000` 条防爆阈值
- **当前数值与代码位置**：`defaultLargeUnpagedBooksThreshold = 2000`（`internal/database/catalog.go`）与 `taxonomyAuthorsUnpagedLimit = 2000`（`internal/database/metadata.go`）。
- **当初适用前提与防爆意图**：防止 50 万卷大库收到不分页全量请求时一次性加载并序列化巨型 JSON，造成峰值内存与 GC 雪崩。
- **何时允许调整/松绑**：面向显式分页、游标流式导出或受控运维接口不受此限；若需提高不分页上限，须同步验证超大书库峰值内存与响应耗时。

## 6. 图片重采样 `4000` 万像素、电纸书卸载防爆预算、内存感知转码并发槽位与 PDF 解析 `96 MiB` 内存防爆上限
- **当前数值与代码位置**：`maxResamplePixels = 40_000_000`、全局单页转码并发池 `lowBandwidthWorkers` 经 `computeTranscodeWorkerSlots` 约束 `transcodeWorkersMin = 1`、`transcodeWorkersMax = 4`、`transcodeWorkersMem1GiBBytes = 1024 << 20`（单核或可用/cgroup v2 内存 `<= 1024 MiB` 硬限 `1` 并发）、`transcodeWorkersMem2GiBBytes = 2048 << 20`（`<= 2048 MiB` 限 `2` 并发，常规多核上限 `4` 并发）（`internal/httpserver/low_bandwidth.go`，覆盖省流、封面、OPDS 与实时电纸书卸载转码）；电纸书卸载实时转码上限与流式滤镜暂存缓冲为 `einkOffloadMaxEdge = 3200`、`einkOffloadMaxScaledPixels = 24_000_000`、`einkOffloadQueueTimeout = 3 * time.Second`（`internal/httpserver/eink_offload.go`）与 `maxStreamingScratchBytes = 900 * 1024`（`internal/einkimg/filters.go`）；及 `pdfParseBudget = 96 << 20`（`internal/archive/pdf_syntax.go`）。
- **当初适用前提与防爆意图**：拦截像素炸弹或畸形大对象流 PDF，限制电纸书卸载输出边长/像素与排队阻塞并在 `< 1 MiB` 暂存缓冲内完成分片流式重采样与锐化，同时在窄内存容器（`<= 1 GiB`/`<= 2 GiB`）按真实可用内存与 cgroup v2 `memory.max` 动态收紧单页像素转码并发度，防止并发解码/滤镜把 NAS 容器或 Android 本机进程打至 OOM。
- **何时允许调整/松绑**：确需支持超高分辨率画集、更大电纸书输出规格、更高并发或超大 PDF 结构流时可上调或改为可配置项，但须同步核算并发工作槽数（`lowBandwidthWorkers`）与峰值内存。

## 7. 首屏冷封面 `60ms` 快退与非 `defer` 客户端 `4s` 前台兜底预算
- **当前数值与代码位置**：浏览器 `defer=1` 客户端走 `queuedForegroundBudget = 60ms`（排队快退）与 `defaultForegroundBudget = 1500ms`；非 `defer` 客户端（Mihon/OPDS/裸 `<img>`）走 **`nonDeferForegroundBudget = 4s`**（`internal/thumbnail/service.go`），由 `internal/httpserver/komga_thumbnails.go` 透传 `defer=1` 分流。
- **当初适用前提与防爆意图**：浏览器带 `defer=1` 时排队超 `60ms`（总前台上限 `1.5s`）立刻返 `503 warming`，避免冷封面占满 HTTP/1.1 同源 6 连接引发队头阻塞；无 `defer=1` 的 Mihon/OPDS 不会退避重试，故禁用 `60ms` 快退而走 `4s` 前台等待预算防裂图。
- **何时允许调整/松绑**：若全链路升级至 HTTP/2+ 或针对慢源调优，可微调 `60ms`/`1.5s`/`4s` 档位，但须保持 `defer=1` 与非 `defer` 的分流保护（`01 §3.3`）。

## 8. 115 网盘出站限速与突发桶 `api_rate_burst`（默认 `1`，安全钳位 `[1, 20]`）
- **当前数值与代码位置**：共享令牌桶默认 `DefaultRateBurst = 1`、后台设置项 `api_rate_burst` 支持整数范围 `[MinRateBurst=1, MaxRateBurst=20]` 并实时热重载（`internal/oneonefive/client.go`、`internal/database/store.go`、`internal/httpserver/admin.go`、`internal/httpserver/agent.go`）。
- **当初适用前提与防爆意图**：默认 `burst=1` 严格平滑 115 出站请求间隔，避免短时并发突发触发上游网盘风控封禁或频繁验证码；同时允许在风控稳定环境下适度调高至 `2~3`（硬上限 `20`）以加快点开漫画时的首图并发响应。
- **何时允许调整/松绑**：管理员可直接在后台系统设置或 Agent 接口调整 `api_rate_burst`（`1..20`），若未来调整上限须同步评估 115 上游风控与并发退避保护（`01 §3.4`）。

## 9. Kobo 滑窗自动预转码上限、失败冷却与转码 QPS
- **当前数值与代码位置**：`AutoPreconvertWindowSize = 10` 且预转字节预算 `<= s.Cache.MaxBytes() / 2`、失败冷却 `failedCooldownDuration = time.Hour` 与冷却表上限 `maxFailedCooldownEntries = 2048`（`internal/kobo/service.go`），转码队列默认限速 `DefaultConversionQPS = 1.0`（`internal/kobo/queue.go`）。
- **当初适用前提与防爆意图**：限制后台自动预转码规模与并发速率，避免挤占用户主动点击下载的磁盘缓存配额、打爆上游源或对损坏归档反复死循环重试，并仅推送真实完转条目。
- **何时允许调整/松绑**：大容量磁盘或专职 Kobo 场景可评估改为可配置窗口大小、缓存占比、冷却时长与 QPS，同时保留首册保底与显式请求免冷却隔离（`04 §5.4`）。

## 10. 扫库进行中 FTS `500` 条内联刷新阈值与扫库收尾全量排空
- **当前数值与代码位置**：`searchFTSSyncInlineLimit = 500`、`searchFTSDrainBatchSize = 2000`（`internal/database/search_fts.go`），扫库完成回调前统一调用 `DrainSearchFTSDirty`（`internal/scanner/manager.go`）。
- **当初适用前提与防爆意图**：小批量增删即时内联刷新保证秒搜；当脏队积压 `> 500` 时查询热路径拒绝内联阻塞并直接返回 `ErrSearchIndexUnavailable`（HTTP `503`）同时唤醒后台同步，扫库收尾前分微批全量排空保证零残留。
- **何时允许调整/松绑**：可根据 SSD/HDD IOPS 表现微调内联阈值与微批大小，但严禁去掉收尾同步排空、退回无索引慢扫或破坏 `ftsMu -> beginTx` 锁序（`02 §2.8`）。
