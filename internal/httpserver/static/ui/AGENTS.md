# internal/httpserver/static/ui/AGENTS.md

> 修改模块化书架 SPA（`src/*.js`、`app.css`、`app.html`）前，必须先查阅 [docs/INVARIANTS.md](../../../../docs/INVARIANTS.md) 及分片 [06-webui-eink-and-android-shell.md](../../../../docs/invariants/06-webui-eink-and-android-shell.md)、[01-shelf-http-and-auth.md](../../../../docs/invariants/01-shelf-http-and-auth.md)。

## 关键文件

- `src/*.js`：21 分片自包含 IIFE 模块（含 `01b-i18n-dict-virtual-chapters-en.js`、`03-android-download-bridge.js`、`26-virtual-chapters.js`、`30c-library-cover-reextract.js`、`40b-admin-extmeta-bilingual.js`、`45b-admin-cover-and-cache.js`；经 `window.__MA_INTERNAL__` 装配，`90-cover-loader-and-init.js` 初始化前清除并 `Object.freeze(MA.*)`），由 `scripts/ui-bundle.cjs` 校验语法与类型棘轮。
- `app.css` / `css/*.css` / `app.html`：双主题 CSS 变量主样式表与模块化分片（由 `static_ui_assets.go` 拼接输出 `/ui/app.css`）、窄屏底部 5-Tab 偏移（`--mobile-tabbar-offset` / `html.kb-typing`）与 SPA 宿主骨架。

## 硬边界（5 条）

1. **模块化与老旧 WebView（Chrome 80+）兼容**：
   - `src/*.js` 单文件架构上限 `<= 3500` 行（日常守卫 `<= 3000` 行），严禁恢复单体 `static/ui/app.js`；禁未降级 `Object.hasOwn`/`Object.groupBy`/`AbortSignal.any` 与 ES2021 逻辑赋值（`??=`/`||=`/`&&=`）。
2. **双主题变量与零横向溢出**：
   - 全部颜色走 `app.css` 双主题 CSS 变量（`.cover-warming-frame,` 后零硬编码颜色），禁未受 `@supports` 保护的 `:where(`/`:has(`/`color-mix(` 与合并 `:hover`/`:focus-visible`；保证桌面与 `360px ~ 390px` 竖屏双主题无横向溢出。
3. **封面 URL 唯一入口与跨账号隔离**：
   - 封面请求统一经 `coverThumbURL`（`?u=<uid>&v=<ver>&defer=1`），禁手拼裸 `/thumbnail` 或追加 `_r=`；书架 DOM 复用必验 `data-user-id === shelfUserId`，保留 `window.__mangaalphaOnReaderReturn`。
4. **受控轮询与错误边界**：
   - 后台轮询统一走 `schedulePoll`/`stopPolling` 并绑定 `routeSeq` 与 `pollInFlight`，空闲严禁无条件轮询；后台子页写后重绘经 `runAdminSubRender` 守卫，`renderAdmin` 须有 `try/catch` 兜底。
5. **UI 编码红线与防脆弱水泥测试**：
   - 坚持弹性流式布局，严禁硬钉死像素宽高遮丑（尤其双语按钮与图标）；高频进度在数据源头节流至 `<= 10 Hz` 且必保首尾帧；互斥状态用窄枚举替代多布尔；局部覆写改回全局默认即物理删键并按 MRU 封顶。
   - 断言浏览器/库行为前先查源码；临时兼容桩注明 `// BESTBEFORE: <触发条件>`（不做定时炸弹）；严禁新增 `extractSlice` 或基于 `readFileSync` 字面正则的业务水泥测试。

## Deliberately Out of Scope（明确不做边界）

- 首页「继续阅读」按近期活跃时间窗自动隐藏陈年老书（保持完整时间线，禁止隐式过滤）。
- 翻满 N 页才记阅读进度 / `Peek` 无痕试读按钮（维持即读即记机制）。
- 内置重型文字型轻小说阅读器（排版/字体/换肤引擎）。

## 本地验证

```bash
node scripts/ui-bundle.cjs --check
node --test scripts/invariants-gate*.test.cjs scripts/ui-series-detail-view.test.cjs scripts/ui-cover-loader-and-policy.test.cjs
```
