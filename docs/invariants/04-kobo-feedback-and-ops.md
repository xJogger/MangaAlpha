# 04 · Kobo 协议、官方反馈中心与双层工程门禁契约

> 返回总纲：[docs/INVARIANTS.md](../INVARIANTS.md) ｜ 关联就近指南：[internal/httpserver/AGENTS.md](../../internal/httpserver/AGENTS.md)

## 5. Kobo 同步协议与官方反馈中心

### 5.4 Kobo FAT32 短 ID、完整初始化键集、离线兼容/OIDC、`EPUB3FL` 与滑窗自动预转码契约
- **契约红线**：
  - **短 ID 分治与别名表永不清空**：新书与新 `KoboUpload` 采用纯 13 位大写 TSID（`KoboAliasID` 直出、不入 `kobo_item_aliases`），存量复合 ID（`l_`/`s_`/`b_` `\x00` 拆分）维持确定性 32 位小写十六进制 FAT32 短哈希。**重置设备或全量同步严禁清空 `kobo_item_aliases`**；查询先按 `NormalizeIncomingTSID` 主键点查（删除路径经 `ResolveKoboDeletableComic` 守 `§5.11`），再回退别名表与 `comic:*`/`upload:*`。幂等迁移将 `kobo_offline_compat_enabled` 升为默认 `"true"`（保留管理员显式 `"false"`）并保存量设备 `id_format_version = 1` 懒迁移；`sync_point_json` 记原始 `x-kobo-synctoken` SHA-256（`previousRawSha256`），弱网重传优先 `replay = true` 原样重放 `LegacyRemovals` 与 `Page`，严禁二次重算丢墓碑。
  - **完整初始化键集、纯源站重写与路径拦截**：**`koboNativeResources` 必须保留完整官方键集**（删减“未用键”会令 Kobo 真机清空 `Kobo eReader.conf`）。离线兼容开启且 `auxBase == base` 时将 `reading_services_host` 改写为纯源站 `koboOriginURL(base)`（因固件截断路径段）。`/ereader*`/`/userguide*`/`/dictionaries*` 在 `/kobo/{token}` 内（`/*` 前）及已认领根路径直返 `404`（禁落入 `koboFallbackOK` 或跳 `/login`）；无状态 Reading Services 桩（`64 KiB` 上限、`private, no-store`/`no-referrer`，零业务表访问且不干扰 Komga 鉴权）与 OIDC 离线桩（剥 `\r\n` + `url.QueryEscape`）须注册在 `/*` 之前。
  - **缓存键与元数据解耦、`EPUB3FL` 与零隐式拆包**：`kobo.ComicCacheKey` 为唯一转换缓存键，**严禁混入可变 `series_metadata`**（元数据指纹仅混入 `PlanSync` `content` revision，重刮削不失效磁盘 `.kepub.epub`；`PlanSync` 全量下发零未转码死锁）；存量版本经 `MigrateLegacyBookVersions` 幂等对齐零重下。固定版式漫画与 `EPUBLayoutComic` 的 `Format` 统一为 `"EPUB3FL"`，拆页开 `CropMargins` 时半页二次裁边；转码顺带落首图至 `book_thumbnails`；`DownloadUrls.Size` 仅 `os.Stat` 本地缓存，单卷封面依 `05 §5.14` 禁借系列封面（仅读缓存 `.kepub.epub` 首图 `<= 16 MiB` + 40M 像素守卫输出 JPEG）；`koboBaseURL` 先检代理头再补端口；日志脱敏 `/kobo/{token}/*`。
  - **滑窗自动预转码与单调 `explicit` 冷却隔离**：未读筛选在 SQL CTE 下推按阅读列表优先于收藏夹有序推进（窗口/预算/冷却/QPS 参数见 `docs/AI_ARCHITECTURAL_TRADEOFFS.md`）。`failedCooldown` 仅对后台非显式（`explicit == false`）硬错误生效（绝不含传输/超时/取消），冷却跳过项不占窗口计数与预算；同 `CacheKey` 被显式请求合并时**单调置位 `task.explicit = true`**（失败禁入冷却防饿死），显式请求或解锁密码即调 `ClearBookCooldown`。异步触发绑定 `bgCtx`/`bgWg` 仅限显式写接口、`PUT /state` 完读与跨端 `NewlyCompleted`，**全部只读 Kobo 端点经 AST 门禁严禁触发预转或拆包**（见 `03 §5.1`）。
- **易踩坑与破坏面**：删键清空真机配置、清别名表或漏重放致 FAT32 拒写/丢墓碑、元数据入缓存键或只读拆包打爆限速、漏 `explicit` 升级饿死后续正常漫画。
- **守卫单测**：`internal/httpserver/cp2_short_id_boundary_test.go`、`internal/httpserver/kobo_test.go`、`internal/httpserver/kobo_sync_test.go`、`internal/httpserver/invariants_gate_test.go`、`internal/httpserver/access_log_test.go`、`internal/httpserver/v40_w2a_test.go`、`internal/database/kobo_test.go`、`internal/database/kobo_v41_migration_test.go`、`internal/database/perf_query_plan_gate_test.go`、`internal/kobo/service_test.go`、`internal/kobo/queue_test.go`、`internal/kobo/comic_kepub_test.go`。

### 5.6 官方反馈中心隐私隔离、油猴零密钥配对、黑匣子诊断与全格式 `MAFB` 脱敏边界
- **契约红线**：
  - **终点锁定、凭据隔离与油猴零密钥**：官方反馈锁定 `DefaultEndpoint`（禁环境变量覆写），反馈码隔离存于 `feedback_code_secret`（导出排除、永不入 DTO）。**`/bgm/userscript/latest.user.js` 必须 100% 零密钥渲染**，API Key 仅经 `/bgm/userscript/pair` 配对写入 `GM_setValue`。
  - **全格式 `MAFB` 脱敏、纯内存附件与非阻塞状态**：`reFeedbackCode` **严禁带 `\b`**（防 `_MAFB-..._` 粘连漏网）并与 `reFeedbackCodeCompact` 同步覆盖无连字符及空格/`_`/`.` 分隔形态，前后端同步拦截；前后端 5 类常量（`bug`/`eink`/`metadata`/`perf`/`other`）对齐并维护草稿级 `draftIdempotencyKey`。设置页异步非阻塞加载 `/admin/api/feedback/status`（`routeSeq` 守卫 + 短超时/负缓存/单飞，远端 `401/403 -> 422`、`ErrNotBound -> 409` 防误踢管理员）。附件仅用 `r.MultipartReader()` 纯内存解析（**禁 `r.ParseMultipartForm` 兼容 Android 只读 `/tmp`**），纯内存剥 EXIF/XMP/IPTC/COM 并拒 GIF/APNG(`acTL`)/动态 WebP。
  - **黑匣子脱敏、`alerts.jsonl` 保底舱与 CD2 凭据隔离**：`writeDBErrorMessage`/`writeCacheClearError` 守 `499` 静默、`504` Warn、`500` 固定脱敏 Error（严禁 `err.Error()` 原文/路径入 `Detail` 或响应体）。`redactRequestLogPath`/`redactKoboPath` 先折叠斜杠 + `path.Clean` 拦截 `//kobo/` 绕过；未匹配路由收敛为 `"<unmatched>"`（`/api/v1/*`/`/api/v2/*` 404/405 经 `sanitizeUnmatchedKomgaAPIPath` 脱敏）。CD2 Token 隔离存于 `cd2_watch_token_secret`，DTO 禁明文，改主机/协议拒复用旧 Token（`400 TOKEN_REQUIRED`），清 `baseUrl` 自动清 Token。`redactIPv6` 经 `netip.ParseAddr` 精准脱敏非回环 IPv6（免伤 `::1`/`::`/时间戳），`truncate` 按 Rune 截断。`diagnostics.Recorder` 双写 `warn`/`error` 至独立 `alerts.jsonl`，`ExportText` 双通道均先 `normalizeEvent` 再脱敏去重，`Snapshot` 单锁一致读取。
- **易踩坑与破坏面**：用 `ParseMultipartForm` 致 Android 本机反馈失败；脚本拼 Key、env 劫持、跨主机复用 Token、`\b` 漏脱敏或裸打 `err.Error()` 直接泄露凭据与路径。
- **守卫单测**：`internal/feedback/service_test.go`、`internal/feedback/image_test.go`、`internal/feedback/diagnostics_test.go`、`internal/httpserver/v27_security_userscript_tracker_test.go`、`internal/httpserver/admin_watch_test.go`、`internal/httpserver/feedback_admin_test.go`、`internal/httpserver/access_log_test.go`、`internal/httpserver/invariants_gate_test.go`、`internal/database/watch_settings_test.go`、`internal/diagnostics/diagnostics_test.go`、`scripts/invariants-gate.test.cjs`、`scripts/ui-admin-selfupdate-and-feedback.test.cjs`。

### 5.11 Kobo 设备端移除表 `kobo_device_dismissed_items` 防僵尸重同步与无损恢复契约
- **契约红线**：
  - **双模式 `delete_entitlement` 覆写与幂等 `204`**：`/v1/initialization` 双模式均覆写 `Resources.delete_entitlement = {base}/v1/library/{RevisionId}`；`DELETE /kobo/{token}/v1/library/{itemID}` 对未知/已删/重复项静默返幂等 **`204`**（严禁 `404` 卡死固件）；`DismissKoboDeviceItems` 用 `ON CONFLICT(device_id,item_type,item_id) DO NOTHING`，仅 `RowsAffected() > 0` 时递增计数并刷新滑窗。
  - **事务隔离、差集解封与联合库迁移**：表读写均走 `Store.WithTx` 且零 `shelf_revision.catalog` 递增；恢复时删记录并修正同步点。追加收藏夹/阅读列表成员（`collections.go`）**仅对本次新增差集解封**（严禁全清存量已删书）；联合库全量/局部刷新、重组与拆解写回同步迁移该表（冲突留较新 `dismissed_at` 并清旧 ID）。
- **易踩坑与破坏面**：漏覆写、对缺失项返 `404` 或编辑书单全清移除表，会令删书僵尸复活、固件死循环或旧删书被批量推回。
- **守卫单测**：`internal/database/kobo_test.go`、`internal/database/regroup_test.go`、`internal/httpserver/kobo_test.go`、`internal/httpserver/invariants_gate_test.go`、`scripts/kobo-dismissed-ui.test.cjs`。

---

## 6. 仓库发布安全与双层门禁

### 6.13 双层 Git `pre-push` 防泄漏、Schema v2 HMAC 门禁回执与草稿发布/三标签晋升契约
- **契约红线**：
  - **Layer 1 全历史零豁免扫描**：`scripts/privacy-history-scan.py` + `scripts/git-hooks/pre-push` 扫描推送范围全提交补丁（含中间已删提交、路径、信息、作者与注释标签），**零任何豁免**；强制 `-c core.quotePath=false`，将 `.db`/`.sqlite`/`.sqlite3` 移出二进制跳过表并经 `decode_bytes_for_scan` 统一解码 UTF-8/UTF-16/含 `\x00`/SQLite 载荷；首次推送新远端（`remote_oid == 0000...`）回退全历史 `rev-list --reverse HEAD`（禁 `--not --remotes` 漏扫）；CI 与快检内置 `--working-tree` 兜底。
  - **Schema v2 HMAC 回执、防 TOCTOU 与禁吞错**：`scripts/compute-required-gates.py` + `scripts/lib/gate_attestation.py` 永久移除 `--record-receipt` 人工签票后门，仅权威运行器可签发仓外（`0700`/`0600`）按 40 位 SHA 索引的 `schema_version = 2` + `tree_oid` + `.attest.key` `hmac_sha256` 回执（拒 v1、脏树、篡改与未签字 `PARTIAL`）；本地签票强验 `commit_sha == HEAD` 且工作区干净；6 个权威运行器开头采样 `START_HEAD_SHA`，签票前复核 `HEAD` 未漂移并显式传 `--commit "${START_HEAD_SHA}"`；`verify-fast-ci.sh` 子壳严禁 `( ... ) || rc=$?` 关闭 `set -e` 吞错。
  - **内容驱动爆炸半径、实机硬指标与继承边界**：以 `git diff --no-renames -z --name-only` 捕获移出受控目录的重命名；`gcp_arm64_heavy` 对全部正式标签一视同仁，按相对上一非草稿 Release 的受控改动算必跑阶段（非空禁全跳或跳过必跑阶段）；`android_kvm_smoke` 双层强验 3 槽（`api23:eink`/`api34:eink`/`api34:standard`）`passed == true`、`flavor` 匹配且 `sdk_int` 精确等于目标 API；`go_race` 强验全包通过；`real_bubble_5a` 的 `PARTIAL -> PASS` 双级视觉签字晋升见 `07 §6.14`；`local_real_upgrade_canary` 正式发版必选且强验健康/启动/迁移时延与零 error/zero `SQLITE_BUSY`。`fast_ci` 与 `local_real_upgrade_canary` 永不跨提交继承，其余门禁仅受控路径与运行器零改动且父回执全验通过时继承。
  - **Layer 2 不可豁免锁与草稿/三标签原子晋升**：对 `v*` 标签先验 4 道不可豁免锁——`LOCK 2.1`（禁分支与标签混推）、`LOCK 2.2`（标签 `^{commit}` 等于远端 `main` HEAD）、`LOCK 2.3`（正式标签守 Android `versionCode` 上界、`buildinfo.Version` 与非空 release-notes，兄弟文档仓存在时过零漂移与 changelog 校验）、`LOCK 2.4`（云端 `CI` 与 `Extended Verification` 仅认 `head_branch == "main"` 非空且全 `completed && success && run_attempt == 1`，禁特性分支回退）。**严禁 `MA_GATE_WAIVER_*` 豁免 Layer 1 或 `LOCK 2.1`~`2.4`**（本地豁免须用户批准、有效原因并入 `0600` 审计日志）。云端 `release.yml` 与 `docker.yml` 同步 `main` 全绿前置锁（零 `schedule`）；`release.yml` 以 `--draft --verify-tag` 发草稿；`docker.yml` 仅推精确标签，由 `docker-promote.yml` 验非草稿非预发后对双仓原子晋升/回滚并 `cmp -s` 验真 `:latest`/`:X.Y`/`:X`。
- **易踩坑与破坏面**：恢复后门、`|| rc=$?` 吞错、漏验 KVM `sdk_int` 或放宽 `LOCK 2.1`~`2.4`，会使伪造或残缺验收将未测回归或隐私历史推向公开仓与 `:latest`。
- **守卫单测**：`scripts/test_privacy_and_gates.py`、`scripts/test_pre_push_layer2.py`、`scripts/docker-workflows.test.cjs`、`scripts/extended-workflows.test.cjs`、`scripts/invariants-gate.test.cjs`、`.github/workflows/test.yml`。
