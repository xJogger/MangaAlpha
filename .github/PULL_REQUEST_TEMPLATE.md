## 变更摘要

<!-- 简明说明本 PR 解决的问题或新增的能力（建议一个 PR 只聚焦一个独立需求或修复） -->

## 主要改动

- 

## 测试与验证

<!-- 说明你本地或在你自己 Fork 的 GitHub Actions 中运行的测试场景与结果。若本机缺少 Go / Node / Playwright / Android 工具链，请先在你自己 Fork 的 Actions 页签启用工作流（推送分支自动跑 CI/Android，需要大库性能对比可手动触发 Performance Benchmark，均无需 Secrets），并在此附上绿灯运行链接，详见 CONTRIBUTING.md。 -->

- [ ] 已运行 `gofmt -l cmd internal` 无未格式化文件
- [ ] 已运行 `go test -count=1 -race ./...` 与 `go vet ./...` 全部通过（或已在个人 Fork 的 GitHub Actions `CI` 跑绿并附链接）
- [ ] 若改动前端 UI，已运行 `node scripts/ui-bundle.cjs --check && node --check android/app/src/main/assets/reader-return.js`，并确认使用 `app.css` 双主题 CSS 变量、复用既有组件且暗/亮双主题与手机竖屏无溢出
- [ ] 若改动 `web/reader/`，已运行 `bash scripts/build-reader.sh` 通过 TypeScript 与 Vite 构建
- [ ] 若涉及 SQL、书架、作品/单卷详情、归档流式读取或阅读器热路径，已确认第 1 层 `TestPerf` 门禁通过（大改动建议附 `perfseed` 或 `Performance Benchmark` 工作流对比摘要）
- [ ] 若涉及目录/搜索/进度/接口/UI，已确认遵守多用户 `UserScope`、书库白名单与 NSFW 隔离规则
- [ ] 已确认不包含任何真实 Token、密码、内网 IP、本机路径或私有测试数据
