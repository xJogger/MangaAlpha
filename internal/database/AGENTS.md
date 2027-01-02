# internal/database/AGENTS.md

> 修改本目录 SQL/迁移/事务/索引/联合库/缓存前必查 [docs/INVARIANTS.md](../../docs/INVARIANTS.md) 及分片 [01-shelf-http-and-auth.md](../../docs/invariants/01-shelf-http-and-auth.md)、[02-sqlite-tx-and-multi-db-schemas.md](../../docs/invariants/02-sqlite-tx-and-multi-db-schemas.md)、[03-union-archive-and-watch.md](../../docs/invariants/03-union-archive-and-watch.md)。

## 关键文件

- `tx.go` / `busy_retry.go`：固定连接事务封装与写锁退避/可选写。
- `shelf_cache.go` / `catalog.go`：`shelf_revision` 触发器、`groupedShelfCache` 与大库查询。
- `union*.go`：联合库刷新、统计/封面继承、进度合并与 `zip_indexes` 同步、物理库回写。
- `retained_*.go`：三删暂存记录、共享封面守卫与原子捕获/恢复。
- `migrations*.go` / `schema.go` / `startup_upgrade.go` / `virtual_chapters.go`：幂等迁移、融合启动升级与虚拟分话。
- `short_id.go` / `sort_keys.go`：13 位 TSID 双兼容与两级排序键。

## 硬边界（6 条）

1. **写事务走 `WithTx` / `beginTx`**：禁直调 `s.db.BeginTx`；`Commit` 失败须同 `*sql.Conn` `ROLLBACK`（失败丢弃连接）。
2. **`shelf_revision` 触发器最小列**：排除 `short_id`/`seen_scan_id`/`virtual_chapters_*`/纯详情列；变更按 `sqlite_master` 自愈、`strftime` 包 `COALESCE`、用户隔离走 `VisibilityCacheKey`。
3. **`zip_indexes` 覆盖索引**：除读 `index_json` 外一律带 `INDEXED BY idx_zip_indexes_summary`。
4. **联合库短事务 + 分块刷新**：先短事务提交配置再 `tx == nil` 增量刷新（纯改名跳过）；同步稀疏绑定/封面，`syncUnionZipIndexesTx` 按联合书算 `BookVersion`，进度合并守较新 `updated_at` 与 `book_read_progress_tombstones`。
5. **目录查询 fail-closed 守 `UserScope`**：空库白名单返空集，`AllowNSFW`/`ShowNSFW`/隐藏库（`enabled = 0`）不可绕过；热路径尊重 `OptionalCacheWrites(ctx)`。
6. **幂等迁移、TSID 与融合升级**：迁移入 `migrations*.go`，保留主管理员、`115` ID 与 `collections.rowid`；`short_id` 查询带 `short_id <> ''` + `INDEXED BY idx_<table>_short_id`，未知 ID 原样透传；重迁移经 `DeferUpgradeToGate` + `RunStartupUpgrade`（启动 `< 50ms`）并收尾 `SeedTSIDFloor`；保持 WAL + `_txlock=immediate`。

## 本地验证

```bash
go test -v ./internal/database -run 'TestPerf|TestShelfRevision|TestWithTx|TestUnion'
go test -race ./internal/database
```
