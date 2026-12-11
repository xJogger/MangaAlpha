# Architecture Invariants & Hidden Assumptions Ledger

本文档登记 MangaAlpha 跨层最易因局部优化或需求演进而被无意破坏的架构不变量与隐藏假设。修改任意子系统前须先检索对应故障域；若引入新契约，须在同一提交补充卡片与自动化门禁单测。

---

## 1. 书架缓存与 `shelf_revision` 边界

### 1.1 只读 GET 端点严禁递增 `shelf_revision.catalog`
- **隐藏假设**：书架浏览、详情加载、缩略图拉取、页图读取及 Kobo 同步清单均属只读热路径，内部懒写回（如公开 Bangumi 封面落盘、缓存访问时间记录、Kobo 同步点提交）不会触发 `shelf_revision.catalog` 递增。
- **易冲突改动**：在只读接口中向受触发器监控的 `series_metadata` / `book_metadata` 列做回填写入，或在冷封面拉取时顺带 `UPDATE series_metadata SET bgm_cover_path=...` / `updated_at=...`。
- **破坏后果**：高并发浏览书架或滚动加载冷封面时反复清空进程内 `groupedShelfCache` 与 `shelf_cache` 并触发后台 `WarmShelf` 雪崩，导致大库列表延迟飙升。
- **守卫单测**：`TestInvariantReadOnlyEndpointsNeverBumpShelfCatalog`（`internal/httpserver/invariants_gate_test.go`）、`TestPublicBangumiCoverSkipsDBWriteSharesFlightAndUsesPublicFetcher`（`internal/thumbnail/pillar1_test.go`）。

### 1.2 元数据触发器列白名单严禁混入内部缓存路径或纯详情字段
- **隐藏假设**：`shelfSeriesMetadataColumns` 与 `shelfBookMetadataColumns`（`internal/database/shelf_cache.go`）仅包含实际影响书架卡片排序、筛选、分组或 NSFW 可见性的列，排除 `bgm_cover_path`、`ext_cover_path`、纯详情简介等内部/详情列。
- **易冲突改动**：为了图省事将元数据触发器改为整行无条件触发，或把本地缓存路径字段加进 `shelfSeriesMetadataColumns` / `shelfBookMetadataColumns`。
- **破坏后果**：后台封面下载或详情补齐持续撞击 `shelf_revision.catalog`，使书架缓存命中率归零。
- **守卫单测**：`TestShelfRevisionNarrowedTriggers`（`internal/database/shelf_cache_test.go`）。

### 1.3 单用户可见性与隐藏库隔离必须走 `VisibilityCacheKey`
- **隐藏假设**：单用户切换 `show_nsfw`、书库白名单或管理员隐藏书库后，缓存分区由 `Store.VisibilityCacheKey(ctx)` 隔离，不需要通过修改全局 `shelf_revision` 让其他用户的热缓存陪葬。
- **易冲突改动**：重新添加 `users.show_nsfw` 更新递增 `shelf_revision` 的触发器，或在缓存键中省略 `VisibilityCacheKey`。
- **破坏后果**：普通用户切一次 NSFW 视图就震荡全服书架缓存；若省略 `VisibilityCacheKey` 则会导致跨账号 NSFW 或未授权书库内容串读。
- **守卫单测**：`TestUserShowNSFWShelfRevisionMigration`、`TestGroupedShelfVisibilityAndSingleLibraryCounts`（`internal/database/shelf_cache_test.go`）。

### 1.4 触发器演进须全句比对 `sqlite_master` 自动修复
- **隐藏假设**：`createShelfRevisions` 通过比对 `sqlite_master.sql` 的完整 SQL 文本判定触发器漂移并自动 `DROP + CREATE`，同时 `loadShelfCached` 必须防范空洞取消引发的丢弃雪崩。
- **易冲突改动**：仅用 `CREATE TRIGGER IF NOT EXISTS` 修改既有触发器定义而不做 SQL 全句比对与重建。
- **破坏后果**：存量旧库原地升级后继续执行旧版宽触发器，新版本缓存收敛优化在老用户环境中静默失效。
- **守卫单测**：`TestCreateShelfRevisionsRepairsDriftedTriggers`、`TestLoadShelfCachedNoDiscardSnowballAndCancel`（`internal/database/shelf_cache_test.go`）。

---

## 2. SQLite 事务锁与物理页布局

### 2.1 主库写事务统一经 `WithTx` / `beginTx` 保证失败必同连接 `ROLLBACK`
- **隐藏假设**：`modernc.org/sqlite` 在 `tx.Commit()` 因 `SQLITE_BUSY` 或取消失败后，`database/sql` 已将 `*sql.Tx` 标为关闭但底层连接可能仍挂着活跃事务；必须通过固定 `*sql.Conn` 的 `WithTx` / `beginTx` 在 `Commit` 失败时显式执行 `ROLLBACK`（失败则标 `driver.ErrBadConn` 丢弃）。
- **易冲突改动**：在 `internal/database` 中直接调用 `s.db.BeginTx`，或在外部包生产代码中直调 `.DB().BeginTx(` 绕过 `Store.WithTx`。
- **破坏后果**：脏连接回池后下一次事务抛出 `cannot start a transaction within a transaction`，并长时间持有 WAL 写锁阻塞整个服务。
- **守卫单测**：`TestWithTxRollsBackDirtyCommitOnSingleConn`、`TestBookReadProgressRetriesWALWriterContention`（`internal/database/busy_retry_test.go`）、`TestInvariantSourceChokePoints`（`internal/httpserver/invariants_gate_test.go`）。

### 2.2 读页/流式热路径必须包裹 `WithOptionalCacheWrites` 且禁止同步阻塞写库
- **隐藏假设**：漫画读页（含省流 `lowBandwidthPage` 写页缓存）、Range 缓存命中与下载统计属于读优先热路径，必须包裹 `database.WithOptionalCacheWrites`（带短超时限流降级）；`cache.GetFresh` 的 `last_access_at` 仅入队异步节流合并落盘（且在 `App.Close()` 中经 `cache.Close()` 排空），`RecordBookDownload` 在写锁冲突时通过启动 worker 的 `enqueueDownloadStat` 退回增量且遇非 `BUSY` 错误时保留旧队列累计值。
- **易冲突改动**：在 `cache.GetFresh` 中同步执行 `UPDATE cache_entries SET last_access_at=...`，在 `lowBandwidthPage` 无超时直调 `s.cache.Put`，或移除读页路由的 `WithOptionalCacheWrites` 包装。
- **破坏后果**：后台扫库/刮削/联合刷新持写锁期间，前台读者翻页全部卡死在 `SQLITE_BUSY` 甚至超时失败。
- **守卫单测**：`TestGetFreshNonBlockingUnderSQLiteLockAndThrottledFlush`（`internal/cache/cache_test.go`）、`TestRecordBookDownloadOptionalCoalescingUnderWriteLock`、`TestRecordBookDownloadNonOptionalRequeueStartsWorkerAndPreservesQueuedOnNonBusyError`（`internal/database/busy_retry_test.go`）、`TestW2AOptionalCacheWritesUnderSQLiteLock`、`TestW2ALowBandwidthPageDegradesCacheWriteUnderSQLiteLock`（`internal/httpserver/v40_w2a_test.go`）。

### 2.3 `zip_indexes` 统计与列表查询必须走 `idx_zip_indexes_summary` 覆盖索引
- **隐藏假设**：`zip_indexes.index_json` 单行可达数万字节并落入 SQLite 溢出页；一切不需要 `index_json` 正文的查询（页数、版本检查、构建耗时、联合库同步校验）均通过 `INDEXED BY idx_zip_indexes_summary` 走窄覆盖索引。
- **易冲突改动**：在列表/详情/联合同步 SQL 中去掉 `INDEXED BY idx_zip_indexes_summary` 或顺手多 `SELECT` 一个不在索引里的列（如 `index_json`）。
- **破坏后果**：大库单册页表查询回表扫描数百 MB 溢出页，导致冷盘/低 IOPS NAS 上书架与详情页耗时从毫秒退化至数秒。
- **守卫单测**：`TestPerfZipIndexesOverflowNoScan`、`TestPerfQueryPlans`（`internal/database/perf_query_plan_gate_test.go`）。

### 2.4 联合库配置变更须短事务先提交再走 `tx == nil` 分块增量刷新
- **隐藏假设**：联合库编辑与层配置更新必须先在短事务内提交元数据，再在 `tx == nil` 下按批分块执行增量物化刷新；仅修改书库名称时不触发全量重算。
- **易冲突改动**：把大规模联合库全量物化塞进配置修改的单个长事务内，或在纯改名分支无条件触发 `RefreshUnionLibrary`。
- **破坏后果**：数十万册联合库编辑期间长期独占 SQLite 写锁，拖垮全局阅读进度保存、登录与扫库。
- **守卫单测**：`TestUnionLargeIncrementalRefreshMatchesSingleTransaction`、`TestUpdateUnionLibraryRenameOnlySkipsRefresh`（`internal/database/union_test.go`）。

### 2.5 启动期单连接迁移 `PRAGMA cache_size` 隔离恢复、防嵌套借连接死锁与异步缩略图 `cleanupOrphans` TOCTOU 防护
- **隐藏假设**：数据库初始化期的大规模迁移在固定单连接（`SetMaxOpenConns(1)`）上临时调大 `PRAGMA cache_size` 加速，完成后必须在放开连接池前将该连接及全池恢复至默认 `defaultSQLiteCacheSizeKB`，防止常规连接长期持有大页缓存；同时在单连接迁移阶段**严禁**在已持有 `db.Conn` 或未关闭 `*sql.Rows` 时嵌套调用 `db.*` / `beginDBTx`（须先完整读取并关闭 `*sql.Rows` 或复用当前连接/事务）。缩略图服务后台异步执行 `cleanupOrphans` 时跳过 `.` 前缀在途临时文件及未满 `orphanMinAge` 的新文件，并与原子写回路径互斥协作避免删掉并发写入中的新封面。
- **易冲突改动**：在连接池全局 DSN 固化大 `cache_size` 或迁移后忘记恢复原连接 `PRAGMA cache_size`；在 `SetMaxOpenConns(1)` 迁移期间持有 `db.Conn` 或未关闭 `*sql.Rows` 时嵌套发起 `db.Query`/`db.Exec`/`beginDBTx`；或在 `cleanupOrphans` 中无年龄门槛/无临时文件豁免地全量清扫缩略图目录。
- **破坏后果**：低内存 NAS/Android 设备池内连接常驻数百 MB SQLite 页缓存触发 OOM；老库升级迁移在启动期因单连接池耗尽直接死锁卡死；并发生成封面期间刚落盘或原子重命名前的临时缩略图被异步清理误删引发裂图或 `-race` 竞态。
- **守卫单测**：`TestOpenSingleConnMigrationCacheSizePoolRestored`（`internal/database/migrations_test.go`）、`TestV30LegacyUpgradePreservesAllAdminData`（`internal/database/v30_multiuser_test.go`）、`TestAsyncCleanupOrphansTOCTOUConcurrency`、`TestMigrateLegacyBangumiCoversConcurrentReadAndAtomicity`（`internal/thumbnail/pillar1_test.go`）。

### 2.6 外部增量入库局部刷新（`CommitScopedRefresh`）单事务、递归差集深度保护、互斥与停机收敛
- **隐藏假设**：外部增量入库通知（`/api/agent/v1/ingest/notify` 与 `/api/agent/v1/libraries/{id}/ingest`）通过 `CommitScopedRefresh` 在**单个 `Store.WithTx` 写事务**内完成局部目录/单册增删改、自然排序重算与统计回填，全程遵守 `bulk_mode` 抑制逐行触发器并在事务末一次性推进 `shelf_revision.catalog`，同时兼容 `one_shot` 与 `oneshots_directory` 单篇分组规则；跨系列移动单册时保留既有阅读进度/元数据/卷级绑定并同步修复源/目标两个系列汇总；若目标物理库正在进行全量扫描，入库任务进入 `waiting_scan` 队列挂起并在全量扫描结束后延迟回放，严禁与全量扫描并发改写同一书库；本地/SMB 与 WebDAV 刷新同样执行空挂载点保护，根目录返回 `0` 项且库内已有书籍时拒绝删空历史目录。**递归差集与整树删除保护（`internal/ingest/providers.go`）**：115/Local/WebDAV 递归遍历均在入队前以精确预算 `len(out) + 1 + len(queue) >= MaxRecursiveDirs`（含当前正处理目录）判定 `truncated = true`，一旦截断即禁用子目录消失删除逻辑防止误删未遍历到的存活目录；未截断时存活 BFS 差集查询按目录深度过滤（`enforceDepthCap = true`，不超过 `MaxRecursiveDepth`），其中 115 路径深度通过 `CASE WHEN s.one_shot=1 THEN s.relative_path ELSE s.relative_path || '/_' END` + `path.Dir` 兼容 `one_shot = 1` 的文件名层偏移；而当目标父目录本身已被删除（`fs.ErrNotExist` / `webdav.ErrNotFound` / 115 目录不存在）时，按路径或命中有系列/单篇记录（含经 `books.parent_cid` 关联 `series.one_shot=1` 反推 `path.Dir(series.relative_path)` 兜底）的 115 目录整树删除以 `enforceDepthCap = false` 清理整棵被删子树下的全部历史目录，杜绝超深度孤儿残留；无任何直属记录的纯容器 115 CID 目录受限于缺乏全局 CID→路径表，按直属 `parent_cid` 清理。外部入库日志写入 `external_ingest_logs` 200 条环形缓冲并对路径/错误信息脱敏；**停机 `Close()` 与重启初始化均须将未终态的外部入库日志收敛为 `canceled`**（防止管理后台任务页因残留活跃状态而无限轮询）。
- **易冲突改动**：把 `CommitScopedRefresh` 拆成多事务或绕过 `WithTx`/`bulk_mode`；跳过 `one_shot`/`oneshots_directory` 归组规则；将递归截断条件漏算当前目录（`len(out)+len(queue)` 产生 off-by-one）或在截断后仍执行消失差集清理；115 深度计算未区分 `one_shot=1` 文件名层偏移，或在父目录已整树删除分支仍传 `enforceDepthCap = true`；删除旧路径书籍而不检测跨目录移动导致进度丢失；允许外部增量入库与全量扫描并发提交；在根目录为空时按删除差异清空整个物理库；或在停机 `Close()` / 重启初始化时遗漏将未终态 `external_ingest_logs` 收敛为 `canceled`。
- **破坏后果**：高并发通知期间频繁震荡全服 `shelf_revision` 或触发 `SQLITE_BUSY` 脏连接；大目录递归入库撞到 `MaxRecursiveDirs` 时误删尚未遍历的存活子目录，或整树删除父目录后永久遗留深层孤儿书籍；外部移动文件后阅读进度与手动绑定丢失；NAS/WebDAV 瞬时掉挂载被增量刷新误删整库历史记录；进程异常重启或停机后任务页永久残留活跃外部入库条目并持续无限轮询。
- **守卫单测**：`TestCommitScopedRefreshAddUpdateRemoveNatsortAndIsolation`、`TestCommitScopedRefreshOneShotAndOneshotsDirectory`、`TestCommitScopedRefreshCrossDirectoryMovePreservesStateAndRollups`、`TestCommitScopedRefreshPreconditionGuards`、`TestExternalIngestLogsRingBuffer200AndSanitization`（`internal/database/scoped_refresh_test.go`）、`TestCoordinatorLocalEmptyMountpointProtection`、`TestCoordinatorWebDAVRefreshAndEmptyRootProtection`、`TestCoordinatorFullScanRaceParksAndReplaysAfterCompletion`、`TestCoordinatorRecursiveTruncationDisablesDisappearanceDeletion`、`TestCollect115DirsRecursiveDiffOffByOneAndOneShotDepth`、`TestCollect115DeleteByCIDOneShotOnlyDirClearsSubtree`、`TestCollectLocalAndWebDAVDeletedParentClearsDeepOrphans`（`internal/ingest/coordinator_test.go`）、`TestAgentIngestNotifyAutoMatchAndAdminLogs`、`TestAgentIngestCancelOnHideAndDelete`（`internal/httpserver/agent_ingest_test.go`）、`TestInvariantsFeedbackAndIngestGates`（`internal/httpserver/invariants_gate_test.go`）。

---

## 3. HTTP 缓存键规范化与连接池预算

### 3.1 封面 URL 必须经唯一入口规范构造且禁止 `_r=` 污染缓存键
- **隐藏假设**：网页 SPA 所有封面统一通过 `coverThumbURL(type, id, ver)` 生成 `?u=<uid>&v=<ver>&defer=1`（覆盖 `series|books|collections|readlists`，电纸书壳经 `coverFrame` 生成 `?defer=1&placeholder=0&u=...&v=...`），服务端对合规 URL 返回 `24h` 私有强缓存 + `ETag`；SPA 与电纸书冷封面重试均以干净 URL 探测且绝不追加 `_r=` 随机数。
- **易冲突改动**：在组件模板手拼裸 `/api/v1/(series|books|collections|readlists)/.../thumbnail`，在 SPA `handleCoverEvent` 漏掉 `collections|readlists`，或在图片 `onerror` 中通过 `searchParams.set('_r', ...)` / `&_r=` 破缓存。
- **破坏后果**：绕过用户作用域与 `defer=1` 预热协议，冷预热 `503` 不重试导致裂图，或导致浏览器缓存键分裂、每轮重试永久击穿缓存并产生重复流量。
- **守卫单测**：`scripts/invariants-gate.test.cjs`、`scripts/v40-w2b-ui.test.cjs`、`scripts/eink-ui.test.cjs`、`TestW2ACoverCache24HAndUnifiedWriteKomgaCover`（`internal/httpserver/v40_w2a_test.go`）。

### 3.2 阅读器页图省流必须显式携带 `low_bw=1` 隔离缓存键
- **隐藏假设**：正文页图在 `?u=<uid>` 匹配时启用 `max-age=3600` 浏览器私有缓存，因此省流请求必须显式携带 `low_bw=1` 使原图与压缩图拥有独立缓存键；在设置中关闭省流须立刻清除会话临时省流并切回无 `low_bw=1` URL。
- **易冲突改动**：仅靠服务端账户态隐式返回压缩图而不在阅读器 URL 体现 `low_bw=1`，或裁白边分支直接使用未经过 `useReaderPageURL` 的原始 URL。
- **破坏后果**：用户关闭省流后浏览器继续命中 1 小时有损缓存，或移动端开启自动裁白边时绕过省流直接拉取原图。
- **守卫单测**：`web/reader/progress.e2e.py`（`mobile_autocrop_singleflight_and_low_bw_cache_isolation`、`mobile_temp_low_bw_and_settings_clear`）、`scripts/low-bandwidth-ui.test.cjs`。

### 3.3 HTTP/1.1 同源 6 连接下冷封面须满载快返 `503` 与前端有界重试
- **隐藏假设**：服务端 Bangumi 冷封面并发槽（`bgmSlotPool`）满载排队或超时时，对 `defer=1` 请求快速返回 `503`（含 `Retry-After` 与 `X-FK115-Cover-Status: warming`），前端 `90-cover-loader-and-init.js`（`fetch` + `AbortController`）与电纸书壳 `eink.js`（ES5 `XMLHttpRequest`）均以最多 4 并发的干净 URL 队列按退避重试并在路由/翻页/离开时取消。
- **易冲突改动**：把冷封面 `defer=1` 改为阻塞等待至全部完成，或在前端用无界 `new Image()` 并发重试冷封面。
- **破坏后果**：浏览器 HTTP/1.1 同源 6 连接上限被几十张冷封面彻底占满，导致正文接口、跳转与阅读器加载全部队头阻塞。
- **守卫单测**：`TestBgmSlotPoolFastWarmingLIFOAndCancelQueued`（`internal/thumbnail/pillar1_test.go`）、`scripts/v40-w2b-ui.test.cjs`、`scripts/eink-ui.test.cjs`。

### 3.4 出站高频 Transport 复用、Happy Eyeballs 与令牌/直链单飞冷却
- **隐藏假设**：115、WebDAV、Bangumi、外部封面与 `extmeta` 高频出站 `http.Transport` 均按配置池化复用且 `MaxIdleConnsPerHost >= 16`；安全直连拨号（`internal/extmeta/ssrf.go`）启用 Happy Eyeballs 应对 IPv6 黑洞，且每个已启动拨号分组严格向结果通道发送一次并由统一排空辅助函数在胜出或取消时关闭所有落败连接；Bangumi OAuth 刷新与 115 `downurl` 获取均走 `singleflight` 并具备失败冷却期。
- **易冲突改动**：每次请求临时 `new http.Client{}` 泄漏连接池，移除并发拨号回退或排空逻辑，或取消 OAuth / `downurl` 单飞与失败冷却。
- **破坏后果**：高并发翻页与补封面时出现端口/TLS 握手风暴、双栈网络卡死 20 秒、取消或双组竞态时泄漏协程与连接 FD，或失效凭据在数秒内触发上游风控封禁。
- **守卫单测**：`TestSafeHTTPClientTransportPoolDefaults`、`TestSafeDialHappyEyeballsBlackholeIPv6FallsBackToIPv4`、`TestDialHappyEyeballsNoGoroutineOrConnLeakOnRaceAndCancel`（`internal/extmeta/pillar2_test.go`）、`TestShared115RangeTransportPoolDefaults`、`TestRemoteReader115DownURLSingleflightReuseNegCacheAndDrain`（`internal/archive/pillar3_test.go`）、`TestBangumiOAuthRefreshFailureCooldownAndPerUserIsolation`（`internal/bangumi/tracker_oauth_test.go`）、`TestManagerEphemeralTestConnectionDoesNotLeakClientsAndUsesExpandedPool`（`internal/webdav/client_test.go`）、`TestPublicBangumiCoverFetcherSharesLiveClientTransportPool`（`internal/app/public_cover_test.go`）。

### 3.5 在线监听端口热切换禁止封死全局 SSE Hub、与 `Shutdown` 互斥、`RuntimeInfo` 并发安全及停机独立超时收尾
- **隐藏假设**：`POST /admin/api/system/port` 热切换 HTTP 监听器时先试绑新端口并持久化，再优雅关闭旧 `http.Server`；切换过程**严禁调用 `sse.DisconnectAll()`**（否则永久关闭全局 SSE Hub 令新端口无法接收实时事件），整个切换过程必须与 `App.Shutdown()` 共享互斥锁以防监听 FD 泄漏，且 `Server.RuntimeInfo()` 必须线程安全可读。受 `--port`/`FK115_PORT`/Docker/Android 托管的部署模式必须拒绝热切换。此外，进程退出与在线自升级阶段 `App.Shutdown(shutdownCtx)` 与 `App.CloseContext(closeCtx)` 必须使用**各自独立的超时预算**（禁止把可能已耗尽的 `shutdownCtx` 复用于 `CloseContext` 导致缓存队列刷盘与 SQLite 关闭被 0ms 跳过），且 `App.closeResources()` 必须自包含置位 `shuttingDown = true` 并兜底关闭 `activeSrv` 与全部 `drainingSrvs`。
- **易冲突改动**：复用 `Shutdown` 路径直接调用 `sse.DisconnectAll()`，跳过 `Shutdown` 互斥锁，或在 `httpserver` 读写 `RuntimeInfo` 字段时不加同步保护；在 `cmd/server/main.go` 将 `shutdownCtx` 直接传给 `App.CloseContext`；或在 `App.closeResources()` 中遗漏关闭 `activeSrv` 与置位 `shuttingDown`。
- **破坏后果**：热切新端口后所有新旧 SSE 客户端永久断联；热切换与退出并发竞态时残留监听端口或触发 `-race` 数据竞争；托管模式误改监听端口导致容器或外部映射失联；慢连接下载触发退出超时后导致缓存刷新/SQLite 关闭被强杀或在线自升级无谓失败。
- **守卫单测**：`TestPortHotSwapSuccessSSEAndPersistence`、`TestPortHotSwapPortInUseAndInvalidPort`、`TestPortHotSwapManagedLocking`、`TestPortHotSwapConcurrentWithShutdownNoListenerLeak`（`internal/app/port_hotswap_test.go`）、`TestAppCloseWithoutShutdownStopsActiveListener`（`internal/app/wiring_test.go`）。

---

## 4. 联合库（OverlayFS）状态一致性

### 4.1 联合库刷新必须同步继承稀疏绑定与封面候选、严守作用域隔离、NSFW 传播先启 `bulk_mode` 并保持主键驱动 `O(log N)` 增量传播
- **隐藏假设**：物理源的 `series_metadata_bindings` 与 `series_cover_candidates` / `book_cover_candidates` 在联合刷新时按优先级同步至联合系列/单册；封面读取回退成员源候选时同样校验 `UserScope` 与 NSFW 规则。联合库 NSFW 保守传播（`internal/database/union.go` 与 `internal/database/union_scoped.go` 中对存量解锁 `series_metadata` 的 `UPDATE is_nsfw=1` 以及无系列元数据时的单卷 `INSERT OR IGNORE` stub）必须在真正写表前先经 `SELECT EXISTS(...)` 探测并按需调用 `enableBulk()` 启用 `bulk_mode`，确保单次联合刷新无论更新多少部作品的 NSFW 状态，对 `shelf_revision.catalog` 至多仅递增 `+1`（无变化时 `+0`）。成员物理库发生局部增量入库或局部变更后，通过 `RefreshUnionSeriesKeys` 仅对受影响的归一 `series_key` 集合按主键/选择性索引执行 `O(log N)` 增量物化更新（超阈值才平滑回退全量刷新），**严禁**在局部传播热路径回退至 `series`/`books` 全表扫描。
- **易冲突改动**：仅同步 `series_metadata` 主表而漏掉稀疏绑定表或封面候选表；在封面回退查询中直接跳过 NSFW 标记过滤；在联合库 NSFW 传播的 `UPDATE` 或 `INSERT OR IGNORE` stub 写表前跳过 `enableBulk()` 导致逐行触发 `shelf_revision` 触发器；或在 `RefreshUnionSeriesKeys` 中去掉选择性索引约束/对单部变更无条件触发整库 `RefreshUnionLibrary` 全表扫描。
- **破坏后果**：多源刮削后的联合库丢失非默认源绑定/封面，或未开启 NSFW 的账号看到受限成员源封面；批量 NSFW 传播期间每行触发一次 `shelf_revision.catalog` 递增造成书架缓存与预热雪崩；50 万卷大库每入库 1 卷都触发全量联合重算拖垮 SQLite 写锁与前台响应。
- **守卫单测**：`TestUnionInheritsBindingsCoversZipVersionProgressTombstonesAndVolumeNSFW`（`internal/database/union_test.go`）、`TestRefreshUnionSeriesKeysMatchesFullRefreshSnapshot`、`TestRefreshUnionSeriesKeysQueryPlanGates`、`TestRefreshUnionSeriesKeysThresholdsFallbackAndNoop`、`TestUnionNSFWPropagationEnablesBulkModeSingleCatalogBump`（`internal/database/union_scoped_test.go`）、`TestCoordinatorUnionSubLibraryRefreshesUnionAndScrapesParent`（`internal/ingest/coordinator_test.go`）、`TestUnionSeriesCoverCandidateFallbackRespectsScopeAndNSFW`（`internal/thumbnail/pillar1_test.go`）、`TestInvariantsFeedbackAndIngestGates`（`internal/httpserver/invariants_gate_test.go`）。

### 4.2 `syncUnionZipIndexesTx` 必须生成匹配联合书字段的 `BookVersion`
- **隐藏假设**：归档索引缓存键按 `BookVersion(book)`（基于目标书的 `Size`、`ModifiedAt`、`RemoteID` 等字段）校验；`syncUnionZipIndexesTx` 继承物理源索引时，必须用**联合书自身字段**计算目标 `version`，并在获胜物理源切换时失效旧索引。
- **易冲突改动**：直接原样拷贝物理书的 `zip_indexes.version` 字符串写入联合书行，或切换上层覆盖源后未清理旧联合索引。
- **破坏后果**：联合书每次打开都因 `BookVersion` 不匹配击穿缓存重复建索引，或上层替换文件后继续展示下层旧页表。
- **守卫单测**：`TestUnionInheritsBindingsCoversZipVersionProgressTombstonesAndVolumeNSFW`、`TestUnionRefreshDiffZeroMutationAndWinningSourceZipInvalidation`、`TestUnionZipIndexInheritSameSizeOnly`（`internal/database/union_test.go`）。

### 4.3 联合库进度合并以较新 `updated_at` 为准且受重置墓碑原子约束
- **隐藏假设**：联合书与底层物理副本双向合并阅读进度时，以较新的 `updated_at` 获胜；不仅在分块快照读取阶段过滤，而且在 `writeUnionReadProgressTx` / `writeUnionPageProgressTx` 写入事务内以 `WHERE NOT EXISTS` 原子校验 `book_read_progress_tombstones`，防止并发重置后的旧进度复活。
- **易冲突改动**：刷新合并时盲目取最大页码、用 `INSERT OR IGNORE` 忽略时间戳，或在分块写入事务中省略原子墓碑守卫。
- **破坏后果**：用户在联合库重置未读或跨设备回退页码后，下次或并发中的联合刷新会把已重置的旧进度覆写复活。
- **守卫单测**：`TestUnionInheritsBindingsCoversZipVersionProgressTombstonesAndVolumeNSFW`、`TestUnionChunkedProgressInheritAtomicTombstoneGuard`、`TestUnionLibraryOverlayInheritanceWritebackAndDissolve`（`internal/database/union_test.go`）。

---

## 5. 零隐式拆包与归档容错语义

### 5.1 扫库、刮削、浏览、Kobo `library/sync` 与 `HEAD /download` 严禁拆包或转码
- **隐藏假设**：Kobo 同步清单（`kobo_sync.go`）与 `HEAD /kobo/{token}/v1/books/{id}/download` 只返回已缓存元数据/页映射或按需头信息，`DownloadUrls.Size` 仅通过 `os.Stat` 读取已落盘的本地缓存文件（未缓存时填 `0` 或已知原文件大小），绝不调用 `EnqueueComics` 隐式触发整包 KePub 转码；标准/KOReader OPDS 冷书详情同样不得同步阻塞拆包。
- **易冲突改动**：在 `koboSync` 中自动 `EnqueueComics` 预热整批书单，在构造 `DownloadUrls.Size` 时触发归档转码或远程 `Range` 读取，或在 `HEAD` 探测请求里复用 `GET` 转换逻辑。
- **破坏后果**：用户勾选一个百本收藏夹同步 Kobo 或客户端批量 `HEAD` 时，瞬间打爆 115 / WebDAV 限速并耗尽磁盘与 CPU。
- **守卫单测**：`TestInvariantReadOnlyEndpointsNeverBumpShelfCatalog`、`TestInvariantSourceChokePoints`（`internal/httpserver/invariants_gate_test.go`）、`TestW2AKoboSyncZeroImplicitUnpackAndHeadNoConvert`、`TestW2AOPDSRemoteColdDetailAndBoundedDetachedIndex`（`internal/httpserver/v40_w2a_test.go`）、`TestKoboMetadataFieldsCachedKepubSizeZeroImplicitUnpackAndSecondTimestamps`（`internal/httpserver/kobo_test.go`）。

### 5.2 OPDS `?convert=jpeg` 必须校验 40M 像素上限与并发信号量
- **隐藏假设**：`convertImageToJPEG`（`internal/httpserver/opds.go`）在解码整图前先用 `image.DecodeConfig` 拦截超过 `maxResamplePixels`（`40,000,000` 像素，16-bit PNG 减半）或宽高 `> 65535` 的像素炸弹，并复用 `lowBandwidthWorkers` 限制并发解码，同时将透明 PNG 合成到白底。
- **易冲突改动**：直接 `image.Decode` 全量解码而不做像素预算与信号量限流，或跳过透明通道白底合成。
- **破坏后果**：单张恶意/超大 PNG 即可令低内存设备（如 NAS 容器或 Android 本机服务）OOM 崩溃，透明图转 JPEG 变纯黑。
- **守卫单测**：`TestW2AOPDSConvertJPEGPixelBombAndWhiteBackground`（`internal/httpserver/v40_w2a_test.go`）。

### 5.3 网络/超时/取消错误严禁误判为 `422` 格式错或密码错，取消不写占位图与 `ERROR` 日志
- **隐藏假设**：归档读取通过 `trackingReaderAt` 与 `isTransportOrContextError` 保留底层传输/超时/取消错误，绝不包装成 `ErrInvalidZIP`/`ErrInvalidRAR`/`ErrInvalidEPUB` 或 `ErrArchivePasswordInvalid`；当请求 `ctx` 已取消时，缩略图与归档接口直接终止，不写 `200` 占位图也不打 `ERROR` 级别日志。
- **易冲突改动**：在 `archive/zip` / `rardecode` 返回错时直接用 `ErrInvalid*` 或密码错吞掉 `trackingReaderAt.lastErr`，或在缩略图失败兜底中忽略 `r.Context().Err()`。
- **破坏后果**：网络抖动或快速滑页取消请求时，前端误弹窗提示“压缩包损坏/密码错误”、缓存脏占位图，或持续刷爆诊断 `ERROR` 日志。
- **守卫单测**：`TestArchiveTransportAndCancelErrorsPreserved`、`TestIsTransportOrContextErrorRecognizesWebDAVAndRemoteIO`（`internal/archive/pillar3_test.go`）、`TestW2AArchiveErrorCancelAndTimeoutPrecedence`、`TestW2AThumbnailCanceledContextNoPlaceholderNoErrorLog`（`internal/httpserver/v40_w2a_test.go`）、`TestWebDAVCanceledContextSuppressesErrorDiagnostic`（`internal/webdav/client_test.go`）。

### 5.4 Kobo FAT32 短 ID、`v4.0 -> v4.1` 迁移、缩略图 JPEG 规范与 Token 日志脱敏
- **隐藏假设**：
  - 新建与升级后的 Kobo 设备使用 FAT32 安全的无冒号 32 位十六进制短 ID（存入 `kobo_item_aliases` 按需分配，重置设备或全量同步时**严禁清空 `kobo_item_aliases`**），且 `koboLookup` 永久向后兼容旧版 `comic:*` / `upload:*` ID。
  - `v4.0 -> v4.1` 幂等迁移通过标记键一次性将 `kobo_offline_compat_enabled` 升级为默认 `"true"`（保留管理员升级后的显式 `"false"` 选择），并为存量设备保留 `id_format_version = 1`（迁移期零急切全表扫描，按需分配别名并在增量同步遇到旧版游标时平滑降级为墓碑迁移/全量重同步）。存量 `v1 -> v2` 迁移或 `degraded` 降级全量重同步落盘 `CommitKoboSyncWithFormatVersion` 时，必须在 `sync_point_json` 中保留触发本页的原始 `x-kobo-synctoken` 请求头 SHA-256 指纹（`previousRawSha256`），收到携带相同非空请求头的弱网重传时优先命中 `replay = true` 原样重放 `LegacyRemovals` 与 `Page`，严禁二次重算覆盖丢失墓碑。
  - `DownloadUrls.Size` 仅 `os.Stat` 已缓存 KePub 文件零隐式拆包；`koboThumbnail` 三分支（缓存封面、按需读取、回退图）必须统一输出合法 JPEG 且走 40M 像素炸弹守卫；HTTP 访问日志对 `/kobo/{token}/*` 路径中的设备令牌实施强制脱敏。
  - `koboBaseURL` 在本地/私网直连补齐监听端口前必须先做反向代理转发头检测，涵盖 `Forwarded`、`X-Forwarded-*`（含 `X-Forwarded-Host`、`X-Forwarded-Port`、`X-Forwarded-Proto`、`X-Forwarded-For`）与 `X-Real-IP`，避免经端口转发反代访问时被误补后端监听端口。
- **易冲突改动**：在设备重置时 `DELETE FROM kobo_item_aliases`、移除 `koboLookup` 对 `comic:/upload:` 的兼容、每次启动无条件重置 `kobo_offline_compat_enabled`、忽略弱网降级重传指纹导致二次重算覆盖 `LegacyRemovals`、`koboThumbnail` 透传 WebP/PNG 原字节、在 `hasKoboProxyForwardHeaders` 中漏判 `X-Forwarded-For` / `X-Real-IP` 导致反代被误补后端端口，或在中间件日志直接打印原始 `/kobo/{token}` URL。
- **破坏后果**：Kobo 机身 FAT32 分区拒绝含冒号文件名、既有书架丢失阅读进度映射或出现重复鬼影书、非 JPEG 封面在 Kobo 固件显示空白、端口转发反代下生成的 Kobo 同步地址混入不可达后端端口导致同步失败，或日志泄露个人 Kobo 同步凭据。
- **守卫单测**：`TestKoboShortAliasIDsAndLegacyV1ToV2Migration`、`TestKoboSyncDegradesIncompatibleTokensToFullSync`、`TestKoboLegacyV1ToV2DegradedSyncRetryPreservesTombstones`、`TestKoboMetadataFieldsCachedKepubSizeZeroImplicitUnpackAndSecondTimestamps`、`TestKoboThumbnailAllBranchesOutputJPEG`、`TestKoboBaseURLPortRestorationAndProxySafety`（`internal/httpserver/kobo_test.go` / `kobo_sync_test.go`）、`TestKoboV41MigrationOfflineCompatDefaultOnOnce`、`TestKoboV41MigrationDeviceFormatVersionAndAliases`（`internal/database/kobo_v41_migration_test.go`）、`TestRequestLoggerRedactsKoboToken`（`internal/httpserver/access_log_test.go`）、`TestW2AKoboSyncZeroImplicitUnpackAndHeadNoConvert`（`internal/httpserver/v40_w2a_test.go`）。

### 5.5 元数据顺延链状态仅追踪结构字段且隐藏库零误报
- **隐藏假设**：`metadataChainSourceVersion`（`internal/database/metadata_chain_state.go`）计算书库顺延链签名时**仅包含 `enabled`、`ready`、`import_covers`、`schema_type` 四个结构字段**，严禁混入 `local_sha256`、`remote_etag`、`remote_updated_at`、`last_updated_at` 或条目计数等例行同步动态字段；已隐藏书库（`libraries.enabled = 0`）在前后端均不得计入待重匹配提醒（`needsRematch = false`），且管理员可通过 `POST /admin/api/metadata/chain-reminder/dismiss` 忽略全部或指定书库的顺延链变更提示。
- **易冲突改动**：把离线库摘要、时间戳或版本号重新塞回 `metadataSourceChainVersion`，或在书库列表/前端横幅中漏掉 `enabled = 1` / `lib.enabled !== false` 过滤。
- **破坏后果**：每周/每月例行更新 Bangumi 离线快照或扩展源后，全部书库误亮「顺延链已变更 · 需全量重匹配」警告，诱发用户反复执行无意义的全量重匹配；隐藏书库也持续制造无法消除的幽灵提醒。
- **守卫单测**：`TestV42MetadataChainRoutineSyncHiddenMaskingAndDismissHTTP`（`internal/httpserver/metadata_chain_test.go`）、`scripts/v42-ui.test.cjs`。

### 5.6 官方反馈中心隐私隔离、固定终点、非阻塞异步加载、分类/幂等与全格式 `MAFB` 脱敏边界
- **隐藏假设**：
  - 官方反馈中心（`internal/feedback/` 与 `/admin/api/feedback/*`）后端始终锁定官方默认终点 `DefaultEndpoint`，**严禁**通过环境变量覆写提交目标终点；反馈码以 `feedback_code_secret` 键存储（自动被通用设置导出跳过），且任何 HTTP JSON DTO（`Status` / `SubmitResult`）均绝不回显反馈码明文。
  - **全格式 `MAFB` 拦截与无 `\b` 盲区脱敏**：诊断脱敏（`internal/diagnostics/diagnostics.go` 中 `reFeedbackCode` 严禁带首尾 `\b` 单词边界，且 `SanitizeText`/`SanitizeToken` 均同步调用 `reFeedbackCode` 与 `reFeedbackCodeCompact`）必须覆盖下划线/字母粘连（如 `_MAFB-..._`）、混合紧凑形态（`MAFBABCDEF-ABCDEF-ABCDEF-ABCDEF`）、无连字符 28 位 Crockford Base32 及空白/`_`/`.` 分隔形态；反馈前后端提交拦截（`internal/feedback/code.go` 的 `containsFeedbackCodeLeak` + `reCompactFeedbackCode` 剥离空白/`-`/`_`/`.` 与 `internal/httpserver/static/ui/src/90-cover-loader-and-init.js` 的 `FEEDBACK_CODE_LEAK_RE` / `containsFeedbackCodeLeak`）同步阻断 `MAFB-`、无连字符 28 位及空格/`_`/`.` 分段变体。
  - **前后端分类 5 类 1:1 与草稿级幂等键**：前端 `FEEDBACK_CATEGORIES`（`internal/httpserver/static/ui/src/90-cover-loader-and-init.js`）必须与后端 `internal/feedback/service.go` 允许分类常量（`bug`/`eink`/`metadata`/`perf`/`other`）严格 5 类 1:1 对齐，禁止保留后端不接受的死选项（如 `'feature'`）；表单维护草稿级 `draftIdempotencyKey`（提交 `idempotencyKey`），弱网失败重试沿用同一键去重，分类/标题/正文/诊断勾选/附件增删或提交成功后立刻轮换新键。
  - **非阻塞首屏与后端防护**：前端设置页（`renderAdminSettings`）必须异步独立加载 `/admin/api/feedback/status`，**严禁**放入决定首屏渲染的 `Promise.all`（首屏先渲染轻量占位并携带 `routeSeq` 守卫丢弃迟到响应，离线降级卡片「重试连接」请求 `/admin/api/feedback/status?refresh=1`）；后端 `Status` 具备短超时（`5s`）、`60s` 离线负缓存、并发单飞去重及 `?refresh=1` 强制重验；错误映射上远端 `401/403` 映射为本地 `422`、`ErrNotBound` 映射为 `409`，**严禁**借 `401` 透传误踢本地管理员会话。
  - 上传截图与正文经 `r.MultipartReader()` 纯内存流式解析（**严禁调用 `r.ParseMultipartForm`**，防止 Android 等只读/受限 `/tmp` 环境落盘失败），每张图片在上传前纯内存剥离 EXIF / XMP / IPTC / COM / 隐私 Chunk 并校验格式/尺寸/非动图上限（**APNG `acTL` 同 GIF / 动态 WebP 动图一并拒绝**）；反馈提交与验证走受控 1-flight 并发门禁与可复用 SSRF 安全客户端，网络离线时优雅降级绝不阻塞管理后台设置页。
- **易冲突改动**：在反馈处理器中调用 `r.ParseMultipartForm`；读取 `FK115_FEEDBACK_URL` 等 env 覆写终点；将反馈码明文字段写入 `Status` DTO 或诊断日志；给 `reFeedbackCode` 加回 `\b` 导致 `_MAFB-..._` 粘连漏脱敏，或放过无连字符/空格分隔 `MAFB` 变体；在前端 `FEEDBACK_CATEGORIES` 新增后端未支持的死分类，或每次点击都无条件重建/永不轮换 `idempotencyKey`；跳过图片元数据剥离或放行含 `acTL` 的 APNG 动图；将 `/admin/api/feedback/status` 放回 `renderAdminSettings` 首屏阻塞 `Promise.all`；移除 5s 短超时 / 60s 离线负缓存 / 并发单飞去重 / `?refresh=1` 强制重验，或把远端 `401/403` 透传为本地 `401`。
- **破坏后果**：Android 本机模式因无法写 `/tmp` 提交反馈失败；环境变量劫持导致用户诊断日志/反馈码外泄；带下划线或去连字符的反馈码绕过脱敏/拦截泄露隐私；用户选择死分类提交必返 `400` 或弱网重试制造重复工单/吞掉新反馈；截图 GPS/EXIF 隐私泄露；官方反馈服务离线或丢包时卡死管理后台设置页首屏，或上游鉴权失败误踢本地管理员登录态。
- **守卫单测**：`TestDefaultEndpointLockedAgainstEnvVars`、`TestSettingStoreAdapterUsesSecretKeyAndHandlesNoRows`、`TestServiceBindStatusCacheSubmitUnbindAndOfflineDegradation`、`TestSubmitValidationRejectsBadInputBeforeNetwork`、`TestSubmitBlocksAllMAFBFormats`（`internal/feedback/service_test.go`）、`TestSanitizeFeedbackCodeAllChannels`、`TestSanitizeFeedbackCodeUnderscoreAndSymbolConcatenation`（`internal/diagnostics/diagnostics_test.go`）、`TestStripPNGMetadataPreservesPixelsAndDropsPrivacyChunks`、`TestStripJPEGMetadataDropsAPP1APP13COMAndPreservesImage`、`TestStripStaticWebPStripsEXIFXMPAndClearsVP8XBits`、`TestSanitizeImageRejectsForbiddenFormatsAnimationAndBounds`（`internal/feedback/image_test.go`）、`TestCompressDiagnosticsBundleSanitizesAndHashes`（`internal/feedback/diagnostics_test.go`）、`TestFeedbackAdminEndpointsLifecycleSecurityAndConcurrency`（`internal/httpserver/feedback_admin_test.go`）、`TestInvariantsFeedbackAndIngestGates`（`internal/httpserver/invariants_gate_test.go`）、`scripts/invariants-gate.test.cjs`、`scripts/v42-ui.test.cjs`。

### 5.7 外部入库离线微刮削让位契约与 Bangumi `1010` 版本关系隔离
- **隐藏假设**：
  - **微刮削零抢占**：`extmeta.Manager.ScrapeSeriesIDsOffline` 仅对增量入库系列执行纯离线（`allowOnline = false`）微刮削，**不写 `bangumi_scrape_runs`**；当管理员触发 `StartMultiScrape` 时，正在运行的微刮削必须主动让位并将未处理系列回队等待后续恢复，**零 `ErrBusy`**。
  - **Bangumi `relation_type=1010`（不同版本）严格隔离**：`relation_type=1010` 严格隔离在 `SeriesBookRelations.Versions` 中，**永不进入 `automaticBookRelations`（`isSupplementRelation(1010) == false`）**；普通系列自动单册匹配绝不触碰 `1010`，仅在显式高规格版本上下文（如完全版/爱藏版等）时才按条件穿透 `Versions`。
- **易冲突改动**：让 `ScrapeSeriesIDsOffline` 占用管理员批量刮削互斥锁或向 `bangumi_scrape_runs` 写记录；或把 `1010` 加入 `automaticBookRelations` / 放开 `isSupplementRelation(1010)`。
- **破坏后果**：外部增量入库期间管理员手动启动多源刮削被 `ErrBusy` 阻塞或任务页被微任务记录刷屏；普通单行本作品被误匹配到完全版/新装版等不同版本的卷目与封面。
- **守卫单测**：`TestIngestMicroScrapeOfflineProtectsManualAndAlignsNewVolumeWithoutScrapeRuns`、`TestIngestMicroScrapeQueuesDuringActiveManualScrapeAndResumes`、`TestIngestMicroScrapeYieldsImmediatelyToStartMultiScrapeWithoutErrBusy`、`TestIngestMicroScrapeBoundedCapAndCloseSafety`（`internal/extmeta/manager_ingest_scrape_test.go`）、`TestArchiveBookRelationsIsolatesVersion1010FromAutomaticRelated`（`internal/bangumi/book_relations_test.go`）、`TestMatchBooksToSeriesRelationsMixed1003AndConditional1010And2AGuardrail`（`internal/bangumi/volume_match_test.go`）、`TestTankobonBackfillV5PassesSeriesContextForEdition1010AndProtectsManual`（`internal/bangumi/tankobon_backfill_test.go`）。

---

## 6. 前端模块化、阅读器与 Android 桥接契约

### 6.1 模块化 `static/ui/src/*.js` 双层行数契约、老旧 WebView（Chrome 80+）兼容与条件面板边界
- **隐藏假设**：
  - 书架与管理后台 SPA 拆分为按字典序拼接的 6~8 个 `internal/httpserver/static/ui/src/*.js` 模块（服务端仅在 `src/` 缺失时保留旧回退逻辑），实行双层行数契约——架构硬上限单文件 `<= 3500` 行，模块均衡门禁单文件严格保持 `1200..3000` 行，且仓库内不允许重新提交单体 `static/ui/app.js`。
  - **JS 语法与老内核防白屏**：SPA（`static/ui/src/*.js`）与电纸书壳（`static/eink/eink.js`）源码**严禁直接调用未降级的 `Object.hasOwn`、`Object.groupBy` 与 `AbortSignal.any`**，且 SPA 源码**严禁使用 ES2021 逻辑赋值运算符（`??=` / `||=` / `&&=`）**以保障 Chrome 80+ / 老旧 Android WebView 零 `SyntaxError`；Android 注入脚本 `android/app/src/main/assets/reader-return.js` 必须保持纯 ES5 语法（无 `const`/`let`/`=>`/`?.`/`??`）。
  - **CSS 兼容与双主题红线**：`internal/httpserver/static/ui/app.css` 严禁裸写未受 `@supports` 保护的 `:where(`、`:has(` 与 `color-mix(`，严禁将 `:hover` 与 `:focus-visible` 合并在同一逗号选择器列表中（Chrome < 86 会整条丢弃），`.field input:not(...):focus` 聚焦边框规则必须保持不低于基础 `.field input:not(...)` 规则的特异性以防失焦高亮丢失，`.app-root` 仅声明 `overflow-x: clip;` 且**严禁**声明 `overflow-x: hidden;`（Chrome 80–89 不支持 `clip` 会退回 `hidden` 使 `overflow-y` 计算为 `auto` 并破坏 `.topbar`/`.jobs-subnav` 的 `position: sticky`），改为通过 `@supports not (overflow-x: clip) { body { overflow-x: hidden; } }` 保护老浏览器防横向溢出，物理四边/物理内外边距替代 `inset` 与逻辑属性，`100dvh`/`aspect-ratio` 须提供 Chrome 80 安全回退（flex 子项 `.org-header-cover` 使用固定 `height` 严禁 `padding-top: 150%`），且 `.cover-warming-frame,` 之后严禁出现任何 `#hex` / `rgb(` / `rgba(` 硬编码色值；Android `MainActivity`（`android/app/src/main/java/io/github/xjogger/fakekomga115/MainActivity.java`）在已探测到 Chromium `>= 80` 时收到来自 `/ui/app.js` 的 `SyntaxError` 须先经 `verifySpaAppMountedAfterSyntaxError` 验证 SPA 挂载状态再决定是否弹窗，且用户点击「仍尝试继续打开」置位的 `legacyWebViewBypassed` 在全部 `SyntaxError` 分支生效、不随常规整页导航清空，并经 `onSaveInstanceState` / `onCreate`（`STATE_LEGACY_WEBVIEW_BYPASSED`）跨 Activity 配置变更与进程重建保持。
  - **条件渲染外部入库面板**：管理后台任务页（`renderAdminJobs`）仅在 `/admin/api/ingest-logs` 返回非空数组时才渲染第 7 个跳转胶囊与 `#job-sec-ingest` 卡片；无外部入库记录时必须零渲染，保持原有 6 分区结构不变，且书库设置页严禁增加外部入库配置 UI。
- **易冲突改动**：把新页面/设置项无节制堆进单个已接近 3000 行的模块突破均衡门禁或 `3500` 行硬上限；直接生成并提交 `internal/httpserver/static/ui/app.js`；在 SPA / `/eink` 中使用 `??=` / `||=` / `&&=` 或 `Object.hasOwn` / `Object.groupBy` / `AbortSignal.any`；在 `reader-return.js` 引入 ES6+ 语法；在 `app.css` 裸写 `:where()`/`:has()`/`color-mix()`、在 `.app-root` 写入 `overflow-x: hidden;` 或删除 `@supports not (overflow-x: clip)` 下的 `body { overflow-x: hidden; }` 回退、把 `:hover, :focus-visible` 混写在同一选择器列表或在 `.cover-warming-frame,` 后硬编码色值；移除 `MainActivity.onSaveInstanceState` 对 `legacyWebViewBypassed` 的持久化；或在 `ingestLogs` 为空时仍渲染空 `#job-sec-ingest`。
- **破坏后果**：恢复巨型单体文件导致审查困难与打包漂移；老旧 Android 8~11 / 国产平板 WebView（Chrome 80–89）启动即 `SyntaxError` 白屏、表单/卡片样式整条被丢弃、横屏/配置变更重建后重复弹出老内核拦截页、页面出现横向滚动条或吸顶栏 `position: sticky` 失效、IACVT 透明塌陷或封面比例错乱；普通用户在未接入自动化入库时后台任务页平白多出空面板且破坏既有 6 分区断言。
- **守卫单测**：`TestInvariantSourceChokePoints`（`internal/httpserver/invariants_gate_test.go`）、`scripts/ui-bundle.cjs --check`、`scripts/invariants-gate.test.cjs`、`scripts/v40-w2b-ui.test.cjs`、`scripts/v42-ui.test.cjs`、`ReaderReturnScriptTest`、`WebViewCompatTest`、`WebViewCompatUiTest`（含 `legacyWebViewBypassPersistsAcrossActivitySaveAndRestore`，`android/app/src/test/.../`）。

### 6.2 后台轮询必须统一绑定 `routeSeq` 与 `pollInFlight`
- **隐藏假设**：所有定时轮询（任务进度、更新横幅、Agent 授权、自更新、监听端口热切换跳转探测）均通过 `schedulePoll` / `stopPolling` 统一管理，携带当前 `routeSeq` 与 `pollInFlight` 互斥标记，且只在存在活跃任务与页面前台可见时触发。
- **易冲突改动**：在具体页面直接写裸 `setInterval` / `setTimeout`，或在 `visibilitychange` 回调里不检查 `pollInFlight` 与 `routeSeq` 直接发请求。
- **破坏后果**：快速切换路由或息屏亮屏后产生僵尸轮询、并发请求叠加，旧路由响应晚到把新页面状态覆写错乱。
- **守卫单测**：`scripts/v40-w2b-ui.test.cjs`（`P1-C1` 轮询用例）。

### 6.3 阅读器与 Android 同页下载 `singleflight` 复用且裁白边走 `useReaderPageURL`
- **隐藏假设**：网页阅读器 `RequestManager`（`web/reader/host/ImageSingleflight.ts`）与 Android `ReaderPageStore` 对同一页的并发加载/预取复用单次 HTTP 下载（且预取取消不打断正在展示页的请求，`LAZY` 下载任务通过 `invokeOnCompletion` 保证未启动即被取消时也能唤醒等待方不挂起）；移动端裁白边链路必须经 `useReaderPageURL` 解析最终 URL。
- **易冲突改动**：裁白边渲染器直接 `fetch(originalSrc)` 绕过 `useReaderPageURL` 或独立发二次下载，或在 Android `ReaderPageStore` 中按调用方生命周期直接取消共享下载流、遗漏未启动 `LAZY` 任务的完成兜底。
- **破坏后果**：手机端单页出现 2× 重复流量或绕过 `low_bw=1` 省流，快速翻页时预取取消误杀当前可视页加载，或 `evict()`/`close()` 取消未启动 `LAZY` 协程导致 `await()` 永久挂起。
- **守卫单测**：`web/reader/progress.e2e.py`（`mobile_autocrop_singleflight_and_low_bw_cache_isolation`）、`ReaderPageStoreHttpDeduplicationTest`、`ReaderPageStoreTest`（`android/app/src/test/.../`）。

### 6.4 Android `WebResourceResponse` 严禁传入 `300..399` 状态码且条件缓存严守账号与 `no-store` 隔离
- **隐藏假设**：Android `WebViewClient.shouldInterceptRequest` 构造的 `WebResourceResponse` 若直接传入 `304` 会触发 Chromium 异常/白屏；本机或非版本化资源由 `OriginWebRequests` 持内存条件缓存发送 `If-None-Match` 并将服务端 `304` 透明还原为完整 `200` 响应；凡本地 owner 变更或共享 owner 版本号变化（含 `syncRemoteCacheOwner()` 先行触发）均无条件清空 `revalidationCache`，且收到 `200 no-store` 或无校验头响应时主动驱逐旧条目。
- **易冲突改动**：直接把 OkHttp 的 `304 Not Modified` 状态码与空响应体透传给 `WebResourceResponse`，或忽略 `sharedOwnerVersion` 变化与 `no-store` 旧条目驱逐。
- **破坏后果**：Android 壳内书架页面、CSS/JS 或封面在刷新/重验证后白屏或裂图，或跨号重登/降级占位响应后继续复发旧校验头。
- **守卫单测**：`OriginWebRequestsTest`（`android/app/src/test/.../shell/OriginWebRequestsTest.java`）。

### 6.5 `NativeReaderActivity` 保留 `uiMode|smallestScreenSize` 且离线进度按 `(origin, userId)` 隔离与单飞重放
- **隐藏假设**：`AndroidManifest.xml` 中 `NativeReaderActivity` 声明 `android:configChanges` 必须包含 `uiMode` 与 `smallestScreenSize`，避免系统暗亮切换或分屏销毁重建 Activity 丢失页流；离线阅读进度在 `ReaderProgress` 中按 `(origin, userId)` 独立持久化队列并带单调序号头，且 `ReaderProgressReplayer.replayIfPending` 按 `(originKey, userId)` 合并在途重放任务。
- **易冲突改动**：删减 `configChanges` 中的 `uiMode` / `smallestScreenSize`，把离线进度队列存成全局单 key，或移除在途重放合并导致 `onResume`/`onPageFinished`/`NetworkCallback` 并发重放。
- **破坏后果**：切换系统夜间模式或折叠屏展开时阅读器闪退重开；切号或切服务器后串写进度；或并发重复发送同一批 `PATCH` 与 `mangaalpha:reader-return` 事件。
- **守卫单测**：`NativeReaderLifecycleTest`、`ReaderProgressTest`（`android/app/src/test/.../`）。

### 6.6 `reader-return.js` 在新版 SPA 注册原生钩子时必须自动让位
- **隐藏假设**：新版网页 SPA 在 `90-cover-loader-and-init.js` 注册 `window.__mangaalphaOnReaderReturn` 接管从阅读器返回时的静默进度与在读区刷新；Android 注入脚本 `reader-return.js` 启动及刷新前检测该钩子存在即立即让位（仅服务未升级的旧服务端）。
- **易冲突改动**：重命名或删除 `window.__mangaalphaOnReaderReturn`，或移除 `reader-return.js` 中的 `hasNativeReaderReturnHandler()` 判断。
- **破坏后果**：从 Android 原生阅读器返回书架首页时，原生脚本与 SPA 同步钩子双跑发两遍请求甚至互相覆盖 DOM。
- **守卫单测**：`ReaderReturnScriptTest`（`android/app/src/test/.../ReaderReturnScriptTest.java`）、`scripts/invariants-gate.test.cjs`。

### 6.7 漫画滤镜烘焙缓存键、单 WebGL2 上下文、移动兼容与省流缓存失效
- **隐藏假设**：
  - 页图滤镜烘焙结果的浏览器缓存键严格为 `(inputSrc, filterSignature, targetWidth, targetHeight)`；`filterSignature` 只包含会改变像素的 `mangaFilter` 子模块与基础 CSS（`brightness/contrast/saturate/hue/sepia/grayscale/invert`）**启用值**，`rgba` 仅是 DOM 覆盖层，必须排除，禁用中的子模块也不得进入签名。LRU 上限为 `120`，淘汰/清空时必须释放未被 pin 的 `URL.revokeObjectURL`（pinned 项延迟到 `unpinUrl` 归零且不再缓存）。
  - 进程内只允许存在一个离屏 WebGL2 上下文（`web/reader/host/WebGLFilterRenderer.ts`），所有烘焙请求进入串行优先级队列；超过 `MAX_TEXTURE_SIZE` 安全上限（`min(max, 2048)`）时按目标空间分块，`maxCoreWidth`/`maxCoreHeight` 必须严格计入 `2 * padTarget * scale` 与插值支撑/重叠余量，保证任意下采样倍率（`scale <= 8` 及 `8.0004` 边界）与最大锐化半径（`sharpenRadius <= 6px`）组合下所有边缘与内部 tile 的 `regionWidth / regionHeight <= 2048` 绝不中途回退 CPU，分块循环开始前须先按 `fitsTileLimit` 预判极端缩放（如 `prepareSource` 预缩失败致 `scale >= 57`）直接提前回落 Canvas2D 避免中途浪费 GPU 切块，且 `renderTile` 异常路径必须以 `try / finally` 兜底回收纹理与帧缓冲；启用 USM 锐化时目标侧重叠必须至少为 `sharpenRadius + 1`（半径可达 6px），否则跨 tile 卷积边缘会丢失。临时 2D Canvas 释放必须通过 `releaseCanvas` 将宽高归零并及时解除引用；WebGL2 `contextLost` 最多允许 **6 次** 瞬态恢复重试后再永久降级到 Canvas2D，避免浏览器短暂回收上下文导致整场阅读永久失去 GPU 加速；Canvas2D 降级必须实现与 GPU 同 sigma 的可分离高斯去网、**1D 可分离 USM（`applyCpuUnsharpMask`，响应 `AbortSignal`）** 与按 alpha 加权的透明边缘保护。GLSL 空间卷积（缩放、去网、锐化）统一使用预乘 alpha 采样并安全反预乘，不透明像素必须与旧实现逐通道一致；WebP 编码质量固定 `0.96`。`ReaderImageFilterService` 在 `URL.createObjectURL` 后的每一个 `await` 点（包括 `decoded.decode()`）若检测到 `bake.cancelled` 必须立即 `URL.revokeObjectURL`，严禁滞留孤儿 `blob:` URL。
  - 取图必须复用 `requestManager.requestImage`（`ImageSingleflight`），最终 URL 必须经 `useReaderPageURL`；`blob:`/`data:` 源仅允许本地 `Image` 解码，严禁绕过省流与 `?u=<userId>` 缓存隔离。`KomgaHostBridge.subscribeLowBandwidthInvalidation` 触发时必须同时清空全部烘焙缓存并中止在途烘焙。
  - 烘焙目标尺寸一律受 `MAX_TARGET_DIMENSION = 8192` 与 `MAX_TARGET_PIXELS = 32_000_000` 约束，DPR 上限提升至 **`3.0`** 并保持精确整数纵横比（防止 3x 旗舰手机二次缩放发虚）：即使 `antiMoire.enabled === false` 也先以 `sourceWidth × sourceHeight` 为起点再套用维度/像素上限（防止 1200×60000 长条仅开色阶时 OOM）。CSS 布局严格对齐上游 `getReaderImageStyling` / `shouldApplyReaderWidth`：`readerWidth` 仅在 `enabled && (WIDTH || SCREEN)` 时生效且不被 `shouldStretchPage` 覆盖，双页槽位宽度减半，纵向连续模式同样遵守 `WIDTH/HEIGHT/SCREEN/ORIGINAL`。`!shouldStretchPage` 或 `dotKeep` 时目标尺寸经 `roundTo8` 后必须再次夹紧到 `sourceWidth/sourceHeight` 以内（源小于 8px 时保留 `max(1, source)`）。
  - 烘焙 blob URL 使用 `pinnedUrls` 引用计数：当前 `<img>` 正在展示的 `blob:` 计入 pin，LRU 淘汰必须跳过 pinned 项；`clearReaderImageFilterCache`（省流切换）只标记逐出，待组件切换 `src` 并 `unpinUrl` 归零后才 `URL.revokeObjectURL`，避免长条漫滚动时吊销屏幕内图像。首次烘焙未就绪或失败期间必须保留基础 CSS `brightness/contrast/saturate/hue/sepia/grayscale/invert`，仅当 `bakedSrc` 真实存在时才关闭 CSS filter；失败路径最多短退避重试 2 次。翻页切换新图时以 **`0ms`** 立即进入烘焙（同页拖动滑块保留 `75ms` 防抖）；双指缩放 **`>= 1.15`** 且处于无变色滤镜阶段时自动回切高分辨率原图并避免重复视口触发。
  - 色彩公式必须与 NeeView `HsvEffect.fx` / `ColorSelectEffect.fx` 在 GPU 与 CPU 两端逐通道一致：HSV 正向调节为 `hsv.y + (1-hsv.y)*saturation*hsv.y` 与 `hsv.z + (1-hsv.z)*value*hsv.z`（负值仍 `hsv*(1+s)`）；`colorSelect.curve` 持久化为 `1..20`（默认 10）表示 `0.01..0.20`，两端必须除以 `100.0`；GLSL 的色相旋转必须按 CPU 行向量做 `dot(c, row)`，禁止直接以行主序填充 `mat3`（那会变成 `M^T`）。双端共享黄金向量基线落盘于 `tests/fixtures/manga-filter-golden.json`，由 `scripts/export-filter-golden.cjs --check` 门禁校验与 `ReaderFilterTypes.ts` / `WebGLFilterRenderer.ts` 参考实现零漂移，任何公式、预设或默认参数调整必须同步更新黄金向量并通过 Web + C++ 宿主机双端对拍（详见 §6.10）。
  - `customFilter`（含 `mangaFilter`）已迁入 `IReaderSettingsManga` 的按系列作用域：窗口快速开关与滤镜面板默认写当前系列，只有显式「设为全局默认」才写全局元数据，「恢复跟随全局」删除系列键后回落到全局默认；全局设置页只是默认值编辑器，不得把系列改动隐式提升为全局。
  - 网页阅读器兼容契约：`web/reader/host/reader-compat-polyfill.js` 必须保持严格 **`< 1.8 KB`**，由 `apply-host.py` 同步内联至 `index.html` `<head>` 先于任何 ES 模块执行，所有挂载到原型/构造函数上的 ES2023/ES2024 垫片均须不可枚举（零 `for..in` 污染，不注入 `Map.groupBy`）；Vite 构建目标固定为 `['es2022', 'chrome95', 'safari15.4']`，且 `KomgaHostBridge.ts` 禁止直调 `Object.hasOwn`。
- **易冲突改动**：把 `rgba` 或未启用参数放入缓存键导致无意义重烘焙/命中错误缓存；为每页/每次渲染新建 WebGL 上下文；分块渲染不做重叠裁切；遗漏 `releaseCanvas` 归零、将 `contextLost` 重试改回 1~2 次或退回 O(r²) 2D USM；把翻页烘焙纳入滑块防抖或在双指放大后仍展示低分辨率去网图；滤镜取图直接 `fetch(originalSrc)` 绕过 `useReaderPageURL`/`ImageSingleflight`；省流切换后只换 URL 而不清缓存与在途请求；在仍有 `<img>` 展示时直接 `revokeObjectURL`；改动滤镜公式或预设后不运行 `scripts/export-filter-golden.cjs --write/--check` 致 Web/Android 黄金向量漂移；将阅读器兼容垫片移出 `<head>`、突破 `1.8 KB` 或使用可枚举赋值污染原型。
- **破坏后果**：拖动滑块产生缓存风暴或显示旧滤镜像素；GPU 上下文耗尽或被短暂回收后永久回退 CPU；3x 旗舰屏二次缩放发虚或双指放大糊图；临时 Canvas 堆积 OOM；分块接缝出现亮线/错位；翻页卡顿或双倍流量、`low_bw=1` 后仍显示高流量旧图；长条漫滚动时当前页 blob 被吊销成裂图；Web 与 Android 同参数滤镜渲染结果分化漂移；旧版 Chromium 115 / WebView 启动即白屏。
- **守卫单测**：`scripts/export-filter-golden.cjs --check`、`scripts/reader-filter.test.cjs`（Level 公式、`sanitizeMangaFilter` 边界、`hasActiveAdvancedFilter` 快路径、签名稳定性、预设合法性、`computeTargetFilterSize` 全模式矩阵与 3x DPR/8192/32M 预算、HSV/ColorSelect/色相矩阵对拍、黄金向量零漂移对拍、GLSL 预乘与锐化 overlap 静态门禁、0ms 翻页 vs 75ms 滑块防抖、双指缩放 `>= 1.15` 原图回切、`releaseCanvas` 归零、WebGL2 `contextLost` 6 次自愈、1D 可分离 USM 与 `AbortSignal`、`< 1.8 KB` 内联 `<head>` Polyfill 与无 `for..in` 污染校验）、`scripts/invariants-gate.test.cjs`（静态校验 `ReaderImageFilterService.ts` 复用 `requestManager.requestImage` 与 `subscribeLowBandwidthInvalidation`，禁止绕过页图 URL 的裸 `fetch('/api/v1/books/`、校验 `tests/fixtures/manga-filter-golden.json` 与 `export-filter-golden.cjs` 导出契约，以及禁止 SPA/`eink.js` 直调未降级 ES2022+ 静态 API）、`web/reader/progress.e2e.py`（`manga_filters_moire_levels_and_per_series_scope`）。

### 6.8 Android Shizuku 外部更新安装器、掌阅水波纹加固与墨水屏硬件探测三端契约
- **隐藏假设**：
  - **Shizuku / 第三方外部更新安装器**：`android/app/src/main/res/xml/file_paths.xml` 必须保留 `<cache-path name="updates" path="updates/" />` 供 `FileProvider` 授权 `ACTION_VIEW` + `ClipData` + `FLAG_GRANT_READ_URI_PERMISSION`；最近移交给外部安装器的活跃 APK 路径与时间戳经 `UpdateInstaller` 持久化在 6 小时安全窗口内，启动与下载前仅清理早于 6 小时的陈旧无关 `.apk` 且**严禁提前删除活跃安装 APK 或同名已校验 APK**（保护外部安装器异步读取与 Go 端 `downloadVerifiedUpdate` / `GitHubApkUpdater` SHA-256 零重下复用）；下载完成处于后台（`!activityResumed`）时暂存 `pendingInstallApk` 并在 `onResume()` 自动延后拉起，避免 Android 10+ 拦截后台 `startActivity` 卡死；非系统处理器区分已知专用/Shizuku 安装器（如 `installer`/`shizuku`/`dhizuku`/`sai`/`installwithoptions`/`apkinstaller`/`rinstall`）与通用文件管理器（如 MT 管理器、ZArchiver），仅在设为系统默认或命中已知专用安装器时标「（推荐）」并跳过未知来源权限预检。
  - **掌阅 SmartOS 水波纹翻页加固**：`SmartOsWaterRipple.send` 发送主命令 `next-effect-type ...` 后追加 `epdc-force-next-post-mode 1000063` 防止连续翻页退化，且该补强命令必须包裹在**独立 `runCatching`** 中容错，绝不影响主命令成功或旧固件兼容。
  - **墨水屏硬件探测上报（免 ADB / 免 Root）**：Android 侧 `EinkDeviceProbe` 实行真白名单 + 敏感黑名单双过滤（拦截 `device_name`/`android_id`/`bluetooth_name`/`http_proxy`/`wifi_*`/`serial*` 等隐私键与 `/data/app/` 路径），跨端脱敏禁止破坏服务端 `SanitizeText` 的 `\b` IPv4 正则——`RE_FOUR_PART_NUM` 采用 `(?<![0-9.])` 与 `(?![0-9.])` 边界使下划线/字母紧贴的 IPv4（如 `host_100.64.0.10:25600`）也能准确脱敏，凡带 `:port`、RFC1918、完整 `127.0.0.0/8`、Tailscale/CGNAT（`100.64.0.0/10`）、链路本地（`169.254.0.0/16`）或通用属性中的合法 4 段 IPv4 字面量一律直接脱敏，仅对明确固件构建号上下文（`allowVersionEscape = true`）才前置 `v` 保留版本号并保护既有 `v1.2.3.4` 固件版本不被二次处理，同时确保 `uid=`/`token=`/`session=`/`cookie=` 等凭据键值严格脱敏；扫描系统 APK/JAR 统一采用 `ZipFile` 随机访问（仅打开匹配 `.dex` / `AndroidManifest.xml` / 关联 `lib/*.so` 条目，不顺带解压跳过条目，受 `16 MiB` 单文件与 `8s` 总预算约束），逐文件与逐条目包裹 `runCatching` 捕获 `Throwable`，遇畸形/非 UTF-8 条目仅记 `skipped_err` 绝不令整份报告失败；`collectServiceGetters` 每次反射调用前检查 `SystemClock.elapsedRealtime() >= deadlineMs`，`getprop` 进程挂异步 watchdog（`<= 1500ms` 或剩余预算）强制 `destroyForcibly()` 解除 `readLine()` 阻塞；三端容量严格对齐——**客户端上报体 `<= 56 KiB` UTF-8、HTTP `POST /api/v1/eink/probe` 请求体 `<= 64 KiB`、服务端持久化单条 `<= 56 KiB`・总文件 `<= 192 KiB`（最多保留 3 台设备）**。
- **易冲突改动**：删除 `file_paths.xml` 的 `updates/` 条目；在下载前调用 `cleanupStaleApks(..., 0L)` 清空更新目录或重进 Activity 时删掉在途 APK；后台下载完成后不检 `activityResumed` 直接 `startActivity` / `AlertDialog.show()`；把文件管理器误标「（推荐）」并绕过未知来源预检；将 `epdc-force-next-post-mode 1000063` 与主命令合并进同一异常块；在 `EinkDeviceProbe` 放宽白名单、退回 `ZipInputStream` 顺序解压、移除逐条目 `runCatching` / `deadlineMs` / `getprop` watchdog，或破坏客户端 `56 KiB` / HTTP `64 KiB` / 服务端 `56 KiB` 单条・`192 KiB` 总容量三端对齐。
- **破坏后果**：`FileProvider.getUriForFile` 抛异常退化至系统会话；InstallerX 异步读包失败或取消重试时整包重复耗流下载；切后台下载完卡死在「正在调用安装器…」；无专用安装器用户被文件管理器绕过未知来源权限预检；掌阅旧固件水波纹失效；探测报告泄露隐私、大 APK/畸形 ZIP/卡死 `getprop` 触发 OOM/崩溃/阻塞，或高价值二进制符号被服务端单条上限腰斩。
- **守卫单测**：`UpdateInstallerTest`（`android/app/src/test/java/io/github/xjogger/fakekomga115/updater/UpdateInstallerTest.java`）、`SmartOsWaterRippleTest`、`EinkWaterRippleTest`（`android/app/src/test/java/io/github/xjogger/fakekomga115/reader/ui/`）、`EinkDeviceProbeTest`（`android/app/src/test/java/io/github/xjogger/fakekomga115/shell/EinkDeviceProbeTest.kt`）、`TestSanitizeMultilineTextRedactsAndPreservesNewlines`、`TestRecorderEinkProbeRotationExportAndClear`（`internal/diagnostics/eink_probe_test.go`）、`TestPostEinkProbeAuthCSRFSizeLimitAndExport`（`internal/httpserver/eink_probe_test.go`）、`scripts/invariants-gate.test.cjs`。

### 6.9 网页阅读器漫画气泡点选放大复用已显示位图、队列调度与无侵入交互边界
- **隐藏假设**：
  - 气泡识别与放大只读取阅读器已经展示的 `<img data-reader-page-image="true">` 解码像素（经 `canvas.drawImage` 取 `getImageData`），严禁二次 `fetch(`、`XMLHttpRequest`、`requestManager.requestImage`、`useReaderPageURL` 或 `URL.createObjectURL` 拉取页图，也不得触发归档解包/转码；画布被污染（cross-origin tainted）时直接放弃该次放大，不得追加网络请求。
  - **按图独立 `generation`、同 `token` 在途复用与 Worker 优先级串行队列（`web/reader/host/BubbleDetectionService.ts`）**：全页与局部检测经 `new Worker(new URL('./BubbleDetectorWorker.ts', import.meta.url), { type: 'module' })` 的独立模块 Worker 执行（禁用 `?worker&inline`），以 `imageGenerations`（`WeakMap<HTMLImageElement, number>`）按图维护独立代数、`inFlightDetections`（`WeakMap<HTMLImageElement, InFlightImageDetection>`）按 `(img, token)` 复用在途全页检测 Promise（同图同 `sourceToken` 重入时直接复用，若新请求优先级更高如 `'high'` 而原任务仍在队尾为 `'low'` 则就地提升优先级且**严禁**终止正在跑同 `token` 的活动 Worker，仅 `sourceToken` 变更或显式 `cancelBubbleDetection` 时才抢占终止旧任务）并配 `cancelEpoch` 全局取消纪元，所有请求进入 `workerQueue` 优先级串行调度（`high` 插队到 `low` 前）；取消、中止或被同图新 `token` 抢占时统一抛出专用 `BubbleSupersededError`，**严禁**对取消/抢占异常回落主线程同步 CV（`detectInMainThread` / `detectLocalSeed`），仅在 Worker 真正崩溃/超时/不可用且任务未过期时才回退到同一 `<img>` 的同步重读（仍零联网）。
  - **几何映射、边框距离容差与弹窗尺寸预算（`web/reader/host/BubbleGeometry.ts`）**：`parsePositionComponent` / `computeImageContentRect` 区分绝对 `px` 偏移（`pxOffset`）与剩余信箱比例（`ratio`），`findBubbleAt` 以点击点到气泡矩形边框的最短欧氏距离判定容差命中（防止大号气泡因中心距过远漏选）；弹窗尺寸严格由 `computePopupScale` 决定，必须扣除 `reservedLeft + margin * 2`（与 `choosePopupPlacement` 对齐，防桌面侧边栏场景溢出或裁切底栏），`footerHeight` 固定 `40`（底栏 `mt: '4px' + height: 36`），卡片 `gap: 0`，画布外层固定 `flex: '0 0 auto'` 且宽高等于 `contentWidth/contentHeight`，极小气泡在 `minCardWidth: 176` 下只扩展卡片宽度、不拉伸位图；视口预算优先取 `window.visualViewport.width/height`，`placement` 在视觉视口坐标系夹紧后再加回 `offsetLeft/offsetTop`。
  - **禁用态零监听与 Worker 释放、无侵入交互（`web/reader/host/ReaderBubbleMagnifier.tsx`）**：当 `!settings.enabled && !hasPopup` 时严禁注册 `scroll`/`resize`/`visualViewport` 监听，关闭功能或组件卸载时必须调用 `cancelBubbleDetection()` 终止并释放 Worker；点击仅通过 `consumeBubbleClick` 谓词接管，长按/右键只调用 `suppressBubbleClickFor` 与 `suppressBubbleSwipeFor`（后者统一转发到 `suppressReaderSwipeFor`），`Escape` / `ArrowLeft` / `ArrowRight` / 关闭按钮必须 `stopPropagation`，弹窗打开期间禁用阅读器热键作用域；不得在 `ReaderBubbleMagnifier.tsx` 中重复直接调用 `suppressReaderSwipeFor`。
  - 自定义检测器只能通过 `registerBubbleDetectorProvider` 注册/注销，注销后必须回落到内置 `'classic-cv'`；来源令牌（`getBubbleDetectorSourceToken`）优先读取最新 `src` 属性防旧 `currentSrc` 滞留，格式为 `<detector.id>@<detector.version>|<currentSrc>|<naturalW>x<naturalH>|<readerPageSrc>`，切换检测器或页图 src 必须使缓存失效。`scripts/build-reader.sh` 校验宿主 Python `>= 3.8`，`web/reader/progress.e2e.py` 构造合成 EPUB 时保留 `<?xml version="1.0" encoding="UTF-8"?>` 头确保严格 XML 解析一致。
- **易冲突改动**：为放大/描边功能新增页图 `fetch` 或对象 URL；把 Worker 改成内联 `?worker&inline`、退回全局单 `generation` 令双页互相打断，或在 `BubbleSupersededError`/取消分支回落主线程同步 CV；把 `computePopupScale` 漏扣 `reservedLeft + 2*margin` 或把 `findBubbleAt` 改回中心距；在禁用态常驻 `scroll`/`resize` 监听或关闭后不释放 Worker；把 `footerHeight` 与卡片 `gap` 改回不一致的数值导致画布被 flex 拉伸；移除 `data-reader-page-image` 标记、`consumeBubbleClick` 桥接或 swipe 抑制钩子；把 `bubbleMagnifier` 写入 `GLOBAL_READER_SETTING_OBJECT` 使其泄漏到全局默认。
- **破坏后果**：打开气泡放大就让移动端单页产生 2× 流量、绕过 `?u=<userId>` 缓存隔离甚至触发归档整包解包；双页同时预扫互相打断并把被取消任务回落主线程导致卡死；禁用功能仍持续消耗滚动/内存开销；桌面侧边栏展开时弹窗溢出裁切底栏、大号气泡边缘点不中或弹窗宽高比失真；长按后误触发翻页、双跑点击或热键穿透到阅读器。
- **守卫单测**：`scripts/bubble-detector.test.cjs`（自动缩放 `1.95` 回归、`minCardWidth: 176` + `footerHeight: 40`、`computePopupScale` 扣除 `reservedLeft + 2*margin`、`parsePositionComponent` 像素偏移 vs 比例、`findBubbleAt` 边框最短距离容差、`planBubbleBands(480, 120000) <= 64`、按图独立 `generation` + Worker 优先级队列 + 取消/抢占不回落主线程、`getBubbleDetectorSourceToken` 优先 `src` 属性、provider 注册/注销回落）、`scripts/invariants-gate.test.cjs`（9 个气泡模块均在 `apply-host.py` 复制清单、模块内禁止 `fetch(`/`XMLHttpRequest`/`requestManager.requestImage`/`useReaderPageURL`/`URL.createObjectURL`/裸页图 URL、Worker 构造与禁用 `?worker&inline`、`BubbleDetectionService.ts` 按图 `WeakMap` 与专用取消错误类禁止取消回落 `detectInMainThread`、`APP_METADATA`/`convertSettingsToMetadata`/`consumeBubbleClick`/`data-reader-page-image` 注册、`GLOBAL_READER_SETTING_OBJECT` 补丁块不含 `bubbleMagnifier`、默认关闭、`suppressReaderSwipeFor` 钩子与键盘 `stopPropagation`）。

### 6.10 漫画双端防撞网与 NeeView 全套滤镜三层正交架构、AGSL/NEON LUT 双轨与黄金向量对拍
- **隐藏假设**：
  - **Layer 1 空间层（`spatialBase`）**：Android 空间防撞网引擎（`android/app/src/main/jni/spatial_filter_core.{h,cpp}`、`core_arena.h`、`manga_resample_jni.cpp` 与 `PageResampler.kt`）保持 100% 纯 C++17 零 STL（`android/app/src/main/jni/Application.mk` 严格维持 `APP_STL := none`，`Android.mk` 仅构建单一 `libmangaresample.so` 并启用 `-fno-exceptions -fno-rtti` 与 `-Wl,-z,max-page-size=16384 -Wl,-z,common-page-size=16384` 16KB 页对齐），核心源码严禁 `#include <vector>`/`<string>`/`<algorithm>`/`<jni.h>`/`<android/` 以保证宿主机可独立编译。单次 3-pass 流式管线（预乘高斯去网 -> 6 核可分离重采样 + `dotKeep` -> 目标空间 BT.709 USM 锐化）通过环形行缓冲与超宽列分带将额外堆内存严格限制在 **`< 2 MB`**（`kSpatialMaxScratchBytes = 1800 KiB`），并发经 `standardSemaphore(2)` / `einkSemaphore(1)`（`2/1`）限流，每 16 行响应共享直连 `ByteBuffer` 协作取消；条漫分条解码（`WebtoonViewer.kt`）经 `PageResampler.computeSourceHaloRows` 同步扩充源空间去网 + 重采样核 + 目标空间 USM 上下 halo 并在输出裁除，彻底消除条漫分块接缝；`PagerViewer` 持久化未调色 `spatialBase`（由 `RetainedBitmap` 托管），拖动色彩滑块仅刷新 Layer 2 而绝不重跑空间重采样。
  - **Layer 2 实时色彩层（AGSL / NEON LUT 双轨）**：严格按 `Level -> HSV -> ColorSelect(curve / 100.0) -> Monochrome(BT.709) -> ColorTone -> Grayscale -> Invert` 顺序求值：
    - **API 33+（Android 13+）**：隔离于独立顶层文件 `android/app/src/main/java/io/github/xjogger/fakekomga115/reader/viewer/MangaAgslColorEffect.kt` 并标注 `@RequiresApi(Build.VERSION_CODES.TIRAMISU)`（避免 API 26–32 类校验提前解析 `RuntimeShader`/`RenderEffect`）；AGSL 着色器必须满足三条硬约束：① `if (pm.a <= 1e-4) return half4(0.0);` 透明边早退（防止 OLED 留黑边框被反色/色阶染色）；② `256×1` `uLevelLut` 按像素中心 `(clamped * 255.0 + 0.5, 0.5)` 采样且**严禁对 `uLevelLut` 或颜色 uniform 使用 `layout(color)`**（避免广色域 Display P3 屏色彩空间二重转换畸变）；③ HSV / ColorSelect 全程使用 `float`（`highp`）。
    - **API 26–32（及 AGSL 编译/驱动失败回退）**：由 `PrecomputedColorLut`（`color_lut_core.{h,cpp}`，`IDENTITY` 零额外内存 / `MODE_1D_LUT` 768B / `MODE_3D_TETRA` 256 预形变 + `33³` 四面体 ~562 KiB）配合 `ColorFilteredRegionDecoder`（装饰 SSIV `ImageRegionDecoder` 对高分放大瓦片实时着色，消除双指放大切回原色闪烁）承担全部色彩阶段；启用 AGSL 或 `PrecomputedColorLut` 路径时必须**关闭整屏 `View.LAYER_TYPE_HARDWARE` 旧 `ColorMatrix`** 防止双重叠加或二次反色，并对 `ChapterTransitionAppearance.invertedColors` 实施分级守卫（切卷过渡页按当前是否已由视口滤镜承担反色决定前景/阴影反转，杜绝过渡文字双重反色不可读）。
  - **Layer 3 叠加层**：RGBA 色彩叠加（`ReaderRgbaFilterCanvas` / `ReaderColorOverlay`）与顶层负亮度压暗（`ReaderBrightnessDimOverlay`）正交分层；RGBA 叠加可精确挂载于页图或弹窗图像容器内，而负亮度压暗固定位于阅读层最顶层覆盖全画幅。
  - **双端独立键与墨水屏隔离**：Web 端继续读写 `webui.reader.series.<seriesId>`，Android 端通过 `NativeReaderSettings` 使用独立 `globalKey` / `seriesKey`（按 `einkMode` 严格隔离，旧 `downsampleFilter` 无损迁移至 `mangaFilter.antiMoire`）；仅非墨水屏模式零额外请求只读提取 `webSeriesMangaFilter` 供用户显式单向导入（`importWebSeriesMangaFilter`），**墨水屏模式严格将 `webSeriesMangaFilter` 隔离为 `null`** 且默认关闭防撞网与彩滤，绝不污染 Web 端或全局设置。
  - **跨端黄金向量精度门禁**：双端共享 `tests/fixtures/manga-filter-golden.json`（`node scripts/export-filter-golden.cjs --check` 校验零漂移）：Level 256 LUT 要求 `0 LSB` 逐字节一致，1D LUT 与 AGSL 路径误差 **`<= 1 LSB`**，`33³` 四面体 3D LUT 误差 **`<= 2 LSB`** 且中性灰对角线色偏严格 **`0 LSB`**，空间滤镜对拍 `<= 2 LSB` 且 PSNR `>= 48 dB`、无 `A=0` 透明像素溢色。
- **易冲突改动**：在 `Application.mk` 引入 `c++_shared`/`c++_static` 或在 `*_core.{h,cpp}` 引入 STL / `<jni.h>` / `<android/`；去掉 16KB 页对齐链接参数或突破 `< 2 MB` 环形缓冲/并发信号量 `2/1` 限制；删除条漫上下 halo 扩边；将 `MangaAgslColorEffect` 并回 API 26 加载类、删掉 `pm.a <= 1e-4` 早退或给 AGSL uniform 加 `layout(color)`；在 API 26–32 开启 LUT 时仍对视口挂 `LAYER_TYPE_HARDWARE` 旧 `ColorMatrix` 或破坏 `ChapterTransitionAppearance.invertedColors` 分级守卫；把 Web 端与 Android 端滤镜存成同一 key 或在墨水屏模式暴露 `webSeriesMangaFilter`；改写色彩/重采样公式却不通过黄金向量精度门禁。
- **破坏后果**：APK 引入非白名单 `libc++_shared.so` 或违反 Android 15 16KB 页对齐导致上架/安装失败；低内存设备或墨水屏高并发空间滤镜 OOM；条漫分块交界出现清晰水平亮/暗缝；API 26–32 类校验崩溃或 Display P3 屏颜色发灰/OLED 黑边被染白；双指缩放闪回未调色原图或切卷过渡页反色双重翻转看不清；Web 与 Android 同预设观感漂移、墨水屏被误套高耗电彩色滤镜。
- **守卫单测**：`android/app/src/main/jni/tests/host_filter_golden_test.cpp`（Level `0 LSB`、1D/精确求值 `<= 1 LSB`、`33³` 四面体 `<= 2 LSB` 与灰阶 `0` 色偏、空间 6 核/去网/USM `<= 2 LSB` & PSNR `>= 48 dB`、条漫 halo 消缝 `<= 1 LSB`、行级协作取消与 `< 2 MB` 峰值堆预算）、`MangaColorFilterTest`（`PrecomputedColorLut` 黄金对拍、`AGSL` 三条红线、API 26 类加载隔离、`ColorFilteredRegionDecoder`、`PagerViewer`/`WebtoonViewer` 复用 `spatialBase`）、`PageResamplerTest`、`NativeReaderSettingsTest`（7 套标准预设 + 墨水屏预设黄金对拍、双端键与墨水屏隔离）、`scripts/export-filter-golden.cjs --check`、`scripts/reader-filter.test.cjs`、`scripts/invariants-gate.test.cjs`。

### 6.11 Android 原生漫画气泡点选放大无锁位图租约、零隐式拉流与弹窗色彩一致性
- **隐藏假设**：
  - **无锁原子引用计数租约（`RetainedBitmap`）**：`android/app/src/main/java/io/github/xjogger/fakekomga115/reader/viewer/RetainedBitmap.kt` 通过单个 `AtomicInteger` 打包 `OWNER_RELEASED_BIT`（bit 0）与活跃读租约计数（bits 1..30，步长 `+2`）；翻页或重建位图时所有权方只调用 `releaseOwner()`，若存在在途气泡 CV 或裁切租约（`tryAcquireLease()` / `withBitmap()`）则推迟至最后一次 `releaseLease()` 才调用 `Bitmap.recycle()`，确保后台位图读取严格 happens-before 回收且永不二次回收。
  - **零网络/零隐式拆包只读边界**：`ReaderPageStore.openCachedOnly`（`android/app/src/main/java/io/github/xjogger/fakekomga115/reader/data/ReaderPageStore.kt`）仅在 `synchronized(files)` 内查询已落盘本地缓存流，缓存未命中、store 已关闭或会话失效立刻返回 `null`，**严禁**调用 `fetchPage`、创建/等待 `inFlight` 下载或触达网络/服务端拆包；`BubbleDetectionCoordinator`（`android/app/src/main/java/io/github/xjogger/fakekomga115/reader/bubble/BubbleDetectionCoordinator.kt`）严禁导入或引用 `ReaderApi`、`OkHttpClient` 或调用 `.open(`，一切像素来源仅限于已展示的未调色 `RetainedBitmap`（`spatialBase`）或 `openCachedOnly` 本地缓存流。
  - **单 `.so` 零 STL C++17 检测核与未调色像素输入**：`android/app/src/main/jni/bubble_detector_core.{h,cpp}` + `bubble_detector_jni.cpp` 静态合入唯一共享库 `libmangaresample.so`（`APP_STL := none`、16KB 页对齐，严禁新增独立 `.so`）；`BubbleDetectorNative` 通过共享 4 字节直连 `ByteBuffer` `activeEpoch` 在 C++ 每 `<= 64` 行轮询实现 `< 1ms` 协作取消，**始终仅读取未调色 `spatialBase` 或本地缓存原图**（杜绝暖纸色/负亮度/色彩滤镜干扰亮底气泡连通域检测；反色阅读时仅以逻辑标志 `invertLuma` 通知检测核）。
  - **四层坐标映射（`OrientedEffectivePageSpace` / `BubbleGeometry`）**：`android/app/src/main/java/io/github/xjogger/fakekomga115/reader/bubble/BubbleGeometry.kt` 严格维持四层坐标闭环（1. 未旋转解码器原始像素 <-> 2. 分页/裁边/旋转 `0°/90°/180°/270°` 后的有效逻辑页 `[0, effectiveW]×[0, effectiveH]` <-> 3. 视口渲染内容框 px/dp <-> 4. 避让系统栏与刘海安全区的弹窗缩放与布局），并通过 `BubblePageSlotKey.toSourceToken` 将 `detectorId@version`、`half`、`cropBorders`、`rotation` 与有效尺寸编码进缓存键防止几何切换串读。
  - **弹窗色彩一致性与层级边界**：`ReaderBubbleMagnifierOverlay`（`android/app/src/main/java/io/github/xjogger/fakekomga115/reader/ui/ReaderBubbleMagnifierOverlay.kt`）将 Layer 2 色彩滤镜（API 33+ 经 `imageModifier` 挂载同一 `MangaAgslColorEffect.createComposeRenderEffect`，API 26–32 对裁切位图应用同一 `PrecomputedColorLut`）与 Layer 3 内嵌 RGBA 滤镜（`rgbaOverlay`）严格限定在放大画框 `Box` 内部，绝不污染底栏切换/缩放/关闭控件；顶层负亮度压暗（`ReaderBrightnessDimOverlay`）统一位于气泡弹窗之上覆盖全屏保证暗光观感一致；墨水屏模式禁用阴影、动画与半透明遮罩，采用纯黑白双线框（外 `2dp` 黑 + 内 `2dp` 白）。
  - **硬件分层预算与会话级熔断**：`BubbleRuntimeBudget` 按设备内存分层——`< 512 MiB` 直接禁用，`isLowRamDevice` 或 `< 1 GiB` 强制进入 `LOW_RAM_LOCAL_ONLY`（`localOnly = true`、`maxWorkingSide = 256`、关闭全页精修与高清 `decodeRegion`），墨水屏使用 `EINK_ON_DEMAND`（`maxWorkingSide = 768`、零后台预扫）；检测/裁切任意阶段捕获 `OutOfMemoryError` 或 `LinkageError` 必须立刻触发会话级熔断降级并释放缓存，严禁崩溃或反复重试。
- **易冲突改动**：把未托管裸 `Bitmap` 跨线程传给气泡检测器或在翻页时无条件同步 `recycle()`；在 `ReaderPageStore.openCachedOnly` 中触发 `fetchPage`/`openFile` 或在 `BubbleDetectionCoordinator` 引入 `ReaderApi`/`OkHttpClient`/`.open(`；把调色后位图（`coloredBase`）喂给 `BubbleDetectorNative`；将气泡 C++ 拆成第二个 `.so` 或引入 STL；破坏四层坐标正逆旋转映射或漏掉 `half`/`rotation`/`cropBorders` 缓存键分量；把 Layer 2/3 滤镜挂到整张弹窗卡片污染底栏或把弹窗放到 `ReaderBrightnessDimOverlay` 之上导致夜间刺眼；取消 Low-RAM `localOnly 256×256` 限制或移除 `OOM`/`LinkageError` 会话熔断。
- **破坏后果**：快速翻页期间后台 CV 线程访问已回收位图导致原生 `SIGSEGV` / `IllegalStateException` 闪退；点选气泡意外触发二次 HTTP 拉流或远程归档整包拆包；深色调滤镜下气泡识别率骤降；旋转/双页分割/裁白边模式下点偏或放大裁错区域；气泡弹窗与正文色温不一致、底栏文字被染色或夜间弹窗刺眼；低端机/缺少原生 ABI 环境下持续 OOM 崩溃或 `UnsatisfiedLinkError` 闪退。
- **守卫单测**：`android/app/src/main/jni/tests/host_bubble_detector_test.cpp`（C++17 零 STL 检测核、连通域与 `activeEpoch` 协作取消）、`RetainedBitmapTest`（高并发租约竞争、延后单次回收与异常释放）、`ReaderPageStoreTest`（`openCachedOnly` 零网络/零 `inFlight` 边界）、`BubbleGeometryTest`（四层坐标与 `0°/90°/180°/270°` 正逆闭环、缩放与避让布局）、`BubbleDetectionCoordinatorTest`（未调色输入、`LOW_RAM_LOCAL_ONLY` `256×256` 降级、`OOM`/`LinkageError` 会话熔断）、`MangaColorFilterTest`（`PagerViewer`/`WebtoonViewer` 气泡命中往返与双页隔离）、`scripts/invariants-gate.test.cjs`（静态校验 `APP_STL := none`、零 STL 核心头文件、`MangaAgslColorEffect.kt` `@RequiresApi` + `pm.a <=` + 无 `layout(color)`、`openCachedOnly` 零网络调用与 `BubbleDetectionCoordinator.kt` 零 `ReaderApi`/`OkHttpClient`/`.open(`）。

### 6.12 Android 双风味物理隔离（`standard` / `eink`）、`minSdk 23` TLS/TOFU 边界与无 GPU 纯黑白原生书架契约
- **隐藏假设**：
  - **双风味物理分源与零 WebView/Go 隔离**：`android/app/build.gradle` 定义 `edition` 维度下两个独立共存风味——`standard`（`io.github.xjogger.mangaalpha`，`minSdk 26`，`arm64-v8a`，资产 `mangaalpha-arm64.apk`，`standardImplementation` 链接 `fk115.aar`）与 `eink`（`io.github.xjogger.mangaalpha.eink`，`minSdk 23`，`arm64-v8a` + `armeabi-v7a`，资产 `mangaalpha-eink.apk`，无内嵌 Go 服务与 WebView）；`src/main/java` 与 `src/eink/java` **严禁**出现 `android.webkit` 与 `import mobile.`，`build-eink` 打包链路免 Node、免 Go、免 `gomobile`，产出 APK 内必须零 `libgojni.so`、零 `libc++_shared.so`、零 `Landroid/webkit/` 与零 `Lmobile/` DEX 引用。
  - **`minSdk 23` NDK / Cortex-A9 安全与 API 兼容红线**：`Application.mk` 锁定 `APP_PLATFORM := android-23` 与 `APP_STL := none`；`Android.mk` 对 `armeabi-v7a` 使用 `-march=armv7-a -mfpu=neon -mfloat-abi=softfp` 与 `4096` 页对齐（**严禁** `-mcpu=cortex-a53`，确保反汇编零 `sdiv`/`udiv`/`vfma` 指令以防老旧 Cortex-A9 墨水屏触发 `SIGILL`），对 64 位 ABI 维持 `16384`（16KB）ELF `LOAD` 对齐；`src/main/java` 与 `src/eink/java` 严禁未守卫的 API 24+ 调用（禁用 `java.nio.file`、`Color.luminance(`、`.parameterCount`、`Iterable.forEach`），`lintEinkRelease` 将 `NewApi`/`InlinedApi` 设为构建硬错误。
  - **`minSdk 23` TLS（ISRG Root X1/X2）与 TOFU 证书钉扎边界**：`CompositeX509TrustManager` 仅实现 API 1+ `X509TrustManager`（严禁继承 API 24+ `X509ExtendedTrustManager`）并保留 Conscrypt 3 参 `checkServerTrusted` 重载；内嵌官方 `isrg_root_x1.pem` / `isrg_root_x2.pem` 并裁剪过期 `DST Root CA X3` 交叉签名尾链，使 Android 6/7 设备可直连 Let's Encrypt 站点；自建服务器请求走 `ServerHttp.client()`（按规范化 `origin` 粒度实施 TOFU 叶子 SHA-256 钉扎并配 `CompositeHostnameVerifier` 防止跨端口/跨主机欺骗），GitHub 更新等公网请求严格走 `ServerHttp.publicHttpsClient()`（`allowTofu = false`）；`GitHubApkUpdater` 严禁硬编码 `"mangaalpha-arm64.apk"`，必须经 `BuildConfig.UPDATER_APK_ASSET` 自动绑定当前风味安装包。
  - **无 GPU 纯黑白原生 UI 与 VeraDroid `EpdHint 0x12` 刷新优先级**：`eink` 变体提供 `mdpi`/`hdpi`/`xhdpi`/`xxhdpi`/`xxxhdpi` 五档非 `-v26` 纯黑白位图桌面图标；原生书架与设置页（`EinkTheme` / `EinkSettingsScreen`）严守 `#000000`/`#FFFFFF` 纯黑白、零 `ripple(`、零 `shadow(`、零 `alpha(<1f)`、零 `LazyVerticalGrid` 滚动残影红线，并保留 `EinkSettingsScreen` 稳定 9 参契约；`EinkRefreshHelper.vendorProbes()` 将 VeraDroid `android.eink.EpdHint.refresh(0x12)`（`Strategy.HARDWARE_VERADROID`，依次兼容静态 / `getInstance()` / 无参构造）**紧随 `onyxFrameworkRefresh()` 之后、严格早于 `onyxRegionRefresh()`** 注册，`EinkDeviceProbe` 同步纳管 `EpdHint`/`EinkConfig`/`OecConfig` 与 `epdhint`/`oec`/`tolino`/`veradroid` 白名单且维持 `<= 56 KiB` 上限与隐私双过滤。
  - **四层自动化门禁锚点**：① 源码/资源/CI 静态门禁（`scripts/invariants-gate.test.cjs` + `scripts/extended-workflows.test.cjs`）；② `:app:lintEinkRelease`（`NewApi`/`InlinedApi` 零容忍）；③ 双风味 JVM/Robolectric/Roborazzi 单测（`:app:testStandardDebugUnitTest` + `:app:testEinkDebugUnitTest`）；④ `scripts/verify-android-eink-apk.sh` 四重二进制验核（`.so` 白名单与位图图标、`llvm-objdump` 对齐与零 `sdiv`/`udiv`/`vfma`、`dexdump` 零 `WebView`/`mobile` 引用、`aapt dump badging` 包名与 `sdkVersion:'23'`）。
- **易冲突改动**：在 `src/main/java` 或 `src/eink/java` 引入 `android.webkit.*`/`mobile.*`/API 24+ 未守卫调用或 `LazyVerticalGrid`/`ripple(`；给 `Android.mk` 添加 `-mcpu=cortex-a53` 或改回 `APP_PLATFORM := android-26`；在 `GitHubApkUpdater` 硬编码 `"mangaalpha-arm64.apk"` 或复用允许 TOFU 的 `ServerHttp.client()`；把 `veradroidEpdHintRefresh` 放到 `onyxRegionRefresh` 之后；删除 `eink` 非 `-v26` 五档位图图标或 ISRG PEM 根证书；或在 `android-package.yml` / `release.yml` 漏签、漏验、漏算 `mangaalpha-eink.apk` 校验值。
- **破坏后果**：`eink` 专版混入 WebView/Go 体积暴涨或在老旧无 WebView 墨水屏闪退；Android 6/7（API 23–25）启动即 `NoClassDefFoundError` / `NoSuchMethodError` / Let's Encrypt 握手失败或应用图标损坏；Cortex-A9 32 位墨水屏加载滤镜/重采样原生库瞬间 `SIGILL` 崩溃；VeraDroid/Tolino 设备被错误命中非适配反射路径；专版应用自更新下错标准版包导致包名/签名冲突安装失败。
- **守卫单测**：`scripts/invariants-gate.test.cjs`（§6.12 静态源码/资源/NDK/VeraDroid 顺序门禁）、`scripts/extended-workflows.test.cjs`（双风味并行 CI、`build-eink` 免 Go/Node、`verify-android-eink-apk.sh` 与 `SHA256SUMS` 双包门禁）、`scripts/verify-android-eink-apk.sh`（APK 四重二进制验核）、`TlsAndTofuTrustManagerTest`、`EinkPlatformCookieStoreTest`、`EinkRefreshHelperTest`、`EinkDeviceProbeTest`、`gradle -p android --no-daemon :app:lintEinkRelease :app:testStandardDebugUnitTest :app:testEinkDebugUnitTest`。
