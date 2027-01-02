# 03 · 联合库（OverlayFS）、零隐式拆包、归档容错与实时监听契约

> 返回总纲：[docs/INVARIANTS.md](../INVARIANTS.md) ｜ 关联就近指南：[internal/database/AGENTS.md](../../internal/database/AGENTS.md)、[internal/httpserver/AGENTS.md](../../internal/httpserver/AGENTS.md)

## 4. 联合库（OverlayFS）状态一致性

### 4.1 联合库刷新同步继承稀疏绑定与封面候选、NSFW 传播先启 `bulk_mode` 及 `O(log N)` 局部传播
- **契约红线**：
  - 物理源的 `series_metadata_bindings`、`series_cover_candidates` 与 `book_cover_candidates` 按优先级同步至联合层；封面回退成员源候选时同样校验 `UserScope` 与 NSFW 规则。
  - 联合库 NSFW 保守传播写表前必先 `SELECT EXISTS(...)` 探测并按需 `enableBulk()` 启用 `bulk_mode`，保证单次刷新对 `shelf_revision.catalog` 至多递增 `+1`（无变化 `+0`）。
  - 成员物理库局部入库经 `RefreshUnionSeriesKeys` 走主键/选择性索引 `O(log N)` 增量物化（超阈值回退全量，禁热路径全表扫）；全量与局部刷新一律按自然键 `series.cid`（含消歧键）与 `books.file_id` 锚定复用 `(id, short_id)`，联合单册继承胜出源（`MIN(priority)`）时间与两级排序键、联合系列继承 `MIN(ingest_batch_at)` 与 `MAX(content_updated_at)` 防零变动漂移排序；批量维护入口 `internal/maintenance/book_batch.go` 必拒停用库与 `UnionParentID != ""` 物理成员库。
  - **联合库纯物理成员禁令与存量清理**：联合库成员层严格限定 `providercap.AllowedInUnionLayer`（仅 `115`/`local`/`webdav`/`gdrive` 物理源），`CreateUnionLibrary`/`UpdateUnionLibrary` 拒虚拟源返 `ErrUnionVirtualMember`（`400 INVALID_UNION_LIBRARY`）；`ensureV410RemoteMountSchema` 启动幂等剥离存量非物理 `union_layers` 及关联虚拟源/孤立联合行，`refreshUnionLibrary`/`refreshUnionSeriesKeysLocked`/`syncUnionOneShotRule` 同步 fail-closed 过滤 `AllowedInUnionLayer`。
- **易踩坑与破坏面**：漏同步绑定/候选或封面回退跳 NSFW 会丢数据或越权泄密；NSFW 传播漏开 `bulk_mode` 引发 `shelf_revision` 雪崩；按旧哈希反查消歧联合系列会误删元数据/收藏；局部变更无条件全量刷新会拖垮大库写锁。
- **守卫单测**：`internal/database/union_test.go`、`internal/database/union_scoped_test.go`、`internal/database/storage_remote_mount_test.go`、`internal/database/cp1_regression_test.go`、`internal/ingest/coordinator_micro_scrape_and_union_test.go`、`internal/thumbnail/pillar1_test.go`、`internal/httpserver/invariants_gate_test.go`。

### 4.2 `syncUnionZipIndexesTx` 生成联合书 `BookVersion` 且严禁跨副本拷贝 EPUB 索引
- **契约红线**：
  - `syncUnionZipIndexesTx` 继承物理源归档索引时必按**联合书自身字段**计算目标 `BookVersion(book)`，并在获胜物理源切换时失效旧联合索引；强制重建归档索引（`internal/maintenance/manager.go`）必联动清理 `UnionBookSourceIDs` 防重新继承陈旧索引。
  - **EPUB 索引物理绑定红线**：全量与局部联合刷新**仅限非 EPUB** 按同 `source_size` 继承 `zip_indexes`；EPUB 索引与版式探测严格绑定各自物理副本，严禁跨副本拷贝。
- **易踩坑与破坏面**：原样拷贝物理书 `version` 或切源未清旧索引会致缓存击穿或展示旧页表；跨副本拷贝 EPUB 索引会致版式/章节错乱。
- **守卫单测**：`internal/database/union_test.go`、`internal/database/epub_test.go`。

### 4.3 联合库进度合并以较新 `updated_at` 为准且受重置墓碑原子约束
- **契约红线**：
  - 联合书与物理副本双向合并进度（`internal/database/union_progress_zip.go` `inheritUnionProgressTx`/`inheritUnionProgressChunked` 及 `internal/database/union_scoped.go` `inheritUnionProgressScopedTx`）以较新 `updated_at` 获胜；除分块读过滤外，`writeUnionReadProgressTx`/`writeUnionPageProgressTx` 写入事务内必以 `WHERE NOT EXISTS` 原子校验 `book_read_progress_tombstones`，防并发重置后的旧进度复活。
  - **物理源墓碑优先继承与清理顺序红线**：全量、分块与局部联合刷新均须先执行 `queryUnionReadProgressTombstonesToInherit`/`queryScopedUnionReadProgressTombstones` 与 `writeUnionProgressTombstonesTx`，将物理源 `book_read_progress_tombstones` 继承至联合层并清除 `updated_at <= deleted_at` 的陈旧联合进度（原子拒绝覆写更晚的并发联合进度），再落盘进度合并；`internal/archive/comicinfo_cache.go` 同步物理/联合卷元数据与状态时须校验校准后的 `BookVersion`。
- **易踩坑与破坏面**：盲取最大页码、`INSERT OR IGNORE` 忽略时间戳、漏先继承物理源墓碑清除陈旧联合进度或省略写入期原子墓碑守卫，会令重置未读或跨设备回退后的旧进度覆写复活。
- **守卫单测**：`internal/database/union_test.go`、`internal/database/stateful_catalog_sim_test.go`、`internal/archive/prefetch_and_range_budget_gate_test.go`。

### 4.4 联合库解绑/停用/删除写回物理源、`imported_file` 封面保护与收藏夹/阅读列表隐身隔离
- **契约红线**：
  - **4 处写回顺序**：`deleteUnionCatalogRows`、`DeleteLibrary`、`writebackDepartingUnionSeriesTx` 与 `writebackDepartingUnionBooksTx` **必在 `queryImportedCoverRefs` 与 `DELETE FROM books/series` 前**写回收藏夹/阅读列表/`one_shot_override`/锁定元数据/`explicit_empty`/手动或 Agent 绑定及 `imported_file` 封面，防误删磁盘封面。
  - **非破坏性合并与 NSFW 单调**：禁覆写 `*_lock = 1`、`manual`/`agent` 绑定或手工封面；未锁 `is_nsfw` 单调只升不降（仅 `NSFWLock` 可降）；写回 `bgm_is_nsfw=1` 须同事务升所属系列 `is_nsfw=1`；以 `ComicInfoStatus == "parsed"` 保未锁 `Summary`/`ReleaseDate`/`ISBN` 并回写 `manual`/`agent` 卷封面。
  - **三分支权限与防探测**：`replaceCollectionSeriesTx`/`replaceReadListBooksTx` 保留不可见条目；解绑写回①有物理权展开已授权物理源②仅联合权无损写回物理源（读路径/Kobo 隐身）③无权跳过；非管理员新增 ID 验 `l.enabled` 且非 `union_layers`，静默拒隐藏成员 ID。
- **易踩坑与破坏面**：先删联合行再写回会级联清空用户状态并误删导入封面；覆写物理锁、漏升物理系列 NSFW 或未锁 `0` 降级会破坏锁定或泄露成人内容；跳三分支策略会塞满 `filtered: true` 或令仅授权联合库用户丢收藏；未拦隐藏成员 ID 会让普通用户借 `PATCH` 探测隐藏库。
- **守卫单测**：`internal/database/union_writeback_metadata_test.go`、`internal/database/union_writeback_progress_and_dissolve_test.go`。

---

## 5. 零隐式拆包、归档流式容错与实时监听

### 5.1 扫库、刮削、浏览、Kobo `library/sync`、`HEAD /download`、冷 EPUB 预取与 OPDS 零隐式拆包
- **契约红线**：
  - **空挂载点保护与零隐式拆包**：`internal/scanner/manager.go` 对已有书籍的 115、本地/SMB、WebDAV 与 Google Drive 根目录返 `0` 项一律拒提交防断连清空；本地目录读经 `readLocalScanFS` 有界槽且零持锁并过滤系统垃圾目录；`internal/maintenance/manager.go` 显式索引/封面维护统一传 `WithoutComicInfoCaching` 禁顺带改写元数据；五源物理零拆包合同由 `internal/testutil/unpacktrap`（`localfs.OpenBook` 钩子 + `chmod 0o000`/SAF/WebDAV/115/Google Drive）实时守卫。
  - **Rclone Crypt 透明只读解密与 Google Drive 读写分离边界**：`internal/cryptwrap`（与 `internal/gdrive` 独立于 `internal/archive` 防违反 `scanner !-> archive`）扫库期 `DecryptEntryMeta` 零字节解密并 `norm.NFC` 归一（严禁改动 `NormalizeUnionSeriesPath`），遇 `rawSize <= 32` 标记 `need_size_calibration=1` 禁调 `DecryptedSize`，首读经 `EnsurePlainSize` 先调底层元数据校准后再流式解密；`DecryptedReaderAt` 恒位于 `1 MiB` 密文 Range 磁盘缓存之上（零明文落盘）。`internal/gdrive` 扫库懒加载裸 `rclone/backend/drive` `ListR`（`skip_gdocs="true"`、零 `rclone.conf`、启动零联网、禁外包 `crypt.Fs`）并解引用快捷方式 `fileId`，读页走 `fileId` `O(1)` Range 直读。
  - **Kobo 只读零拆包/转码与元数据导出零拆包**：`kobo_sync.go` 与 `HEAD /kobo/{token}/v1/books/{id}/download` 仅读已缓存元数据或 `os.Stat` 已落盘 KePub 大小，严禁调用任何转码/自动预转码入口（详见 04 §5.4）；重复漫画排查日志导出（`BuildDuplicateAuditReport`）与 `ComicInfo.xml` 流式打包导出（`ExportComicInfoZip`）仅读主库 SQLite 元数据并硬滤 `libraries.provider_type <> 'union'`，严禁读取归档内部字节或误报虚拟联合库副本。
  - **50 万卷 `ComicInfo.xml` 批量 ZIP 导出**：`ExportComicInfoZip`（`internal/extmeta/comicinfo_export.go` `streamingZipWriter`）将中央目录溢出至临时文件流式回写（禁 `archive/zip.Writer` 堆内存积攒），前端走浏览器原生流式下载（禁 `fetch().blob()`）。
  - **EPUB 与 OPDS 边界**：下卷预取跳过冷 EPUB；`epub.readMetadata` 仅读 `container.xml`/`encryption.xml`/OPF。OPDS 冷书禁同步拆包（走 `opdsIndexSem`）；摘要**禁输出 `"Progress: N of M"`**；预取/重读不降级已完成态。冷书（`PageCount == 0`）仅在 `/api/v1/books/{bookID}/pages` 建索引后经 `sse.PublishMatching` 补发 `BookChanged` SSE。
  - **远端挂载零拉页、物理隔离与流式 `/file` 恢复**：`internal/remotemount` 扫库/增量同步、`UD-01` 空根拒删空、书架/详情、OPDS、Kobo `library/sync`/`HEAD`、冷封面与 `HEAD /api/v1/books/{id}/file` 均零远端拉页/零全包拉取（由 `remotemountmock` 守卫），生命周期严守 `lifeMu` + `wg` 零泄漏停服；`GET /file` 经 `OpenVirtualBookStream` 支持 `remote_ma` 透传流与 `suwayomi` 低优限速（`netlimit.WithLowPriority`）`zip.Store` 流式打包（`io.Pipe` 断连即时取消零泄漏）；`WithPhysicalArchiveOnly` 拦截虚拟单册返 `ErrVirtualRemoteBook`（Kobo 虚拟 `.epub` 返 `404`）；`mount_export.go` 与 `unlockBookArchiveHandler` 严守 1-Hop 仅物理源（`AllowedInDownstreamMountExport`）、`allow_downstream_mount`、`UserScope` 与 `can_mount`（`cid:` 键集分页禁读 `zip_indexes.index_json`）。
  - **存储源能力矩阵与归档唯一物理直连出口**：`internal/providercap` 以零依赖 fail-closed 8×2 矩阵定义各 `provider_type` 能力并经 `Library.Caps()` 驱动上层业务（AST 门禁 `TestArchitectureProviderCapabilityDisciplineGate` 禁裸字符串分支与空壳构造）；`internal/archive/reader_opener.go` 明文与加密双路径统一汇聚 `openPhysicalRawHandle`（显式四物理源分支、虚拟返 `ErrVirtualRemoteBook`、联合返 `sql.ErrNoRows`、未知源返 `ErrUnsupportedProvider`，零 `default: Provider115` 兜底，Range 盘缓存仅存密文块）。
- **易踩坑与破坏面**：Kobo 同步/HEAD 或后台预取隐式拆包会打爆 115/WebDAV 限速与磁盘；元数据导出若混入 `provider_type='union'` 或拆包读取归档会误报联合库孤本诱导误删并触发风控；OPDS 输出 `"Progress: N of M"`、暴露冷书直链或无界建索引会致客户端误跳末页、打爆存储或将已读降回未读。
- **守卫单测**：`internal/httpserver/invariants_gate_test.go`、`internal/httpserver/v40_w2a_test.go`、`internal/httpserver/v28_opds_test.go`、`internal/httpserver/kobo_sync_protocol_test.go`、`internal/httpserver/kobo_download_and_kepub_test.go`、`internal/archive/epub_test.go`、`internal/cryptwrap/cryptwrap_test.go`、`internal/gdrive/gdrive_test.go`、`internal/database/duplicates_export_test.go`、`internal/extmeta/comicinfo_export_test.go`、`internal/httpserver/metadata_tools_export_test.go`、`internal/scanner/zero_unpack_contract_test.go`、`internal/scanner/zero_unpack_five_sources_test.go`、`internal/testutil/unpacktrap/trap_test.go`、`internal/testutil/remotemountmock`、`internal/remotemount/remotemount_test.go`、`internal/archive/virtual_provider_test.go`、`internal/httpserver/mount_export_test.go`、`internal/httpserver/remote_mount_contract_test.go`。

### 5.2 OPDS `?convert=jpeg` 必须校验 40M 像素上限与并发信号量
- **契约红线**：`convertImageToJPEG`（`internal/httpserver/opds.go`）解码整图前必先 `image.DecodeConfig` 拦截超 `maxResamplePixels`（`40,000,000`，16-bit PNG 减半）或宽高 `> 65535` 像素炸弹，复用 `lowBandwidthWorkers` 限并发并将透明 PNG 合成至白底。
- **易踩坑与破坏面**：直接全量 `image.Decode` 会令单张超大 PNG 致 NAS/Android OOM 崩溃；跳过白底合成使透明图变纯黑。
- **守卫单测**：`internal/httpserver/v40_w2a_test.go`。

### 5.3 网络/超时/取消错误严禁误判为 `422` 格式错或密码错，取消不写占位图与 `ERROR` 日志
- **契约红线**：归档读取（`internal/archive/zip.go`、`rar.go`、`gdrive_reader.go`、`range_reader.go`、`reader_opener.go`）经 `trackingReaderAt`/`rarReadTracker`、`wrapRemoteIOError` 与 `isTransportOrContextError` 保留传输/超时/取消错，严禁包装成 `ErrInvalidZIP`/`ErrInvalidRAR`/`ErrInvalidEPUB` 或 `ErrArchivePasswordInvalid`；`gdrive.Manager.OpenRawRangeByFileID` 对齐 `115`/`webdav` 限读 `io.LimitReader(expected+1)`、拒收越界/偏移 `200 OK`（返 `ErrRangeNotSupported`）与残缺 `206`（防毒化 `cache/range/`）；`internal/remotemount` 经 `wrapRemoteDoError` 脱敏同时保留 `context.Canceled`/`DeadlineExceeded` 错误链；`ctx` 已取消时缩略图与归档接口直接终止，不写 `200` 占位图也不打 `ERROR` 日志。
- **易踩坑与破坏面**：网络抖动、残缺 `206` 短读或快速滑页取消会被误判为归档损坏/密码错、污染磁盘分块缓存、缓存脏占位图或刷爆诊断 `ERROR` 日志。
- **守卫单测**：`internal/archive/pillar3_test.go`、`internal/gdrive/gdrive_test.go`、`internal/remotemount/review_regression_test.go`、`internal/httpserver/v40_w2a_test.go`、`internal/webdav/client_test.go`。

### 5.8 PDFium WASM 缓存与句柄归还、`watch-agent` 顶层早分流与全仓零重型 `func init()`
- **契约红线**：
  - **PDFium 共享编译缓存与句柄释放**：`internal/archive/pdf_render.go` 经 `sync.Once` 共享 `sharedPDFCompilationCache()` 并以 `pdfInitMu` 防并发重复 JIT；单个 `pdfRenderer.close()` 仅关自身 `r.pool`，**严禁关闭共享编译缓存**。**每次请求归还 WASM worker 前必关闭 `FPDF_DOCUMENT` 与请求级 `ReaderAt`**，严禁跨请求滞留网盘 `Range` 句柄。
  - **测试库克隆边界**：`database.OpenTestStore` 受 `testing.Testing()` 守卫禁入生产；Schema/迁移/漂移/池恢复/回填单测必直调原始 `database.Open()`。
  - **`watch-agent` 第 1 行早分流与零重型 `func init()`**：`cmd/server/main.go` `main()` 第 1 条语句必为 `if isWatchAgentInvocation(os.Args, os.Getenv) { os.Exit(runWatchAgent(watchAgentArgs(os.Args), os.Getenv)) }`；生产代码除既定白名单外严禁新增 `func init()`，重资源统一 `sync.Once` 懒加载。
- **易踩坑与破坏面**：删编译缓存或误关全局缓存会令单测耗时暴涨或 PDF 全线失败；未释放请求级句柄会泄漏远程连接并串读；`isWatchAgentInvocation` 后移或新增重型 `init()` 会令轻量侧车拉起主库与数 MB 权重。
- **守卫单测**：`internal/archive/pdf_test.go`、`internal/database/testopen_test.go`、`cmd/server/watch_agent_test.go`、`internal/httpserver/invariants_gate_test.go`。

### 5.13 手动扫库偏好解耦、混合联合库首卷按物理源过滤零网盘拆包与手动刮削顺延链排序
- **契约红线**：
  - **混合联合库首卷物理源过滤与 `WithLocalReplicaOnly` 双守卫**：`thumbnail.BatchManager.StartMissingUnboundFiltered` 必按系列首卷（`idx_books_series_eff_number`）所属最高优先级启用物理库 `provider_type` 区分本地/网络系列（无启用源 `NULL -> 'none'` 跳过且不扣远端配额，兼容旧空串 `'' -> '115'`）；本地入选系列运行时强制携带 `archive.WithLocalReplicaOnly(ctx)`（`resolveCandidates` 与 `openBookReaderAtWithSize` 双守卫，无本地副本返 `ErrLocalReplicaUnavailable` 静默跳过），即使本地副本损坏/缺失/并发切源也**严禁回退拆包 115/WebDAV 归档**。
  - **离线扫库解耦、Stage 3 缺失不阻断 Stage 4 与手动刮削顺延链排序**：手动扫库偏好独立存 `library_sweep_prefs`（零 `shelf_revision.catalog` 递增，与 `library_schedules` 互不覆盖）；`pipeline.Manager.StartSweep` 恒走纯离线（`allowOnline = false`），无就绪离线索引时 Stage 3 跳过但**严禁提前 `return` 阻断已勾选的 Stage 4 补封面**。手动刮削弹窗 `openBangumiMatchModal` 按当前库 `libraryChains` 顺延链置顶默认选中首个就绪源（有存量同名候选保持 `'bangumi'`），点击自动匹配立即置 `userTriggeredSearch = true` 防异步覆盖。
  - **联合库成员层能力判定禁依赖 `UserScope` 裁剪后的 `UnionLayers`**：联合库虽已禁接虚拟源（见 `§4.1`），上层路径判定联合库各物理层类型（如本地 vs 网盘物理批拆包守卫）仍须统一经 `Store.UnionLibraryLayerProviders`/`UnionLibraryLayerProvidersMap`（仅回传 `{ProviderType, Enabled}` 且不泄露成员库 ID）并结合 `providercap.Spec` 判定，严禁依赖经子账号 `UserScope` 裁剪后的 `UnionLayers` 列表。
- **易踩坑与破坏面**：偏好混写 `library_schedules` 会篡改定时任务；按 `series.library_id` 判定或漏传 `WithLocalReplicaOnly` 会令混合联合库本地补封面静默拆包网盘触发风控；无离线索引提前 `return` 会使本地扫库 0 封面。
- **守卫单测**：`internal/database/sweep_prefs_test.go`、`internal/archive/union_failover_test.go`、`internal/thumbnail/batch_test.go`、`internal/pipeline/manager_test.go`、`internal/httpserver/admin_sweep_test.go`、`internal/httpserver/invariants_gate_test.go`、`internal/database/storage_remote_mount_test.go`、`internal/httpserver/remote_mount_contract_test.go`、`scripts/ui-libraries-sweep-pipeline.test.cjs`、`scripts/ui-scrape-manual-search-modal.test.cjs`、`scripts/ui-scrape-batch-and-sidecar-modal.test.cjs`。

### 5.17 单压缩包多子文件夹虚拟分话零隐式拆包、正交进度聚合与跨包连读
- **契约红线**：
  - **正交 Schema 与物理纯度**：`migrations_v413_virtual_chapters.go` 以常量默认值 O(1) 追加 `books.(virtual_chapters_state, virtual_chapters_count)` 并排除于 `shelfBookUpdateTriggerColumns`（零增 `shelf_revision.catalog`）；`book_virtual_chapters` 用 13 位 TSID（入 `SeedTSIDFloor`）并挂 `parent_book_id ON DELETE CASCADE`；`Store.BookByID` 严守物理纯度，`VirtualChapterByID` 委派父书继承 `UserScope`/隐藏库/NSFW；文件变更重置旧行，`ReplaceBookVirtualChapters` 按 `folder_prefix` 复用 `vc_id` 保进度。
  - **零拆包、Layout A 边界与三入口**：扫库/书架/列表/冷封面/OPDS 列表禁拆包；`archive.AnalyzeVirtualChaptersFromPages` 仅处理 ZIP/CBZ 与非固实 RAR/CBR（剥单根前缀、滤隐藏/`<2` 图/嵌套包，强制 `>= 2` 连续页段）。仅允许①首读 `GET /books/{id}/pages` 懒识别、② `POST /books/{id}/virtual-chapters/parse`、③ 管理员 `VirtualChaptersBatchManager`（远端/含远端联合库缺 `confirmRemoteTraffic=true` 返 `409`，`<= 10 Hz` 节流保首尾帧）。
  - **聚合、连读与媒体**：`UpdateVirtualChapterReadProgressWithResult` 单事务写分话进度并原子聚合父书 `book_read_progress`；默认 `GET /series/{id}/books` 与 OPDS 走 `SeriesFlattenedBooksPage` 就地展开（`?collapseVirtualPacks=true` 返物理聚合），`/previous`/`/next` 跨包连读，`/file` 返 `409`；单页收藏换算父书绝对页码，分话封面走分代 `derived/e<epoch>/vc/` 且冷缺失零拆包。
- **易踩坑与破坏面**：触发器纳入 `virtual_chapters_*` 致首读刷爆 `shelf_revision`；`BookByID` 混入分话破坏 Kobo/9 维守恒；绕过 `confirmRemoteTraffic` 或递归嵌套包触发风控/OOM；漏父书鉴权致越权读页。
- **守卫单测**：`internal/archive/virtual_chapters_test.go`、`internal/database/virtual_chapters_test.go`、`internal/app/virtual_chapters_batch_test.go`、`internal/httpserver/virtual_chapters_test.go`。
