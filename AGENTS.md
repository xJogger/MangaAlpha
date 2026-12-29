# AGENTS.md

本文档面向参与代码修改的 **开发者 / AI 编程助手**，以及通过 HTTP 接口治理运行中书库的 **运维 / 整理 Agent**。
- **修改代码前**：先阅读 `CONTRIBUTING.md`、`SECURITY.md`、`docs/ARCHITECTURE.md`、`docs/INVARIANTS.md` 与所在子目录的就近 `AGENTS.md`。
- **HTTP 运维 Agent**：直接阅读 `docs/AGENT_API.md` 并请求 `GET /api/agent/v1/manifest`。

## 五道防线契约闭环（必读）

1. **改前必查不变量**：修改任意子系统前，**必须**先查阅总纲 [docs/INVARIANTS.md](docs/INVARIANTS.md)、对应 `docs/invariants/` B 树活页故障域分册（`01-shelf-http-and-auth.md`、`02-sqlite-tx-and-multi-db-schemas.md`、`03-union-archive-and-watch.md`、`04-kobo-feedback-and-ops.md`、`05-scrape-cjk-extmeta-and-netguard.md`、`06-webui-eink-and-android-shell.md`、`07-bubble-ai-and-filters.md`），以及当前目录的就近 `AGENTS.md`（`internal/database/AGENTS.md`、`internal/httpserver/AGENTS.md`、`internal/httpserver/static/ui/AGENTS.md`、`internal/bangumi/AGENTS.md`、`internal/extmeta/AGENTS.md`、`web/reader/AGENTS.md`、`android/AGENTS.md`、`android/app/src/main/jni/AGENTS.md`、`scripts/AGENTS.md`）。
2. **新增隐藏假设与高危注释双向挂牌**：若改动引入新的隐藏假设（缓存键格式、触发器列集合、只读路径懒写回、连接池并发预算、联合库属性传播、全局锁序、跨层事件或桥接钩子），**必须在同一提交**原地演进对应 `docs/invariants/*.md` B 树活页分册（总纲 `<= 24 KB`、单册 `<= 40 KB` 超限按 `05a`/`05b` 裂变、单节 `<= 8.5 KB`、标题严禁版本号与临时波次/评审代号），并在生产源码对应高危避坑注释块挂载 `// INVARIANT(§X.Y)`（多节逗号分隔，受 `TestInvariantSourceCommentAnchorsGate` 双向强校验），同时补齐可执行门禁单测（Go 门禁见 `internal/httpserver/invariants_gate_test.go`，前端门禁见 `scripts/invariants-gate.test.cjs`）。
3. **跨层回归验证**：涉及阅读器、详情页、电纸书、手势或 Kobo 的改动，除单元测试外须在本地或 `Extended Verification` 工作流验证 `web/reader/*.e2e.py` 全套 5 项 Playwright 端到端用例；涉及 `android/`、`mobile/` 或 `android/app/src/main/jni/` 的改动，除 JVM/Robolectric 单测外须在真实 Android 运行时/模拟器通过 `bash scripts/verify-android-emu-smoke.sh` 验证装包与渲染。
4. **非叙事源码注释纪律**：源码注释只写函数契约、锁前提、不变量边界与 `// INVARIANT(§X.Y)`（历史兼容桩使用 `// BESTBEFORE(vX.Y.Z): <清理条件>`），**严禁**写“之前这里…/现在改成了…/v4.x 修复了…”等叙事历史。
5. **`DECISIONS.md` 动静分离**：仅上栏 `UD-*` 用户主权天条（`<= 4 KB`）内联注入 AI 上下文；下栏 `AT-*` 工程阈值常量作为纯后台机器对账表（单条 `<= 1,200 B`、整文件 `<= 24 KB`）由 `scripts/verify-decisions.py` 强锁零漂移，不占日常编码上下文。
6. **单文件行数上限与语义拆分止血**：新建生产源文件（Go / JS / TS / TSX / Kotlin / Java / C++ / CSS）硬上限 **`<= 1,500` 行**，新建测试文件硬上限 **`<= 2,000` 行**；新增或拆分功能一律按**单一业务语义 / 页面 / 组件职责**建独立模块与独立测试（严禁按序号拼盘大杂烩，严禁往已超标老胖生产或测试文件末尾继续追贴）；存量超标文件由 `scripts/verify-file-size-ratchet.py` + `scripts/file_size_ratchet.json` 单向棘轮只减不增，降回阈值内经 `--tighten` 自动物理删键。

## 核心架构铁律

1. **零隐式拆包与空挂载点保护**：
   - 扫库只读取 115 / 本地（含 SMB）/ WebDAV 的目录层级、文件名、大小与修改时间，**严禁读取归档内部字节**；初始元数据与封面仅取自离线数据库与已缓存记录。
   - **严禁**在扫库、离线刮削、书架浏览、详情加载、Kobo `library/sync` 或 `HEAD /download` 中隐式打开漫画归档或触发整包转码；归档内部字节仅允许在「用户真正阅读/下载」或「管理员显式任务/主动开启的可选定时项」中按需读取。
   - 对已有书籍的本地/SMB 与 WebDAV 书库，根目录返回 `0` 项时必须拒绝提交扫描以防断连清空历史数据。
2. **按需流式读取（含加密与 EPUB/PDF）**：
   - 115 与 WebDAV 仅按 HTTP `Range` 分块流式读取（WebDAV 对 `PROPFIND` 与 `Range` 统一限速）；本地/SMB 直接通过 `*os.File` 随机读取并跳过 Range 磁盘缓存；ZIP（ZipCrypto/WinZip AES）、非固实 RAR4/RAR5、PDF 与无 DRM `.epub`/`.kepub.epub` 均保持纯 Go 按页流式读取，严禁静默整包下载。
3. **多用户 RBAC 与 `UserScope` Fail-Closed 隔离**：
   - 首次主管理员设密前仅开放 `/health`、`/setup`、公开静态资源与 Claim 端点，完成后永久关闭初始化入口；普通用户仅由管理员在 `/admin` 创建（禁止自助注册与自行改名）。
   - 后台管理、元数据写接口、书库/存储源/任务/日志、明文加密密码本及 `/api/agent/v1/*` 必须经 `requireAdmin` 返回 `403`；浏览器 Session / Basic Auth 写请求实施同源 CSRF 校验，SPA/阅读器写请求校验 `X-FK115-User-Id`。
   - 一切用户相关 SQL / HTTP / SSE / 缓存逻辑必须严格受 `database.UserScope`（`user_id`、`AllowsLibrary`、`AllowNSFW` / `ShowNSFW`）约束；空书库白名单必须 fail-closed 返回空结果，严禁回退为不过滤。
4. **隐藏书库、联合库与 NSFW 隔离**：
   - **隐藏书库（`enabled = 0`）**：保留记录与缓存，但对前台、Komga、OPDS、阅读器直链（返回 `404`）与任务彻底隔离，隐藏/删除瞬间取消进行中任务。
   - **联合库（`provider_type = 'union'`）**：成员物理库对前台隐藏，不得向无权用户暴露成员库信息；任意物理源为 NSFW 且未锁定 `nsfw_lock` 时保守继承 `is_nsfw = 1`。
   - **NSFW 分级**：Bangumi 仅按官方 `nsfw == true` 标记，`gallery_v1` 仅当 `category` 严格等于 `"Non-H"`（忽略大小写）判为非 NSFW，未匹配条目辅以显式路径词；自动刮削与增量同步必须保护 `match_origin IN ('manual','agent')`、存量绑定与 `*Lock` 字段锁；普通用户仅 `allow_nsfw = 1 && show_nsfw = 1` 可见。
5. **100% 纯 Go（`CGO_ENABLED=0`）与跨平台兼容**：同时兼容 Linux、macOS、Windows（`-H=windowsgui` 托盘）与 Android `gomobile` 原生封装，禁止引入 CGO 依赖。
6. **幂等迁移与大库性能（10 万系列 / 50 万+单册）**：
   - 所有 Schema 变更必须在 `internal/database/migrations.go` 幂等且事务安全，保留主管理员、`115` 既有 ID 公式与 `collections.rowid` 等兼容约束；主库保持 WAL + `_txlock=immediate` 并统一经 `WithTx`/`beginTx` 管理写事务。
   - 避免热路径 N+1、全表扫描、`zip_indexes.index_json` 溢出页扫描与未分批的大 `IN (...)`。

## 安全与前端红线

- **零隐私泄露**：严禁将真实 Token、密码、Cookie、API Key、`downurl`、内网 IP、本机路径或私有域名写入日志、代码、测试或文档。
- **响应缓存边界**：受保护页图仅在 `?u=<userId>` 匹配的非 `/raw` 请求启用浏览器私有缓存；裸页图、`/raw`、占位回退图与 `u` 不匹配请求必须 `Cache-Control: private, no-store`；未登录态与公开接口不得暴露版本号或代号（详见 `SECURITY.md`）。
- **前端样式与轮询**：全部颜色走 `static/ui/app.css` 双主题 CSS 变量，复用既有组件，不引入外部 UI 库/CDN，保证桌面与 `360px ~ 390px` 竖屏双主题无横向溢出；空闲状态严禁无条件轮询。

## Deliberately Out of Scope（明确不做边界）

以下特性经维护者明确否决，**严禁**私自实现、镀金或反复提议：
- **延迟记进度与 `Peek` 无痕试读**：严禁实现「翻满 N 页才记阅读进度」或 `Peek` 无痕试读按钮，保持现有即读即记机制。
- **首页「继续阅读」按近期时间窗隐式隐藏老书**：「继续阅读」是完整阅读时间线，严禁按活跃时间窗自动隐藏陈年旧书。
- **内置重型文字型轻小说阅读器**：严禁投入文字型 EPUB 排版、字体/换肤引擎开发，保持漫画与图集阅读器核心定位。

## AI 编码 8 条硬禁令

1. **反胶布补丁**：终态架构纯度优先于最小 diff；发现结构缺陷须重构抽清，严禁叠加局部特判、补偿布尔开关或 `sleep`（不做无人审核自动重构 PR）。
2. **严守不做边界**：未获维护者明确批准，严禁实现 `Deliberately Out of Scope` 条目或擅自镀金。
3. **先查源码再下断言**：断言标准库或第三方库底层行为前必须查阅其真实源码，严禁凭记忆臆断。
4. **临时兼容层可退役**：所有临时兼容桩必须写明 `// BESTBEFORE: <具体版本或退役触发条件>`，严禁做成按日历自动炸断编译的定时炸弹。
5. **封死隐式逃生舱与多布尔状态**：严禁静默强转、吞异常或业务层裸 `panic`；互斥状态强制用窄枚举替代多布尔变量组合。
6. **弹性排版禁硬钉像素遮丑**：UI 排版（尤其双语按钮、图标与窄屏组件）严禁硬钉死像素宽高遮丑，坚持弹性流式布局。
7. **高频进度源头节流**：扫库、下载、搜索、解压等高频进度回调必须在数据源头节流至 `<= 10 Hz`，且必保首帧与完成帧。
8. **局部覆写归位删键与 MRU 封顶**：单系列或局部覆写设置改回与全局默认一致时立即物理删除该覆写键，并按 MRU 容量封顶裁剪防状态膨胀。

## 开发与验证命令

```bash
bash scripts/build-reader.sh
node scripts/ui-bundle.cjs --check && node --check android/app/src/main/assets/reader-return.js
node --test scripts/*.test.cjs
PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s scripts/perf -p 'test_*.py' -v
gofmt -w cmd internal
bash scripts/go-test-race.sh  # 按包分段执行 race 测试，替代易静默超时的裸长跑
go vet ./...
GOOS=windows GOARCH=amd64 go vet ./...
CGO_ENABLED=0 go build -o /tmp/mangaalpha ./cmd/server
CGO_ENABLED=0 go build -o /tmp/perfseed ./cmd/perfseed
```

> `internal/httpserver/static/reader_dist/` 产物已由 `.gitignore` 忽略（保留 `placeholder.txt` 支持纯 Go 测试）；改动 `web/reader/` 或正式打包前须先运行 `bash scripts/build-reader.sh`。缺少本地工具链时可在个人 Fork 启用零 Secret 的 `CI`、`Android` 与 `Performance Benchmark` 工作流。远端 `v*` 标签防篡改由本地 `pre-push Lock 0` 分态守卫（仅 `404`/`draft=true` 未公开预发态支持 `MA_ALLOW_UNPUBLISHED_TAG_RETRACT=1` + 原因审计自愈撤回，已公开正式版与异常一律 Fail-Closed），GitHub 服务端规则集 `protect-release-tags` 推荐配置为 `Active` + `Bypass list: Repository admin`。

## 目录索引

- `docs/INVARIANTS.md` + `docs/invariants/01~07`：架构不变量总纲、三大研发铁律与 B 树活页故障域分册（`01-shelf-http-and-auth.md`、`02-sqlite-tx-and-multi-db-schemas.md`、`03-union-archive-and-watch.md`、`04-kobo-feedback-and-ops.md`、`05-scrape-cjk-extmeta-and-netguard.md`、`06-webui-eink-and-android-shell.md`、`07-bubble-ai-and-filters.md`，单册 `<= 40 KB`、单节 `<= 8.5 KB`，改动前必读）。
- `cmd/server` / `cmd/perfseed`：服务端入口（含 Windows 托盘）与 50 万卷合成基准生成器。
- `internal/app`：全服务组装、`Start()`/`Shutdown()`/`Close()` 资源生命周期编排。
- `internal/buildinfo`：版本号、大版本代号（`v4.x` / 历史 `v3.x`）与稳定版判定。
- `internal/database`（含就近 `AGENTS.md`）：SQLite schema/迁移、`WithTx`、RBAC、`UserScope`、联合库、FTS5、书架缓存与进度墓碑。
- `internal/archive` / `internal/cache`：统一归档流式打开器（ZIP/RAR/PDF/EPUB）、加密解密、Range/页缓存与异步访问时间落盘。
- `internal/oneonefive` / `internal/localfs` / `internal/webdav` / `internal/scanner` / `internal/pipeline`：四类存储源遍历、限速、扫库与流水线。
- `internal/bangumi`（含就近 `AGENTS.md`）/ `internal/extmeta`（含就近 `AGENTS.md`）/ `internal/cjk` / `internal/netguard`：Bangumi 离线/实时检索与追踪、多源元数据市场/Sidecar、OpenCC/Unicode 繁简折叠与 SSRF 安全下载底座。
- `internal/thumbnail` / `internal/kobo` / `internal/maintenance` / `internal/diagnostics` / `internal/updater`：封面服务与单飞池、Kobo 同步与纯 Go KePub 转换、维护任务、脱敏诊断与自升级。
- `internal/httpserver`（含就近 `AGENTS.md` 及 `static/ui/AGENTS.md`）：鉴权与 CSRF、模块化书架 SPA（`static/ui/src/`）、电纸书静态指引页与算力卸载/探测（`eink*.go`）、管理/Agent/Komga/OPDS/Kobo 接口。
- `web/reader`（含就近 `AGENTS.md`）：基于 `Suwayomi-WebUI` 的简体中文 `/reader/*` 宿主适配与 5 套 Playwright E2E 脚本。
- `mobile` + `android`（含就近 `AGENTS.md` 及 `android/app/src/main/jni/AGENTS.md`）：官方 Android 客户端（远端/本机 `gomobile` 双模式、SAF、WebView 代理、Mihon Compose 原生阅读器与零 STL C++17 气泡/滤镜内核）。
