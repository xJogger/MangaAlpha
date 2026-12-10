# Agent API 参考手册 (`/api/agent/v1`)

**MangaAlpha** 内置了专为 AI Agent（Claude Code、Codex、Cursor、Antigravity、MCP Server、自动化运维脚本等）设计的管理接口：`/api/agent/v1/*`。

相比面向前端与阅读客户端的完整 Komga 分页结构，`/api/agent/v1` 具有以下特点：

1. **自描述能力发现**：`GET /api/agent/v1/manifest` 一次性返回当前版本、支持的存储源、刮削模式与端点目录。
2. **标准鉴权头**：同时支持 `Authorization: Bearer <API_KEY>`、`X-API-Key: <API_KEY>` 与 `HTTP Basic Auth`。
3. **高信噪比紧凑 JSON**：`GET /api/agent/v1/series` 省略冗余空字段与前端布局包装，以最少 Token 返回目录名、相对路径、Bangumi 匹配状态、置信度、作者与 NSFW 标记。
4. **管理视角可见性**：即使前台设置 `show_nsfw = false` 隐藏了 NSFW 漫画，Agent 默认（`nsfw=all`）仍可检索、审查和修正 NSFW 条目；同时可通过 `include_hidden=true` 查看已隐藏书库。
5. **单次批量修正**：`POST /api/agent/v1/series/batch` 支持单次提交最多 200 条异构操作（绑定 Bangumi ID、绑定/清除扩展数据源、修改并锁定标题/NSFW/分类、自动重刮、解绑），大幅减少工具调用轮次。
6. **只读脱敏扩展源发现与多源顺延刮削**：开放扩展数据源与书库优先级链的只读查询、脱敏候选搜索、强制 `matchOrigin: "agent"` 的外部源绑定/清除，以及多源顺延刮削启动、进度查询与取消（不开放源增删或书库源链改写权限，响应严格剥离本机路径与敏感凭据 URL）。

---

## 1. 认证准备（支持一键授权流或手动创建 API Key）

### 方式一：AI Agent 一键授权流（推荐，无需手输密码、无需手动复制 Key）

1. 在「管理后台 → 元数据刮削」找到 **「使用 AI Agent 协助匹配未命中作品」** 卡片，点击 **「复制给 AI Agent」**，粘贴给 Claude Code / Codex / Cursor / Antigravity / OpenClaw 等任意 AI Agent。
2. Agent 可免鉴权读取公开只读的内置指引：`GET /api/agent/v1/guide`（或 `GET /api/agent/v1/playbooks/bangumi-match`，不含任何私密书库数据）。
3. Agent 调用 `POST /api/agent/v1/auth/requests` 发起授权申请，获得 10 分钟有效的直达确认链接（`/agent-auth/<requestId>`）与 6 位核对码（例如 `K7M-92Q`）发送给你。
4. 你在浏览器点开链接（未登录会先走管理员登录页再自动跳回），核对确认码一致后点击 **「批准授权」**，服务端自动签发专属 API Key：
   - 支持轮询的 Agent 凭 `X-Poll-Token` 调 `GET /api/agent/v1/auth/requests/<requestId>` **一次性自动取走密钥**（取走即销毁内存明文）；
   - 纯聊天型 Agent 也可直接从批准成功页复制密钥发回对话。
5. 签发的密钥照常记录在「账号与 API Key」中，可随时一键吊销。

### 方式二：手动创建 API Key

1. 登录网页管理后台 `/admin?tab=security`（「账号与 API Key」，支持 `?presetKey=<备注名>` 快捷预填）。
2. 创建一个专属 API Key（例如备注 `Library-Agent`）。
3. 在所有请求中携带以下任一请求头：

```http
Authorization: Bearer fk115_xxxxxxxxxxxxxxxxxxxxxxxx
```

或：

```http
X-API-Key: fk115_xxxxxxxxxxxxxxxxxxxxxxxx
```

---

## 2. 端点速查

### 2.1 能力清单与全局概览

- `GET /api/agent/v1/manifest`：返回 API 版本、鉴权方式、`feedback` 反馈契约、支持的 `providers`、`scrapeModes`、`metadataSourceKinds`、`batchActions`、`jobTypes` 与完整端点说明。
- `GET /api/agent/v1/overview`：返回有效/隐藏书库数、可见系列与单册数、NSFW 系列数、当前 `showNsfw` 开关状态、Bangumi 离线索引与匹配统计，以及 `extmeta` 扩展数据源就绪状态、自定义源链数、待重配书库数、进行中多源任务 ID 与在线补全状态摘要。

```bash
curl -fsS -H "Authorization: Bearer $FK115_API_KEY" \
  http://127.0.0.1:25600/api/agent/v1/overview
```

### 2.2 书库管理与扫描

- `GET /api/agent/v1/libraries?include_hidden=true`：列出全部书库（默认包含已隐藏书库，`hidden: true` 表示已隐藏）。
- `POST /api/agent/v1/libraries`：创建书库：
  - 115 网盘：`{"name": "日漫连载", "providerType": "115", "rootCid": "123456", "oneShot": false}`
  - 本地 / SMB 挂载目录：`{"name": "NAS 漫画", "providerType": "local", "rootPath": "/share/manga", "oneShot": false}`
  - WebDAV（CloudDrive2 / OpenList / NAS）：`{"name": "CloudDrive2 书库", "providerType": "webdav", "webdavAccountId": "<id>", "rootPath": "/comics"}`
- `PATCH /api/agent/v1/libraries/{libraryID}`：局部更新书库名称、隐藏状态或单本模式：
  ```json
  { "name": "日漫归档", "hidden": true }
  ```
  > 设为 `hidden: true`（等价于 `enabled: false`）会保留全部系列、元数据、阅读进度与封面缓存，并立即取消该书库排队/运行中的任务。
- `POST /api/agent/v1/libraries/{libraryID}/scan`：触发指定书库目录扫描（已隐藏书库会拒绝启动）。
- `POST /api/agent/v1/scans`：`{"libraryId": ""}` 触发全部未隐藏书库扫描。
- `DELETE /api/agent/v1/libraries/{libraryID}`：删除书库索引记录（不会删除网盘或磁盘原始文件）。

### 2.2.1 外部增量入库（局部路径刷新，无需全库重扫）

供外部下载器、网盘同步脚本（如 rclone / CloudDrive2 钩子 / 自动化整理工具）在文件写入或删除后通知 MangaAlpha 仅刷新受影响目录，自动防抖合并、尊重全量扫描互斥、执行空挂载点保护并按主键增量传播至所属联合库（`RefreshUnionSeriesKeys`），同时严守「零隐式拆包」：

- `POST /api/agent/v1/ingest/notify`：按路径自动按最长根前缀匹配已启用的物理书库（也可显式指定 `libraryId`），返回 `202 Accepted` 与入库回执 `{"ingestId", "status", "libraryId", "libraryName", "providerType", "action", "delaySec"}`；
- `POST /api/agent/v1/libraries/{libraryID}/ingest`：显式向指定物理书库投递局部刷新（请求体可省略 `libraryId`，若提供须与路径一致）；
- `GET /api/agent/v1/ingest/{ingestID}`：查询单次外部入库通知的执行状态（`queued` / `running` / `retrying` / `waiting_scan` / `success` / `partial` / `failed` / `canceled`）与增量统计（`seriesAdded`、`booksAdded`、`booksRemoved`、`scrapeTriggered`、`pathsSummary`、`error`）。

请求体示例（最大 `256 KiB`，严格拒绝未知字段，单次最多 `100` 条路径）：

```json
{
  "source": "rclone-hook",
  "action": "refresh",
  "paths": ["/share/manga/某作品/Vol01.cbz"],
  "expectFiles": ["Vol01.cbz"],
  "delaySec": 3,
  "recursive": false,
  "triggerScrape": true
}
```

- 字段说明：`action` 支持 `"refresh"`（默认）与 `"delete"`；支持 `paths`（或单条 `path`）与 115 目录 `cids`；`delaySec` 范围 `0..300`（默认 `3` 秒防抖合并）；`triggerScrape` 默认 `true`（新增系列完成后自动触发纯离线增量刮削）；
- 安全与边界错误码：队列满载返 `429 QUEUE_FULL`（含 `Retry-After`）；隐藏书库返 `409 LIBRARY_HIDDEN`；联合库不可直接入库（须通知物理子库）返 `400 UNION_NOT_DIRECTLY_INGESTIBLE`；路径越界/`..` 穿越返 `400 PATH_OUTSIDE_LIBRARY` / `INVALID_PATH`；超过 100 路径返 `400 TOO_MANY_PATHS`；
- 仅当库内产生过至少 1 条外部入库记录时，管理后台「任务监控（`/admin?tab=jobs`）」才自动展示「外部入库日志」面板（无记录时保持零干扰）。

### 2.3 系列检索与详情审查

- `GET /api/agent/v1/series`：紧凑分页检索，支持查询参数：
  - `page`（从 `0` 开始，默认 `0`）、`size`（默认 `50`，最大 `200`）
  - `search` / `q`：搜索显示标题、原始目录名、别名或作者
  - `library_id`：限定书库 ID（可重复传参或逗号分隔）
  - `scrape_status`：`none`（尚未刮削）| `matched`（已匹配，含手动绑定）| `unmatched`（未匹配）
  - `nsfw`：`all`（默认，含 NSFW）| `only`（仅 NSFW）| `exclude`（排除 NSFW）
  - `include_hidden`：`true` | `false`（默认 `false`，仅查未隐藏书库）
  - `publisher`、`genre`、`tag`、`author`、`status`、`sort`
- `GET /api/agent/v1/series/{seriesID}`：查看单部系列的完整 `metadata`（含全部 `*Lock` 字段锁、`isNsfw`、`nsfwLock`，以及顶层与 `metadata` 内的 `extSourceId`、`extEntryId`、`matchOrigin` 和稀疏多源绑定摘要 `metadataBindings`；上游外部封面 URL 与本地缓存路径仅在服务端内部使用，不对外序列化）、阅读进度与单册文件列表。
- `GET /api/agent/v1/series/{seriesID}/bangumi/candidates?q=关键词或SubjectID`：检索该系列的 Bangumi 候选条目及目录名清洗结果 `parsed`。
- `GET /api/agent/v1/series/{seriesID}/metadata/candidates?sourceId=<sourceId>&q=<关键词>`：在指定元数据来源（默认 `bangumi`，或已启用的就绪 `offline_sqlite` 源 ID）中检索候选条目；响应为严格白名单脱敏 DTO（剥离图库 Token、上游封面/原始 URL、Komga 本地路径及 `rawFields`，仅保留清洁公开链接与 `hasCover` 标记）；隐藏书库系列返回 `404`。
- `GET /api/agent/v1/series/{seriesID}/metadata/bindings`：查看当前系列的 `bgmSubjectId`、`extSourceId`、`extEntryId`、`matchOrigin` 及稀疏多源绑定明细 `bindings`（附带源名称与类型；默认包含隐藏书库并标记 `libraryHidden: true`，传 `?include_hidden=false` 时对隐藏书库返回 `404`）。
- `PUT /api/agent/v1/series/{seriesID}/metadata/binding`：为单个系列绑定指定扩展源条目，请求体 `{"sourceId": "<sourceId>", "entryId": "<entryId>"}`。服务端强制固定写入 `matchOrigin: "agent"`，沿用后台整组外源绑定替换语义（自动对齐卷级元数据）；隐藏书库系列拒绝绑定并返回 `404`。
- `DELETE /api/agent/v1/series/{seriesID}/metadata/binding`：清除该系列的外部源绑定与自动对齐的卷级外源绑定，**严格保护手动/Agent 单卷绑定与既有 Bangumi 绑定不被误清**；隐藏书库系列拒绝并返回 `404`。

### 2.4 批量修正系列元数据与 Bangumi 绑定

`POST /api/agent/v1/series/batch` 支持两种调用格式（单次最多 200 条）：

#### 方式 A：异构逐条操作（适合 Agent 批量巡检纠错）

```bash
curl -fsS -X POST \
  -H "Authorization: Bearer $FK115_API_KEY" \
  -H "Content-Type: application/json" \
  http://127.0.0.1:25600/api/agent/v1/series/batch \
  -d '{
    "operations": [
      {
        "seriesId": "s_abc123",
        "action": "bind_bangumi",
        "subjectId": 539
      },
      {
        "seriesId": "s_def456",
        "action": "patch_metadata",
        "patch": {
          "title": "水星领航员（完全版）",
          "titleLock": true,
          "isNsfw": false,
          "nsfwLock": true
        }
      },
      {
        "seriesId": "s_ghi789",
        "action": "bind_extmeta",
        "sourceId": "msrc_openmeta",
        "entryId": "101"
      },
      {
        "seriesId": "s_jkl012",
        "action": "auto_scrape"
      }
    ]
  }'
```

#### 方式 B：同构批量操作

```json
{
  "action": "bind_extmeta",
  "seriesIds": ["s_1", "s_2"],
  "sourceId": "msrc_openmeta",
  "entryId": "101"
}
```

支持的 `action`：
- `bind_bangumi`：绑定指定 Bangumi `subjectId`（优先拉取实时详情，离线库兜底，保留已锁定字段，并写入 `matchOrigin: "agent"`）。
- `bind_extmeta`：绑定指定扩展数据源（必填 `sourceId` 与 `entryId`，服务端强制写入 `matchOrigin: "agent"`，隐藏书库系列会被逐条拒绝）。
- `clear_extmeta`：清除系列外部源绑定及自动对齐的卷级外源绑定（保留手动/Agent 单卷绑定与 Bangumi 绑定）。
- `auto_scrape`：按最新清洗与繁简规则重新自动匹配单部作品。
- `patch_metadata`：局部修改标题、排序名、状态、方向、出版社、简介、分类、标签、封面来源（`auto`/`bangumi`/`book`）、`isNsfw` 及对应 `*Lock` 锁。
- `clear_bangumi`：解除 Bangumi 绑定并恢复目录名标题。

> **多源元数据引擎与 `match_origin` 保护边界**：
> - 系统多源刮削引擎（`internal/extmeta/`）在数据库持久化 `metadata_repos`（元数据市场）、`metadata_sources`（离线图库 / 标签词典 / 映射包）与 `library_metadata_sources`（顶层书库多源顺延链）三张配置表，并在 `series_metadata` 与 `series_source_bindings` 中记录 `ext_source_id`、`ext_entry_id` 与 `match_origin`（`auto` / `mapping` / `manual` / `agent`）。
> - 通过网页后台手动绑定写入 `match_origin = "manual"`，通过 Agent `bind_bangumi` / `bind_extmeta` / `PUT /series/{seriesID}/metadata/binding` 写入 `match_origin = "agent"`。后台 Bangumi 与多源批量刮削（含 `mode: "force"`）均自动跳过 `match_origin IN ('manual', 'agent')` 的系列且尊重字段 `*Lock`，确保人工与 Agent 校对成果不会被自动任务覆盖；同时这两类绑定也是导出脱敏社区映射包（`mangaalpha_mapping_v1`）的默认来源。更多规范见 [docs/METADATA_SOURCES.md](METADATA_SOURCES.md)。

### 2.5 扩展数据源只读发现与多源顺延刮削

Agent 仅开放只读源/源链发现与多源刮削生命周期接口，**不开放源增删、同步上传或改写书库源链顺序**（这些高危配置仍仅限网页管理后台操作）：

- `GET /api/agent/v1/metadata/sources?kind=...`：列出已配置的外部数据源（支持可选 `?kind=offline_sqlite|bangumi_archive|tag_dictionary|mapping_pack`）及 `builtinBangumi` 状态。返回严格白名单脱敏 DTO（仅包含 `id`、`name`、`kind`、`schemaType`、`schemaFormat`、`enabled`、`ready`、`entryCount`、`version`、`lastUpdatedAt`、`walWarning`、`hasError` 等安全摘要，**严禁暴露本机文件系统路径 `localPath`/`sidecarPath`/`dbPath`、上游凭据 URL 或原始错误文本**）。
- `GET /api/agent/v1/libraries/{libraryID}/metadata-sources`：查询指定书库当前生效的多源顺延优先级链 `sources`（未单独配置时 `isDefault: true` 并回退内置 `bangumi`）、`hasReadySource` 与 `chainState`。隐藏书库默认返回 `200` 并附带 `hidden: true`（与 `GET /api/agent/v1/libraries` 一致；传 `?include_hidden=false` 时返回 `404`）。
- `POST /api/agent/v1/metadata/scrape`：触发多源顺延批量刮削，返回 `202 Accepted` 及稳定运行记录（含 `id`）：
  ```json
  {
    "libraryId": "",
    "libraryIds": ["lib_1"],
    "mode": "retry_unmatched",
    "allowOnline": false
  }
  ```
  - 默认 `mode: "incremental"`、`allowOnline: false`（纯离线顺延，绝不隐式拆包）。
  - 仅允许作用于启用且非隐藏的顶层书库：省略 `libraryId`/`libraryIds` 触发全库刮削时会自动跳过隐藏库与联合子库；若显式传入隐藏库或联合子库 ID，请求会被拒绝（返回 `503 METADATA_UNAVAILABLE`；不存在的书库 ID 返回 `404`）。同时仅允许运行一个多源刮削任务，并发启动返回 `409 METADATA_BUSY`；无可用就绪离线源时返回 `400 NO_READY_METADATA_SOURCES`。
- `GET /api/agent/v1/metadata/scrape-runs?limit=20`：列出近期多源刮削运行记录 `runs` 与当前在线补全状态 `onlineEnrich`。
- `GET /api/agent/v1/metadata/scrape-runs/{runID}`：查询单次多源刮削运行详情（顶层字段与 `ScrapeRun` 一致，并附带 `onlineEnrich` 状态；不存在时返回 `404`）。

### 2.6 Bangumi 批量刮削、任务监控与全局开关

- `POST /api/agent/v1/bangumi/scrape`：
  ```json
  {
    "libraryId": "",
    "mode": "retry_unmatched"
  }
  ```
  `mode` 可选：
  - `incremental`：仅刮削新增未处理（`none`）系列
  - `retry_unmatched`：重新刮削 `unmatched` 与新增 `none` 系列（跳过已匹配系列）
  - `force`：全量重新自动匹配（仍保护手动绑定与已锁定字段）
- `POST /api/agent/v1/bangumi/archive/update`：后台检查并更新**当前配置的离线快照源**（默认为中文简介增强镜像 `zh_cn`，可在管理后台或经 `/api/agent/v1/bangumi/archive/source` 切换 `official` / `custom`；默认比对快照名称/摘要，未更新自动跳过下载；可选传 `{"force": true}` 强制重下；导入新版后自动本地增量同步已匹配作品的未锁定元数据）。若当前运行在移动蜂窝计量网络且未显式确认，返回 `409 Conflict`（`{"code":"CELLULAR_CONFIRM_REQUIRED",...}`）；确认需在蜂窝网络继续下载时可传请求体 `"allowCellular": true` 或查询参数 `?allow_cellular=1` 单次授权。
- `GET /api/agent/v1/bangumi/archive/schedule` / `PUT /api/agent/v1/bangumi/archive/schedule`：读取或设置 Bangumi 离线库定时更新（支持 `weekly` / `monthly`，按服务器本机时区执行）。
- `GET /api/agent/v1/diagnostics` / `PUT /api/agent/v1/diagnostics/config` / `GET /api/agent/v1/diagnostics/export` / `DELETE /api/agent/v1/diagnostics`：查看、切换详细模式、导出或清空全平台脱敏诊断日志。
- `GET /api/agent/v1/bangumi/archive/source` / `PUT /api/agent/v1/bangumi/archive/source`：查询或切换 Bangumi 离线索引库数据源（支持 `zh_cn` 中文简介增强镜像 [默认]、`official` 官方原版或 `custom` 自定义 `aux/latest.json` URL）。
- `GET /api/agent/v1/update` / `POST /api/agent/v1/update/check` / `PUT /api/agent/v1/update/config`：查询软件版本与更新检测状态、触发手动检查或调整 24 小时后台自动检查/版本忽略配置。
- `GET /api/agent/v1/jobs?limit=20`：汇总查看扫描任务（`scans`）、Bangumi 刮削任务（`bangumiRuns`）、多源顺延刮削任务（`metadataRuns`）、离线库更新状态（`bangumiArchive`）、封面任务（`coverRuns`）与维护任务（`maintenanceRuns`）。
- `POST /api/agent/v1/jobs/{jobType}/{runID}/cancel`：取消运行中任务（`jobType` 支持 `scan`、`bangumi`、`metadata`、`cover`；取消成功返回 `204 No Content`）。
- `GET /api/agent/v1/settings` / `PATCH /api/agent/v1/settings`：读取或修改系统参数（例如 `{"showNsfw": false}` 或 `{"show_nsfw": true}`）。

### 2.7 单卷 Bangumi 关联绑定

- `GET /api/agent/v1/books/{bookID}/bangumi/candidates` 返回 `seriesBound`、`seriesSubjectId`、`currentSubjectId` 和 `candidates`。系列未绑定时，`seriesBound` 为 `false`，列表为空。候选按 `group` 分为 `tankobon`（单行本）、`related`（关联书籍及其一层子单行本）和 `parent`（所属系列条目）。每项包含 `subjectId`、`relationType`、`relationLabel`、`selected`、`isNsfw`、`nsfwKnown`、标题和可用的书籍元数据。旧版离线库会尝试在线补全，`?live=1` 可从 Bangumi 刷新候选与官方分级。当前只能读取离线结果时，`liveUnavailable` 为 `true`。
- `PUT /api/agent/v1/books/{bookID}/bangumi/binding` 接受 `{"subjectId": 12345}`，返回 `bookId`、`subjectId`、`isNsfw` 和 `matchOrigin: "agent"`。使用 `?live=1` 刷新列表后，提交时可带同一参数在线复核。未绑定所属系列或系列锁定为非 NSFW 时，分别返回 `409 BANGUMI_SERIES_UNBOUND` 或 `409 BANGUMI_NSFW_CONFLICT`。无关条目返回 `400 UNRELATED_BANGUMI_SUBJECT`。关联或官方分级暂时无法核验时返回 `502 BANGUMI_SUBJECT_UNVERIFIED`。
- `DELETE /api/agent/v1/books/{bookID}/bangumi/binding` 清除当前卷的 Bangumi 绑定与封面候选，保留其他源、自定义封面、字段锁和阅读进度。返回 `subjectId: 0` 与 `matchOrigin: "manual_unmatched"`，后续自动回填会跳过此卷，管理员或 Agent 可以再次手动选择。

---

## 3. 推荐的 Agent 书库治理工作流

1. 调用 `GET /api/agent/v1/overview`、`GET /api/agent/v1/metadata/sources` 与 `GET /api/agent/v1/libraries/{libraryID}/metadata-sources`，了解书库规模、Bangumi 与扩展离线源是否就绪、以及各书库的多源顺延链。
2. 如规则升级、源链变更或新增书库后存在未命中条目，调用 `POST /api/agent/v1/metadata/scrape`（`{"mode": "retry_unmatched", "allowOnline": false}`）或 `POST /api/agent/v1/bangumi/scrape`，随后轮询 `GET /api/agent/v1/metadata/scrape-runs/{runID}` 或 `GET /api/agent/v1/jobs` 直至完成（需要中止时调用 `POST /api/agent/v1/jobs/metadata/{runID}/cancel`）。
3. 分页拉取剩余未命中条目：`GET /api/agent/v1/series?scrape_status=unmatched&size=50&page=0`（默认排除 NSFW 时加 `&nsfw=exclude`）。
4. 对疑难目录调用 `GET /api/agent/v1/series/{id}/bangumi/candidates?q=...` 或 `GET /api/agent/v1/series/{id}/metadata/candidates?sourceId=<sourceId>&q=...` 核实准确的 `subjectId` / `entryId`，再通过 `PUT /api/agent/v1/series/{id}/metadata/binding` 或 `POST /api/agent/v1/series/batch`（`bind_bangumi` / `bind_extmeta` / `patch_metadata`）一次性批量提交。

---

## 4. AI Agent 问题反馈与脱敏契约

当 AI Agent 在调用过程中遇到能力缺口、接口契约异常或疑似 Bug 时，应严格遵循服务端返回的反馈契约与脱敏引导规范，仅协助整理脱敏草稿交由用户审阅提交。

### 4.1 统一 `feedback` 契约对象与官方反馈中心

- **Bug 反馈优先引导「官方反馈中心」**：遇到疑似 Bug 时，优先整理脱敏说明并引导用户通过管理后台「**缓存与设置 → 官方反馈中心**」（`/admin?tab=settings#diagnostics`，支持一键附带脱敏诊断日志与 EXIF 剥离截图）或官网 [https://malpha.cc/feedback](https://malpha.cc/feedback) 提交；**严禁 Agent 读取、索要、持久化或代为提交用户的 `MAFB-` 官方反馈码**。
- **GitHub Issue 契约对象**：`GET /api/agent/v1/manifest`、`GET /api/agent/v1/guide?format=json` 与 `GET /api/agent/v1/playbooks/bangumi-match?format=json`（以及 `/guide`、`/playbooks/bangumi-match` 在请求头偏好 `application/json` 且非 `text/markdown` 时）继续返回统一的 `feedback` 对象（用于功能需求及备选 Bug 报告）：

```json
{
  "newIssueUrl": "https://github.com/xJogger/MangaAlpha/issues/new",
  "bugUrl": "https://github.com/xJogger/MangaAlpha/issues/new?template=bug_report.yml",
  "featureUrl": "https://github.com/xJogger/MangaAlpha/issues/new?template=feature_request.yml",
  "securityUrl": "https://github.com/xJogger/MangaAlpha/security/advisories/new",
  "draftOnly": true,
  "diagnosticsEndpoint": "/api/agent/v1/diagnostics"
}
```

### 4.2 `guide` 内置 Markdown 规范与脱敏边界

`GET /api/agent/v1/guide` 与 `GET /api/agent/v1/playbooks/bangumi-match` 返回的 Markdown 指引（以及上述 JSON 响应中的 `guideMarkdown` 字段）包含统一的反馈处理规范：

1. **能力缺口走功能模板**：若 `manifest` 中没有对应端点、方法或参数，应如实告知用户——**严禁探测未文档化的内部接口或谎称任务已完成**；整理脱敏功能需求草稿，并提供功能需求模板（`featureUrl`）。
2. **合法调用异常优先官方反馈中心**：遇到 5xx、数据不一致、响应与契约不符或死循环时，先**停止危险重试**，通过已文档化的只读接口核对状态，再整理脱敏 Bug 草稿，优先引导用户经后台「官方反馈中心」或 `https://malpha.cc/feedback` 提交（绝不索要或处理 `MAFB-` 反馈码），并可附带 GitHub Bug 模板（`bugUrl`）作为备选渠道。
3. **疑似安全漏洞走私下报告通道**：涉及鉴权绕过、信息泄露或隐私安全风险时，遵循仓库 [SECURITY.md](../SECURITY.md)，引导使用私下报告安全漏洞通道（`securityUrl`），严禁在公开 Issue 中披露。
4. **仅出草稿，严禁代发（`draftOnly: true`）**：向用户同时输出对应模板链接（其他反馈可从 `newIssueUrl` 选择模板）和可一键复制的脱敏 Markdown 代码块（避免用超长 URL 参数预填）。**严禁 Agent 代为提交**，必须由用户审阅草稿后自行发布。
5. **强制脱敏清单与诊断字段限制**：草稿中禁止写入 `status.dir`、真实域名、内网 IP、Token、API Key、`MAFB-` 官方反馈码、Cookie、密码、真实下载链接、115 账号、本地绝对路径、私密书名或原始未脱敏错误。需要补充诊断上下文时，**只从 `GET /api/agent/v1/diagnostics` 摘取相关事件的 `component`、`stage`、`status`、`code` 四个字段**并再次检查脱敏；内置标准草稿包含「使用场景或异常现象」「环境与调用（`appVersion`、`apiVersion`、HTTP 方法与路径模板、HTTP 状态码与稳定错误码）」「脱敏复现步骤」与「相关诊断（可选：`component / stage / status / code`）」。

### 4.3 仓库配套 Issue 模板

仓库已在 `.github/ISSUE_TEMPLATE/` 提供与上述契约配套的表单模板：

- [bug_report.yml](../.github/ISSUE_TEMPLATE/bug_report.yml)：在「涉及的存储源、端或模块」多选框中内置 `AI Agent API` 选项，并要求提交前勾选强制性的「隐私脱敏确认」（含 AI Agent 协助起草草稿的人工核对确认）。
- [feature_request.yml](../.github/ISSUE_TEMPLATE/feature_request.yml)：引导在 `AI Agent API / 部署与运维` 分类下写明 `manifest` 缺失的端点、方法或参数及期望操作流程，同样包含强制性的「隐私脱敏确认」。
