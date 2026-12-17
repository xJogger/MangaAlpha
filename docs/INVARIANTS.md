# Architecture Invariants & Hidden Assumptions Ledger（总纲）

本文档是 MangaAlpha 跨层架构不变量与隐藏假设的总纲导航。为保证任意 AI 助手与开发者都能在单次文件读取窗口内完整掌握目标故障域契约，全量台账按领域拆分为 **「1 份总纲 + 7 张分片卡」**，并受 Go / Node 自动化门禁严格限制体积与标题规范：
- 本总纲上限 **`<= 24,000 B`**；`docs/invariants/` 下 7 张分片卡每张严格 **`<= 42,000 B`**（低于单次 `read_file` 46,080 B 上限）；
- 全部 7 份子目录 `AGENTS.md` 每份严格 **`<= 55` 行**；
- 禁止在分片卡的 `##` / `###` 标题中写入版本号（如 `v4.x`），所有条目按稳定故障域与 `### X.Y` 节号长期维护。

---

## 三大研发铁律（改前必读）

1. **「唤醒即新写」**：任何改动一旦递增 Schema、索引、词典或迁移版本号（如 `terms_schema_version`、`sidecarCJKIndexVersion`、`search_fts_*_version`）或激活既有旧迁移分支，等同于新写整条路径——**必须通读整段迁移/升级函数，按百万级数据量逐条核算 SQL 执行计划与索引覆盖**，严禁“只改版本号、默认旧分支安全”。
2. **「排雷连坐横扫」**：每修复一类结构性故障（慢 SQL / 无索引扫描、长持锁 / 死锁、整数或浮点溢出、SSRF / 3xx 凭据泄漏、句柄悬挂或缓存串读），**必须全仓 `git grep` 横扫全部姊妹文件与同构路径**，并在交付结论中显式出具 `[Sibling Sweep]` 清单，严禁只修单点留同病。
3. **「启动主线程 `< 50ms` 零重活」**：HTTP 监听就绪前的进程启动主线程必须保持 `< 50ms` 轻量化，**严禁在启动主线程同步执行涉及 `> 10,000` 行扫描、全表/索引重建、FTS 构筑或大库迁移的重活**；存量升级统一拆分为「只读快挂载（`< 5ms`）+ 后台两阶段异步迁移/原子切换」，同时全仓禁止重型 `func init()`。

---

## 全局十大架构红线速览

1. **零隐式拆包与空挂载点保护**：扫库、离线刮削、书架浏览、详情加载、Kobo `library/sync`、`HEAD /download` 及单册/页缩略图严禁读取归档内部字节；已有书籍的本地/SMB/WebDAV 根目录返回 `0` 项必须拒绝提交扫描。（详见 `03`、`04`、`05`）
2. **按需流式读取与加密容错**：115/WebDAV 仅按 HTTP `Range` 分块流式读取并限速；本地/SMB 经 `*os.File` 随机读且跳过 Range 缓存；ZIP/非固实 RAR/PDF/EPUB 纯 Go 流式读取，网络/超时/取消错严禁误判为 `422` 格式错或密码错。（详见 `03`）
3. **多用户 RBAC、`UserScope` Fail-Closed 与写安全**：管理员与 `/api/agent/v1/*` 必经 `requireAdmin` 返 `403`；浏览器写请求强检同源 CSRF 与 `X-FK115-User-Id`；空书库白名单 fail-closed 返回空集；隐藏库（`enabled = 0`）与 NSFW 彻底隔离；未登录态与公开端点零版本泄露。（详见 `01`、`03`、`05`）
4. **书架缓存修订与 HTTP 缓存键规范**：只读 GET 端点严禁递增 `shelf_revision.catalog`；单用户可见性走 `VisibilityCacheKey`；封面统一走 `coverThumbURL`（`?u=<uid>&v=<ver>&defer=1&placeholder=1`），纯会话 Cookie 图片响应 `Vary` 禁含 `Authorization`；省流显式携带 `low_bw=1`。（详见 `01`、`05`）
5. **主库 SQLite 事务锁与物理页布局**：写事务统一走 `WithTx`/`beginTx` 保证失败同连接 `ROLLBACK`；读页热路径包裹 `WithOptionalCacheWrites`；`zip_indexes` 不读 `index_json` 必显式 `INDEXED BY idx_zip_indexes_summary`；宽表排序走 `WITH _page AS MATERIALIZED` 窄 `rowid` 分页；统计走 `O(1)` 预聚合触发器。（详见 `02`）
6. **五大 SQLite 库无索引禁查列与句柄生命周期**：严禁对 `bgm_subject_relations.related_subject_id`（建索引前）写关联 `EXISTS/IN`、对 `bgm_terms.subject_id` 循环单条 `DELETE`、对 FTS5 `UNINDEXED` 列过滤或在生产路径跑全表 FTS5 `integrity-check`；`immutable=1` 侧车原位写前必先 `m.unloadSource(id)`，Bangumi 伴生库必守 `ftsReadMu` + `updateWg`/`ftsWg` 闭环。（详见 `02`、`05`）
7. **联合库（OverlayFS）状态一致性**：成员物理库对前台隐藏；配置大改须短事务提交后再 `tx == nil` 分块增量刷新；同步稀疏绑定、封面候选、匹配联合书字段的 `BookVersion` 与受 `book_read_progress_tombstones` 约束的进度合并，解绑/停用按契约写回物理源。（详见 `03`）
8. **离线刮削单向依赖、Unicode 规范化与 SSRF 底座**：`internal/bangumi` 严禁反向导入 `internal/extmeta`；保护 `manual`/`agent` 与 `*Lock` 字段锁；公网/扩展源下载统一走 `netguard.NewSafeDownloadClient` + `NewIdleTimeoutReader`；Unicode 规范化统一走 `internal/cjk`（禁全局 `NFKC`、禁改动 `NormalizeUnionSeriesPath`）。（详见 `05`）
9. **纯 Go（`CGO_ENABLED=0`）与三端/双风味确定性边界**：Web 与 Android 气泡/滤镜共享单一零 STL C++17 真相源（`-ffp-contract=off`、`qNaN` 透传、0 LSB 确定性）；Android `standard`/`eink` 双风味物理隔离且锁定 `minSdk 23`；`WebResourceResponse` 禁传 `3xx`；`reader-return.js` 保持纯 ES5。（详见 `06`、`07`）
10. **零隐私泄露与双层门禁棘轮**：严禁私人路径、内网 IP、真实 Token 或实漫标题落盘/入日志；双层 Git `pre-push` 全历史零豁免扫描 + 40 位 SHA 干净工作区回执；5A 真实漫画气泡零容忍红线与 `known_limitations.json` 单向收缩棘轮。（详见 `04`、`07`）

---

## 七张分片卡路由导航表

修改任意代码前，先按故障域打开对应分片卡（每张均 `< 42 KB`，可一次完整读完）：

| 分片卡 | 覆盖节号 | 核心故障域与契约范围 |
| :--- | :--- | :--- |
| [01-shelf-http-and-auth.md](invariants/01-shelf-http-and-auth.md) | `§1.1 ~ §1.4`、`§3.1 ~ §3.7` | `shelf_revision` 触发器白名单与 `VisibilityCacheKey`、封面/省流缓存键、HTTP/1.1 并发与 `503` 退避、出站 Transport、端口热切换、Chrome 160 `Vary` 边界、`read-progress/beacon` 三重锁 |
| [02-sqlite-tx-and-multi-db-schemas.md](invariants/02-sqlite-tx-and-multi-db-schemas.md) | `§2.1 ~ §2.8` | `WithTx` 同连接回滚、`WithOptionalCacheWrites`、`idx_zip_indexes_summary` 覆盖索引、单连接启动迁移、`CommitScopedRefresh`、`O(1)` 预聚合触发器、**全仓五大 SQLite 表结构与无索引禁查列底账** |
| [03-union-archive-and-watch.md](invariants/03-union-archive-and-watch.md) | `§4.1 ~ §4.4`、`§5.1 ~ §5.3`、`§5.8`、`§5.13` | 联合库稀疏绑定/NSFW/索引版本/进度墓碑/解绑写回、零隐式拆包、OPDS 40M 像素守卫、归档错误分类、PDFium WASM 缓存与 `watch-agent` 早分流、手动扫库偏好与混合联合库补封面隔离 |
| [04-kobo-feedback-and-ops.md](invariants/04-kobo-feedback-and-ops.md) | `§5.4`、`§5.6`、`§5.11`、`§6.13` | Kobo FAT32 短 ID / 旧长 ID 平滑迁移 / 离线兼容与 OIDC / `EPUB3FL` / 滑窗预转码 / 设备端移除表、官方反馈中心隐私与 `MAFB` 脱敏、双层 Git `pre-push` 防泄漏与 40 位 SHA 门禁回执 |
| [05-scrape-cjk-extmeta-and-netguard.md](invariants/05-scrape-cjk-extmeta-and-netguard.md) | `§5.5`、`§5.7`、`§5.9 ~ §5.10`、`§5.12`、`§5.14 ~ §5.16` | 元数据顺延链、外部入库微刮削与 Bangumi `1010` 隔离、`ScrapeEngine v2` / `MASM v2` / 跨语种与音素索引、`1A` 封面 `404/503` vs `?placeholder=1`、`2A` 滑动会话、`netguard` SSRF、Unicode 五大家族与 392 万条 Sidecar 外科修补、**Bangumi `< 5ms` 启动与 `ftsReadMu` 闭环** |
| [06-webui-eink-and-android-shell.md](invariants/06-webui-eink-and-android-shell.md) | `§6.1 ~ §6.8`、`§6.12` | `static/ui/src/*.js` 模块化行数与 Chrome 80+ 兼容、后台轮询、同页 `singleflight`、Android `WebResourceResponse` 禁 `3xx`、`NativeReaderActivity` 生命周期、`reader-return.js` 让位、漫画滤镜 WebGL2 缓存、Shizuku/墨水屏探针、Android 双风味物理隔离与 `minSdk 23` |
| [07-bubble-ai-and-filters.md](invariants/07-bubble-ai-and-filters.md) | `§6.9 ~ §6.11`、`§6.14 ~ §6.15` | 网页与 Android 漫画气泡单一真相源 `bubble_core.wasm` / `BubbleMicroUNet v4`、双端防撞网与 NeeView 三层滤镜及黄金对拍、Android 无锁位图租约与弹窗色彩一致性、5A 零容忍棘轮、烘焙反色 `invertLuma` 与 C++17 线程池 / `qNaN` / `0 LSB` 契约 |

---

## 七份子目录 `AGENTS.md` 路由导航表

进入以下任意高危子目录修改代码前，**必须**同步阅读该目录就近 `AGENTS.md` 与对应不变量分片卡：

| 子目录 `AGENTS.md` | 必读不变量分片卡 | 重点守卫边界 |
| :--- | :--- | :--- |
| [internal/database/AGENTS.md](../internal/database/AGENTS.md) | `01`、`02`、`03` | `WithTx`、`shelf_revision` 触发器、`idx_zip_indexes_summary`、联合库分块刷新、`UserScope` fail-closed、幂等迁移 |
| [internal/httpserver/AGENTS.md](../internal/httpserver/AGENTS.md) | `01`、`03`、`04`、`05`、`06` | 只读零拆包、读页写锁降级、封面 URL 与缓存头、RBAC/CSRF、`static/ui/src/*.js` 与 `eink.js`、Go/Node 双门禁 |
| [internal/bangumi/AGENTS.md](../internal/bangumi/AGENTS.md) | `02`、`05` | 禁导入 `extmeta`、45 万/30 万/100 万索引红线、`< 5ms` 启动与 `preloadChildTankobonIDs`、`ftsReadMu` 闭环、`ScrapeEngine v2` |
| [internal/extmeta/AGENTS.md](../internal/extmeta/AGENTS.md) | `02`、`05` | `immutable=1` 句柄与 `unloadSource`、400 万行 `ext_fts` 禁令与禁全表 `integrity-check`、`sidecarCJKIndexVersion`、`netguard` 下载 |
| [web/reader/AGENTS.md](../web/reader/AGENTS.md) | `01`、`06`、`07` | `apply-host.py` 宿主补丁、`useReaderPageURL`、`ImageSingleflight`、`bubble_core.wasm` 单一真相源与硬件门禁、5 套 Playwright E2E |
| [android/AGENTS.md](../android/AGENTS.md) | `06`、`07` | `WebResourceResponse` 禁 `3xx`、`ReaderPageStore` 单飞、`NativeReaderActivity` 配置变更、双风味物理隔离与 `minSdk 23` |
| [android/app/src/main/jni/AGENTS.md](../android/app/src/main/jni/AGENTS.md) | `07`（兼 `06` §6.12） | 零 STL 单 `.so`、`-ffp-contract=off` 0 LSB 确定性、线程池 `gPoolDispatchMu -> gPoolMu` 锁序、`qNaN`/`BUBBLE_STATUS_OOM`、WASM 重编与 60s Fuzz |

---

## 变更登记与自动化门禁

新增跨层隐藏假设时，必须在同一提交完成三步闭环：
1. 将条目登记到对应 `docs/invariants/01~07` 分片卡（严禁堆积回本总纲或写版本号进 `##`/`###` 标题）；
2. 在 Go 门禁 [internal/httpserver/invariants_gate_test.go](../internal/httpserver/invariants_gate_test.go) 或前端门禁 [scripts/invariants-gate.test.cjs](../scripts/invariants-gate.test.cjs) 补齐可执行守卫单测；
3. 运行 `go test -race -count=1 ./internal/httpserver -run 'TestInvariant|TestInvariantsShards'` 与 `node --experimental-strip-types --test scripts/invariants-gate.test.cjs` 验证体积、标题规范与跨层契约全绿。
