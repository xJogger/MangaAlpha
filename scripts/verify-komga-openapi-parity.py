#!/usr/bin/env python3
"""Offline Komga OpenAPI v1.30.3 parity gate and compatibility matrix generator.

Pure Python 3.10+ stdlib gate (CH-12 Gate JSON compatible) that:
  1. Loads the offline Komga OpenAPI v1.30.3 path inventory fixture
     (`tests/fixtures/komga-openapi-v1.30.3-paths.json`).
  2. Parses registered chi routes in `internal/httpserver/*.go` (excluding tests)
     starting from `Server.routes()` and recursively expanding sub-routers.
  3. Classifies every OpenAPI (METHOD, path) operation into:
       - `implemented`
       - `deliberately_out_of_scope` (with explicit architectural category & rationale)
       - `unmapped_gap`
  4. Fails with exit code 1 if:
       - any OpenAPI operation is an `unmapped_gap`,
       - any route declared in `EXPECTED_IMPLEMENTED` is missing from Go source,
       - any route declared in `DELIBERATELY_OUT_OF_SCOPE` is actually implemented
         (stale exclusion that must be promoted).
"""

from __future__ import annotations

import argparse
import json
from pathlib import Path
import re
import sys
from typing import Any

TOOL_NAME = "verify-komga-openapi-parity"
SCHEMA_VERSION = 1
DEFAULT_FIXTURE_REL = "tests/fixtures/komga-openapi-v1.30.3-paths.json"

PARAM_RE = re.compile(r"\{[^/}]+\}")
FUNC_ROUTER_RE = re.compile(
    r"func\s+\([^)]*\)\s+(\w+)\s*\([^)]*chi\.Router\)[^{]*\{"
)
FUNC_ROUTES_RE = re.compile(r"func\s+\([^)]*\)\s+routes\s*\([^)]*\)[^{]*\{")
METHOD_RE = re.compile(
    r"\b\w+(?:\.With\([^)]*\))*\.(Get|Post|Put|Patch|Delete|Head)\(\s*\"([^\"]+)\""
)
ROUTE_FN_RE = re.compile(r"\b\w+\.Route\(\s*\"([^\"]+)\"\s*,\s*s\.(\w+)\s*\)")
ROUTE_INLINE_RE = re.compile(r"\b\w+\.Route\(\s*\"([^\"]+)\"\s*,\s*func\([^)]*\)\s*\{")
CALL_SUB_RE = re.compile(r"\bs\.(\w+)\(\s*\w+\s*\)")


def norm_path(path: str) -> str:
    """Normalize chi / OpenAPI `{param}` segments to `{}` for canonical comparison."""
    p = PARAM_RE.sub("{}", path)
    if p != "/" and p.endswith("/"):
        p = p.rstrip("/")
    return p


def strip_go_comments(src: str) -> str:
    """Strip Go `//` and `/* ... */` comments while preserving string/raw literals."""
    out: list[str] = []
    i, n = 0, len(src)
    while i < n:
        ch = src[i]
        nxt = src[i + 1] if i + 1 < n else ""
        if ch == '"':
            out.append(ch)
            i += 1
            while i < n:
                out.append(src[i])
                if src[i] == "\\" and i + 1 < n:
                    out.append(src[i + 1])
                    i += 2
                    continue
                if src[i] == '"':
                    i += 1
                    break
                i += 1
        elif ch == "`":
            out.append(ch)
            i += 1
            while i < n:
                out.append(src[i])
                if src[i] == "`":
                    i += 1
                    break
                i += 1
        elif ch == "'":
            out.append(ch)
            i += 1
            while i < n:
                out.append(src[i])
                if src[i] == "\\" and i + 1 < n:
                    out.append(src[i + 1])
                    i += 2
                    continue
                if src[i] == "'":
                    i += 1
                    break
                i += 1
        elif ch == "/" and nxt == "/":
            i += 2
            while i < n and src[i] != "\n":
                i += 1
        elif ch == "/" and nxt == "*":
            i += 2
            while i + 1 < n and not (src[i] == "*" and src[i + 1] == "/"):
                if src[i] == "\n":
                    out.append("\n")
                i += 1
            i = min(n, i + 2)
        else:
            out.append(ch)
            i += 1
    return "".join(out)


def _extract_braced(text: str, start: int) -> tuple[str, int]:
    """Return substring inside balanced `{ ... }` starting right after `{`."""
    depth = 1
    i, n = start, len(text)
    in_quote = ""
    while i < n and depth > 0:
        ch = text[i]
        if in_quote:
            if in_quote != "`" and ch == "\\" and i + 1 < n:
                i += 2
                continue
            if ch == in_quote:
                in_quote = ""
        else:
            if ch in ('"', "`", "'"):
                in_quote = ch
            elif ch == "{":
                depth += 1
            elif ch == "}":
                depth -= 1
        i += 1
    return text[start : i - 1], i


def extract_go_routes(httpserver_dir: Path) -> dict[tuple[str, str], dict[str, str]]:
    """Return mapping of `(METHOD, norm_path)` -> `{path, file}` from chi registrations."""
    if not httpserver_dir.is_dir():
        raise FileNotFoundError(f"httpserver directory not found: {httpserver_dir}")

    func_bodies: dict[str, tuple[str, str]] = {}
    for go_file in sorted(httpserver_dir.glob("*.go")):
        if go_file.name.endswith("_test.go"):
            continue
        cleaned = strip_go_comments(go_file.read_text(encoding="utf-8"))
        for match in FUNC_ROUTER_RE.finditer(cleaned):
            body, _ = _extract_braced(cleaned, match.end())
            func_bodies[match.group(1)] = (body, go_file.name)
        if go_file.name == "server.go":
            rmatch = FUNC_ROUTES_RE.search(cleaned)
            if rmatch:
                body, _ = _extract_braced(cleaned, rmatch.end())
                func_bodies["routes"] = (body, go_file.name)

    if "routes" not in func_bodies:
        raise RuntimeError("Server.routes() not found in internal/httpserver/server.go")

    discovered: dict[tuple[str, str], dict[str, str]] = {}
    visited_stack: set[tuple[str, str]] = set()

    def walk(prefix: str, body: str, filename: str) -> None:
        masked = list(body)
        for m in ROUTE_INLINE_RE.finditer(body):
            sub_body, end_idx = _extract_braced(body, m.end())
            walk(prefix + m.group(1), sub_body, filename)
            for j in range(m.start(), end_idx):
                masked[j] = " "
        flat = "".join(masked)

        for m in ROUTE_FN_RE.finditer(flat):
            fn = m.group(2)
            sub_prefix = prefix + m.group(1)
            key = (sub_prefix, fn)
            if fn in func_bodies and key not in visited_stack:
                visited_stack.add(key)
                sub_body, sub_file = func_bodies[fn]
                walk(sub_prefix, sub_body, sub_file)
                visited_stack.remove(key)

        for m in CALL_SUB_RE.finditer(flat):
            fn = m.group(1)
            key = (prefix, fn)
            if fn in func_bodies and key not in visited_stack:
                visited_stack.add(key)
                sub_body, sub_file = func_bodies[fn]
                walk(prefix, sub_body, sub_file)
                visited_stack.remove(key)

        for m in METHOD_RE.finditer(flat):
            method = m.group(1).upper()
            raw_path = prefix + m.group(2)
            if raw_path != "/" and raw_path.endswith("/"):
                raw_path = raw_path.rstrip("/")
            key = (method, norm_path(raw_path))
            discovered.setdefault(key, {"path": raw_path, "file": filename})

    root_body, root_file = func_bodies["routes"]
    walk("", root_body, root_file)
    return discovered


# ---------------------------------------------------------------------------
# Authoritative OpenAPI v1.30.3 Parity Classification
# ---------------------------------------------------------------------------

EXPECTED_IMPLEMENTED: frozenset[tuple[str, str]] = frozenset(
    (method, norm_path(path))
    for method, path in [
        # Auth & Session
        ("GET", "/api/logout"),
        ("POST", "/api/logout"),
        ("GET", "/api/v1/claim"),
        ("POST", "/api/v1/claim"),
        ("GET", "/api/v1/login/set-cookie"),
        ("GET", "/api/v1/oauth2/providers"),
        ("GET", "/api/v2/users/me"),
        ("PATCH", "/api/v2/users/me/password"),
        ("GET", "/api/v2/users/me/api-keys"),
        ("POST", "/api/v2/users/me/api-keys"),
        ("DELETE", "/api/v2/users/me/api-keys/{keyId}"),
        # Client Settings
        ("GET", "/api/v1/client-settings/global/list"),
        ("GET", "/api/v1/client-settings/user/list"),
        ("PATCH", "/api/v1/client-settings/user"),
        ("DELETE", "/api/v1/client-settings/user"),
        # Libraries (Read-only Komga catalog surface)
        ("GET", "/api/v1/libraries"),
        ("GET", "/api/v1/libraries/{libraryId}"),
        # Series (Browse, Search, Latest, Alphabetical Groups, Release Dates, Progress, Covers)
        ("GET", "/api/v1/series"),
        ("GET", "/api/v1/series/new"),
        ("GET", "/api/v1/series/updated"),
        ("GET", "/api/v1/series/latest"),
        ("POST", "/api/v1/series/list"),
        ("GET", "/api/v1/series/alphabetical-groups"),
        ("POST", "/api/v1/series/list/alphabetical-groups"),
        ("GET", "/api/v1/series/release-dates"),
        ("GET", "/api/v2/series/release-years"),
        ("GET", "/api/v1/series/{seriesId}"),
        ("GET", "/api/v1/series/{seriesId}/books"),
        ("GET", "/api/v1/series/{seriesId}/collections"),
        ("PATCH", "/api/v1/series/{seriesId}/metadata"),
        ("POST", "/api/v1/series/{seriesId}/read-progress"),
        ("DELETE", "/api/v1/series/{seriesId}/read-progress"),
        ("GET", "/api/v1/series/{seriesId}/thumbnail"),
        ("GET", "/api/v1/series/{seriesId}/thumbnails"),
        ("GET", "/api/v2/series/{seriesId}/read-progress/tachiyomi"),
        ("PUT", "/api/v2/series/{seriesId}/read-progress/tachiyomi"),
        # Books (Browse, Search, On-Deck, Pages, Streaming Download, Progress, R2Progression, Covers)
        ("GET", "/api/v1/books"),
        ("GET", "/api/v1/books/latest"),
        ("GET", "/api/v1/books/ondeck"),
        ("POST", "/api/v1/books/list"),
        ("GET", "/api/v1/books/{bookId}"),
        ("GET", "/api/v1/books/{bookId}/file"),
        ("PATCH", "/api/v1/books/{bookId}/metadata"),
        ("GET", "/api/v1/books/{bookId}/next"),
        ("GET", "/api/v1/books/{bookId}/previous"),
        ("GET", "/api/v1/books/{bookId}/pages"),
        ("GET", "/api/v1/books/{bookId}/pages/{pageNumber}"),
        ("GET", "/api/v1/books/{bookId}/pages/{pageNumber}/raw"),
        ("GET", "/api/v1/books/{bookId}/pages/{pageNumber}/thumbnail"),
        ("GET", "/api/v1/books/{bookId}/progression"),
        ("PUT", "/api/v1/books/{bookId}/progression"),
        ("PATCH", "/api/v1/books/{bookId}/read-progress"),
        ("DELETE", "/api/v1/books/{bookId}/read-progress"),
        ("GET", "/api/v1/books/{bookId}/readlists"),
        ("GET", "/api/v1/books/{bookId}/thumbnail"),
        ("GET", "/api/v1/books/{bookId}/thumbnails"),
        # Collections
        ("GET", "/api/v1/collections"),
        ("POST", "/api/v1/collections"),
        ("GET", "/api/v1/collections/{id}"),
        ("PATCH", "/api/v1/collections/{id}"),
        ("DELETE", "/api/v1/collections/{id}"),
        ("GET", "/api/v1/collections/{id}/series"),
        ("GET", "/api/v1/collections/{id}/thumbnail"),
        ("GET", "/api/v1/collections/{id}/thumbnails"),
        # ReadLists (including Tachiyomi/Mihon progress parity)
        ("GET", "/api/v1/readlists"),
        ("POST", "/api/v1/readlists"),
        ("GET", "/api/v1/readlists/{id}"),
        ("PATCH", "/api/v1/readlists/{id}"),
        ("DELETE", "/api/v1/readlists/{id}"),
        ("GET", "/api/v1/readlists/{id}/books"),
        ("GET", "/api/v1/readlists/{id}/books/{bookId}/next"),
        ("GET", "/api/v1/readlists/{id}/books/{bookId}/previous"),
        ("GET", "/api/v1/readlists/{id}/read-progress/tachiyomi"),
        ("PUT", "/api/v1/readlists/{id}/read-progress/tachiyomi"),
        ("GET", "/api/v1/readlists/{id}/thumbnail"),
        ("GET", "/api/v1/readlists/{id}/thumbnails"),
        # Referential Metadata (v1 + v2 complete parity)
        ("GET", "/api/v1/genres"),
        ("GET", "/api/v1/tags"),
        ("GET", "/api/v1/tags/series"),
        ("GET", "/api/v1/tags/book"),
        ("GET", "/api/v1/publishers"),
        ("GET", "/api/v1/authors"),
        ("GET", "/api/v1/authors/names"),
        ("GET", "/api/v1/authors/roles"),
        ("GET", "/api/v1/languages"),
        ("GET", "/api/v1/age-ratings"),
        ("GET", "/api/v1/sharing-labels"),
        ("GET", "/api/v2/genres"),
        ("GET", "/api/v2/tags"),
        ("GET", "/api/v2/publishers"),
        ("GET", "/api/v2/languages"),
        ("GET", "/api/v2/age-ratings"),
        ("GET", "/api/v2/sharing-labels"),
        ("GET", "/api/v2/authors"),
        ("GET", "/api/v2/authors/names"),
        ("GET", "/api/v2/authors/roles"),
    ]
)

_OOS_RAW: list[tuple[str, str, str, str]] = [
    # --- Category 1: zero_implicit_unpack_violation ---
    ("GET", "/api/v1/books/duplicates", "zero_implicit_unpack_violation", "Byte-hash duplicate scanning violates UD-01 zero-unpack; use metadata-only /admin/api/metadata/export-duplicates-log."),
    ("POST", "/api/v1/books/{bookId}/analyze", "zero_implicit_unpack_violation", "Eager archive analysis violates UD-01 on-demand streaming; explicit indexing lives under /admin/api/maintenance/*."),
    ("POST", "/api/v1/series/{seriesId}/analyze", "zero_implicit_unpack_violation", "Eager archive analysis violates UD-01 on-demand streaming; explicit indexing lives under /admin/api/maintenance/*."),
    ("POST", "/api/v1/libraries/{libraryId}/analyze", "zero_implicit_unpack_violation", "Eager library-wide archive analysis violates UD-01 on-demand streaming; use /admin/api/maintenance/*."),
    ("GET", "/api/v1/books/{bookId}/file/*", "zero_implicit_unpack_violation", "Arbitrary inner-archive resource extraction conflicts with on-demand comic page streaming."),
    ("GET", "/api/v1/books/{bookId}/manifest", "zero_implicit_unpack_violation", "Readium WebPub manifest requires eager archive spine inspection and heavy text-EPUB layout (out of scope)."),
    ("GET", "/api/v1/books/{bookId}/manifest/divina", "zero_implicit_unpack_violation", "Divina WebPub manifest requires eager page dimension inspection violating UD-01 zero-unpack."),
    ("GET", "/api/v1/books/{bookId}/manifest/epub", "zero_implicit_unpack_violation", "Reflowable text-EPUB WebPub manifest is deliberately out of scope for comic/image reader focus."),
    ("GET", "/api/v1/books/{bookId}/manifest/pdf", "zero_implicit_unpack_violation", "PDF WebPub manifest requires eager page dimension extraction violating UD-01 zero-unpack."),
    ("GET", "/api/v1/books/{bookId}/positions", "zero_implicit_unpack_violation", "Readium EPUB synthetic positions list is part of the deliberately out-of-scope text-EPUB engine."),
    ("GET", "/api/v1/books/{bookId}/resource/{resource}", "zero_implicit_unpack_violation", "Arbitrary EPUB inner resource serving is part of the deliberately out-of-scope text-EPUB engine."),
    ("GET", "/api/v1/fonts/families", "zero_implicit_unpack_violation", "Text-EPUB custom font engine is deliberately out of scope."),
    ("GET", "/api/v1/fonts/resource/{fontFamily}/css", "zero_implicit_unpack_violation", "Text-EPUB custom font stylesheet is deliberately out of scope."),
    ("GET", "/api/v1/fonts/resource/{fontFamily}/{fontFile}", "zero_implicit_unpack_violation", "Text-EPUB custom font delivery is deliberately out of scope."),
    ("GET", "/api/v1/page-hashes", "zero_implicit_unpack_violation", "Page-hash deduplication requires decompressing all archives (violates UD-01 zero-unpack)."),
    ("PUT", "/api/v1/page-hashes", "zero_implicit_unpack_violation", "Page-hash rules require archive-wide decompression and in-place archive rewriting."),
    ("GET", "/api/v1/page-hashes/unknown", "zero_implicit_unpack_violation", "Unknown page-hash discovery requires archive-wide decompression."),
    ("GET", "/api/v1/page-hashes/unknown/{pageHash}/thumbnail", "zero_implicit_unpack_violation", "Page-hash thumbnail indexing requires archive-wide decompression."),
    ("GET", "/api/v1/page-hashes/{pageHash}", "zero_implicit_unpack_violation", "Page-hash lookup requires archive-wide decompression."),
    ("POST", "/api/v1/page-hashes/{pageHash}/delete-all", "zero_implicit_unpack_violation", "In-place archive page deletion is unsafe on remote/read-only cloud storage providers."),
    ("POST", "/api/v1/page-hashes/{pageHash}/delete-match", "zero_implicit_unpack_violation", "In-place archive page deletion is unsafe on remote/read-only cloud storage providers."),
    ("GET", "/api/v1/page-hashes/{pageHash}/thumbnail", "zero_implicit_unpack_violation", "Page-hash thumbnail indexing requires archive-wide decompression."),
    ("GET", "/api/v1/series/{seriesId}/file", "zero_implicit_unpack_violation", "Whole-series multi-book ZIP repacking triggers bulk cloud downloads and violates rate-limit/streaming bounds."),
    ("GET", "/api/v1/readlists/{id}/file", "zero_implicit_unpack_violation", "Whole-readlist multi-book ZIP repacking triggers bulk cloud downloads and violates rate-limit/streaming bounds."),
    ("POST", "/api/v1/transient-books", "zero_implicit_unpack_violation", "Transient filesystem archive scanner inspects arbitrary server files outside managed libraries."),
    ("POST", "/api/v1/transient-books/{id}/analyze", "zero_implicit_unpack_violation", "Transient archive eager analysis violates UD-01 zero-unpack."),
    ("GET", "/api/v1/transient-books/{id}/pages/{pageNumber}", "zero_implicit_unpack_violation", "Transient archive page extraction outside managed library scope."),
    # --- Category 2: jvm_or_komga_private_admin ---
    ("GET", "/actuator/info", "jvm_or_komga_private_admin", "Spring Boot Actuator JVM endpoint; MangaAlpha provides /health (unauthenticated, version-free) and /api/v1/server/info."),
    ("GET", "/api/v1/announcements", "jvm_or_komga_private_admin", "Komga upstream project announcements feed; MangaAlpha uses /admin/api/updater/*."),
    ("PUT", "/api/v1/announcements", "jvm_or_komga_private_admin", "Komga upstream announcements state; not applicable to MangaAlpha."),
    ("GET", "/api/v1/releases", "jvm_or_komga_private_admin", "Komga GitHub release feed; MangaAlpha uses /admin/api/updater/*."),
    ("GET", "/api/v1/history", "jvm_or_komga_private_admin", "Komga JVM internal historical event store; MangaAlpha provides /admin/api/logs and /admin/api/jobs."),
    ("DELETE", "/api/v1/tasks", "jvm_or_komga_private_admin", "Komga Artemis JVM task queue control; MangaAlpha manages jobs under /admin/api/jobs/*."),
    ("POST", "/api/v1/filesystem", "jvm_or_komga_private_admin", "Komga server filesystem browser; MangaAlpha exposes /admin/api/fs/browse under requireAdmin."),
    ("DELETE", "/api/v1/syncpoints/me", "jvm_or_komga_private_admin", "Komga Kobo syncpoint reset; MangaAlpha manages Kobo devices and sync tokens under /admin/api/kobo/*."),
    ("POST", "/api/v1/readlists/match/comicrack", "jvm_or_komga_private_admin", "ComicRack .cbl XML matching is Komga-specific legacy import tooling."),
    ("GET", "/api/v2/users/authentication-activity", "jvm_or_komga_private_admin", "Komga JVM authentication activity log; MangaAlpha manages sessions under /admin/api/users/*."),
    ("GET", "/api/v2/users/me/authentication-activity", "jvm_or_komga_private_admin", "Komga JVM self authentication activity log; MangaAlpha exposes active account info at /account."),
    ("GET", "/api/v2/users/{id}/authentication-activity/latest", "jvm_or_komga_private_admin", "Komga JVM per-user auth activity log; MangaAlpha manages sessions under /admin/api/users/*."),
    # --- Category 3: mangaalpha_admin_or_storage_lifecycle ---
    ("POST", "/api/v1/books/import", "mangaalpha_admin_or_storage_lifecycle", "Storage writes and imports are managed via MangaAlpha multi-provider libraries (/admin/api/*)."),
    ("DELETE", "/api/v1/books/{bookId}/file", "mangaalpha_admin_or_storage_lifecycle", "Destructive file deletion requires MangaAlpha admin workflow with UD-03 retained-records protection."),
    ("DELETE", "/api/v1/series/{seriesId}/file", "mangaalpha_admin_or_storage_lifecycle", "Destructive series deletion requires MangaAlpha admin workflow with UD-03 retained-records protection."),
    ("PATCH", "/api/v1/books/metadata", "mangaalpha_admin_or_storage_lifecycle", "Batch book metadata edits use MangaAlpha /admin/api/* & /api/agent/v1/* with field-lock guarantees."),
    ("POST", "/api/v1/books/{bookId}/metadata/refresh", "mangaalpha_admin_or_storage_lifecycle", "Metadata refresh runs via Bangumi/Extmeta pipeline under /admin/api/* & /api/agent/v1/*."),
    ("POST", "/api/v1/series/{seriesId}/metadata/refresh", "mangaalpha_admin_or_storage_lifecycle", "Metadata refresh runs via Bangumi/Extmeta pipeline under /admin/api/* & /api/agent/v1/*."),
    ("PUT", "/api/v1/books/thumbnails", "mangaalpha_admin_or_storage_lifecycle", "Batch cover extraction runs via /admin/api/maintenance/* with UD-02 four-tier cover policy protection."),
    ("POST", "/api/v1/books/{bookId}/thumbnails", "mangaalpha_admin_or_storage_lifecycle", "Custom book cover uploads use /admin/api/books/{bookID}/cover with UD-02 Tier-1 & UD-03 ref-guard."),
    ("GET", "/api/v1/books/{bookId}/thumbnails/{thumbnailId}", "mangaalpha_admin_or_storage_lifecycle", "MangaAlpha serves deterministic single-slot covers via /thumbnail under UD-02 four-tier policy."),
    ("DELETE", "/api/v1/books/{bookId}/thumbnails/{thumbnailId}", "mangaalpha_admin_or_storage_lifecycle", "Custom cover deletion uses /admin/api/books/{bookID}/cover with UD-03 shared-ref guard."),
    ("PUT", "/api/v1/books/{bookId}/thumbnails/{thumbnailId}/selected", "mangaalpha_admin_or_storage_lifecycle", "Cover source selection uses /admin/api/books/{bookID}/cover-source under UD-02."),
    ("POST", "/api/v1/series/{seriesId}/thumbnails", "mangaalpha_admin_or_storage_lifecycle", "Custom series cover uploads use /admin/api/series/{seriesID}/cover with UD-02 Tier-1 protection."),
    ("GET", "/api/v1/series/{seriesId}/thumbnails/{thumbnailId}", "mangaalpha_admin_or_storage_lifecycle", "MangaAlpha serves deterministic single-slot covers via /thumbnail under UD-02 four-tier policy."),
    ("DELETE", "/api/v1/series/{seriesId}/thumbnails/{thumbnailId}", "mangaalpha_admin_or_storage_lifecycle", "Custom cover deletion uses /admin/api/series/{seriesID}/cover with UD-03 shared-ref guard."),
    ("PUT", "/api/v1/series/{seriesId}/thumbnails/{thumbnailId}/selected", "mangaalpha_admin_or_storage_lifecycle", "Cover source selection uses /admin/api/series/{seriesID}/cover-source under UD-02."),
    ("POST", "/api/v1/collections/{id}/thumbnails", "mangaalpha_admin_or_storage_lifecycle", "Collection covers are derived dynamically from first visible series respecting UserScope/NSFW."),
    ("GET", "/api/v1/collections/{id}/thumbnails/{thumbnailId}", "mangaalpha_admin_or_storage_lifecycle", "Collection covers use dynamic /thumbnail respecting per-user visibility."),
    ("DELETE", "/api/v1/collections/{id}/thumbnails/{thumbnailId}", "mangaalpha_admin_or_storage_lifecycle", "Collection custom thumbnail slots are not stored separately."),
    ("PUT", "/api/v1/collections/{id}/thumbnails/{thumbnailId}/selected", "mangaalpha_admin_or_storage_lifecycle", "Collection custom thumbnail slots are not stored separately."),
    ("POST", "/api/v1/readlists/{id}/thumbnails", "mangaalpha_admin_or_storage_lifecycle", "ReadList covers are derived dynamically from first visible book respecting UserScope/NSFW."),
    ("GET", "/api/v1/readlists/{id}/thumbnails/{thumbnailId}", "mangaalpha_admin_or_storage_lifecycle", "ReadList covers use dynamic /thumbnail respecting per-user visibility."),
    ("DELETE", "/api/v1/readlists/{id}/thumbnails/{thumbnailId}", "mangaalpha_admin_or_storage_lifecycle", "ReadList custom thumbnail slots are not stored separately."),
    ("PUT", "/api/v1/readlists/{id}/thumbnails/{thumbnailId}/selected", "mangaalpha_admin_or_storage_lifecycle", "ReadList custom thumbnail slots are not stored separately."),
    ("POST", "/api/v1/libraries", "mangaalpha_admin_or_storage_lifecycle", "Multi-provider libraries (115/Local/WebDAV/GDrive/Union/Rclone-Crypt) are managed via /admin/api/libraries & /api/agent/v1/libraries."),
    ("PUT", "/api/v1/libraries/{libraryId}", "mangaalpha_admin_or_storage_lifecycle", "Multi-provider library updates use /admin/api/libraries/{libraryID} under requireAdmin."),
    ("PATCH", "/api/v1/libraries/{libraryId}", "mangaalpha_admin_or_storage_lifecycle", "Multi-provider library updates use /admin/api/libraries/{libraryID} & /api/agent/v1/libraries/{libraryID}."),
    ("DELETE", "/api/v1/libraries/{libraryId}", "mangaalpha_admin_or_storage_lifecycle", "Library deletion uses /admin/api/libraries/{libraryID} with UD-03 retained-records & active-task cancellation."),
    ("POST", "/api/v1/libraries/{libraryId}/empty-trash", "mangaalpha_admin_or_storage_lifecycle", "MangaAlpha tracks deletions via retained_records under /admin/api/retained-records/* instead of Komga trash."),
    ("POST", "/api/v1/libraries/{libraryId}/metadata/refresh", "mangaalpha_admin_or_storage_lifecycle", "Library metadata scraping runs via /admin/api/libraries/{libraryID}/scrape under requireAdmin."),
    ("POST", "/api/v1/libraries/{libraryId}/scan", "mangaalpha_admin_or_storage_lifecycle", "Library scans run via /admin/api/libraries/{libraryID}/scan & /api/agent/v1/libraries/{libraryID}/scan."),
    ("GET", "/api/v1/settings", "mangaalpha_admin_or_storage_lifecycle", "Server settings are managed via /admin/api/settings & /api/agent/v1/settings under requireAdmin."),
    ("PATCH", "/api/v1/settings", "mangaalpha_admin_or_storage_lifecycle", "Server settings are managed via /admin/api/settings & /api/agent/v1/settings under requireAdmin."),
    ("PATCH", "/api/v1/client-settings/global", "mangaalpha_admin_or_storage_lifecycle", "Global client settings writes are restricted to /admin/api/settings under requireAdmin."),
    ("DELETE", "/api/v1/client-settings/global", "mangaalpha_admin_or_storage_lifecycle", "Global client settings writes are restricted to /admin/api/settings under requireAdmin."),
    ("GET", "/api/v2/users", "mangaalpha_admin_or_storage_lifecycle", "RBAC user management is strictly isolated under /admin/api/users (requireAdmin)."),
    ("POST", "/api/v2/users", "mangaalpha_admin_or_storage_lifecycle", "RBAC user creation is strictly isolated under /admin/api/users (requireAdmin)."),
    ("DELETE", "/api/v2/users/{id}", "mangaalpha_admin_or_storage_lifecycle", "RBAC user deletion is strictly isolated under /admin/api/users/{userID} (requireAdmin)."),
    ("PATCH", "/api/v2/users/{id}", "mangaalpha_admin_or_storage_lifecycle", "RBAC user updates are strictly isolated under /admin/api/users/{userID} (requireAdmin)."),
    ("PATCH", "/api/v2/users/{id}/password", "mangaalpha_admin_or_storage_lifecycle", "Admin password reset is strictly isolated under /admin/api/users/{userID}/reset-password (requireAdmin)."),
    # --- Category 4: komga_v3_experimental ---
    ("GET", "/api/v3/notable-entities", "komga_v3_experimental", "Komga v3.x experimental endpoint not yet adopted by mainstream comic reader clients."),
    ("GET", "/api/v3/notable-entities/kinds", "komga_v3_experimental", "Komga v3.x experimental endpoint not yet adopted by mainstream comic reader clients."),
    ("GET", "/api/v3/notable-entities/names", "komga_v3_experimental", "Komga v3.x experimental endpoint not yet adopted by mainstream comic reader clients."),
]

DELIBERATELY_OUT_OF_SCOPE: dict[tuple[str, str], dict[str, str]] = {
    (method, norm_path(path)): {"category": category, "rationale": rationale, "path": path}
    for method, path, category, rationale in _OOS_RAW
}

EXTRA_COMPAT_PREFIXES = (
    "/api/v1/",
    "/api/v2/",
    "/sse/v1/",
    "/opds/v1.2",
    "/api/opds/v1.2",
)


def evaluate_parity(repo_root: Path, fixture_path: Path) -> dict[str, Any]:
    """Run full bidirectional OpenAPI v1.30.3 parity check and build CH-12 report."""
    fixture = json.loads(fixture_path.read_text(encoding="utf-8"))
    paths_map: dict[str, list[str]] = fixture.get("paths", {})
    if not isinstance(paths_map, dict) or not paths_map:
        raise ValueError(f"Fixture {fixture_path} has empty or invalid 'paths' object")

    actual_routes = extract_go_routes(repo_root / "internal" / "httpserver")

    implemented: list[dict[str, Any]] = []
    deliberately_out_of_scope: list[dict[str, Any]] = []
    unmapped_gap: list[dict[str, Any]] = []
    findings: list[dict[str, Any]] = []

    openapi_norm_keys: set[tuple[str, str]] = set()
    for api_path, methods in sorted(paths_map.items()):
        npath = norm_path(api_path)
        for method in sorted(m.upper() for m in methods):
            key = (method, npath)
            openapi_norm_keys.add(key)
            if key in actual_routes:
                info = actual_routes[key]
                implemented.append(
                    {
                        "method": method,
                        "path": api_path,
                        "goPath": info["path"],
                        "file": info["file"],
                    }
                )
                if key in DELIBERATELY_OUT_OF_SCOPE:
                    findings.append(
                        {
                            "code": "STALE_OUT_OF_SCOPE",
                            "severity": "error",
                            "method": method,
                            "path": api_path,
                            "file": info["file"],
                            "message": (
                                f"{method} {api_path} is implemented in {info['file']} "
                                "but still listed under DELIBERATELY_OUT_OF_SCOPE."
                            ),
                        }
                    )
            elif key in DELIBERATELY_OUT_OF_SCOPE:
                oos = DELIBERATELY_OUT_OF_SCOPE[key]
                deliberately_out_of_scope.append(
                    {
                        "method": method,
                        "path": api_path,
                        "category": oos["category"],
                        "rationale": oos["rationale"],
                    }
                )
            else:
                unmapped_gap.append({"method": method, "path": api_path})
                findings.append(
                    {
                        "code": "UNMAPPED_OPENAPI_GAP",
                        "severity": "error",
                        "method": method,
                        "path": api_path,
                        "message": (
                            f"{method} {api_path} from Komga OpenAPI v{fixture.get('komgaVersion', '?')} "
                            "is neither implemented nor classified as deliberately_out_of_scope."
                        ),
                    }
                )

    for method, npath in sorted(EXPECTED_IMPLEMENTED):
        if (method, npath) not in actual_routes:
            findings.append(
                {
                    "code": "MISSING_DECLARED_ROUTE",
                    "severity": "error",
                    "method": method,
                    "path": npath,
                    "message": (
                        f"Declared implemented route {method} {npath} was not found "
                        "in internal/httpserver/*.go route registrations."
                    ),
                }
            )

    extra_routes: list[dict[str, str]] = []
    for (method, npath), info in sorted(actual_routes.items()):
        if (method, npath) in openapi_norm_keys:
            continue
        if any(info["path"].startswith(pfx) for pfx in EXTRA_COMPAT_PREFIXES):
            extra_routes.append(
                {"method": method, "path": info["path"], "file": info["file"]}
            )

    category_counts: dict[str, int] = {}
    for entry in deliberately_out_of_scope:
        cat = entry["category"]
        category_counts[cat] = category_counts.get(cat, 0) + 1

    ok = len(findings) == 0 and len(unmapped_gap) == 0
    return {
        "schema_version": SCHEMA_VERSION,
        "tool": TOOL_NAME,
        "status": "passed" if ok else "failed",
        "ok": ok,
        "stop_condition_met": ok,
        "summary": {
            "total_findings": len(findings),
            "fixable": 0,
            "non_fixable": len(findings),
            "notes": 0,
        },
        "findings": findings,
        "notes": [],
        "metadata": {
            "komga_version": fixture.get("komgaVersion", ""),
            "openapi_version": fixture.get("openapi", ""),
            "total_openapi_paths": len(paths_map),
            "total_openapi_operations": len(openapi_norm_keys),
            "implemented_count": len(implemented),
            "deliberately_out_of_scope_count": len(deliberately_out_of_scope),
            "unmapped_gap_count": len(unmapped_gap),
            "extra_routes_count": len(extra_routes),
            "out_of_scope_by_category": dict(sorted(category_counts.items())),
        },
        "implemented": implemented,
        "deliberately_out_of_scope": deliberately_out_of_scope,
        "unmapped_gap": unmapped_gap,
        "extra_routes": extra_routes,
    }


def render_markdown(report: dict[str, Any]) -> str:
    """Render a publish-ready third-party client compatibility matrix in Markdown."""
    meta = report["metadata"]
    cat_labels = {
        "zero_implicit_unpack_violation": "零隐式拆包 / 轻小说正文引擎不做边界 (`UD-01`)",
        "jvm_or_komga_private_admin": "Komga JVM / Spring Boot 私有内部管理端点",
        "mangaalpha_admin_or_storage_lifecycle": "MangaAlpha 专属管理 / 多存储源生命周期 (`/admin/api/*`)",
        "komga_v3_experimental": "Komga v3.x 实验性预览端点",
    }
    lines: list[str] = [
        f"# MangaAlpha ↔ Komga OpenAPI v{meta['komga_version']} 第三方客户端兼容矩阵",
        "",
        "本文档由 `scripts/verify-komga-openapi-parity.py --markdown` 自动对拍生产路由生成，如实区分**已完整支持**与**因架构红线刻意不做**接口。",
        "",
        "## 1. 对拍总览",
        "",
        "| 维度 | 数量 | 说明 |",
        "| :--- | ---: | :--- |",
        f"| OpenAPI v{meta['komga_version']} 路径总数 | {meta['total_openapi_paths']} | 离线规范快照 `tests/fixtures/komga-openapi-v1.30.3-paths.json` |",
        f"| OpenAPI 操作总数 (`METHOD × Path`) | {meta['total_openapi_operations']} | 覆盖 v1 / v2 / v3 全部公开 HTTP 操作 |",
        f"| **已实现操作 (`implemented`)** | **{meta['implemented_count']}** | **覆盖主流第三方漫画客户端 100% 浏览、筛选、进度、合集、阅读列表、API Key 与流式阅读路径** |",
        f"| 刻意不做 (`deliberately_out_of_scope`) | {meta['deliberately_out_of_scope_count']} | 违背零隐式拆包、纯 JVM 内部管理或由 `/admin/api/*` 托管 |",
        f"| 未归类缺口 (`unmapped_gap`) | {meta['unmapped_gap_count']} | 门禁要求恒为 `0` |",
        f"| 额外兼容扩展路由 (`extra_routes`) | {meta['extra_routes_count']} | 含 `/sse/v1/events`、`/opds/v1.2/*`、`/api/opds/v1.2/*`、单页收藏与电纸书探测 |",
        "",
        "## 2. 主流第三方阅读客户端兼容状态",
        "",
        "| 客户端 | 协议路径 | 兼容等级 | 核心覆盖能力 |",
        "| :--- | :--- | :--- | :--- |",
        "| **Mihon / Tachiyomi / Komikku (Komga 扩展)** | Komga v1 + v2 | **完整兼容** | 书库、系列/最新/字母分组/发行年份、v2 分类筛选、单卷/系列/阅读列表 Tachiyomi 进度读写、分页流式读图 |",
        "| **KMReader** | Komga v1 + v2 + SSE | **完整兼容** | `POST /list` 复合条件、`v2` 全套分类分页、`/api/v2/users/me/api-keys`、`/sse/v1/events`、客户端配置 |",
        "| **Paperback / Aidoku / Tachimanga** | Komga v1 + v2 | **完整兼容** | `series/latest`、`alphabetical-groups`、`v1/v2` 标签/作者/分级/语言/分享标签、进度同步 |",
        "| **Panels / Chunky / OPDS 阅读器** | OPDS v1.2 + OPDS-PSE | **完整兼容** | `/opds/v1.2/*` 目录、按页流式拉图与安全重采样 |",
        "| **KOReader (`mangaalpha.koplugin` / `opdsforcomic`)** | Komga API + `/api/opds/v1.2` | **原生深度兼容** | 双步元数据拉取、16 阶抖动/抗摩尔纹电纸书卸载、双向阅读进度同步 |",
        "| **Readium R2Progression 客户端** | `/api/v1/books/{bookId}/progression` | **进度兼容** | `R2Progression` JSON 读写同步（正文流式 EPUB WebPub Manifest/字体引擎按架构不做边界明确排除） |",
        "",
        "## 3. 已实现 Komga OpenAPI 操作清单",
        "",
        "| Method | OpenAPI Path | 源码文件 |",
        "| :--- | :--- | :--- |",
    ]
    for item in report["implemented"]:
        lines.append(f"| `{item['method']}` | `{item['path']}` | `{item['file']}` |")

    lines.extend(
        [
            "",
            "## 4. 刻意不做清单（`deliberately_out_of_scope`）",
            "",
            "| 分类 | 操作数 |",
            "| :--- | ---: |",
        ]
    )
    for cat, count in meta["out_of_scope_by_category"].items():
        lines.append(f"| {cat_labels.get(cat, cat)} (`{cat}`) | {count} |")

    lines.extend(
        [
            "",
            "| Method | OpenAPI Path | 分类 | 原因 |",
            "| :--- | :--- | :--- | :--- |",
        ]
    )
    for item in report["deliberately_out_of_scope"]:
        lines.append(
            f"| `{item['method']}` | `{item['path']}` | `{item['category']}` | {item['rationale']} |"
        )
    lines.append("")
    return "\n".join(lines)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        description="Verify MangaAlpha route parity against Komga OpenAPI v1.30.3."
    )
    parser.add_argument(
        "--repo",
        type=Path,
        default=Path(__file__).resolve().parent.parent,
        help="Repository root directory (default: repo root).",
    )
    parser.add_argument(
        "--fixture",
        type=Path,
        default=None,
        help=f"OpenAPI path inventory JSON (default: <repo>/{DEFAULT_FIXTURE_REL}).",
    )
    parser.add_argument(
        "--json",
        action="store_true",
        help="Emit CH-12 Gate JSON report to stdout.",
    )
    parser.add_argument(
        "--markdown",
        action="store_true",
        help="Emit Markdown third-party client compatibility matrix to stdout.",
    )
    args = parser.parse_args(argv)

    repo_root = args.repo.resolve()
    fixture_path = (
        args.fixture.resolve() if args.fixture else (repo_root / DEFAULT_FIXTURE_REL)
    )
    report = evaluate_parity(repo_root, fixture_path)

    if args.json:
        print(json.dumps(report, indent=2, ensure_ascii=False))
    elif args.markdown:
        print(render_markdown(report))
    else:
        meta = report["metadata"]
        print(
            f"[{report['status'].upper()}] Komga OpenAPI v{meta['komga_version']} parity: "
            f"{meta['implemented_count']}/{meta['total_openapi_operations']} implemented, "
            f"{meta['deliberately_out_of_scope_count']} deliberately_out_of_scope, "
            f"{meta['unmapped_gap_count']} unmapped_gap, "
            f"{len(report['findings'])} findings."
        )
        for finding in report["findings"]:
            print(f"  - {finding['code']}: {finding['message']}")

    return 0 if report["ok"] else 1


if __name__ == "__main__":
    sys.exit(main())
