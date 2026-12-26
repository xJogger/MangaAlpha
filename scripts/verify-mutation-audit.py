#!/usr/bin/env python3
"""Targeted boundary mutation auditor for high-risk MangaAlpha security/conservation gates.

Runs deterministic single-boundary mutations strictly inside isolated temporary
`git worktree` checkouts under /tmp (never modifying the main working tree) and
unconditionally removes all temporary worktrees in `try ... finally`.

Exit status is 0 if and only if 100% of targeted mutants are KILLED by their
designated Go tests (0 survived, 0 missing/ambiguous anchors, 0 build errors,
0 timeouts).
"""

from __future__ import annotations

import argparse
from concurrent.futures import ThreadPoolExecutor, as_completed
from dataclasses import asdict, dataclass
import json
import os
from pathlib import Path
import queue
import re
import shutil
import signal
import subprocess
import sys
import tempfile
import threading
import time
from typing import Sequence


REPO_ROOT = Path(__file__).resolve().parents[1]
DEFAULT_MUTANT_TIMEOUT_SECONDS = 15.0
DEFAULT_MAX_WORKERS = 4


@dataclass(frozen=True)
class MutantSpec:
    id: str
    category: str
    description: str
    file: str
    anchor: str
    mutated: str
    package: str
    test_regex: str


@dataclass
class MutantResult:
    id: str
    category: str
    file: str
    package: str
    test_regex: str
    status: str  # KILLED | SURVIVED | ANCHOR_MISSING | ANCHOR_AMBIGUOUS | INVALID_MUTANT | BUILD_ERROR | NO_TESTS_MATCHED | TIMEOUT | ERROR
    duration_seconds: float
    detail: str = ""


MUTANT_CATALOG: tuple[MutantSpec, ...] = (
    MutantSpec(
        id="M01_user_scope_allows_library",
        category="auth_rbac",
        description="UserScope.AllowsLibrary must enforce allowedSet fail-closed for non-admin users",
        file="internal/database/users.go",
        anchor=(
            "\tif sc.allowedSet != nil {\n"
            "\t\treturn sc.allowedSet[libraryID]\n"
            "\t}\n"
            "\treturn slices.Contains(sc.AllowedLibraryIDs, libraryID)"
        ),
        mutated=(
            "\tif sc.allowedSet != nil {\n"
            "\t\treturn true\n"
            "\t}\n"
            "\treturn true"
        ),
        package="./internal/database",
        test_regex="^TestV33HiddenLibrariesMigrationAndVisibility$",
    ),
    MutantSpec(
        id="M02_admin_only_visibility_remote_ma",
        category="auth_rbac",
        description="SetUserLibraryCanMount must reject AdminOnlyVisibility (remote_ma) libraries for non-admin users",
        file="internal/database/users.go",
        anchor=(
            "\t\tvar providerType string\n"
            "\t\tif err := tx.QueryRowContext(ctx, `SELECT provider_type FROM libraries WHERE id=?`, resolvedLibID).Scan(&providerType); err != nil {\n"
            "\t\t\treturn err\n"
            "\t\t}\n"
            "\t\tcaps := providercap.Spec(normalizeScannedProvider(providerType))\n"
            "\t\tif caps.AdminOnlyVisibility {\n"
            "\t\t\treturn ErrAdminOnlyLibraryForbidden\n"
            "\t\t}"
        ),
        mutated=(
            "\t\tvar providerType string\n"
            "\t\tif err := tx.QueryRowContext(ctx, `SELECT provider_type FROM libraries WHERE id=?`, resolvedLibID).Scan(&providerType); err != nil {\n"
            "\t\t\treturn err\n"
            "\t\t}\n"
            "\t\tcaps := providercap.Spec(normalizeScannedProvider(providerType))\n"
            "\t\tif false && caps.AdminOnlyVisibility {\n"
            "\t\t\treturn ErrAdminOnlyLibraryForbidden\n"
            "\t\t}"
        ),
        package="./internal/database",
        test_regex="^TestRemoteMountDropPushProgressMigrationAndUnionAndAdminOnlyGuards$",
    ),
    MutantSpec(
        id="M03_nsfw_fail_closed_policy",
        category="auth_nsfw",
        description="resolveSeriesNSFWPolicy must fail closed for scoped users without ShowNSFW",
        file="internal/database/catalog.go",
        anchor=(
            "\tif scoped && !includeHidden && !showNSFW {\n"
            "\t\tif mode == \"only\" {\n"
            "\t\t\treturn resolvedNSFWPolicy{mode: \"exclude\", emptyResult: true}\n"
            "\t\t}\n"
            "\t\tmode = \"exclude\"\n"
            "\t}"
        ),
        mutated=(
            "\tif scoped && !includeHidden && showNSFW {\n"
            "\t\tif mode == \"only\" {\n"
            "\t\t\treturn resolvedNSFWPolicy{mode: \"exclude\", emptyResult: true}\n"
            "\t\t}\n"
            "\t\tmode = \"exclude\"\n"
            "\t}"
        ),
        package="./internal/database",
        test_regex="^TestSeriesQueryIncludeAllExcludeAndNSFWBoundaries$",
    ),
    MutantSpec(
        id="M04_retained_restore_zero_size_guard",
        category="ud03_retention",
        description="UD-03 retained book matching must require positive file size (> 0) to prevent zero-size cross-series collisions",
        file="internal/database/retained_records.go",
        anchor=(
            "\tif book.Name != \"\" && book.Size > 0 {\n"
            "\t\trecs, err := s.queryRetainedRows(ctx,\n"
            "\t\t\t`SELECT `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_file WHERE orig_file_name=? AND file_size=? AND orig_file_name <> '' AND record_kind='book'`,\n"
            "\t\t\tbook.Name, book.Size)\n"
            "\t\tif err != nil {\n"
            "\t\t\treturn nil, err\n"
            "\t\t}\n"
            "\t\tfor _, r := range recs {\n"
            "\t\t\tif r.FileSize <= 0 {\n"
            "\t\t\t\tcontinue\n"
            "\t\t\t}"
        ),
        mutated=(
            "\tif book.Name != \"\" && book.Size >= 0 {\n"
            "\t\trecs, err := s.queryRetainedRows(ctx,\n"
            "\t\t\t`SELECT `+retainedRecordColumns+` FROM retained_user_records INDEXED BY idx_retained_file WHERE orig_file_name=? AND file_size=? AND orig_file_name <> '' AND record_kind='book'`,\n"
            "\t\t\tbook.Name, book.Size)\n"
            "\t\tif err != nil {\n"
            "\t\t\treturn nil, err\n"
            "\t\t}\n"
            "\t\tfor _, r := range recs {\n"
            "\t\t\tif r.FileSize < 0 {\n"
            "\t\t\t\tcontinue\n"
            "\t\t\t}"
        ),
        package="./internal/database",
        test_regex="^TestRemoteMountRetainedZeroSizeGuard$",
    ),
    MutantSpec(
        id="M05_retained_restore_non_admin_self_only",
        category="ud03_retention",
        description="UD-03 non-admin restore must restore strictly the caller's own reading progress",
        file="internal/database/retained_restore.go",
        anchor=(
            "\t\t\t\tfor _, p := range payload.Progress {\n"
            "\t\t\t\t\tif p.UserID == userID {\n"
            "\t\t\t\t\t\tcp := p\n"
            "\t\t\t\t\t\townEntry = &cp\n"
            "\t\t\t\t\t} else {\n"
            "\t\t\t\t\t\tremainingProg = append(remainingProg, p)\n"
            "\t\t\t\t\t}\n"
            "\t\t\t\t}"
        ),
        mutated=(
            "\t\t\t\tfor _, p := range payload.Progress {\n"
            "\t\t\t\t\tif p.UserID != userID {\n"
            "\t\t\t\t\t\tcp := p\n"
            "\t\t\t\t\t\townEntry = &cp\n"
            "\t\t\t\t\t} else {\n"
            "\t\t\t\t\t\tremainingProg = append(remainingProg, p)\n"
            "\t\t\t\t\t}\n"
            "\t\t\t\t}"
        ),
        package="./internal/database",
        test_regex="^TestRetainedRecordsRestoreSemanticsAndNonAdminSelfIsolation$",
    ),
    MutantSpec(
        id="M06_calibrate_book_size_busy_grace",
        category="sqlite_hotpath",
        description="CalibrateBookSize under OptionalCacheWrites must honor 250ms bounded busy grace without stalling page reads",
        file="internal/database/storage_gdrive.go",
        anchor=(
            "\tif OptionalCacheWrites(ctx) {\n"
            "\t\twriteCtx, cancel := context.WithTimeout(ctx, downloadStatsBusyGrace)\n"
            "\t\tdefer cancel()\n"
            "\t\tconn, release, err := s.connWithBoundedBusy(writeCtx, downloadStatsBusyGrace)"
        ),
        mutated=(
            "\tif OptionalCacheWrites(ctx) {\n"
            "\t\twriteCtx, cancel := context.WithTimeout(ctx, downloadStatsBusyGrace*16)\n"
            "\t\tdefer cancel()\n"
            "\t\tconn, release, err := s.connWithBoundedBusy(writeCtx, downloadStatsBusyGrace*16)"
        ),
        package="./internal/database",
        test_regex="^TestCalibrateBookSize_OptionalCacheWritesSkipsBusyAndSyncsUnion$",
    ),
    MutantSpec(
        id="M07_providercap_normalize_fail_closed",
        category="providercap",
        description="providercap.NormalizeProvider must fail closed to ProviderUnknown instead of falling back to Provider115",
        file="internal/providercap/providercap.go",
        anchor=(
            "\tcase string(ProviderUnion):\n"
            "\t\treturn ProviderUnion, true\n"
            "\tdefault:\n"
            "\t\treturn ProviderUnknown, false\n"
            "\t}"
        ),
        mutated=(
            "\tcase string(ProviderUnion):\n"
            "\t\treturn ProviderUnion, true\n"
            "\tdefault:\n"
            "\t\treturn Provider115, true\n"
            "\t}"
        ),
        package="./internal/providercap",
        test_regex="^TestNormalizeProviderFailClosed$",
    ),
    MutantSpec(
        id="M08_providercap_1hop_mount_export",
        category="providercap",
        description="providercap 1-Hop invariant must forbid remote_ma from AllowedInDownstreamMountExport",
        file="internal/providercap/providercap.go",
        anchor=(
            "\tcase ProviderRemoteMA:\n"
            "\t\treturn Capabilities{\n"
            "\t\t\tHasPhysicalArchiveBytes:            false,\n"
            "\t\t\tSupportsByteRangeCache:             false,\n"
            "\t\t\tSupportsLocalDirectFD:              false,\n"
            "\t\t\tSupportsRcloneCrypt:                false,\n"
            "\t\t\tIsVirtualRemoteMount:               true,\n"
            "\t\t\tIsUnion:                            false,\n"
            "\t\t\tSupportsIncrementalPathIngest:      false,\n"
            "\t\t\tSupportsLocalFSWatch:               false,\n"
            "\t\t\tSupportsCD2Watch:                   false,\n"
            "\t\t\tUsesExtendedCoalesceWindow:         false,\n"
            "\t\t\tAllowedInUnionLayer:                false,\n"
            "\t\t\tAllowedInDownstreamMountExport:     false,"
        ),
        mutated=(
            "\tcase ProviderRemoteMA:\n"
            "\t\treturn Capabilities{\n"
            "\t\t\tHasPhysicalArchiveBytes:            false,\n"
            "\t\t\tSupportsByteRangeCache:             false,\n"
            "\t\t\tSupportsLocalDirectFD:              false,\n"
            "\t\t\tSupportsRcloneCrypt:                false,\n"
            "\t\t\tIsVirtualRemoteMount:               true,\n"
            "\t\t\tIsUnion:                            false,\n"
            "\t\t\tSupportsIncrementalPathIngest:      false,\n"
            "\t\t\tSupportsLocalFSWatch:               false,\n"
            "\t\t\tSupportsCD2Watch:                   false,\n"
            "\t\t\tUsesExtendedCoalesceWindow:         false,\n"
            "\t\t\tAllowedInUnionLayer:                false,\n"
            "\t\t\tAllowedInDownstreamMountExport:     true,"
        ),
        package="./internal/providercap",
        test_regex="^TestCapabilityMatrixFull8x2$",
    ),
    MutantSpec(
        id="M09_providercap_union_no_virtual_layer",
        category="providercap",
        description="R3-3 invariant must forbid suwayomi virtual mounts from AllowedInUnionLayer",
        file="internal/providercap/providercap.go",
        anchor=(
            "\tcase ProviderSuwayomi:\n"
            "\t\treturn Capabilities{\n"
            "\t\t\tHasPhysicalArchiveBytes:            false,\n"
            "\t\t\tSupportsByteRangeCache:             false,\n"
            "\t\t\tSupportsLocalDirectFD:              false,\n"
            "\t\t\tSupportsRcloneCrypt:                false,\n"
            "\t\t\tIsVirtualRemoteMount:               true,\n"
            "\t\t\tIsUnion:                            false,\n"
            "\t\t\tSupportsIncrementalPathIngest:      false,\n"
            "\t\t\tSupportsLocalFSWatch:               false,\n"
            "\t\t\tSupportsCD2Watch:                   false,\n"
            "\t\t\tUsesExtendedCoalesceWindow:         false,\n"
            "\t\t\tAllowedInUnionLayer:                false,"
        ),
        mutated=(
            "\tcase ProviderSuwayomi:\n"
            "\t\treturn Capabilities{\n"
            "\t\t\tHasPhysicalArchiveBytes:            false,\n"
            "\t\t\tSupportsByteRangeCache:             false,\n"
            "\t\t\tSupportsLocalDirectFD:              false,\n"
            "\t\t\tSupportsRcloneCrypt:                false,\n"
            "\t\t\tIsVirtualRemoteMount:               true,\n"
            "\t\t\tIsUnion:                            false,\n"
            "\t\t\tSupportsIncrementalPathIngest:      false,\n"
            "\t\t\tSupportsLocalFSWatch:               false,\n"
            "\t\t\tSupportsCD2Watch:                   false,\n"
            "\t\t\tUsesExtendedCoalesceWindow:         false,\n"
            "\t\t\tAllowedInUnionLayer:                true,"
        ),
        package="./internal/providercap",
        test_regex="^TestCapabilityMatrixFull8x2$",
    ),
    MutantSpec(
        id="M10_netguard_is_public_addr_ssrf",
        category="ssrf",
        description="netguard.IsPublicAddr must reject RFC1918/ULA private addresses against SSRF",
        file="internal/netguard/ssrf.go",
        anchor="\tif addr.IsUnspecified() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsInterfaceLocalMulticast() || addr.IsMulticast() {",
        mutated="\tif addr.IsUnspecified() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsInterfaceLocalMulticast() || addr.IsMulticast() {",
        package="./internal/netguard",
        test_regex="^TestPinnedOriginClientPrivateLANPolicy$",
    ),
    MutantSpec(
        id="M11_pinned_origin_strip_redirect_creds",
        category="ssrf",
        description="PinnedOrigin cross-origin redirect must strip Authorization, X-API-Key, and Cookie headers",
        file="internal/netguard/pinned_origin.go",
        anchor=(
            "func stripSensitiveRedirectHeaders(h http.Header) {\n"
            "\tif h == nil {\n"
            "\t\treturn\n"
            "\t}"
        ),
        mutated=(
            "func stripSensitiveRedirectHeaders(h http.Header) {\n"
            "\tif h != nil {\n"
            "\t\treturn\n"
            "\t}"
        ),
        package="./internal/netguard",
        test_regex="^TestPinnedOriginClientCrossOriginMediaRedirects$",
    ),
    MutantSpec(
        id="M12_cryptwrap_rawsize_le_32_boundary",
        category="cryptwrap",
        description="cryptwrap DecryptEntryMeta must defer calibration when rawSize <= 32 (including exact == 32)",
        file="internal/cryptwrap/decorator.go",
        anchor=(
            "\tif rawSize <= RcloneCryptHeaderBytes {\n"
            "\t\tmeta.PlainSize = 0\n"
            "\t\tmeta.NeedSizeCalibration = true\n"
            "\t\treturn meta, nil\n"
            "\t}"
        ),
        mutated=(
            "\tif rawSize < RcloneCryptHeaderBytes {\n"
            "\t\tmeta.PlainSize = 0\n"
            "\t\tmeta.NeedSizeCalibration = true\n"
            "\t\treturn meta, nil\n"
            "\t}"
        ),
        package="./internal/cryptwrap",
        test_regex="^TestDecorator_DecryptEntryMeta_EncodingsAndNFDToNFC$",
    ),
    MutantSpec(
        id="M13_cryptwrap_path_traversal_guard",
        category="cryptwrap",
        description="cryptwrap validateDecryptedRelPath must reject '..' traversal segments",
        file="internal/cryptwrap/decorator.go",
        anchor=(
            "\tfor _, seg := range strings.Split(normalized, \"/\") {\n"
            "\t\tif seg == \"..\" || seg == \".\" || seg == \"\" {\n"
            "\t\t\treturn \"\", fmt.Errorf(\"%w: unsafe path segment %q\", ErrNotEncrypted, seg)\n"
            "\t\t}\n"
            "\t}\n"
            "\tif cleaned := path.Clean(normalized); cleaned == \".\" || strings.HasPrefix(cleaned, \"..\") {\n"
            "\t\treturn \"\", fmt.Errorf(\"%w: traversal path %q\", ErrNotEncrypted, cleaned)\n"
            "\t}"
        ),
        mutated=(
            "\tfor _, seg := range strings.Split(normalized, \"/\") {\n"
            "\t\tif seg == \".\" || seg == \"\" {\n"
            "\t\t\treturn \"\", fmt.Errorf(\"%w: unsafe path segment %q\", ErrNotEncrypted, seg)\n"
            "\t\t}\n"
            "\t}\n"
            "\tif cleaned := path.Clean(normalized); cleaned == \".\" {\n"
            "\t\treturn \"\", fmt.Errorf(\"%w: traversal path %q\", ErrNotEncrypted, cleaned)\n"
            "\t}"
        ),
        package="./internal/cryptwrap",
        test_regex="^TestValidateDecryptedRelPath_BlocksTraversalAndNUL$",
    ),
    MutantSpec(
        id="M14_gallery_authors_zero_touch_bangumi",
        category="metadata_isolation",
        description="RefreshGalleryAuthors must strictly skip Bangumi-matched series (zero-touch gate)",
        file="internal/extmeta/manager_gallery_authors.go",
        anchor=(
            "\t\t\t\tif row.BgmSubjectID > 0 {\n"
            "\t\t\t\t\tbatchStats.SkippedBangumi++\n"
            "\t\t\t\t\tcontinue\n"
            "\t\t\t\t}"
        ),
        mutated=(
            "\t\t\t\tif row.BgmSubjectID < 0 {\n"
            "\t\t\t\t\tbatchStats.SkippedBangumi++\n"
            "\t\t\t\t\tcontinue\n"
            "\t\t\t\t}"
        ),
        package="./internal/extmeta",
        test_regex="^TestRefreshGalleryAuthorsFourSentinelsAndIsolation$",
    ),
    MutantSpec(
        id="M15_httpserver_same_origin_csrf",
        category="csrf",
        description="checkSameOriginCSRF must enforce same-origin validation on unsafe HTTP methods",
        file="internal/httpserver/security.go",
        anchor=(
            "func (s *Server) checkSameOriginCSRF(r *http.Request) bool {\n"
            "\tif r == nil || !isUnsafeHTTPMethod(r.Method) {\n"
            "\t\treturn true\n"
            "\t}"
        ),
        mutated=(
            "func (s *Server) checkSameOriginCSRF(r *http.Request) bool {\n"
            "\tif r == nil || isUnsafeHTTPMethod(r.Method) {\n"
            "\t\treturn true\n"
            "\t}"
        ),
        package="./internal/httpserver",
        test_regex="^TestV27PublicSecurityHardeningAndLANCompatibility$",
    ),
    MutantSpec(
        id="M16_remotemount_self_mount_loop_guard",
        category="remote_mount",
        description="verifyMAInstanceID must reject X-MA-Instance-ID self-mount loops",
        file="internal/remotemount/ma_client.go",
        anchor=(
            "\tif localID != \"\" && upstreamID != \"\" && strings.EqualFold(localID, upstreamID) {\n"
            "\t\treturn upstreamID, ErrSelfMountLoop\n"
            "\t}"
        ),
        mutated=(
            "\tif localID == \"\" && upstreamID != \"\" && strings.EqualFold(localID, upstreamID) {\n"
            "\t\treturn upstreamID, ErrSelfMountLoop\n"
            "\t}"
        ),
        package="./internal/remotemount",
        test_regex="^TestRemoteMASyncLifecycleAndProtections$",
    ),
    MutantSpec(
        id="M17_archive_with_local_replica_only",
        category="archive_isolation",
        description="archive.WithLocalReplicaOnly must prevent silent failover to remote replicas",
        file="internal/archive/service.go",
        anchor=(
            "func localReplicaOnlyFromContext(ctx context.Context) bool {\n"
            "\treturn ctx != nil && ctx.Value(localReplicaOnlyKey{}) == true\n"
            "}"
        ),
        mutated=(
            "func localReplicaOnlyFromContext(ctx context.Context) bool {\n"
            "\treturn ctx != nil && ctx.Value(localReplicaOnlyKey{}) == false\n"
            "}"
        ),
        package="./internal/archive",
        test_regex="^TestUnionWithLocalReplicaOnlyBlocksRemoteFallback$",
    ),
    MutantSpec(
        id="M18_mount_export_allow_downstream_gate",
        category="remote_mount",
        description="mount_export must fail closed with 403 REMOTE_MOUNT_DISABLED when allow_downstream_mount is off",
        file="internal/httpserver/mount_export.go",
        anchor=(
            "\tif !allowed {\n"
            "\t\twriteError(w, http.StatusForbidden, \"REMOTE_MOUNT_DISABLED\", \"该服务器未开启允许下级挂载，请在后台管理中启用后重试。\")\n"
            "\t\treturn \"\", database.UserScope{}, false\n"
            "\t}"
        ),
        mutated=(
            "\tif false && !allowed {\n"
            "\t\twriteError(w, http.StatusForbidden, \"REMOTE_MOUNT_DISABLED\", \"该服务器未开启允许下级挂载，请在后台管理中启用后重试。\")\n"
            "\t\treturn \"\", database.UserScope{}, false\n"
            "\t}"
        ),
        package="./internal/httpserver",
        test_regex="^TestMountExportLibrariesSnapshotPermissionsAndPagination$",
    ),
    MutantSpec(
        id="M19_mount_export_can_mount_guard",
        category="remote_mount",
        description="resolveMountTargetLibrary must enforce per-user scope.CanMountLibrary authorization",
        file="internal/httpserver/mount_export.go",
        anchor=(
            "\tif !scope.CanMountLibrary(lib.ID) {\n"
            "\t\twriteError(w, http.StatusForbidden, \"MOUNT_FORBIDDEN\", \"Current user is not authorized to mount this library.\")\n"
            "\t\treturn database.Library{}, false\n"
            "\t}"
        ),
        mutated=(
            "\tif false && !scope.CanMountLibrary(lib.ID) {\n"
            "\t\twriteError(w, http.StatusForbidden, \"MOUNT_FORBIDDEN\", \"Current user is not authorized to mount this library.\")\n"
            "\t\treturn database.Library{}, false\n"
            "\t}"
        ),
        package="./internal/httpserver",
        test_regex="^TestMountExportLibrariesSnapshotPermissionsAndPagination$",
    ),
)


def apply_anchor_mutation(content: str, anchor: str, mutated: str) -> tuple[str, str | None]:
    """Replace an exact single-occurrence anchor with its mutated variant."""
    if not anchor or anchor == mutated:
        return content, "INVALID_MUTANT"
    occurrences = content.count(anchor)
    if occurrences == 0:
        return content, "ANCHOR_MISSING"
    if occurrences > 1:
        return content, "ANCHOR_AMBIGUOUS"
    return content.replace(anchor, mutated, 1), None


def validate_catalog_anchors(repo_root: Path, catalog: Sequence[MutantSpec]) -> list[str]:
    """Validate that every mutant spec has a unique ID, valid test_regex, and exact single-occurrence anchor."""
    errors: list[str] = []
    seen_ids: set[str] = set()
    for spec in catalog:
        if not spec.id or spec.id in seen_ids:
            errors.append(f"duplicate or empty mutant id: {spec.id!r}")
        seen_ids.add(spec.id)
        if not spec.package or not spec.test_regex:
            errors.append(f"{spec.id}: missing package or test_regex")
        else:
            try:
                re.compile(spec.test_regex)
            except re.error as exc:
                errors.append(f"{spec.id}: invalid test_regex {spec.test_regex!r}: {exc}")
        target = repo_root / spec.file
        if not target.is_file():
            errors.append(f"{spec.id}: target file missing: {spec.file}")
            continue
        text = target.read_text(encoding="utf-8")
        _, err_status = apply_anchor_mutation(text, spec.anchor, spec.mutated)
        if err_status is not None:
            errors.append(f"{spec.id}: {err_status} in {spec.file}")
    return errors


def classify_go_test_outcome(returncode: int, stdout: str, stderr: str, timed_out: bool) -> tuple[str, str]:
    """Classify a `go test` execution into a strict mutation outcome."""
    if timed_out:
        return "TIMEOUT", "go test exceeded per-mutant timeout"
    combined = f"{stdout}\n{stderr}"
    if "[build failed]" in combined or "[setup failed]" in combined:
        lines = [line.strip() for line in combined.splitlines() if line.strip()]
        snippet = " | ".join(lines[:6])
        return "BUILD_ERROR", snippet[:400]
    if "testing: invalid regexp" in combined:
        lines = [line.strip() for line in combined.splitlines() if "testing: invalid regexp" in line]
        snippet = lines[0] if lines else "testing: invalid regexp"
        return "ERROR", snippet[:400]
    if returncode == 0:
        if "testing: warning: no tests to run" in combined:
            return "NO_TESTS_MATCHED", "test regex matched zero tests"
        return "SURVIVED", "targeted test passed despite boundary mutation"
    # Non-zero exit without build/setup failure => test assertion or panic killed mutant.
    fail_lines = [
        line.strip()
        for line in combined.splitlines()
        if "--- FAIL:" in line or "FAIL:" in line or "panic:" in line or ".go:" in line
    ]
    detail = fail_lines[0][:240] if fail_lines else f"exit={returncode}"
    return "KILLED", detail


def _run_git(repo_root: Path, args: Sequence[str], *, check: bool = True, input_bytes: bytes | None = None) -> subprocess.CompletedProcess[bytes]:
    return subprocess.run(
        ["git", "-C", str(repo_root), *args],
        input=input_bytes,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        check=check,
    )


def _capture_working_tree_overlay(repo_root: Path, ref: str) -> tuple[bytes, list[str]]:
    """Capture tracked diffs against ref and untracked Go source/test files (read-only)."""
    diff_proc = _run_git(repo_root, ["diff", "--binary", ref], check=True)
    untracked_proc = _run_git(
        repo_root,
        ["ls-files", "--others", "--exclude-standard", "--", "*.go"],
        check=True,
    )
    untracked = [
        line.strip()
        for line in untracked_proc.stdout.decode("utf-8", errors="replace").splitlines()
        if line.strip()
    ]
    return diff_proc.stdout, untracked


def _apply_working_tree_overlay(repo_root: Path, wt_dir: Path, patch_bytes: bytes, untracked_rel_paths: Sequence[str]) -> None:
    if patch_bytes:
        proc = _run_git(wt_dir, ["apply", "--whitespace=nowarn"], check=False, input_bytes=patch_bytes)
        if proc.returncode != 0:
            err_msg = proc.stderr.decode("utf-8", errors="replace").strip()
            raise RuntimeError(f"failed to apply working-tree diff overlay in temporary worktree: {err_msg}")
    for rel in untracked_rel_paths:
        src = repo_root / rel
        if not src.is_file():
            continue
        dst = wt_dir / rel
        dst.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(src, dst)


class TempWorktreePool:
    """Manages isolated detached git worktrees under /tmp with unconditional cleanup."""

    def __init__(
        self,
        repo_root: Path,
        count: int,
        ref: str = "HEAD",
        *,
        sync_working_tree: bool = True,
        tmp_root: str | Path = "/tmp",
    ) -> None:
        self.repo_root = repo_root.resolve()
        self.count = max(1, count)
        self.ref = ref
        self.sync_working_tree = sync_working_tree
        self.tmp_root = Path(tmp_root)
        self.base_dir: Path | None = None
        self.worktrees: list[Path] = []

    def __enter__(self) -> list[Path]:
        self.tmp_root.mkdir(parents=True, exist_ok=True)
        self.base_dir = Path(tempfile.mkdtemp(prefix="ma-mutation-audit-", dir=str(self.tmp_root)))
        patch_bytes: bytes = b""
        untracked: list[str] = []
        if self.sync_working_tree:
            patch_bytes, untracked = _capture_working_tree_overlay(self.repo_root, self.ref)
        try:
            for idx in range(self.count):
                wt = self.base_dir / f"wt-{idx}"
                proc = _run_git(
                    self.repo_root,
                    ["worktree", "add", "--detach", "--quiet", str(wt), self.ref],
                    check=False,
                )
                if proc.returncode != 0:
                    err_msg = proc.stderr.decode("utf-8", errors="replace").strip()
                    raise RuntimeError(f"git worktree add failed for {wt}: {err_msg}")
                self.worktrees.append(wt)
                if self.sync_working_tree and (patch_bytes or untracked):
                    _apply_working_tree_overlay(self.repo_root, wt, patch_bytes, untracked)
        except BaseException:
            self.cleanup()
            raise
        return list(self.worktrees)

    def cleanup(self) -> None:
        for wt in reversed(self.worktrees):
            try:
                _run_git(self.repo_root, ["worktree", "remove", "--force", str(wt)], check=False)
            except Exception:
                pass
            shutil.rmtree(wt, ignore_errors=True)
        self.worktrees.clear()
        if self.base_dir is not None:
            shutil.rmtree(self.base_dir, ignore_errors=True)
            self.base_dir = None
        try:
            _run_git(self.repo_root, ["worktree", "prune"], check=False)
        except Exception:
            pass

    def __exit__(self, exc_type, exc, tb) -> None:
        self.cleanup()


def _execute_mutant_in_worktree(
    wt_dir: Path,
    mutant: MutantSpec,
    timeout_seconds: float,
    go_env: dict[str, str],
    build_parallelism: int,
) -> MutantResult:
    started = time.monotonic()
    target_path = wt_dir / mutant.file
    if not target_path.is_file():
        return MutantResult(
            id=mutant.id,
            category=mutant.category,
            file=mutant.file,
            package=mutant.package,
            test_regex=mutant.test_regex,
            status="ANCHOR_MISSING",
            duration_seconds=round(time.monotonic() - started, 3),
            detail=f"target file not found: {mutant.file}",
        )

    original_text = target_path.read_text(encoding="utf-8")
    mutated_text, err_status = apply_anchor_mutation(original_text, mutant.anchor, mutant.mutated)
    if err_status is not None:
        detail = (
            "anchor not found in file"
            if err_status == "ANCHOR_MISSING"
            else ("anchor matched multiple times in file" if err_status == "ANCHOR_AMBIGUOUS" else "mutant equals anchor")
        )
        return MutantResult(
            id=mutant.id,
            category=mutant.category,
            file=mutant.file,
            package=mutant.package,
            test_regex=mutant.test_regex,
            status=err_status,
            duration_seconds=round(time.monotonic() - started, 3),
            detail=detail,
        )

    try:
        target_path.write_text(mutated_text, encoding="utf-8")
        cmd = [
            "go",
            "test",
            "-trimpath",
            "-ldflags=-s -w",
            f"-p={max(1, build_parallelism)}",
            "-count=1",
            mutant.package,
            "-run",
            mutant.test_regex,
        ]
        try:
            proc = subprocess.run(
                cmd,
                cwd=str(wt_dir),
                env=go_env,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
                timeout=timeout_seconds,
                check=False,
            )
            status, detail = classify_go_test_outcome(proc.returncode, proc.stdout, proc.stderr, timed_out=False)
        except subprocess.TimeoutExpired:
            status, detail = classify_go_test_outcome(-1, "", "", timed_out=True)
        return MutantResult(
            id=mutant.id,
            category=mutant.category,
            file=mutant.file,
            package=mutant.package,
            test_regex=mutant.test_regex,
            status=status,
            duration_seconds=round(time.monotonic() - started, 3),
            detail=detail,
        )
    finally:
        target_path.write_text(original_text, encoding="utf-8")


def _prewarm_go_build_cache(wt_dir: Path, packages: Sequence[str], go_env: dict[str, str], timeout_seconds: float = 120.0) -> float:
    """Compile all target packages and shared deps once with -trimpath to avoid parallel cold-cache thrashing."""
    unique_pkgs = sorted(set(packages))
    if not unique_pkgs:
        return 0.0
    started = time.monotonic()
    cmd = ["go", "test", "-trimpath", "-ldflags=-s -w", "-run", "^$", *unique_pkgs]
    subprocess.run(
        cmd,
        cwd=str(wt_dir),
        env=go_env,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        timeout=timeout_seconds,
        check=False,
    )
    return round(time.monotonic() - started, 3)


PACKAGE_SCHEDULE_PRIORITY: dict[str, int] = {
    "./internal/httpserver": 0,
    "./internal/database": 1,
    "./internal/extmeta": 2,
    "./internal/archive": 3,
    "./internal/remotemount": 4,
    "./internal/cryptwrap": 5,
    "./internal/netguard": 6,
    "./internal/providercap": 7,
}


def order_mutants_for_scheduling(mutants: Sequence[MutantSpec]) -> list[MutantSpec]:
    """Interleave packages round-robin (heaviest packages first) so parallel workers avoid concurrent heavy-link contention."""
    by_pkg: dict[str, list[MutantSpec]] = {}
    for spec in sorted(mutants, key=lambda m: (PACKAGE_SCHEDULE_PRIORITY.get(m.package, 50), m.package, m.id)):
        by_pkg.setdefault(spec.package, []).append(spec)
    pkg_order = sorted(by_pkg.keys(), key=lambda p: (PACKAGE_SCHEDULE_PRIORITY.get(p, 50), p))
    interleaved: list[MutantSpec] = []
    while any(by_pkg[p] for p in pkg_order):
        for p in pkg_order:
            if by_pkg[p]:
                interleaved.append(by_pkg[p].pop(0))
    return interleaved


def run_mutation_audit(
    repo_root: Path,
    mutants: Sequence[MutantSpec],
    *,
    ref: str = "HEAD",
    workers: int = DEFAULT_MAX_WORKERS,
    timeout_seconds: float = DEFAULT_MUTANT_TIMEOUT_SECONDS,
    sync_working_tree: bool = True,
    tmp_root: str | Path = "/tmp",
) -> dict:
    """Execute all specified boundary mutants in isolated /tmp git worktrees."""
    total_start = time.monotonic()
    if not mutants:
        return {
            "ok": False,
            "error": "no mutants selected",
            "total": 0,
            "killed": 0,
            "survived": 0,
            "errors": 0,
            "kill_rate_pct": 0.0,
            "duration_seconds": 0.0,
            "warmup_seconds": 0.0,
            "results": [],
        }

    scheduled = order_mutants_for_scheduling(mutants)
    effective_workers = max(1, min(workers, len(scheduled)))
    go_env = os.environ.copy()
    go_env.setdefault("CGO_ENABLED", "0")
    cpu_count = os.cpu_count() or 4
    build_parallelism = max(2, cpu_count // effective_workers)
    worker_go_env = go_env.copy()
    worker_go_env["GOMAXPROCS"] = str(build_parallelism)

    results_by_id: dict[str, MutantResult] = {}
    warmup_seconds = 0.0

    with TempWorktreePool(
        repo_root,
        effective_workers,
        ref=ref,
        sync_working_tree=sync_working_tree,
        tmp_root=tmp_root,
    ) as worktrees:
        warmup_seconds = _prewarm_go_build_cache(worktrees[0], [m.package for m in scheduled], go_env)
        if effective_workers == 1:
            for spec in scheduled:
                res = _execute_mutant_in_worktree(worktrees[0], spec, timeout_seconds, go_env, cpu_count)
                results_by_id[res.id] = res
        else:
            wt_pool: queue.Queue[Path] = queue.Queue()
            for wt in worktrees:
                wt_pool.put(wt)
            pkg_sems: dict[str, threading.Semaphore] = {
                "./internal/httpserver": threading.Semaphore(1),
                "./internal/database": threading.Semaphore(2),
            }

            def _run_one(spec: MutantSpec) -> MutantResult:
                sem = pkg_sems.get(spec.package)
                if sem is not None:
                    sem.acquire()
                try:
                    wt = wt_pool.get()
                    try:
                        return _execute_mutant_in_worktree(wt, spec, timeout_seconds, worker_go_env, build_parallelism)
                    finally:
                        wt_pool.put(wt)
                finally:
                    if sem is not None:
                        sem.release()

            with ThreadPoolExecutor(max_workers=effective_workers) as pool:
                futs = [pool.submit(_run_one, spec) for spec in scheduled]
                for fut in as_completed(futs):
                    res = fut.result()
                    results_by_id[res.id] = res

    ordered_results = [results_by_id[m.id] for m in mutants]
    killed = sum(1 for r in ordered_results if r.status == "KILLED")
    survived = sum(1 for r in ordered_results if r.status == "SURVIVED")
    errors = len(ordered_results) - killed - survived
    total = len(ordered_results)
    kill_rate = round((killed * 100.0) / total, 2) if total else 0.0
    elapsed = round(time.monotonic() - total_start, 3)

    return {
        "ok": total > 0 and killed == total and survived == 0 and errors == 0,
        "total": total,
        "killed": killed,
        "survived": survived,
        "errors": errors,
        "kill_rate_pct": kill_rate,
        "duration_seconds": elapsed,
        "warmup_seconds": warmup_seconds,
        "workers_used": effective_workers,
        "timeout_seconds": timeout_seconds,
        "results": [asdict(r) for r in ordered_results],
    }


def select_mutants(catalog: Sequence[MutantSpec], only_csv: str | None) -> list[MutantSpec]:
    if not only_csv:
        return list(catalog)
    wanted = [tok.strip() for tok in only_csv.split(",") if tok.strip()]
    by_id = {m.id: m for m in catalog}
    missing = [w for w in wanted if w not in by_id]
    if missing:
        raise ValueError(f"unknown mutant id(s): {', '.join(missing)}")
    return [by_id[w] for w in wanted]


def format_text_report(report: dict) -> str:
    lines = [
        f"Mutation Audit Summary: {report['killed']}/{report['total']} KILLED "
        f"({report['kill_rate_pct']:.2f}%), survived={report['survived']}, "
        f"errors={report['errors']}, elapsed={report['duration_seconds']:.2f}s "
        f"(warmup={report.get('warmup_seconds', 0.0):.2f}s, workers={report.get('workers_used', 0)})",
        "-" * 108,
        f"{'ID':<42} {'STATUS':<16} {'TIME':>7}  {'TARGET'}",
        "-" * 108,
    ]
    for item in report["results"]:
        status = item["status"]
        line = (
            f"{item['id']:<42} {status:<16} {item['duration_seconds']:>6.2f}s  "
            f"{item['file']}"
        )
        lines.append(line)
        if status != "KILLED" and item.get("detail"):
            lines.append(f"    detail: {item['detail']}")
    lines.append("-" * 108)
    lines.append("RESULT: PASS (100% mutation kill score)" if report["ok"] else "RESULT: FAIL (mutation kill score < 100%)")
    return "\n".join(lines)


def _install_signal_handlers() -> None:
    def _raise_keyboard_interrupt(_signum: int, _frame: object) -> None:
        raise KeyboardInterrupt("terminated by signal")

    for sig in (signal.SIGINT, signal.SIGTERM):
        try:
            signal.signal(sig, _raise_keyboard_interrupt)
        except Exception:
            pass


def build_arg_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(
        description="Run targeted boundary mutation audit inside isolated /tmp git worktrees.",
    )
    p.add_argument("--repo", type=Path, default=REPO_ROOT, help="Path to git repository root")
    p.add_argument("--ref", default="HEAD", help="Git ref to checkout in temporary worktrees (default: HEAD)")
    p.add_argument("--workers", type=int, default=DEFAULT_MAX_WORKERS, help=f"Parallel worktree workers (default: {DEFAULT_MAX_WORKERS})")
    p.add_argument("--timeout", type=float, default=DEFAULT_MUTANT_TIMEOUT_SECONDS, help=f"Per-mutant timeout in seconds (default: {DEFAULT_MUTANT_TIMEOUT_SECONDS})")
    p.add_argument("--only", default="", help="Comma-separated subset of mutant IDs to run")
    p.add_argument("--head-only", action="store_true", help="Do not overlay uncommitted working-tree diffs onto temporary worktrees")
    p.add_argument("--json", action="store_true", dest="as_json", help="Emit JSON summary to stdout")
    p.add_argument("--list", action="store_true", dest="list_mutants", help="List configured mutants and exit")
    return p


def main(argv: Sequence[str] | None = None) -> int:
    _install_signal_handlers()
    args = build_arg_parser().parse_args(argv)
    if args.list_mutants:
        if args.as_json:
            print(json.dumps([asdict(m) for m in MUTANT_CATALOG], indent=2, ensure_ascii=False))
        else:
            for m in MUTANT_CATALOG:
                print(f"{m.id}\t{m.category}\t{m.file}\t{m.package}\t{m.test_regex}")
        return 0

    try:
        selected = select_mutants(MUTANT_CATALOG, args.only)
    except ValueError as exc:
        print(f"[ERROR] {exc}", file=sys.stderr)
        return 2

    report = run_mutation_audit(
        repo_root=args.repo,
        mutants=selected,
        ref=args.ref,
        workers=max(1, args.workers),
        timeout_seconds=max(1.0, args.timeout),
        sync_working_tree=(not args.head_only) and (args.ref == "HEAD"),
    )
    if args.as_json:
        print(json.dumps(report, indent=2, ensure_ascii=False))
    else:
        print(format_text_report(report))
    return 0 if report["ok"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
