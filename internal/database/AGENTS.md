# internal/database/AGENTS.md

> 修改本目录任何 SQL、迁移、事务、索引、联合库或缓存代码前，必须先查阅 [docs/INVARIANTS.md](../../docs/INVARIANTS.md) 及分片 [01-shelf-http-and-auth.md](../../docs/invariants/01-shelf-http-and-auth.md)、[02-sqlite-tx-and-multi-db-schemas.md](../../docs/invariants/02-sqlite-tx-and-multi-db-schemas.md)、[03-union-archive-and-watch.md](../../docs/invariants/03-union-archive-and-watch.md)。

## 关键文件

- `tx.go` / `busy_retry.go`：固定连接事务封装与写锁退避/可选写入上下文。
- `shelf_cache.go` / `catalog.go`：`shelf_revision` 触发器、`groupedShelfCache` 与大库列表查询。
- `union.go`：分层联合库（OverlayFS）物化、稀疏绑定/封面/索引/进度同步。
- `migrations.go` / `schema.go`：幂等升级迁移与覆盖索引定义。

## 硬边界（6 条）

1. **所有写事务必须走 `WithTx` / `beginTx`**：
   - 严禁直接调用 `s.db.BeginTx`。`Commit` 失败时须在同一 `*sql.Conn` 上显式 `ROLLBACK`（失败则丢弃连接），避免脏连接回池引发嵌套事务锁死。
2. **`shelf_revision` 触发器列必须最小化且自动自愈**：
   - 仅将影响书架卡片/筛选/排序/NSFW 的列保留在 `shelfSeriesMetadataColumns` / `shelfBookMetadataColumns`，严禁混入本地缓存路径或纯详情列。
   - 触发器变更须经 `sqlite_master` 全句比对自动重建；单用户 `show_nsfw` 与隐藏书库隔离走 `VisibilityCacheKey`，严禁刷新全局修订号。
3. **`zip_indexes` 查询必须走 `idx_zip_indexes_summary` 覆盖索引**：
   - 除读取 `index_json` 正文外，所有统计、列表与联合同步 SQL 必须带 `INDEXED BY idx_zip_indexes_summary`，避开大体积溢出页扫描。
4. **联合库大改须短事务提交配置 + 分块增量刷新**：
   - `UpdateUnionLibrary` 等写操作须先短事务提交配置，再以 `tx == nil` 分块增量刷新（纯改名直接跳过）。
   - 刷新必须同步稀疏绑定与封面候选、`syncUnionZipIndexesTx` 须按联合书自身字段生成 `BookVersion`，进度合并遵守较新 `updated_at` 与 `book_read_progress_tombstones`。
5. **所有用户目录查询必须 fail-closed 遵守 `UserScope`**：
   - 空书库白名单返回空集，`AllowNSFW` / `ShowNSFW` 与隐藏书库（`enabled = 0`）隔离不可绕过；热路径写入尊重 `OptionalCacheWrites(ctx)` 遇写锁降级。
6. **幂等迁移与大库防慢查**：
   - Schema 变更只入 `migrations.go`，保留主管理员、`115` 既有 ID 公式与 `collections.rowid`；大 `IN (...)` 须分块，保持 WAL + `_txlock=immediate`。

## 本地验证

```bash
go test -v ./internal/database -run 'TestPerf|TestShelfRevision|TestWithTx|TestUnion'
go test -race ./internal/database
```
