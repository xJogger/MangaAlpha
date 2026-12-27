# MangaAlpha 决策账本

> `UD` 禁改；`AT` 强绑定源码。

## 一、 用户主权决策区（UD-01 ~ UD-08 · AI 禁改）

- **UD-01** 零隐式拆包：扫库/刮削/浏览/详情/Kobo 同步与 `HEAD`/冷 EPUB 预取禁读归档字节；非空库根返 `0` 项拒删空。
- **UD-02** 联合库 `1B` 与四级封面：隐藏成员库；封面守 Tier-1 上传 > Tier-2 单项 > Tier-3 当前库 `cover_policy`（禁穿透成员库）> Tier-4 全局，`local_first` 缺缓存无拆包回退外源。
- **UD-03** 删文件暂存与 `backups/` 金库：三删路径同事务暂存非白板记录，子账号仅复本人进度；共享封面删前核全引用 fail-closed；`backups/` 只增不删。
- **UD-04** 墨水屏原生双端纯黑白与手机 5-Tab：退役网页 `/eink` 书架（留零 JS 纯黑白静态指引页与 `/api/v1/eink/*` 卸载/探测）；Android 双风味同源电纸书与 KOReader 插件守纯黑白日夜零残影及共同项对齐；窄屏保底部 5-Tab 与软键盘收起。
- **UD-05** 三端抗摩尔纹与 16 阶抖动互斥：三端共享同源倍率自适应抗摩尔纹（禁预缩小后套源空间 `sigma`）；服务端 16 阶抖动软硬互斥，降级返 `no-store`。
- **UD-06** 115 突发桶可配：默认平滑防风控，后台与 Agent 可配 `api_rate_burst`（`[1, 20]`）并热重载。
- **UD-07** 4 GiB 分级 AI 气泡与三档放大：AI 气泡按硬件分级开放，全机型关闭/普通放大镜/AI 气泡三档并存。
- **UD-08** 自愿遥测与全路径脱敏：遥测仅服务端允许且用户显式开启上报；日志/诊断脱敏任意 Unix 非路由绝对路径与 UNC。

## 二、AI工程折中
- AT-01:`internal/database/store.go:defaultSQLiteCacheSizeKB=-16384``internal/database/store.go:defaultHeavySchemaMigrationThresholdBytes=4<<20``internal/database/heavy_conn.go:heavySQLiteCacheMinKB=32768``internal/database/heavy_conn.go:heavySQLiteCacheMaxKB=524288``internal/database/heavy_conn.go:heavySQLiteCacheAndroidMaxKB=49152``internal/database/heavy_conn.go:heavySQLiteCacheBudgetPct=15``internal/database/heavy_conn.go:heavySQLiteVMABudgetPct=35``internal/database/heavy_conn.go:heavySQLiteKBPerModerncVMA=28``internal/database/heavy_conn.go:heavySQLiteVMAMinCapKB=16384`
- AT-02:`internal/database/shelf_cache.go:groupedShelfMaxBytes=32<<20``internal/database/shelf_cache.go:groupedShelfMaxItems=32``internal/database/shelf_cache.go:shelfCacheMaxItems=256`
- AT-03:(无代码常量)
- AT-04:`internal/cache/cache.go:accessTouchBusyGrace=250 * time.Millisecond``internal/database/performance.go:downloadStatsBusyGrace=250 * time.Millisecond`
- AT-05:`internal/database/catalog.go:defaultLargeUnpagedBooksThreshold=2000``internal/database/metadata.go:taxonomyAuthorsUnpagedLimit=2000`
- AT-06:`internal/httpserver/low_bandwidth.go:maxResamplePixels=40000000``internal/httpserver/low_bandwidth.go:transcodeWorkersMin=1``internal/httpserver/low_bandwidth.go:transcodeWorkersMax=4``internal/httpserver/low_bandwidth.go:transcodeWorkersMem1GiBBytes=1<<30``internal/httpserver/low_bandwidth.go:transcodeWorkersMem2GiBBytes=1<<31``internal/httpserver/eink_offload.go:einkOffloadMaxEdge=3200``internal/httpserver/eink_offload.go:einkOffloadMaxScaledPixels=24000000``internal/httpserver/eink_offload.go:einkOffloadQueueTimeout=3 * time.Second``internal/einkimg/filters.go:maxStreamingScratchBytes=921600``internal/archive/pdf_syntax.go:pdfParseBudget=96<<20`
- AT-07:`internal/thumbnail/service.go:queuedForegroundBudget=60 * time.Millisecond``internal/thumbnail/service.go:defaultForegroundBudget=1500 * time.Millisecond``internal/thumbnail/service.go:nonDeferForegroundBudget=4 * time.Second`
- AT-08:`internal/oneonefive/client.go:DefaultRateBurst=1``internal/oneonefive/client.go:MinRateBurst=1``internal/oneonefive/client.go:MaxRateBurst=20`
- AT-09:`internal/kobo/service.go:AutoPreconvertWindowSize=10``internal/kobo/service.go:failedCooldownDuration=time.Hour``internal/kobo/service.go:maxFailedCooldownEntries=2048``internal/kobo/queue.go:DefaultConversionQPS=1.0`
- AT-10:`internal/database/search_fts.go:searchFTSSyncInlineLimit=500``internal/database/search_fts.go:searchFTSDrainBatchSize=2000`
- AT-11:`internal/remotemount/types.go:DefaultStartupDelay=5 * time.Second``internal/remotemount/types.go:DefaultSuwayomiPollInterval=3 * time.Minute``internal/remotemount/types.go:DefaultUnlockRateLimitPerMinute=10``internal/remotemount/types.go:DefaultSSEBackoffMax=60 * time.Second``internal/remotemount/types.go:DefaultMaxPageConcurrency=4``internal/remotemount/types.go:DefaultRangeCacheMaxBytes=512<<20``internal/thumbnail/virtual_cover.go:defaultVirtualCoverConcurrency=4`
- AT-12:`internal/extmeta/gallery_crosslingual_rerank.go:galleryBridgedMaxFTSQueries=4``internal/extmeta/gallery_crosslingual_rerank.go:galleryBridgedFTSLimit=32``internal/extmeta/gallery_crosslingual_rerank.go:galleryCrossLingualMaxCandidates=24``internal/extmeta/gallery_crosslingual_rerank.go:galleryCrossLingualMaxCE=4`
- AT-13:`web/reader/host/BubbleDetectionService.ts:STAGE3_PREWARM_DELAY_MS=180``web/reader/host/BubbleDetectionService.ts:STAGE3_PREWARM_VERDICT_TTL_MS=2500``web/reader/host/BubbleInteraction.ts:BLANK_TAP_REPLAY_MAX_AGE_MS=420`
- AT-14:`internal/httpserver/server.go:defaultMaxRequestBodyBytes=1<<20``internal/httpserver/sse.go:sseReplayBufferSize=1024``internal/database/search.go:ftsFallbackMaxSteps=3`
