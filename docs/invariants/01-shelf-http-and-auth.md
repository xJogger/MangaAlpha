# 01 · 书架缓存、HTTP 缓存键、连接池与鉴权契约

> 返回总纲：[docs/INVARIANTS.md](../INVARIANTS.md) ｜ 关联就近指南：[internal/database/AGENTS.md](../../internal/database/AGENTS.md)、[internal/httpserver/AGENTS.md](../../internal/httpserver/AGENTS.md)

## 1. 书架缓存与 `shelf_revision` 边界

### 1.1 只读 GET 端点严禁递增 `shelf_revision.catalog`
- **契约红线**：书架浏览、详情加载、缩略图拉取、页图读取及 Kobo 同步清单均属只读热路径；内部懒写回（如公开 Bangumi 封面落盘、缓存访问时间记录、Kobo 同步点提交）严禁修改受触发器监控的 `series_metadata` / `book_metadata` 列或递增 `shelf_revision.catalog`。
- **易踩坑与破坏面**：冷封面拉取顺带执行 `UPDATE series_metadata SET bgm_cover_path=...` / `updated_at=...` 会反复清空进程内 `groupedShelfCache` 与 `shelf_cache` 并诱发后台 `WarmShelf` 雪崩，大库列表延迟飙升。
- **守卫单测**：`TestInvariantReadOnlyEndpointsNeverBumpShelfCatalog`（`internal/httpserver/invariants_gate_test.go`）、`TestPublicBangumiCoverSkipsDBWriteSharesFlightAndUsesPublicFetcher`（`internal/thumbnail/pillar1_test.go`）。

### 1.2 元数据触发器列白名单严禁混入内部缓存路径或纯详情字段
- **契约红线**：`shelfSeriesMetadataColumns` 与 `shelfBookMetadataColumns`（`internal/database/shelf_cache.go`）仅包含直接影响书架卡片排序、筛选、分组或 NSFW 可见性的列，严禁将 `bgm_cover_path`、`ext_cover_path`、纯详情简介或整行无条件触发混入白名单；`fk115_shelf_series_update` 与 `fk115_shelf_books_update` 必须显式指定 `AFTER UPDATE OF ...` 列清单（`books` 追踪 `content_updated_at`/`sort_created_at`/`sort_modified_at` 与 `number_sort`/`number_sort_override`，排除 `short_id`、`seen_scan_id`、`size`、`updated_at` 及 `epub_*`；`series` 排除 `short_id` 与 `seen_scan_id`），确保回填 `short_id` 产生 `+0` `shelf_revision.catalog` 与 `+0` `search_fts_dirty`。
- **易踩坑与破坏面**：后台封面下载、详情补齐或短 ID 回填持续撞击 `shelf_revision.catalog`，使书架缓存命中率归零或误触发 FTS 脏队；在 `AFTER UPDATE OF` 中直接写虚拟生成列 `effective_number_sort` 会令 SQLite 建触发器失败。
- **守卫单测**：`TestShelfRevisionNarrowedTriggers`（`internal/database/shelf_cache_test.go`）、`TestShortIDBackfillZeroCatalogAndFTSDirtyDelta`（`internal/database/startup_upgrade_test.go`）。

### 1.3 单用户可见性与隐藏库隔离必须走 `VisibilityCacheKey`
- **契约红线**：
  - 单用户切换 `show_nsfw`、书库白名单或管理员隐藏书库后，缓存分区由 `Store.VisibilityCacheKey(ctx)` 隔离；严禁通过更新 `users.show_nsfw` 触发全局 `shelf_revision` 递增或在缓存键中省略 `VisibilityCacheKey`。钉住的分类筛选项缓存键（`taxonomy:tag`、`taxonomy:book_tag`、`taxonomy:genre`、`taxonomy:publisher`、`taxonomy:authors` 及全库默认热门聚合键 `taxonomy:bookshelf_tags|`、`taxonomy:bookshelf_genres|`）免受普通翻页淘汰，但同样严格按 `VisibilityCacheKey`（及显式库/NSFW 模式）分区隔离，且全局聚合必须复用 `enabledLibraryIDs` 自动剔除联合库物理成员以防双倍计数。
  - **视图级 `?nsfw=` 双层 Fail-Closed 与 `exclude_tag=nsfw` 强语义**：HTTP 层（`parseBookshelfNSFWQuery`）与数据库层（`resolveSeriesNSFWPolicy`，覆盖 `SeriesPage`、`CollectionSeriesPage`、`BookshelfTagStats`、`BookshelfGenreStats`）双重校验 `ShowNSFW(ctx)`，无权或 `show_nsfw=false` 时 `?nsfw=only|true` 零 SQL 返空、`?nsfw=all` 强制钳制排除 NSFW，且绝不改写 `users.show_nsfw`；只要 `ExcludeTags`/`ExcludeGenres` 含忽略大小写的 `"nsfw"`，强制一并隐藏 `sm.is_nsfw=1`、`sm.age_rating>=18` 与单册 `bm.bgm_is_nsfw=1`（与 `nsfw=only` 互斥返空）。
- **易踩坑与破坏面**：单用户切换 NSFW 视图会震荡全服热缓存；省略 `VisibilityCacheKey`、漏检 DB 层 fail-closed 或全局标签聚合混入联合库物理源，会导致跨账号 NSFW/未授权书库串读或联合库标签双倍计数。
- **守卫单测**：`TestUserShowNSFWShelfRevisionMigration`、`TestGroupedShelfVisibilityAndSingleLibraryCounts`（`internal/database/shelf_cache_test.go`）、`TestSeriesQueryIncludeAllExcludeAndNSFWBoundaries`、`TestBookshelfTaxonomyStatsUnionDedupCasingAndPinnedCache`（`internal/database/bookshelf_filter_test.go`）、`TestBookshelfFiltersExcludeNSFWAndTop20TagsEndpoints`（`internal/httpserver/bookshelf_filter_test.go`）、`TestThirdPartyClientTaxonomyAndBookTagsContracts`（`internal/httpserver/third_party_client_contract_test.go`）。

### 1.4 触发器演进须全句比对 `sqlite_master` 自动修复
- **契约红线**：`createShelfRevisions` 必须比对 `sqlite_master.sql` 完整 SQL 文本判定触发器漂移并自动 `DROP + CREATE`（禁仅用 `CREATE TRIGGER IF NOT EXISTS`），同时 `loadShelfCached` 须防范空洞取消引发的丢弃雪崩。
- **易踩坑与破坏面**：存量旧库原地升级后继续执行旧版宽触发器，缓存收敛优化在老用户环境中静默失效。
- **守卫单测**：`TestCreateShelfRevisionsRepairsDriftedTriggers`、`TestLoadShelfCachedNoDiscardSnowballAndCancel`（`internal/database/shelf_cache_test.go`）。

---

## 3. HTTP 缓存键规范化与连接池预算

### 3.1 封面 URL 唯一入口、禁止 `_r=` 污染与 `Set-Cookie` / `showNSFW` 缓存收紧
- **契约红线**：
  - 网页 SPA 所有封面统一经 `coverThumbURL(type, id, ver)` 生成 `?u=<uid>&v=<ver>&defer=1&placeholder=1`（覆盖 `series|books|collections|readlists`），电纸书壳经 `coverFrame` 生成 `?defer=1&placeholder=0&u=...&v=...`；严禁模板手拼裸 `/api/v1/.../thumbnail` 或在重试时追加 `_r=` 随机数污染缓存键。
  - 服务端合规真实封面默认返回 `24h` 私有强缓存 + `ETag`（无封面占位图保持 `private, no-store`，详见 05 §5.14）；**响应若携带 `Set-Cookie`（如滑动续期）必须强制降级为 `Cache-Control: private, no-store`**（严禁与 `max-age` 并存），因此 `authMiddleware` 在 Basic 鉴权成功后的自动会话复用严格校验 `!isKomgaMediaPath(p)`，绝不对封面/页图/流下载路径下发 `Set-Cookie`；**`showNSFW == true` 视图下的封面严禁下发 24h `max-age`**，必须维持 `private, no-cache` + `ETag` 每次重验证。
- **易踩坑与破坏面**：绕过 `coverThumbURL`、`handleCoverEvent` 漏 `collections|readlists` 或加 `_r=` 会导致 `503` 不重试裂图与缓存永久击穿；带 `Set-Cookie` 配 `max-age` 或对 NSFW 封面给 24h 强缓存会在撤权/关闭 NSFW 后残留受限敏感封面缓存。
- **守卫单测**：`scripts/invariants-gate.test.cjs`、`scripts/ui-series-and-covers.test.cjs`、`scripts/eink-ui.test.cjs`、`TestW2ACoverCache24HAndUnifiedWriteKomgaCover`（`internal/httpserver/v40_w2a_test.go`）、`TestV452Wave1BHardeningContracts`（`internal/httpserver/third_party_client_contract_test.go`）。

### 3.2 阅读器页图省流必须显式携带 `low_bw=1` 隔离缓存键
- **契约红线**：正文页图在 `?u=<uid>` 匹配时启用 `max-age=3600` 浏览器私有缓存，省流请求（含移动端自动裁白边经 `useReaderPageURL` 构造的 URL）必须显式携带 `low_bw=1` 隔离原图与压缩图缓存键；设置页关闭省流须立刻清除会话临时省流并切回无 `low_bw=1` URL。
- **易踩坑与破坏面**：仅靠服务端账户态隐式压缩或裁白边绕过 `useReaderPageURL`，会导致关闭省流后继续命中 1 小时有损缓存，或移动端绕过省流拉原图。
- **守卫单测**：`web/reader/progress.e2e.py`（`mobile_autocrop_singleflight_and_low_bw_cache_isolation`、`mobile_temp_low_bw_and_settings_clear`）、`scripts/low-bandwidth-ui.test.cjs`。

### 3.3 HTTP/1.1 同源 6 连接下冷封面 `503` 快退与非 `defer` 前台等待预算
- **契约红线**：
  - 服务端 `bgmSlotPool` 满载或超时时，对 `defer=1` 请求快返 `503`（含 `Retry-After` 与 `X-FK115-Cover-Status: warming`）；前端 `90-cover-loader-and-init.js`（`fetch` + `AbortController`）与 `eink.js`（ES5 `XMLHttpRequest`）以最多 4 并发干净 URL 队列退避重试并在切页/离开时取消。
  - **非 `defer=1` 客户端（Mihon/OPDS/裸 `<img>`）不会退避重试 `503 warming`**，因此当 `deferSet && !deferEnabled` 时必须禁用 60ms 快退、改走前台等待预算直接完成冷封面加载。
- **易踩坑与破坏面**：`defer=1` 改为长阻塞或前端无界 `new Image()` 会占满 HTTP/1.1 同源 6 连接引发全局队头阻塞；反过来对非 `defer=1` 第三方客户端套用 60ms 快退会导致 Mihon/OPDS 书架大面积裂图。
- **守卫单测**：`TestBgmSlotPoolFastWarmingLIFOAndCancelQueued`、`TestNonDeferBudgetAndLocalDiskWarming`（`internal/thumbnail/pillar1_test.go`）、`scripts/ui-series-and-covers.test.cjs`、`scripts/eink-ui.test.cjs`。

### 3.4 出站高频 Transport 复用、Happy Eyeballs、父子超时预算防倒挂、单飞冷却与 Bangumi 追番锁外验权/单向晋升
- **契约红线**：
  - 115（`internal/oneonefive/client.go` 独立池化 `Transport`、`burst=1` `rate.Limiter` 防风控，且 `SaveAndTest` 临时客户端验通前严禁污染在线 `c.sdk`）、WebDAV、Bangumi、外部封面与 `extmeta` 高频出站 `http.Transport` 按配置池化复用且 `MaxIdleConnsPerHost >= 16`；直连拨号（`internal/extmeta/ssrf.go`）启用 Happy Eyeballs 应对 IPv6 黑洞，每组拨号严格单次送出结果并由排空逻辑关闭落败连接；Bangumi OAuth 刷新与 115 `downurl` 均走 `singleflight` 并配失败冷却期。
  - **父子超时预算防倒挂**：凡多级串行回退、探测或远程重试链路，各级子阶段超时总和必须严格 `<` 外层父 `Context` 总预算（为末级兜底预留充足余量），严禁前序阶段（首跳探测、代理/直连回退或主源拉取）耗尽父 `ctx` 预算而饿死末级兜底分支。
  - Bangumi 追番 `UpdateConfig` 的外部 Token 网络验权**必须在全局互斥锁外执行**，并经每用户 `userRefreshLock` 串行化以防 `refresh_token` 双花且不阻塞其他用户；收藏状态同步仅允许单向晋升，**严禁将远端 `读过`/`搁置`/`抛弃` 降级回 `在读`**。
- **易踩坑与破坏面**：临时新建 `http.Client`、放开 115 `burst=1` 或验通前改写 `c.sdk`、取消排空或单飞冷却会引发握手风暴、双栈卡死 20s、连接/协程泄漏或触发上游风控；子阶段超时之和 `>=` 父 `ctx` 预算会导致前序超时直接取消父 `ctx` 使末级兜底根本无法执行；持全局锁做网络验权会拖死多用户追番并发，反向降级收藏会覆盖用户在 Bangumi 站内维护的终态标记。
- **守卫单测**：`TestSafeHTTPClientTransportPoolDefaults`、`TestSafeDialHappyEyeballsBlackholeIPv6FallsBackToIPv4`、`TestDialHappyEyeballsNoGoroutineOrConnLeakOnRaceAndCancel`（`internal/extmeta/pillar2_test.go`）、`TestShared115RangeTransportPoolDefaults`、`TestRemoteReader115DownURLSingleflightReuseNegCacheAndDrain`（`internal/archive/pillar3_test.go`）、`TestBangumiOAuthRefreshFailureCooldownAndPerUserIsolation`、`TestBangumiTrackerUpdateConfigNetworkVerificationDoesNotBlockOtherUsers`（`internal/bangumi/tracker_oauth_test.go`）、`TestBangumiTrackerOneWaySyncRules`（`internal/bangumi/tracker_test.go`）、`TestManagerEphemeralTestConnectionDoesNotLeakClientsAndUsesExpandedPool`（`internal/webdav/client_test.go`）、`TestPublicBangumiCoverFetcherSharesLiveClientTransportPool`（`internal/app/public_cover_test.go`）。

### 3.5 端口热切换、三步停机序、`sseHub` 锁外鉴权与独立停机超时预算
- **契约红线**：
  - `POST /admin/api/system/port` 先试绑新端口并持久化再优雅关旧 `http.Server`，**严禁调用 `sse.DisconnectAll()`**（防封死全局 SSE Hub），全程与 `App.Shutdown()` 共享互斥锁且 `Server.RuntimeInfo()` 线程安全；托管模式（`--port`/`FK115_PORT`/Docker/Android）拒绝热切。
  - **`App.Shutdown` 严格三步停机序**：先 `cancelWork() -> CloseSSE()` 断开长连接并拒收新订阅，再 `srv.Shutdown` 排空在途请求，最后 `cancelBase()`；`App.Shutdown(shutdownCtx)` 与 `App.CloseContext(closeCtx)` 使用各自独立的超时预算，且 `App.closeResources()` 自包含置位 `shuttingDown = true` 并兜底关闭 `activeSrv` 与全部 `drainingSrvs`。
  - **`sseHub.PublishMatching` 锁外鉴权**：广播前必须先在 `h.mu` 下克隆客户端集合并释放 `h.mu`，再调用含 SQLite 查询的 `allow(uid)`，严禁持 `h.mu` 阻塞数据库查询。
- **易踩坑与破坏面**：热切误关 SSE 或无互斥会导致长连接永久断联、监听 FD 泄漏或 `-race` 竞争；复用耗尽的 `shutdownCtx` 给 `CloseContext` 会跳过缓存刷盘与 SQLite 关闭；停机序倒置会让 SSE 长连接卡死 `srv.Shutdown` 直至超时；持 `h.mu` 查库会导致慢盘期间新订阅与退订全部假死。
- **守卫单测**：`TestPortHotSwapSuccessSSEAndPersistence`、`TestPortHotSwapPortInUseAndInvalidPort`、`TestPortHotSwapManagedLocking`、`TestPortHotSwapConcurrentWithShutdownNoListenerLeak`（`internal/app/port_hotswap_test.go`）、`TestAppCloseWithoutShutdownStopsActiveListener`（`internal/app/wiring_test.go`）、`TestCloseSSERejectsNewSubscribers`（`internal/httpserver/selfupdate_test.go`）。

### 3.6 纯会话 Cookie 图片/封面私有缓存 `Vary` 严禁输出 `Authorization`（Chrome 160+ 兼容）
- **契约红线**：Chromium 160+ 将 `Vary: Authorization` 视为强制联网重验证（忽略新鲜期强缓存并使 `only-if-cached` 报 `ERR_CACHE_MISS`）；`writeKomgaPageImage` 与 `writeKomgaCover` 必须统一调用 `writePrivateAuthVary`（`internal/httpserver/komga.go`），在 `principal.Method == "session"` 且请求未携带 `Authorization` 头时仅输出 `Vary: Cookie, X-Auth-Token, X-API-Key, X-FK115-User-Id`，携带 `Authorization` 或 Basic/API Key 鉴权时仍保留 `Authorization`。
- **易踩坑与破坏面**：外部硬编码含 `Authorization` 的 `Vary` 头会使 Chrome 160+ 浏览器阅读器翻页与书架回看私有磁盘缓存全面失效，直接打爆 `progress.e2e.py` `paged_switch` 与 `series_detail.e2e.py`。
- **守卫单测**：`TestKomgaPageUserScopedCache`（`internal/httpserver/low_bandwidth_test.go`）、`TestInvariantPrivateAuthVaryStaticGate`（`internal/httpserver/invariants_gate_test.go`）、`web/reader/progress.e2e.py`（`paged_switch`）、`web/reader/series_detail.e2e.py`。

### 3.7 `POST /api/v1/books/{bookID}/read-progress/beacon?u=<uid>` 三重锁与跨设备防回滚对账契约
- **契约红线**：
  - **三重安全锁与载荷边界**：`postKomgaBookReadProgressBeacon`（`internal/httpserver/komga.go`）用于 `navigator.sendBeacon`（`text/plain`，无自定义请求头）安全落盘，强制执行：① 同源 CSRF 校验（跨站返 `403 CSRF_REJECTED`）；② `?u` 非空且严格等于 `principal.UserID`（不匹配返 `409 USER_CONTEXT_MISMATCH`）；③ `http.MaxBytesReader <= 16 KiB`（超限返 `413 PAYLOAD_TOO_LARGE`）、`DisallowUnknownFields()`、**必填合法 32 位小写十六进制 `writerId` 与正整数 `sequence > 0`**（严禁缺省回退，非法返 `400 INVALID_PROGRESS`），经 `database.WithBookProgressOrder` 校验单调性（旧序号静默 `204`），并守 `UserScope`（无权 `404`）。
  - **前端三态对账与宽限期防闪**：`KomgaHostBridge.ts` 同步记录每书 `serverBaselineUpdatedAt`（取 `lastModified || readDate` / `X-FK115-Progress-Updated-At` / `Date`；`readProgress === null` 未读卷亦从响应 `Date` 或 `serverClockOffsetMs` 初始化基线；收到 `X-FK115-Progress-Stale: 1` 过时 `204` **严禁**推进基线）与 `serverClockOffsetMs`。`trySendProgressBeacon` 发送后仅写 `beaconQueuedAt`（保留 `clearLegacySessionPendingProgress`，`1500ms` 内不叠加 `_pendingSync` 黄标，绝不立即删除草稿）。阅读器与主站书架（`90-cover-loader-and-init.js` `mergePendingBookProgress`）收到服务端进度时执行三态对账：① 页码与完读态一致即销账删除草稿；② 优先按纯服务端基线 `serverTs > baselineTs + 1000ms`（无基线旧草稿退回 `adjustedUpdatedAt + 2000ms`）判跨设备更新并静默让位；③ 所有翻页、重试与离线重放（含 `replayPendingProgressQueue`）统一携带 `X-FK115-Progress-Baseline-Updated-At` 与校准后的 `X-FK115-Progress-Client-Updated-At`（构造 `toISOString()` 前校验 `calibratedMs ∈ (0, 8.64e15]`）。
  - **后端纳秒 CAS、同设备直通与单次联查**：`bookProgressWriteContext` 与 `postKomgaBookReadProgressBeacon` 经 `attachBookProgressTimestamps` 解析并透传 `WithBookProgressBaselineUpdatedAt` / `WithBookProgressClientUpdatedAt`（畸形返 `400 INVALID_PROGRESS`）；`UpdateBookReadProgressWithResult` / `DeleteBookReadProgress` 统一用 `RFC3339Nano`，事务内核验 `book_progress_write_order`——同设备（`last_writer_id == order.writer` 且无后续无序写入）走 `sequence` 单调锁直通防 NAS 时钟偏差误杀，跨设备优先纯服务端基线 CAS（`> baseline + 1s`，兜底 `clientUpdatedAt + 2s`），过时返 `ErrStaleBookProgressWrite` 并由 `PATCH`/`DELETE`/`POST /beacon` 统一回幂等 `204` + `X-FK115-Progress-Stale: 1`（不发 `X-FK115-Progress-Updated-At`）；`applyKomgaBookReadProgress` 单次主键 `LEFT JOIN` 返回 `Completed`/`NewlyCompleted`/`UpdatedAt`，消除翻页前后 2 次额外 `BookReadCompleted` 点查。
- **易踩坑与破坏面**：放开 CSRF/`?u`/`16 KiB` 限流或允许缺省 `writerId`/`sequence` 会导致跨站伪造、切号串写与大包内存耗尽；在 `X-FK115-Progress-Stale: 1` 推进基线、删同设备直通或用秒级截断时间戳会导致二次翻页绕过 CAS 或时钟偏快时丢离线草稿；发送 Beacon 即刻删草稿会在 `502/409` 时丢最后一页。
- **守卫单测**：`TestBeaconReadProgressTripleLocks`、`TestBeaconReadProgressAntiRollbackBaselineAndClientTimestamp`、`TestProgressClientUpdatedAtPreventsCrossDeviceRollback`、`TestProgressNASClockSkew60sSameDeviceAndBaselineHeader`（`internal/httpserver/beacon_progress_test.go`）、`TestBookReadProgressClientUpdatedAtGuardsCrossDeviceRollback`、`TestBookReadProgressNASClockSkew60sSameDeviceAndBaselineCAS`、`TestDeleteBookReadProgressRFC3339NanoAndCalibratedWriteAfterTombstone`（`internal/database/progress_client_ts_test.go`）、`scripts/invariants-gate.test.cjs`、`scripts/ui-mobile-shell-and-bridge.test.cjs`、`scripts/reader-settings.test.cjs`。
