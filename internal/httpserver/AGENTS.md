# internal/httpserver/AGENTS.md

> 修改本目录路由、中间件、封面/页图响应、Kobo/OPDS 协议或前端 `static/ui/src/` 前，必须先查阅 [docs/INVARIANTS.md](../../docs/INVARIANTS.md) 及分片 [01-shelf-http-and-auth.md](../../docs/invariants/01-shelf-http-and-auth.md)、[03-union-archive-and-watch.md](../../docs/invariants/03-union-archive-and-watch.md)、[04-kobo-feedback-and-ops.md](../../docs/invariants/04-kobo-feedback-and-ops.md)、[05-scrape-cjk-extmeta-and-netguard.md](../../docs/invariants/05-scrape-cjk-extmeta-and-netguard.md)、[06-webui-eink-and-android-shell.md](../../docs/invariants/06-webui-eink-and-android-shell.md)。

## 关键文件

- `server.go` / `komga.go` / `admin.go` / `admin_settings_cache.go` / `admin_jobs_metadata.go`：鉴权、CSRF、封面/页图、书库/设置/缓存与任务/元数据管理接口。
- `kobo.go` / `kobo_sync.go` / `opds.go` / `low_bandwidth.go` / `eink_offload.go` / `eink.go`：Kobo、OPDS、省流重采样、电纸书算力卸载与 `/eink` 零 JS 静态指引页。
- `static/ui/src/*.js` / `static/ui/app.css`：模块化 SPA 与双主题样式。
- `invariants_gate*_test.go`（`invariants_gate_test.go` 底座 + `ledger`/`seals_salts`/`http_shelf`/`db_union`/`scrape_ops`/`filesize` 6 分册）/ `v40_w2a_test.go`：架构门禁、行数棘轮与契约回归单测。

## 硬边界（6 条）

1. **只读端点严禁递增 `shelf_revision.catalog` 或隐式拆包**：
   - 书架、详情、缩略图、页图、Kobo `library/sync` 与 `HEAD /kobo/{token}/v1/books/{id}/download` 不得触发 `shelf_revision.catalog` 增长，不得读取归档内部字节，且 `kobo_sync.go` 严禁调用 `EnqueueComics`。
2. **读页热路径降级与取消容错**：
   - 页图与流式下载处理器必须包裹 `database.WithOptionalCacheWrites`；网络/超时/`context.Canceled` 错严禁包装成 `422` 格式错或密码错，取消请求严禁输出 `200` 占位图或刷 `ERROR` 日志。
3. **封面 URL 唯一入口、缓存头与 OPDS 像素安全**：
   - SPA 封面统一走 `coverThumbURL`（`?u=<uid>&v=<ver>&defer=1`），严禁手拼裸 `/thumbnail` 或追加 `_r=` 污染缓存键；冷封面满载快返 `503`（`Retry-After: 1`）+ 前端按协议自适应 4（HTTP/1.1）/ 8（HTTP/2+）并发有界重试。
   - 受保护页图仅 `?u=<uid>` 匹配的非 `/raw` 允许私有缓存；裸页图、`/raw`、占位图与不匹配请求须 `private, no-store`；OPDS `?convert=jpeg` 必须校验 `maxResamplePixels`（40M）与 `lowBandwidthWorkers`。
4. **多用户 RBAC、CSRF 与任务生命周期**：
   - 后台与 `/api/agent/v1/*` 必须经 `requireAdmin` 返回 `403`；写请求校验同源 CSRF 与 `X-FK115-User-Id`；隐藏或删除书库立即取消进行中任务；未登录与公开端点不泄露版本号或代号。
5. **前端模块化、轮询与双主题红线**：
   - `static/ui/src/*.js` 单文件上限 `<= 3500` 行，禁止恢复单体 `static/ui/app.js`；后台轮询统一走 `schedulePoll`/`stopPolling` 并绑定 `routeSeq` 与 `pollInFlight`。
   - 保留 `window.__mangaalphaOnReaderReturn` 供 Android `reader-return.js` 让位；样式全走 `app.css` 双主题变量，桌面与 `360px ~ 390px` 竖屏无横向溢出。
6. **改动必跑门禁**：
   - 任何源码/前端改动须同步通过 Go 门禁与 Node 门禁测试。

## 本地验证

```bash
node scripts/ui-bundle.cjs --check && node --check android/app/src/main/assets/reader-return.js
node --test scripts/invariants-gate*.test.cjs scripts/ui-series-detail-view.test.cjs scripts/ui-cover-loader-and-policy.test.cjs
go test -race ./internal/httpserver -run 'TestInvariant|TestW2A'
```
