# Architecture Invariants & Hidden Assumptions Ledger（总纲）

本文档是 MangaAlpha 跨层架构不变量与隐藏假设的总纲导航。为保证任意 AI 助手与开发者都能在单次文件读取窗口内完整掌握目标故障域契约，全量台账采用 **「B 树活页分册（五道防线 2.1）」** 体系，并受 Go / Node 自动化门禁严格限制体积、节号密度、注册一致性与标题规范：
- **体积、单节与单条子弹项硬上限**：本总纲硬上限 **`<= 24,000 B`**（目标 `<= 15,000 B`）；`docs/invariants/` 下各活页分册文件名严格匹配 `^\d{2}[a-z]?-[a-z0-9-]+\.md$`，单册硬上限 **`<= 40,000 B`**（触达阈值自动裂变为 `05a`/`05b` 形态，远低于单次 `read_file` 46,080 B 上限）；任意单个 `### X.Y` 小节硬上限 **`<= 8,500 B`**；任意单条契约子弹项（`^\s*-\s+`）硬上限 **`<= 1,350 B`**（仅留一句话电报体红线与源码函数指针，局部步骤留在源码注释）；
- **总纲路由表双向注册、活代码引用计数 GC 与退役墓碑**：本总纲路由表相对链接、`docs/invariants/*.md` 磁盘文件与 `worker_dispatch` 路由表三方严格双向一致（禁止无链接孤儿分册或悬空断链）；Go/Node 双端门禁采用「单条契约子弹项 `<= 1,350 B` + 总纲路由表双向注册 + 活代码引用计数 GC + [docs/INVARIANTS_RETIRED.md](INVARIANTS_RETIRED.md) 退役墓碑」机制——现役 `### X.Y` 集合与总纲路由表逐册双向精确同步且每节活代码引用 `ref_count >= 1`，彻底淘汰且 `ref_count == 0` 的老节迁入退役墓碑永久封存防串号（历史基线节号严禁无墓碑消失）；
- **子目录指南上限**：全部 9 份子目录 `AGENTS.md` 每份严格 **`<= 55` 行**；
- **主权红线与双轨决策账本分治**：本总纲与分册仅登记**跨层架构不变量**（AI 严禁削弱、绕过或篡改）；用户主权决策（`UD-01`~`UD-08`）与 AI 工程折中阈值常量强绑定台账（`AT-01`~`AT-15`）统一登记于 [docs/DECISIONS.md](DECISIONS.md)，受 `scripts/verify-decisions.py` 自动化校验；
- **零版本号与零临时波次标题**：严禁在任意分册的 `##` / `###` 标题中写入发行版本号（如 `v4.x` / `v4.5.2`）或临时波次/评审代号（如 `Rev*`、`Pro-*`、`Wave-*`、`WP*`），所有条目按稳定故障域与 `### X.Y` 节号长期原地演进。

---

## 三大研发铁律（改前必读）

1. **「唤醒即新写」**：任何改动一旦递增 Schema、索引、词典或迁移版本号（如 `terms_schema_version`、`sidecarCJKIndexVersion`、`search_fts_*_version`）或激活既有旧迁移分支，等同于新写整条路径——**必须通读整段迁移/升级函数，按百万级数据量逐条核算 SQL 执行计划与索引覆盖**，严禁“只改版本号、默认旧分支安全”。
2. **「排雷连坐横扫」**：每修复一类结构性故障（慢 SQL / 无索引扫描、长持锁 / 死锁、整数或浮点溢出、SSRF / 3xx 凭据泄漏、句柄悬挂或缓存串读），**必须全仓 `git grep` 横扫全部姊妹文件与同构路径**，并在交付结论中显式出具 `[Sibling Sweep]` 清单，严禁只修单点留同病。
3. **「启动主线程 `< 50ms` 零重活」**：HTTP 监听就绪前的进程启动主线程必须保持 `< 50ms` 轻量化，**严禁在启动主线程同步执行涉及 `> 10,000` 行扫描、全表/索引重建、FTS 构筑或大库迁移的重活**；存量升级统一拆分为「只读快挂载（`< 5ms`）+ 后台两阶段异步迁移/原子切换」（跨大版本一次性重迁移经 `UpgradeMaintenanceGate` 融合单遍完成，日常上游数据更新严禁弹维护页），同时全仓禁止重型 `func init()`。

---

## 全局十大架构红线速览

1. **零隐式拆包与空挂载点保护**：扫库、离线刮削、书架浏览、详情加载、Kobo `library/sync`、`HEAD /download`、单册/页缩略图及冷 EPUB 后台预取严禁读取归档内部字节；已有书籍的本地/SMB/WebDAV/115/Google Drive 根目录返回 `0` 项必须拒绝提交扫描；`Rclone Crypt` 扫库零字节解密且 `rawSize <= 32` 延迟首读校准，Range 盘缓存仅存密文块。（详见 `03`、`04`、`05`）
2. **按需流式读取与加密容错**：115/WebDAV/Google Drive 仅按 HTTP `Range` 分块流式读取并限速（Google Drive 扫库懒加载裸 `drive.Fs` `ListR`、读页走 `fileId` `O(1)` Range 直读）；本地/SMB 经 `*os.File` 随机读且跳过 Range 缓存；ZIP/非固实 RAR/PDF/EPUB 纯 Go 流式读取（PDFium 每次归还前释放文档与 `ReaderAt`），网络/超时/取消错严禁误判为 `422` 格式错或密码错。（详见 `03`）
3. **多用户 RBAC、`UserScope` Fail-Closed 与写安全**：管理员与 `/api/agent/v1/*` 必经 `requireAdmin` 返 `403`；浏览器写请求强检同源 CSRF 与 `X-FK115-User-Id`；`argonSem` 限并发且 `authRateLimiter` 淘汰保护已封禁条目；空书库白名单 fail-closed 返回空集；隐藏库（`enabled = 0`）与 NSFW 彻底隔离；未登录态与公开端点零版本泄露。（详见 `01`、`03`、`05`）
4. **书架缓存修订与 HTTP 缓存键规范**：只读 GET 端点严禁递增 `shelf_revision.catalog`；单用户可见性走 `VisibilityCacheKey`；封面统一走 `coverThumbURL`（`?u=<uid>&v=<ver>&defer=1&placeholder=1`），带 `Set-Cookie` 强制 `no-store`、`showNSFW` 封面禁 24h 强缓存，纯会话 Cookie 图片响应 `Vary` 禁含 `Authorization`；省流显式携带 `low_bw=1`。（详见 `01`、`05`）
5. **主库 SQLite 事务锁与物理页布局**：写事务统一走 `WithTx`/`beginTx` 保证失败同连接 `ROLLBACK`；Android 打开任意库前固定 `PRAGMA temp_store_directory`，重建父表迁移在事务外独立连接关外键；读页热路径包裹 `WithOptionalCacheWrites`；`zip_indexes` 不读 `index_json` 必显式 `INDEXED BY idx_zip_indexes_summary`；宽表排序走 `WITH _page AS MATERIALIZED` 窄 `rowid` 分页；统计走 `O(1)` 预聚合触发器与级联失效。（详见 `02`）
6. **五大 SQLite 库无索引禁查列与句柄生命周期**：持久化触发器/索引/视图严禁引用运行期自定义 Go SQLite 函数；严禁对未建索引的 `bgm_subject_relations.related_subject_id` 写关联 `EXISTS/IN`、对 `bgm_terms.subject_id` 循环单条 `DELETE`、对 FTS5 `UNINDEXED` 列过滤或生产跑全表 FTS5 `integrity-check`；`immutable=1` 侧车原位写前必先 `m.unloadSource(id)`，Bangumi 伴生库必守 `ftsReadMu` + `updateWg`/`ftsWg` 闭环。（详见 `02`、`05`）
7. **联合库（OverlayFS）状态一致性**：成员物理库对前台隐藏；配置大改须短事务提交后再 `tx == nil` 分块增量刷新；同步稀疏绑定、封面候选、匹配联合书字段且跳过 EPUB 的 `BookVersion` 与受 `book_read_progress_tombstones` 约束的进度合并，解绑/停用按契约写回物理源。（详见 `03`）
8. **离线刮削单向依赖、Unicode 规范化、SSRF 底座与父子超时预算防倒挂**：`internal/bangumi` 严禁反向导入 `internal/extmeta`；保护 `manual`/`agent` 与 `*Lock` 字段锁；`cjk.FTSSeparator` 四包三库共享禁擅改；公网/扩展源下载统一走 `netguard.NewSafeDownloadClient` + `NewIdleTimeoutReader`；多级串行回退/探测子超时总和必须严格 `<` 外层父 `Context` 总预算，严禁前序耗尽父 `ctx` 饿死末级兜底；Unicode 规范化统一走 `internal/cjk`（禁全局 `NFKC`、禁改动 `NormalizeUnionSeriesPath`）。（详见 `01`、`05`）
9. **纯 Go（`CGO_ENABLED=0`）与三端/双风味确定性边界**：Web 与 Android 气泡/滤镜共享单一零 STL C++17 真相源（`-ffp-contract=off`、`qNaN` 透传、0 LSB 确定性）；Android `standard`/`eink` 双风味物理隔离且锁定 `minSdk 23`；`WebResourceResponse` 禁传 `3xx`；`reader-return.js` 保持纯 ES5。（详见 `06`、`07`）
10. **零隐私泄露与双层门禁棘轮**：严禁私人路径、内网 IP、真实 Token 或实漫标题落盘/入日志；双层 Git `pre-push` 全历史零豁免扫描 + 40 位 SHA 干净工作区回执；5A 真实漫画气泡零容忍红线与 `known_limitations.json` 单向收缩棘轮。（详见 `04`、`07`）

---

## B 树活页分册路由导航表

修改任意代码前，先按故障域打开对应活页分册（每册均 `<= 40,000 B`、单节 `<= 8,500 B`，可一次完整读完；超限自动裂变为 `XXa`/`XXb` 并在本表双向登记）：

| 活页分册 | 覆盖节号 | 核心故障域与契约范围 |
| :--- | :--- | :--- |
| [01-shelf-http-and-auth.md](invariants/01-shelf-http-and-auth.md) | `§1.1 ~ §1.4`、`§3.1 ~ §3.7` | `shelf_revision` 触发器、`X-FK115-Catalog-Revision` 只读头与 `VisibilityCacheKey`、封面/`Set-Cookie`/`showNSFW`/`eink=1` `MAEINK01`/省流缓存键、冷封面 `503` 与非 `defer` 预算、已登录 `capabilities`/`koreader.*` 凭据拦截、出站 Transport / 父子超时预算与 Bangumi 追番、端口热切与停机序、Chrome 160 `Vary`、`read-progress/beacon` 三重锁 |
| [02-sqlite-tx-and-multi-db-schemas.md](invariants/02-sqlite-tx-and-multi-db-schemas.md) | `§2.1 ~ §2.10` | `WithTx` 回滚、`WithOptionalCacheWrites`、`idx_zip_indexes_summary` 覆盖索引、Android `temp_store_directory` 与事务外关外键迁移、实时监听三套全局锁序/句柄释放/跨源匹配、`O(1)` 统计触发器/级联失效/常量默认值列迁移与批任务完结前推 `catalog`、**五大 SQLite 表结构与无索引禁查列/TSID 部分索引与融合迁移/`UpgradeMaintenanceGate` 与三引擎 `EXPLAIN QUERY PLAN` 门禁、`user_page_favorites` 单页收藏无级联解绑/引用计数删盘与缓存安全** |
| [03-union-archive-and-watch.md](invariants/03-union-archive-and-watch.md) | `§4.1 ~ §4.4`、`§5.1 ~ §5.3`、`§5.8`、`§5.13`、`§5.17` | 联合库稀疏绑定/NSFW/索引版本（跳过 EPUB）/进度墓碑/解绑写回、零隐式拆包与冷 EPUB 预取跳过/OPDS 契约、40M 像素守卫、归档错误分类、PDFium WASM 编译缓存与句柄归还释放、`watch-agent` 早分流、手动扫库偏好与混合联合库补封面隔离、单压缩包多子文件夹虚拟分话零拆包/正交进度聚合与跨包连读 |
| [04-kobo-feedback-and-ops.md](invariants/04-kobo-feedback-and-ops.md) | `§5.4`、`§5.6`、`§5.11`、`§6.13` | Kobo FAT32 短 ID / 条件 v1/v2 `ProfileHash` / `internal/einkimg` 低内存流式滑窗与 `tests/contracts/eink_offload/` 黄金锁 / `koboNativeResources` / 离线兼容与 OIDC / `EPUB3FL` / 滑窗预转码 / 移除表、官方反馈隐私与 `MAFB` 脱敏、油猴零密钥配对、双层 Git `pre-push` 防泄漏与 40 位 SHA 门禁回执 |
| [05-scrape-cjk-extmeta-and-netguard.md](invariants/05-scrape-cjk-extmeta-and-netguard.md) | `§5.5`、`§5.7`、`§5.9 ~ §5.10`、`§5.12`、`§5.14 ~ §5.16` | 顺延链、微刮削与 `1010` 隔离、`ScrapeEngine v2`/`MASM v2`（对称 INT8 禁 `-128`、音素禁 `'q'`、装饰版式分离与召回阈值）、Windows 托盘/自更新安全交换与脱敏报错、`1A` 封面与四级封面优先级链/`2A` 会话/`argonSem`/`authRateLimiter`/KMReader `null` 过滤、`netguard` SSRF、`cjk.FTSSeparator` 与 Unicode/Sidecar 外科修补、Bangumi `< 5ms` 启动与 `ftsReadMu` 闭环 |
| [06-webui-eink-and-android-shell.md](invariants/06-webui-eink-and-android-shell.md) | `§6.1 ~ §6.8`、`§6.12`、`§6.16 ~ §6.17` | `static/ui/src/*.js` 19 分片与窄屏 5-Tab（书单 3-Tab 含单页收藏）、`/eink` 纯黑白零 JS 静态指引页退役与 Chrome 80+ 兼容、后台轮询、同页 `singleflight`、Android `WebResourceResponse` 禁 `3xx`、`NativeReaderActivity` 生命周期、`reader-return.js` 让位、漫画滤镜 WebGL2 缓存、Shizuku/墨水屏探针、Android 双风味同源电纸书与物理隔离/`minSdk 23`/纯黑白黑夜模式及 `eink_offload_v1` 客户端、多语言注册表底座（`MA.i18n`/`READER_LOCALE_REGISTRY`）、私有沙盒离线缓存与 `dataSync` 保活 |
| [07-bubble-ai-and-filters.md](invariants/07-bubble-ai-and-filters.md) | `§6.9 ~ §6.11`、`§6.14 ~ §6.15` | 网页与 Android 三档放大模式（含零 AI 普通局部放大镜）与漫画气泡单一真相源 `bubble_core.wasm` / `BubbleMicroUNet v4`、双端防撞网与 NeeView 三层滤镜及黄金对拍、Android 无锁位图租约与弹窗色彩一致性、5A 零容忍棘轮、烘焙反色 `invertLuma` 与 C++17 线程池 / `qNaN` / `0 LSB` 契约 |

---

## 九份子目录 `AGENTS.md` 路由导航表

进入以下任意高危子目录修改代码前，**必须**同步阅读该目录就近 `AGENTS.md` 与对应活页分册：

| 子目录 `AGENTS.md` | 必读活页分册 | 重点守卫边界 |
| :--- | :--- | :--- |
| [internal/database/AGENTS.md](../internal/database/AGENTS.md) | `01`、`02`、`03` | `WithTx`、`shelf_revision` 触发器、`idx_zip_indexes_summary`、联合库分块刷新、`UserScope` fail-closed、幂等迁移 |
| [internal/httpserver/AGENTS.md](../internal/httpserver/AGENTS.md) | `01`、`03`、`04`、`05`、`06` | 只读零拆包、读页写锁降级、封面 URL 与缓存头、RBAC/CSRF、`static/ui/src/*.js` 与 `/eink` 静态指引页、Go/Node 双门禁 |
| [internal/httpserver/static/ui/AGENTS.md](../internal/httpserver/static/ui/AGENTS.md) | `01`、`06` | 19 分片 IIFE 与 `MA.*` 冻结、Chrome 80+ 语法边界、双主题 CSS 变量、封面唯一入口与跨账号隔离、无水泥 UI 运行时测试 |
| [internal/bangumi/AGENTS.md](../internal/bangumi/AGENTS.md) | `02`、`05` | 禁导入 `extmeta`、45 万/30 万/100 万索引红线、`< 5ms` 启动与 `preloadChildTankobonIDs`、`ftsReadMu` 闭环、`ScrapeEngine v2` |
| [internal/extmeta/AGENTS.md](../internal/extmeta/AGENTS.md) | `02`、`05` | `immutable=1` 句柄与 `unloadSource`、400 万行 `ext_fts` 禁令与禁全表 `integrity-check`、`sidecarCJKIndexVersion`、`netguard` 下载 |
| [web/reader/AGENTS.md](../web/reader/AGENTS.md) | `01`、`06`、`07` | `apply-host.py` 宿主补丁、`useReaderPageURL`、`ImageSingleflight`、`bubble_core.wasm` 单一真相源与硬件门禁、5 套 Playwright E2E |
| [android/AGENTS.md](../android/AGENTS.md) | `06`、`07` | `WebResourceResponse` 禁 `3xx`、`ReaderPageStore` 单飞、`NativeReaderActivity` 配置变更、双风味物理隔离与 `minSdk 23` |
| [android/app/src/main/jni/AGENTS.md](../android/app/src/main/jni/AGENTS.md) | `07`（兼 `06` §6.12） | 零 STL 单 `.so`、`-ffp-contract=off` 0 LSB 确定性、线程池 `gPoolDispatchMu -> gPoolMu` 锁序、`qNaN`/`BUBBLE_STATUS_OOM`、WASM 重编与 60s Fuzz |
| [scripts/AGENTS.md](../scripts/AGENTS.md) | `04`（`§6.13`） | 真库升级沙箱磁盘红线、远端 ARM64 重型验证自毁清场、Schema v2 HMAC 回执与双层 `pre-push`、防 TOCTOU 漂移与零定时工作流 |

---

## 变更登记、`// INVARIANT(§X.Y)` 双向挂牌与自动化门禁

### 高危注释双向挂牌铁律（`// INVARIANT(§X.Y)`）
凡在生产源码中写下涉及跨文件协议、无索引禁查列、全局锁序、结构体字段禁令或跨层生命周期的高危避坑注释，**必须**在同一提交同步登记至对应 `docs/invariants/*.md` 分册，并在该注释块显式挂载 `INVARIANT(§X.Y)` 锚点（多节以逗号分隔，如 `// INVARIANT(§2.8, §5.16)`）。全仓受 `TestInvariantSourceCommentAnchorsGate` 与 `TestInvariantDiffNewAnchorsSyncManualGate` 双重强校验：源码内每个 `INVARIANT(§X.Y)` 必须指向台账中真实存在的唯一节号，且任意分支相对主干净新增挂牌时对应 `docs/invariants/*.md` 小节正文必须同步更新，杜绝悬空注释或台账滞后脱钩。

### 四步登记与门禁闭环
1. 将条目原地演进到对应 `docs/invariants/*.md` 活页分册（严禁堆积回本总纲；保持单册 `<= 40,000 B`、单节 `<= 8,500 B`，超限裂变为 `XXa`/`XXb` 并同步更新本总纲与 `worker_dispatch` 路由表；标题严禁版本号与临时波次/评审代号）；
2. 生产源码高危避坑注释同步挂载 `// INVARIANT(§X.Y)` 锚点；
3. 在 Go 门禁 [internal/httpserver/invariants_gate_test.go](../internal/httpserver/invariants_gate_test.go) 或前端门禁 [scripts/invariants-gate.test.cjs](../scripts/invariants-gate.test.cjs) 补齐可执行守卫单测；
4. 运行 `go test -race -count=1 ./internal/httpserver -run 'TestInvariant|TestInvariants'` 与 `node --test scripts/invariants-gate*.test.cjs` 验证体积、单节与单条子弹项上限、双向防孤儿与路由表双向注册、活代码引用计数 GC 与退役墓碑、`// INVARIANT(§X.Y)` 锚点与 diff 防滞后同步及跨层契约全绿。
