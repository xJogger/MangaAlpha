# web/reader/AGENTS.md

> 修改 `/reader/*` 宿主适配层或 Playwright E2E 用例前，必须先查阅 [docs/INVARIANTS.md](../../docs/INVARIANTS.md) 及分片 [01-shelf-http-and-auth.md](../../docs/invariants/01-shelf-http-and-auth.md)、[06-webui-eink-and-android-shell.md](../../docs/invariants/06-webui-eink-and-android-shell.md)、[07-bubble-ai-and-filters.md](../../docs/invariants/07-bubble-ai-and-filters.md)。

## 关键文件

- `apply-host.py`：面向 `Suwayomi-WebUI`（MPL-2.0）的确定性 Komga REST 宿主补丁脚本（严守 `<= 450` 行纯钩子器，支持 `--verify-anchors-only` 预检）。
- `host/KomgaHostBridge.ts`（薄门面）/ `host/ReaderProgressAndStorageSync.ts`（含 `RawLocalStorage`）/ `host/ReaderPageUrlPolicy.ts` / `host/KomgaGraphqlShim.ts` / `host/ImageSingleflight.ts` / `host/ReaderDiagRegistry.ts`：REST 桥接三分模块、同页图像 `singleflight` 池与只读 `__MA_READER_DIAG__` 单例聚合。
- `host/patches/*` / `host/StreamingLoadStatus.tsx` / `host/LowBandwidthSetting.tsx`：多行 TS/TSX 宿主覆写与钩子补丁（含 `ReaderPageHostHook.ts` `enabled: Boolean(target && (display || shouldLoad))` 门控）、`useReaderPageURL`、省流开关与串流进度轮询。
- `*.e2e.py`：全套 5 项 Playwright Chromium 端到端回归测试。

## 硬边界（7 条）

1. **禁止直接手改编译产物与 `apply-host.py` 纯钩子上限**：
   - `internal/httpserver/static/reader_dist/` 为 `.gitignore` 忽略产物；全部修改必须落在 `web/reader/host/`（多行宿主逻辑放 `host/patches/`）或 `web/reader/apply-host.py`（严守 `<= 450` 行并维护 `HOST_MODULES`/`OVERRIDE_FILES`/`PATCH_HOOK_MODULES` 与 `--verify-anchors-only` 预检），改完运行 `bash scripts/build-reader.sh` 校验 `tsc --noEmit` 与 Vite 构建。
2. **页图请求必须统一经 `useReaderPageURL` 构造**：
   - 分页、条漫与移动端自动裁白边（`< 900px`）均须经 `useReaderPageURL` 解析最终 URL，确保携带 `?u=<userId>` 隔离缓存并在省流生效时显式附带 `low_bw=1`（关闭省流立即清除临时会话并切回原图）。
3. **同页在途下载保持 `singleflight` 复用**：
   - `RequestManager` 必须通过 `host/ImageSingleflight.ts` 复用同页并发/预取拉流，严禁裁白边或预取触发 2× 重复下载；预取取消不得中断当前展示页下载。
4. **`/load-status` 轮询有界且后台自动暂停**：
   - 并发轮询上限严格为 `1`（优先当前视口主页面），`document.hidden === true` 时立即暂停，恢复前台后继续。
5. **用户作用域、无痕模式与 `RawLocalStorage` 写保护**：
   - 所有进度与客户端设置写请求必须附带 `X-FK115-User-Id` 与同源请求头，本地存储键须经 `ReaderProgressAndStorageSync.ts` 的 `RawLocalStorage` 按用户隔离读写（绕过 `AppStorage.local` 删键陷阱）；无痕阅读（`incognito`）严禁上报进度。
6. **变更须覆盖 5 套 Playwright E2E 回归**：
   - 涉及阅读器、详情、手势、气泡或 Kobo 时须验证 `progress.e2e.py`、`series_detail.e2e.py`、`swipe.e2e.py`、`kobo.e2e.py`、`bubble.e2e.py`（双浏览器 `10/10`）。
7. **气泡点选放大单一真相源 `bubble_core.wasm`、硬件淘汰红线与零二次拉流**：
   - 全部气泡像素算法（Stage-1/2/3/4、MicroUNet v2/v3 双头推理、Fast Guided Filter、Guardrail-A/B 与 3-pass 阴影）均由单一 C++17 源码编译的同源 `bubble_core.wasm` 承担，**严禁恢复重复 TypeScript 算法（已退役 `BubbleDetectorCore.ts` 与 `BubbleMicroUnetCore.ts`）**；`NaturalBubbleStickerEngine.ts` 仅保留薄几何协调与前景滤镜编排。
   - `ReaderBubbleMagnifier` 只能复用已展示 `<img data-reader-page-image="true">` 的解码像素或 `SpinnerImage.tsx` 经 `window.__mangaalphaUnfilteredPageSources`（`WeakMap`）注册的同页内存未烘焙 `blob:` 原图（`Rev44-P1-2`，并标注 `data-reader-has-invert`），严禁 `fetch(`、`XMLHttpRequest`、`requestManager.requestImage`、`useReaderPageURL` 或 `URL.createObjectURL` 重新拉取页图（仅允许 `BubbleModelAssetLoader.ts` 通过静态常量 `'./models/bubble_micro_unet_v2.mabm'`（动态 `arch=2/3/4` 头校验）与 `'./models/bubble_core.wasm'` 单例加载，以及 `BubbleCoreWasm.ts` 对 `/models/bubble_core.wasm` 执行流式实例化；全模块禁用 CSS `drop-shadow`，贴纸 `<canvas>` 保持 `style.filter = ''` 仅对前景像素应用滤镜）；检测与原位异形贴纸预合成 Worker 必须使用 `new Worker(new URL('./BubbleDetectorWorker.ts', import.meta.url), { type: 'module' })`，禁用 `?worker&inline`。
   - **硬件/WASM SIMD 淘汰门禁与三档模式**：`isBubbleZoomHardwareSupported()` 要求 128-bit WASM SIMD + `Worker` + (`OffscreenCanvas || createImageBitmap`) + `deviceMemory >= 2`（暴露时）；不满足时仅禁用 AI `bubble` 档并展示中文提示，**保留 `ReaderBubbleQuickControl` 与 `ReaderBubbleSettings` 入口供开启零 AI `'loupe'`（普通局部放大镜）**，同时保持 `enabled === (magnifierMode === 'bubble')` 确保 `off`/`loupe` 与不满足硬件时 **0 Worker 拉起与 0 `.wasm`/`.mabm` 下载**。
   - 任何新增 `web/reader/host/` 气泡/放大镜模块（当前 13 个：`BubbleDetectorTypes.ts`、`BubbleCoreWasm.ts`、`BubbleModelAssetLoader.ts`、`NaturalBubbleStickerEngine.ts`、`BubbleDetectorWorker.ts`、`BubbleDetectionService.ts`、`BubbleGeometry.ts`、`FreeLoupeGeometry.ts`、`BubbleInteraction.ts`、`ReaderBubbleMagnifier.tsx`、`ReaderFreeLoupe.tsx`、`ReaderBubbleSettings.tsx`、`ReaderBubbleQuickControl.tsx`）必须在同一提交加入 `apply-host.py` 的步骤 1 复制清单，且同步拷贝 `bubble_micro_unet_v2.mabm` 与 `bubble_core.wasm`。
   - 严格保持 `1A` 极简确定性关闭、`v4.5.0-rc` `R6` 最多 2 跳锚定扩窗与硬熔断（`wallMargin 3/4/5`、单墙 `1.42x` / 双墙 `1.52x` + `40%` 回拉、`2.2x` 第 2 跳长条门控与 `2.35x` 面积 / `0.62×0.42` 半格硬熔断回退）、`R8-c` `0.34` 严格框内门控（零外扩容差）与 `Rev441-P1-3`（步进重置 `popup.point` 与防拉伸闪影锚定）；点击只经 `consumeBubbleClick` 接管，长按/右键仅调用 `suppressBubbleClickFor` 与 `suppressBubbleSwipeFor`（内部转发 `suppressReaderSwipeFor`），弹窗内 `Escape` / `ArrowLeft` / `ArrowRight` / 关闭按钮必须 `stopPropagation`。涉及手势、滤镜或弹窗尺寸的改动须回归 `bubble.e2e.py`、`swipe.e2e.py` 与 `progress.e2e.py`，并跑通 `scripts/bubble-detector*.test.cjs`、`scripts/invariants-gate*.test.cjs`。

## 本地验证

```bash
bash scripts/build-reader.sh
CGO_ENABLED=0 go build -o /tmp/mangaalpha ./cmd/server
for s in progress.e2e.py series_detail.e2e.py swipe.e2e.py kobo.e2e.py bubble.e2e.py; do
  python3 "web/reader/$s" /tmp/mangaalpha
done
```
