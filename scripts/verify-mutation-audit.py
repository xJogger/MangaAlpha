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
import math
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
DEFAULT_DIFF_MUTANT_TIMEOUT_SECONDS = 60.0
DEFAULT_MAX_WORKERS = 4
DEFAULT_MAX_DIFF_MUTANTS = 35
CH12_SCHEMA_VERSION = 1
CH12_TOOL_NAME = "verify-mutation-audit"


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
        description="CalibrateBookSize under OptionalCacheWrites must honor 250ms bounded busy grace via withOptionalBoundedTx without stalling page reads",
        file="internal/database/performance.go",
        anchor=(
            "\tif !OptionalCacheWrites(ctx) {\n"
            "\t\treturn s.WithTxCtx(ctx, fn)\n"
            "\t}\n"
            "\tconn, release, err := s.connWithBoundedBusy(ctx, downloadStatsBusyGrace)"
        ),
        mutated=(
            "\tif !OptionalCacheWrites(ctx) {\n"
            "\t\treturn s.WithTxCtx(ctx, fn)\n"
            "\t}\n"
            "\tconn, release, err := s.connWithBoundedBusy(ctx, downloadStatsBusyGrace*16)"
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
    if "panic: test timed out after" in combined:
        return "TIMEOUT", "go test exceeded per-mutant timeout"
    if "[build failed]" in combined or "[setup failed]" in combined:
        lines = [line.strip() for line in combined.splitlines() if line.strip()]
        snippet = " | ".join(lines[:6])
        return "BUILD_ERROR", snippet[:400]
    if "testing: invalid regexp" in combined:
        lines = [line.strip() for line in combined.splitlines() if "testing: invalid regexp" in line]
        snippet = lines[0] if lines else "testing: invalid regexp"
        return "ERROR", snippet[:400]
    if returncode == 0:
        if (
            "testing: warning: no tests to run" in combined
            or "[no test files]" in combined
            or "[no tests to run]" in combined
        ):
            return "NO_TESTS_MATCHED", "test target matched zero tests"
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


_OVERLAY_SKIP_SEGMENTS = ("/node_modules/", "/dist/", "/reader_dist/", "/vendor/", "/.git/")


def _is_ignored_overlay_path(rel_path: str) -> bool:
    wrapped = "/" + rel_path.replace("\\", "/").lstrip("./") + "/"
    return any(seg in wrapped for seg in _OVERLAY_SKIP_SEGMENTS)


def _capture_working_tree_overlay(
    repo_root: Path,
    ref: str,
    *,
    include_js_ts: bool = False,
) -> tuple[bytes, list[str]]:
    """Capture tracked diffs against ref and untracked Go (and optionally JS/TS) source/test files (read-only)."""
    diff_proc = _run_git(repo_root, ["diff", "--binary", ref], check=True)
    patterns = ["*.go"]
    if include_js_ts:
        patterns.extend(["*.js", "*.mjs", "*.cjs", "*.ts", "*.tsx"])
    untracked_proc = _run_git(
        repo_root,
        ["ls-files", "--others", "--exclude-standard", "--", *patterns],
        check=True,
    )
    untracked = [
        line.strip()
        for line in untracked_proc.stdout.decode("utf-8", errors="replace").splitlines()
        if line.strip() and not _is_ignored_overlay_path(line.strip())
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
        include_js_ts: bool = False,
    ) -> None:
        self.repo_root = repo_root.resolve()
        self.count = max(1, count)
        self.ref = ref
        self.sync_working_tree = sync_working_tree
        self.tmp_root = Path(tmp_root)
        self.include_js_ts = include_js_ts
        self.base_dir: Path | None = None
        self.worktrees: list[Path] = []

    def __enter__(self) -> list[Path]:
        self.tmp_root.mkdir(parents=True, exist_ok=True)
        self.base_dir = Path(tempfile.mkdtemp(prefix="ma-mutation-audit-", dir=str(self.tmp_root)))
        patch_bytes: bytes = b""
        untracked: list[str] = []
        if self.sync_working_tree:
            patch_bytes, untracked = _capture_working_tree_overlay(
                self.repo_root,
                self.ref,
                include_js_ts=self.include_js_ts,
            )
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


def _kill_process_group(proc: subprocess.Popen[str]) -> None:
    """Terminate the entire process group created via `start_new_session=True`."""
    try:
        if hasattr(os, "killpg"):
            os.killpg(proc.pid, signal.SIGKILL)
        else:
            proc.kill()
    except ProcessLookupError:
        pass
    except OSError:
        try:
            proc.kill()
        except OSError:
            pass


def _reap_killed_process(proc: subprocess.Popen[str]) -> tuple[str, str]:
    """Reap a SIGKILLed process group leader and drain pipes without hanging."""
    try:
        stdout, stderr = proc.communicate(timeout=5.0)
        return stdout, stderr
    except BaseException:
        for stream in (proc.stdout, proc.stderr):
            if stream is not None:
                try:
                    stream.close()
                except OSError:
                    pass
        try:
            proc.wait(timeout=5.0)
        except BaseException:
            pass
        return "", ""


def _run_process_group_command(
    cmd: Sequence[str],
    *,
    cwd: Path,
    env: dict[str, str] | None = None,
    timeout_seconds: float,
) -> tuple[int, str, str, bool]:
    """Run a command inside its own process group and SIGKILL the entire group on timeout or abort."""
    proc = subprocess.Popen(
        cmd,
        cwd=str(cwd),
        env=env,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        start_new_session=True,
    )
    try:
        stdout, stderr = proc.communicate(timeout=timeout_seconds)
        return proc.returncode, stdout, stderr, False
    except subprocess.TimeoutExpired:
        _kill_process_group(proc)
        stdout, stderr = _reap_killed_process(proc)
        return -1, stdout, stderr, True
    except BaseException:
        _kill_process_group(proc)
        _reap_killed_process(proc)
        raise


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
        go_timeout_secs = max(1, math.ceil(timeout_seconds))
        cmd = [
            "go",
            "test",
            "-trimpath",
            "-ldflags=-s -w",
            f"-p={max(1, build_parallelism)}",
            "-count=1",
            f"-timeout={go_timeout_secs}s",
            mutant.package,
            "-run",
            mutant.test_regex,
        ]
        returncode, stdout, stderr, timed_out = _run_process_group_command(
            cmd,
            cwd=wt_dir,
            env=go_env,
            timeout_seconds=timeout_seconds,
        )
        status, detail = classify_go_test_outcome(returncode, stdout, stderr, timed_out=timed_out)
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
    _run_process_group_command(
        cmd,
        cwd=wt_dir,
        env=go_env,
        timeout_seconds=timeout_seconds,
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


class _MutationAuditArgParser(argparse.ArgumentParser):
    """Resolves mode-specific --timeout default when the user omits --timeout."""

    def parse_known_args(self, args=None, namespace=None):
        ns, extras = super().parse_known_args(args=args, namespace=namespace)
        if getattr(ns, "timeout", None) is None:
            ns.timeout = (
                DEFAULT_DIFF_MUTANT_TIMEOUT_SECONDS
                if getattr(ns, "diff_range", "")
                else DEFAULT_MUTANT_TIMEOUT_SECONDS
            )
        return ns, extras


def build_arg_parser() -> argparse.ArgumentParser:
    p = _MutationAuditArgParser(
        description="Run targeted boundary mutation audit inside isolated /tmp git worktrees.",
    )
    p.add_argument("--repo", type=Path, default=REPO_ROOT, help="Path to git repository root")
    p.add_argument("--ref", default="HEAD", help="Git ref to checkout in temporary worktrees (default: HEAD)")
    p.add_argument("--workers", type=int, default=DEFAULT_MAX_WORKERS, help=f"Parallel worktree workers (default: {DEFAULT_MAX_WORKERS})")
    p.add_argument(
        "--timeout",
        type=float,
        default=None,
        help=(
            "Per-mutant timeout in seconds "
            f"(default: {DEFAULT_MUTANT_TIMEOUT_SECONDS} for anchor mode, "
            f"{DEFAULT_DIFF_MUTANT_TIMEOUT_SECONDS} for --diff mode)"
        ),
    )
    p.add_argument("--only", default="", help="Comma-separated subset of mutant IDs to run")
    p.add_argument("--head-only", action="store_true", help="Do not overlay uncommitted working-tree diffs onto temporary worktrees")
    p.add_argument("--diff", default="", dest="diff_range", help="Incremental boundary mutation mode over git diff range (e.g. HEAD~1..HEAD or <base>)")
    p.add_argument("--max-mutants", type=int, default=DEFAULT_MAX_DIFF_MUTANTS, help=f"Maximum boundary mutants to sample in --diff mode (default: {DEFAULT_MAX_DIFF_MUTANTS})")
    p.add_argument("--json", action="store_true", dest="as_json", help="Emit JSON summary to stdout")
    p.add_argument("--list", action="store_true", dest="list_mutants", help="List configured mutants and exit")
    return p


@dataclass(frozen=True)
class SourceToken:
    kind: str  # IDENT | NUMBER | STRING | REGEX | OP | PUNCT
    value: str
    line: int  # 1-based
    col: int  # 1-based
    end_col: int  # 1-based exclusive


@dataclass(frozen=True)
class DiffMutantSpec:
    id: str
    category: str
    language: str  # go | js | ts
    description: str
    file: str
    line_no: int
    col: int
    original_operator: str
    mutated_operator: str
    original_line: str
    mutated_line: str
    package: str
    test_targets: tuple[str, ...]
    priority: int = 0


@dataclass
class DiffMutantResult:
    id: str
    category: str
    language: str
    file: str
    line_no: int
    col: int
    original_operator: str
    mutated_operator: str
    original_line: str
    mutated_line: str
    package: str
    test_regex: str
    test_targets: list[str]
    status: str
    duration_seconds: float
    detail: str = ""


_DIFF_SKIP_DIR_NAMES = frozenset({
    "vendor",
    "node_modules",
    "dist",
    "reader_dist",
    "build",
    "testdata",
    "__tests__",
    "__mocks__",
    "fixtures",
    ".git",
    ".cache",
})
_GO_GENERATED_HEADER_RE = re.compile(r"^// Code generated .* DO NOT EDIT\.$", re.MULTILINE)
_GO_GENERATED_NAME_RE = re.compile(r"(?:\.pb\.go|_gen\.go|_generated\.go)$|^zz_generated.*\.go$")
_JS_TS_EXTS = frozenset({".js", ".mjs", ".cjs", ".ts", ".tsx"})
_JS_TS_TEST_NAME_RE = re.compile(r"(?:^|[._-])(?:test|spec)\.[cm]?[jt]sx?$|\.(?:test|spec)\.")

_GO_MULTI_OPS: tuple[str, ...] = (
    "<<=", ">>=", "&^=", "...",
    "<-", ":=", "<=", ">=", "==", "!=", "&&", "||",
    "<<", ">>", "&^", "++", "--", "+=", "-=", "*=", "/=", "%=", "&=", "|=", "^=",
)
_JS_MULTI_OPS: tuple[str, ...] = (
    ">>>=", "===", "!==", "<<=", ">>=", "**=", "&&=", "||=", "??=",
    ">>>", "...", "=>", "<=", ">=", "==", "!=", "&&", "||", "??", "?.",
    "<<", ">>", "**", "++", "--", "+=", "-=", "*=", "/=", "%=", "&=", "|=", "^=",
)
_SINGLE_OPS = frozenset("<>!=+-*/%&|^~")
_SINGLE_PUNCTS = frozenset("()[]{},;:?.")

_GO_BOUNDARY_SWAPS: dict[str, str] = {
    "<": "<=",
    "<=": "<",
    ">": ">=",
    ">=": ">",
    "==": "!=",
    "!=": "==",
    "&&": "||",
    "||": "&&",
}
_JS_BOUNDARY_SWAPS: dict[str, str] = {
    "<": "<=",
    "<=": "<",
    ">": ">=",
    ">=": ">",
    "===": "!==",
    "!==": "===",
    "==": "!=",
    "!=": "==",
    "&&": "||",
    "||": "&&",
}
_BOOL_SWAPS: dict[str, str] = {"true": "false", "false": "true"}
_OP_TAGS: dict[str, str] = {
    "<": "lt",
    "<=": "le",
    ">": "gt",
    ">=": "ge",
    "==": "eq",
    "!=": "ne",
    "===": "seq",
    "!==": "sne",
    "&&": "and",
    "||": "or",
    "true": "true",
    "false": "false",
}
_CONTROL_FLOW_KEYWORDS = frozenset({"if", "else", "for", "while", "return", "case", "switch"})
_JS_NON_VALUE_LEFT_KEYWORDS = frozenset({
    "return", "case", "if", "else", "for", "while", "of", "in", "as", "extends",
    "new", "typeof", "void", "delete", "await", "yield", "const", "let", "var",
    "function", "class", "export", "default", "type", "interface", "throw",
})
_JS_CONTROL_COND_KEYWORDS = frozenset({"if", "while", "for", "with"})
_JS_REGEX_PREFIX_KEYWORDS = frozenset({
    "return", "case", "throw", "in", "of", "typeof", "void", "delete", "new",
    "yield", "await", "else", "do", "instanceof",
})

_KNOWN_UI_JS_TEST_MAP: dict[str, tuple[str, ...]] = {
    "internal/httpserver/static/ui/src/00-core.js": (
        "scripts/ui-series-detail-view.test.cjs",
        "scripts/ui-cover-loader-and-policy.test.cjs",
        "scripts/shelf-ui-collections-and-actions.test.cjs",
        "scripts/shelf-ui-grid-and-filters.test.cjs",
        "scripts/shelf-ui-navigation-and-routing.test.cjs",
        "scripts/ui-mobile-android-bridge.test.cjs",
        "scripts/ui-mobile-bottom-tabs.test.cjs",
    ),
    "internal/httpserver/static/ui/src/01-i18n-dict-en.js": (
        "scripts/ui-i18n-completeness.test.cjs",
        "scripts/ui-i18n-runtime.test.cjs",
    ),
    "internal/httpserver/static/ui/src/01-i18n-dict-admin-en.js": (
        "scripts/ui-i18n-admin-completeness.test.cjs",
        "scripts/ui-i18n-runtime.test.cjs",
    ),
    "internal/httpserver/static/ui/src/02-i18n-runtime.js": (
        "scripts/ui-i18n-runtime.test.cjs",
    ),
    "internal/httpserver/static/ui/src/10-bookshelf.js": (
        "scripts/shelf-ui-collections-and-actions.test.cjs",
        "scripts/shelf-ui-grid-and-filters.test.cjs",
        "scripts/shelf-ui-navigation-and-routing.test.cjs",
        "scripts/home-grid-upload.test.cjs",
        "scripts/ui-mobile-tabbar-and-cover-policy.test.cjs",
    ),
    "internal/httpserver/static/ui/src/20-detail-series.js": (
        "scripts/ui-series-detail-view.test.cjs",
        "scripts/ui-cover-loader-and-policy.test.cjs",
        "scripts/epub-ui.test.cjs",
    ),
    "internal/httpserver/static/ui/src/25-detail-modals-book.js": (
        "scripts/ui-series-detail-view.test.cjs",
        "scripts/ui-cover-loader-and-policy.test.cjs",
        "scripts/ui-scrape-batch-and-sidecar-modal.test.cjs",
        "scripts/ui-scrape-manual-search-modal.test.cjs",
        "scripts/extmeta-ui-chain-and-bindings.test.cjs",
        "scripts/extmeta-ui-marketplace.test.cjs",
    ),
    "internal/httpserver/static/ui/src/30-admin-libraries-sources.js": (
        "scripts/ui-libraries-realtime-watch.test.cjs",
        "scripts/ui-libraries-sweep-pipeline.test.cjs",
        "scripts/115-folder-picker.test.cjs",
        "scripts/webdav-form.test.cjs",
    ),
    "internal/httpserver/static/ui/src/30b-admin-storage-modals.js": (
        "scripts/ui-libraries-realtime-watch.test.cjs",
        "scripts/ui-libraries-sweep-pipeline.test.cjs",
        "scripts/115-folder-picker.test.cjs",
        "scripts/webdav-form.test.cjs",
    ),
    "internal/httpserver/static/ui/src/31-admin-remote-mounts.js": (
        "scripts/ui-remote-mounts.test.cjs",
    ),
    "internal/httpserver/static/ui/src/40-admin-scrape-jobs-settings-users.js": (
        "scripts/extmeta-ui-chain-and-bindings.test.cjs",
        "scripts/extmeta-ui-marketplace.test.cjs",
        "scripts/ui-scrape-batch-and-sidecar-modal.test.cjs",
        "scripts/ui-scrape-manual-search-modal.test.cjs",
        "scripts/ui-extmeta-refresh-authors.test.cjs",
        "scripts/admin-error-boundary.test.cjs",
    ),
    "internal/httpserver/static/ui/src/45-admin-settings-users.js": (
        "scripts/ui-admin-feedback-center.test.cjs",
        "scripts/ui-admin-selfupdate.test.cjs",
        "scripts/admin-error-boundary.test.cjs",
        "scripts/low-bandwidth-ui.test.cjs",
    ),
    "internal/httpserver/static/ui/src/50-account-collections-history-kobo.js": (
        "scripts/kobo-ui.test.cjs",
        "scripts/kobo-dismissed-ui.test.cjs",
        "scripts/ui-mobile-tabbar-and-cover-policy.test.cjs",
    ),
    "internal/httpserver/static/ui/src/90-cover-loader-and-init.js": (
        "scripts/ui-series-detail-view.test.cjs",
        "scripts/ui-cover-loader-and-policy.test.cjs",
        "scripts/ui-mobile-android-bridge.test.cjs",
        "scripts/ui-mobile-bottom-tabs.test.cjs",
    ),
}

_KNOWN_READER_HOST_PREFIX_TESTS: tuple[tuple[tuple[str, ...], tuple[str, ...]], ...] = (
    (
        ("Bubble", "NaturalBubbleStickerEngine", "ReaderBubble"),
        (
            "scripts/bubble-detector.test.cjs",
            "scripts/bubble-detector-cc-flood.test.cjs",
            "scripts/bubble-detector-magnifier-ui.test.cjs",
            "scripts/bubble-detector-ood-guard.test.cjs",
            "scripts/bubble-detector-perf-budget.test.cjs",
            "scripts/bubble-detector-sticker-mask.test.cjs",
            "scripts/bubble-detector-unet-v4.test.cjs",
            "scripts/bubble-detector-wasm-parity.test.cjs",
        ),
    ),
    (("FreeLoupe", "ReaderFreeLoupe"), ("scripts/free-loupe.test.cjs",)),
    (
        ("ReaderImageFilter", "WebGLFilterRenderer", "ReaderFilter", "MangaFilterSettings"),
        (
            "scripts/reader-filter-presets-and-lut.test.cjs",
            "scripts/reader-filter-webgl.test.cjs",
            "scripts/manga-filter-sharpness.test.cjs",
        ),
    ),
    (("ReaderSwipeGesture",), ("scripts/reader-swipe.test.cjs",)),
    (("ReaderHostI18n", "useReaderHostI18n"), ("scripts/reader-i18n-completeness.test.cjs",)),
    (
        ("KomgaHostBridge", "KomgaGraphqlShim", "ReaderProgressAndStorageSync", "ReaderPageUrlPolicy", "ImageSingleflight", "LowBandwidthSetting", "StreamingLoadStatus"),
        (
            "scripts/reader-settings-controls.test.cjs",
            "scripts/reader-settings-scope-sync.test.cjs",
            "scripts/reader-foundation-navigation.test.cjs",
            "scripts/reader-foundation-return-and-cache.test.cjs",
            "scripts/low-bandwidth-ui.test.cjs",
        ),
    ),
)


def classify_diff_production_language(rel_path: str, file_text: str | None = None) -> str | None:
    """Return 'go' | 'js' | 'ts' if rel_path is a mutable production source file, else None."""
    norm = rel_path.replace("\\", "/").lstrip("./")
    if not norm:
        return None
    parts = norm.split("/")
    if any(seg in _DIFF_SKIP_DIR_NAMES for seg in parts[:-1]):
        return None
    base = parts[-1]
    lower = base.lower()
    ext = Path(base).suffix.lower()

    if ext == ".go":
        if lower.endswith("_test.go") or _GO_GENERATED_NAME_RE.search(lower):
            return None
        if file_text is not None:
            head = "\n".join(file_text.splitlines()[:12])
            if _GO_GENERATED_HEADER_RE.search(head):
                return None
        return "go"

    if ext in _JS_TS_EXTS:
        if parts[0] == "scripts":
            return None
        if lower.endswith(".d.ts") or lower.endswith(".min.js") or lower.endswith(".bundle.js"):
            return None
        if _JS_TS_TEST_NAME_RE.search(lower) or lower.startswith("test_"):
            return None
        return "ts" if ext in (".ts", ".tsx") else "js"

    return None


def _consume_js_template_literal(text: str, start: int, line: int, col: int) -> tuple[int, int, int]:
    """Advance past a JS/TS template literal `...` including nested ${...} expressions."""
    n = len(text)
    i = start + 1
    col += 1
    while i < n:
        ch = text[i]
        if ch == "\\":
            if i + 1 < n and text[i + 1] == "\n":
                i += 2
                line += 1
                col = 1
            else:
                step = 2 if i + 1 < n else 1
                i += step
                col += step
            continue
        if ch == "`":
            return i + 1, line, col + 1
        if ch == "$" and i + 1 < n and text[i + 1] == "{":
            i += 2
            col += 2
            depth = 1
            while i < n and depth > 0:
                c = text[i]
                if c == "\n":
                    i += 1
                    line += 1
                    col = 1
                elif c == "`":
                    i, line, col = _consume_js_template_literal(text, i, line, col)
                elif c in ("'", '"'):
                    quote = c
                    i += 1
                    col += 1
                    while i < n and text[i] != "\n":
                        if text[i] == "\\":
                            step = 2 if i + 1 < n and text[i + 1] != "\n" else 1
                            i += step
                            col += step
                            continue
                        if text[i] == quote:
                            i += 1
                            col += 1
                            break
                        i += 1
                        col += 1
                elif c == "/" and i + 1 < n and text[i + 1] == "/":
                    i += 2
                    col += 2
                    while i < n and text[i] != "\n":
                        i += 1
                        col += 1
                elif c == "/" and i + 1 < n and text[i + 1] == "*":
                    i += 2
                    col += 2
                    while i < n:
                        if text[i] == "*" and i + 1 < n and text[i + 1] == "/":
                            i += 2
                            col += 2
                            break
                        if text[i] == "\n":
                            line += 1
                            col = 1
                        else:
                            col += 1
                        i += 1
                elif c == "{":
                    depth += 1
                    i += 1
                    col += 1
                elif c == "}":
                    depth -= 1
                    i += 1
                    col += 1
                else:
                    i += 1
                    col += 1
            continue
        if ch == "\n":
            line += 1
            col = 1
        else:
            col += 1
        i += 1
    return i, line, col


def _try_consume_js_regex(text: str, start: int) -> int | None:
    """If text[start:] starts a single-line JS regex literal /.../flags, return end index."""
    n = len(text)
    if start >= n or text[start] != "/":
        return None
    if start + 1 < n and text[start + 1] in ("/", "*"):
        return None
    i = start + 1
    in_class = False
    while i < n:
        ch = text[i]
        if ch == "\n":
            return None
        if ch == "\\":
            if i + 1 >= n or text[i + 1] == "\n":
                return None
            i += 2
            continue
        if ch == "[":
            in_class = True
            i += 1
            continue
        if ch == "]" and in_class:
            in_class = False
            i += 1
            continue
        if ch == "/" and not in_class:
            i += 1
            while i < n and text[i].isalpha():
                i += 1
            return i
        i += 1
    return None


def _tokenize_source_by_line(file_text: str, language: str) -> dict[int, list[SourceToken]]:
    """Single-pass stateful lexical tokenizer for Go and JS/TS returning tokens grouped by 1-based line."""
    text = file_text.replace("\r\n", "\n")
    n = len(text)
    i = 0
    line = 1
    col = 1
    multi_ops = _GO_MULTI_OPS if language == "go" else _JS_MULTI_OPS
    by_line: dict[int, list[SourceToken]] = {}
    regex_allowed = True
    prev_was_dot = False
    pending_control_paren = False
    pending_for_keyword = False
    paren_stack: list[bool] = []

    def emit(kind: str, value: str, tok_line: int, tok_col: int, tok_end_col: int) -> None:
        nonlocal regex_allowed, prev_was_dot, pending_control_paren, pending_for_keyword
        tok = SourceToken(kind=kind, value=value, line=tok_line, col=tok_col, end_col=tok_end_col)
        by_line.setdefault(tok_line, []).append(tok)
        if language == "go":
            return
        if kind in ("STRING", "REGEX", "NUMBER"):
            regex_allowed = False
            prev_was_dot = False
            pending_control_paren = False
            pending_for_keyword = False
        elif kind == "IDENT":
            if not prev_was_dot and value in _JS_CONTROL_COND_KEYWORDS:
                pending_control_paren = True
                pending_for_keyword = value == "for"
                regex_allowed = False
            elif not prev_was_dot and pending_for_keyword and value == "await":
                pending_control_paren = True
                pending_for_keyword = False
                regex_allowed = False
            else:
                pending_control_paren = False
                pending_for_keyword = False
                regex_allowed = (not prev_was_dot) and (value in _JS_REGEX_PREFIX_KEYWORDS)
            prev_was_dot = False
        elif kind == "PUNCT":
            if value == "(":
                paren_stack.append(pending_control_paren)
                regex_allowed = True
                prev_was_dot = False
            elif value == ")":
                regex_allowed = paren_stack.pop() if paren_stack else False
                prev_was_dot = False
            elif value == "]":
                regex_allowed = False
                prev_was_dot = False
            elif value == ".":
                regex_allowed = False
                prev_was_dot = True
            else:
                regex_allowed = True
                prev_was_dot = False
            pending_control_paren = False
            pending_for_keyword = False
        elif kind == "OP":
            if value == "?.":
                regex_allowed = False
                prev_was_dot = True
            elif value in ("++", "--"):
                regex_allowed = False
                prev_was_dot = False
            else:
                regex_allowed = True
                prev_was_dot = False
            pending_control_paren = False
            pending_for_keyword = False

    while i < n:
        ch = text[i]
        if ch == "\n":
            i += 1
            line += 1
            col = 1
            continue
        if ch in (" ", "\t", "\r", "\f", "\v"):
            i += 1
            col += 1
            continue

        # Line comment //
        if ch == "/" and i + 1 < n and text[i + 1] == "/":
            i += 2
            col += 2
            while i < n and text[i] != "\n":
                i += 1
                col += 1
            continue

        # Block comment /* ... */
        if ch == "/" and i + 1 < n and text[i + 1] == "*":
            i += 2
            col += 2
            while i < n:
                if text[i] == "*" and i + 1 < n and text[i + 1] == "/":
                    i += 2
                    col += 2
                    break
                if text[i] == "\n":
                    line += 1
                    col = 1
                else:
                    col += 1
                i += 1
            continue

        # Go raw string `...` or JS/TS template literal `...`
        if ch == "`":
            start_line, start_col = line, col
            if language == "go":
                i += 1
                col += 1
                while i < n:
                    if text[i] == "`":
                        i += 1
                        col += 1
                        break
                    if text[i] == "\n":
                        line += 1
                        col = 1
                    else:
                        col += 1
                    i += 1
            else:
                i, line, col = _consume_js_template_literal(text, i, line, col)
            end_col = col if line == start_line else start_col + 1
            emit("STRING", "`...`", line, col - 1 if line != start_line else start_col, col if line != start_line else end_col)
            continue

        # Quoted strings "..." / '...'
        if ch in ('"', "'"):
            quote = ch
            start_col = col
            i += 1
            col += 1
            while i < n and text[i] != "\n":
                if text[i] == "\\":
                    step = 2 if i + 1 < n and text[i + 1] != "\n" else 1
                    i += step
                    col += step
                    continue
                if text[i] == quote:
                    i += 1
                    col += 1
                    break
                i += 1
                col += 1
            emit("STRING", quote + quote, line, start_col, col)
            continue

        # JS/TS regex literal /.../flags
        if language != "go" and ch == "/" and regex_allowed:
            regex_end = _try_consume_js_regex(text, i)
            if regex_end is not None:
                start_col = col
                length = regex_end - i
                i = regex_end
                col += length
                emit("REGEX", "/.../", line, start_col, col)
                continue

        # Identifiers / keywords
        if ch.isalpha() or ch == "_" or (language != "go" and ch == "$"):
            start = i
            start_col = col
            i += 1
            col += 1
            while i < n and (text[i].isalnum() or text[i] == "_" or (language != "go" and text[i] == "$")):
                i += 1
                col += 1
            emit("IDENT", text[start:i], line, start_col, col)
            continue

        # Numbers
        if ch.isdigit():
            start = i
            start_col = col
            i += 1
            col += 1
            while i < n and (text[i].isalnum() or text[i] in ("_", ".")):
                i += 1
                col += 1
            emit("NUMBER", text[start:i], line, start_col, col)
            continue

        # Multi-character operators (longest match first)
        matched_multi = None
        for op in multi_ops:
            if text.startswith(op, i):
                matched_multi = op
                break
        if matched_multi is not None:
            start_col = col
            length = len(matched_multi)
            i += length
            col += length
            emit("OP", matched_multi, line, start_col, col)
            continue

        # Single-character operators and punctuation
        if ch in _SINGLE_OPS:
            start_col = col
            i += 1
            col += 1
            emit("OP", ch, line, start_col, col)
            continue
        if ch in _SINGLE_PUNCTS:
            start_col = col
            i += 1
            col += 1
            emit("PUNCT", ch, line, start_col, col)
            continue

        i += 1
        col += 1

    return by_line


def _compute_non_mutable_lines(tokens_by_line: dict[int, list[SourceToken]], total_lines: int, language: str) -> set[int]:
    """Identify declaration-only lines (package, import, const/struct/interface blocks, TS type/interface)."""
    skip: set[int] = set()
    if language == "go":
        in_paren_block = False
        paren_depth = 0
        in_type_brace_block = False
        type_brace_depth = 0
        for ln in range(1, total_lines + 1):
            toks = tokens_by_line.get(ln)
            if not toks:
                if in_paren_block or in_type_brace_block:
                    skip.add(ln)
                continue
            first = toks[0]
            if in_paren_block:
                skip.add(ln)
                for t in toks:
                    if t.value == "(":
                        paren_depth += 1
                    elif t.value == ")":
                        paren_depth -= 1
                        if paren_depth <= 0:
                            in_paren_block = False
                            paren_depth = 0
                continue
            if in_type_brace_block:
                skip.add(ln)
                for t in toks:
                    if t.value == "{":
                        type_brace_depth += 1
                    elif t.value == "}":
                        type_brace_depth -= 1
                        if type_brace_depth <= 0:
                            in_type_brace_block = False
                            type_brace_depth = 0
                continue
            if first.kind == "IDENT" and first.value == "package":
                skip.add(ln)
                continue
            if first.kind == "IDENT" and first.value in ("import", "const"):
                skip.add(ln)
                for t in toks[1:]:
                    if t.value == "(":
                        in_paren_block = True
                        paren_depth += 1
                    elif t.value == ")" and in_paren_block:
                        paren_depth -= 1
                        if paren_depth <= 0:
                            in_paren_block = False
                            paren_depth = 0
                continue
            if first.kind == "IDENT" and first.value == "type":
                skip.add(ln)
                for t in toks[1:]:
                    if t.value == "{":
                        in_type_brace_block = True
                        type_brace_depth += 1
                    elif t.value == "}" and in_type_brace_block:
                        type_brace_depth -= 1
                        if type_brace_depth <= 0:
                            in_type_brace_block = False
                            type_brace_depth = 0
                continue
        return skip

    # JS / TS: skip import blocks and TS type/interface declarations
    in_import_stmt = False
    in_ts_interface = False
    iface_depth = 0
    for ln in range(1, total_lines + 1):
        toks = tokens_by_line.get(ln)
        if not toks:
            if in_import_stmt or in_ts_interface:
                skip.add(ln)
            continue
        if in_import_stmt:
            skip.add(ln)
            if any(t.value in (";", "from") for t in toks) and any(t.kind == "STRING" for t in toks):
                in_import_stmt = False
            continue
        if in_ts_interface:
            skip.add(ln)
            for t in toks:
                if t.value == "{":
                    iface_depth += 1
                elif t.value == "}":
                    iface_depth -= 1
                    if iface_depth <= 0:
                        in_ts_interface = False
                        iface_depth = 0
            continue
        first = toks[0]
        second = toks[1] if len(toks) > 1 else None
        if first.kind == "IDENT" and first.value == "import" and (second is None or second.value != "("):
            skip.add(ln)
            if not any(t.kind == "STRING" for t in toks):
                in_import_stmt = True
            continue
        if language == "ts":
            if first.kind == "IDENT" and first.value in ("interface", "type"):
                skip.add(ln)
                for t in toks:
                    if t.value == "{":
                        in_ts_interface = True
                        iface_depth += 1
                    elif t.value == "}" and in_ts_interface:
                        iface_depth -= 1
                        if iface_depth <= 0:
                            in_ts_interface = False
                            iface_depth = 0
                continue
            if (
                first.kind == "IDENT"
                and first.value == "export"
                and second is not None
                and second.kind == "IDENT"
                and second.value in ("interface", "type")
            ):
                skip.add(ln)
                for t in toks:
                    if t.value == "{":
                        in_ts_interface = True
                        iface_depth += 1
                    elif t.value == "}" and in_ts_interface:
                        iface_depth -= 1
                        if iface_depth <= 0:
                            in_ts_interface = False
                            iface_depth = 0
                continue
    return skip


def _is_safe_js_ts_angle_comparison(toks: Sequence[SourceToken], idx: int, language: str) -> bool:
    """Return True only if '<' or '>' at toks[idx] is a safe value comparison (not JSX or TS generic)."""
    if idx <= 0 or idx + 1 >= len(toks):
        return False
    tok = toks[idx]
    prev = toks[idx - 1]
    nxt = toks[idx + 1]
    if tok.value == "<" and nxt.value in ("/", ">"):
        return False
    if tok.value == ">" and prev.value == "/":
        return False
    if prev.kind == "IDENT" and prev.value in _JS_NON_VALUE_LEFT_KEYWORDS:
        return False
    prev_is_val = prev.kind in ("IDENT", "NUMBER", "STRING", "REGEX") or prev.value in (")", "]")
    nxt_is_val = nxt.kind in ("IDENT", "NUMBER", "STRING", "REGEX") or nxt.value in ("(", "[", "!", "-", "+", "~")
    if not (prev_is_val and nxt_is_val):
        return False
    # In TS/TSX, require whitespace around bare < / > to avoid mutating generics like Array<T> or JSX <Tag>.
    if language == "ts":
        if not (prev.end_col < tok.col and tok.end_col < nxt.col):
            return False
        # Also guard against type-annotation spans like `foo: Array < T >` or `as Map < K, V >`.
        if idx >= 2 and toks[idx - 2].value in (":", "as", "extends", "implements"):
            return False
    return True


def _is_safe_boolean_literal_mutation(
    toks: Sequence[SourceToken],
    idx: int,
    language: str,
    *,
    has_control_kw: bool,
    has_logic_or_cmp: bool,
    has_ternary: bool,
) -> int | None:
    """Return priority tier (0 or 1) if boolean literal at toks[idx] is a clean boundary mutation, else None."""
    prev = toks[idx - 1] if idx > 0 else None
    nxt = toks[idx + 1] if idx + 1 < len(toks) else None

    # Never mutate property names (`obj.true`), case labels (`case true:`), or object/struct keys (`true:`).
    if prev is not None and prev.value in (".", "?."):
        return None
    if nxt is not None and nxt.value == ":":
        return None

    # Skip struct/object/map literal field values (`Enabled: true`, `{ ok: false }`) unless part of ternary `? a : b`.
    if prev is not None and prev.value == ":":
        has_q_before = any(t.value == "?" for t in toks[:idx])
        if not has_q_before:
            return None

    # Skip JS/TS pure constant declarations (`const FOO = true;` without conditional logic on the line).
    if language != "go" and toks[0].kind == "IDENT" and toks[0].value == "const":
        if not (has_control_kw or has_logic_or_cmp or has_ternary):
            return None

    # Skip function-call boolean option arguments (e.g. `doWork(ctx, true)`) outside explicit comparisons/logic.
    paren_stack: list[bool] = []
    for pos, t in enumerate(toks[:idx]):
        if t.value == "(":
            before_open = toks[pos - 1] if pos > 0 else None
            is_call = before_open is not None and (
                (before_open.kind == "IDENT" and before_open.value not in _CONTROL_FLOW_KEYWORDS)
                or before_open.value in (")", "]")
            )
            paren_stack.append(is_call)
        elif t.value == ")" and paren_stack:
            paren_stack.pop()
    in_call_parens = any(paren_stack)

    adjacent_boundary_op = (
        (prev is not None and prev.value in ("==", "!=", "===", "!==", "&&", "||", "!", "?"))
        or (nxt is not None and nxt.value in ("==", "!=", "===", "!==", "&&", "||"))
    )
    if in_call_parens and not adjacent_boundary_op:
        return None

    if has_control_kw or has_logic_or_cmp or has_ternary or adjacent_boundary_op:
        return 0
    if prev is not None and prev.value in ("=", ":="):
        return 1
    return None


def _go_package_for_file(rel_file: str) -> str:
    parent = Path(rel_file).parent.as_posix()
    if parent in ("", "."):
        return "."
    return f"./{parent}"


def resolve_js_test_files(root_dir: Path, rel_file: str) -> tuple[str, ...]:
    """Resolve runnable mapped JS/TS test files for a production JS/TS file within root_dir."""
    norm = rel_file.replace("\\", "/").lstrip("./")
    candidates: list[str] = []

    def add_if_exists(rel_candidate: str) -> None:
        c = rel_candidate.replace("\\", "/").lstrip("./")
        if c not in candidates and (root_dir / c).is_file():
            candidates.append(c)

    if norm in _KNOWN_UI_JS_TEST_MAP:
        for test_rel in _KNOWN_UI_JS_TEST_MAP[norm]:
            add_if_exists(test_rel)

    if norm.startswith("web/reader/host/"):
        base_name = Path(norm).name
        for prefixes, tests in _KNOWN_READER_HOST_PREFIX_TESTS:
            if any(base_name.startswith(pref) for pref in prefixes):
                for test_rel in tests:
                    add_if_exists(test_rel)

    rel_path = Path(norm)
    stem = rel_path.stem
    parent = rel_path.parent
    for suffix in (".test.cjs", ".test.js", ".test.mjs", ".spec.cjs", ".spec.js", ".spec.mjs", "_test.cjs", "_test.js", "_test.mjs"):
        add_if_exists((parent / f"{stem}{suffix}").as_posix())
        add_if_exists((parent / "__tests__" / f"{stem}{suffix}").as_posix())
        for root_test_dir in ("scripts", "tests", "test"):
            add_if_exists(f"{root_test_dir}/{stem}{suffix}")
            add_if_exists(f"{root_test_dir}/ui-{stem}{suffix}")

    # Fallback: scan scripts/*.test.{cjs,js,mjs} for explicit references to this source basename.
    if not candidates:
        scripts_dir = root_dir / "scripts"
        base_name = rel_path.name
        if scripts_dir.is_dir():
            for test_path in sorted(scripts_dir.iterdir()):
                if not test_path.is_file():
                    continue
                tname = test_path.name
                if tname.startswith("invariants-gate") and tname.endswith(".test.cjs"):
                    continue
                if not any(tname.endswith(ext) for ext in (".test.cjs", ".test.js", ".test.mjs")):
                    continue
                try:
                    content = test_path.read_text(encoding="utf-8", errors="ignore")
                except OSError:
                    continue
                if base_name in content:
                    add_if_exists(f"scripts/{tname}")

    return tuple(candidates)


def extract_diff_mutants_from_file(
    repo_root: Path,
    rel_file: str,
    file_text: str,
    changed_lines: set[int],
) -> list[DiffMutantSpec]:
    """Extract lexically safe boundary mutations on changed production lines of a single file."""
    language = classify_diff_production_language(rel_file, file_text)
    if language is None or not changed_lines:
        return []

    normalized_text = file_text.replace("\r\n", "\n")
    lines = normalized_text.split("\n")
    tokens_by_line = _tokenize_source_by_line(normalized_text, language)
    skip_lines = _compute_non_mutable_lines(tokens_by_line, len(lines), language)
    swap_map = _GO_BOUNDARY_SWAPS if language == "go" else _JS_BOUNDARY_SWAPS

    pkg = _go_package_for_file(rel_file) if language == "go" else ""
    targets: tuple[str, ...] = (pkg,) if language == "go" else resolve_js_test_files(repo_root, rel_file)

    mutants: list[DiffMutantSpec] = []
    for line_no in sorted(changed_lines):
        if line_no < 1 or line_no > len(lines) or line_no in skip_lines:
            continue
        toks = tokens_by_line.get(line_no)
        if not toks:
            continue
        orig_line = lines[line_no - 1]
        has_control_kw = any(t.kind == "IDENT" and t.value in _CONTROL_FLOW_KEYWORDS for t in toks)
        has_logic_or_cmp = any(t.kind == "OP" and t.value in swap_map for t in toks)
        has_ternary = any(t.kind == "PUNCT" and t.value == "?" for t in toks)

        for idx, tok in enumerate(toks):
            orig_op: str | None = None
            mut_op: str | None = None
            category = "diff_boundary"
            priority = 0

            if tok.kind == "OP" and tok.value in swap_map:
                if language != "go" and tok.value in ("<", ">"):
                    if not _is_safe_js_ts_angle_comparison(toks, idx, language):
                        continue
                orig_op = tok.value
                mut_op = swap_map[orig_op]
                category = "diff_logical" if orig_op in ("&&", "||") else "diff_comparison"
                priority = 0
            elif tok.kind == "IDENT" and tok.value in _BOOL_SWAPS:
                bool_priority = _is_safe_boolean_literal_mutation(
                    toks,
                    idx,
                    language,
                    has_control_kw=has_control_kw,
                    has_logic_or_cmp=has_logic_or_cmp,
                    has_ternary=has_ternary,
                )
                if bool_priority is None:
                    continue
                orig_op = tok.value
                mut_op = _BOOL_SWAPS[orig_op]
                category = "diff_boolean"
                priority = bool_priority
            else:
                continue

            col_idx = tok.col - 1
            if col_idx < 0 or orig_line[col_idx:col_idx + len(orig_op)] != orig_op:
                continue
            mutated_line = orig_line[:col_idx] + mut_op + orig_line[col_idx + len(orig_op):]
            if mutated_line == orig_line:
                continue

            mutants.append(
                DiffMutantSpec(
                    id="",  # assigned deterministically after sorting and capping
                    category=category,
                    language=language,
                    description=f"Flip {orig_op!r} -> {mut_op!r} at {rel_file}:{line_no}:{tok.col}",
                    file=rel_file,
                    line_no=line_no,
                    col=tok.col,
                    original_operator=orig_op,
                    mutated_operator=mut_op,
                    original_line=orig_line,
                    mutated_line=mutated_line,
                    package=pkg,
                    test_targets=targets,
                    priority=priority,
                )
            )
    return mutants


def _parse_unified_diff_added_lines(diff_text: str) -> dict[str, set[int]]:
    """Parse `git diff -U0 --no-color` output into {rel_path: {1-based added/modified line numbers}}."""
    added_by_file: dict[str, set[int]] = {}
    current_file: str | None = None
    cur_line = 0
    in_hunk = False
    hunk_re = re.compile(r"^@@ -\d+(?:,\d+)? \+(\d+)(?:,(\d+))? @@")

    for raw in diff_text.splitlines():
        if raw.startswith("diff --git "):
            current_file = None
            in_hunk = False
            continue
        if raw.startswith("+++ "):
            target = raw[4:].strip()
            if target == "/dev/null":
                current_file = None
            elif target.startswith("b/"):
                current_file = target[2:]
            else:
                current_file = target
            in_hunk = False
            continue
        if raw.startswith("@@ "):
            m = hunk_re.match(raw)
            if m and current_file is not None:
                start = int(m.group(1))
                count = 1 if m.group(2) is None else int(m.group(2))
                cur_line = start
                in_hunk = count > 0
            else:
                in_hunk = False
            continue
        if not in_hunk or current_file is None:
            continue
        if raw.startswith("+") and not raw.startswith("+++ "):
            added_by_file.setdefault(current_file, set()).add(cur_line)
            cur_line += 1
        elif raw.startswith("-") and not raw.startswith("--- "):
            continue
        elif raw.startswith(" "):
            cur_line += 1
    return added_by_file


def _resolve_diff_range(repo_root: Path, raw_range: str, head_only: bool) -> tuple[str, str, bool, list[str]]:
    """Normalize `--diff` spec into (display_range, target_ref, use_working_tree, git_diff_args)."""
    raw = raw_range.strip()
    if not raw:
        raise ValueError("--diff range must not be empty")

    if "..." in raw:
        left, right = raw.split("...", 1)
        left = left.strip() or "HEAD"
        right = right.strip() or "HEAD"
        mb_proc = _run_git(repo_root, ["merge-base", left, right], check=False)
        if mb_proc.returncode != 0:
            err = mb_proc.stderr.decode("utf-8", errors="replace").strip()
            raise ValueError(f"invalid --diff range {raw!r}: {err}")
        mb = mb_proc.stdout.decode("utf-8", errors="replace").strip()
        display_range = f"{left}...{right}"
        target_ref = right
        use_working_tree = (not head_only) and (right == "HEAD")
        diff_args = [mb] if use_working_tree else [f"{mb}..{right}"]
        return display_range, target_ref, use_working_tree, diff_args

    if ".." in raw:
        left, right = raw.split("..", 1)
        left = left.strip() or "HEAD"
        right = right.strip() or "HEAD"
        display_range = f"{left}..{right}"
        target_ref = right
    else:
        left = raw
        right = "HEAD"
        display_range = f"{left}..HEAD"
        target_ref = "HEAD"

    for rev in (left, right):
        chk = _run_git(repo_root, ["rev-parse", "--verify", f"{rev}^{{commit}}"], check=False)
        if chk.returncode != 0:
            err = chk.stderr.decode("utf-8", errors="replace").strip()
            raise ValueError(f"invalid git revision {rev!r} in --diff {raw!r}: {err}")

    use_working_tree = (not head_only) and (target_ref == "HEAD")
    diff_args = [left] if use_working_tree else [f"{left}..{right}"]
    return display_range, target_ref, use_working_tree, diff_args


def _read_file_for_diff(repo_root: Path, rel_file: str, target_ref: str, use_working_tree: bool) -> str | None:
    if use_working_tree:
        path = repo_root / rel_file
        if not path.is_file():
            return None
        return path.read_text(encoding="utf-8", errors="replace")
    proc = _run_git(repo_root, ["show", f"{target_ref}:{rel_file}"], check=False)
    if proc.returncode != 0:
        return None
    return proc.stdout.decode("utf-8", errors="replace")


def _assign_diff_mutant_ids(mutants: Sequence[DiffMutantSpec]) -> list[DiffMutantSpec]:
    assigned: list[DiffMutantSpec] = []
    for idx, m in enumerate(mutants, start=1):
        stem = re.sub(r"[^A-Za-z0-9]+", "_", Path(m.file).stem).strip("_") or "file"
        orig_tag = _OP_TAGS.get(m.original_operator, "op")
        mut_tag = _OP_TAGS.get(m.mutated_operator, "op")
        mid = f"D{idx:03d}_{stem}_L{m.line_no}_C{m.col}_{orig_tag}_to_{mut_tag}"
        assigned.append(
            DiffMutantSpec(
                id=mid,
                category=m.category,
                language=m.language,
                description=m.description,
                file=m.file,
                line_no=m.line_no,
                col=m.col,
                original_operator=m.original_operator,
                mutated_operator=m.mutated_operator,
                original_line=m.original_line,
                mutated_line=m.mutated_line,
                package=m.package,
                test_targets=m.test_targets,
                priority=m.priority,
            )
        )
    return assigned


def _diff_mutant_bucket(m: DiffMutantSpec) -> str:
    if m.language == "go":
        return m.package
    parent = Path(m.file).parent.as_posix()
    return parent if parent not in ("", ".") else "."


def _sample_diff_mutants_fair(
    candidates: Sequence[DiffMutantSpec],
    max_mutants: int,
) -> list[DiffMutantSpec]:
    """Deterministically sample up to max_mutants via per-priority Round-Robin over (package_or_dir, file)."""
    if len(candidates) <= max_mutants:
        return list(candidates)

    by_priority: dict[int, list[DiffMutantSpec]] = {}
    for m in candidates:
        by_priority.setdefault(m.priority, []).append(m)

    selected: list[DiffMutantSpec] = []
    for prio in sorted(by_priority.keys()):
        if len(selected) >= max_mutants:
            break
        pkg_files: dict[str, dict[str, list[DiffMutantSpec]]] = {}
        for m in by_priority[prio]:
            pkg_key = _diff_mutant_bucket(m)
            pkg_files.setdefault(pkg_key, {}).setdefault(m.file, []).append(m)

        pkg_queues: list[list[DiffMutantSpec]] = []
        for pkg_key in sorted(pkg_files.keys()):
            file_map = pkg_files[pkg_key]
            file_queues = [
                sorted(file_map[f], key=lambda item: (item.line_no, item.col, item.original_operator))
                for f in sorted(file_map.keys())
            ]
            pkg_ring: list[DiffMutantSpec] = []
            file_offsets = [0] * len(file_queues)
            remaining_in_pkg = sum(len(q) for q in file_queues)
            while remaining_in_pkg > 0:
                for idx, q in enumerate(file_queues):
                    pos = file_offsets[idx]
                    if pos < len(q):
                        pkg_ring.append(q[pos])
                        file_offsets[idx] = pos + 1
                        remaining_in_pkg -= 1
            pkg_queues.append(pkg_ring)

        pkg_offsets = [0] * len(pkg_queues)
        remaining_in_prio = sum(len(q) for q in pkg_queues)
        while len(selected) < max_mutants and remaining_in_prio > 0:
            for idx, q in enumerate(pkg_queues):
                if len(selected) >= max_mutants:
                    break
                pos = pkg_offsets[idx]
                if pos < len(q):
                    selected.append(q[pos])
                    pkg_offsets[idx] = pos + 1
                    remaining_in_prio -= 1

    return selected


def discover_diff_mutants(
    repo_root: Path,
    diff_range: str,
    *,
    max_mutants: int = DEFAULT_MAX_DIFF_MUTANTS,
    head_only: bool = False,
) -> tuple[list[DiffMutantSpec], dict]:
    """Collect and deterministically cap incremental boundary mutants for a git diff range."""
    if max_mutants <= 0:
        raise ValueError("--max-mutants must be >= 1")
    repo_root = repo_root.resolve()
    display_range, target_ref, use_working_tree, git_diff_args = _resolve_diff_range(
        repo_root, diff_range, head_only
    )
    diff_proc = _run_git(
        repo_root,
        ["-c", "core.quotePath=false", "diff", "-U0", "--no-color", *git_diff_args],
        check=False,
    )
    if diff_proc.returncode != 0:
        err = diff_proc.stderr.decode("utf-8", errors="replace").strip()
        raise ValueError(f"git diff failed for {display_range!r}: {err}")

    diff_text = diff_proc.stdout.decode("utf-8", errors="replace")
    added_by_file = _parse_unified_diff_added_lines(diff_text)

    all_candidates: list[DiffMutantSpec] = []
    for rel_file in sorted(added_by_file.keys()):
        if classify_diff_production_language(rel_file) is None:
            continue
        file_text = _read_file_for_diff(repo_root, rel_file, target_ref, use_working_tree)
        if file_text is None:
            continue
        all_candidates.extend(
            extract_diff_mutants_from_file(repo_root, rel_file, file_text, added_by_file[rel_file])
        )

    total_candidates = len(all_candidates)
    notes: list[dict] = []
    if total_candidates == 0:
        notes.append({
            "code": "NO_MUTABLE_DIFF_LINES",
            "message": f"No mutable boundary lines found in production diff for range {display_range}.",
        })
        selected: list[DiffMutantSpec] = []
    else:
        capped = _sample_diff_mutants_fair(all_candidates, max_mutants)
        if total_candidates > max_mutants:
            notes.append({
                "code": "DIFF_MUTANTS_CAPPED",
                "message": f"Selected {len(capped)} of {total_candidates} diff boundary mutant candidates (cap={max_mutants}).",
                "total_candidates": total_candidates,
                "max_mutants": max_mutants,
            })
        ordered = sorted(capped, key=lambda m: (m.file, m.line_no, m.col, m.original_operator))
        selected = _assign_diff_mutant_ids(ordered)

    meta = {
        "diff_range": display_range,
        "target_ref": target_ref,
        "use_working_tree": use_working_tree,
        "max_mutants": max_mutants,
        "total_candidates": total_candidates,
        "notes": notes,
    }
    return selected, meta


def apply_line_mutation(
    content: str,
    line_no: int,
    col: int,
    original_line: str,
    original_op: str,
    mutated_op: str,
) -> tuple[str, str | None]:
    """Apply an exact single-token boundary mutation at 1-based (line_no, col)."""
    if not original_op or original_op == mutated_op:
        return content, "INVALID_MUTANT"
    lines = content.splitlines(keepends=True)
    if line_no < 1 or line_no > len(lines):
        return content, "ANCHOR_MISSING"
    raw_line = lines[line_no - 1]
    eol = ""
    if raw_line.endswith("\r\n"):
        eol = "\r\n"
    elif raw_line.endswith("\n"):
        eol = "\n"
    body = raw_line[:-len(eol)] if eol else raw_line
    if body != original_line:
        return content, "ANCHOR_MISSING"
    idx = col - 1
    if idx < 0 or body[idx:idx + len(original_op)] != original_op:
        return content, "ANCHOR_MISSING"
    new_body = body[:idx] + mutated_op + body[idx + len(original_op):]
    lines[line_no - 1] = new_body + eol
    return "".join(lines), None


def classify_node_test_outcome(returncode: int, stdout: str, stderr: str, timed_out: bool) -> tuple[str, str]:
    """Classify a `node --test` execution into a strict mutation outcome."""
    if timed_out:
        return "TIMEOUT", "node --test exceeded per-mutant timeout"
    combined = f"{stdout}\n{stderr}"
    if returncode != 0 and any(
        marker in combined
        for marker in ("SyntaxError:", "ERR_MODULE_NOT_FOUND", "Cannot find module", "ReferenceError: Cannot access")
    ):
        lines = [line.strip() for line in combined.splitlines() if line.strip()]
        return "BUILD_ERROR", " | ".join(lines[:6])[:400]
    if returncode == 0:
        if re.search(r"(?:^|\n)[#ℹ]\s*tests\s+0\b", combined):
            return "NO_TESTS_MATCHED", "node --test executed zero tests"
        return "SURVIVED", "mapped JS/TS tests passed despite boundary mutation"
    fail_lines = [
        line.strip()
        for line in combined.splitlines()
        if "not ok " in line or "AssertionError" in line or "✖" in line or "ERR_ASSERTION" in line
    ]
    detail = fail_lines[0][:240] if fail_lines else f"exit={returncode}"
    return "KILLED", detail


def _go_package_has_tests(wt_dir: Path, package: str) -> bool:
    rel = package[2:] if package.startswith("./") else ("" if package == "." else package)
    pkg_dir = wt_dir / rel if rel else wt_dir
    if not pkg_dir.is_dir():
        return False
    return any(p.is_file() and p.name.endswith("_test.go") for p in pkg_dir.iterdir())


def _execute_diff_mutant_in_worktree(
    wt_dir: Path,
    mutant: DiffMutantSpec,
    timeout_seconds: float,
    go_env: dict[str, str],
    build_parallelism: int,
    has_go_tests: dict[str, bool],
    resolved_js_tests: dict[str, tuple[str, ...]],
) -> DiffMutantResult:
    started = time.monotonic()

    if mutant.language == "go":
        if not has_go_tests.get(mutant.package, False):
            return DiffMutantResult(
                id=mutant.id,
                category=mutant.category,
                language=mutant.language,
                file=mutant.file,
                line_no=mutant.line_no,
                col=mutant.col,
                original_operator=mutant.original_operator,
                mutated_operator=mutant.mutated_operator,
                original_line=mutant.original_line,
                mutated_line=mutant.mutated_line,
                package=mutant.package,
                test_regex="",
                test_targets=[mutant.package],
                status="NO_TESTS_MATCHED",
                duration_seconds=round(time.monotonic() - started, 3),
                detail=f"no *_test.go files found in package {mutant.package}",
            )
    else:
        js_tests = resolved_js_tests.get(mutant.file, ())
        if not js_tests:
            return DiffMutantResult(
                id=mutant.id,
                category=mutant.category,
                language=mutant.language,
                file=mutant.file,
                line_no=mutant.line_no,
                col=mutant.col,
                original_operator=mutant.original_operator,
                mutated_operator=mutant.mutated_operator,
                original_line=mutant.original_line,
                mutated_line=mutant.mutated_line,
                package="",
                test_regex="",
                test_targets=[],
                status="NO_TESTS_MATCHED",
                duration_seconds=round(time.monotonic() - started, 3),
                detail=f"no mapped JS/TS test files found for {mutant.file}",
            )

    target_path = wt_dir / mutant.file
    if not target_path.is_file():
        return DiffMutantResult(
            id=mutant.id,
            category=mutant.category,
            language=mutant.language,
            file=mutant.file,
            line_no=mutant.line_no,
            col=mutant.col,
            original_operator=mutant.original_operator,
            mutated_operator=mutant.mutated_operator,
            original_line=mutant.original_line,
            mutated_line=mutant.mutated_line,
            package=mutant.package,
            test_regex="",
            test_targets=list(mutant.test_targets),
            status="ANCHOR_MISSING",
            duration_seconds=round(time.monotonic() - started, 3),
            detail=f"target file not found: {mutant.file}",
        )

    original_text = target_path.read_text(encoding="utf-8")
    mutated_text, err_status = apply_line_mutation(
        original_text,
        mutant.line_no,
        mutant.col,
        mutant.original_line,
        mutant.original_operator,
        mutant.mutated_operator,
    )
    if err_status is not None:
        return DiffMutantResult(
            id=mutant.id,
            category=mutant.category,
            language=mutant.language,
            file=mutant.file,
            line_no=mutant.line_no,
            col=mutant.col,
            original_operator=mutant.original_operator,
            mutated_operator=mutant.mutated_operator,
            original_line=mutant.original_line,
            mutated_line=mutant.mutated_line,
            package=mutant.package,
            test_regex="",
            test_targets=list(mutant.test_targets),
            status=err_status,
            duration_seconds=round(time.monotonic() - started, 3),
            detail=f"line mutation failed ({err_status}) at {mutant.file}:{mutant.line_no}:{mutant.col}",
        )

    try:
        target_path.write_text(mutated_text, encoding="utf-8")
        if mutant.language == "go":
            go_timeout_secs = max(1, math.ceil(timeout_seconds))
            cmd = [
                "go",
                "test",
                "-trimpath",
                "-ldflags=-s -w",
                f"-p={max(1, build_parallelism)}",
                "-failfast",
                "-count=1",
                f"-timeout={go_timeout_secs}s",
                mutant.package,
            ]
            targets_used = [mutant.package]
            returncode, stdout, stderr, timed_out = _run_process_group_command(
                cmd,
                cwd=wt_dir,
                env=go_env,
                timeout_seconds=timeout_seconds,
            )
            status, detail = classify_go_test_outcome(returncode, stdout, stderr, timed_out=timed_out)
        else:
            js_tests = resolved_js_tests.get(mutant.file, ())
            targets_used = list(js_tests)
            cmd = ["node", "--test", *js_tests]
            try:
                returncode, stdout, stderr, timed_out = _run_process_group_command(
                    cmd,
                    cwd=wt_dir,
                    timeout_seconds=timeout_seconds,
                )
                status, detail = classify_node_test_outcome(returncode, stdout, stderr, timed_out=timed_out)
            except FileNotFoundError:
                status, detail = "ERROR", "node executable not found on PATH"

        return DiffMutantResult(
            id=mutant.id,
            category=mutant.category,
            language=mutant.language,
            file=mutant.file,
            line_no=mutant.line_no,
            col=mutant.col,
            original_operator=mutant.original_operator,
            mutated_operator=mutant.mutated_operator,
            original_line=mutant.original_line,
            mutated_line=mutant.mutated_line,
            package=mutant.package,
            test_regex="",
            test_targets=targets_used,
            status=status,
            duration_seconds=round(time.monotonic() - started, 3),
            detail=detail,
        )
    finally:
        target_path.write_text(original_text, encoding="utf-8")


def _order_diff_mutants_for_scheduling(mutants: Sequence[DiffMutantSpec]) -> list[DiffMutantSpec]:
    by_bucket: dict[str, list[DiffMutantSpec]] = {}
    for spec in mutants:
        bucket = spec.package if spec.language == "go" else f"js:{spec.file}"
        by_bucket.setdefault(bucket, []).append(spec)
    bucket_order = sorted(
        by_bucket.keys(),
        key=lambda b: (PACKAGE_SCHEDULE_PRIORITY.get(b, 50), b),
    )
    interleaved: list[DiffMutantSpec] = []
    while any(by_bucket[b] for b in bucket_order):
        for b in bucket_order:
            if by_bucket[b]:
                interleaved.append(by_bucket[b].pop(0))
    return interleaved


def _build_ch12_diff_report(
    *,
    meta: dict,
    ordered_results: Sequence[DiffMutantResult],
    duration_seconds: float,
    warmup_seconds: float,
    workers_used: int,
    timeout_seconds: float,
    extra_notes: Sequence[dict] = (),
) -> dict:
    notes = list(meta.get("notes", ()))
    notes.extend(extra_notes)

    total = len(ordered_results)
    killed = sum(1 for r in ordered_results if r.status == "KILLED")
    survived = sum(1 for r in ordered_results if r.status == "SURVIVED")
    errors = total - killed - survived
    kill_rate = round((killed * 100.0) / total, 2) if total else 0.0

    soft_partial_statuses = {"NO_TESTS_MATCHED", "TIMEOUT"}
    findings: list[dict] = []
    for r in ordered_results:
        if r.status == "KILLED":
            continue
        is_fixable = r.status == "SURVIVED"
        is_soft_partial = r.status in soft_partial_statuses
        findings.append({
            "code": "MUTANT_SURVIVED" if is_fixable else f"MUTANT_{r.status}",
            "severity": "warning" if is_soft_partial else "error",
            "fixable": is_fixable,
            "id": r.id,
            "file": r.file,
            "line_no": r.line_no,
            "col": r.col,
            "language": r.language,
            "status": r.status,
            "original_operator": r.original_operator,
            "mutated_operator": r.mutated_operator,
            "original_line": r.original_line,
            "mutated_line": r.mutated_line,
            "message": r.detail or f"mutant {r.id} ended with status {r.status}",
            "suggested_action": (
                "Add or tighten unit test assertions covering this boundary condition."
                if is_fixable
                else "Inspect test mapping, build errors, or per-mutant timeout configuration."
            ),
        })

    fixable_count = sum(1 for f in findings if f["fixable"])
    non_fixable_count = len(findings) - fixable_count
    has_error = any(f["severity"] == "error" for f in findings)

    if has_error:
        status = "failed"
    elif findings:
        status = "partial"
    else:
        status = "passed"
    ok = status != "failed"
    stop_condition_met = ok and fixable_count == 0

    return {
        "schema_version": CH12_SCHEMA_VERSION,
        "tool": CH12_TOOL_NAME,
        "mode": "diff",
        "diff_range": meta["diff_range"],
        "max_mutants": meta["max_mutants"],
        "total_candidates": meta["total_candidates"],
        "ok": ok,
        "status": status,
        "stop_condition_met": stop_condition_met,
        "total": total,
        "killed": killed,
        "survived": survived,
        "errors": errors,
        "kill_rate_pct": kill_rate,
        "duration_seconds": duration_seconds,
        "warmup_seconds": warmup_seconds,
        "workers_used": workers_used,
        "timeout_seconds": timeout_seconds,
        "summary": {
            "total_findings": len(findings),
            "fixable": fixable_count,
            "non_fixable": non_fixable_count,
            "notes": len(notes),
        },
        "findings": findings,
        "notes": notes,
        "results": [asdict(r) for r in ordered_results],
    }


def run_diff_mutation_audit(
    repo_root: Path,
    diff_range: str,
    *,
    max_mutants: int = DEFAULT_MAX_DIFF_MUTANTS,
    workers: int = DEFAULT_MAX_WORKERS,
    timeout_seconds: float = DEFAULT_DIFF_MUTANT_TIMEOUT_SECONDS,
    head_only: bool = False,
    only_csv: str | None = None,
    tmp_root: str | Path = "/tmp",
) -> dict:
    """Execute incremental boundary mutations extracted from a git diff range inside isolated /tmp worktrees."""
    total_start = time.monotonic()
    selected, meta = discover_diff_mutants(
        repo_root,
        diff_range,
        max_mutants=max_mutants,
        head_only=head_only,
    )
    if only_csv:
        wanted = [tok.strip() for tok in only_csv.split(",") if tok.strip()]
        by_id = {m.id: m for m in selected}
        missing = [w for w in wanted if w not in by_id]
        if missing:
            raise ValueError(f"unknown diff mutant id(s): {', '.join(missing)}")
        selected = [by_id[w] for w in wanted]

    if not selected:
        return _build_ch12_diff_report(
            meta=meta,
            ordered_results=[],
            duration_seconds=round(time.monotonic() - total_start, 3),
            warmup_seconds=0.0,
            workers_used=0,
            timeout_seconds=timeout_seconds,
        )

    scheduled = _order_diff_mutants_for_scheduling(selected)
    effective_workers = max(1, min(workers, len(scheduled)))
    go_env = os.environ.copy()
    go_env.setdefault("CGO_ENABLED", "0")
    cpu_count = os.cpu_count() or 4
    build_parallelism = max(2, cpu_count // effective_workers)
    worker_go_env = go_env.copy()
    worker_go_env["GOMAXPROCS"] = str(build_parallelism)

    results_by_id: dict[str, DiffMutantResult] = {}
    warmup_seconds = 0.0
    extra_notes: list[dict] = []

    with TempWorktreePool(
        repo_root,
        effective_workers,
        ref=meta["target_ref"],
        sync_working_tree=meta["use_working_tree"],
        tmp_root=tmp_root,
        include_js_ts=True,
    ) as worktrees:
        probe_wt = worktrees[0]
        go_pkgs = sorted({m.package for m in scheduled if m.language == "go"})
        has_go_tests = {pkg: _go_package_has_tests(probe_wt, pkg) for pkg in go_pkgs}
        tested_go_pkgs = [pkg for pkg in go_pkgs if has_go_tests[pkg]]
        if tested_go_pkgs:
            warmup_seconds = _prewarm_go_build_cache(probe_wt, tested_go_pkgs, go_env)

        js_files = sorted({m.file for m in scheduled if m.language != "go"})
        resolved_js_tests: dict[str, tuple[str, ...]] = {}
        for jf in js_files:
            mapped = resolve_js_test_files(probe_wt, jf)
            resolved_js_tests[jf] = mapped
            if not mapped:
                extra_notes.append({
                    "code": "NO_MAPPED_JS_TEST",
                    "file": jf,
                    "message": f"No mapped JS/TS test runner files found for {jf}.",
                })

        if effective_workers == 1:
            for spec in scheduled:
                res = _execute_diff_mutant_in_worktree(
                    probe_wt,
                    spec,
                    timeout_seconds,
                    go_env,
                    cpu_count,
                    has_go_tests,
                    resolved_js_tests,
                )
                results_by_id[res.id] = res
        else:
            wt_pool: queue.Queue[Path] = queue.Queue()
            for wt in worktrees:
                wt_pool.put(wt)
            pkg_sems: dict[str, threading.Semaphore] = {
                "./internal/httpserver": threading.Semaphore(1),
                "./internal/database": threading.Semaphore(2),
            }

            def _run_one(spec: DiffMutantSpec) -> DiffMutantResult:
                sem = pkg_sems.get(spec.package) if spec.language == "go" else None
                if sem is not None:
                    sem.acquire()
                try:
                    wt = wt_pool.get()
                    try:
                        return _execute_diff_mutant_in_worktree(
                            wt,
                            spec,
                            timeout_seconds,
                            worker_go_env,
                            build_parallelism,
                            has_go_tests,
                            resolved_js_tests,
                        )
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

    ordered_results = [results_by_id[m.id] for m in selected]
    return _build_ch12_diff_report(
        meta=meta,
        ordered_results=ordered_results,
        duration_seconds=round(time.monotonic() - total_start, 3),
        warmup_seconds=warmup_seconds,
        workers_used=effective_workers,
        timeout_seconds=timeout_seconds,
        extra_notes=extra_notes,
    )


def format_diff_text_report(report: dict) -> str:
    lines = [
        f"Diff Mutation Audit ({report['diff_range']}): status={report['status']} "
        f"{report['killed']}/{report['total']} KILLED ({report['kill_rate_pct']:.2f}%), "
        f"survived={report['survived']}, errors={report['errors']}, "
        f"candidates={report['total_candidates']}, elapsed={report['duration_seconds']:.2f}s",
        "-" * 108,
    ]
    if report["results"]:
        lines.append(f"{'ID':<42} {'STATUS':<16} {'TIME':>7}  {'TARGET'}")
        lines.append("-" * 108)
        for item in report["results"]:
            status = item["status"]
            lines.append(
                f"{item['id']:<42} {status:<16} {item['duration_seconds']:>6.2f}s  "
                f"{item['file']}:{item['line_no']}:{item['col']} ({item['original_operator']} -> {item['mutated_operator']})"
            )
            if status != "KILLED" and item.get("detail"):
                lines.append(f"    detail: {item['detail']}")
        lines.append("-" * 108)
    for note in report.get("notes", []):
        lines.append(f"NOTE [{note['code']}]: {note['message']}")
    lines.append(f"RESULT: {report['status'].upper()} (stop_condition_met={report['stop_condition_met']})")
    return "\n".join(lines)


def main(argv: Sequence[str] | None = None) -> int:
    _install_signal_handlers()
    args = build_arg_parser().parse_args(argv)

    if args.diff_range:
        if args.list_mutants:
            try:
                selected, meta = discover_diff_mutants(
                    repo_root=args.repo,
                    diff_range=args.diff_range,
                    max_mutants=args.max_mutants,
                    head_only=args.head_only,
                )
            except ValueError as exc:
                print(f"[ERROR] {exc}", file=sys.stderr)
                return 2
            if args.as_json:
                payload = {
                    "schema_version": CH12_SCHEMA_VERSION,
                    "tool": CH12_TOOL_NAME,
                    "mode": "diff",
                    "diff_range": meta["diff_range"],
                    "max_mutants": meta["max_mutants"],
                    "total_candidates": meta["total_candidates"],
                    "selected": len(selected),
                    "notes": meta["notes"],
                    "mutants": [asdict(m) for m in selected],
                }
                print(json.dumps(payload, indent=2, ensure_ascii=False))
            else:
                for m in selected:
                    target = m.package if m.language == "go" else (",".join(m.test_targets) or "<unmapped>")
                    print(f"{m.id}\t{m.category}\t{m.file}:{m.line_no}:{m.col}\t{target}\t{m.original_operator}->{m.mutated_operator}")
            return 0

        try:
            report = run_diff_mutation_audit(
                repo_root=args.repo,
                diff_range=args.diff_range,
                max_mutants=args.max_mutants,
                workers=max(1, args.workers),
                timeout_seconds=max(0.1, args.timeout),
                head_only=args.head_only,
                only_csv=args.only or None,
            )
        except ValueError as exc:
            print(f"[ERROR] {exc}", file=sys.stderr)
            return 2
        if args.as_json:
            print(json.dumps(report, indent=2, ensure_ascii=False))
        else:
            print(format_diff_text_report(report))
        return 0 if report["ok"] else 1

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
        timeout_seconds=max(0.1, args.timeout),
        sync_working_tree=(not args.head_only) and (args.ref == "HEAD"),
    )
    if args.as_json:
        print(json.dumps(report, indent=2, ensure_ascii=False))
    else:
        print(format_text_report(report))
    return 0 if report["ok"] else 1


if __name__ == "__main__":
    if hasattr(signal, "SIGPIPE"):
        signal.signal(signal.SIGPIPE, signal.SIG_DFL)
    raise SystemExit(main())
