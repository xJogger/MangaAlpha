![MangaAlpha](https://raw.githubusercontent.com/xJogger/MangaAlpha/main/docs/images/mangaalpha-banner.png)

# MangaAlpha

**English · 简体中文 (scroll down / 见下文)**

- **Website & Docs / 官网与文档**：[https://malpha.cc](https://malpha.cc)
- **GitHub Repository / 开源仓库**：[https://github.com/xJogger/MangaAlpha](https://github.com/xJogger/MangaAlpha)
- **Releases & Changelogs / 版本下载**：[GitHub Releases](https://github.com/xJogger/MangaAlpha/releases/latest)

---

## English

Lightweight, **100% pure Go (`CGO_ENABLED=0`)**, self-contained Komga / OPDS-compatible multi-source manga server with native `linux/amd64` and `linux/arm64` images (plus lightweight `FK115_MODE=watch-agent` mode).

### Key Highlights

- **Multi-Source Storage, Google Drive & Universal `Rclone Crypt`**: Aggregates **Local / SMB mounts**, **115 Open API**, multi-account **WebDAV** (CloudDrive2 / OpenList / NAS), and **Google Drive** (OAuth or `rclone authorize` Token JSON; lazy `ListR` scanning + direct `fileId` `O(1)` HTTP `Range` streaming). Supports universal **`Rclone Crypt` transparent read-only decryption** across every backend (standard `base32`, OpenList `base64` / `base32768`, `1 MiB` ciphertext-only disk cache) and OverlayFS-style layered union libraries with empty-mount protection.
- **Zero-Implicit-Unpack On-Demand Streaming**: Startup, scanning, offline scraping, and shelf browsing never read archive bytes. Streams ZIP (plain/encrypted), non-solid RAR4/RAR5, DRM-free manga `.epub`/`.kepub.epub`, and PDF (direct extraction + PDFium Wasm) on demand.
- **Built-In Reader, Unified Anti-Moiré & Native E-Ink Ecosystem**:
  - Built-in web reader (`/reader/*`) with client-side border auto-crop, RTL two-page spread, three-mode zoom (AI speech-bubble sticker zoom + zero-AI Free Loupe), and unified 6-kernel scale-adaptive anti-moiré (zero blur near 1:1).
  - **Native Dual-Platform E-Ink**: Official Android dual APKs (`mangaalpha-arm64.apk` standard + `mangaalpha-eink.apk` zero-WebView/zero-Go/zero-`.mabm`) share the same pure B&W native bookshelf; official KOReader plugin **`mangaalpha.koplugin`** connects directly with server-side **`eink_offload_v1` (`pipeline_rev: 2`)** real-time 16-level dithering (`Floyd` / `Atkinson` / `Bayer`) and scale-adaptive anti-moiré. Legacy web `/eink` is retired to a zero-JS static guide page.
  - Full support for **Kobo wireless sync** (`/kobo-send`), **Koharia**, **Mihon**, **KMReader**, **OPDS v1.2 / OPDS-PSE**, and **AI Agent API (`/api/agent/v1`)**.
- **Multi-Source Offline Metadata & RBAC**: Built-in Bangumi offline archive (Chinese-synopsis mirror or official upstream), declarative `mangaalpha-repo-v1` market, read-only Sidecar (FTS5 + SHA-1), **`EhTagTranslation` artist/group romaji-to-Japanese translation** (zero intrusion into Bangumi-matched series), 4-tier cover policy, strict NSFW & multi-user RBAC isolation, and 3-mode low-bandwidth resampling (with lossless `/raw`).

![MangaAlpha Web Bookshelf & Mobile Timeline](https://raw.githubusercontent.com/xJogger/MangaAlpha/main/docs/images/showcase-bookshelf.jpg)

### Quick Start

Visit `http://<server-ip>:25600/` on first boot to initialize the admin account (or set `FK115_ADMIN_USERNAME` / `FK115_ADMIN_PASSWORD` for headless initialization).

#### `docker run`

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

> For production deployments, pin a specific stable release tag (e.g., `xjogger/mangaalpha:v4.10.0`) instead of `:latest`.

#### `docker-compose.yml`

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

### Ports, Volumes & Environment Variables

| Setting | Default | Description |
| --- | --- | --- |
| Port `25600` | `25600` | HTTP port (Web UI / Reader / Komga API / OPDS / Kobo / E-Ink Offload) |
| Volume `/data` | `/data` | Persistent SQLite databases, offline metadata indexes, covers, and caches |
| `FK115_HOST` | `0.0.0.0` | HTTP bind address |
| `FK115_PORT` | `25600` | HTTP listen port |
| `FK115_DATA_DIR` | `/data` | Data directory inside the container |
| `FK115_OPEN_BROWSER` | `false` | Whether to launch a browser on startup |
| `FK115_MODE` | *(server)* | Set `watch-agent` to run as a lightweight remote filesystem watcher |
| `FK115_TRUSTED_PROXIES` | Loopback & private CIDRs | Trusted reverse proxy IPs/CIDRs or presets (e.g., `default,cloudflare`; `none` to disable) |
| `FK115_ADMIN_USERNAME` / `FK115_ADMIN_PASSWORD` | — | Optional first-boot admin credentials (effective only before initialization) |
| `TZ` | `UTC` | Container timezone (e.g., `Asia/Shanghai`, affects schedules & reading timeline) |

### Seamless Migration from `blacktal/fake-komga-115`

Replace the image name `blacktal/fake-komga-115` with `xjogger/mangaalpha` while keeping the same `/data` volume mount. All SQLite databases, library IDs, progress, indexes, covers, and `FK115_*` environment variables remain 100% compatible. Both repositories receive identical multi-arch manifests from the same CI release pipeline.

---

## 简体中文

轻量、**100% 纯 Go（`CGO_ENABLED=0`）** 自包含的 Komga / OPDS 兼容多源漫画服务端，原生提供 `linux/amd64` 与 `linux/arm64` 多架构镜像（同镜像亦支持 `FK115_MODE=watch-agent` 轻量文件监听模式）。

### 核心特性

- **多存储源、Google Drive 与通用 `Rclone Crypt` 解密**：统一聚合 **本地 / SMB 挂载目录**、**115 网盘**、多账号 **WebDAV**（CloudDrive2 / OpenList / NAS）与 **Google Drive**（支持 OAuth 与 `rclone authorize` Token JSON，扫库懒加载 `ListR` + 翻页 `fileId` `O(1)` Range 直读）；全源支持 **通用 `Rclone Crypt` 透明只读解密**（兼容原版 `base32` 与 OpenList `base64` / `base32768`，`1 MiB` 缓存盘仅落密文）及 OverlayFS 风格分层联合库与空挂载点防误删保护。
- **零隐式拆包与按页流式读取**：启动、扫库、离线刮削与书架浏览绝不读取归档内部字节；仅在翻页或显式维护时按需流式读取普通/加密 ZIP、非固实 RAR4/RAR5、无 DRM 漫画型 `.epub`/`.kepub.epub` 及 PDF（直抽 + PDFium Wasm）。
- **内置阅读器、三端抗摩尔纹与电纸书原生生态**：
  - 内置网页阅读器（`/reader/*`）支持纯前端自动裁切白边、日漫双页对开、三档放大（AI 气泡点选放大 + 零 AI 普通局部放大镜）与三端同源 6 核倍率自适应抗摩尔纹（近 1:1 零模糊直通）。
  - **电纸书双端原生支持**：官方 Android 标准版（`mangaalpha-arm64.apk`）与独立墨水屏专版（`mangaalpha-eink.apk`，零 WebView / 零 Go / 零 `.mabm`）共享同一套纯黑白原生书架；官方 KOReader 插件 **`mangaalpha.koplugin`** 直连服务端 **`eink_offload_v1`（`pipeline_rev: 2`）** 实时 16 阶抖动（`Floyd` / `Atkinson` / `Bayer`）与抗摩尔纹算力卸载；旧版网页 `/eink` 已退役为纯黑白零 JS 静态指引页。
  - 完整支持 **Kobo 无线同步与 `/kobo-send`**、**Koharia**、**Mihon**、**KMReader**、**OPDS v1.2 / OPDS-PSE** 与 **AI Agent 接口（`/api/agent/v1`）**。
- **多源离线元数据与多用户分权**：默认内置 Bangumi 中文简介增强镜像，支持 `mangaalpha-repo-v1` 元数据市场、只读 Sidecar（FTS5 + SHA-1）索引、**`EhTagTranslation` 画师/社团罗马音自动译日文**（100% 零侵入 Bangumi 已匹配条目）、四级封面优先级、NSFW 精准隔离、多用户 RBAC 及三态省流（保留 `/raw` 原图）。

![MangaAlpha 双页阅读器与移动端自动裁边实拍](https://raw.githubusercontent.com/xJogger/MangaAlpha/main/docs/images/showcase-reader.jpg)

### 快速部署与持久化说明

- **容器启动**：直接复用上方 **`docker run`** 或 **`docker-compose.yml`** 示例即可；请务必持久化挂载 **`mangaalpha-data:/data`** 保存主库、索引、封面与缓存，并将宿主机漫画目录以 `:ro` 只读方式映射进容器。
- **首次初始化**：启动后访问 `http://<服务器IP>:25600/` 完成管理员设密；公网部署请搭配 HTTPS 反代（如 Cloudflare 双跳反代设置 `FK115_TRUSTED_PROXIES=default,cloudflare`），或使用 `FK115_ADMIN_USERNAME` / `FK115_ADMIN_PASSWORD` 预设首次启动管理员消除抢注窗口。
- **从旧镜像 `blacktal/fake-komga-115` 平滑切换**：仅需将镜像名替换为 `xjogger/mangaalpha` 并保持原有 `/data` 卷不变即可零丢数据迁移；容器入口（`/usr/local/bin/fake-komga-115`）、`/data` 目录与全部 `FK115_*` 环境变量保持 100% 兼容，双仓持续同步推送完全一致的多架构镜像。

更多公网 HTTPS 反向代理配置、电纸书插件与完整中英文手册请见官方文档站 [https://malpha.cc](https://malpha.cc) 与 [REVERSE_PROXY.md](https://github.com/xJogger/MangaAlpha/blob/main/docs/REVERSE_PROXY.md)。
