# 02 · SQLite 事务锁、物理页布局与五大数据库表结构底账

> 返回总纲：[docs/INVARIANTS.md](../INVARIANTS.md) ｜ 关联就近指南：[internal/database/AGENTS.md](../../internal/database/AGENTS.md)、[internal/bangumi/AGENTS.md](../../internal/bangumi/AGENTS.md)、[internal/extmeta/AGENTS.md](../../internal/extmeta/AGENTS.md)

## 2. SQLite 事务锁、物理页布局与五大库索引红线

### 2.1 主库写事务统一经 `WithTx` / `beginTx` 保证失败必同连接 `ROLLBACK`
- **契约红线**：`modernc.org/sqlite` 在 `tx.Commit()` 因 `SQLITE_BUSY` 或取消失败后底层连接可能残留活跃事务；主库写事务必经固定 `*sql.Conn` 的 `Store.WithTx`/`beginTx` 执行并在 `Commit` 失败时同连接显式 `ROLLBACK`（失败标 `driver.ErrBadConn` 丢弃），生产代码严禁直调 `s.db.BeginTx` 或 `.DB().BeginTx(`。
- **易踩坑与破坏面**：脏连接回池后下次事务报 `cannot start a transaction within a transaction`，并长持 WAL 写锁阻塞全服。
- **守卫单测**：`internal/database/busy_retry_test.go`、`internal/httpserver/invariants_gate_test.go`。

### 2.2 读页/流式热路径必须包裹 `WithOptionalCacheWrites` 且禁止同步阻塞写库
- **契约红线**：读页（含 `lowBandwidthPage` 写页缓存）、Range 缓存命中与下载统计必包裹 `database.WithOptionalCacheWrites`（短超时降级）；`internal/cache/cache.go` 分离严格写与可选写的 `singleflight` 键，并经 `rangeWriteConnection` 将连接级 `PRAGMA busy_timeout` 夹紧至剩余截止时间（退出恢复池默认）；`cache.GetFresh` 的 `last_access_at` 仅异步节流合并落盘（`App.Close()` 排空）；`RecordBookDownload` 遇写锁经 `enqueueDownloadStat` 退回增量且非 `BUSY` 错误保留旧累计值。
- **易踩坑与破坏面**：在 `GetFresh` 同步 `UPDATE cache_entries` 或无超时直调 `cache.Put`，会在扫库/刮削/联合刷新持写锁期间令前台翻页卡死超时。
- **守卫单测**：`internal/cache/cache_test.go`、`internal/database/busy_retry_test.go`、`internal/httpserver/v40_w2a_test.go`。

### 2.3 `zip_indexes` 列表查询必走 `idx_zip_indexes_summary` 覆盖索引、反查与 `ClearArchiveIndexes` 批模式契约
- **契约红线**：
  - `zip_indexes.index_json` 单行落溢出页；除显式读正文（`ArchiveIndexRaw`/`ArchiveIndexRawForVersion`/`insertUnionZipIndexesTx`）与首次回填（`ensureStatsRollupTables`）外，全仓 `internal/` 生产代码所有 `FROM`/`JOIN zip_indexes` 必显式携带 `INDEXED BY idx_zip_indexes_summary`（AST 静态门禁强校验）。
  - 5 表派生版本迁移（`migrateBookDerivedVersions`）须经 `derivedBookVersionNeedsCheck` 在 Go 内存前置过滤整秒及已规范毫秒行，未变行直接跳过（不回表查 `books` 且对 `zip_indexes` 触发 `0` 行 `UPDATE` 杜绝溢出页写放大）；联合库全量归档索引补齐（`queryUnionZipIndexesToSync`/`syncUnionZipIndexesTx`）按全局 `zip_index_count` 与本联合库书数自适应选向（小联合库走 `idx_books_library_size` 正向，大联合库/稀疏索引走 `zip_indexes INDEXED BY idx_zip_indexes_summary` -> `idx_union_book_sources_src` 反向）并由 Go 按最小 `priority` 去重排序，消除双向全扫与 `TEMP B-TREE`。
  - `books` 维护部分索引 `idx_books_epub_state_nonempty`；`Store.ClearArchiveIndexes` 单事务内先置 `bulk_mode = 1`、清表、归零 `global_stats_rollup.zip_index_count` 并经该部分索引清非空 EPUB 状态列，事务末复原 `bulk_mode = 0` 且仅受影响行数 `> 0` 时单次递增 `shelf_revision.progress + 1`（绝不递增 `catalog`）。
- **易踩坑与破坏面**：去 `INDEXED BY`、多选索引外列、无前置过滤盲目原地 `UPDATE zip_indexes`、从 `books` 正向扫 50 万行补索引、删部分索引或漏开 `bulk_mode`，会在低 IOPS NAS 回表或重写数百 MB 溢出页，拖垮延迟并放大写锁。
- **守卫单测**：`internal/database/perf_query_plan_gate_test.go`、`internal/database/book_version_migration_test.go`、`internal/database/union_writeback_test.go`。

### 2.4 联合库配置变更须短事务先提交再走 `tx == nil` 分块增量刷新
- **契约红线**：联合库编辑与层配置更新必先短事务提交元数据，再在 `tx == nil` 下分块增量物化刷新；纯改名跳过全量重算。
- **易踩坑与破坏面**：将数十万册联合库物化塞入单长事务会独占 SQLite 写锁，拖垮进度保存、登录与扫库。
- **守卫单测**：`internal/database/union_test.go`。

### 2.5 常驻池防页滞留、重任务独立连接销毁、Android 临时目录固定、事务外关外键与缩略图 `cleanupOrphans` TOCTOU 防护
- **契约红线**：
  - **Android `PRAGMA temp_store_directory` 单次固定**：`mobile/bridge.go` 在打开任意 SQLite 库前必单次调 `prepareSQLiteTemp` 固定临时目录至应用缓存，运行期严禁再变更。
  - **常驻池零拔高 `cache_size` 与重任务用完即焚**：`Store.db` 常驻 8 连接池全程锁死 `defaultSQLiteCacheSizeKB = -16384`（`16 MiB`），严禁在常驻池借出连接上拔高 `PRAGMA cache_size`（AST 门禁强校验）。新建/小库（`< 4 MiB`）与已最新大库热重启经只读预检直启；大库待迁移、融合升级、FTS5 全量重建、大库删库、大联合刷新及达阈值 Bangumi/Extmeta 侧车全量构建，必经 `withHeavyTaskDB`/`withHeavyTaskConn` 独立单连接按 `AcquireHeavySQLiteCacheBudget()` 并发均分动态配置缓存并受 Linux `vm.max_map_count` VMA 护栏封顶（`15%`/`512 MiB`/`28 KiB/VMA` 推导与参数见 `docs/AI_ARCHITECTURAL_TRADEOFFS.md` `#1`）；`defer` 必执行 `PRAGMA shrink_memory`、物理关连接并 `debug.FreeOSMemory()`；持重连接写事务期间严禁嵌套回 `s.db` 开写事务防 WAL 自锁。
  - **单连接迁移纪律与事务外关外键**：单连接迁移阶段持 `db.Conn` 或未关闭 `*sql.Rows` 时严禁嵌套调用 `db.*`/`beginDBTx`。因事务内 `PRAGMA foreign_keys = OFF` 无效，**任何含 `DROP TABLE` 重建父表的迁移必在独立 `*sql.Conn` 事务外关外键、退出前恢复（失败标 `driver.ErrBadConn`）并先 `conn.Close()` 再继续单连接查询**。
  - **缩略图 `cleanupOrphans` TOCTOU 防护**：后台清扫跳过 `.` 前缀临时文件与未满 `orphanMinAge` 的新文件，并与原子写回互斥。
- **易踩坑与破坏面**：在常驻池拔高 `cache_size` 会因 `modernc.org/sqlite` 虚拟 C 堆滞留导致高水位内存长期不回落；盲目将重任务 `cache_size` 上限调回 `2 GiB` 或移除 `vm.max_map_count` `35%` 护栏，会在 `modernc.org/memory` `28 KiB/VMA`（每 `256 MiB` 约耗 `9,362` VMA）与 `~2.28×` RSS 放大下于约 `1,790 MiB` 缓存即撞穿默认 `65530` VMA 上限，触发 `mmap ENOMEM -> SQLITE_NOMEM (7)` 中断大库升级；重任务连接内嵌套 `s.db` 写事务会触发 WAL 单写者自锁；Android 未定临时目录令大排序报 `SQLITE_FULL/CANTOPEN`；事务内关外键失效借 `ON DELETE CASCADE` 清空子表；单连接嵌套借连接直接死锁；无年龄豁免清扫误删在途封面。
- **守卫单测**：`internal/database/heavy_conn_test.go`、`internal/database/heavy_conn_mem_linux_test.go`、`internal/database/migrations_test.go`、`internal/database/v30_multiuser_test.go`、`mobile/sqlite_temp_test.go`、`internal/thumbnail/pillar1_test.go`、`internal/httpserver/invariants_gate_test.go`。

### 2.6 外部增量入库（`CommitScopedRefresh`）、三套全局锁序、平台监听语义与跨源匹配红线
- **契约红线**：
  - **统一合批、单事务局部刷新与环形日志**：`/api/agent/v1/ingest/notify`、`fswatch`、`watch-agent` 与 `cd2watch` 经 `fswatch.EventCoalescer -> ingest.Coordinator.Notify` 统一合批；`CommitScopedRefresh`（`internal/database/scoped_refresh.go`）在单个 `Store.WithTx` 事务内启用 `bulk_mode` 完成增删改、归组与跨目录移动保进度/绑定，并于事务提交末单次递增 `shelf_revision.catalog`；`external_ingest_logs` 维持 200 条环形脱敏。
  - **三套全局锁序与优雅停机**：严格遵守 `fswatch.Manager`（`syncMu -> mu`）、`cd2watch.Subscriber`（`reloadMu -> mu`）、`ingest.Coordinator`（`lifecycleMu.RLock -> mu` 横跨入队与 DB 写日志，杜绝停机后写出僵尸 `status='queued'`）；`Close()` 与重启初始化将未终态日志收敛为 `canceled`。
  - **假本地挂载拦截与 Windows/Linux 监听边界**：启用本地监听前必经 `internal/localfs/mount_probe.go` 零 CGO `ProbeMount` 拦截 SMB/NFS/云盘 FUSE 假本地挂载。Windows 持 `FILE_SHARE_DELETE` 根句柄，**隐藏/删除/停用书库前必须同步调用 `StopLibrary` 释放目录句柄**；Linux 普通文件 `IN_CREATE` 严禁直接入库（必等 `IN_CLOSE_WRITE`/`IN_MOVED_TO`）且递归注册异步执行。
  - **跨源匹配、递归截断与有界 I/O**：无 `libraryId` 跨源自动匹配必跳过 115 根库（`RootCID == "" || "0"`），115 增量与全量扫库均保留完整 `Size == 0` 文件（仅跳 `Incomplete`）。本地 FS 调用统一经 `readLocalIngestFS` 有界槽+超时；本地/WebDAV 根目录返 `0` 项且库内有书时拒删空；全量扫描期间入 `waiting_scan` 延迟回放；持续增长写入顺延不扣重试（受总上限封顶）。递归超 `MaxRecursiveDirs` 标 `truncated = true` 即禁消失差集删除；存活 BFS 差集受 `MaxRecursiveDepth` 约束（兼容 115 `one_shot=1` 文件名层偏移），仅目标父目录本身已删才关闭深度上限清理整棵子树（含 115 `one_shot=1` 反推父路径兜底）。
- **易踩坑与破坏面**：破坏三套锁序或停机漏收敛会致死锁、挂死 NAS 拖垮停机或残留僵尸 `queued` 轮询；Windows 漏调 `StopLibrary` 会锁死用户目录无法改名/删除；Linux 对 `IN_CREATE` 入库会吞入写一半损坏归档；匹配 115 根库、误丢 0 字节完整文件或截断时误做差集删除会跨库误扫或清空历史进度。
- **守卫单测**：`internal/database/scoped_refresh_test.go`、`internal/ingest/coordinator_test.go`、`internal/ingest/hardening_test.go`、`internal/fswatch/coalescer_test.go`、`internal/fswatch/manager_test.go`、`internal/fswatch/watcher_linux_test.go`、`internal/cd2watch/cd2watch_test.go`、`internal/httpserver/agent_ingest_test.go`、`internal/httpserver/invariants_gate_test.go`。

### 2.7 `O(1)` 预聚合触发器、禁 `REPLACE INTO`、级联缓存失效与 Bangumi 预览封面隔离
- **契约红线**：
  - **11 触发器无条件维护与禁 `REPLACE INTO`**：`global_stats_rollup` 与 `cache_stats_rollup` 由 `internal/database/stats_rollup.go` 11 个触发器精确维护，**严禁附加 `WHEN bulk_mode=0`**，启动期经 `sqlite_master` 全句比对自动自愈；`ensureStatsRollupTables` 在单连接单事务内建表、自愈并首次回填（禁嵌套 `db.*`）。全仓对 `zip_indexes`/`series_thumbnails`/`book_download_stats`/`cache_entries` **严禁 `INSERT OR REPLACE`/`REPLACE INTO`**，统一 `ON CONFLICT(...) DO UPDATE`；全清路径须同事务删表并归零预聚合行。
  - **热路径 `O(1)`、级联失效与同尺寸盘容错**：后台性能、缓存统计与配额淘汰全走预聚合点查（`GlobalPerformance` 锁超时降级旧快照）；**凡外键级联删除 `zip_indexes` 的写路径（删库/删系列/扫库移除）必须推进 `invalidateArchiveIndexStats()` 即时失效 15s `adminCacheUsage` 缓存**。`internal/cache/cache.go` 覆写同尺寸已存文件若 SQLite upsert 超时失败，必保留有效磁盘文件防计数漂移；淘汰删除经 `os.OpenRoot` 限定缓存根目录。
  - **汇总钉住与 Bangumi 封面锁/预览隔离**：`shelfCache` 独立 `pinned` 槽钉住核心汇总免疫 256 槽 LRU 驱逐；`ClearBangumiCovers` 先锁内清内存索引再删盘，**释放 `bgmMu` 后再更新 SQLite**；**Bangumi 预览 `previewURL` 必须物理隔离落盘 `preview_<id>_<sha256>.jpg`（严禁覆写规范封面 `bgm_<id>.jpg`），临时写盘在 `s.bgmMu` 锁外完成**。
- **易踩坑与破坏面**：触发器加 `bulk_mode=0` 或用 `REPLACE INTO` 会致计数漂移；外键级联删 `zip_indexes` 漏失效缓存会展示脏统计；持 `bgmMu` 写库/写盘阻塞并发读；预览覆写 `bgm_<id>.jpg` 会全服投毒规范封面。
- **守卫单测**：`internal/database/perf_query_plan_gate_test.go`、`internal/database/stats_rollup_test.go`、`internal/httpserver/admin_test.go`、`internal/cache/cache_test.go`、`internal/thumbnail/pillar1_test.go`、`internal/perfbench/perf_bench_test.go`、`internal/httpserver/invariants_gate_test.go`。

### 2.8 全仓五大 SQLite 表结构、无索引禁查列、持久化 Schema 禁自定义函数与空词 `NOT` 底账
- **契约红线**：全仓五类 SQLite 库（最高 400 万行）严守表结构与索引边界：
  1. **主库 `fake-komga-115.db`**（50 万 `books` / 10 万 `series`，WAL + `_txlock=immediate`）：
     - `zip_indexes` 不读 `index_json` 必 `INDEXED BY idx_zip_indexes_summary`；`books` 宽表分页（`queryBooksPage`）必走 `WITH _page AS MATERIALIZED` 仅投影 8B `b.rowid` 排序分页再回表；5 表 `short_id` 部分唯一索引查询与 `SeedTSIDFloor` 必同时带 `short_id <> ''` + `INDEXED BY idx_<table>_short_id`；`books` 排序索引对齐物理列 `sort_created_at`/`sort_modified_at`；鉴权与封面/页图缓存键读取前必先将入口 TSID 解析为内部主键。
     - **持久化 Schema 禁自定义函数、`strftime` 防 `NULL` 与脏队去重**：运行期 Go SQLite 函数（`cjk_key`/`cjk_contains`/`cjk_equals_any`/`norm_release_date`）**严禁写入持久化触发器、索引或视图**（保外部 `sqlite3` CLI 可读写）；触发器内 `strftime` 必外包 `COALESCE(strftime(...), x)` 防非 ISO 数据写 `NULL`；`trg_sfts_*_au` 必带 `WHEN OLD.x IS NOT NEW.x` 防无变更扫库刷爆脏队，消费同事务按 `(row_id, gen)` 精确删除。
     - **零临时 B 树筛选、FTS 排空锁序与移除非 FTS 慢扫**：多选排除走相关 `NOT EXISTS` 覆盖索引（禁高基数 `NOT IN (UNION)`），书架热门聚合零 `TEMP B-TREE`。所有批量写路径（扫库/局部刷新/重分组/联合刷新/刮削/回填/删库）提交完成状态或 SSE 前必调 `Store.DrainSearchFTSDirty(ctx)`（内部锁序固定 `ftsMu -> beginTx`，**严禁在 `WithTx` 或持 `unionMu`/`extmeta.Manager.mu` 期间调用**）。彻底禁止自由文本非 FTS 全表 `LIKE`/`cjk_contains`/`json_each` 兜底；纯标点/空词渲染 SQL `0` 且 `searchNot("0") == "0"`；运行期 FTS 不可用时异步自愈并返 `ErrSearchIndexUnavailable`（HTTP `503`）。
     - **三删路径用户数据暂存（`retained_user_records`）与部分索引**：`CommitLibraryScan`/`CommitScopedRefresh`（`scoped_refresh.go`）/`DeleteLibraryWithOptions` 在物理 `DELETE` 级联前同事务仅拦截非白板条目并跳过联合库；`RemoveUnusedBookCustomCovers`/`DeleteBookCustomCover` 必 fail-closed 同时校验 `retained_cover_refs` 与 `book_metadata.custom_cover_path`（`idx_book_metadata_custom_cover_path`），有引用严禁删盘；单卷外部匹配必带系列键 `(ext_source_id, series_ext_entry_id, ext_entry_id)`（`idx_retained_book_ext`）防跨系列撞键；正向检索必走 `idx_retained_*`、禁裸扫 `series`/`books`，恢复守 `book_read_progress_tombstones` 与页数钳位（`database/retained_records.go`、`httpserver/retained_records.go`）。
  2. **Bangumi 离线主库 `bangumi-archive.db`**（45 万 `bgm_subjects` / 30 万 `bgm_subject_relations` / 100 万 `bgm_terms`）：`bgm_subjects` 仅主键 `id`；`bgm_subject_relations` 建出 `idx_bgm_subject_relations_rel(relation_type, related_subject_id, subject_id)` 前，严禁对 `related_subject_id` 写关联 `EXISTS`/`IN`，必先经 `preloadChildTankobonIDs` 单趟预加载内存集过滤；`bgm_terms` 无 `subject_id` 前导索引，严禁循环单条 `DELETE`，必经临时主键表 `_repair_ids` 单趟或分块删除。
  3. **Bangumi 伴生全文库 `bangumi-archive.fts.db`**：`bgm_fts`/`bgm_phonetic_fts` 的 `subject_id` 为 `UNINDEXED` 严禁 `WHERE subject_id = ?`；`bgm_extra_terms` 与 `bgm_author_works` 亦无 `subject_id` 前导索引（句柄闭环见 05 §5.16）。
  4. **外部元数据侧车库 `extmeta/<id>/index.db`**（400 万行，`immutable=1`）：`ext_entries` 仅索引 `entry_id`/`norm_title`/`norm_alt`/非空 `thumb_sha1`；`ext_entry_keys` 无 `entry_id` 索引；`ext_fts` 的 `entry_id` 为 `UNINDEXED` 禁过滤且**生产严禁跑全表 FTS5 `integrity-check`**；一切原位写或替换前**必先 `m.unloadSource(id)` 释放全部 `immutable=1` 只读句柄**（详见 05 §5.15）。
  5. **外部上游只读库 `upstream.sqlite`**：除主键游标分页与已探测主键外，严禁假设业务列有索引或使用深 `OFFSET`。
- **易踩坑与破坏面**：唤醒旧迁移对无索引列做关联 `EXISTS`/循环单删或生产跑全表 FTS5 `integrity-check` 会冷启动阻塞数分钟至小时级；持久化 Schema 引用自定义函数会令 `sqlite3` CLI 报 `no such function`；`trg_sfts_*_au` 缺 `WHEN` 刷爆脏队；锁内调 `DrainSearchFTSDirty` 会死锁；未 `unloadSource` 原位写 `immutable=1` 库会读到损坏页或在 Windows 锁死。
- **守卫单测**：`internal/database/perf_query_plan_gate_test.go`、`internal/database/retained_records_test.go`、`internal/thumbnail/book_cover_test.go`、`internal/database/short_id_test.go`、`internal/database/search_test.go`、`internal/database/cp3_fts_regression_test.go`、`internal/scanner/cp3_fts_drain_test.go`、`internal/httpserver/cp2_short_id_boundary_test.go`、`internal/bangumi/archive_index_test.go`、`internal/bangumi/legacy_upgrade_test.go`、`internal/extmeta/sidecar_patch_test.go`、`internal/httpserver/invariants_gate_test.go`。

### 2.9 三大 SQLite 引擎查询计划门禁与存量升级启动非阻塞硬预算
- **契约红线**：
  - **三引擎无 `sqlite_stat1` 查询计划门禁**：主库、Bangumi（含伴生 FTS）及外部 Sidecar 全部日常查询与历史迁移 SQL，须在无 `sqlite_stat1` 下通过 `internal/testsqlplan` 驱动级 `EXPLAIN QUERY PLAN` 校验（同时拦截大表无索引裸 `SCAN` 与运行期临时建树 `USING AUTOMATIC [PARTIAL ]COVERING INDEX`）：**R1** 禁关联子查询内大表裸扫/自动索引；**R2** 禁多表连接内层被驱动大表裸扫/自动索引；**R3** 禁条件 `UPDATE`/`DELETE` 未白名单登记的大表裸扫/自动索引；**FTS** 禁全语句任意位置过滤 FTS5 `UNINDEXED` 列。
  - **存量升级硬预算与 `UpgradeMaintenanceGate` 故障红牌/只读导日志边界**：`4+ GiB` 老库启动至 `/health == 200`、热升级及二次热重启硬上限 `<= 3s`；三库融合升级 `<= 300s`、附属库核心迁移之和 `<= 20s`，全程 `0 ERROR / 0 SQLITE_BUSY`；大表迁移与建索引一律在监听就绪后异步执行并于 `store.Close()` 前排空，**日常上游更新与定时扫库严禁激活 `Gate`**。`upgradeMaintenanceMiddleware` 挂于鉴权前放行 `/health`、`/api/maintenance/status`、`/ui/*`、`/favicon.ico`、鉴权 `GET /admin/api/settings` 及零写锁 `GET`/`POST /admin/api/diagnostics/export`（经只读 `ReadOnlyAuthDB` 过 `authLimiter` + `argonSem` 验权、禁写 `auth_sessions`），其余返 `503`；升级失败调 `MarkFailed` 保持 `Ready()==false`、令 `WaitReady` 返 `ErrUpgradeFailed`（免鉴权端点禁泄原始路径/SQL），维护页 JS 轮询见 `failed===true` 立即停刷切红卡（禁 `<meta http-equiv="refresh">`）。
  - **真实历史备份只读多轨升级金丝雀契约**：`cmd/canaryprep` 须经 `mode=ro` 只读连接 + `VACUUM INTO` 脱敏克隆源库（禁触源盘），在 `--preserve-versions` 下零人工回拨主库版本（仅 `--ensure-aux-surgical-exercise` 允许外科演练已最新附属库）；强制注入 5 类历史活化石哨兵（纳秒时间戳、Windows 盘符冒号、1970 异常纪元、联合库胜出源与用户进度/书单/Kobo 权限），执行升级前后 9 维非哨兵存量资产零缩水严格等值对账，并经 `resolve-thumbnail-probes` 抽检裸 `/api/v1/{series,books}/{id}/thumbnail`（禁 `placeholder=1`）HTTP 真图 `200 image/*` 魔数。
  - **单核 `GOMAXPROCS=1` 升级期 HTTP 探针防饿死契约**：后台分批升级循环须在持锁更新进度与计算批次间协同让出调度，避免独占单核 P 阻塞 `/health` 与 `/api/maintenance/status` 并发探针，确保单核高争用下每次探针响应 `< 200ms`（由 `TestUpgradeMaintenanceGate_SingleCore_HealthNotStarved` 与 `resource_matrix_runner.py` `p1_1c_768m` 联合守卫）。
  - **防重扫误刷排序与 TSID 单调防回拨**：扫库、局部刷新、重分组与联合刷新使用单场固定 `batchTime` 与自然唯一键复用存量 `(id, short_id)`，仅文件元数据真实变化才推进 `content_updated_at`；`CommitLibraryScan` 必从刚 upsert 完的 `books` 实表聚合且不覆写老系列 `ingest_batch_at`。13 位大写 TSID 启动与迁移收尾调 `Store.SeedTSIDFloor` 防时钟回拨冲突，`NormalizeIncomingTSID` 严禁触碰含 `_` 老长 ID；开机主库 FTS 升级并入维护闸门，确保开门当刻双 FTS 就绪且取消/关闭必恢复 `bulk_mode=0`。
  - **派生 `BookVersion` 4 段前缀对齐、真实行进度与防中断落盘**：`RunStartupUpgrade` 升级前经覆盖索引计数（`zip_indexes` 必走 `idx_zip_indexes_summary`、`books` EPUB 必走 `idx_books_epub_state_nonempty`）统计 5 表真实总行数并按分块回调 `UpdateSubStageProgress` 推进进度与中文子阶段标签；`migrateBookDerivedVersions` 按 4 段固定前缀解析（**严禁 `strings.Split(":")` 破坏 Windows 盘符与时间戳冒号**）分块对齐五表及联合索引；释放写事务后、`book_version_v2_ready='1'` 前经临时表 `book_version_v2_pending` 事务持久化旧版本防崩溃丢失，待 `SetBookVersionMigrationHook` 成功对齐 Kobo 缓存与权限后再同事务置标删表。
- **易踩坑与破坏面**：依赖 `sqlite_stat1` 或纵容自动临时索引会在老库首启触发数十分钟全表扫描；启动主线程跑重迁移或日常更新误开维护闸门会击穿 `/health <= 3s` 探活与正常业务；重扫误刷 `content_updated_at`/`ingest_batch_at` 会打乱书架最近更新排序；漏 `SeedTSIDFloor` 在时钟回拨时撞主键；按 `:` 切 `BookVersion` 或无 `book_version_v2_pending` 中断会毁坏 Windows 路径或令 Kobo 缓存孤立重下。
- **守卫单测**：`internal/testsqlplan/analyzer_test.go`、`internal/database/perf_query_plan_gate_test.go`、`internal/database/startup_upgrade_test.go`、`internal/database/book_version_migration_test.go`、`internal/database/cp1_regression_test.go`、`internal/database/cp3_fts_regression_test.go`、`internal/httpserver/maintenance_gate_test.go`、`internal/app/upgrade_gate_test.go`、`internal/bangumi/legacy_upgrade_test.go`、`internal/bangumi/query_plan_gate_test.go`、`internal/extmeta/sidecar_patch_test.go`、`internal/extmeta/query_plan_gate_test.go`、`internal/id/tsid_test.go`、`internal/upgrade/gate_test.go`、`cmd/canaryprep/main_test.go`、`internal/testutil/fixturetime/fixturetime_test.go`。
