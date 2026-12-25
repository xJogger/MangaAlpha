# MangaAlpha 双轨决策账本

> 与 [INVARIANTS.md](INVARIANTS.md) 分治：`UD-*` 维护者主权红线（AI 禁改）；`AT-*` AI 工程阈值，强绑定源码并由 `scripts/verify-decisions.py` 校验。

## 一、 用户主权决策区（UD-01 ~ UD-08 · AI 禁改）

- **UD-01** 零隐式拆包：扫库/刮削/浏览/详情/Kobo 同步与 `HEAD`/冷 EPUB 预取禁读归档字节；非空库根返 `0` 项拒删空。
- **UD-02** 联合库 `1B` 与四级封面：隐藏成员库；封面守 Tier-1 上传 > Tier-2 单项 > Tier-3 当前库 `cover_policy`（禁穿透成员库）> Tier-4 全局，`local_first` 缺缓存无拆包回退外源。
- **UD-03** 删文件暂存与 `backups/` 金库：三删路径同事务暂存非白板记录，子账号仅复本人进度；共享封面删前核全引用 fail-closed；`backups/` 只增不删。
- **UD-04** 墨水屏原生双端纯黑白与手机 5-Tab：退役网页 `/eink` 书架（留零 JS 纯黑白静态指引页与 `/api/v1/eink/*` 卸载/探测）；Android 双风味同源电纸书与 KOReader 插件守纯黑白日夜零残影及共同项对齐；窄屏保底部 5-Tab 与软键盘收起。
- **UD-05** 三端抗摩尔纹与 16 阶抖动互斥：三端共享同源倍率自适应抗摩尔纹（禁预缩小后套源空间 `sigma`）；服务端 16 阶抖动软硬互斥，降级返 `no-store`。
- **UD-06** 115 突发桶可配：默认平滑防风控，后台与 Agent 可配 `api_rate_burst`（`[1, 20]`）并热重载。
- **UD-07** 4 GiB 分级 AI 气泡与三档放大：AI 气泡按硬件分级开放，全机型关闭/普通放大镜/AI 气泡三档并存。
- **UD-08** 自愿遥测与全路径脱敏：遥测仅服务端允许且用户显式开启上报；日志/诊断脱敏任意 Unix 非路由绝对路径与 UNC。

## 二、 AI 工程折中透明区（AT-01 ~ AT-10 · 源码常量强绑定）

- **AT-01** SQLite 常驻缓存与重任务预算（`02 §2.5`，防滞留/VMA 撞穿）：`internal/database/store.go: defaultSQLiteCacheSizeKB = -16384`, `internal/database/store.go: defaultHeavySchemaMigrationThresholdBytes = 4 << 20`, `internal/database/heavy_conn.go: heavySQLiteCacheMinKB = 32 * 1024`, `internal/database/heavy_conn.go: heavySQLiteCacheMaxKB = 512 * 1024`, `internal/database/heavy_conn.go: heavySQLiteCacheAndroidMaxKB = 48 * 1024`, `internal/database/heavy_conn.go: heavySQLiteCacheBudgetPct = 15`, `internal/database/heavy_conn.go: heavySQLiteVMABudgetPct = 35`, `internal/database/heavy_conn.go: heavySQLiteKBPerModerncVMA = 28`, `internal/database/heavy_conn.go: heavySQLiteVMAMinCapKB = 16 * 1024`
- **AT-02** 书架分组缓存（`02 §2.7`，防 OOM 保 `pinned`）：`internal/database/shelf_cache.go: groupedShelfMaxBytes = 32 << 20`, `internal/database/shelf_cache.go: groupedShelfMaxItems = 32`, `internal/database/shelf_cache.go: shelfCacheMaxItems = 256`
- **AT-03** `zip_indexes` 冷热分离（`02 §2.3`）(无代码常量)：`index_json` 落溢出页，非读正文强走 `idx_zip_indexes_summary`（`internal/database/schema.go`）。
- **AT-04** 连接池与读页写降级（`02 §2.2`，`SetMaxOpenConns(8)` + `WithOptionalCacheWrites`）：`internal/cache/cache.go: accessTouchBusyGrace = 250 * time.Millisecond`, `internal/database/performance.go: downloadStatsBusyGrace = 250 * time.Millisecond`
- **AT-05** 不分页防爆（50 万卷防 OOM）：`internal/database/catalog.go: defaultLargeUnpagedBooksThreshold = 2000`, `internal/database/metadata.go: taxonomyAuthorsUnpagedLimit = 2000`
- **AT-06** 像素/电纸书卸载/转码槽与 PDF 预算（窄容器防 OOM）：`internal/httpserver/low_bandwidth.go: maxResamplePixels = 40_000_000`, `internal/httpserver/low_bandwidth.go: transcodeWorkersMin = 1`, `internal/httpserver/low_bandwidth.go: transcodeWorkersMax = 4`, `internal/httpserver/low_bandwidth.go: transcodeWorkersMem1GiBBytes = 1024 << 20`, `internal/httpserver/low_bandwidth.go: transcodeWorkersMem2GiBBytes = 2048 << 20`, `internal/httpserver/eink_offload.go: einkOffloadMaxEdge = 3200`, `internal/httpserver/eink_offload.go: einkOffloadMaxScaledPixels = 24_000_000`, `internal/httpserver/eink_offload.go: einkOffloadQueueTimeout = 3 * time.Second`, `internal/einkimg/filters.go: maxStreamingScratchBytes = 900 * 1024`, `internal/archive/pdf_syntax.go: pdfParseBudget = 96 << 20`
- **AT-07** 冷封面快退与非 `defer` 兜底（`01 §3.3`）：`internal/thumbnail/service.go: queuedForegroundBudget = 60 * time.Millisecond`, `internal/thumbnail/service.go: defaultForegroundBudget = 1500 * time.Millisecond`, `internal/thumbnail/service.go: nonDeferForegroundBudget = 4 * time.Second`
- **AT-08** 115 突发桶 `api_rate_burst`（`01 §3.4`）：`internal/oneonefive/client.go: DefaultRateBurst = 1`, `internal/oneonefive/client.go: MinRateBurst = 1`, `internal/oneonefive/client.go: MaxRateBurst = 20`
- **AT-09** Kobo 滑窗预转码/冷却/QPS（`04 §5.4`，预算 `<= Cache/2`）：`internal/kobo/service.go: AutoPreconvertWindowSize = 10`, `internal/kobo/service.go: failedCooldownDuration = time.Hour`, `internal/kobo/service.go: maxFailedCooldownEntries = 2048`, `internal/kobo/queue.go: DefaultConversionQPS = 1.0`
- **AT-10** 扫库 FTS 内联与排空（`02 §2.8`，守 `ftsMu -> beginTx`）：`internal/database/search_fts.go: searchFTSSyncInlineLimit = 500`, `internal/database/search_fts.go: searchFTSDrainBatchSize = 2000`
