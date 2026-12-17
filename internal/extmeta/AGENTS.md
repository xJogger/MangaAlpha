# internal/extmeta/AGENTS.md

> 修改本目录多源元数据同步、侧车索引、外科修补、图库匹配或封面下载前，必须先查阅 [docs/INVARIANTS.md](../../docs/INVARIANTS.md) 及分片 [02-sqlite-tx-and-multi-db-schemas.md](../../docs/invariants/02-sqlite-tx-and-multi-db-schemas.md)（§2.8）、[05-scrape-cjk-extmeta-and-netguard.md](../../docs/invariants/05-scrape-cjk-extmeta-and-netguard.md)（§5.5、§5.7、§5.9、§5.12、§5.14、§5.15）。

## 关键文件

- `manager.go` / `manager_sync.go` / `manager_scrape.go` / `manager_chain_match.go`：多源管理、同步、刮削与顺延链匹配。
- `index.go` / `sidecar_patch.go` / `komga_index.go` / `komga_sqlite.go`：侧车 SQLite 构建与 400 万行原位外科修补。
- `gallery_titles.go` / `match_rank.go` / `manager_ingest_scrape.go`：图库标题拆分、排序冲突守卫与入库微刮削。
- `ssrf.go` / `cover.go` / `repo.go` / `decompress.go`：SSRF 哨兵兼容、远程封面拉取与受限解压。

## 硬边界（5 条）

1. **`immutable=1` 句柄锁闭环与 `unloadSource` 释放**：
   - 侧车 `index.db` 运行期以 `immutable=1` 只读打开；任何原位写修补或 `.staging` 原子替换前**必须先调用 `m.unloadSource(id)` 释放全部只读句柄**，并配合 `m.patching[id]` 通道（`rlockSidecar`/`rlockWaitPatching`）让并发读平滑等待。
   - **严禁在磁盘扫描、修补或网络 I/O 期间长持全局 `m.mu.Lock()`**（Phase 2 首尾写锁 `< 0.5ms`，读封面按单源短持 `RLock`）。
2. **400 万行 `ext_fts` 与上游只读库索引禁令（§2.8）**：
   - `ext_fts`（`entry_id UNINDEXED`）与 `ext_entry_keys` 无 `entry_id` 索引，严禁 `WHERE entry_id = ?`；**生产路径严禁执行全表 `INSERT INTO ext_fts(ext_fts, rank) VALUES('integrity-check', 0)`**，定位更新必须走整数 `rowid` 单调偏移预测+二分与提交前 `O(1)` 抽样点查。
   - `upstream.sqlite` 除 `gid` 主键游标分页（`WHERE gid > ? ORDER BY gid ASC LIMIT ?`）与已探测标签主键外，禁假设任何标题/时间列有索引。
3. **`cjk` 联动版本与图库防误绑/NSFW 红线**：
   - 修改 `internal/cjk` 规范化规则必须同步递增 `sidecarCJKIndexVersion` 驱动存量侧车修补或重建；`gallery_v1` 副标碎片与主核心键隔离、Tier 2 先滤 `active` 再做同层级冲突守卫，仅 `category` 严格等于 `"Non-H"`（忽略大小写）判非 NSFW。
4. **公网下载统一走 `netguard` 安全底座**：
   - 清单/压缩包/封面下载必须使用 `netguard.NewSafeDownloadClient` + `netguard.NewIdleTimeoutReader`，保留 `ssrf.go` 同指针哨兵别名；扩展源遇 `403/429` 按契约回退 `downloadUrl`。
5. **零隐式拆包与保护锁**：
   - 离线刮削与入库微刮削严禁打开漫画归档字节，严禁覆写 `manual`/`agent` 绑定与 `*Lock` 字段锁。

## 本地验证

```bash
go test -race -count=1 ./internal/extmeta
go test -race -count=1 ./internal/httpserver -run 'TestInvariant'
```
