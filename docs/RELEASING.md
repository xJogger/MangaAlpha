# 发版流程

1. 在开发分支准备 `docs/release-notes/vX.Y.Z.md`，突出不兼容改动与升级步骤。核对 README、程序版本、Docker 示例、许可文件和跨平台发布包；不要提交私有数据或配置。
2. **性能回归校验**：确认 `CI`（含第 1 层 `TestPerf` SQLite 查询计划、零隐式拆包与反 N+1 门禁）全绿。若本版本涉及 SQL、书架/筛选、作品/单卷详情、归档流式读取或阅读器热路径，发版前执行第 2/3 层纯合成大库（`c1` 50 万卷）基准，并与上一稳定版做 3 轮交错 LAN/WAN 对比（本地执行详见 [`scripts/perf/README.md`](../scripts/perf/README.md)，或在 GitHub Actions 手动运行 `Performance Benchmark` 工作流，选择 `scale=c1`、`e2e_rounds=3`、`baseline_ref=v上一版本`）。
3. 开发分支 CI 通过后合入 `main`，再确认目标提交的 CI 通过。若 `main` 未分叉，可用 `git merge --ff-only`，不要强推或重写历史。
4. 为已经推送并通过 CI 的提交创建并推送 `vX.Y.Z` 注解标签。标签触发 CI、GitHub Release 和 Docker。Release 工作流打包五个平台的二进制、签名 ARM64 APK、文档和 `SHA256SUMS`；Android 使用限分支和标签的环境自动签名，Release 等签名工件就绪后才创建；Docker 工作流仅单次编译 `linux/amd64` 与 `linux/arm64` 推送至 `xjogger/mangaalpha`，随后通过 `imagetools create` 按相同多架构索引摘要零重编译同步镜像到 `blacktal/fake-komga-115`（只推版本标签，不改 `latest`；注意跨账号 `imagetools create` 依赖 `xjogger/mangaalpha` 保持 Docker Hub `public` 可读权限）。若推送的是大/次版本正式标签 `vX.Y.0`，GitHub Actions 会并行触发非阻塞的 `Performance Benchmark`（自动按 `c1` 50 万卷与上一稳定版执行 3 轮 LAN/WAN 对比）；推送任意正式或补丁标签 `vX.Y.Z` 时会并行触发非阻塞的 `Extended Verification`（全部 5 套内置阅读器/网页 Playwright E2E 与 Android JVM/Robolectric/Roborazzi 单元测试）；两者均零 Secret 依赖且与 Release/Docker 完全解耦，不阻塞发版，亦支持随时通过 `workflow_dispatch` 手动触发。
5. 等工作流完成，下载 GitHub 产物并核对 SHA256、压缩包内容和版本，确认 APK 的包名和签名证书与已验收的预览一致，分别检查 `xjogger/mangaalpha:$VERSION` 与 `blacktal/fake-komga-115:$VERSION` 的清单均包含 `linux/amd64` 和 `linux/arm64` 且索引摘要一致。记录已验证的镜像索引摘要。
6. 如果该版本应为 Docker 的默认版本，在 `main` 手动运行 `Promote Docker latest`，填入稳定版本标签和已验证的索引摘要。工作流会核对 GitHub 发布及附件、新旧双仓的版本标签摘要与两种架构，再将同一镜像索引先后关联到 `xjogger/mangaalpha:latest` 与 `blacktal/fake-komga-115:latest`（不会重新构建镜像），并同步更新双仓的 Docker Hub 主页介绍（`docker/DOCKERHUB_README.md` 与 `docker/DOCKERHUB_LEGACY_README.md`）。最后确认双仓的 `latest` 与版本标签均指向同一摘要。

```bash
docker buildx imagetools inspect "xjogger/mangaalpha:$VERSION"
docker buildx imagetools inspect "blacktal/fake-komga-115:$VERSION"
gh workflow run docker-promote.yml --ref main -f version="$VERSION" -f digest="$VERIFIED_DIGEST"
```

其中 `VERSION` 为 `vX.Y.Z`，`VERIFIED_DIGEST` 为核对后的 `sha256:…` 索引摘要。

7. **同步官方文档站（`xJogger/MangaAlpha-docs` → `https://malpha.cc`）**：完成 GitHub Release 与 Docker `latest` 晋升后，按版本级别将官方文档站同步至 `vX.Y.Z`（严禁在 `MangaAlpha-docs` 写入任何本地路径、内网 IP 或版权漫画原图）：
   - **大 / 次版本（`vX.Y.0` 全量更新）**：新增 `docs/changelog/vX.Y.0.md`，更新顶部导航、侧边栏、页脚、首页与受影响的功能手册/参数字典，并更新源码漂移检查脚本（若新增 Go 常量配置键）；若本版本包含直观 UI 视觉变化，基于零版权自绘素材实拍/更新浅深双主题 2x WebP 截图并经维护者目检确认后再推送。
   - **补丁版本（`vX.Y.Z`，`Z > 0` 轻量更新）**：新增 `docs/changelog/vX.Y.Z.md` 并同步导航、侧边栏、页脚、首页与安装/升级示例版本号（如涉及新增默认参数或 CLI 选项，同步补齐参数字典）。
   - **本地门禁与线上验收**：提交前须在 `MangaAlpha-docs` 本地全绿通过 `python3 tools/docs-capture/check_drift.py --source-repo <MangaAlpha源码目录>`、`python3 tools/docs-capture/check_drift.py --self-test`、`python3 -m unittest discover -s tools/docs-capture -p 'test_*.py' -v`、`npm run check` 与 `npm run docs:build`；推送至 `main` 后确认 `Cloudflare Pages` 与 `Docs Drift & Capture Check` 双工作流全绿，且 `https://malpha.cc/changelog/vX.Y.Z` 返回 `HTTP 200`。

从 `v2.3.0` 起，GitHub Release 服务端归档与二进制名统一为 `mangaalpha_vX.Y.Z_<os>_<arch>` / `mangaalpha`（`mangaalpha.exe`）；`Promote Docker latest` 同时兼容新命名与历史 `fake-komga-115_vX.Y.Z_*` 归档以便回退。自 `v3.8.0` 起新增官方同名 Docker 镜像仓 `xjogger/mangaalpha`（推荐新部署使用），历史镜像仓 `blacktal/fake-komga-115` 继续同步推送完全一致的多架构镜像与版本标签；容器入口（`/usr/local/bin/fake-komga-115`）、`FK115_*` 环境变量与既有默认 `/data` 数据路径保持不变。

更新 PDF 渲染依赖时，核对 [PDF 许可与声明](licenses/pdf/)。Release 压缩包、Android APK 与容器镜像均需携带与嵌入版本对应的许可文件。

发布和部署是两件事。验证发布产物后再升级运行中的服务；重大版本升级前先备份原数据目录。Docker 用户可通过固定版本标签选择何时升级。
