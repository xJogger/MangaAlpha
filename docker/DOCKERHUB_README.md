![MangaAlpha](https://raw.githubusercontent.com/xJogger/MangaAlpha/main/docs/images/mangaalpha-banner.png)

# MangaAlpha

轻量、纯 Go（`CGO_ENABLED=0`）自包含的 Komga / OPDS 兼容多源漫画服务端，支持 **115 网盘**、**本地 / SMB 挂载目录**、**WebDAV** 与 **分层叠加联合库**，内置简体中文网页书架与阅读器，原生适配 `linux/amd64` 与 `linux/arm64`。

- **官网与文档中心**：[https://malpha.cc](https://malpha.cc)
- **GitHub 开源仓库**：[https://github.com/xJogger/MangaAlpha](https://github.com/xJogger/MangaAlpha)
- **版本下载与更新日志**：[GitHub Releases](https://github.com/xJogger/MangaAlpha/releases/latest)

![MangaAlpha 网页书架与移动端实拍](https://raw.githubusercontent.com/xJogger/MangaAlpha/main/docs/images/showcase-bookshelf.jpg)

---

## 核心特性

- **多存储源与分层联合库**：统一聚合 115 Open API、服务器本地 / SMB 挂载目录与多账号 WebDAV（CloudDrive2 / OpenList / NAS），支持 OverlayFS 风格分层叠加联合库（卷级互补、上层覆盖、故障透明回退）与空挂载点防误删保护。
- **零隐式拆包与按页流式读取**：扫库、离线元数据刮削与书架浏览阶段绝不读取归档内部字节；仅在实际翻页或显式维护时按需流式读取，支持普通与加密 ZIP / 非固实 RAR4·RAR5、无 DRM 漫画型 `.epub` / `.kepub.epub` 及 PDF（直抽 + PDFium Wasm 渲染）。
- **全端阅读生态**：内置支持前端自动裁切白边与日漫双页对开的简体中文阅读器（`/reader/*`）、电纸书服务端算力卸载与双端原生纯黑白电纸书支持（官方 Android 双风味同源原生电纸书书架与 KOReader 插件 `mangaalpha.koplugin`，原网页 `/eink` 已退役为纯黑白零 JS 静态指引页）、Kobo 无线书库同步与 `/kobo-send`、Mihon / Koharia（Komga REST + SSE）、KOReader OPDS（v1.2 + OPDS-PSE）以及 AI Agent 管理接口（`/api/agent/v1`）。
- **多源离线元数据与 Bangumi 中文镜像**：默认集成与官方同构的 Bangumi 中文简介增强镜像（`xJogger/bangumi-archive-zh`），支持声明式 `mangaalpha-repo-v1` 元数据市场、只读 Sidecar（FTS5 + SHA-1）索引、标签翻译词典、社区脱敏映射包与基于官方字段的精准 NSFW 分级隔离。
- **三态省流与多用户分权**：支持全服/个人三态省流重采样（保留 `/raw` 无损原图）、`1` 主管理员 + `N` 普通用户分权隔离（书库白名单、阅读进度、重置墓碑、收藏夹、阅读列表、Bangumi 追踪与 NSFW 可见性按账号严格隔离）。

![MangaAlpha 双页阅读器与移动端自动裁边实拍](https://raw.githubusercontent.com/xJogger/MangaAlpha/main/docs/images/showcase-reader.jpg)

---

## 快速部署

首次启动后在浏览器访问 `http://<服务器IP>:25600/` 完成管理员账号初始化即可（公网部署请配合 HTTPS 反向代理，或通过 `FK115_ADMIN_USERNAME` / `FK115_ADMIN_PASSWORD` 预设首次启动账号消除抢注窗口）。

### `docker run`

```bash
docker run -d \
  --name mangaalpha \
  --restart unless-stopped \
  -p 25600:25600 \
  -v mangaalpha-data:/data \
  -v /path/to/manga:/manga:ro \
  -e TZ=Asia/Shanghai \
  xjogger/mangaalpha:latest
```

> 生产环境推荐将 `:latest` 替换为具体稳定版本标签（如 `xjogger/mangaalpha:v4.5.2`）以按计划升级。

### `docker-compose.yml`

```yaml
services:
  mangaalpha:
    image: xjogger/mangaalpha:latest
    container_name: mangaalpha
    restart: unless-stopped
    ports:
      - "25600:25600"
    volumes:
      - mangaalpha-data:/data
      - /path/to/manga:/manga:ro
    environment:
      TZ: Asia/Shanghai

volumes:
  mangaalpha-data:
```

---

## 从旧镜像 `blacktal/fake-komga-115` 平滑切换

1. **零丢数据直接切换**：只需将容器镜像从 `blacktal/fake-komga-115` 修改为 `xjogger/mangaalpha`，**保持原有的 `/data` 数据卷挂载不变**，即可完整保留既有 SQLite 数据库、书库 ID、阅读进度、Bangumi/扩展索引、封面缓存与用户配置。
2. **容器契约完全兼容**：容器内二进制路径（`/usr/local/bin/fake-komga-115`）、`ENTRYPOINT ["fake-komga-115"]`、默认数据目录 `/data` 及所有 `FK115_*` 环境变量保持 100% 不变。
3. **双仓同步保障**：历史仓库 `blacktal/fake-komga-115` 仍会与本仓库同步推送完全一致的多架构镜像（相同 `sha256` 索引摘要与版本标签）。

---

## 端口、数据卷与常用环境变量

| 配置项 | 默认值 | 说明 |
| --- | --- | --- |
| 端口 `25600` | `25600` | HTTP 服务端口（Web UI / 阅读器 / Komga API / OPDS / Kobo） |
| 数据卷 `/data` | `/data` | SQLite 主库、离线索引、封面与缓存目录 |
| `FK115_HOST` | `0.0.0.0` | HTTP 监听地址 |
| `FK115_PORT` | `25600` | HTTP 监听端口 |
| `FK115_DATA_DIR` | `/data` | 数据目录路径 |
| `FK115_OPEN_BROWSER` | `false` | 启动时是否尝试打开浏览器 |
| `FK115_TRUSTED_PROXIES` | 常见回环与私网段 | 可信反向代理 IP/CIDR 或预设（如 Cloudflare 双跳反代可设为 `default,cloudflare`，传 `none` 禁用） |
| `FK115_ADMIN_USERNAME` / `FK115_ADMIN_PASSWORD` | — | 仅在未初始化时生效，首次启动自动创建管理员 |
| `TZ` | UTC | 容器时区（如 `Asia/Shanghai`，影响定时流水线与阅读历史日期） |

更多公网 HTTPS 反向代理与详细文档请见 [https://malpha.cc](https://malpha.cc) 与 [REVERSE_PROXY.md](https://github.com/xJogger/MangaAlpha/blob/main/docs/REVERSE_PROXY.md)。
