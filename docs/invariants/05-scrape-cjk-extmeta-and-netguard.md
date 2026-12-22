# 05 · 离线刮削、CJK/Unicode 规范化、扩展元数据与 SSRF 底座契约

> 返回总纲：[docs/INVARIANTS.md](../INVARIANTS.md) ｜ 关联就近指南：[internal/bangumi/AGENTS.md](../../internal/bangumi/AGENTS.md)、[internal/extmeta/AGENTS.md](../../internal/extmeta/AGENTS.md)

## 5. 离线刮削、侧车索引与网络安全底座

### 5.5 元数据顺延链、`metadata_default_chain`、书库离线源导出与 `book_progress` 归属者校验契约
- **契约红线**：
  - **顺延链版本与全局默认链 `metadata_default_chain`**：`metadataChainSourceVersion`（与 `internal/extmeta/manager_sync.go` 同步状态联动）仅含 `enabled`/`ready`/`import_covers`/`schema_type` 四项结构字段，严禁混入 `local_sha256`/`remote_etag`/时间/计数等动态字段；隐藏库（`enabled = 0`）不计提醒（`needsRematch = false`），支持 `dismiss`。`settings.metadata_default_chain` 作为未单独配置 `library_metadata_sources` 的新书库与跨包回退链单一真相源（被 `internal/extmeta`、`internal/bangumi`、`internal/thumbnail`、`internal/httpserver` 共同读取），置顶（`PinMetadataSourceToTop`）保留既有 Bangumi 兜底且删除/卸载元数据来源时须同步剔除悬空源 ID。
  - **书库转离线源（`ExportLibraryToSQLite` / `ConvertLibraryToSource`）单飞、零拆包与隐藏库隔离**：保持默认 `coverMode = "all_covers"` 与 `includeReadingProgress = false`（分享模式严禁建 `book_progress` 表或写导出者身份），导出与转换受 `Manager` 原子单飞锁（`ErrLibraryExportInProgress`）保护防并发落盘爆仓；物理库筛选严格限定 `enabled = 1 AND provider_type <> 'union'` 且父联合库未隐藏（显式传入隐藏书库 ID 一律拒返 `ErrInvalidConfig`），全程零归档拆包、零外网请求。
  - **离线源 `book_progress` 归属者校验回填**：仅 `includeReadingProgress = true` 时在导出库 `meta` 表写入 `progress_owner_user_id` 与 `progress_owner_username`。`applyOfflineHits` 回填前须经 `resolveProgressBackfillUserID` 严校归属（交互刮削仅允许当前显式用户匹配导出者，后台无用户上下文仅允许单管理员自用实例且该管理员匹配导出者，匿名无归属或跨实例同名 `admin` 异用户名一律 fail-closed 跳过），`StartMultiScrape` 严禁为无 `UserScope` 的后台调用伪造 `"admin"` 上下文，`BackfillBookReadProgressIfNewer` 对空 `userID` 拒绝写入且尊重墓碑与目标页数钳位。
- **易踩坑与破坏面**：混入动态字段或漏滤隐藏库致幽灵提醒或隐藏库内容混入置顶离线源污染可见库；缺单飞锁并发导出打爆磁盘；省略归属者用户名比对会在两台同用 `user_id="admin"` 的服务器间将 A 的阅读进度串写给 B；删除源漏清理 `metadata_default_chain` 留下悬空项。
- **守卫单测**：`internal/httpserver/metadata_chain_test.go`、`internal/extmeta/library_export_test.go`、`internal/httpserver/library_export_source_test.go`、`scripts/ui-libraries-sweep-and-watch.test.cjs`。

### 5.7 外部入库离线微刮削让位契约与 Bangumi `1010` 版本关系隔离
- **契约红线**：`ScrapeSeriesIDsOffline` 仅纯离线（`allowOnline = false`）、**不写 `bangumi_scrape_runs`**，管理员 `StartMultiScrape` 时主动让位并将未处理系列回队恢复（零 `ErrBusy`）。Bangumi `relation_type=1010`（不同版本）严格隔离于 `SeriesBookRelations.Versions`，**永不入 `automaticBookRelations`（`isSupplementRelation(1010) == false`）**，仅显式高规格版本上下文按条件穿透。
- **易踩坑与破坏面**：抢占批量锁阻塞管理员操作；放开 `1010` 致普通单行本误绑完全版/新装版。
- **守卫单测**：`internal/extmeta/manager_ingest_scrape_test.go`、`internal/bangumi/book_relations_test.go`、`internal/bangumi/volume_match_test.go`、`internal/bangumi/tankobon_backfill_test.go`。

### 5.9 零拆包子卷探针、`2A` 同名刹车、`scrape_candidates_json` 清理与多源防抢绑契约
- **契约红线**：`probeSeriesVolumes` 仅经 `books INDEXED BY idx_books_series_number` 读文件名（上限 250），严禁打开归档；按话目录禁将话数比对 `total_volumes`；仅同名/`RecallTierAuthor`/灰区/缺作者时触发。`scrape_candidates_json`（Top-3）严禁入 `shelfSeriesMetadataColumns`（`01 §1.2`），绑定/解绑/非 `ambiguous` 写自动清 `'[]'`，联合库继承且优先级低于 `matched`。Bangumi 踩 `ambiguous` 时，低优先级源非高阶精确或无作者佐证命中必须丢弃严禁抢绑；详情页零横幅，弹窗优先直渲已存候选。
- **易踩坑与破坏面**：探针拆包、候选入书架触发器或放行抢绑致限速、`shelf_revision` 抖动或下游库截胡商业同名作。
- **守卫单测**：`internal/bangumi/volume_probe_test.go`、`internal/bangumi/match_decision_test.go`、`internal/extmeta/manager_chain_match_test.go`、`internal/database/scrape_ambiguous_test.go`、`internal/httpserver/v45_ambiguous_test.go`、`scripts/ui-scrape-modals.test.cjs`。

### 5.10 纯 Go `ScrapeEngine v2`（`MASM v2`、对称 INT8 量化、`1B` 跨语种字典、`3A` 音素索引与防误绑门禁）
- **契约红线**：
  - **懒加载、对称 INT8 禁 `-128` 与 CPUID 防 `SIGILL`**：`micro_engine.go` 与 `crosslingual_dict.go` 经 `//go:embed` + `sync.Once` 懒加载（零 `func init()`，`03 §5.8`；零外置覆盖与 Actions `schedule/cron`；验头与 CRC32，损坏回退）。**`.masm` INT8 权重与 Go 激活量化必严格对称落于 `[-127, 127]`（严禁 `-128`，防 `PMADDUBSW` int16 饱和）**；`dot_int8_amd64.go` 按 `cpu.X86.HasAVX2`/`HasSSSE3` 分发防无 AVX2 机 `SIGILL`，各后端与标量位级一致（`< 1e-5`）；截窗必在 `ExtractMagazineIssue` 之后。
  - **级联、装饰版式分离与 `< 0.72` 封顶**：高置信与死 OOD 短路；`FuseOrthogonalLogits` 仅按 `compatGate` 缩放正向增益、100% 留扣分（同人展/CG 封顶 `<= 0.45`）；装饰版式（全彩/双页）跨解析与评分与结构再版分离不罚主版；`rank_backfill` 未锁非空防擦除；**音素（`<= 0.66`）与作者兜底（`<= 0.62`）召回严格 `< AutoMatchMinConfidence (0.72)`**。
  - **`phonTokenNames` 禁 `'q'`、主标题免疫与双阀跨括号护栏**：动画回流与 `1B` 异译守 `primaryTitleOwners` 冲突免疫（切换/关闭清零）；**`phonTokenNames` 永禁含分隔符 `'q'`（防污持久化 `bgm_phonetic_fts`）**；伴生 FTS（禁稠密向量）无锁后台原子切换。`stripStructuredCatalogPrefix` 按“ASCII 编号 + 下游非噪声方括号”双阀剥离扫者编号（护含字母数字合法书名），在 `ParseSeriesHybridWithEngine` 与 `extmeta` 推理前同步执行；`hasUnbalancedOrCrossingBrackets` 在 `Titles`/`AltTitles`/`Authors` 与 `ParseFilename` 拦截跨界/未闭合脏切分与噪声单字碎片；守续作/外传防吞并、无作者短词封顶（`<= 0.65`）与 `2A` 同名决胜。
- **易踩坑与破坏面**：`-128` 或绕过 CPUID 致失真/`SIGILL`；含 `'q'` 毁持久化音素索引；召回破 `0.72` 或拆双阀/跨括号护栏致误绑与召回雪崩。
- **守卫单测**：`internal/bangumi/micro_engine_test.go`、`internal/bangumi/parser_test.go`、`internal/bangumi/parser_hybrid_test.go`、`internal/bangumi/v2_infra_test.go`、`internal/bangumi/wave_r2_test.go`、`internal/bangumi/wiki_test.go`、`internal/bangumi/archive_fts_test.go`、`internal/bangumi/title_variants_test.go`、`internal/extmeta/gallery_magazine_rank_test.go`、`internal/extmeta/micro_integration_test.go`、`internal/httpserver/invariants_gate_test.go`。

### 5.12 扩展源回退、`gallery_v1` 短路、自更新/Windows 托盘交换与脱敏报错契约
- **契约红线**：
  - **扩展源回退与 `gallery_v1` 短路**：`CheckRemoteUpdate` 遇 GitHub API 限流/5xx/超时经 `shouldFallbackReleaseAPIError` 回退 `downloadUrl`（绝不放行 `ErrSSRFBlocked`/`context.Canceled`/非法 URL）；`gallery_v1` Phase 1 命中活跃 Tier-1 精确条目立即短路，**严禁**扫全量 `ext_fts`。
  - **自更新主机物理隔离、Windows 托盘/交换与脱敏报错**：三级发现（`malpha.cc` 只读指针 → GitHub API → GitHub `302` + `SHA256SUMS`，父超时预算大于探测总和见 `01 §3.4`，Android 端同规则见 `06 §6.12`）：**`isAllowedMirrorURL` 与 `isAllowedUpdateURL` 物理隔离，`malpha.cc` 严禁进入 `allowedUpdateHosts`，二进制包与 `SHA256SUMS` 100% 锁定 GitHub 官方主机**，非授信 URL fail-closed，严禁读 OS/Windows/WinHTTP/env 代理；合法 SemVer 且指针 `<= cur` 才短路标 `PointerOnly`（回滚/`dev` 自动补水），写缓存派独立短超时；统一零隐私 UA `MangaAlpha/<ver> (<goos>/<goarch>; docker|binary)`。**Windows 托盘窗禁 `HWND_MESSAGE`**（须隐藏顶层窗收 `TaskbarCreated` 与 `WM_ENDSESSION` 关机落盘），`-H=windowsgui` 防无效 `Stdout`；`ApplyWindowsSwap` 先改名 `.exe.old` 并于拉起失败 `rollback()`。**`updater.UpdateError` 仅输静态中文与白名单错误类，禁拼路径/URL/stderr**；`diagnostics.Recorder.shouldKeep` 白名单留痕并短窗限流同卷同错码。
- **易踩坑与破坏面**：镜像入下载白名单或报错泄隐私致供应链风险；`HWND_MESSAGE` 致资源管理器重启丢图标且关机不落盘；交换漏回滚丢可执行文件。
- **守卫单测**：`internal/extmeta/release_api_fallback_test.go`、`internal/extmeta/gallery_shortcircuit_test.go`、`internal/updater/updater_v45_test.go`、`internal/updater/updater_test.go`、`internal/updater/apply_swap_test.go`、`internal/diagnostics/diagnostics_test.go`、`internal/httpserver/selfupdate_test.go`、`internal/httpserver/invariants_gate_test.go`。

### 5.14 `1A` 封面语义、认证限流与防互踢会话、KMReader `null` 过滤与 `gallery_v1` 副标隔离
- **契约红线**：
  - **单卷封面零跨级借用与 `1A` 三态**：`writeKomgaThumbnailFallback` 分三态（预热 `503`、`?placeholder=1` 返 `200` 透明 `1×1` PNG `private, no-store`、裸/`?placeholder=0` 返 `404`），前端回退禁剥 `defer` 重拉。**全协议 4 端点单卷封面严禁借用系列封面**：`komgaBookThumbnail`/`opdsKomgaBookThumbnail`/`opdsSuwayomiChapterThumbnail`/`koboThumbnail` 经全包 AST 门禁**严禁调 `GetForThumbnail`/`thumbs.Get`/`serveSeriesThumbOrPlaceholder`/`serveKomgaSeriesThumb`**；提系列首卷同步双写第 1 卷 `book_thumbnails`；`batch_book_covers` 无论 `Force` 先 `HasBookMetadataCover` 护自定义/元数据封面；`komgaBookPageThumbnail` 与 `komgaPageImageHead` 仅读缓存页（零拆包/零写进度）。
  - **认证并发帽、封禁保护、三段式鉴权与 Komga v2/分类**：`argonSem` 限 **4 并发**防登录 OOM；`authRateLimiter` 满容淘汰**仅驱逐未封禁条目**。`checkSameOriginCSRF` 接入 `trustedProxies` 归一 IPv6 与默认端口，仅对只读 `POST /api/v1/{series,books}/list` 放行非跨站非简单表单（拒绝 `Sec-Fetch-Site: cross-site`、非同源/`Origin: null` 与 `application/x-www-form-urlencoded`/`multipart/form-data`/`text/plain`）纯 `Referer` JSON 请求，写接口与登出零放宽。鉴权三段式：① `X-API-Key`/`Bearer` 最高优先 Fail-Closed（禁回退/签 Cookie）；② 同号有效 Session O(1) 快路径（0 哈希/0 限流/不降 `remember=1`/不写 `Set-Cookie`）；③ 显式 `Basic` 跳过异号旧 Cookie 且 Fail-Closed，非媒体 API 经 `basicAuthFlight` 签/复用 `remember=0` 会话。**Komga v2 过滤先剥 JSON `null` 兄弟占位键**、清 `anyOf`/`allOf` 空 `libraryId`、兼容未存字段不塌缩 `ConstFalse`。分类 6 接口有界早停并按 ASCII 小写折叠匹配 SQLite `COLLATE NOCASE`（禁 `strings.EqualFold`）；`!ShowNSFW` 走相关 `NOT EXISTS`；DB/HTTP 共享页大小与偏移钳制。`gallery_v1` 副标碎片与主核心键隔离，`selectGalleryMatch` 先滤 `active` 再守冲突并复核双社团-作者音素。
  - **管理路由与用户历史记录恢复权限隔离**：`internal/httpserver/admin.go` 管理写路由必守 `requireAdmin` 与同源 CSRF；`internal/httpserver/retained_records.go` 详情页探测与恢复严格按 `UserScope` 隔离——普通非管理员子账号仅可恢复**本人**阅读进度，严禁跨权恢复人工元数据、自定义封面、他人进度及未授权/NSFW 条目。
- **易踩坑与破坏面**：单卷借系列封面污染缓存；淘汰已封禁键绕过暴力破解防护；不剥 `null` 兄弟键令 KMReader 条件筛选恒空。
- **守卫单测**：`internal/httpserver/kmreader_test.go`、`internal/httpserver/security_test.go`、`internal/httpserver/third_party_client_contract_test.go`、`internal/httpserver/invariants_gate_test.go`、`internal/database/perf_query_plan_gate_test.go`、`internal/database/v451_sort_filter_auth_test.go`、`internal/extmeta/gallery_v451_fix_test.go`、`scripts/invariants-gate.test.cjs`、`scripts/ui-series-and-covers.test.cjs`。

### 5.15 `netguard` 安全底座、`cjk.FTSSeparator`、Unicode 规范化与 Sidecar 外科修补契约
- **契约红线**：
  - **公共 `netguard` 底座与零 `init()`**：SSRF 与流式下载统一经纯标准库 `internal/netguard/ssrf.go`（零 `func init()`），拦非规范 IPv4，默认兼容 Fake-IP（可经 `FK115_SSRF_STRICT_FAKE_IP` 收紧）；大下载与外链拉取（含 `internal/extmeta/cover.go` 封面拉取与 `internal/extmeta/manager_sync.go` 离线源同步）走 `NewSafeDownloadClient`（`Timeout: 0` + `ResponseHeaderTimeout: 30s`）+ `NewIdleTimeoutReader`，Bangumi 限下载 `2 GiB`/解压 `4 GiB`/单行 `32 MiB` 且官方源检 SHA-256；`cd2watch`/`watch-agent` 禁 3xx 自动跳转防泄 `Authorization`。
  - **双池会话、尾缘监控与刮削递补**：`auth_sessions` 实行 `remember=1`/`remember=0` 双池独立淘汰（Basic 写 `remember=0` 不挤长会话）；`norm_release_date` 非法日期返 `NULL`；`ResolveKoboDeletableComic` 验库/NSFW 权或既有 entitlement（批上限 `500`）；`bookCacheCandidates` 次级仅同尺寸非 EPUB 同格式。`ingest` 超深/超量递归触发前缘立扫 + 尾缘补扫；`linuxWatcher` 于 `IN_MOVED_FROM` 摘 `subWDs` 并经 `renameGen`/`pendingInitRewalk` 闭环。Bangumi 同名异作者自动匹配恒 `false`（`<= 0.65`），`best = qualifiedHomonyms[0]` 仅 `!candidatePassesMatchThreshold` 递补。
  - **`cjk.FTSSeparator` 四包三库锁与 Sidecar 修补**：**`cjk.FTSSeparator = "\u2C00"` 为四包三套持久化 FTS5 共享哨兵，严禁擅改码点或放行查询（变更须同步递增三库版本并保 `FTSQueryPhrase(FTSSeparator) == ""`）**。`internal/cjk/unicode_norm.go`（零 `init()`）仅做半角片假名+浊点 → `norm.NFC` → 康熙部首白名单，**严禁全局 `NFKC` 且严禁触碰 `NormalizeUnionSeriesPath`**；**`internal/bangumi` 严禁反向导入 `internal/extmeta`**。侧车锁 `ext_fts.rowid = ext_entries.rowid`，`patchGalleryV1SidecarUnicode` Phase 1 无锁扫上游，Phase 2 仅首尾 `< 0.5ms` 持 `m.mu.Lock()` 维护 `m.patching[id]` 并经 `unloadSource`/`loadSource` 释放 `immutable=1` 句柄，生产禁全表 `integrity-check`（`02 §2.8`），异常回滚降级 `.staging` 重建。
- **易踩坑与破坏面**：改 `FTSSeparator` 割裂三库索引；给 `NormalizeUnionSeriesPath` 加 NFC 致联合库断链；反向导入或长持 `m.mu.Lock()` 破门禁并冻结全服。
- **守卫单测**：`internal/netguard/ssrf_test.go`、`internal/cjk/cjk_unicode_test.go`、`internal/database/auth_test.go`、`internal/database/union_test.go`、`internal/database/search_fts_test.go`、`internal/httpserver/invariants_gate_test.go`、`internal/ingest/coordinator_test.go`、`internal/fswatch/watcher_linux_test.go`、`internal/cd2watch/cd2watch_test.go`、`cmd/server/watch_agent_test.go`、`internal/bangumi/archive_index_test.go`、`internal/extmeta/sidecar_patch_test.go`。

### 5.16 Bangumi `ArchiveIndex` `< 5ms` 启动、两阶段异步升级与 `ftsReadMu` 句柄闭环契约
- **契约红线**：
  - **启动 `< 5ms` 两阶段异步升级**：`NewArchiveIndex` 与 `openExistingIfPresent` 经 `mountAndScheduleUpgradeIfNeeded` 主线程仅只读挂载（`< 5ms`），**严禁同步跑**大表迁移或 FTS 重建。升级交独立 `upgradeWg`（配 `WaitForBackgroundTasks(ctx)`）后台两阶段：Phase 1 独立只读预计算不断流；Phase 2 排空 FTS 后短持 `ftsReadMu.Lock()` 关旧句柄、单事务写入并 `defer` 无条件重挂只读 `a.db` 再对齐 FTS。
  - **单趟预加载与严格锁序**：`idx_bgm_subject_relations_rel` 建出前（`02 §2.8`）禁对 `related_subject_id` 写关联 `EXISTS`/`IN`，必经 `preloadChildTankobonIDs` 单趟预加载并配 `_repair_ids` 清 `bgm_terms`。锁序严守 **`无锁 WaitGroup.Wait() -> ftsReadMu（外）-> mu（内）`**；`a.db`/`a.ftsDB` 全部并发读必持 `ftsReadMu.RLock()`，禁持未 `Scan` 的 `QueryRowContext` 嵌套查 `getPrimaryTitleOwners`；热替换与 `Close()` 先无锁排空 `upgradeWg`/`updateWg`/`ftsWg` 再按 `ftsReadMu.Lock() -> mu.Lock()` 关旧句柄。
- **易踩坑与破坏面**：启动同步迁移卡死监听；读漏 `ftsReadMu.RLock()` 或未排空 WaitGroup 致 `database is closed` 竞态或 Windows 替换失败。
- **守卫单测**：`internal/bangumi/archive_index_test.go`、`internal/bangumi/archive_fts_test.go`、`internal/bangumi/legacy_upgrade_test.go`、`internal/httpserver/invariants_gate_test.go`。
