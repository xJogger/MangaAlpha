# 01 · 书架缓存、HTTP 缓存键、连接池与鉴权契约

> 返回总纲：[docs/INVARIANTS.md](../INVARIANTS.md) ｜ 关联就近指南：[internal/database/AGENTS.md](../../internal/database/AGENTS.md)、[internal/httpserver/AGENTS.md](../../internal/httpserver/AGENTS.md)

## 1. 书架缓存与 `shelf_revision` 边界

### 1.1 只读 GET 端点严禁递增 `shelf_revision.catalog`
- **契约红线**：书架、详情、缩略图、页图、Kobo 同步清单与管理员元数据导出端点（`/admin/api/metadata/export-duplicates-log`、`/admin/api/metadata/export-comicinfo-zip`）均属只读路径；任何内部懒写回（公开 Bangumi 封面落盘、缓存访问时间记录、Kobo 同步点提交、首次读页加密体积校准 `Store.CalibrateBookSize`）或只读统计/流式导出严禁修改受触发器监控的 `series_metadata`/`book_metadata`/`books` 列或递增 `shelf_revision.catalog`。
- **易踩坑与破坏面**：冷封面拉取顺带 `UPDATE series_metadata` 或只读导出/体积校准夹带写受监控列会反复清空 `groupedShelfCache` 与 `shelf_cache` 并诱发后台 `WarmShelf` 雪崩，拖垮大库列表延迟。
- **守卫单测**：`internal/httpserver/invariants_gate_test.go`、`internal/thumbnail/pillar1_test.go`、`internal/database/duplicates_export_test.go`、`internal/database/storage_gdrive_test.go`、`internal/httpserver/metadata_tools_export_test.go`。

### 1.2 元数据触发器列白名单严禁混入内部缓存路径或纯详情字段
- **契约红线**：`shelfSeriesMetadataColumns` 与 `shelfBookMetadataColumns`（`internal/database/shelf_cache.go`）仅保留直接影响书架卡片排序、筛选、分组或 NSFW 可见性的列，排除 `bgm_cover_path`、`ext_cover_path` 与纯详情列；`fk115_shelf_series_update` 与 `fk115_shelf_books_update` 必用显式 `AFTER UPDATE OF ...`（`books` 追踪 `content_updated_at`/`sort_created_at`/`sort_modified_at`/`number_sort`/`number_sort_override`，排除 `short_id`/`seen_scan_id`/`size`/`updated_at`/`epub_*`；`series` 排除 `short_id`/`seen_scan_id`），保证回填 `short_id` 产生 `+0` `catalog` 与 `+0` `search_fts_dirty`。
- **易踩坑与破坏面**：后台封面下载、详情补齐或短 ID 回填撞击 `shelf_revision.catalog` 会令书架缓存命中率归零或误刷 FTS 脏队；在 `AFTER UPDATE OF` 写入虚拟生成列 `effective_number_sort` 会致 SQLite 建触发器失败。
- **守卫单测**：`internal/database/shelf_cache_test.go`、`internal/database/startup_upgrade_test.go`。

### 1.3 单用户可见性与隐藏库隔离必须走 `VisibilityCacheKey`
- **契约红线**：
  - 单用户切换 `show_nsfw`、书库白名单或隐藏库隔离由 `Store.VisibilityCacheKey(ctx)` 分区；严禁更新 `users.show_nsfw` 递增全局 `shelf_revision` 或在缓存键中省略 `VisibilityCacheKey`。钉住的分类筛选与热门聚合键（`taxonomy:tag`/`book_tag`/`genre`/`publisher`/`authors`/`bookshelf_tags|`/`bookshelf_genres|`）免受翻页淘汰，但同样按 `VisibilityCacheKey` 分区，且全局聚合复用 `enabledLibraryIDs` 剔除联合库物理成员防双倍计数。
  - **视图级 `?nsfw=` 双层 Fail-Closed 与 `exclude_tag=nsfw`**：HTTP（`parseBookshelfNSFWQuery`）与 DB（`resolveSeriesNSFWPolicy`）双重校验 `ShowNSFW(ctx)`，无权或关闭时 `?nsfw=only|true` 零 SQL 返空、`?nsfw=all` 钳制排除 NSFW 且不改写 `users.show_nsfw`；`ExcludeTags`/`ExcludeGenres` 含忽略大小写 `"nsfw"` 时一并隐藏 `sm.is_nsfw=1`、`sm.age_rating>=18` 与单册 `bm.bgm_is_nsfw=1`（与 `nsfw=only` 互斥返空）。
  - **远端挂载仅管理员可见与上游挂载总开关**：`providercap.Spec(ProviderRemoteMA).AdminOnlyVisibility == true`，`remote_ma` 仅管理员可见（`suwayomi` 仍可分配子账号），`UserScope.VisibilityKey` 将管理员 `"all"` 与非管理员 `"user_all"` 分桶并显式排除 `AdminOnlyLibraryIDs`，向非管理员分配 `remote_ma` 返 `ErrAdminOnlyLibraryForbidden`（`400 ADMIN_ONLY_LIBRARY_FORBIDDEN`）；上游 `allow_downstream_mount` 默认 `false`（关闭时 `/api/v1/mount/*` 返 `403 REMOTE_MOUNT_DISABLED`），后台书库列表经单次批量查询 `LibraryMountAccessSummaries` 聚合 `mountAccessSummary`。
  - **挂载数据面准入、SSE 失权断开与通道 NSFW 隔离**：`mountChainMiddleware`（`enforceMountDataPlaneAccess`）对带 `X-MA-Mount-Chain` 的数据面路径强验 `allow_downstream_mount`（`403 REMOTE_MOUNT_DISABLED`）与物理可导出/`UserScope`/`can_mount`（`403 MOUNT_FORBIDDEN`），保 `/instance-identity` 与 `GET /series?size=1` 兼容；`mountExportLibraryEvents` 经 `revalidateMountStreamAccess` 每次发事件与保活复核，关总开关、改权限或禁用/删除/并入联合库时主动断开对应 SSE；`sseHub` 分离 `komga`（强检 `EffectiveShowNSFW` 并剥离 `"isNsfw"`）与 `mount`（按 `AllowNSFW && CanMountLibrary`）通道，`publishBookChangedForBook` 联查 `sm.is_nsfw` 与 `bm.bgm_is_nsfw`。
  - **全路由默认 1 MiB 限体、能力协商与脱敏 `pprof`**：`defaultRequestBodyLimitMiddleware` 对标准路由强制 `defaultMaxRequestBodyBytes = 1 MiB`（`413`，仅 7 条独立 `MaxBytesReader` 大上传路由白名单放行），`route_security_exhaustion_gate_test.go` 穷举全路由限体/分页/双租户隔离；`GET /api/v1/server/info` 强鉴权返回 `features`（客户端 Fail-Closed 协商）；`GET /admin/api/diagnostics/pprof` 仅管理员可用且脱敏 `debug=1` 文本与二进制 `.pprof` `string_table` 宿主机路径（`UD-08`，`/debug/pprof/*` 恒 `404`）。
  - **Komga 首字母分组与引用范围个人隐藏库对齐**：`Store.SeriesAlphabeticalGroups`（`internal/database/series_alpha_groups.go`）单 SQL `GROUP BY` 下推复原 `SeriesQuery` 权限/NSFW 过滤；`buildParityScope`（`internal/httpserver/komga_v2_refs.go`）显式 `?library_id=` 走 `AuthorizedVisibleLibrariesBasic`、未指定走 `LibrariesBasic(true)` 过滤个人隐藏库。
- **易踩坑与破坏面**：省略 `VisibilityCacheKey`、漏检 DB 层 fail-closed 或聚合混入联合库物理源，会导致全服热缓存震荡、跨账号 NSFW/未授权库串读或标签双倍计数。
- **守卫单测**：`internal/database/shelf_cache_test.go`、`internal/database/bookshelf_filter_test.go`、`internal/database/series_alpha_groups_test.go`、`internal/httpserver/bookshelf_filter_test.go`、`internal/httpserver/komga_v2_parity_test.go`、`internal/httpserver/mount_export_test.go`、`internal/httpserver/third_party_client_contract_test.go`。

### 1.4 触发器演进须全句比对 `sqlite_master` 自动修复
- **契约红线**：
  - **触发器自愈与防雪崩**：`createShelfRevisions`（`internal/database/shelf_cache.go`）与 `ensureStatsRollupTables`（`internal/database/stats_rollup.go`）必比对 `sqlite_master.sql` 完整文本判定触发器漂移并 `DROP + CREATE`（禁仅 `CREATE TRIGGER IF NOT EXISTS`）；`loadShelfCached` 须防范空洞取消引发丢弃雪崩。
  - **封面策略触发器、批任务推进序与全目录只读修订头**：`fk115_shelf_libraries_update`（`shelfLibraryColumns`）必纳入 `cover_policy`，修改单库 `cover_policy` 或全局 `default_cover_policy` 同步推进 `shelf_revision.catalog`；`thumbnail.BatchManager.finish` 与 `maintenance.Manager.finish`/`executeBookBatch` 必先递增 `shelf_revision.catalog` 再落盘完成态防连续任务竞态；全部已鉴权目录 JSON 端点经 `writeCatalogRevisionHeader`/`withCatalogRevisionHeader`（`internal/httpserver/auth.go`）只读输出 `X-FK115-Catalog-Revision`（未登录严禁输出）。
  - **封面清晰度档位原子切代、过渡态与强提重刷**：`Store.SetCoverSizePreset`（`database/cover_preset.go`）与 `SetSetting(cover_size_preset)` 共用窄枚举（`compact`/`hd`/`uhd`）单事务路径；全新空白库（`books==0` 且无旧平铺图）经 `EnsureFreshCoverSizePreset` 置 `hd` + `epoch=1`，老库保 `epoch=0` 并只读暴露 `cover_size_preset_legacy`（`epoch==0` 存 `hd` 仍 `0->1`，`epoch>=1` 幂等 `+0`）；`ClearDerived` 仅推 `catalog` 不改 `epoch`；`BatchOptions.Force` 绕过 `HasValid` 重提本地首卷封面且禁触自定义封面与绑定。
  - **已登录能力协商与 `koreader.*` 凭据拦截**：`GET /admin/api/auth/status` 仅在已登录态输出 `capabilities`（含 `koreader_settings` 与 `eink_offload_v1`），未登录态零泄露；`/api/v1/client-settings/user` 仅放行 `koreader.reader.global`、`koreader.reader.series.<id>`、`koreader.device.<id>` 三键（禁匿名写入）并经 `findForbiddenKOReaderFieldJSON`（`internal/httpserver/komga_compat.go`）递归遍历嵌套对象与数组拦截 `api_key`/`proxy_mode`/`proxy_url`/`proxy_username`/`proxy_password`/`insecure_tls` 六项本地凭据字段。
- **易踩坑与破坏面**：存量旧库继续跑旧版宽触发器令缓存失效；漏推 `catalog` 或未登录泄 `capabilities`/修订头导致客户端封面陈旧或暴露部署能力；放行 `koreader.*` 嵌套凭据会将代理密码同步入库。
- **守卫单测**：`internal/database/shelf_cache_test.go`、`internal/database/cover_preset_test.go`、`internal/httpserver/cover_policy_http_test.go`、`internal/httpserver/cover_preset_http_test.go`、`internal/httpserver/eink_offload_contract_test.go`、`internal/httpserver/komga_compat_test.go`、`internal/maintenance/book_batch_test.go`。

---

## 3. HTTP 缓存键规范化与连接池预算

### 3.1 封面 URL 唯一入口、禁止 `_r=` 污染与 `Set-Cookie` / `showNSFW` 缓存收紧
- **契约红线**：
  - SPA 封面统一经 `coverThumbURL(type, id, ver)` 生成 `?u=<uid>&v=<ver>&defer=1&placeholder=1`（覆盖 `series|books|collections|readlists`）；严禁手拼裸 `/api/v1/.../thumbnail` 或重试追加 `_r=` 污染缓存键。
  - 真实封面默认 `24h` 私有强缓存 + `ETag`（占位图恒 `private, no-store`，见 05 §5.14）；**响应携带 `Set-Cookie` 必须强制降级 `Cache-Control: private, no-store`**，故 `authMiddleware` Basic 复用会话必检 `!isKomgaMediaPath(p)` 禁对媒体路径下发 `Set-Cookie`；**`showNSFW == true` 封面严禁下发 24h `max-age`**，须维持 `private, no-cache` + `ETag` 每次重验证。
  - **`eink=1` `MAEINK01` 页缓存信封、`pipeline_rev=2` 缓存隔离、`HEAD` 零拆包与降级禁缓存**：`/api/v1/books/{id}/pages/{n}?eink=1` 及 OPDS 对应端点经 `einkOffloadPage`/`writeEinkOffloadPageResponse`（`internal/httpserver/eink_offload.go`）广播 `version=1`+`pipeline_rev=2`、倍率自适应抗摩尔纹、`spline36`/`bilinear`/`atkinson16` 并以 `einkv2`/`einkimg-v2` 缓存键隔离旧版 `MAEINK01` 信封（总开关关闭优先于热缓存，显式 `fmt=jpeg` 未指定 `dither` 自动去抖动）；`serveKomgaEinkPageHead` 仅读现有页与信封缓存，未命中禁拆包与伪造 `ETag`/`Content-Length`；降级响应必返 `X-MA-Applied-Ops: none` + `X-MA-Offload-Fallback: 1` + `Cache-Control: private, no-store`，禁输出 `-eink-` `ETag` 或写缓存。
- **易踩坑与破坏面**：绕过唯一入口或加 `_r=` 会致 `503` 不重试裂图与缓存击穿；`Set-Cookie` 配 `max-age` 或 NSFW 封面 24h 强缓存会在撤权/关闭 NSFW 后残留敏感图；`eink=1` 降级写缓存或伪造 `ETag` 会将未处理原图污染给客户端。
- **守卫单测**：`scripts/invariants-gate.test.cjs`、`scripts/ui-series-and-covers.test.cjs`、`internal/einkimg/sharpness_gate_test.go`、`internal/httpserver/v40_w2a_test.go`、`internal/httpserver/third_party_client_contract_test.go`、`internal/httpserver/eink_offload_test.go`、`internal/httpserver/eink_offload_contract_test.go`。

### 3.2 阅读器页图省流必须显式携带 `low_bw=1` 隔离缓存键
- **契约红线**：正文页图在 `?u=<uid>` 匹配时启用 `max-age=3600` 私有缓存，省流请求（含移动端自动裁白边，统一经 `ReaderPageUrlPolicy.ts` 与 `useReaderPageURL` 构造）必显式带 `low_bw=1` 隔离原图与压缩图缓存键；关闭省流须立刻清会话临时省流并切回无 `low_bw=1` URL。
- **易踩坑与破坏面**：仅靠服务端账户态隐式压缩或绕过 `useReaderPageURL`，会导致关闭省流仍命中 1 小时有损缓存或移动端拉原图。
- **守卫单测**：`web/reader/progress.e2e.py`、`scripts/low-bandwidth-ui.test.cjs`。

### 3.3 HTTP/1.1 同源 6 连接下冷封面 `503` 快退与非 `defer` 前台等待预算
- **契约红线**：
  - `bgmSlotPool` 满载或超时时对 `defer=1` 快返 `503`（`Retry-After` + `X-FK115-Cover-Status: warming`）；SPA（`90-cover-loader-and-init.js`）以 `<= 4` 并发干净 URL 退避重试并在切页时取消。
  - **非 `defer=1` 客户端（Mihon/OPDS/裸 `<img>`）不会退避重试 `503 warming`**，`deferSet && !deferEnabled` 时必禁用 60ms 快退、改走前台等待预算直接出图。
- **易踩坑与破坏面**：`defer=1` 改为长阻塞或无界 `new Image()` 会占满 HTTP/1.1 同源 6 连接引发队头阻塞；对非 `defer=1` 套用 60ms 快退会令 Mihon/OPDS 书架大面积裂图。
- **守卫单测**：`internal/thumbnail/pillar1_test.go`、`scripts/ui-series-and-covers.test.cjs`。

### 3.4 出站高频 Transport 复用、Happy Eyeballs、父子超时预算防倒挂、单飞冷却与 Bangumi 追番锁外验权/单向晋升
- **契约红线**：
  - 115（`internal/oneonefive/client.go` 独立池化 `Transport`、默认 `burst=1` 且 `api_rate_burst` 钳位 `[1, 20]` 限速，且 `SaveAndTest` 验通前严禁污染在线 `c.sdk`）、WebDAV、Bangumi、外部封面（`internal/extmeta/cover.go`）与扩展源同步（`internal/extmeta/manager_sync.go`）高频出站 `http.Transport` 按配置池化复用且 `MaxIdleConnsPerHost >= 16`；直连拨号（`internal/extmeta/ssrf.go`）启用 Happy Eyeballs 应对 IPv6 黑洞并排空关闭落败连接；Bangumi OAuth 刷新与 115 `downurl` 走 `singleflight` + 失败冷却期。
  - **父子超时预算防倒挂**：多级串行回退/探测、元数据镜像回退与自更新下载链路（含 `internal/httpserver/admin.go` 管理端探测、`extmeta/mirror_fallback.go` / `bangumi/archive_online_update.go` 镜像清单 `15s` 与 `extmeta/mangabaka_download.go` 清单 `30s`、自更新发现 `55s > 41s` 及下载双阶段 `ResponseHeaderTimeout <= 30s` / 清单 `<= 15s` / Stage 1 `<= min(4m, rem/2)` + Stage 2 `10m` `< 25m` 父预算）各级子超时之和必须严格 `<` 外层父 `Context` 总预算，严禁前序阶段耗尽父 `ctx` 饿死末级兜底。
  - **四类远端源统一双车道限流、在途动态提权、跳页 `< 1ms` 抢占与冷加密首图 `Range <= 3`**：`115`/`webdav`/`gdrive`/`remotemount` 经 `internal/netlimit.DualChannelLimiter` 分离交互高优（`WaitHigh`）与后台低优（`WithLowPriority`，覆盖扫库、`cd2watch`、后台轮询、预取、`virtual_cover` 后台预热、缩略图/维护批任务与 Kobo 预转码），保 115 `burst=1`（`UD-06`）；`remotemount/media.go`、`archive/shared_flight.go`、`cache/cache.go` 与 `kobo/queue.go` 在前景合流低优任务时经 `WithPromotableLowPriority`/`PropagatePriority` 原子提权；`page_prefetch.go`/`volume_prefetch.go` 必挂 `database.WithOptionalCacheWrites` 与前台对齐 `cache.Manager` 单飞键且跳页 `< 1ms` 抢占；冷开 Crypt+CBZ 守 `Range <= 3` 与首读体积校准后全链路刷新（`Service.EnsureCalibratedBook`/`calibratedBookMatches`）。
  - **Google Drive 账号级代理分流、环境代理隔离与连接池生命周期**：`gdrive.Manager`（`internal/gdrive/client.go`、`direct_proxy.go`）维护直连与刮削代理双连接池，`useProxy=false` 时全链路强制直连并经受鉴权回环直连中继屏蔽宿主机 `HTTP_PROXY`/`HTTPS_PROXY`/`RCLONE_HTTP_PROXY`；`lazyDriveFs` 缓存签名纳入 `UseProxy` 与生效代理，初始化绑定 `Manager.closeCtx` 引用计数单飞（全等待方取消或 `Close()` 立即中止，成功后存活供后续内部 Token 续期）。
  - **远端挂载源站钉扎双 Transport 与防环路**：`netguard.NewPinnedOriginClient`（`internal/netguard/pinned_origin.go`）按 `(scheme, host, port)` 钉扎上游并隔离源站与跨源 `Transport`（跨源撤销局域网/回环/自签 TLS 豁免、封死元数据与非规范 IP、仅放行经 `CheckRedirect` 批准的媒体 302 且剥离 `Authorization`/`X-API-Key`/`Cookie`/`Proxy-Authorization`/`X-MA-Mount-Chain`，阻断直发跨源首发请求）；`admin_remote_mount.go` 经 `X-MA-Instance-ID` 阻断自挂载、经 `X-MA-Mount-Chain` 拦截环路与 `> 3` 跳，且 `mangaalpha` 探测须在身份校验后附带凭据验权。
  - **上游加密归档解锁代理限流与零落盘**：仅 `remote_ma` 允许经 `UnlockVirtualBook` 走 `PinnedOriginClient` 将密码代理至上游 `/api/v1/books/{bookID}/unlock` 并受每账号 `10/min` 滑动窗限流（`DefaultUnlockRateLimitPerMinute`），成功仅刷新下游 `zip_indexes.page_count` 且**严禁写入下游 `archive_passwords`**；`suwayomi` 与 EPUB 明确拒绝（`400 VIRTUAL_UNLOCK_UNSUPPORTED`）。
  - Bangumi 追番 `UpdateConfig` 外部 Token 网络验权**必在全局互斥锁外执行**，经每用户 `userRefreshLock` 串行化防 `refresh_token` 双花；收藏状态同步仅单向晋升，**严禁将远端 `读过`/`搁置`/`抛弃` 降级回 `在读`**；公开封面池化拉取（`internal/app/public_cover.go`）与 `LiveClient.FetchCoverBytes` 均遵守 `bangumi.CoverTierFromContext`（`large` 缺失回退 `common`）。
- **易踩坑与破坏面**：临时新建 `http.Client`、放开 115 无界突发上限或验通前改写 `c.sdk` 会引发握手风暴、IPv6 黑洞卡死 20s、连接泄漏或风控；子超时倒挂会饿死兜底分支；低优单飞不提权或不随全取消中止会令翻页卡死在低优队列或泄漏 `pageSem`；锁内网络验权拖垮多用户并发，反向降级覆写站内终态。
- **守卫单测**：`internal/netlimit/limiter_test.go`、`internal/archive/page_prefetch_test.go`、`internal/archive/prefetch_and_range_budget_gate_test.go`、`internal/remotemount/media_preemption_test.go`、`internal/kobo/queue_test.go`、`internal/extmeta/pillar2_test.go`、`internal/archive/pillar3_test.go`、`internal/bangumi/tracker_oauth_test.go`、`internal/bangumi/tracker_test.go`、`internal/webdav/client_test.go`、`internal/gdrive/gdrive_test.go`、`internal/httpserver/admin_gdrive_test.go`、`internal/netguard/pinned_origin_test.go`、`internal/httpserver/admin_remote_mount_test.go`、`internal/app/public_cover_test.go`。

### 3.5 端口热切换、三步停机序、`sseHub` 锁外鉴权与独立停机超时预算
- **契约红线**：
  - `POST /admin/api/system/port` 先试绑持久化再优雅关旧 `http.Server`，**严禁调 `sse.DisconnectAll()`**，与 `App.Shutdown()` 共用互斥锁且 `Server.RuntimeInfo()` 线程安全；托管模式（`--port`/`FK115_PORT`/Docker/Android）拒热切。
  - **`App.Shutdown` 严格三步停机序**：先 `cancelWork() -> CloseSSE()` 断长连接并拒新订阅，再 `srv.Shutdown` 排空在途请求，最后 `cancelBase()`；`Shutdown` 与 `CloseContext` 用独立超时预算，`closeResources()` 自包含置 `shuttingDown = true` 并兜底关 `activeSrv`/`drainingSrvs`。
  - **`sseHub.PublishMatching` 锁外鉴权、1024 环重放 Fail-Closed 与 `<= 10 Hz` 源头节流**：`h.mu` 下仅克隆客户端集，释放锁后再调含 SQLite 查询的 `allow(uid)`；目录 SSE 维护 `1024` 槽单调事件环支持 `Last-Event-ID` 精准补发（越界发 `resync`），实时与重放统一经 `LibrarySSEAccessInfo`（`LEFT JOIN union_layers`）鉴权，**`err != nil || !found || !enabled || isUnionMember` 一律 Fail-Closed 拒发**；高频进度经 `scanner.ProgressThrottle[T]` 源头 `<= 10 Hz` 节流并必发首帧与终态帧（`maxTrackedProgressStreams = 512` 封顶）。
- **易踩坑与破坏面**：误关 SSE 或无互斥会致长连接永断、FD 泄漏或竞态；复用耗尽的 `shutdownCtx` 给 `CloseContext` 会跳过刷盘与关库；停机序倒置会让 SSE 卡死 `srv.Shutdown`；持 `h.mu` 查库在慢盘时假死所有订阅。
- **守卫单测**：`internal/app/port_hotswap_test.go`、`internal/app/wiring_test.go`、`internal/httpserver/selfupdate_test.go`。

### 3.6 纯会话 Cookie 图片/封面私有缓存 `Vary` 严禁输出 `Authorization`（Chrome 160+ 兼容）
- **契约红线**：Chromium 160+ 将 `Vary: Authorization` 视为强制联网重验证；`writeKomgaPageImage`、`writeKomgaCover`（`internal/httpserver/komga.go`）及 `writeEinkOffloadPageResponse`、`serveKomgaEinkPageHead`（`internal/httpserver/eink_offload.go`）必统一调 `writePrivateAuthVary`，在 `principal.Method == "session"` 且请求无 `Authorization` 头时仅输出 `Vary: Cookie, X-Auth-Token, X-API-Key, X-FK115-User-Id`，否则保留 `Authorization`。
- **易踩坑与破坏面**：硬编码含 `Authorization` 的 `Vary` 会使 Chrome 160+ 翻页、电纸书卸载页图与封面私有磁盘缓存全面失效。
- **守卫单测**：`internal/httpserver/low_bandwidth_test.go`、`internal/httpserver/eink_offload_test.go`、`internal/httpserver/invariants_gate_test.go`、`web/reader/progress.e2e.py`、`web/reader/series_detail.e2e.py`。

### 3.7 `POST /api/v1/books/{bookID}/read-progress/beacon?u=<uid>` 三重锁与跨设备防回滚对账契约
- **契约红线**：
  - **三重安全锁与写上下文防串号**：`postKomgaBookReadProgressBeacon`（`text/plain` `navigator.sendBeacon`）强制执行：① 同源 CSRF 校验（跨站返 `403 CSRF_REJECTED`）；② `?u` 非空且严格等于 `principal.UserID`（不匹配返 `409 USER_CONTEXT_MISMATCH`，与全站 SPA/阅读器/双风味同源 `android/app/src/main/.../eink/EinkBookshelfApi.kt` 写请求统一附同源 `Origin` 与 `X-FK115-User-Id` 并遇 `409` 登出一致）；③ `16 KiB` 限体（超限返 `413 PAYLOAD_TOO_LARGE`）+ `DisallowUnknownFields()` + **必填 32 位小写十六进制 `writerId` 与正整数 `sequence > 0`**（严禁缺省回退），经 `database.WithBookProgressOrder` 单调去重（旧序号静默 `204`）并守 `UserScope`。
  - **前端基线对账与草稿留存**：`KomgaHostBridge.ts` 委托 `ReaderProgressAndStorageSync.ts`（经 `RawLocalStorage` 直写 `window.localStorage` 绕过 `AppStorage.local` 删键陷阱）维护每书 `serverBaselineUpdatedAt`（含未读卷以响应 `Date`/时钟偏移初始化）与 `serverClockOffsetMs`；**收到 `X-FK115-Progress-Stale: 1` 严禁推进基线**；发送 Beacon 后不立即删本地草稿，收到服务端进度时执行三态对账（页码/完读一致即销账，跨设备纯服务端基线更新即静默让位，其余写/重试/离线重放统一携带基线与校准客户端时间头）。
  - **后端纳秒 CAS、同设备直通与单次联查**：进度写入与删除统一用 `RFC3339Nano` 并在事务内核验 `book_progress_write_order`——**同设备（`last_writer_id` 匹配且无后续无序写）走 `sequence` 单调锁直通防 NAS 时钟偏差误杀**，跨设备优先纯服务端基线 CAS（兜底客户端校准时间），过时返 `ErrStaleBookProgressWrite` 并由 `PATCH`/`DELETE`/`POST /beacon` 统一回幂等 `204` + `X-FK115-Progress-Stale: 1`（不发 `X-FK115-Progress-Updated-At`）；写后以单次主键 `LEFT JOIN` 返回完读态，消除额外点查。
  - **跨设备进度冲突非阻塞横条与基线推进**：Web（`ReaderProgressConflict.ts` 独立 MRU-256 `localBookSnapshots` + `isCurrentChapterReady` 门控防开卷自污染）与 Android（`ReaderProgressConflictController.kt` `shouldDeferInitialOverwrite`）在探测到更晚远端进度时以非阻塞横条提示；无论用户点击跳转、忽略、本地翻页或迟到探测被翻页抢占，双端必同步推进 `serverBaselines` 与单调时钟，防后续本地上报撞 `X-FK115-Progress-Stale: 1` 静默丢弃。
  - **Readium R2Progression `modified` 防回滚**：`PUT /api/v1/books/{bookID}/progression`（`internal/httpserver/komga_v2_parity.go`）将非零 `modified` 经 `WithBookProgressClientUpdatedAt` 注入 CAS 写入上下文，命中 `ErrStaleBookProgressWrite` 返 `409 Conflict` + `X-FK115-Progress-Stale: 1`。
- **易踩坑与破坏面**：放开 CSRF/`?u`/必填 `writerId`+`sequence` 会致跨站伪造、切号串写或乱序覆写；在 `Progress-Stale: 1` 推进基线、移除同设备直通或秒级截断会绕过 CAS 或在时钟偏移时丢草稿；发 Beacon 即刻删草稿会在失败时丢末页。
- **守卫单测**：`internal/httpserver/beacon_progress_test.go`、`internal/httpserver/komga_v2_parity_test.go`、`internal/database/progress_client_ts_test.go`、`scripts/invariants-gate.test.cjs`、`scripts/ui-mobile-shell-and-bridge.test.cjs`、`scripts/reader-settings.test.cjs`、`android/app/src/test/java/io/github/xjogger/fakekomga115/eink/EinkBookshelfApiTest.kt`。
