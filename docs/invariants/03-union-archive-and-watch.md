# 03 · 联合库（OverlayFS）、零隐式拆包、归档容错与实时监听契约

> 返回总纲：[docs/INVARIANTS.md](../INVARIANTS.md) ｜ 关联就近指南：[internal/database/AGENTS.md](../../internal/database/AGENTS.md)、[internal/httpserver/AGENTS.md](../../internal/httpserver/AGENTS.md)

## 4. 联合库（OverlayFS）状态一致性

### 4.1 联合库刷新同步继承稀疏绑定与封面候选、NSFW 传播先启 `bulk_mode` 及 `O(log N)` 局部传播
- **契约红线**：
  - 物理源的 `series_metadata_bindings`、`series_cover_candidates` 与 `book_cover_candidates` 按优先级同步至联合系列/单册；封面读取回退成员源候选时同样校验 `UserScope` 与 NSFW 规则。
  - 联合库 NSFW 保守传播（`internal/database/union.go`、`union_scoped.go` 中解锁 `series_metadata` `UPDATE is_nsfw=1` 与缺失行 `INSERT OR IGNORE` stub）写表前必须先 `SELECT EXISTS(...)` 探测并按需 `enableBulk()` 启用 `bulk_mode`，保证单次刷新对 `shelf_revision.catalog` 至多递增 `+1`（无变化 `+0`）。
  - 成员物理库局部增量入库后经 `RefreshUnionSeriesKeys` 按主键/选择性索引执行 `O(log N)` 增量物化（超阈值才平滑回退全量刷新），严禁局部传播热路径退回全表扫描；全量与局部联合刷新（`disambiguateUnionSeriesIDs` / `union.go` / `union_scoped.go`）一律按自然键 `series.cid`（含消歧键 `"\x00file\x00..."`）与 `books.file_id` 锚定复用既有 `(id, short_id)`，联合单册直接继承胜出物理源（`MIN(priority)`）时间与两级排序键、联合系列继承 `MIN(ingest_batch_at)` 与合并卷 `MAX(content_updated_at)` 保证零物理变动刷新不漂移排序；批量维护任务入口 `internal/maintenance/book_batch.go`（`batchLibrary`）必须拒绝已停用库与 `UnionParentID != ""` 的物理成员库。
- **易踩坑与破坏面**：漏同步稀疏绑定/候选或封面回退跳 NSFW 过滤会丢失多源数据或越权泄密；NSFW 传播漏开 `bulk_mode` 会逐行触发 `shelf_revision` 雪崩；按旧哈希 `id.Series` 反查消歧联合系列会误删重建导致元数据与收藏夹丢失；局部变更无条件全量 `RefreshUnionLibrary` 会拖垮 50 万卷大库写锁。
- **守卫单测**：`TestUnionInheritsBindingsCoversZipVersionProgressTombstonesAndVolumeNSFW`（`internal/database/union_test.go`）、`TestRefreshUnionSeriesKeysMatchesFullRefreshSnapshot`、`TestRefreshUnionSeriesKeysQueryPlanGates`、`TestRefreshUnionSeriesKeysThresholdsFallbackAndNoop`、`TestUnionNSFWPropagationEnablesBulkModeSingleCatalogBump`（`internal/database/union_scoped_test.go`）、`TestCP1AntiFalseBumpRescanAndUnionDisambiguatedLegacyIDReuse`（`internal/database/cp1_regression_test.go`）、`TestCoordinatorUnionSubLibraryRefreshesUnionAndScrapesParent`（`internal/ingest/coordinator_test.go`）、`TestUnionSeriesCoverCandidateFallbackRespectsScopeAndNSFW`（`internal/thumbnail/pillar1_test.go`）、`TestInvariantsFeedbackAndIngestGates`（`internal/httpserver/invariants_gate_test.go`）。

### 4.2 `syncUnionZipIndexesTx` 生成联合书 `BookVersion` 且严禁跨副本拷贝 EPUB 索引
- **契约红线**：
  - 归档索引按 `BookVersion(book)`（基于目标书 `Size`/`ModifiedAt`/`RemoteID` 等字段）校验；`syncUnionZipIndexesTx` 继承物理源索引时必须用**联合书自身字段**计算目标 `version`，并在获胜物理源切换时失效旧联合索引；`internal/maintenance/manager.go` 强制重建归档索引时必须联动清理 `UnionBookSourceIDs` 以防重新继承陈旧物理源索引。
  - **EPUB 索引物理绑定红线**：全量与局部联合刷新（`queryUnionZipIndexesToSync` / `union_scoped.go`）**仅限非 EPUB** 按同 `source_size` 继承 `zip_indexes`；EPUB 索引与版式探测严格绑定各自物理副本，严禁跨副本拷贝。
- **易踩坑与破坏面**：原样拷贝物理书 `version` 或切源未清旧索引会导致每次开书缓存击穿或展示下层旧页表；跨副本拷贝 EPUB 索引会导致版式/章节偏移错乱。
- **守卫单测**：`TestUnionInheritsBindingsCoversZipVersionProgressTombstonesAndVolumeNSFW`、`TestUnionRefreshDiffZeroMutationAndWinningSourceZipInvalidation`、`TestUnionZipIndexInheritSameSizeOnly`（`internal/database/union_test.go`）、`TestUnionRefreshSkipsEPUBZipIndexCopy`（`internal/database/epub_test.go`）。

### 4.3 联合库进度合并以较新 `updated_at` 为准且受重置墓碑原子约束
- **契约红线**：联合书与物理副本双向合并阅读进度时以较新 `updated_at` 获胜；不仅在分块读阶段过滤，且在 `writeUnionReadProgressTx` / `writeUnionPageProgressTx` 写入事务内以 `WHERE NOT EXISTS` 原子校验 `book_read_progress_tombstones`，防止并发重置后的旧进度复活。
- **易踩坑与破坏面**：盲取最大页码、`INSERT OR IGNORE` 忽略时间戳或省略写入期原子墓碑守卫，会导致重置未读或跨设备回退页码后旧进度覆写复活。
- **守卫单测**：`TestUnionInheritsBindingsCoversZipVersionProgressTombstonesAndVolumeNSFW`、`TestUnionChunkedProgressInheritAtomicTombstoneGuard`、`TestUnionLibraryOverlayInheritanceWritebackAndDissolve`（`internal/database/union_test.go`）。

### 4.4 联合库解绑/停用/删除写回物理源、`imported_file` 封面保护与收藏夹/阅读列表隐身隔离
- **契约红线**：
  - **4 处写回顺序铁律**：`Store.deleteUnionCatalogRows`、`Store.DeleteLibrary`、`writeUnionSeriesChanges -> writebackDepartingUnionSeriesTx` 与 `writeUnionBookChanges -> writebackDepartingUnionBooksTx` **必须在 `queryImportedCoverRefs` 与 `DELETE FROM books/series` 之前**原子写回联合层状态（收藏夹、阅读列表、`one_shot_override`、17 项锁定 `series_metadata` 与分类作者索引、锁定 `book_metadata` 与 `explicit_empty`、手动/Agent 刮削绑定、`series/book_source_bindings`、自定义及 `imported_file` 封面候选），确保提交后 `importedCoverCleanup` 经 `IsImportedCoverRefReferenced` 识别物理引用而不误删磁盘封面。
  - **非破坏性合并、NSFW 单调与 `ComicInfo.xml` 终态保护**：严禁覆盖物理源既有 `*_lock = 1`、`manual`/`agent` 绑定或手工封面候选；`writebackUnionSeriesMappingsTx` 对未锁 `is_nsfw` 仅单调只升不降（仅显式加锁 `src.NSFWLock` 可下调）；`writebackUnionBookMappingsTx` 对写回 `bgm_is_nsfw=1` 的物理卷同事务单调提升所属物理系列 `is_nsfw=1`（缺失行先插 stub）；回写 `manual`/`agent`/`manual_unmatched` 前先清物理源未锁旧匹配字段，但以 `ComicInfoStatus == "parsed"` 为终态哨兵——非 NSFW 且已解析 `ComicInfo.xml` 的物理卷在 `manual_unmatched` 或绑定未变（非 R18 降级）时保留未锁 `Summary`/`ReleaseDate`/`ISBN`，同时同步回写 `manual`/`agent` 卷级 `book_cover_candidates`（含 `cover_kind='bangumi'`）。
  - **收藏夹/阅读列表三分支权限与防探测**：`replaceCollectionSeriesTx`/`replaceReadListBooksTx`（`internal/database/collections.go`）全量更新成员时自动保留调用方不可见的既有条目并维持二级确定性排序；解绑/拆层/解散写回收藏夹与阅读列表严格走三分支：① 对目标物理源有直接权限时仅展开至已授权物理源；② 仅授权联合库且对所有映射物理源（含脱离层与保留层）均无直接权限时无损写回目标物理源（读路径与 Kobo 自动隐身过滤，后续单授物理库即无损恢复）；③ 无任何相关权限时跳过。非管理员新增 ID 必验 `l.enabled` 且不在 `union_layers`，静默拒绝隐藏成员库 ID（不写表也不返 `Filtered: true` 泄露存在性）。
- **易踩坑与破坏面**：先删联合行再写回会级联清空用户心血并误删导入封面文件；回写覆盖物理锁、漏升物理系列 NSFW 或未锁 `0` 降级物理 NSFW 会破坏独立锁定或泄露成人内容；跳三分支策略会导致部分授权用户列表塞满 `filtered: true` 或仅授权联合库用户在错位拆层后永久丢失收藏；未拦截隐藏成员 ID 会让普通用户借 `PATCH` 探测隐藏库。
- **守卫单测**：`TestUnionWritebackDisableSingleMemberLibrary`、`TestUnionWritebackRemoveMemberLibrary`、`TestUnionWritebackDeleteUnionLibrary`、`TestUnionWritebackStaggeredDisablePreservesIndependentPhysicalLocks`、`TestUnionWritebackManualAgentUnmatchedNSFWAndDirtyFieldCleanup`、`TestUnionWritebackVolumeR18NSFWMetadataAndBangumiCover`、`TestUnionWritebackVolumeParsedComicInfoPreservation`、`TestUnionWritebackCollectionReadListUserLibraryIsolationAndDeterministicOrder`、`TestUnionWritebackStaggeredSplitPreservesUnionOnlyUserCollectionsAndReadLists`、`TestCollectionAndReadListPatchPreservesInvisibleEntries`、`TestCollectionAndReadListRejectHiddenUnionMemberForNonAdmin`（`internal/database/union_writeback_test.go`）。

---

## 5. 零隐式拆包、归档流式容错与实时监听

### 5.1 扫库、刮削、浏览、Kobo `library/sync`、`HEAD /download`、冷 EPUB 预取与 OPDS 零隐式拆包
- **契约红线**：
  - **扫库空挂载点保护与零隐式拆包**：`internal/scanner/manager.go` 对已有书籍的 115、本地/SMB 与 WebDAV 书库根目录返回 `0` 项时一律拒绝提交扫描防断连清空历史，本地目录读经 `readLocalScanFS` 有界并发槽隔离阻塞且零持锁，并经 `internal/localfs/localfs.go`（`IsIgnoredSystemName`）过滤 OS/NAS 系统垃圾目录；`internal/maintenance/manager.go` 显式索引/封面维护统一透传 `WithoutComicInfoCaching` 严禁顺带隐式改写元数据。
  - **Kobo 只读零拆包/转码**：`kobo_sync.go` 与 `HEAD /kobo/{token}/v1/books/{id}/download` 仅读已缓存元数据或通过 `os.Stat` 取已落盘 KePub 大小，严禁引用 `EnqueueComics`、`EnqueueSyncedBooks`、`EnqueueSyncedWindow`、`TriggerSyncedWindow`、`triggerKoboAutoPreconvert` 等任意转码入口（自动预转码仅限显式写接口与标已读，详见 04 §5.4）。
  - **EPUB 零拆包与元数据边界**：后台下一卷预取遇未索引冷 EPUB **必须跳过严禁拆包**；`epub.readMetadata` 仅读取 `container.xml`/`encryption.xml`/OPF 元数据，严禁扫描 spine 内容页。
  - **OPDS 双入口、冷书懒建索引 SSE 与无状态安全契约**：标准/KOReader OPDS 冷书详情严禁同步阻塞拆包，未索引书仅给 subsection 链接；按需索引 `listPagesDetached` 必须走有界并发槽 `opdsIndexSem`；章节摘要**严禁输出 `"Progress: N of M"`**（防 `opdsforcomic` 已读章误跳末页）；预取或重读前面页不得降级既有已完成态。冷书（`book.PageCount == 0`）仅在用户显式请求 `/api/v1/books/{bookID}/pages` 完成流式页索引构建（`len(pages) > 0`）后，方可经 `publishBookChangedForBook`（`sse.PublishMatching` 按 `UserScope` 与 NSFW 隔离）补发轻量 `BookChanged` SSE 事件，书架/详情浏览严禁触发。
- **易踩坑与破坏面**：Kobo 同步/HEAD 或后台下一卷预取隐式拆包会打爆 115/WebDAV 限速与磁盘；OPDS 输出 `"Progress: N of M"`、暴露冷书直链或无界后台建索引会导致客户端误跳末页、并发打爆存储或把已读卷降回未读。
- **守卫单测**：`TestInvariantReadOnlyEndpointsNeverBumpShelfCatalog`、`TestInvariantSourceChokePoints`（`internal/httpserver/invariants_gate_test.go`）、`TestW2AKoboSyncZeroImplicitUnpackAndHeadNoConvert`、`TestW2AOPDSRemoteColdDetailAndBoundedDetachedIndex`（`internal/httpserver/v40_w2a_test.go`）、`TestV28OPDSDualEntrypointsForKOReaderAndKomga`（`internal/httpserver/v28_opds_test.go`）、`TestKoboMetadataFieldsCachedKepubSizeZeroImplicitUnpackAndSecondTimestamps`、`TestKoboAutoPreconvertSlidingWindow`（`internal/httpserver/kobo_test.go`）、`TestVolumePrefetchSkipsColdEPUB`（`internal/archive/epub_test.go`）。

### 5.2 OPDS `?convert=jpeg` 必须校验 40M 像素上限与并发信号量
- **契约红线**：`convertImageToJPEG`（`internal/httpserver/opds.go`）解码整图前必先经 `image.DecodeConfig` 拦截超 `maxResamplePixels`（`40,000,000` 像素，16-bit PNG 减半）或宽高 `> 65535` 的像素炸弹，复用 `lowBandwidthWorkers` 限制并发并将透明 PNG 合成至白底。
- **易踩坑与破坏面**：直接全量 `image.Decode` 会让单张超大 PNG 令 NAS 容器或 Android 本机服务 OOM 崩溃；跳过白底合成会使透明图转 JPEG 变纯黑。
- **守卫单测**：`TestW2AOPDSConvertJPEGPixelBombAndWhiteBackground`（`internal/httpserver/v40_w2a_test.go`）。

### 5.3 网络/超时/取消错误严禁误判为 `422` 格式错或密码错，取消不写占位图与 `ERROR` 日志
- **契约红线**：归档读取通过 `trackingReaderAt` 与 `isTransportOrContextError` 保留底层传输/超时/取消错误，严禁包装为 `ErrInvalidZIP`/`ErrInvalidRAR`/`ErrInvalidEPUB` 或 `ErrArchivePasswordInvalid`；`ctx` 已取消时缩略图与归档接口直接终止，不写 `200` 占位图也不打 `ERROR` 日志。
- **易踩坑与破坏面**：网络抖动或快速滑页取消请求会被误判为“压缩包损坏/密码错误”、缓存脏占位图或刷爆诊断 `ERROR` 日志。
- **守卫单测**：`TestArchiveTransportAndCancelErrorsPreserved`、`TestIsTransportOrContextErrorRecognizesWebDAVAndRemoteIO`（`internal/archive/pillar3_test.go`）、`TestW2AArchiveErrorCancelAndTimeoutPrecedence`、`TestW2AThumbnailCanceledContextNoPlaceholderNoErrorLog`（`internal/httpserver/v40_w2a_test.go`）、`TestWebDAVCanceledContextSuppressesErrorDiagnostic`（`internal/webdav/client_test.go`）。

### 5.8 PDFium WASM 缓存与句柄归还、`watch-agent` 顶层早分流与全仓零重型 `func init()`
- **契约红线**：
  - **PDFium WASM 共享编译缓存与请求级句柄释放**：`internal/archive/pdf_render.go` 经 `sync.Once` 单例 `sharedPDFCompilationCache()` 挂载 `WithCompilationCache`，并以 `pdfInitMu` 防并发重复 JIT；单个 `pdfRenderer.close()` 仅关自身 `r.pool`，**严禁关闭共享 `pdfCompilationCache`**。**每次 PDF 请求归还共享 WASM worker 前，必须关闭 `FPDF_DOCUMENT` 与请求级 `ReaderAt`**，严禁跨请求滞留网盘 `Range` 句柄。
  - **测试库克隆边界**：`database.OpenTestStore` 受 `testing.Testing()` 守卫禁入生产代码；Schema/迁移/漂移/池恢复/首次回填单测必须直调原始 `database.Open()`。
  - **`watch-agent` 第 1 行早分流与全仓零重型 `func init()`**：`cmd/server/main.go` 的 `main()` 第 1 条可执行语句必须为 `if isWatchAgentInvocation(os.Args, os.Getenv) { os.Exit(runWatchAgent(watchAgentArgs(os.Args), os.Getenv)) }`；生产代码除既定白名单外严禁新增 `func init()`，重资源统一 `sync.Once` 懒加载。
- **易踩坑与破坏面**：移除编译缓存会使多实例/单测耗时暴涨 10+ 分钟；误关全局缓存会令后续 PDF 全线失败；未关闭请求级 `FPDF_DOCUMENT`/`ReaderAt` 会泄漏 115/WebDAV 远程连接并触发跨请求串读；`isWatchAgentInvocation` 后移或新增重型 `init()` 会令轻量跨机侧车拉起主库与数 MB 权重。
- **守卫单测**：`TestPDFSharedCompilationCacheAcrossIndependentRenderers`、`TestPDFRenderReleasesRequestReaderAtBeforeReturn`（`internal/archive/pdf_test.go`）、`TestOpenTestStoreMatchesFreshOpenAndIsolatesState`（`internal/database/testopen_test.go`）、`TestWatchAgentInvocationDetection`、`TestWatchAgentMountProbeRejection`、`TestWatchAgentEndToEndDeliveryRetryAndHeartbeatCleanup`（`cmd/server/watch_agent_test.go`）、`TestInvariantSourceChokePoints`、`TestInvariantV451Gates`（`internal/httpserver/invariants_gate_test.go`）。

### 5.13 手动扫库偏好解耦、混合联合库首卷按物理源过滤零网盘拆包与手动刮削顺延链排序
- **契约红线**：
  - **偏好与定时任务解耦**：手动扫库偏好独立落盘于 `library_sweep_prefs`（`Store.WithTx` + `ON CONFLICT(library_id) DO UPDATE`，禁 `REPLACE INTO`，零 `shelf_revision.catalog` 递增），与 `library_schedules` 互不覆盖；首次未保存偏好的联合库仅前端展示借用定时任务子库（为空则默认仅勾本地/SMB 子库）。
  - **混合联合库首卷物理源过滤与 `WithLocalReplicaOnly`**：`thumbnail.BatchManager.StartMissingUnboundFiltered` 按系列首卷（`idx_books_series_eff_number`）所属最高优先级启用物理库 `provider_type`（区分无启用源 `NULL -> 'none'` 跳过不扣 `RemoteLimit` 与旧空串 `'' -> '115'`）区分本地/网络系列；仅本地入选系列在运行时强制携带 `archive.WithLocalReplicaOnly(ctx)`（`resolveCandidates` 与 `openBookReaderAtWithSize` 双守卫，无本地副本返 `ErrLocalReplicaUnavailable` 静默跳过），即使本地副本损坏/缺失/并发切源也**绝不回退拆包远端 115/WebDAV 归档**；网络补封面默认限 `5` 部（`1..10000` 或 `-1`）。
  - **纯离线扫库不阻断补封面与弹窗顺延链排序**：`pipeline.Manager.StartSweep`（`internal/pipeline/manager.go`、`SweepOptions`）恒走 `allowOnline = false` 且不读写 `library_schedules`；无就绪离线索引时 Stage 3 跳过但**严禁提前 `return` 跳过已勾选的 Stage 4 补封面**。`openBangumiMatchModal`（`25-detail-modals-book.js`）按当前库 `libraryChains[libraryId]` 置顶默认选中首个就绪源；存在 `3B` `savedAmbiguousCandidates` 时同步渲染并保持 `'bangumi'`，`#bgm-auto-btn` 立即置 `userTriggeredSearch = true` 防异步覆盖；「单独操作 ▾」经 `renderActionMenu`/`positionActionMenu` 挂 `document.body` 实现 `360px` 视口夹紧。
- **易踩坑与破坏面**：偏好混写 `library_schedules` 会篡改凌晨定时任务；按 `series.library_id` 判定或漏传 `WithLocalReplicaOnly` 会令混合联合库本地补封面静默拆包网盘触发风控；无离线索引提前 `return` 会使本地扫库 0 封面；弹窗硬编码默认 `'bangumi'` 或漏 `userTriggeredSearch` 守卫会选错源或覆写待确认同名候选。
- **守卫单测**：`TestLibrarySweepPrefsMigrationCRUDValidationAndScheduleIsolation`（`internal/database/sweep_prefs_test.go`）、`TestUnionWithLocalReplicaOnlyBlocksRemoteFallback`（`internal/archive/union_failover_test.go`）、`TestMissingUnboundFilteredMixedUnionLocalVsRemoteIsolation`、`TestMissingUnboundFilteredMixedUnionZeroRemoteFallbackAndDisabledSources`（`internal/thumbnail/batch_test.go`）、`TestPipelineStartSweepIndependentOfScheduleMixedCoverAndNoOfflineSource`（`internal/pipeline/manager_test.go`）、`TestAdminSweepPrefsAndLibrariesSweepHTTP`（`internal/httpserver/admin_sweep_test.go`）、`TestInvariantV45WaveAAndWaveBGates`（`internal/httpserver/invariants_gate_test.go`）、`scripts/ui-libraries-sweep-and-watch.test.cjs`、`scripts/ui-scrape-modals.test.cjs`。
