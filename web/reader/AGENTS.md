# web/reader/AGENTS.md

> 修改 `/reader/*` 宿主适配层或 Playwright E2E 用例前，必须先查阅 [docs/INVARIANTS.md](../../docs/INVARIANTS.md) 第 3、6 节。

## 关键文件

- `apply-host.py`：面向 `Suwayomi-WebUI`（MPL-2.0）的确定性 Komga REST 宿主补丁脚本。
- `host/KomgaHostBridge.ts` / `host/ImageSingleflight.ts`：REST 桥接与同页图像 `singleflight` 池。
- `host/StreamingLoadStatus.tsx` / `host/LowBandwidthSetting.tsx`：`useReaderPageURL`、省流开关与串流进度轮询。
- `*.e2e.py`：全套 5 项 Playwright Chromium 端到端回归测试。

## 硬边界（7 条）

1. **禁止直接手改编译产物**：
   - `internal/httpserver/static/reader_dist/` 为 `.gitignore` 忽略产物；全部修改必须落在 `web/reader/host/` 或 `web/reader/apply-host.py`，改完运行 `bash scripts/build-reader.sh` 校验 `tsc --noEmit` 与 Vite 构建。
2. **页图请求必须统一经 `useReaderPageURL` 构造**：
   - 分页、条漫与移动端自动裁白边（`< 900px`）均须经 `useReaderPageURL` 解析最终 URL，确保携带 `?u=<userId>` 隔离缓存并在省流生效时显式附带 `low_bw=1`（关闭省流立即清除临时会话并切回原图）。
3. **同页在途下载保持 `singleflight` 复用**：
   - `RequestManager` 必须通过 `host/ImageSingleflight.ts` 复用同页并发/预取拉流，严禁裁白边或预取触发 2× 重复下载；预取取消不得中断当前展示页下载。
4. **`/load-status` 轮询有界且后台自动暂停**：
   - 并发轮询上限严格为 `1`（优先当前视口主页面），`document.hidden === true` 时立即暂停，恢复前台后继续。
5. **用户作用域与无痕模式写保护**：
   - 所有进度与客户端设置写请求必须附带 `X-FK115-User-Id` 与同源请求头，本地存储键按用户隔离；无痕阅读（`incognito`）严禁上报进度。
6. **变更须覆盖 5 套 Playwright E2E 回归**：
   - 涉及阅读器、详情、电纸书、手势或 Kobo 时须验证 `progress.e2e.py`、`series_detail.e2e.py`、`eink.e2e.py`、`swipe.e2e.py`、`kobo.e2e.py`。
7. **气泡点选放大不得二次拉图、未烘焙原图解耦与交互不得污染上游**：
   - `ReaderBubbleMagnifier` 只能复用已展示 `<img data-reader-page-image="true">` 的解码像素或 `SpinnerImage.tsx` 经 `window.__mangaalphaUnfilteredPageSources`（`WeakMap`）注册的同页内存未烘焙 `blob:` 原图（`Rev44-P1-2`，并标注 `data-reader-has-invert`），严禁 `fetch(`、`XMLHttpRequest`、`requestManager.requestImage`、`useReaderPageURL` 或 `URL.createObjectURL` 重新拉取页图（仅允许 `BubbleModelAssetLoader.ts` 通过静态常量 `'./models/bubble_micro_unet_v2.mabm'` 单例加载 `221,508 B` 二代预训练模型，且全模块禁用 CSS `drop-shadow`，贴纸 `<canvas>` 保持 `style.filter = ''` 仅对前景像素应用滤镜）；检测与原位异形贴纸预合成 Worker 必须使用 `new Worker(new URL('./BubbleDetectorWorker.ts', import.meta.url), { type: 'module' })`，禁用 `?worker&inline`。
   - 任何新增 `web/reader/host/` 气泡模块（当前 12 个：`BubbleDetectorTypes.ts`、`BubbleDetectorCore.ts`、`BubbleMicroUnetCore.ts`、`BubbleModelAssetLoader.ts`、`NaturalBubbleStickerEngine.ts`、`BubbleDetectorWorker.ts`、`BubbleDetectionService.ts`、`BubbleGeometry.ts`、`BubbleInteraction.ts`、`ReaderBubbleMagnifier.tsx`、`ReaderBubbleSettings.tsx`、`ReaderBubbleQuickControl.tsx`）必须在同一提交加入 `apply-host.py` 的步骤 1 复制清单。
   - 严格保持 `1A` 极简确定性关闭（移除 `trySwitchToBubbleAt`，点遮罩与单击贴纸一律必关，双击切 `1.95x ↔ 2.5x`；打开贴纸默认不启动后台全页扫描，仅首次方向键/上下泡切泡按需懒扫；Stage-3 拒判静默取消绝不回退矩形框）与 `2A` 四阶段防误触/黑线断颈/连体扩框/外缘抗锯齿闭孔；点击只经 `consumeBubbleClick` 接管，长按/右键仅调用 `suppressBubbleClickFor` 与 `suppressBubbleSwipeFor`（内部转发 `suppressReaderSwipeFor`），弹窗内 `Escape` / `ArrowLeft` / `ArrowRight` / 关闭按钮必须 `stopPropagation`。涉及手势、滤镜或弹窗尺寸的改动须回归 `swipe.e2e.py` 与 `progress.e2e.py`，并跑通 `scripts/bubble-detector.test.cjs`、`scripts/invariants-gate.test.cjs`。

## 本地验证

```bash
bash scripts/build-reader.sh
CGO_ENABLED=0 go build -o /tmp/mangaalpha ./cmd/server
for s in progress.e2e.py series_detail.e2e.py eink.e2e.py swipe.e2e.py kobo.e2e.py; do
  python3 "web/reader/$s" /tmp/mangaalpha
done
```
