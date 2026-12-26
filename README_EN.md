**English | [简体中文](README.md)**

# MangaAlpha

[![CI](https://github.com/xJogger/MangaAlpha/actions/workflows/test.yml/badge.svg)](https://github.com/xJogger/MangaAlpha/actions/workflows/test.yml)
[![Release](https://img.shields.io/github/v/release/xJogger/MangaAlpha?display_name=tag)](https://github.com/xJogger/MangaAlpha/releases/latest)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/mangaalpha-banner.png">
    <img src="docs/images/mangaalpha-banner.svg" alt="MangaAlpha" width="680">
  </picture>
</p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/showcase-bookshelf-dark.jpg">
    <img src="docs/images/showcase-bookshelf.jpg" alt="MangaAlpha Web Bookshelf and Mobile Reading History Timeline" width="920">
  </picture>
</p>

**MangaAlpha** (formerly `fake-komga-115`) is a **100% pure Go (`CGO_ENABLED=0`), single-binary, self-contained** Komga-compatible manga library and reading server engineered for **500k+ volume SQLite scale**, paired with official **dual-flavor Android apps** supporting both remote server connections and an embedded local Go server.

It unifies **Local / SMB directories**, **115 Cloud Drive**, **WebDAV (CloudDrive2 / OpenList / NAS)**, and **Google Drive (hybrid read/write-split backend via OAuth or `rclone authorize`)** into a single library—with universal **`Rclone Crypt` transparent read-only decryption** (supporting standard rclone `base32` and OpenList `base64` / `base32768`) and **OverlayFS-style layered union libraries**. Built-in capabilities include a **responsive web bookshelf & reading timeline**, a **two-page manga web reader** (client-side border auto-crop, three-mode zoom with AI speech-bubble stickers + zero-AI Free Loupe, and unified cross-platform scale-adaptive anti-moiré), **native dual-platform pure B&W E-Ink clients** (shared native Android E-Ink bookshelf across both APKs + official KOReader plugin `mangaalpha.koplugin` powered by `eink_offload_v1` `pipeline_rev: 2` real-time 16-level dithering & anti-moiré offload; legacy web `/eink` retired to a zero-JS static guide page), **Kobo wireless sync & `/kobo-send`**, a **multi-source offline metadata center** (Bangumi offline archive + declarative market + `EhTagTranslation` automatic artist/group romaji-to-Japanese translation), and an **AI Agent management API (`/api/agent/v1`)**—with full compatibility for **Koharia (Android)**, **Mihon (Android, Komga extension)**, **KMReader (iOS / macOS)**, and **KOReader (official plugin + OPDS v1.2 / OPDS-PSE)**.

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/arch-overview-dark.svg">
    <img src="docs/images/arch-overview-light.svg" alt="MangaAlpha Multi-Source Read-Only Storage and Cross-Platform Reading Architecture" width="920">
  </picture>
</p>

> **Zero-Implicit-Unpack & On-Demand Streaming Guarantee**: Startup, library scanning (including encrypted directory/file name decryption), offline metadata scraping, bookshelf browsing, series details, Kobo `library/sync`, and `HEAD` probes read directory listings and cached database records only—**never opening or reading archive interior bytes implicitly**. Archive bytes are streamed on demand only when a reader opens a volume, an administrator triggers an explicit maintenance job, or a Kobo KePub conversion is requested.

---

## Key Highlights

### 1. Zero-Implicit-Unpack Architecture & 500k+ Volume SQLite Engine
- **Pure-Go On-Demand Streaming**: Streams ZIP (including ZipCrypto & WinZip AES), non-solid RAR4/RAR5, PDF (direct single-image extraction + embedded PDFium WebAssembly rendering with permission-encrypted empty-password support), and DRM-free manga `.epub` / `.kepub.epub` page-by-page without silent full-archive downloads. Local/SMB reads directly via `*os.File` `io.ReaderAt` skipping disk Range cache; remote drives use HTTP `Range` block caching with per-account rate limiting.
- **Engineered for 100k Series / 500k+ Volumes**: Pure-Go `modernc.org/sqlite` in WAL + `_txlock=immediate` mode with unified transaction discipline, `O(1)` pre-aggregated statistics triggers, `zip_indexes` overflow isolation, `groupedShelfCache` (`32 MiB` LRU) with materialized CTE pagination, and dedicated heavy-task connections bounded by Linux `vm.max_map_count` VMA guardrails that release memory immediately upon completion.
- **Empty-Mount Protection & User Data Vault**: Automatically aborts scans if a previously populated Local/SMB, 115, WebDAV, or Google Drive root returns `0` entries. Three deletion paths (missing files on scan, realtime watch removal, and admin library deletion) atomically preserve non-trivial reading progress, manual metadata, custom covers, and collection/readlist memberships into a User Data Vault with RBAC-scoped one-click recovery.

### 2. Multi-Source Read-Only Storage, Google Drive, `Rclone Crypt` & Union Libraries

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/showcase-admin-dark.jpg">
    <img src="docs/images/showcase-admin.jpg" alt="MangaAlpha Admin Dashboard with Multi-Source Union Libraries and Metadata Center" width="920">
  </picture>
</p>

- **Local Disk & SMB Shares**: Native Linux local/CIFS mounts and Windows drive letters/UNC paths with zero redundant `stat` calls and empty-mount protection.
- **115 Cloud Drive**: Native 115 Open API directory indexing and short-lived `downurl` Range streaming with hot-reloadable `api_rate_burst` concurrency control.
- **Multi-Account WebDAV (CloudDrive2 / OpenList / NAS)**: Unified token-bucket throttling across `PROPFIND` and `Range` reads, root empty-listing guard, and optional self-signed TLS support.
- **Google Drive (Hybrid Read/Write-Split Backend)**: Supports both self-hosted Google Cloud OAuth (`client_id` / `client_secret`) and direct `rclone authorize "drive"` Token JSON paste (least-privilege `drive.readonly` scope with unified SQLite `TokenStore` singleflight refresh). Scanning lazily uses upstream `rclone` `ListR` with `skip_gdocs=true` (zero `rclone.conf` files, zero startup network calls); page reading bypasses directory-tree lookups and streams directly by `fileId` via `internal/netguard` + dual-channel rate limiters in `O(1)` HTTP `Range` requests.
- **Universal `Rclone Crypt` Transparent Read-Only Decryption**: Works across **Local/SMB, 115, WebDAV, Google Drive, and union member sources**, supporting standard rclone `base32`, OpenList Crypt `base64` / `base32768`, and automatic recognition of plaintext, `rclone obscure`, and OpenList `___Obfuscated___` passwords. Scanning decrypts names purely in memory with Unicode `NFC` normalization (zero archive bytes read; `rawSize <= 32` cold mounts calibrate lazily on first read). Reading decrypts in memory on top of the `1 MiB` ciphertext disk block cache—zero plaintext cached to disk.
- **OverlayFS-Style Layered Union Libraries & Scheduled Pipelines**: Combines encrypted and unencrypted physical libraries by priority with volume-level merging, upper-layer override, transparent failover, and bidirectional progress sync; supports scheduled scan → union refresh → metadata scrape → missing-cover pipelines, lightweight `FK115_MODE=watch-agent` monitoring, and instant library hiding (`404` isolation across all clients).

### 3. Built-In Web Reader, Unified Anti-Moiré & Three-Mode Zoom

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/showcase-reader-dark.jpg">
    <img src="docs/images/showcase-reader.jpg" alt="MangaAlpha Desktop Two-Page Spread and Mobile Auto-Crop Reader" width="920">
  </picture>
</p>

- **Client-Side Auto-Crop & Manga-First Defaults**: Pure REST adaptation of `Suwayomi-WebUI` with browser-side `OffscreenCanvas` border cropping (zero server CPU), RTL two-page spreads on desktop, single-page fit on mobile, webtoon vertical strip mode, streaming load-progress indicator, three-mode low-bandwidth resampling (`1280px` JPEG 75%), and lossless `/raw` endpoints.
- **Unified Cross-Platform Scale-Adaptive Anti-Moiré (Web · Android C++17 · Server Go)**: All three platforms share 6 separable resampling kernels (`Mitchell`, `Lanczos3`, `Spline36`, `Catmull-Rom`, `Area`, `Bilinear`) and the identical scale-adaptive anti-moiré formula—automatically bypassing descreen and sharpening near 1:1 or zoom-in (`r >= 0.85`, exact `0 LSB` identity at `1.0x`) while suppressing halftone moiré beats under strong downscaling without blurring fine kanji strokes.
- **Three-Mode Magnifier (Off / AI Speech-Bubble Sticker Zoom / Zero-AI Free Loupe)**: Reuses already-decoded page bitmaps with zero redundant fetches. AI speech-bubble zoom runs from a single C++17 source compiled to `bubble_core.wasm` and Android JNI with dual-tier `BubbleMicroUNet v4` weights (Web `v4-Web-Fast` `1.03 MiB` / Android Standard `v4-App-Pro` `2.19 MiB` / E-Ink Edition `0 B` isolated), popping bubbles cleanly along ink lines; Free Loupe requires zero AI/WASM/models (desktop hotkey `Z` or right-drag + scroll zoom; mobile single-finger long-press with offset and instant pinch-zoom yield).

### 4. Dual Android APKs, Native E-Ink Ecosystem, KOReader Plugin & Kobo / OPDS / Komga Clients
- **Official Android Dual-Flavor APKs (Co-Installable)**:
  - **Standard Edition (`mangaalpha-arm64.apk`, Android 8.0+ ARM64)**: Full-screen remote WebView bookshelf + native Mihon-based Compose reader + optional embedded pure-Go server (`gomobile`, supporting phone SAF folders, 115, WebDAV, Google Drive, Rclone Crypt, and LAN sharing) + built-in **E-Ink Mode** sharing the exact same zero-WebView pure B&W native bookshelf (`EinkBookshelfActivity`) for both remote and embedded local servers with one-tap switch back to color mode.
  - **Standalone E-Ink Edition (`mangaalpha-eink.apk`, Android 6.0+, `arm64-v8a` & `armeabi-v7a`)**: **Zero WebView, zero embedded Go server, zero `.mabm` neural weights**, pure `#000000`/`#FFFFFF` animation-free paged bookshelf & native reader, built-in Let's Encrypt `ISRG Root X1/X2` + TOFU self-signed pinning, runtime hardware EPD full-refresh reflection, and ADB-free E-Ink device probing.
- **Server-Side E-Ink Offload (`eink_offload_v1`, `pipeline_rev: 2`) & Retired Web `/eink`**: Legacy server-rendered web `/eink` has been retired to a pure B&W zero-JS bilingual static client guide page while preserving `/api/v1/eink/probe` and the `< 900 KiB` streaming server offload engine (scale-adaptive anti-moiré, 6 kernels, `Floyd-Steinberg` / `Atkinson` / `Bayer` 16-level grayscale dithering, and `einkimg-v2` cache isolation).
- **Official KOReader Plugin (`mangaalpha.koplugin`)**: Native pure B&W E-Ink client with unified settings/drawer UI aligned with Android E-Ink, built-in Chinese/English UI switching, `pipeline_rev: 2` offload controls with automatic legacy server blur prevention, and server/hardware dithering mutual exclusion.
- **Kobo Wireless Sync, OPDS & Komga Ecosystem**: Per-user Kobo wireless sync (19 device presets, pure-Go `EPUB3FL` KePub sliding-window pre-conversion, anti-moiré & 16-level dithering, `/kobo-send` upload), standard Komga REST + SSE for **Koharia (Android)**, **Mihon (Android)**, and **KMReader (iOS / macOS)**, plus **OPDS v1.2 / OPDS-PSE** (`/opds/v1.2/catalog` and `/api/opds/v1.2`).

### 5. Multi-Source Offline Metadata, `EhTagTranslation`, RBAC & AI Agent API
- **Declarative Metadata Market & Sidecar Indexing**: Subscribe to `mangaalpha-repo-v1` (`repo.json`) repositories or import local SQLite databases (`.zst` / `.gz` / `.zip`) into read-only FTS5 + SHA-1 Sidecar indexes (`mangaalpha_meta_v1/v2`, `gallery_v1`), configure per-library fallback chains, parse/export `ComicInfo.xml` in constant memory, export existing libraries as top-priority offline sources, and fall back to community sanitized mapping packs (`mangaalpha_mapping_v1`).
- **Bangumi Offline Archive + Live Auth Search & Progress Tracking**: One-click offline snapshot (defaulting to the Chinese-synopsis mirror [`xJogger/bangumi-archive-zh`](https://github.com/xJogger/bangumi-archive-zh) or upstream `bangumi/Archive`), live `api.bgm.tv/v0` binding, OAuth/PAT NSFW search & one-way volume/episode progress tracking, and a dedicated metadata proxy isolated from storage traffic.
- **`EhTagTranslation` Artist & Group Japanese Resolution (Zero Bangumi Intrusion)**: Automatically translates `artist:` and `group:` romaji tags from external `gallery_v1` sources via `TagDictionary` into Japanese/original names (falling back safely to `[Group (Artist)]` extraction from `title_jpn`), with an admin in-place refresh action strictly gated away from Bangumi-matched series (`bgm_subject_id > 0`), higher-priority sources, and locked fields.
- **Four-Tier Cover Policy, NSFW Isolation, Multi-User RBAC & Agent API**: Clear cover priority (`Custom Upload > Item Override > Library Policy [local_first/metadata_first] > Global Default`), strict per-user library/NSFW isolation (`argon2id`, Session Cookie, Basic, Bearer, `X-API-Key`), SHA-256 verified self-updates (with automatic fallback to the `dl.malpha.cc` accelerated mirror enforced by compiled-in `Ed25519` `SHA256SUMS.sig` signature & exact tag verification), sanitized diagnostics & Official Feedback Center ([malpha.cc/feedback](https://malpha.cc/feedback)), and admin `/api/agent/v1` governance + debounced `POST /api/agent/v1/ingest/notify`.

---

## Not Supported

- Solid RAR, split/multi-volume RAR, and 7z archives (non-solid encrypted ZIP / RAR4 / RAR5 are supported with password entry and folder-level password reuse)
- Open-password-locked PDFs, DRM-protected EPUBs (Adobe ADEPT / Readium LCP / FairPlay), and `.mobi` / `.azw3` files; reflowable text EPUBs are not rendered in the manga reader (supported for indexing, metadata, direct download, and passthrough Kobo sync)
- Uploading, deleting, moving, or renaming source files on your disk or cloud drives (all storage sources remain strictly read-only)
- Public self-registration (accounts are provisioned and scoped by the administrator)
- Silent full-archive downloads when an upstream drive or WebDAV server does not support HTTP `Range` (returns `501 RANGE_NOT_SUPPORTED`)

---

## Quick Start

**Launch → Initialize Admin → Add Storage & Library → Scan → Read**

### Option 1: Docker Compose (Recommended)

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

Or with `docker run` (pinning a specific release tag such as `v4.10.0` is recommended for production):

```bash
docker run -d \
  --name mangaalpha \
  --restart unless-stopped \
  -p 25600:25600 \
  -v mangaalpha-data:/data \
  -v /path/to/manga:/manga:ro \
  -e TZ=Asia/Shanghai \
  xjogger/mangaalpha:v4.10.0
```

> Official multi-arch (`linux/amd64`, `linux/arm64`) images are published to `xjogger/mangaalpha` (since `v3.8.0`) and mirrored identically to legacy `blacktal/fake-komga-115`. Open `http://<host>:25600/` to initialize the administrator account (or pre-seed `FK115_ADMIN_USERNAME` / `FK115_ADMIN_PASSWORD` for headless deployments).

### Option 2: Standalone Binary (Windows / Linux / macOS)

- **Windows**: Download `_windows_amd64.zip` (e.g., `mangaalpha_v4.10.0_windows_amd64.zip`) from [GitHub Releases](https://github.com/xJogger/MangaAlpha/releases/latest) or the official accelerated mirror `dl.malpha.cc` (check the latest manifest [`SHA256SUMS`](https://dl.malpha.cc/releases/latest/SHA256SUMS) and offline `Ed25519` signature [`SHA256SUMS.sig`](https://dl.malpha.cc/releases/latest/SHA256SUMS.sig), then download the exact filename from `https://dl.malpha.cc/releases/latest/<filename>`), extract, and run `mangaalpha.exe` (runs in the system tray and opens `http://127.0.0.1:25600/`; pass `--no-tray` for headless/service mode). Fresh installs default to a portable `data` folder next to `mangaalpha.exe` (falling back to `%LOCALAPPDATA%\fake-komga-115\data` if unwritable).
- **Linux / macOS**:

```bash
chmod +x mangaalpha
./mangaalpha
```

### Option 3: Official Android APKs

Download signed APKs from the official accelerated mirror ([`mangaalpha-arm64.apk`](https://dl.malpha.cc/releases/latest/mangaalpha-arm64.apk) · [`mangaalpha-eink.apk`](https://dl.malpha.cc/releases/latest/mangaalpha-eink.apk)) or [GitHub Releases](https://github.com/xJogger/MangaAlpha/releases/latest):
- **`mangaalpha-arm64.apk`** — Standard edition (Android 8.0+ ARM64 phones/tablets; remote WebView + embedded local server + built-in native E-Ink Mode).
- **`mangaalpha-eink.apk`** — Standalone E-Ink edition (Android 6.0+, `arm64-v8a` & `armeabi-v7a`; zero WebView, zero embedded Go, zero `.mabm` weights).

> `dl.malpha.cc` mirrors official server installers, dual signed APKs, and the official KOReader plugin ([`mangaalpha.koplugin.zip`](https://dl.malpha.cc/koplugin/latest/mangaalpha.koplugin.zip)) only (never third-party community offline databases), accompanied by `SHA256SUMS` and `Ed25519`-signed `SHA256SUMS.sig` verifiable offline via `cmd/releasesign verify`.

See [docs/ANDROID.md](docs/ANDROID.md) for full details.

### Option 4: Build from Source

Requires Go 1.26+, Node.js 24+, Python 3, and `pnpm` (or `corepack`):

```bash
git clone https://github.com/xJogger/MangaAlpha.git
cd MangaAlpha
make build
./mangaalpha
```

### CLI Flags & Environment Variables

| Flag | Environment Variable | Default | Description |
| --- | --- | --- | --- |
| `--host` | `FK115_HOST` | `0.0.0.0` | HTTP bind address |
| `--port` | `FK115_PORT` | `25600` | HTTP listen port |
| `--data-dir` | `FK115_DATA_DIR` | Windows: `<exeDir>\data` (fallback `%LOCALAPPDATA%\fake-komga-115\data`)<br>Linux / macOS: `./data`<br>Docker: `/data` | SQLite databases, offline indexes, covers, and caches |
| `--open-browser` | `FK115_OPEN_BROWSER` | Windows: `true` / Others: `false` | Open browser automatically on startup |
| `--no-tray` | `FK115_NO_TRAY` | `false` | Windows only: run without system tray icon |
| `--trusted-proxies` | `FK115_TRUSTED_PROXIES` | Loopback & private subnets | Comma-separated proxy IPs/CIDRs or presets (e.g. `default,cloudflare`; `none` to disable) |
| `--version` | — | — | Print version and exit |

> Additional environment variables: `FK115_ADMIN_USERNAME` / `FK115_ADMIN_PASSWORD` (first-boot admin provisioning) and `FK115_MODE=watch-agent` (lightweight remote file watcher). See [docs/REVERSE_PROXY.md](docs/REVERSE_PROXY.md) for HTTPS reverse proxy setup.

---

## Storage, Metadata & Client Setup Tips

### Configuring Storage Sources
1. **Local Disk / SMB Shares**: No account setup required. On Linux, mount NAS shares via `cifs` (e.g., `/share/manga`); on Windows, use mapped drive letters (`Z:\Manga`) or UNC paths (`\\nas\manga`).
2. **115 Cloud Drive**: Obtain OAuth2 tokens via the [OpenList Auth Tool](https://api.oplist.org/) (with OpenList parameters enabled), paste `Refresh Token` (and optional `Access Token`) under **Admin → Storage → 115 Open API Token**, then add and scan libraries. Never share tokens publicly.
3. **WebDAV (CloudDrive2 / OpenList / NAS)**: Typical defaults are `http://<host>:19798/dav` for CloudDrive2 and `http://<host>:5244/dav` for OpenList; set the WebDAV account rate limit to `2–4 req/s` when backing onto cloud drives.
4. **Google Drive**: Under **Admin → Storage**, add a Google Drive account using either your own Google Cloud `client_id` / `client_secret` web OAuth flow (`drive.readonly` scope) or by pasting the Token JSON produced by `rclone authorize "drive"`.
5. **Universal `Rclone Crypt` Decryption**: In the **Create / Edit Library** modal of any physical source (Local/SMB, 115, WebDAV, or Google Drive), expand **Transparent Decryption (Rclone / OpenList Crypt)**, provide the password (and optional salt; supports plaintext, `rclone obscure`, and OpenList `___Obfuscated___`), and select the matching filename encoding (`base32` for standard rclone, `base64` for OpenList Crypt, or `base32768`). Encrypted and unencrypted libraries can be combined freely inside any union library.

### Connecting Clients & AI Agents
- **Official Android Clients**: Install `mangaalpha-arm64.apk` on phones/tablets (supports web bookshelf, embedded local server, and built-in native E-Ink Mode) or `mangaalpha-eink.apk` on open Android E-Ink tablets (zero WebView / zero Go / zero `.mabm`). [Releases](https://github.com/xJogger/MangaAlpha/releases/latest) · [Android Guide](docs/ANDROID.md)
- **Third-Party Komga Clients**: Point **Koharia (Android)**, **Mihon (Android, Komga extension)**, or **KMReader (iOS / macOS)** to `http://<server-ip>:25600` with your username/password or personal API key. [Koharia](https://github.com/Mister-album/Koharia) · [Mihon](https://mihon.app/)
- **Kobo E-Readers**: Add a Kobo device under **Account (`/account#kobo`)** and place the generated sync endpoint in `[OneStoreServices]` `api_endpoint` to sync `koboSync` collections/readlists and `/kobo-send` uploads.
- **KOReader**: Use the official **`mangaalpha.koplugin`** for native browsing, bilingual UI, and `eink_offload_v1` (`pipeline_rev: 2`) server offload, or connect OPDS clients to `/api/opds/v1.2` or `/opds/v1.2/catalog` (OPDS-PSE). [KOReader](https://koreader.rocks/) · [`opdsforcomic.koplugin`](https://github.com/hugo1120/opdsforcomic.koplugin/releases)
- **AI Agent API**: Send `Authorization: Bearer <API_KEY>` to `GET /api/agent/v1/manifest` for library governance or `POST /api/agent/v1/ingest/notify` for debounced path-level incremental refreshes. See [docs/AGENT_API.md](docs/AGENT_API.md).

---

## Architecture & Documentation

- **Official Website & Documentation Hub**: [https://malpha.cc](https://malpha.cc) (English & Chinese manuals)
- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) — System architecture, authentication, streaming readers, metadata center, and built-in reader design
- [docs/ANDROID.md](docs/ANDROID.md) — Official dual-flavor Android clients, native reader, E-Ink mode, SAF, LAN server, and builds
- [docs/METADATA_SOURCES.md](docs/METADATA_SOURCES.md) — Declarative metadata market (`repo.json`), offline Sidecar spec, tag dictionaries, mapping packs, and SSRF protection
- [docs/AGENT_API.md](docs/AGENT_API.md) — AI Agent governance API (`/api/agent/v1`) and incremental ingest notifications
- [docs/REVERSE_PROXY.md](docs/REVERSE_PROXY.md) — Production security checklist and Caddy / Nginx / NPM / Cloudflare Tunnel examples
- [docs/INVARIANTS.md](docs/INVARIANTS.md) — Cross-layer architectural invariants ledger and automated guard tests
- [docs/RELEASING.md](docs/RELEASING.md) — Release verification, performance benchmarking, and multi-arch Docker promotion workflow
- [scripts/perf/README.md](scripts/perf/README.md) — Synthetic 500k-volume three-layer performance regression suite
- [CONTRIBUTING.md](CONTRIBUTING.md) · [AGENTS.md](AGENTS.md) · [SECURITY.md](SECURITY.md)

---

## Acknowledgements

MangaAlpha builds upon many outstanding open-source projects and communities:

- **[Suwayomi / Suwayomi-WebUI](https://github.com/Suwayomi/Suwayomi-WebUI)** (MPL-2.0) — Built-in web reader (`/reader/*`) upstream foundation
- **[Komga](https://komga.org/) ([@gotson](https://github.com/gotson))** — Digital comic library domain model and REST API ecosystem
- **[Bangumi](https://bgm.tv/) & [`bangumi/Archive`](https://github.com/bangumi/Archive)** — Community ACGN metadata archive and Open API
- **[rclone](https://rclone.org/)** (MIT) — Pure-Go `backend/crypt` and `backend/drive` foundations for universal read-only decryption and Google Drive `ListR` scanning
- **[EhTagTranslation/Database](https://github.com/EhTagTranslation/Database)** — Community tag, artist, and circle translation dictionary
- **[OpenList](https://github.com/OpenListTeam/OpenList) & [`OpenListTeam/115-sdk-go`](https://github.com/OpenListTeam/115-sdk-go)** — 115 Open API Go SDK and OAuth tooling
- **[CloudDrive2](https://www.clouddrive2.com/)** — High-performance cloud drive mounting and WebDAV support
- **[Mihon](https://github.com/mihonapp/mihon)** (`v0.21.3`), **[ImageDecoder](https://github.com/mihonapp/image-decoder)**, and **[Subsampling Scale Image View](https://github.com/tachiyomiorg/subsampling-scale-image-view)** (Apache-2.0) — Android native Compose reader foundation ([notices](docs/licenses/android-reader/))
- **[Koharia](https://github.com/Mister-album/Koharia)**, **[KOReader](https://koreader.rocks/)**, and **[`opdsforcomic.koplugin`](https://github.com/hugo1120/opdsforcomic.koplugin)** — Cross-platform client & E-Ink reading ecosystem
- **Pure-Go & Rendering Libraries**: [`modernc.org/sqlite`](https://gitlab.com/cznic/sqlite), [`klauspost/compress`](https://github.com/klauspost/compress), [`nwaples/rardecode`](https://github.com/nwaples/rardecode), [`go-chi/chi`](https://github.com/go-chi/chi), [go-pdfium](https://github.com/klippa-app/go-pdfium) / [wazero](https://github.com/tetratelabs/wazero) / [PDFium](https://pdfium.googlesource.com/pdfium/) ([notices](docs/licenses/pdf/)), [LXGW WenKai](https://github.com/lxgw/LxgwWenKai) (SIL OFL 1.1), and [OpenCC](https://github.com/BYVoid/OpenCC) (Apache-2.0)
- **Speech-Bubble Segmentation Model Academic Acknowledgements**: Dual-tier `BubbleMicroUNet v4` (Web `v4-Web-Fast` `1.03 MiB` / Android Standard `v4-App-Pro` `2.19 MiB` / E-Ink Edition `0 B`; independently trained W8A32 weights with zero dataset images redistributed) acknowledges **`Manga109-s`** (Aizawa-Yamasaki-Matsui Lab, The University of Tokyo) and **`MS92 / MangaSegmentation`** (`"Copyrighted by Minshan Xie"`, CVPR 2025). See [docs/licenses/BUBBLE_MODEL_DATASETS.md](docs/licenses/BUBBLE_MODEL_DATASETS.md).

<p align="center">
  <img src="docs/images/mangaalpha-stamp.png" alt="MangaAlpha Stamp" width="96">
</p>

---

## License

- Core server, built-in bookshelf, and admin UI: [MIT License](LICENSE).
- Built-in web reader (`web/reader/` and `/reader/*` bundle) adapted from [Suwayomi-WebUI](https://github.com/Suwayomi/Suwayomi-WebUI): [Mozilla Public License 2.0 (MPL-2.0)](web/reader/LICENSE).
- Android native reader components adapted from Mihon `v0.21.3`, ImageDecoder, and Subsampling Scale Image View: [Apache License 2.0](docs/licenses/android-reader/).
- Embedded major-version codename font subset (`internal/httpserver/static/ui/codename-subset.woff2`): [SIL Open Font License 1.1](internal/httpserver/static/ui/LICENSE-LXGW-WenKai-OFL.txt).
- CJK variant folding table (`internal/cjk/table_data.go`) generated from [OpenCC](https://github.com/BYVoid/OpenCC): Apache License 2.0.
- Speech-bubble segmentation weights (`web/reader/public/models/bubble_micro_unet_v2.mabm`): independently trained parameter weights only, zero dataset redistribution; see [docs/licenses/BUBBLE_MODEL_DATASETS.md](docs/licenses/BUBBLE_MODEL_DATASETS.md).
