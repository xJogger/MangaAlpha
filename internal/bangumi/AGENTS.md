# internal/bangumi/AGENTS.md

> 修改本目录离线索引、伴生 FTS、刮削决策、解析器或追踪器前，必须先查阅 [docs/INVARIANTS.md](../../docs/INVARIANTS.md) 及分片 [02-sqlite-tx-and-multi-db-schemas.md](../../docs/invariants/02-sqlite-tx-and-multi-db-schemas.md)（§2.8）、[05-scrape-cjk-extmeta-and-netguard.md](../../docs/invariants/05-scrape-cjk-extmeta-and-netguard.md)（§5.5、§5.7、§5.9、§5.10、§5.15、§5.16）。

## 关键文件

- `archive_index.go` / `archive_online_update.go` / `archive_terms_upgrade.go` / `archive_fts.go` / `archive_schedule.go`：离线主库查询与只读挂载、在线镜像下载/ZIP 导入、词典/关系索引与后台两阶段热切升级、伴生 FTS5 与定时更新。
- `match_decision.go` / `micro_engine_v2.go` / `masm_v2_cascade.go`：`ScrapeEngine v2` 评分、防误绑与级联决策。
- `parser.go` / `parser_hybrid.go` / `phonetic.go` / `crosslingual_dict.go`：标题规范化、音素索引与跨语种词典。
- `volume_probe.go` / `book_relations.go` / `tankobon_backfill.go` / `tracker.go`：零拆包子卷探针、单行本关系与进度追踪。

## 硬边界（5 条）

1. **单向包依赖与安全下载底座**：
   - **严禁导入 `internal/extmeta`**（受 Go 门禁约束防循环依赖）；公网与自定义源下载统一经 `internal/netguard`（`NewSafeDownloadClientWithOptions` + `NewIdleTimeoutReader`，下载 `<= 2 GiB`、ZIP 解压 `<= 4 GiB`、单行 `<= 32 MiB`）；Unicode 与繁简规整统一走 `internal/cjk`。
2. **百万级表无索引禁查列红线（§2.8）**：
   - `bgm_subjects`（45 万）无标题/`is_series` 索引，只允许主键点查或单趟流式扫描；`bgm_subject_relations`（30 万）旧库建 `idx_bgm_subject_relations_rel` 前**严禁对 `related_subject_id` 写关联 `EXISTS/IN` 子查询**，必须经 `preloadChildTankobonIDs` 单趟预加载内存哈希表。
   - `bgm_terms`（100 万）无 `subject_id` 前导索引，按 `subject_id` 删词项**严禁循环单条 `DELETE WHERE subject_id = ?`**，必须走 `_repair_ids` 临时表或分块 `IN` 单趟扫描；伴生库 `bgm_fts`（`subject_id UNINDEXED`）、`bgm_extra_terms` 与 `bgm_author_works` 同样禁止按 `subject_id` 过滤。
3. **启动 `< 5ms` 零阻塞与句柄闭环（§5.16）**：
   - `NewArchiveIndex` 启动主线程严禁同步跑大表迁移或 FTS 构筑，须两阶段后台异步升级（独立 `upgradeWg` + `WaitForBackgroundTasks`）；主库 `a.db` 与伴生 `a.ftsDB` 全部并发读查询必须持有 `ftsReadMu.RLock()`（严格单调锁序 `WaitGroup.Wait()` → `ftsReadMu` → `mu`），禁止在未 `Scan` 的 `QueryRowContext` 内嵌套查 `getPrimaryTitleOwners`，热切换与 `Close()` 必先无锁排空 `upgradeWg`/`updateWg`/`ftsWg` 再经 `ftsReadMu.Lock()` 写栅栏关闭旧句柄。
4. **`ScrapeEngine v2` 防误绑与「唤醒即新写」**：
   - 保护 `match_origin IN ('manual','agent')`、存量绑定与 `*Lock`；守住 `MASM v2` / 异作者 / 跨媒介 / `best` 递补与 `1010` 版本关系隔离；凡递增 `currentTermsSchemaVersion` / `currentImportFormatVersion` 或唤醒旧迁移分支，必须通读全函数并核算百万级 SQL 执行计划。
5. **零隐式拆包与零重型 `func init()`**：
   - 子卷探针与离线刮削严禁打开归档内部字节，全包严禁引入重型 `func init()`。

## 本地验证

```bash
go test -race -count=1 ./internal/bangumi
go test -race -count=1 ./internal/httpserver -run 'TestInvariant'
```
