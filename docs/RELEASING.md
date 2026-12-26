# 发版流程

1. **准备发布说明与性能/门禁回归**：在开发分支准备非空的 `docs/release-notes/vX.Y.Z.md`，突出不兼容改动与升级步骤；更新 `internal/buildinfo/buildinfo.go` 的 `var Version = "vX.Y.Z"`（须满足 Android `versionCode` 上界 `MAJOR<=999`、`MINOR<=99`、`PATCH<=99` 无前导零），核对 README、Docker 示例、许可文件和跨平台发布包，严禁提交私有数据或配置。确认 `CI`（含第 1 层 `TestPerf` 三引擎 SQLite 查询计划、零隐式拆包与反 N+1 门禁）全绿。若本版本相对上一公开已发布 GitHub Release 涉及 SQL、书架/筛选、作品/单卷详情、归档流式读取或阅读器热路径，发版前执行第 2/3 层纯合成大库（`c1` 50 万卷）基准并与上一稳定版做 3 轮交错 LAN/WAN 对比（详见 [`scripts/perf/README.md`](../scripts/perf/README.md) 或 GitHub Actions `Performance Benchmark` 手动触发）。
2. **第 ① 步（静态 `main` 单独推送 + 云端 `Attempt-1` 双绿 + 内容驱动本地门禁/GCP 子阶段与文档预检）**：开发分支 CI 通过后合入 `main` 并**单独推送 `main`**（严禁同批混推 `main` 与 `v*` 标签；若未分叉优先 `git merge --ff-only`，禁止强推或重写历史）。等待该精确 `main` 提交上的 `CI` 与 `Extended Verification` 双双在 **`run_attempt == 1`** 一次全绿（严禁靠盲目 rerun 掩盖偶发红灯），再以内容驱动方式跑齐门禁：
   - 对全部正式版本标签一视同仁，统一由 `scripts/compute-required-gates.py --auto-base` 相对**上一公开非草稿 GitHub Release** 自动计算必跑本地门禁与 GCP 11 子阶段（6 个独立包级 `go-fuzz:<pkg>`：`archive`/`extmeta`/`natsort`/`kobo`/`cd2watch`/`cjk`，加上 `cpp-fuzz`/`soak`/`resource-matrix`/`docker`/`apk`）；若受控路径零改动则自动免开云机，若命中必跑子阶段则运行 `run-release-heavy-verify.sh --auto`（仅跑必跑子阶段，自动跳过无关阶段，并支持 `--fail-fast` 对已通过子阶段记录 `PARTIAL` 回执、同提交续跑累加及 `fuzz_seconds >= 60` 校验）并由各权威运行器签发 `Schema v2` HMAC 防伪回执；
   - **未改动子树父辈回执继承**：`fast_ci` 与 `local_real_upgrade_canary` 永不跨提交继承（每次发版必在目标提交现跑）；其余 6 门及 GCP 子阶段在 `<anc>..<head>` 对受控路径与运行器脚本零改动、父辈 `Schema v2` 回执通过完整 HMAC/`tree_oid`/脏树/指标校验且目标提交无显式失败或篡改记录时可自动继承（其中 `gcp_arm64_heavy` 在 `--fail-fast` 产出的 `PARTIAL` 回执须强验 `cleanup_verified == true`，允许已通过独立子阶段跨提交继承并严守防掩盖校验——目标提交存在未解决失败或较新祖先对应子阶段失败均阻断继承）；
   - 同步完成官方文档站配置漂移预检（`check_drift.py`）。
3. **第 ② 步（打标前真库沙盒时光机与现网先行实测）**：在切出任何公网 `vX.Y.Z` 标签之前，先使用纯 Go 工具 `cmd/canaryprep` 对真实存量数据库只读脱敏克隆至根盘 `/tmp` 沙箱（绑定自动清场），将三库版本号与索引回拨至上一稳定版现场并注入 5 类历史活化石哨兵（纳秒时间、Windows 盘符冒号路径、1970 异常纪元、联合库索引复活与用户资产）；实测服务端冷启 `/health == 200 OK` 与二次热重启耗时 **`<= 3.0s`**、附属库核心迁移（Bangumi 词典/反向索引与外部图库外科修补 `sandbox_aux_core_migration_ms`）独立硬上限 **`<= 20.0s`**、三库 `UpgradeMaintenanceGate` 融合升级与全表 FTS5 后台重建总收敛 **`<= 300.0s`** 且零 `ERROR`/零 `SQLITE_BUSY`、`PRAGMA quick_check == ok`，并强制通过升级前后 9 维非哨兵存量资产零缩水守恒对账（`conservation_audit_passed`）、5 哨兵独立校验与裸 `/api/v1/{series,books}/{id}/thumbnail`（禁用 `placeholder=1`）HTTP 真图 `200 image/*` 抽检（`thumbnail_http_probes_passed`）；再在线一致性热备并先行在维护者真实生产实例验证健康，确认无误后再允许打标（若异常直接原地回滚，公网零报废版本号）。
4. **第 ③ 步（精确静止 SHA 推标产 `--draft` 隐身草稿 Release 与精确号 Docker 镜像）**：为已通过上述全部门禁且与远端 `origin/main` 完全一致的精确提交创建并推送注解标签 `vX.Y.Z`（`scripts/git-hooks/pre-push` 自动执行 Layer 1 全历史零豁免隐私扫描，以及 Layer 2 四道不可豁免前置锁——`LOCK 2.1` 禁混推分支与标签、`LOCK 2.2` 标签 SHA 精确等于远端 `main`、`LOCK 2.3` 强检非预发标签 Android `versionCode` 上界正则 + `internal/buildinfo/buildinfo.go` `Version` 一致性 + 非空 `docs/release-notes/vX.Y.Z.md` + 本地文档站零漂移与非空 `docs/changelog/vX.Y.Z.md`、`LOCK 2.4` 云端 `CI` 与 `Extended Verification` `Attempt-1` 双绿——随后按上一公开已发布 Release 基线强验全部必跑 `Schema v2` 防伪门票与父辈继承链）。
   - `Release` 工作流先核验 `GITHUB_SHA` 已通过 `CI`，随后打包五个平台归档、双风味正式签名 APK、许可文件与 `SHA256SUMS`；若仓库已配置 GitHub Actions Secret **`MA_RELEASE_SIGNING_ED25519_KEY`**（`ma-ed25519-seed-v1:<keyId>:<64-hex-seed>` 或 64 位 hex 种子，与编译内置公钥 `ma-rel-2026-01` 对应），自动运行 `go run ./cmd/releasesign sign` 生成 `MA-REL-SIG-V1` 文本签名信封 `SHA256SUMS.sig` 并立即调用 `go run ./cmd/releasesign verify` 对照内置生产公钥自验（未配置 Secret 时发出告警跳过，允许维护者在本机通过 `cmd/releasesign sign --key-file <0600私钥文件>` 离线补签后上传至草稿 Release），最后以 **`--draft`** 创建对外隐身的草稿 GitHub Release（绝不提前触发公网 `/releases/latest` 自动更新或向 `dl.malpha.cc` 镜像站推送草稿产物）；
   - `Docker` 工作流先核验 `GITHUB_SHA` 已通过 `CI`，仅单次构建 `linux/amd64` 与 `linux/arm64` 并按相同多架构索引摘要零重编译同步至 `xjogger/mangaalpha` 与 `blacktal/fake-komga-115`，**仅推送精确版本号 `:vX.Y.Z` 与 `:X.Y.Z`**（严禁提前修改 `:latest`、`:X.Y` 或 `:X` 任何浮动标签；注意跨账号 `imagetools create` 依赖 `xjogger/mangaalpha` 保持 Docker Hub `public` 可读权限）；
   - 推送任意正式标签 `vX.Y.Z` 时并行触发非阻塞的 `Performance Benchmark`（`perf-bench.yml`，内容驱动：自动相对上一公开已发布 GitHub Release 判定 `cmd/`、`internal/`（排除 `internal/buildinfo/` 与 `*_test.go`）、`web/reader/`、`scripts/perf/` 及 `go.mod`/`go.sum` 是否存在性能相关改动，无改动自动快速跳过，有改动则执行 `c1` 50 万卷基准并与基线对比）与 `Extended Verification`（全部 6 套内置阅读器/网页 Playwright E2E 与 Android JVM/Robolectric/Roborazzi 单测）；两者均零 Secret 依赖且与 Release/Docker 完全解耦。
5. **第 ④ 步（核验草稿产物、Ed25519 签名并换装官方编译包确认同源）**：下载草稿 Release 资产，先运行 `go run ./cmd/releasesign verify --repo xJogger/MangaAlpha --tag "$VERSION" --sums SHA256SUMS --sig SHA256SUMS.sig` 核验离线 `Ed25519` 签名与 `(repo, tag)` 绑定，再核验 `sha256sum -c SHA256SUMS`、各平台压缩包内容与 `--version`、双风味 APK 包名与签名证书，核对 `xjogger/mangaalpha:$VERSION` 与 `blacktal/fake-komga-115:$VERSION` 的双架构清单与统一多架构索引摘要 `VERIFIED_DIGEST`；随后拿校验通过的官方 `linux_amd64` 归档包换装维护者生产实例做 10 秒健康确认，确保线上运行字节与公网分发包 100% 同源。
6. **第 ⑤ 步（最后四门齐开广播：转正 Release → 原子晋升 Docker 三浮动标签 → 同步预热 `dl.malpha.cc` → 推送官网）**：
   - 将已验核的草稿 Release 转为正式公开发布：`gh release edit "$VERSION" --draft=false --latest`；
   - 立即将已通过 `Ed25519` 验签的正式官方产物（5 平台服务端包、双风味 APK、`SHA256SUMS`、`SHA256SUMS.sig`，严格遵循 `DL-1` 单文件 `<= 160 MiB` 白名单、严禁镜像任何第三方社区离线数据库）原子同步至加速镜像 `dl.malpha.cc` 并确认 `https://dl.malpha.cc/releases/$VERSION/SHA256SUMS.sig` 返回 `HTTP 200`（保证客户端感知 `latest.json` 首毫秒即可通过内置 `Ed25519` 公钥验签回退下载）；
   - 在 `main` 手动运行 `Promote Docker latest`（`docker-promote.yml`，内置 `.isDraft == false` 保护锁），传入稳定版本标签与 `VERIFIED_DIGEST`，一次性将双仓 `xjogger/mangaalpha` 与 `blacktal/fake-komga-115` 的 **`:latest`、`:X.Y`、`:X` 三个浮动标签**原子绑定至同一索引摘要并逐个 `cmp -s` 校验一致，随后同步更新双仓 Docker Hub 主页介绍（`docker/DOCKERHUB_README.md` 与 `docker/DOCKERHUB_LEGACY_README.md`）。紧急回滚时同样传入上一稳定版本与摘要即可 20 秒一键同撤双仓全部三浮动标签：

```bash
docker buildx imagetools inspect "xjogger/mangaalpha:$VERSION"
docker buildx imagetools inspect "blacktal/fake-komga-115:$VERSION"
gh release edit "$VERSION" --draft=false --latest
gh workflow run docker-promote.yml --ref main -f version="$VERSION" -f digest="$VERIFIED_DIGEST"
```

其中 `VERSION` 为 `vX.Y.Z`，`VERIFIED_DIGEST` 为核对后的 `sha256:…` 索引摘要。

7. **同步官方文档站（`xJogger/MangaAlpha-docs` → `https://malpha.cc`）**：完成转正 Release 与 Docker 三浮动标签晋升后，按本版本实际改动内容推送已通过本地预检的官方文档站更新至 `vX.Y.Z`（含 `docs/public/releases/latest.json`；严禁在 `MangaAlpha-docs` 写入任何本地路径、内网 IP 或版权漫画原图）：
   - **内容驱动文档更新**：统一新增 `docs/changelog/vX.Y.Z.md`，同步顶部导航、侧边栏、页脚、首页与安装/升级示例版本号；若本版本涉及功能行为、默认参数、配置键或 CLI 选项变化，同步更新受影响的功能手册、参数字典与源码漂移检查脚本；若包含直观 UI 视觉变化，基于零版权自绘素材实拍/更新浅深双主题 2x WebP 截图并经维护者目检确认后再推送。
   - **本地门禁与线上验收**：提交前须在 `MangaAlpha-docs` 本地全绿通过 `python3 tools/docs-capture/check_drift.py --source-repo <MangaAlpha源码目录>`、`python3 tools/docs-capture/check_drift.py --self-test`、`python3 -m unittest discover -s tools/docs-capture -p 'test_*.py' -v`、`npm run check` 与 `npm run docs:build`；推送至 `main` 后确认 `Cloudflare Pages` 与 `Docs Drift & Capture Check` 双工作流全绿，且 `https://malpha.cc/changelog/vX.Y.Z` 与 `https://malpha.cc/releases/latest.json` 返回 `HTTP 200`。

从 `v2.3.0` 起，GitHub Release 服务端归档与二进制名统一为 `mangaalpha_vX.Y.Z_<os>_<arch>` / `mangaalpha`（`mangaalpha.exe`）；`Promote Docker latest` 同时兼容新命名与历史 `fake-komga-115_vX.Y.Z_*` 归档以便回退。自 `v3.8.0` 起新增官方同名 Docker 镜像仓 `xjogger/mangaalpha`（推荐新部署使用），历史镜像仓 `blacktal/fake-komga-115` 继续同步推送完全一致的多架构镜像与版本标签；容器入口（`/usr/local/bin/fake-komga-115`）、`FK115_*` 环境变量与既有默认 `/data` 数据路径保持不变。

更新 PDF 渲染依赖时，核对 [PDF 许可与声明](licenses/pdf/)。Release 压缩包、Android APK 与容器镜像均需携带与嵌入版本对应的许可文件。

发布和部署是两件事。重大版本升级前先执行在线一致性热备；Docker 用户可通过固定版本标签选择何时升级。
