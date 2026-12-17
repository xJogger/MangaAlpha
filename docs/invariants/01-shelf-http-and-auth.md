# 01 · 书架缓存、HTTP 缓存键、连接池与鉴权契约

> 返回总纲：[docs/INVARIANTS.md](../INVARIANTS.md) ｜ 关联就近指南：[internal/database/AGENTS.md](../../internal/database/AGENTS.md)、[internal/httpserver/AGENTS.md](../../internal/httpserver/AGENTS.md)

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

## 3. HTTP 缓存键规范化与连接池预算

### 3.1 封面 URL 必须经唯一入口规范构造且禁止 `_r=` 污染缓存键
- **隐藏假设**：网页 SPA 所有封面统一通过 `coverThumbURL(type, id, ver)` 生成 `?u=<uid>&v=<ver>&defer=1&placeholder=1`（覆盖 `series|books|collections|readlists`，电纸书壳经 `coverFrame` 生成 `?defer=1&placeholder=0&u=...&v=...`），服务端对合规真实封面返回 `24h` 私有强缓存 + `ETag`（无封面回退透明 `1×1` PNG 保持 `private, no-store`，详见 §5.14）；SPA 与电纸书冷封面重试均以干净 URL 探测且绝不追加 `_r=` 随机数。
- **易冲突改动**：在组件模板手拼裸 `/api/v1/(series|books|collections|readlists)/.../thumbnail`，在 SPA `handleCoverEvent` 漏掉 `collections|readlists`，或在图片 `onerror` 中通过 `searchParams.set('_r', ...)` / `&_r=` 破缓存。
- **破坏后果**：绕过用户作用域与 `defer=1` 预热协议，冷预热 `503` 不重试导致裂图，或导致浏览器缓存键分裂、每轮重试永久击穿缓存并产生重复流量。
- **守卫单测**：`scripts/invariants-gate.test.cjs`、`scripts/ui-series-and-covers.test.cjs`、`scripts/eink-ui.test.cjs`、`TestW2ACoverCache24HAndUnifiedWriteKomgaCover`（`internal/httpserver/v40_w2a_test.go`）。

### 3.2 阅读器页图省流必须显式携带 `low_bw=1` 隔离缓存键
- **隐藏假设**：正文页图在 `?u=<uid>` 匹配时启用 `max-age=3600` 浏览器私有缓存，因此省流请求必须显式携带 `low_bw=1` 使原图与压缩图拥有独立缓存键；在设置中关闭省流须立刻清除会话临时省流并切回无 `low_bw=1` URL。
- **易冲突改动**：仅靠服务端账户态隐式返回压缩图而不在阅读器 URL 体现 `low_bw=1`，或裁白边分支直接使用未经过 `useReaderPageURL` 的原始 URL。
- **破坏后果**：用户关闭省流后浏览器继续命中 1 小时有损缓存，或移动端开启自动裁白边时绕过省流直接拉取原图。
- **守卫单测**：`web/reader/progress.e2e.py`（`mobile_autocrop_singleflight_and_low_bw_cache_isolation`、`mobile_temp_low_bw_and_settings_clear`）、`scripts/low-bandwidth-ui.test.cjs`。

### 3.3 HTTP/1.1 同源 6 连接下冷封面须满载快返 `503` 与前端有界重试
- **隐藏假设**：服务端 Bangumi 冷封面并发槽（`bgmSlotPool`）满载排队或超时时，对 `defer=1` 请求快速返回 `503`（含 `Retry-After` 与 `X-FK115-Cover-Status: warming`），前端 `90-cover-loader-and-init.js`（`fetch` + `AbortController`）与电纸书壳 `eink.js`（ES5 `XMLHttpRequest`）均以最多 4 并发的干净 URL 队列按退避重试并在路由/翻页/离开时取消。
- **易冲突改动**：把冷封面 `defer=1` 改为阻塞等待至全部完成，或在前端用无界 `new Image()` 并发重试冷封面。
- **破坏后果**：浏览器 HTTP/1.1 同源 6 连接上限被几十张冷封面彻底占满，导致正文接口、跳转与阅读器加载全部队头阻塞。
- **守卫单测**：`TestBgmSlotPoolFastWarmingLIFOAndCancelQueued`（`internal/thumbnail/pillar1_test.go`）、`scripts/ui-series-and-covers.test.cjs`、`scripts/eink-ui.test.cjs`。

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

### 3.6 纯会话 Cookie 图片/封面私有缓存 `Vary` 严禁输出 `Authorization`（Chrome 160+ HTTP 缓存兼容）
- **隐藏假设**：Chromium 160+ 将响应头 `Vary: Authorization` 视为强制联网重验证（即使 `Cache-Control: private, max-age=3600` 仍在新鲜期内且请求未带 `Authorization`，也会忽略强缓存并使 `only-if-cached` 报 `ERR_CACHE_MISS`）。鉴于 `authenticateRequest` 始终优先采用会话 Cookie / `X-Auth-Token` 且可缓存页图/封面 URL 均经 `?u=<principal.UserID>` 绑定用户作用域，`writePrivateAuthVary`（`internal/httpserver/komga.go`）在 `principal.Method == "session"` 且请求未携带 `Authorization` 头时仅输出 `Vary: Cookie, X-Auth-Token, X-API-Key, X-FK115-User-Id`；携带 `Authorization` 或走 Basic/API Key 鉴权时仍保留 `Authorization`。
- **易冲突改动**：在 `writeKomgaPageImage` / `writeKomgaCover` 中无条件硬编码 `Vary: Cookie, Authorization, ...`。
- **破坏后果**：Chrome 160+ 浏览器用户在阅读器翻页与跨页回看书架/详情时私有 HTTP 磁盘缓存全面失效，每次命中都回源重验证，同时触发云端 Chromium 160 Playwright E2E（`progress.e2e.py` `paged_switch`）失败。
- **守卫单测**：`TestPageImageCacheHeaders`（`internal/httpserver/low_bandwidth_test.go`）、`TestInvariantPrivateAuthVaryStaticGate`（`internal/httpserver/invariants_gate_test.go`，AST 静态门禁强制 `writeKomgaPageImage`/`writeKomgaCover` 调用 `writePrivateAuthVary` 并禁止外部硬编码含 `Authorization` 的 `Vary` 头）、`web/reader/progress.e2e.py`（`paged_switch`）、`web/reader/series_detail.e2e.py`。

### 3.7 `POST /api/v1/books/{bookID}/read-progress/beacon?u=<uid>` 三重锁、载荷上限与跨设备防回滚对账契约
- **隐藏假设**：为支持浏览器关闭/切换标签页时经 `navigator.sendBeacon` 可靠落盘阅读进度（默认携带 `text/plain;charset=UTF-8` 且无法附加自定义 `X-FK115-User-Id` 请求头），`postKomgaBookReadProgressBeacon`（`internal/httpserver/komga.go`）必须同时执行三重安全/一致性锁与载荷限流：① **同源 CSRF 校验**（浏览器会话请求经 `authMiddleware` 拦截跨站 `Origin` / `Sec-Fetch-Site`，返回 `403 CSRF_REJECTED`）；② **`?u` 用户上下文严格绑定**（强制要求查询参数 `?u` 非空且严格等于 `principal.UserID`，缺失或不匹配一律返回 `409 USER_CONTEXT_MISMATCH` 防切号串写）；③ **强制单调序号防倒退与载荷边界（`Rev44-P2-3`）**（`http.MaxBytesReader` 严格限制请求体 `<= 16 KiB` 超限返 `413 PAYLOAD_TOO_LARGE`，启用 `DisallowUnknownFields()`，**强制要求 JSON 请求体同时提供合法 `writerId`（32 位小写十六进制）与正整数 `sequence > 0`**，严禁缺省回退 `bookProgressWriteContext`，缺一或非法一律返回 `400 INVALID_PROGRESS`；合法请求经 `database.WithBookProgressOrder` 校验写入单调性，旧序号静默返 `204` 不覆写新进度），并继续遵守 `UserScope` 书库与 NSFW 隔离（无权返 `404`）。
- **Beacon 草稿保底与跨设备防回滚三态对账（`Road-2 / Rev44-P1-4 / Wave-1F-P1-1 / Rev441-P1-2 / Wave-1BF`）**：`KomgaHostBridge.ts` 读取服务端书籍/进度或收到写响应时同步记录该书的 `serverBaselineUpdatedAt`（服务端 `lastModified || readDate` / `X-FK115-Progress-Updated-At` / `Date` 头；加载 `readProgress === null` 未读卷时同样从响应 `Date` 或 `serverClockOffsetMs` 初始化基线防跨设备标未读后无基线误拒；收到 `X-FK115-Progress-Stale: 1` 的过时 `204` 响应时**严禁**用 `Date` 或 `serverClockOffsetMs` 推进基线，保持旧基线不变防二次翻页绕过 CAS）与估算 `serverClockOffsetMs`，落盘 `localStorage` 待补发进度时保存 `writerId`、`updatedAt: Date.now()`、`serverBaselineUpdatedAt` 与 `serverClockOffsetMs`，且 `trySendProgressBeacon` 在 JSON 载荷中附带可选 `baselineUpdatedAt` 与经 `serverClockOffsetMs` 校准后的 `clientUpdatedAt`，并在 `navigator.sendBeacon` 返回 `true` 后写入 `beaconQueuedAt: Date.now()`（不立即物理删除草稿，保留 `clearLegacySessionPendingProgress`）；前端启动（`KomgaHostBridge.ts`）与主站书架（`90-cover-loader-and-init.js` `mergePendingBookProgress`）收到服务端 `book.readProgress` 时必须先执行三态对账：① **已落盘即静默销账**（服务端页码与完读态匹配本地草稿时当场删除 `localStorage` 草稿）；② **跨设备更新即静默让位（抗时钟偏差）**（优先按纯服务端基线比对：`pending.serverBaselineUpdatedAt` 有效时仅当 `serverTs > baselineTs + 1000ms` 判定为跨设备更新并静默丢弃草稿；无基线旧草稿退回 `adjustedUpdatedAt = pending.updatedAt + (pending.serverClockOffsetMs || 0)` 与 `serverTs > adjustedUpdatedAt + 2000ms` 比对）；③ **宽限期防闪 + 全路径时钟校准与后端同设备直通/CAS 基线双保险**（`beaconQueuedAt` 在 `1500ms` 内暂不叠加 `_pendingSync` 待同步黄标；`KomgaHostBridge.sendProgressWrite` 对所有常规翻页、会话内失败重试与离线重放统一附带 `X-FK115-Progress-Baseline-Updated-At`（若有）与经 `serverClockOffsetMs` 校准后的 `X-FK115-Progress-Client-Updated-At`，`90-cover-loader-and-init.js` `replayPendingProgressQueue` 同步施加 `serverClockOffsetMs` 校准，且前后端所有 `calibratedMs` 在构造 `new Date(calibratedMs).toISOString()` 前均须校验处于 JS 安全时间范围 `(0, 8.64e15]`，超界跳过不抛 `RangeError`；后端 `bookProgressWriteContext` 与 `postKomgaBookReadProgressBeacon` 均经 `attachBookProgressTimestamps` 解析并透传 `database.WithBookProgressBaselineUpdatedAt` / `WithBookProgressClientUpdatedAt`（畸形时间返 `400 INVALID_PROGRESS`），在 `UpdateBookReadProgressWithResult` / `DeleteBookReadProgress`（均采用 `RFC3339Nano` 纳秒时间戳）事务内校验 `book_progress_write_order` 最新写入者——同设备（`last_writer_id == order.writer` 且之后无无序写入）跳过跨设备时间戳拒写并交由 `sequence` 单调递增锁防乱序；跨设备写入优先执行纯服务端时钟 CAS `serverUpdatedAt > baseline + 1s`，无基线时退回 `clientUpdatedAt + 2s`，过时均返回 `ErrStaleBookProgressWrite` 并由 `PATCH`/`DELETE`/`POST /beacon` 统一返回幂等 `204 No Content` + `X-FK115-Progress-Stale: 1`（不发 `X-FK115-Progress-Updated-At`）且不覆写数据库，同时 `applyKomgaBookReadProgress` 经单次主键 `LEFT JOIN` 返回 `Completed`/`NewlyCompleted`/`UpdatedAt` 彻底消除翻页前后的 2 次额外 `BookReadCompleted` 点查）。
- **易冲突改动**：将 `/read-progress/beacon` 加入 CSRF 豁免名单；允许省略 `?u` 或放宽 `?u != principal.UserID` 检查；去掉 `16 KiB` `MaxBytesReader` 上限；在 `postKomgaBookReadProgressBeacon` 恢复缺省 `writerId`/`sequence` 回退分支或移除 `baselineUpdatedAt`/`clientUpdatedAt` 防回滚透传；在 `sendProgressWrite` 重新限定仅 `entry.isReplay` 才发基线/时间头或漏加 `serverClockOffsetMs` 校准；移除过时 `204` 的 `X-FK115-Progress-Stale: 1` 响应头或在 `advanceBookServerBaselineFromResponse` 忽略该头用 `Date` 推进基线；移除 `calibratedMs` 的 `(0, 8.64e15]` 边界校验；在进度或墓碑写入中改用秒级截断时间戳；在 `trySendProgressBeacon` 成功后立刻物理删除 `localStorage` 草稿（`502/409` 丢最后 1 页）；在前后端移除 `serverBaselineUpdatedAt` / `serverClockOffsetMs` 或同设备 `writer_id` 直通保护导致 NAS 时钟偏快时静默丢弃同设备离线草稿；或重新在 `applyKomgaBookReadProgress` 加回写前/写后 `BookReadCompleted` 点查。
- **破坏后果**：跨站网页可通过表单/Beacon 伪造用户阅读进度；多账号切换瞬间迟到 Beacon 把 A 账号页码串写到 B 账号；恶意大包耗尽内存；NAS 与客户端存在时钟偏差时同设备离线草稿被误判过时静默丢弃；页面关闭前慢速/无序号 Beacon、会话内重试或离线重放把手机/Kobo 等其他设备的新进度倒退覆写；或遇到 `502/409` 时丢失最后一页且界面闪烁虚假「待同步」角标。
- **守卫单测**：`TestBeaconReadProgressTripleLocks`、`TestBeaconReadProgressAntiRollbackBaselineAndClientTimestamp`、`TestProgressClientUpdatedAtPreventsCrossDeviceRollback`、`TestProgressNASClockSkew60sSameDeviceAndBaselineHeader`（`internal/httpserver/beacon_progress_test.go`）、`TestBookReadProgressClientUpdatedAtGuardsCrossDeviceRollback`、`TestBookReadProgressNASClockSkew60sSameDeviceAndBaselineCAS`、`TestDeleteBookReadProgressRFC3339NanoAndCalibratedWriteAfterTombstone`（`internal/database/progress_client_ts_test.go`）、`scripts/invariants-gate.test.cjs`、`scripts/ui-mobile-shell-and-bridge.test.cjs`、`scripts/reader-settings.test.cjs`。
