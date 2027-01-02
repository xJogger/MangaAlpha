<!-- GENERATED FROM tests/contracts/error_codes/error_codes.json BY scripts/sync-error-codes.py --write. DO NOT EDIT DIRECTLY. -->
# Machine Error Codes Registry

This document is the canonical registry of MangaAlpha machine-readable error codes across HTTP API responses (`error` / `code` JSON fields) and structured diagnostics (`diagnostics.Event.Code`).

## Governance & Tombstone Rules

1. **Single Source of Truth**: Edit `tests/contracts/error_codes/error_codes.json` and run `python3 scripts/sync-error-codes.py --write` to regenerate this document.
2. **Format**: Every machine error code MUST be uppercase ASCII snake-case matching `^[A-Z][A-Z0-9_]{1,63}$`.
3. **Uniqueness**: Each code may appear only once across the entire registry.
4. **Tombstone Immutability (Never Reuse)**: When an error code is deprecated or removed from production source, move its row from **Active Error Codes** to **Retired Error Codes (Tombstones)** with the retirement reason and replacement code. Retired codes are permanently reserved and MUST NEVER be reused.
5. **Automated Gate**: `internal/diagnostics/errorcodes_gate_test.go` (`TestErrorCodesRegistryGate`) enforces bidirectional alignment between production source code under `internal/` and `cmd/`, `tests/contracts/error_codes/error_codes.json`, and this rendered document.

## Active Error Codes

| Code | Layer | HTTP / Scope | Description |
| --- | --- | --- | --- |
| `ADMIN_ONLY_LIBRARY_FORBIDDEN` | `httpserver` | 400 | Admin-only remote mount libraries (remote_ma) cannot be assigned to non-admin users. |
| `ADMIN_REQUIRED` | `app` | diagnostics / internal | Machine-readable API or subsystem error code. |
| `AGENT_AUTH_CREATE_FAILED` | `httpserver` | 500 | Machine-readable API or subsystem error code. |
| `ALREADY_CLAIMED` | `httpserver` | 400, 409 | Primary administrator setup has already completed and is permanently closed. |
| `ALREADY_HANDLED` | `httpserver` | 409 | Machine-readable API or subsystem error code. |
| `ALREADY_RUNNING` | `httpserver` | 409 | A library virtual-chapters batch parse job is already running for the target library. |
| `APPROVE_CONFLICT` | `httpserver` | 409 | Machine-readable API or subsystem error code. |
| `ARCHIVE_PASSWORD_INVALID` | `httpserver` | 422, 423 | Provided or remembered archive password failed verification. |
| `ARCHIVE_PASSWORD_REQUIRED` | `httpserver` | 422 | Encrypted ZIP/RAR archive requires a password to unlock. |
| `ARCHIVE_UNAVAILABLE` | `httpserver` | 503 | Archive service is not initialized or unavailable for archive inspection. |
| `ARCHIVE_UPDATE_ACTIVE` | `httpserver` | 409 | Machine-readable API or subsystem error code. |
| `AUTH_FAILED` | `diagnostics, webdav` | diagnostics / internal | Machine-readable API or subsystem error code. |
| `BANGUMI_BIND_FAILED` | `httpserver` | 502 | Bangumi metadata search, binding, scrape, or archive operation error. |
| `BANGUMI_CONFIG_FAILED` | `httpserver` | 500 | Bangumi metadata search, binding, scrape, or archive operation error. |
| `BANGUMI_NSFW_CONFLICT` | `httpserver` | 409 | Requested Bangumi binding or metadata change conflicts with NSFW lock or policy. |
| `BANGUMI_RELATIONS_UNAVAILABLE` | `httpserver` | 502 | Bangumi metadata search, binding, scrape, or archive operation error. |
| `BANGUMI_SCRAPE_CONFLICT` | `httpserver` | diagnostics / internal | Bangumi metadata search, binding, scrape, or archive operation error. |
| `BANGUMI_SCRAPE_FAILED` | `httpserver` | 502 | Bangumi metadata search, binding, scrape, or archive operation error. |
| `BANGUMI_SEARCH_FAILED` | `httpserver` | 502 | Bangumi metadata search, binding, scrape, or archive operation error. |
| `BANGUMI_SERIES_CHANGED` | `httpserver` | 409 | Bangumi metadata search, binding, scrape, or archive operation error. |
| `BANGUMI_SERIES_UNBOUND` | `httpserver` | 409 | Bangumi metadata search, binding, scrape, or archive operation error. |
| `BANGUMI_SUBJECT_UNVERIFIED` | `httpserver` | 502 | Bangumi metadata search, binding, scrape, or archive operation error. |
| `BANGUMI_UNAVAILABLE` | `httpserver` | 503 | Bangumi metadata search, binding, scrape, or archive operation error. |
| `BATCH_SERVICE_UNAVAILABLE` | `httpserver` | 503 | Virtual chapters batch parser service is not initialized. |
| `BATCH_TOO_LARGE` | `httpserver` | 400 | Machine-readable API or subsystem error code. |
| `BOOK_COVER_ERROR` | `httpserver` | 500 | Machine-readable API or subsystem error code. |
| `CACHE_CLEAR_FAILED` | `httpserver` | 500 | Machine-readable API or subsystem error code. |
| `CACHE_LIMIT_FAILED` | `httpserver` | 500 | Machine-readable API or subsystem error code. |
| `CANCELED` | `diagnostics, feedback` | diagnostics / internal | Machine-readable API or subsystem error code. |
| `CANNOT_MODIFY_ADMIN` | `httpserver` | 400 | Machine-readable API or subsystem error code. |
| `CD2_TEST_FAILED` | `httpserver` | 502 | CloudDrive2 watch subscriber configuration or connectivity error. |
| `CELLULAR_CONFIRM_REQUIRED` | `httpserver` | 409 | Large remote/background transfer requires explicit cellular-network confirmation. |
| `CHECKSUM_MISMATCH` | `diagnostics` | diagnostics / internal | Sanitized diagnostic error classification code emitted by diagnostics.ClassifyError. |
| `COMICINFO_REFRESH_FAILED` | `httpserver` | 502 | Machine-readable API or subsystem error code. |
| `CONN_REFUSED` | `diagnostics` | diagnostics / internal | Sanitized diagnostic error classification code emitted by diagnostics.ClassifyError. |
| `CONN_RESET` | `diagnostics` | diagnostics / internal | Sanitized diagnostic error classification code emitted by diagnostics.ClassifyError. |
| `COVER_JOBS_UNAVAILABLE` | `httpserver` | 503 | Machine-readable API or subsystem error code. |
| `COVER_JOB_START_FAILED` | `httpserver` | diagnostics / internal | Machine-readable API or subsystem error code. |
| `COVER_TOO_LARGE` | `httpserver` | 413 | Machine-readable API or subsystem error code. |
| `COVER_WAIT_TIMEOUT` | `thumbnail` | diagnostics / internal | Cold cover foreground generation exceeded wait budget; client should retry. |
| `CRYPT_NOT_DIRECTLY_INGESTIBLE` | `httpserver` | 400 | Encrypted libraries do not support incremental path ingest; trigger a full library scan instead. |
| `CRYPT_UNSUPPORTED_PROVIDER` | `httpserver` | 400 | Rclone Crypt is only supported on physical archive libraries, not virtual remote mount libraries. |
| `CSRF_REJECTED` | `httpserver` | 403 | Cross-origin browser write request failed same-origin CSRF verification. |
| `DATABASE_ERROR` | `httpserver` | 500 | Machine-readable API or subsystem error code. |
| `DB_ERROR` | `diagnostics` | diagnostics / internal | Sanitized diagnostic error classification code emitted by diagnostics.ClassifyError. |
| `DB_UNAVAILABLE` | `httpserver` | 503 | Machine-readable API or subsystem error code. |
| `DIAGNOSTICS_CLEAR_FAILED` | `httpserver` | 500 | Machine-readable API or subsystem error code. |
| `DIAGNOSTICS_UNAVAILABLE` | `httpserver` | 503 | Machine-readable API or subsystem error code. |
| `DNS_ERROR` | `diagnostics` | diagnostics / internal | Sanitized diagnostic error classification code emitted by diagnostics.ClassifyError. |
| `DUPLICATE_NAME` | `httpserver` | 400 | Machine-readable API or subsystem error code. |
| `DUPLICATE_USERNAME` | `httpserver` | 409 | Machine-readable API or subsystem error code. |
| `EINK_PROBE_SAVE_FAILED` | `httpserver` | 500 | Machine-readable API or subsystem error code. |
| `EMPTY_ARCHIVE` | `httpserver` | 422 | Machine-readable API or subsystem error code. |
| `EMPTY_BATCH` | `httpserver` | 400 | Machine-readable API or subsystem error code. |
| `EMPTY_DIAGNOSTICS` | `httpserver` | diagnostics / internal | Machine-readable API or subsystem error code. |
| `EMPTY_OAUTH_CODE` | `httpserver` | 400 | Machine-readable API or subsystem error code. |
| `EMPTY_PASSWORD` | `httpserver` | 400 | Machine-readable API or subsystem error code. |
| `ENCRYPTED_ARCHIVE` | `archive, diagnostics` | diagnostics / internal | Machine-readable API or subsystem error code. |
| `EPUB_DRM_UNSUPPORTED` | `archive, httpserver` | 422 | EPUB archive is DRM-protected and cannot be read online; direct download link returned. |
| `EPUB_REFLOW_UNSUPPORTED` | `archive, httpserver` | 422 | Reflowable text EPUB is not supported in comic page reader; use direct download or Kobo/OPDS. |
| `ERROR` | `diagnostics` | diagnostics / internal | Sanitized diagnostic error classification code emitted by diagnostics.ClassifyError. |
| `EXPORT_IN_PROGRESS` | `httpserver` | 429 | Machine-readable API or subsystem error code. |
| `FEEDBACK_ERROR` | `httpserver` | diagnostics / internal | Official feedback submission or binding operation error. |
| `FEEDBACK_IN_FLIGHT` | `httpserver` | 429 | Official feedback submission or binding operation error. |
| `FEEDBACK_NOT_BOUND` | `httpserver` | diagnostics / internal | Official feedback submission or binding operation error. |
| `FEEDBACK_UNAVAILABLE` | `httpserver` | 503 | Official feedback submission or binding operation error. |
| `FORBIDDEN` | `httpserver` | 403 | Machine-readable API or subsystem error code. |
| `GDRIVE_IN_USE` | `httpserver` | 409 | Google Drive account is referenced by one or more libraries and cannot be deleted. |
| `GDRIVE_LIST_FAILED` | `httpserver` | 502 | Failed to list Google Drive folders; verify account authorization and network proxy settings. |
| `GDRIVE_NOT_AUTHORIZED` | `httpserver` | 400 | Google Drive account has not completed OAuth authorization or token import yet. |
| `GDRIVE_TEST_FAILED` | `httpserver` | 502 | Google Drive connectivity or credential verification failed. |
| `IMAGE_INVALID` | `httpserver` | diagnostics / internal | Machine-readable API or subsystem error code. |
| `IMAGE_TOO_LARGE` | `httpserver` | 413 | Machine-readable API or subsystem error code. |
| `INGEST_FAILED` | `httpserver` | 500 | Machine-readable API or subsystem error code. |
| `INGEST_RECURSIVE_TRUNCATED` | `ingest` | diagnostics / internal | Incremental ingest directory traversal hit MaxRecursiveDirs cap and skipped missing-file deletion. |
| `INGEST_UNAVAILABLE` | `httpserver` | 503 | Machine-readable API or subsystem error code. |
| `INOTIFY_ENOSPC` | `fswatch` | diagnostics / internal | Linux inotify watch limit exhausted; increase fs.inotify.max_user_watches. |
| `INOTIFY_Q_OVERFLOW` | `fswatch` | diagnostics / internal | Linux inotify event queue overflowed; full reconciliation required. |
| `INSUFFICIENT_DISK_SPACE` | `httpserver` | 400 | Machine-readable API or subsystem error code. |
| `INVALID_API_KEY` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_ARCHIVE_SCHEDULE` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_ARCHIVE_SOURCE` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_BANGUMI_SUBJECT` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_BGM_TOKEN` | `httpserver` | 400, 401 | Request parameter, payload, or configuration failed validation. |
| `INVALID_CACHE_TYPE` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_CD2_MAPPING` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_CD2_URL` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_CHUNK_SIZE` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_CLIENT_SETTING` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_CODE` | `httpserver` | diagnostics / internal | Request parameter, payload, or configuration failed validation. |
| `INVALID_COVER` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_COVER_POLICY` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_COVER_SOURCE` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_COVER_URL` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_CREDENTIALS` | `httpserver` | 400, 401 | Request parameter, payload, or configuration failed validation. |
| `INVALID_CRYPT_CONFIG` | `httpserver` | 400 | Rclone Crypt library configuration or obscured password payload failed validation. |
| `INVALID_DEVICE_ID` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_DEVICE_LABEL` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_EPUB` | `archive, httpserver` | 422 | Request parameter, payload, or configuration failed validation. |
| `INVALID_EPUB_MODE` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_EPUB_UPLOAD` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_GDRIVE_ACCOUNT` | `httpserver` | 400 | Selected Google Drive account does not exist or is invalid. |
| `INVALID_GDRIVE_CLIENT` | `httpserver` | 400 | Google Drive OAuth mode requires valid clientId and clientSecret credentials. |
| `INVALID_GDRIVE_NAME` | `httpserver` | 400 | Google Drive account display name is required. |
| `INVALID_GDRIVE_TOKEN` | `httpserver` | 400 | Google Drive OAuth token JSON payload is missing or invalid. |
| `INVALID_JOB_TYPE` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_JSON` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_KOBOPATCH` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_KOBO_DEVICE` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_KOBO_LIST` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_KOBO_RESTORE` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_KOBO_STATE` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_LIBRARY` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_LIMIT` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_LOCAL_PATH` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_METADATA_BINDING` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_METADATA_CONFIG` | `diagnostics, httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_METADATA_FORMAT` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_METADATA_IMAGE` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_METADATA_MANIFEST` | `diagnostics, httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_MULTIPART` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_NAME` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_NSFW_FILTER` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_OAUTH_STATE` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_ONESHOT_BOOK` | `httpserver` | 409 | Request parameter, payload, or configuration failed validation. |
| `INVALID_ONESHOT_OVERRIDE` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_OPERATION` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_ORIGIN` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_PAGE` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_PASSWORD` | `httpserver` | 400, 401 | Request parameter, payload, or configuration failed validation. |
| `INVALID_PATH` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_PDF` | `httpserver` | 422 | Request parameter, payload, or configuration failed validation. |
| `INVALID_POLL_TOKEN` | `httpserver` | 403 | Request parameter, payload, or configuration failed validation. |
| `INVALID_PORT` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_PPROF_DEBUG` | `httpserver` | 400 | Invalid or unsupported debug query parameter for administrator on-demand pprof export. |
| `INVALID_PPROF_PROFILE` | `httpserver` | 400 | Unsupported profile type requested from administrator on-demand pprof export. |
| `INVALID_PROGRESS` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_PROVIDER` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_PROXY_URL` | `diagnostics, feedback, httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_RAR` | `httpserver` | 422 | Request parameter, payload, or configuration failed validation. |
| `INVALID_REMOTE_ACCOUNT` | `httpserver` | 400 | Remote mount upstream account configuration, URL, rate limit, or library provider binding failed validation. |
| `INVALID_REQUEST` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_RESPONSE` | `feedback` | diagnostics / internal | Request parameter, payload, or configuration failed validation. |
| `INVALID_SCAN_SELECTION` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_SCHEDULE` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_SEARCH_CONDITION` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_SETTING` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_SUBJECT` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_SUBJECT_ID` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_SWEEP_PREF` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_TARGET` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_TRACKER_CONFIG` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_UNION_LIBRARY` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_USERNAME` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_WEBDAV_ACCOUNT` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_WEBDAV_NAME` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_WEBDAV_URL` | `httpserver` | 400 | Request parameter, payload, or configuration failed validation. |
| `INVALID_ZIP` | `httpserver` | 422 | Request parameter, payload, or configuration failed validation. |
| `JOB_ALREADY_RUNNING` | `httpserver` | 409 | Machine-readable API or subsystem error code. |
| `KOBO_BOOK_TOO_LARGE` | `httpserver` | 413 | Kobo sync, KePub conversion, device queue, or upload error. |
| `KOBO_CONVERSION_FAILED` | `httpserver` | 422, 503 | Kobo sync, KePub conversion, device queue, or upload error. |
| `KOBO_DOWNLOAD_FAILED` | `httpserver` | 503 | Kobo sync, KePub conversion, device queue, or upload error. |
| `KOBO_QUEUE_FAILED` | `httpserver` | 500 | Kobo sync, KePub conversion, device queue, or upload error. |
| `KOBO_QUEUE_UNAVAILABLE` | `httpserver` | 503 | Kobo sync, KePub conversion, device queue, or upload error. |
| `KOBO_QUOTA_EXCEEDED` | `httpserver` | 413 | Kobo sync, KePub conversion, device queue, or upload error. |
| `KOBO_SYNC_CONFLICT` | `httpserver` | 409 | Kobo sync, KePub conversion, device queue, or upload error. |
| `KOBO_UPLOAD_STORAGE` | `httpserver` | 500 | Kobo sync, KePub conversion, device queue, or upload error. |
| `KOBO_UPLOAD_TOO_LARGE` | `httpserver` | 413 | Kobo sync, KePub conversion, device queue, or upload error. |
| `LIBRARY_EXISTS` | `httpserver` | 409 | Machine-readable API or subsystem error code. |
| `LIBRARY_HIDDEN` | `httpserver` | 409 | Machine-readable API or subsystem error code. |
| `LIBRARY_IN_UNION` | `httpserver` | 409 | Physical library belongs to a union library and cannot be removed until detached. |
| `LOCAL_BROWSE_FAILED` | `httpserver` | 400 | Machine-readable API or subsystem error code. |
| `METADATA_BUSY` | `httpserver` | 409 | External metadata repository, source, or scrape operation error. |
| `METADATA_FAILED` | `httpserver` | 500 | External metadata repository, source, or scrape operation error. |
| `METADATA_SSRF_BLOCKED` | `httpserver` | 400 | External metadata repository or source URL blocked by SSRF policy. |
| `METADATA_UNAVAILABLE` | `httpserver` | 503 | External metadata repository, source, or scrape operation error. |
| `METADATA_UPSTREAM_FAILED` | `httpserver` | 502 | External metadata repository, source, or scrape operation error. |
| `METHOD_NOT_ALLOWED` | `httpserver` | 405 | Machine-readable API or subsystem error code. |
| `MISSING_POLL_TOKEN` | `httpserver` | 401 | Machine-readable API or subsystem error code. |
| `MOUNT_FORBIDDEN` | `httpserver` | 403 | User lacks can_mount authorization for the target library or library cannot be exported as a mount target. |
| `MOUNT_INVALID_CURSOR` | `httpserver` | 400 | Remote mount snapshot cursor parameter is malformed. |
| `MULTI_VOLUME_RAR_NOT_SUPPORTED` | `httpserver` | 422 | Multi-volume RAR archive is unsupported for streaming page reads. |
| `NOT_EPUB` | `httpserver` | 400 | Machine-readable API or subsystem error code. |
| `NOT_FOUND` | `diagnostics, httpserver, webdav` | 404 | Machine-readable API or subsystem error code. |
| `NOT_RUNNING` | `httpserver` | 404 | Machine-readable API or subsystem error code. |
| `NOT_UNION_LIBRARY` | `httpserver` | 400 | Machine-readable API or subsystem error code. |
| `NO_MATCHED_TARGET` | `httpserver` | 404 | Machine-readable API or subsystem error code. |
| `NO_READY_METADATA_SOURCES` | `httpserver` | 400 | Machine-readable API or subsystem error code. |
| `NO_UPDATE_AVAILABLE` | `httpserver` | 400 | Machine-readable API or subsystem error code. |
| `NSFW_BLOCKED` | `httpserver` | 422 | Machine-readable API or subsystem error code. |
| `NSFW_NOT_ALLOWED` | `httpserver` | 403 | Machine-readable API or subsystem error code. |
| `OAUTH_CONFIG_ERROR` | `httpserver` | 400 | OAuth authorization, state verification, or token exchange error. |
| `OAUTH_EXCHANGE_FAILED` | `httpserver` | diagnostics / internal | OAuth authorization, state verification, or token exchange error. |
| `OAUTH_REFRESH_FAILED` | `httpserver` | diagnostics / internal | OAuth authorization, state verification, or token exchange error. |
| `OAUTH_STATE_FAILED` | `httpserver` | 500 | OAuth authorization, state verification, or token exchange error. |
| `OAUTH_STATE_MISMATCH` | `httpserver` | 403 | OAuth authorization, state verification, or token exchange error. |
| `ONEONEFIVE_AUTH_FAILED` | `httpserver` | 502 | 115 cloud storage authentication or directory listing error. |
| `ONEONEFIVE_LIST_FAILED` | `httpserver` | 502 | 115 cloud storage authentication or directory listing error. |
| `PAGE_TOO_LARGE` | `httpserver` | 413 | Machine-readable API or subsystem error code. |
| `PASSWORD_REQUIRED` | `httpserver` | 400 | Machine-readable API or subsystem error code. |
| `PATH_OUTSIDE_LIBRARY` | `httpserver` | 400 | Machine-readable API or subsystem error code. |
| `PAYLOAD_TOO_LARGE` | `httpserver` | 413 | Machine-readable API or subsystem error code. |
| `PDF_ERROR` | `archive` | diagnostics / internal | Machine-readable API or subsystem error code. |
| `PDF_PASSWORD_NOT_SUPPORTED` | `httpserver` | 422 | Password-protected PDF archive is not supported for online reading. |
| `PIPELINE_ACTIVE` | `httpserver` | 409 | Library pipeline scheduling or execution error. |
| `PIPELINE_START_FAILED` | `httpserver` | 409 | Library pipeline scheduling or execution error. |
| `PIPELINE_UNAVAILABLE` | `httpserver` | 503 | Library pipeline scheduling or execution error. |
| `PORT_IN_USE` | `httpserver` | 409 | HTTP listen port validation or hot-switch error. |
| `PORT_MANAGED` | `httpserver` | 409 | HTTP listen port validation or hot-switch error. |
| `PORT_SWITCH_FAILED` | `httpserver` | 500 | HTTP listen port validation or hot-switch error. |
| `PORT_SWITCH_UNAVAILABLE` | `httpserver` | 503 | HTTP listen port validation or hot-switch error. |
| `PPROF_CAPTURE_FAILED` | `httpserver` | 500 | Failed to capture or sanitize an administrator on-demand pprof snapshot. |
| `PPROF_CAPTURE_IN_PROGRESS` | `httpserver` | 429 | Another administrator on-demand pprof snapshot capture is already running. |
| `PPROF_UNAVAILABLE` | `httpserver` | 500 | Requested runtime pprof profile is unavailable in the current runtime. |
| `PROGRESS_CONFLICT` | `httpserver` | 409 | A newer reading progression timestamp already exists for this book. |
| `QUEUE_FULL` | `httpserver` | 429 | Machine-readable API or subsystem error code. |
| `RANGE_ERROR` | `diagnostics` | diagnostics / internal | Sanitized diagnostic error classification code emitted by diagnostics.ClassifyError. |
| `RANGE_NOT_SUPPORTED` | `httpserver, webdav` | 501 | Upstream storage server does not support HTTP Range requests required for streaming reads. |
| `RANGE_SHORT_READ` | `webdav` | diagnostics / internal | Machine-readable API or subsystem error code. |
| `RAR_ERROR` | `diagnostics` | diagnostics / internal | Sanitized diagnostic error classification code emitted by diagnostics.ClassifyError. |
| `RATE_LIMITED` | `diagnostics` | diagnostics / internal | Sanitized diagnostic error classification code emitted by diagnostics.ClassifyError. |
| `REJECT_FAILED` | `httpserver` | 409 | Machine-readable API or subsystem error code. |
| `REMOTE_ACCOUNT_IN_USE` | `httpserver` | 409 | Remote mount account is referenced by one or more libraries and cannot be deleted. |
| `REMOTE_MOUNT_CYCLE_DETECTED` | `httpserver` | 400 | Remote mount chain detected a cycle or exceeded the maximum 3-hop depth limit. |
| `REMOTE_MOUNT_DISABLED` | `httpserver` | 403 | Downstream remote mount export is disabled by server setting allow_downstream_mount. |
| `REMOTE_MOUNT_REGROUP_UNSUPPORTED` | `httpserver` | 400 | One-Shot directory regrouping is not supported for virtual remote mount libraries. |
| `REMOTE_READ_FAILED` | `httpserver` | 502 | Machine-readable API or subsystem error code. |
| `REMOTE_SELF_MOUNT_LOOP` | `httpserver` | 400 | Upstream MangaAlpha instance identity matches the local instance; self-mounting is forbidden. |
| `REMOTE_TEST_FAILED` | `httpserver` | 502 | Remote mount upstream connectivity or authentication probe failed. |
| `REMOTE_TRAFFIC_CONFIRM_REQUIRED` | `httpserver` | 409 | Batch archive header parsing on a remote/cloud library requires explicit confirmRemoteTraffic=true confirmation. |
| `REQUEST_BUILD_FAILED` | `feedback` | diagnostics / internal | Machine-readable API or subsystem error code. |
| `REQUEST_CANCELED` | `httpserver` | 499 | Machine-readable API or subsystem error code. |
| `REQUEST_TIMEOUT` | `httpserver` | 504 | Machine-readable API or subsystem error code. |
| `REQUEST_TOO_LARGE` | `httpserver` | 413 | Machine-readable API or subsystem error code. |
| `RESPONSE_READ_FAILED` | `feedback` | diagnostics / internal | Machine-readable API or subsystem error code. |
| `RESPONSE_TOO_LARGE` | `feedback` | diagnostics / internal | Machine-readable API or subsystem error code. |
| `SAF_INVALID_FD` | `localfs` | diagnostics / internal | Android SAF document provider returned a negative or invalid file descriptor. |
| `SAF_NON_SEEKABLE` | `diagnostics, localfs` | diagnostics / internal | Android SAF document descriptor does not support random-access seeking. |
| `SCAN_ACTIVE` | `httpserver` | 409 | Library scan scheduling or conflict error. |
| `SCAN_START_FAILED` | `httpserver` | 409 | Library scan scheduling or conflict error. |
| `SEARCH_INDEX_UNAVAILABLE` | `httpserver` | 503 | SQLite FTS5 search index is rebuilding; retry shortly. |
| `SELF_UPDATE_FAILED` | `httpserver` | 500 | Application self-updater state or execution error. |
| `SELF_UPDATE_IN_PROGRESS` | `httpserver` | 409 | Application self-updater state or execution error. |
| `SELF_UPDATE_UNSUPPORTED` | `httpserver` | 400 | Application self-updater state or execution error. |
| `SERVER_SHUTTING_DOWN` | `httpserver` | 503 | Machine-readable API or subsystem error code. |
| `SESSION_ERROR` | `httpserver` | 500 | Machine-readable API or subsystem error code. |
| `SETUP_REQUIRED` | `httpserver` | 401 | Initial primary administrator password has not been claimed yet. |
| `SOLID_RAR` | `diagnostics` | diagnostics / internal | Sanitized diagnostic error classification code emitted by diagnostics.ClassifyError. |
| `SOLID_RAR_NOT_SUPPORTED` | `httpserver` | 422 | Solid RAR archive is unsupported under zero-full-extraction streaming constraints. |
| `SSE_CAPACITY_EXCEEDED` | `httpserver` | 503 | Machine-readable API or subsystem error code. |
| `SSE_UNSUPPORTED` | `httpserver` | 500 | Machine-readable API or subsystem error code. |
| `SSRF_BLOCKED` | `diagnostics, feedback` | diagnostics / internal | Outbound URL blocked by netguard SSRF policy (private, loopback, link-local, or disallowed IP/host). |
| `TIMEOUT` | `diagnostics, feedback` | diagnostics / internal | Machine-readable API or subsystem error code. |
| `TLS_ERROR` | `diagnostics` | diagnostics / internal | Sanitized diagnostic error classification code emitted by diagnostics.ClassifyError. |
| `TOKEN_REQUIRED` | `httpserver` | 400 | Machine-readable API or subsystem error code. |
| `TOO_MANY_IMAGES` | `httpserver` | 400 | Request exceeded configured count or rate limit. |
| `TOO_MANY_ITEMS` | `httpserver` | 400 | Request exceeded configured count or rate limit. |
| `TOO_MANY_PATHS` | `httpserver` | 400 | Request exceeded configured count or rate limit. |
| `TOO_MANY_REQUESTS` | `httpserver` | 429 | Authentication or API rate limit exceeded; honor Retry-After. |
| `TRACKER_NOT_BOUND` | `httpserver` | 400 | Bangumi reading progress tracker synchronization error. |
| `TRACKER_SYNC_FAILED` | `httpserver` | diagnostics / internal | Bangumi reading progress tracker synchronization error. |
| `TRACKER_UNAVAILABLE` | `httpserver` | 400 | Bangumi reading progress tracker synchronization error. |
| `UNAUTHORIZED` | `httpserver` | 401 | Machine-readable API or subsystem error code. |
| `UNION_NOT_DIRECTLY_INGESTIBLE` | `httpserver` | 400 | Incremental ingest targets must resolve to physical libraries rather than union libraries. |
| `UNION_NOT_SCANNABLE` | `httpserver` | 400 | Union libraries cannot be scanned directly; scan member libraries or refresh the union. |
| `UNRELATED_BANGUMI_SUBJECT` | `httpserver` | 400 | Machine-readable API or subsystem error code. |
| `UNSUPPORTED_ARCHIVE` | `httpserver` | 415 | Machine-readable API or subsystem error code. |
| `UNSUPPORTED_LIBRARY` | `httpserver` | 400 | The target library provider does not support local archive virtual-chapter batch parsing. |
| `UNSUPPORTED_MEDIA_TYPE` | `httpserver` | 415 | Machine-readable API or subsystem error code. |
| `UPDATER_UNAVAILABLE` | `httpserver` | 503 | Machine-readable API or subsystem error code. |
| `UPGRADE_FAILED` | `httpserver` | diagnostics / internal | Startup database major upgrade failed and entered maintenance recovery state. |
| `UPGRADE_MAINTENANCE` | `httpserver` | diagnostics / internal | One-time database major-upgrade maintenance gate is active; retry after upgrade completes. |
| `UPLOAD_INCOMPLETE` | `httpserver` | 409 | Chunked or direct file upload validation or storage error. |
| `UPLOAD_OFFSET_MISMATCH` | `httpserver` | 409 | Chunked or direct file upload validation or storage error. |
| `UPLOAD_STORAGE_ERROR` | `httpserver` | 500 | Chunked or direct file upload validation or storage error. |
| `UPLOAD_TOO_LARGE` | `httpserver` | 413 | Chunked or direct file upload validation or storage error. |
| `UPLOAD_TOO_MANY_SESSIONS` | `httpserver` | 429 | Chunked or direct file upload validation or storage error. |
| `USERNAME_CHANGE_FORBIDDEN` | `httpserver` | 403 | Machine-readable API or subsystem error code. |
| `USER_CONTEXT_MISMATCH` | `httpserver` | 409 | Request X-FK115-User-Id header or query user parameter does not match the authenticated user. |
| `VALIDATION_ERROR` | `httpserver` | 400 | Machine-readable API or subsystem error code. |
| `VERSION_MISMATCH` | `httpserver` | 400 | Machine-readable API or subsystem error code. |
| `VIRTUAL_BOOK_NO_ARCHIVE_FILE` | `archive, httpserver` | 400 | Virtual remote mount books do not have an underlying physical archive file stream for physical-only archive operations. |
| `VIRTUAL_CHAPTER_FILE_UNAVAILABLE` | `httpserver` | 409 | Virtual chapters share a parent archive file and cannot be downloaded standalone; download the parent book archive instead. |
| `VIRTUAL_UNLOCK_UNSUPPORTED` | `httpserver` | 400 | Upstream encrypted-archive password proxy unlock is not supported for this virtual library provider. |
| `WATCH_UNSUPPORTED_CRYPT` | `httpserver` | 400 | Realtime directory watching is not supported on Rclone Crypt libraries; use scheduled or manual full scan. |
| `WATCH_UNSUPPORTED_MOUNT` | `httpserver` | 400 | Local directory resides on a network/FUSE mount that does not support reliable local fs watch. |
| `WATCH_UNSUPPORTED_PROVIDER` | `httpserver` | 400 | Local filesystem watch is only supported on local provider libraries. |
| `WEAK_PASSWORD` | `httpserver` | 400 | Machine-readable API or subsystem error code. |
| `WEBDAV_IN_USE` | `httpserver` | 409 | WebDAV account validation, listing, or connectivity error. |
| `WEBDAV_LIST_FAILED` | `httpserver` | 502 | WebDAV account validation, listing, or connectivity error. |
| `WEBDAV_TEST_FAILED` | `httpserver` | 502 | WebDAV account validation, listing, or connectivity error. |
| `WIN_NOTIFY_OVERFLOW` | `fswatch` | diagnostics / internal | Windows ReadDirectoryChangesW notification buffer overflowed. |
| `XML_PARSE_ERROR` | `webdav` | diagnostics / internal | Machine-readable API or subsystem error code. |
| `ZIP_ERROR` | `diagnostics` | diagnostics / internal | Sanitized diagnostic error classification code emitted by diagnostics.ClassifyError. |

## Retired Error Codes (Tombstones)

Retired error codes are permanently sealed here and must never be re-introduced into active code.

| Code | Retired Since | Replacement | Reason |
| --- | --- | --- | --- |
