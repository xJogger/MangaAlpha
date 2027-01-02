# scripts/AGENTS.md

> 修改本目录验证运行器、预推钩子、隐私扫描、门禁回执或工作流门禁测试前，必须先查阅 [docs/INVARIANTS.md](../docs/INVARIANTS.md) 及分片 [04-kobo-feedback-and-ops.md](../docs/invariants/04-kobo-feedback-and-ops.md)（`§6.13`）。

## 关键文件

- `git-hooks/pre-push` / `privacy-history-scan.py`：双层 Git 预推钩子与全历史零豁免隐私/密钥扫描。
- `compute-required-gates.py` / `lib/gate_attestation.py`：变更爆炸半径、Schema v2 HMAC 回执签验与 GCP 11 子阶段门票路由（`go-fuzz:{archive,extmeta,natsort,kobo,cd2watch,cjk}` + `cpp-fuzz`/`soak`/`resource-matrix`/`docker`/`apk`）。
- `verify-fast-ci.sh` / `go-test-race.sh` / `verify-web-e2e-dual.sh` / `verify-android-kvm-matrix.sh` / `verify-real-bubble-suite.sh` / `heavy-verify/run-all.sh`：权威验证运行器。
- `scripts/heavy-verify/go_fuzz_runner.sh` / `scripts/heavy-verify/cpp_fuzz_runner.sh` / `scripts/heavy-verify/resource_matrix_runner.py`：解耦 Go/C++17 fuzz 与 4 档 `CPU×RAM×VMA` 资源矩阵运行器（云端调度 `c4a-highmem-8` 64 GiB ARM64）。
- `scripts/ci/sanitize-ubuntu-apt.sh`：Ubuntu CI 第三方 APT 源清洗与 `apt_retry` 底座（保留 `v*` 标签全跑、零 `schedule`/`cron`）。
- `tests/contracts/feedback/`：跨仓官方反馈零隐私 Golden JSON 契约真相源（`schema_manifest.json` + 4 份 `.golden.json`，由 `internal/feedback/contract_golden_test.go` 与 Worker 仓双端同测）。
- `tests/contracts/eink_offload/`：跨仓电纸书实时算力卸载与 `koreader.*` 设置零隐私 Golden JSON 契约真相源（`schema_manifest.json` + 3 份 `.golden.json` SHA-256 锁，由 `internal/httpserver/eink_offload_contract_test.go` 校验并纳入 `go_race`/`docker` 门禁路由）。
- `manage-invariant-seals.py` / `invariants-gate*.test.cjs`：分片 `pass` 印章管理与前端/跨层门禁测试。

## 硬边界（5 条）

1. **真实库升级金丝雀沙箱磁盘与资产守恒红线**：
   - 多 GB 真实库升级沙箱必须落根盘 `/tmp`，前置校验可用磁盘空间 `>= 12 GiB` 并绑定 `trap EXIT` 自动清场；严禁将多 GB 真实库沙箱放入容量受限的 tmpfs（如可能 `<= 4 GiB` 的 `/dev/shm`）。
   - 升级金丝雀须执行升级前后 9 维存量资产零缩水严格等值对账与裸 `/api/v1/{series,books}/{id}/thumbnail`（禁 `placeholder=1`）HTTP 真图 `200 image/*` 抽检。
2. **远端/云端 ARM64 重型验证有界自毁与零残留**：
   - 远端或云端 ARM64 重型验证任务必须配置有界自毁超时定时器，并在收尾阶段双重核验云机、临时镜像与工作目录零残留清理。
3. **Schema v2 HMAC 门禁回执与双层 `pre-push` 铁律（`§6.13`）**：
   - 门禁回执仅允许由权威验证脚本签发，严禁恢复人工签票 CLI 后门；`verify_receipts` 严禁放行任何未闭环的 `PARTIAL` 门禁（待视觉签字的 `real_bubble_5a` 或尚缺必跑阶段的 `gcp_arm64_heavy`），仅允许 `gcp_arm64_heavy` `--fail-fast` `PARTIAL`（强验 `cleanup_verified == true`）以已通过独立子阶段参与未改子树继承并严守防掩盖校验（禁越过较新失败阶段继承更早祖先 `PASS`）。
   - `pre-push` Layer 1 全历史隐私扫描零豁免；Layer 2 发版前置锁强验标签与远端 `main` 精确 `HEAD` 一致，且主干云端 CI 全部处于 Attempt-1 绿灯。
4. **脚本健壮性、防 TOCTOU 漂移与零定时工作流**：
   - `set -e` 下严禁以 `( ... ) || rc=$?` 静默吞掉子壳前序命令失败（多命令须显式 `&&` 串联）。
   - 验证运行器必须在启动时采样 `START_HEAD_SHA`，签票前复核当前 `HEAD == START_HEAD_SHA` 防止 TOCTOU 漂移。
   - 严禁向 `.github/workflows/*.yml` 添加任何 `schedule`/`cron` 触发器。
5. **离线基准/造数辅助工具与活跃发布门禁分层**：
   - 纯离线基准与造数辅助目录（`scripts/perf`、`cmd/perfseed`、`internal/perfbench`）允许使用 `docs/invariants/seals/*.json` 分片 `pass` 印章；所有活跃发布、验证与钩子脚本一律受 `§6.13` 与本指南强约束。

## 本地验证

```bash
node --test scripts/invariants-gate*.test.cjs
python3 scripts/privacy-history-scan.py --working-tree
PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s scripts -p 'test_*.py' -v
```
