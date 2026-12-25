# 贡献指南（Contributing）

欢迎向 **MangaAlpha** 提交 Issue 与 Pull Request！为降低沟通与审查成本，开始编码前建议快速浏览本指南与 [AGENTS.md](./AGENTS.md)。

## 提交 PR 的基本原则

1. **一个需求 / 修复对应一个独立 PR**：请勿将多个不相关的新功能揉进同一个巨型 PR，便于逐项审查、自动化测试与按需回滚。
2. **较大功能先开 Issue 对齐**：涉及数据库表结构变更、新外部依赖、鉴权模型或 UI 大改的需求，建议先提 Issue 简单沟通方案再开工。
3. **保持纯 Go（`CGO_ENABLED=0`）**：禁止引入需要 CGO 的依赖，确保 Linux / macOS / Windows 静态编译与 Android `gomobile` 打包不受影响。
4. **遵守多用户与权限隔离红线**：
   - 任何读写个人数据、目录列表、搜索、详情、封面或 SSE 的代码，必须尊重 `database.UserScope`（`user_id`、书库白名单、`allow_nsfw` / `show_nsfw`）；
   - 后台管理与元数据修改接口必须经过 `requireAdmin` 校验；
   - SQLite 迁移必须幂等、事务安全，不破坏既有单管理员旧库原地升级。
5. **关注大库性能**：部分用户的真实书库达到 10 万系列 / 50 万+单册，请避免在列表或搜索热路径引入 N+1 查询或无必要全表回填。
6. **保持前端视觉风格统一**：
   - 必须使用 `internal/httpserver/static/ui/app.css` 中已定义的双主题 CSS 变量（`--bg`、`--bg-card`、`--bg-input`、`--border`、`--text`、`--text-secondary`、`--accent`、`--radius` 等），严禁硬编码写死色值，确保日间（`[data-theme="light"]`）与夜间模式均对比度正常；
   - 优先复用现有组件样式（`.card`、`.btn` / `.btn-primary` / `.btn-sm` / `.btn-danger`、`.badge`、`.field`、`.check-row`、`.table-wrap` + `.data-table`、`openModal()`、`toast()`），不引入外部 CSS 框架、图标库或外部 CDN；
   - 表格外层包裹 `.table-wrap`，确保手机竖屏（`360px ~ 390px`）下无横向溢出或按钮挤压。
7. **不要提交私有数据与编译产物**：
   - 严禁提交真实 115 / Bangumi Token、密码、内网 IP、本机路径或真实私人书库数据；
   - 不要提交 `internal/httpserver/static/reader_dist/` 下的构建产物（如需改动内置阅读器，仅提交 `web/reader/` 源码变更，CI 会自动重编校验）。

## 本地开发与自检命令

提交 PR 前请在本地跑通以下检查（与 GitHub Actions CI 对齐）：

```bash
# 仅在修改了 web/reader/ 时需要重新编译阅读器检查
bash scripts/build-reader.sh

# 前端 JS 语法、脚本单测与性能脚手架单测
node scripts/ui-bundle.cjs --check && node --check android/app/src/main/assets/reader-return.js
node --test scripts/*.test.cjs
PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s scripts/perf -p 'test_*.py' -v

# Go 格式化、竞态单测（含第 1 层查询计划与零拆包结构门禁 TestPerf）、静态检查与跨平台编译校验
gofmt -w cmd internal
test -z "$(gofmt -l cmd internal)"
go test -count=1 -race ./...
go vet ./...
GOOS=windows GOARCH=amd64 go vet ./...
CGO_ENABLED=0 go build -o /tmp/mangaalpha ./cmd/server
CGO_ENABLED=0 go build -o /tmp/perfseed ./cmd/perfseed
```

涉及 SQL 查询、书架列表、作品/单卷详情、归档流式读取或阅读器热路径的大改动，建议额外运行纯合成大库性能回归（无需任何真实数据库，见 [scripts/perf/README.md](./scripts/perf/README.md)）：

```bash
# 第 1 层定向复核（几秒内完成）
go test -v ./internal/database -run TestPerf
go test -v ./internal/httpserver -run TestPerf

# 第 2 层纯合成大库（smoke / medium / c1 50 万卷）HTTP 分位数基准
/tmp/perfseed --scale medium --seed 20261203 --out-dir /tmp/perf-medium --run-http-bench --http-rounds 3 --out-md /tmp/perf-medium.md
```

## 本地缺少工具链？直接用自己 Fork 的 GitHub Actions 跑全套检查

如果本机没有安装 Go、Node.js、Playwright/Chromium 或 Android JDK/SDK，**完全可以直接在你自己 Fork 的仓库里免费运行 GitHub Actions**（无需任何仓库 Secrets，也无需等待主仓对首次贡献者的 PR 审批）：

1. **在自己的 Fork 开启 Actions**：打开你 Fork 仓库的 **Actions** 页签，点击 **`I understand my workflows, go ahead and enable them`**。
2. **推送分支自动跑全套 CI**：将提交推到你 Fork 的特性分支，GitHub Actions 会自动触发：
   - **`CI`（`.github/workflows/test.yml`）**：完整执行前端 JS 检查、Node 单测、内置阅读器编译、`gofmt`、`go test -race ./...`（含第 1 层 `TestPerf` 查询计划与零拆包门禁）、`go vet`、`mangaalpha` 与 `perfseed` 纯 Go 编译及 `scripts/perf` 单测；
   - **`Android`（`.github/workflows/android.yml`）**：改动 `android/` 或 `mobile/` 时自动运行 Android 单元测试与构建检查。
3. **手动按需跑合成大库与弱网浏览器基准**：如果改动涉及 SQL、书架、详情、归档或阅读器性能，打开你 Fork 的 **Actions → `Performance Benchmark`（`.github/workflows/perf-bench.yml`）→ `Run workflow`**：
   - 选择你的 PR 分支、`scale`（推荐先选 `smoke` 或 `medium`，大改可选 `c1` 50 万卷）；
   - 如需前后对比，在 `baseline_ref` 填入基线分支/标签（如 `main` 或 `v3.7.0`；请确保你的 Fork 已同步该分支或标签）；
   - 跑完后直接在运行页的 **Summary** 查看汇总表，或在底部下载 `perf-report-*` Artifact，将链接或结果摘要附到 PR 描述中即可。

> 提示：仅正式发版签名（`release.yml` / `android-package.yml`）与 Docker Hub 推送需要仓库 Secrets；日常开发验证涉及的 `CI`、`Android` 与 `Performance Benchmark` 工作流均为**零 Secret 依赖**，在任意个人 Fork 上都能直接完整运行。

## 审查与合并说明

- 所有外部 PR 均会经过 CI 自动化测试、代码安全与隔离审查及无头浏览器端到端回归验证；
- 维护者可能会在合并前对格式、边界测试或文案做小幅整理，或将多个已验收 PR 汇入开发分支统一发布下一个版本。
