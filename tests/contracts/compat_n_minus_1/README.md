# Cross-Version `N-1` Compatibility Time Capsule (`compat_n_minus_1`)

This directory freezes sanitized `v4.9` / `v4.10` wire-format snapshots and forward-extended (`v5`) payloads to enforce the **Postel / Cross-Version Compatibility Contract** across MangaAlpha's Go (`internal/remotemount`) and Android (`android/`) clients:

- **Responses — Tolerant Decode (`tolerant_decode`)**:
  - Clients MUST decode legacy `N-1` payloads where newer optional fields are absent or `null`, applying safe defaults without throwing or panicking.
  - Clients MUST silently ignore unknown top-level and nested JSON fields added by future `N+1` servers.
  - Enum parsers MUST safely degrade unknown future wire values to documented defaults (or `null` when optional) instead of crashing.
- **Requests — Strict Emit (`strict_emit`)**:
  - Outgoing client requests MUST emit only documented HTTP paths, query parameters, headers, and JSON body fields.
  - Write endpoints (`PATCH /api/v1/books/{bookId}/read-progress`, `PATCH /api/v1/client-settings/user`) MUST include same-origin `Origin` and `X-FK115-User-Id` headers and omit unknown/dirty fields.
  - `eink=1` offload requests MUST omit `low_bw` and apply capability-gated downgrades for `pipeline_rev < 2` servers.

## Golden Fixtures

| File | Coverage |
| :--- | :--- |
| `shelf_series_and_books_page.golden.json` | `/api/v1/libraries`, `/api/v1/series`, `/admin/api/bookshelf/series`, `/api/v1/series/{seriesId}/books`, continue reading (`v4.10`, `v4.9` minimal, `v5` extended) |
| `book_manifest.golden.json` | `/api/v1/books/{bookId}/pages` and RWPM/Divina `/api/v1/books/{bookId}/manifest` (`v4.10`, `v4.9` minimal, `v5` extended) |
| `read_progress.golden.json` | Read-progress GET/PATCH/DELETE/Beacon DTOs, `X-FK115-Progress-*` headers, and strict outgoing request shapes |
| `eink_offload_rev2.golden.json` | `/admin/api/auth/status` `capabilities.eink_offload_v1` (`pipeline_rev=1`, `2`, `3`), offload & fallback headers |
| `kobo_sync.golden.json` | Kobo `library/sync` (`NewEntitlement`, `ChangedReadingState`, `ChangedEntitlement`) and reading-state payloads |
| `remotemount_snapshot.golden.json` | Remote MangaAlpha `/api/v1/mount/libraries`, `/snapshot`, `/events`, `/pages`, and error envelopes |
| `schema_manifest.json` | Contract metadata, required field paths, and SHA-256 locks for all `*.golden.json` files |

## Update Discipline

1. All fixtures MUST remain 100% synthetic and privacy-free (use RFC 2606 domains such as `https://compat-test.example.com`; never commit real host paths, LAN IPs, tokens, or real library titles).
2. Every JSON file MUST end with a trailing `\n` and keep its SHA-256 digest synchronized in `schema_manifest.json`.
3. Never weaken or remove historical `v4_9_legacy_*` / `v4_10_baseline` cases when adding newer versions; add forward variants additively.
4. Keep existing sibling contracts (`tests/contracts/koplugin_api/*`, `tests/contracts/eink_offload/*`) untouched and passing.
