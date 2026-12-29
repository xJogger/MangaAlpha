#!/usr/bin/env python3
"""Schema v2 HMAC-attested verification gate receipt library (WP3).

Provides anti-forgery local HMAC-SHA256 signing, clean-worktree + tree_oid
binding, per-slot Android KVM accumulation, and strict metric + blast-radius
verification for all 8 formal release verification gates.

Local attestation key location:
  ``${MA_GATE_RECEIPTS_DIR:-$HOME/.local/share/fake-komga-115/gate-receipts}/.attest.key``
  (directory mode 0700, key & receipt files mode 0600).
"""

from __future__ import annotations

import argparse
from contextlib import contextmanager
from datetime import datetime, timezone
import hashlib
import hmac
import json
import math
import os
from pathlib import Path
import re
import secrets
import socket
import subprocess
import sys
import tempfile
from typing import Any, Iterable, Iterator

try:
    import fcntl  # type: ignore[import-not-found]
except ImportError:  # pragma: no cover - non-POSIX fallback
    fcntl = None  # type: ignore[assignment]

_GATE_LIB_DIR = str(Path(__file__).resolve().parent)
if _GATE_LIB_DIR not in sys.path:
    sys.path.insert(0, _GATE_LIB_DIR)

try:
    import gate_inheritance_policy as _inheritance_policy  # type: ignore[import-not-found]
except ModuleNotFoundError as _policy_exc:
    if (
        _policy_exc.name != "gate_inheritance_policy"
        or (Path(__file__).resolve().parent / "gate_inheritance_policy.py").is_file()
    ):
        raise
    # BESTBEFORE(v4.12.0): Legacy single-file temp-repo fixtures in test_privacy_and_gates.py copy only
    # gate_attestation.py without sibling helper modules; degrade fail-closed when sibling file is absent.
    _inheritance_policy = None


SCHEMA_VERSION = 2
ATTEST_KEY_FILENAME = ".attest.key"
DEFAULT_RECEIPTS_REL = os.path.join(".local", "share", "fake-komga-115", "gate-receipts")

GATE_ORDER: tuple[str, ...] = (
    "fast_ci",
    "go_race",
    "cpp_fuzz_60s",
    "web_e2e_dual",
    "real_bubble_5a",
    "android_kvm_smoke",
    "gcp_arm64_heavy",
    "local_real_upgrade_canary",
)

REQUIRED_ANDROID_KVM_SLOTS: tuple[str, ...] = (
    "api23:eink",
    "api34:eink",
    "api34:standard",
)

ANDROID_KVM_SLOT_EXPECTATIONS: dict[str, tuple[int, str]] = {
    "api23:eink": (23, "eink"),
    "api34:eink": (34, "eink"),
    "api34:standard": (34, "standard"),
}

GCP_GO_FUZZ_SUBSTAGES: tuple[str, ...] = (
    "go-fuzz:archive",
    "go-fuzz:extmeta",
    "go-fuzz:natsort",
    "go-fuzz:kobo",
    "go-fuzz:cd2watch",
    "go-fuzz:cjk",
)

GCP_STAGE_ORDER: tuple[str, ...] = (
    *GCP_GO_FUZZ_SUBSTAGES,
    "cpp-fuzz",
    "soak",
    "resource-matrix",
    "docker",
    "apk",
)

GCP_HEAVY_ALL_STAGES: frozenset[str] = frozenset(GCP_STAGE_ORDER)
GCP_LEGACY_10_STAGES: frozenset[str] = frozenset(s for s in GCP_STAGE_ORDER if s != "resource-matrix")
GCP_FUZZ_STAGES: frozenset[str] = frozenset((*GCP_GO_FUZZ_SUBSTAGES, "cpp-fuzz"))

REQUIRED_CANARY_BACKUP_TRACKS: tuple[str, ...] = (
    "adjacent",
    "cross_era_v470",
)

CANARY_STANDARD_CONVERGENCE_LIMIT_MS = 300000
CANARY_FTS_ERA_CONVERGENCE_LIMIT_MS = 420000
CANARY_FTS_ERA_TRACK_PREFIX = "fts_era"
CANARY_TRACK_CONVERGENCE_FIELDS: tuple[str, ...] = (
    "core_migration_ms",
    "upgrade_gate_ms",
    "full_fts_ms",
)

# Blocks general untouched-subtree ancestor inheritance in verify_receipts:
# - fast_ci NEVER inherits across commits under any circumstance;
# - local_real_upgrade_canary never inherits on any production/doc/config/runner change, and is
#   narrowly eligible ONLY for 100% pure-unit-test deltas via PURE_TEST_ONLY_INHERITABLE_GATES.
NON_INHERITABLE_GATES: frozenset[str] = frozenset({
    "fast_ci",
    "local_real_upgrade_canary",
})

INHERITABLE_GATES: tuple[str, ...] = (
    "go_race",
    "cpp_fuzz_60s",
    "web_e2e_dual",
    "real_bubble_5a",
    "android_kvm_smoke",
    "gcp_arm64_heavy",
)

MAX_ANCESTOR_SEARCH_WITH_BASE = 50
MAX_ANCESTOR_SEARCH_NO_BASE = 20

FAST_CI_REQUIRED_RC_KEYS: tuple[str, ...] = (
    "privacy_rc",
    "ui_bundle_rc",
    "node_tests_rc",
    "py_tests_rc",
    "go_vet_rc",
    "go_vet_windows_rc",
)

RE_FULL_SHA = re.compile(r"^[0-9a-fA-F]{40}$")
RE_HEX_64 = re.compile(r"^[0-9a-fA-F]{64}$")
RE_LOWER_HEX_64 = re.compile(r"^[0-9a-f]{64}$")
RE_RELEASE_ANY_TAG = re.compile(r"^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$")
RE_RELEASE_ANDROID_TAG = re.compile(r"^v(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]?)\.(0|[1-9][0-9]?)$")
_RE_SEMVER_PREFIX_TAG = re.compile(r"^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-.+)?$")

REQUIRED_REAL_BUBBLE_SHEET_PREFIXES: tuple[str, ...] = (
    "web-chromium/",
    "web-webkit/",
    "android/",
)

# Visual audit report validation patterns for real_bubble_5a PARTIAL -> PASS promotion.
_VISUAL_AUDIT_FORBIDDEN_WORD_RE = re.compile(
    r"\b(?:FAIL|FAILED|REJECTED|BLOCKED|TBD|TODO|FIXME|PENDING|AWAITING_VISUAL_AUDIT)\b",
    re.IGNORECASE,
)
_VISUAL_AUDIT_FORBIDDEN_EN_NEG_RE = re.compile(
    r"\b(?:NOT(?:[\s_-]+YET)?|NEVER|CANNOT|NO[\s_-]+LONGER)[\s_-]+"
    r"(?:PASS(?:ED)?|APPROVED?|SIGNED(?:[\s_-]+OFF)?|OK|VERIF(?:Y|IED))\b"
    r"|\b(?:DISAPPROVED|UNAPPROVED|UNVERIFIED)\b",
    re.IGNORECASE,
)
_VISUAL_AUDIT_FORBIDDEN_ZH_RE = re.compile(
    r"尚未(?:通过|签字|审核|复核|批准|放行)"
    r"|暂未(?:通过|签字|审核|复核|批准|放行)"
    r"|未(?:能通过|获通过|通过|签字|审核|复核|批准|放行)"
    r"|不(?:可通过|予通过|通过|予放行|批准|同意放行|予签字)"
    r"|无法通过|拒绝通过|拒绝放行|拒绝签字|驳回|打回"
    r"|待审|待复核|待签字|待确认|待定|占位符"
)
_VISUAL_AUDIT_UNCHECKED_BOX_RE = re.compile(r"^\s*[-*+]\s*\[\s\]")
_VISUAL_AUDIT_APPROVAL_RE = re.compile(
    r"(?:\b(?:PASS|PASSED|APPROVED|SIGNED|OK|VERIFIED)\b|已签字|签字通过|审查通过|复核通过|同意放行|通过)",
    re.IGNORECASE,
)
_VISUAL_AUDIT_S1_EXPLICIT_RE = re.compile(
    r"(?:一级\s*(?:(?:视觉)?(?:审查|强审|验收|签字)|Neon\b|Verify\b)|Level\s*1\b|Stage\s*1\b|Primary\s+Visual\s+Audit)",
    re.IGNORECASE,
)
_VISUAL_AUDIT_S1_ROLE_RE = re.compile(
    r"(?:一级\s*(?:(?:视觉)?(?:审查|强审|验收|签字)|Neon\b|Verify\b)|Level\s*1\b|Stage\s*1\b|Primary\s+Visual\s+Audit|\bNeon\b|\bVerify\b)",
    re.IGNORECASE,
)
_VISUAL_AUDIT_S2_ROLE_RE = re.compile(
    r"(?:二级(?:独立)?(?:复核|审查|强审|签字)|Level\s*2\b|Stage\s*2\b|Independent\s+Review|主控|\bCoordinator\b)",
    re.IGNORECASE,
)
_ZERO_COUNT_GUARD_PREFIX_RE = re.compile(
    r"(?:(?:\b(?:case|page|sheet|part|stage|step|hop|item|id|row|col|idx|index|test|bubble|panel|not|no\.?))\s+$"
    r"|(?:第|非|不[为是]?)\s*$)",
    re.IGNORECASE,
)
_VISUAL_AUDIT_BENIGN_EN_PREFIX_ZERO_RE = re.compile(
    r"(?<![0-9A-Za-z_.#-])"
    r"[*`]{0,2}(?P<zero>0(?![0-9.])|(?:zero|no)\b|零|无(?:任何)?)[*`]{0,2}"
    r"\s*(?:[项处个条张例起件]\s*)?"
    r"[*`]{0,2}(?<![A-Za-z0-9_])FAIL(?:ED|S|URE|URES)?(?![A-Za-z0-9_])[*`]{0,2}"
    r"(?:\s*[项处个条张例起件])?",
    re.IGNORECASE,
)
_VISUAL_AUDIT_BENIGN_EN_SUFFIX_ZERO_RE = re.compile(
    r"(?<![A-Za-z0-9_])FAIL(?:ED|S|URE|URES)?(?![A-Za-z0-9_])"
    r"(?:\s+count)?"
    r"(?:"
    r"\s*[:=：]\s*[*`]{0,2}0(?![0-9.])[*`]{0,2}(?:\s*[项处个条张例起件])?(?=$|\s*(?:$|[,;|)\]）)。，；、/]))"
    r"|\s*\(\s*0(?![0-9.])\s*\)"
    r"|\s+0(?![0-9.])\s*[项处个条张例起件]"
    r")",
    re.IGNORECASE,
)
_VISUAL_AUDIT_BENIGN_ZH_PREFIX_ZERO_RE = re.compile(
    r"(?<![0-9A-Za-z_.#-])"
    r"[*`]{0,2}(?P<zero>0(?![0-9.])|零|无(?:任何)?)[*`]{0,2}"
    r"\s*(?:[项处个条张例起件]\s*)?"
    r"[*`]{0,2}(?:未通过|不通过|待审|待复核|待签字|待确认|未审核|未复核|占位符)[*`]{0,2}"
    r"(?:\s*[项处个条张例起件])?"
)
_VISUAL_AUDIT_BENIGN_ZH_SUFFIX_ZERO_RE = re.compile(
    r"(?:未通过|不通过|待审|待复核|待签字|待确认|未审核|未复核|占位符)"
    r"(?:[项处个条张例起件]?(?:数|数量)?)?"
    r"(?:"
    r"\s*[:=：]\s*[*`]{0,2}0(?![0-9.])[*`]{0,2}(?:\s*[项处个条张例起件])?(?=$|\s*(?:$|[,;|)\]）)。，；、/]))"
    r"|\s*\(\s*0(?![0-9.])\s*\)"
    r"|\s+0(?![0-9.])\s*[项处个条张例起件]"
    r")"
)


class AttestationError(ValueError):
    """Raised when attestation preconditions or signing inputs are invalid."""


def compile_glob(pattern: str) -> re.Pattern[str]:
    """Compile a repository-relative glob pattern into a regex."""
    norm = pattern.replace("\\", "/").strip()
    flags = 0
    if norm.startswith("(?i)"):
        flags = re.IGNORECASE
        norm = norm[4:]
    root_anchored = False
    if norm.startswith("./"):
        root_anchored = True
        norm = norm[2:]
    is_basename_wildcard = (not root_anchored) and ("/" not in norm) and ("*" in norm or "?" in norm)
    out: list[str] = ["^(?:.*/)?" if is_basename_wildcard else "^"]
    i = 0
    n = len(norm)
    while i < n:
        if norm[i : i + 3] == "**/":
            out.append("(?:.*/)?")
            i += 3
        elif norm[i : i + 3] == "/**" and i + 3 == n:
            out.append("/.*")
            i += 3
        elif norm[i : i + 2] == "**":
            out.append(".*")
            i += 2
        elif norm[i] == "*":
            out.append("[^/]*")
            i += 1
        elif norm[i] == "?":
            out.append("[^/]")
            i += 1
        else:
            out.append(re.escape(norm[i]))
            i += 1
    out.append("$")
    return re.compile("".join(out), flags)


def normalize_repo_path(rel_path: str) -> str:
    """Normalize a repository-relative path without stripping leading dots (e.g. .dockerignore)."""
    norm = rel_path.replace("\\", "/").strip()
    while norm.startswith("./"):
        norm = norm[2:]
    while norm.startswith("/"):
        norm = norm[1:]
    return norm


# Blast-radius path rules for non-GCP gates (shared with compute-required-gates.py and ancestor inheritance).
GATE_PATH_RULES: dict[str, tuple[str, ...]] = {
    "go_race": (
        "cmd/**",
        "internal/**",
        "mobile/**",
        "tests/contracts/**",
        "tests/contracts/eink_offload/**",
        "go.mod",
        "go.sum",
    ),
    "cpp_fuzz_60s": (
        "android/app/src/main/jni/**",
        "web/reader/public/models/*.wasm",
    ),
    "web_e2e_dual": (
        "web/reader/**",
        "internal/httpserver/**",
        "internal/archive/**",
        "internal/kobo/**",
        "internal/thumbnail/**",
        "cmd/server/**",
    ),
    "real_bubble_5a": (
        "android/app/src/main/jni/bubble_*",
        "web/reader/apply-host.py",
        "scripts/build-bubble-wasm.sh",
        "web/reader/host/*Bubble*",
        "web/reader/host/ReaderBubble*",
        "web/reader/host/Bubble*",
        "web/reader/host/ReaderSwipeGesture.ts",
        "(?i)web/reader/**/*bubble*",
        "(?i)android/app/src/main/jni/**/*bubble*",
        "(?i)**/jni/**/*bubble*",
        "(?i)android/**/*bubble*",
        "*NaturalBubble*",
        "*.mabm",
        "**/bubble_core.wasm",
        "android/**/reader/bubble/**",
        "android/**/reader/**/*Bubble*",
        "android/**/NativeReaderActivity.kt",
        "android/**/PagerViewer.kt",
        "android/**/WebtoonViewer.kt",
        "android/**/ReaderOverlay*",
        "android/**/*PageActions*",
    ),
    "android_kvm_smoke": (
        "android/**",
        "mobile/**",
        "go.mod",
        "web/reader/**",
    ),
}

# Runner scripts whose modification must invalidate ancestor receipt inheritance for the corresponding gate.
GATE_RUNNER_EXTRA_RULES: dict[str, tuple[str, ...]] = {
    "go_race": ("scripts/go-test-race.sh",),
    "cpp_fuzz_60s": (
        "scripts/heavy-verify/run-all.sh",
        "scripts/heavy-verify/cpp_fuzz_runner.sh",
    ),
    "web_e2e_dual": (
        "scripts/verify-web-e2e-dual.sh",
        "scripts/build-reader.sh",
    ),
    "real_bubble_5a": (
        "scripts/verify-real-bubble-suite.sh",
        "scripts/lib/real_bubble_ratchet.py",
        "scripts/verify-android-real-bubble.sh",
        "scripts/lib/android_harness/**",
        "scripts/build-reader.sh",
    ),
    "android_kvm_smoke": (
        "scripts/verify-android-kvm-matrix.sh",
        "scripts/android*smoke*",
        "scripts/verify-android-emu-smoke.sh",
        "scripts/lib/android_harness/**",
    ),
}

# Ordered 11-stage positive blast-radius rules for gcp_arm64_heavy
# (6 Go fuzz packages + cpp-fuzz + soak + resource-matrix + docker + apk).
GCP_STAGE_PATH_RULES: dict[str, dict[str, tuple[str, ...]]] = {
    "go-fuzz:archive": {
        "include": (
            "internal/archive/**",
            "internal/cryptwrap/**",
            "internal/gdrive/**",
            "internal/remotemount/**",
            "internal/database/models.go",
            "internal/cjk/**",
            "internal/natsort/**",
            "internal/localfs/**",
            "internal/importedcover/**",
            "go.mod",
            "go.sum",
            "scripts/heavy-verify/go_fuzz_runner.sh",
            "scripts/heavy-verify/run-all.sh",
        ),
        "exclude": (
            "**/*.md",
            "internal/cryptwrap/**/*_test.go",
            "internal/gdrive/**/*_test.go",
            "internal/remotemount/**/*_test.go",
            "internal/cjk/**/*_test.go",
            "internal/natsort/**/*_test.go",
            "internal/localfs/**/*_test.go",
            "internal/importedcover/**/*_test.go",
        ),
    },
    "go-fuzz:extmeta": {
        "include": (
            "internal/extmeta/**",
            "internal/bangumi/**",
            "internal/cjk/**",
            "internal/natsort/**",
            "internal/netguard/**",
            "go.mod",
            "go.sum",
            "scripts/heavy-verify/go_fuzz_runner.sh",
            "scripts/heavy-verify/run-all.sh",
        ),
        "exclude": (
            "**/*.md",
            "internal/bangumi/**/*_test.go",
            "internal/cjk/**/*_test.go",
            "internal/natsort/**/*_test.go",
            "internal/netguard/**/*_test.go",
        ),
    },
    "go-fuzz:natsort": {
        "include": (
            "internal/natsort/**",
            "go.mod",
            "go.sum",
            "scripts/heavy-verify/go_fuzz_runner.sh",
            "scripts/heavy-verify/run-all.sh",
        ),
        "exclude": (
            "**/*.md",
        ),
    },
    "go-fuzz:kobo": {
        "include": (
            "internal/kobo/**",
            "internal/einkimg/**",
            "internal/archive/**",
            "internal/cryptwrap/**",
            "internal/gdrive/**",
            "internal/remotemount/**",
            "internal/database/**",
            "internal/cache/**",
            "internal/id/**",
            "internal/httpserver/kobo*.go",
            "internal/httpserver/server.go",
            "internal/httpserver/auth*.go",
            "internal/cjk/**",
            "internal/natsort/**",
            "internal/localfs/**",
            "go.mod",
            "go.sum",
            "scripts/heavy-verify/go_fuzz_runner.sh",
            "scripts/heavy-verify/run-all.sh",
        ),
        "exclude": (
            "**/*.md",
            "internal/archive/**/*_test.go",
            "internal/cryptwrap/**/*_test.go",
            "internal/gdrive/**/*_test.go",
            "internal/remotemount/**/*_test.go",
            "internal/database/**/*_test.go",
            "internal/cache/**/*_test.go",
            "internal/id/**/*_test.go",
            "internal/httpserver/**/*_test.go",
            "internal/cjk/**/*_test.go",
            "internal/natsort/**/*_test.go",
            "internal/localfs/**/*_test.go",
        ),
    },
    "go-fuzz:cd2watch": {
        "include": (
            "internal/cd2watch/**",
            "internal/cjk/**",
            "internal/natsort/**",
            "internal/localfs/**",
            "go.mod",
            "go.sum",
            "scripts/heavy-verify/go_fuzz_runner.sh",
            "scripts/heavy-verify/run-all.sh",
        ),
        "exclude": (
            "**/*.md",
            "internal/cjk/**/*_test.go",
            "internal/natsort/**/*_test.go",
            "internal/localfs/**/*_test.go",
        ),
    },
    "go-fuzz:cjk": {
        "include": (
            "internal/cjk/**",
            "go.mod",
            "go.sum",
            "scripts/heavy-verify/go_fuzz_runner.sh",
            "scripts/heavy-verify/run-all.sh",
        ),
        "exclude": (
            "**/*.md",
        ),
    },
    "cpp-fuzz": {
        "include": (
            "android/app/src/main/jni/**",
            "**/jni/**",
            "scripts/heavy-verify/cpp_fuzz_runner.sh",
            "scripts/heavy-verify/run-all.sh",
        ),
        "exclude": (
            "**/*.md",
            "**/jni/**/tests/host_*",
            "**/jni/**/tests/*_test.cpp",
            "**/jni/**/tests/test_*",
        ),
    },
    "soak": {
        "include": (
            "cmd/server/**",
            "cmd/perfseed/**",
            "internal/**",
            "internal/einkimg/**",
            "go.mod",
            "go.sum",
            "scripts/heavy-verify/run-all.sh",
            "scripts/heavy-verify/soak_and_chaos.py",
        ),
        "exclude": (
            "**/*.md",
            "**/*_test.go",
            "internal/buildinfo/**",
            "internal/httpserver/static/**",
            "internal/testutil/**",
            "internal/testsqlplan/**",
            "internal/perfbench/**",
        ),
    },
    "resource-matrix": {
        "include": (
            "cmd/server/**",
            "cmd/perfseed/**",
            "internal/app/**",
            "internal/database/**",
            "internal/bangumi/**",
            "internal/extmeta/**",
            "internal/cache/**",
            "internal/archive/**",
            "internal/cryptwrap/**",
            "internal/gdrive/**",
            "internal/remotemount/**",
            "internal/einkimg/**",
            "internal/thumbnail/**",
            "internal/cjk/**",
            "internal/httpserver/low_bandwidth*",
            "internal/httpserver/auth*",
            "internal/httpserver/maintenance*",
            "go.mod",
            "go.sum",
            "scripts/heavy-verify/resource_matrix_runner.py",
            "scripts/heavy-verify/run-all.sh",
        ),
        "exclude": (
            "**/*.md",
            "**/*_test.go",
            "internal/cryptwrap/**/*_test.go",
            "internal/gdrive/**/*_test.go",
            "internal/remotemount/**/*_test.go",
            "internal/buildinfo/**",
            "internal/testutil/**",
            "internal/testsqlplan/**",
            "internal/perfbench/**",
        ),
    },
    "docker": {
        "include": (
            "Dockerfile*",
            ".dockerignore",
            "./docker-compose*.yml",
            "docker/**",
            "cmd/server/**",
            "internal/**",
            "internal/einkimg/**",
            "tests/contracts/eink_offload/**",
            "go.mod",
            "go.sum",
            "scripts/heavy-verify/run-all.sh",
            "scripts/heavy-verify/arm64_prod_and_apk.sh",
            "scripts/build-reader.sh",
            "scripts/build-bubble-wasm.sh",
        ),
        "exclude": (
            "**/*.md",
            "**/*_test.go",
            "internal/buildinfo/**",
            "internal/httpserver/static/**",
            "internal/testutil/**",
            "internal/testsqlplan/**",
            "internal/perfbench/**",
        ),
    },
    "apk": {
        "include": (
            "android/**",
            "mobile/**",
            "**/jni/**",
            "**/*.mabm",
            "web/reader/**",
            "go.mod",
            "go.sum",
            "scripts/heavy-verify/run-all.sh",
            "scripts/heavy-verify/arm64_prod_and_apk.sh",
            "scripts/lib/android_harness/**",
            "scripts/verify-android-emu-smoke.sh",
            "scripts/build-reader.sh",
        ),
        "exclude": (
            "**/*.md",
            "**/*_test.go",
            "**/jni/**/tests/**",
            "android/**/src/test*/**",
            "android/**/src/androidTest*/**",
            "web/reader/**/*.test.*",
            "web/reader/**/tests/**",
            "web/reader/**/*.e2e.py",
            "web/reader/**/e2e_harness.py",
        ),
    },
}

COMPILED_GATE_RULES: dict[str, tuple[re.Pattern[str], ...]] = {
    gate: tuple(compile_glob(pat) for pat in patterns)
    for gate, patterns in GATE_PATH_RULES.items()
}

COMPILED_GATE_RUNNER_EXTRA_RULES: dict[str, tuple[re.Pattern[str], ...]] = {
    gate: tuple(compile_glob(pat) for pat in patterns)
    for gate, patterns in GATE_RUNNER_EXTRA_RULES.items()
}

GATE_PATH_EXCLUDE_RULES: dict[str, tuple[str, ...]] = (
    _inheritance_policy.GATE_PATH_EXCLUDE_RULES if _inheritance_policy is not None else {}
)
COMPILED_GATE_EXCLUDE_RULES: dict[str, tuple[re.Pattern[str], ...]] = (
    _inheritance_policy.COMPILED_GATE_EXCLUDE_RULES if _inheritance_policy is not None else {}
)
PURE_UNIT_TEST_ONLY_PATTERNS: tuple[str, ...] = (
    _inheritance_policy.PURE_UNIT_TEST_ONLY_PATTERNS if _inheritance_policy is not None else ()
)
PURE_TEST_ONLY_INHERITABLE_GATES: frozenset[str] = (
    _inheritance_policy.PURE_TEST_ONLY_INHERITABLE_GATES if _inheritance_policy is not None else frozenset()
)


def is_pure_unit_test_only_delta(delta_files: Iterable[str] | None) -> bool:
    """Delegate to gate_inheritance_policy (fail-closed False if sibling module is absent)."""
    if _inheritance_policy is None:
        return False
    return _inheritance_policy.is_pure_unit_test_only_delta(delta_files)


def matches_gate_watch(rel_path: str, gate: str, *, include_runners: bool = True) -> bool:
    """Return True if rel_path triggers/invalidates gate after applying GATE_PATH_EXCLUDE_RULES."""
    inc_pats = COMPILED_GATE_RULES.get(gate, ())
    run_pats = COMPILED_GATE_RUNNER_EXTRA_RULES.get(gate, ()) if include_runners else ()
    if _inheritance_policy is not None:
        return _inheritance_policy.matches_gate_watch(
            rel_path,
            gate,
            include_patterns=inc_pats,
            runner_patterns=run_pats,
        )
    norm = normalize_repo_path(rel_path)
    if not norm:
        return False
    return any(p.match(norm) for p in run_pats) or any(p.match(norm) for p in inc_pats)

_COMPILED_GCP_STAGE_RULES: dict[str, tuple[tuple[re.Pattern[str], ...], tuple[re.Pattern[str], ...]]] = {
    stage: (
        tuple(compile_glob(p) for p in spec["include"]),
        tuple(compile_glob(p) for p in spec["exclude"]),
    )
    for stage, spec in GCP_STAGE_PATH_RULES.items()
}


def compute_required_gcp_stages(
    changed_files: Iterable[str],
) -> tuple[list[str], dict[str, list[str]]]:
    """Compute ordered required gcp_arm64_heavy sub-stages and triggering files per stage."""
    norm_files = sorted({
        normalize_repo_path(f)
        for f in changed_files
        if isinstance(f, str) and f.strip()
    })
    norm_files = [f for f in norm_files if f]
    stage_reasons: dict[str, list[str]] = {}
    for stage in GCP_STAGE_ORDER:
        inc_pats, exc_pats = _COMPILED_GCP_STAGE_RULES[stage]
        hits = [
            f
            for f in norm_files
            if any(p.match(f) for p in inc_pats)
            and not any(p.match(f) for p in exc_pats)
        ]
        if hits:
            stage_reasons[stage] = hits
    required = [s for s in GCP_STAGE_ORDER if s in stage_reasons]
    return required, stage_reasons


def recommended_gcp_skip_flags(required_stages: Iterable[str]) -> list[str]:
    """Return ordered runner flags (--go-fuzz-packages / --skip-<stage>) for required_stages.

    Empty if no stages are required or if all 11 stages are required.
    Transparently expands legacy ``go-fuzz`` to all 6 ``go-fuzz:*`` sub-stages.
    """
    req_set: set[str] = set()
    for raw in required_stages:
        if not isinstance(raw, str):
            continue
        norm = raw.strip().lower().replace("_", "-")
        if norm == "go-fuzz":
            req_set.update(GCP_GO_FUZZ_SUBSTAGES)
        elif norm == "fuzz":
            req_set.update(GCP_GO_FUZZ_SUBSTAGES)
            req_set.add("cpp-fuzz")
        elif norm in GCP_HEAVY_ALL_STAGES:
            req_set.add(norm)
    if not req_set:
        return []
    flags: list[str] = []
    req_go_pkgs = [
        s.split(":", 1)[1]
        for s in GCP_GO_FUZZ_SUBSTAGES
        if s in req_set
    ]
    if not req_go_pkgs:
        flags.append("--skip-go-fuzz")
    elif len(req_go_pkgs) < len(GCP_GO_FUZZ_SUBSTAGES):
        flags.extend(["--go-fuzz-packages", ",".join(req_go_pkgs)])
    for stage in ("cpp-fuzz", "soak", "resource-matrix", "docker", "apk"):
        if stage not in req_set:
            flags.append(f"--skip-{stage}")
    return flags


def default_receipts_dir() -> Path:
    env_dir = (os.environ.get("MA_GATE_RECEIPTS_DIR") or "").strip()
    if env_dir:
        return Path(os.path.expanduser(env_dir))
    return Path.home() / DEFAULT_RECEIPTS_REL


def _ensure_private_dir(path: Path) -> None:
    path.mkdir(parents=True, exist_ok=True)
    try:
        os.chmod(path, 0o700)
    except OSError:
        pass


@contextmanager
def _receipt_lock(receipts_dir: Path, commit_sha: str) -> Iterator[None]:
    _ensure_private_dir(receipts_dir)
    if fcntl is None:  # pragma: no cover
        yield
        return
    lock_path = receipts_dir / f".{commit_sha}.lock"
    fd = os.open(str(lock_path), os.O_CREAT | os.O_RDWR, 0o600)
    try:
        try:
            os.chmod(lock_path, 0o600)
        except OSError:
            pass
        fcntl.flock(fd, fcntl.LOCK_EX)
        try:
            yield
        finally:
            fcntl.flock(fd, fcntl.LOCK_UN)
    finally:
        os.close(fd)


def attest_key_path(receipts_dir: Path) -> Path:
    return receipts_dir / ATTEST_KEY_FILENAME


def ensure_attest_key(receipts_dir: Path) -> bytes:
    """Lazily create (0600, 32-byte random hex) and return the local HMAC key."""
    _ensure_private_dir(receipts_dir)
    key_file = attest_key_path(receipts_dir)
    if not key_file.is_file():
        raw_hex = secrets.token_hex(32)
        try:
            fd = os.open(str(key_file), os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
            try:
                os.chmod(key_file, 0o600)
                with os.fdopen(fd, "w", encoding="utf-8") as fh:
                    fh.write(raw_hex + "\n")
                    fh.flush()
                    os.fsync(fh.fileno())
            except Exception:
                try:
                    os.unlink(key_file)
                except OSError:
                    pass
                raise
        except FileExistsError:
            pass
    try:
        os.chmod(key_file, 0o600)
    except OSError:
        pass
    key_text = key_file.read_text(encoding="utf-8").strip()
    if len(key_text) < 32:
        raise AttestationError(f"Invalid attestation key in {key_file}: expected >= 32 hex chars")
    return key_text.encode("utf-8")


def load_attest_key(receipts_dir: Path) -> bytes | None:
    """Load existing local HMAC key without creating one."""
    key_file = attest_key_path(receipts_dir)
    if not key_file.is_file():
        return None
    try:
        key_text = key_file.read_text(encoding="utf-8").strip()
    except OSError:
        return None
    if len(key_text) < 32:
        return None
    return key_text.encode("utf-8")


def run_git(repo: Path, args: list[str]) -> str:
    proc = subprocess.run(
        ["git", "-C", str(repo), *args],
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
    )
    if proc.returncode != 0:
        raise RuntimeError(f"git {' '.join(args)} failed (rc={proc.returncode}): {proc.stderr.strip()}")
    return proc.stdout


def resolve_full_commit_sha(repo: Path, ref_or_sha: str, *, require_in_repo: bool = False) -> str:
    token = (ref_or_sha or "").strip()
    if not token:
        raise ValueError("Commit SHA or git ref must not be empty")
    if RE_FULL_SHA.match(token):
        proc = subprocess.run(
            ["git", "-C", str(repo), "rev-parse", "--verify", f"{token}^{{commit}}"],
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
        )
        if proc.returncode == 0 and RE_FULL_SHA.match(proc.stdout.strip()):
            return proc.stdout.strip().lower()
        if require_in_repo:
            raise AttestationError(f"Commit {token!r} not found in repository {repo}")
        return token.lower()
    resolved = run_git(repo, ["rev-parse", "--verify", f"{token}^{{commit}}"]).strip().lower()
    if not RE_FULL_SHA.match(resolved):
        raise RuntimeError(f"Failed to resolve {token!r} to a 40-character commit SHA (got {resolved!r})")
    return resolved


def resolve_commit_tree_oid(repo: Path, commit_ref: str) -> str:
    resolved = run_git(repo, ["rev-parse", "--verify", f"{commit_ref}^{{tree}}"]).strip().lower()
    if not RE_FULL_SHA.match(resolved):
        raise RuntimeError(f"Failed to resolve tree OID for {commit_ref!r} (got {resolved!r})")
    return resolved


def is_worktree_clean(repo: Path) -> bool:
    out = run_git(repo, ["status", "--porcelain", "--untracked-files=normal"])
    return out.strip() == ""


def receipt_path_for_commit(receipts_dir: Path, full_sha: str) -> Path:
    sha = full_sha.strip().lower()
    if not RE_FULL_SHA.match(sha):
        raise ValueError(f"Receipt requires a full 40-char hex commit SHA, got {full_sha!r}")
    return receipts_dir / f"{sha}.json"


def read_raw_receipt(receipts_dir: Path, full_sha: str) -> tuple[dict[str, Any] | None, str | None]:
    """Read raw receipt JSON; returns (data, error_reason)."""
    path = receipt_path_for_commit(receipts_dir, full_sha)
    if not path.is_file():
        return None, None
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        return None, f"receipt JSON is unreadable or corrupted: {exc}"
    if not isinstance(data, dict):
        return None, "receipt root must be a JSON object"
    if str(data.get("commit_sha") or "").strip().lower() != full_sha.strip().lower():
        return None, f"receipt commit_sha mismatch (expected {full_sha.lower()})"
    if not isinstance(data.get("gates"), dict):
        return None, "receipt 'gates' field must be a JSON object"
    return data, None


def read_receipt(receipts_dir: Path, full_sha: str) -> dict[str, Any] | None:
    data, err = read_raw_receipt(receipts_dir, full_sha)
    if err is not None:
        return None
    return data


def canonical_metrics_json(metrics: dict[str, Any]) -> str:
    return json.dumps(metrics, ensure_ascii=False, sort_keys=True, separators=(",", ":"), allow_nan=False)


def compute_gate_hmac(
    key: bytes,
    *,
    schema_version: int,
    commit_sha: str,
    tree_oid: str,
    gate_id: str,
    status: str,
    metrics: dict[str, Any],
) -> str:
    """Compute HMAC-SHA256 over (schema_version, commit_sha, tree_oid, gate_id, status, canonical_metrics_json)."""
    c_metrics = canonical_metrics_json(metrics)
    signing_payload = json.dumps(
        [
            int(schema_version),
            commit_sha.strip().lower(),
            tree_oid.strip().lower(),
            gate_id.strip(),
            status.strip().upper(),
            c_metrics,
        ],
        ensure_ascii=False,
        separators=(",", ":"),
    ).encode("utf-8")
    return hmac.new(key, signing_payload, hashlib.sha256).hexdigest()


def _atomic_write_json(target: Path, payload: dict[str, Any], sha: str) -> None:
    _ensure_private_dir(target.parent)
    fd, tmp_name = tempfile.mkstemp(prefix=f".{sha}.", suffix=".tmp", dir=str(target.parent))
    try:
        os.chmod(tmp_name, 0o600)
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            fh.write(json.dumps(payload, ensure_ascii=False, indent=2, allow_nan=False) + "\n")
            fh.flush()
            os.fsync(fh.fileno())
        os.replace(tmp_name, target)
        os.chmod(target, 0o600)
    except Exception:
        try:
            os.unlink(tmp_name)
        except OSError:
            pass
        raise


def _validate_recording_context(
    repo: Path,
    commit: str,
    *,
    remote_tree_oid: str | None = None,
    remote_dirty_worktree: bool = False,
) -> tuple[str, str]:
    commit_sha = resolve_full_commit_sha(repo, commit, require_in_repo=True)
    local_tree_oid = resolve_commit_tree_oid(repo, commit_sha)

    if remote_tree_oid is not None:
        r_tree = remote_tree_oid.strip().lower()
        if not RE_FULL_SHA.match(r_tree):
            raise AttestationError(f"remote_tree_oid must be a 40-char hex SHA, got {remote_tree_oid!r}")
        if remote_dirty_worktree:
            raise AttestationError("Refusing to attest remote run: remote worktree was dirty")
        if r_tree != local_tree_oid:
            raise AttestationError(
                f"Remote tree_oid mismatch for {commit_sha}: local={local_tree_oid} != remote={r_tree}"
            )
    else:
        # INVARIANT(§6.13): local signing must bind strictly to current HEAD to prevent signing stale commits with a clean worktree.
        head_sha = resolve_full_commit_sha(repo, "HEAD", require_in_repo=True)
        if commit_sha != head_sha:
            raise AttestationError(
                f"Refusing local attestation for non-HEAD commit {commit_sha} (current HEAD is {head_sha}); "
                "checkout the target commit locally or pass remote_tree_oid for remote attestation"
            )
        if not is_worktree_clean(repo):
            raise AttestationError(
                f"Refusing to record attested receipt for {commit_sha}: "
                "git working tree is dirty or contains untracked files"
            )
    return commit_sha, local_tree_oid


def _load_existing_v2_gates(receipts_dir: Path, commit_sha: str, tree_oid: str) -> dict[str, Any]:
    existing, err = read_raw_receipt(receipts_dir, commit_sha)
    if err is not None or existing is None:
        return {}
    if existing.get("schema_version") != SCHEMA_VERSION:
        return {}
    if str(existing.get("tree_oid") or "").strip().lower() != tree_oid:
        return {}
    gates = existing.get("gates")
    return dict(gates) if isinstance(gates, dict) else {}


def record_attested_receipt(
    repo: Path,
    gate_id: str,
    status: str,
    metrics: dict[str, Any],
    *,
    commit: str = "HEAD",
    evidence: str = "",
    runner: str = "",
    receipts_dir: Path | None = None,
    host: str | None = None,
    remote_tree_oid: str | None = None,
    remote_dirty_worktree: bool = False,
) -> tuple[Path, dict[str, Any]]:
    """Verify clean worktree & commit/tree OID, sign gate entry with HMAC-SHA256, and write atomically."""
    if gate_id not in GATE_ORDER:
        raise AttestationError(f"Unknown gate_id {gate_id!r}; expected one of {', '.join(GATE_ORDER)}")
    status_norm = (status or "").strip().upper()
    if status_norm not in ("PASS", "FAIL", "PARTIAL"):
        raise AttestationError(f"Invalid status {status!r}; expected PASS, FAIL, or PARTIAL")
    if not isinstance(metrics, dict):
        raise AttestationError("metrics must be a JSON-serializable dict")

    rdir = receipts_dir if receipts_dir is not None else default_receipts_dir()
    commit_sha, tree_oid = _validate_recording_context(
        repo,
        commit,
        remote_tree_oid=remote_tree_oid,
        remote_dirty_worktree=remote_dirty_worktree,
    )

    with _receipt_lock(rdir, commit_sha):
        key = ensure_attest_key(rdir)
        gates = _load_existing_v2_gates(rdir, commit_sha, tree_oid)

        final_status = status_norm
        final_metrics: dict[str, Any] = dict(metrics)

        if gate_id == "gcp_arm64_heavy" and status_norm in ("PASS", "PARTIAL"):
            # INVARIANT(§6.13): gcp_arm64_heavy PASS/PARTIAL strictly requires cleanup_verified=True,
            # non-empty passed_stages, disjoint passed/failed sets, and supports HMAC-verified
            # same-commit sub-stage accumulation (1A fail-fast partial attestation).
            new_passed, new_failed, _, base_errs = _extract_gcp_heavy_stage_sets(metrics, status_norm)
            if base_errs or new_passed is None or new_failed is None:
                raise AttestationError(
                    f"Refusing to record invalid gcp_arm64_heavy {status_norm} receipt: "
                    + ("; ".join(base_errs) if base_errs else "invalid metrics")
                )
            rc_val = metrics.get("remote_exit_code")
            prior_passed: set[str] = set()
            prior_failed: set[str] = set()
            prior_fuzz_seconds: int | float | None = None
            has_valid_prior = False

            prior = gates.get("gcp_arm64_heavy")
            if isinstance(prior, dict) and isinstance(prior.get("metrics"), dict):
                prior_sig = str(prior.get("hmac_sha256") or "").strip().lower()
                prior_status = str(prior.get("status") or "").strip().upper()
                if RE_HEX_64.match(prior_sig) and prior.get("dirty_worktree") is False:
                    expected_prior_sig = compute_gate_hmac(
                        key,
                        schema_version=SCHEMA_VERSION,
                        commit_sha=commit_sha,
                        tree_oid=tree_oid,
                        gate_id="gcp_arm64_heavy",
                        status=prior_status,
                        metrics=prior["metrics"],
                    )
                    if hmac.compare_digest(expected_prior_sig, prior_sig):
                        if prior_status in ("PASS", "PARTIAL"):
                            p_pass, p_fail, _, p_errs = _extract_gcp_heavy_stage_sets(
                                prior["metrics"], prior_status
                            )
                            if not p_errs and p_pass is not None and p_fail is not None:
                                prior_passed = p_pass
                                prior_failed = p_fail
                                has_valid_prior = True
                                p_fsec = prior["metrics"].get("fuzz_seconds")
                                if (prior_passed & GCP_FUZZ_STAGES) and _is_finite_number(p_fsec):
                                    prior_fuzz_seconds = p_fsec
                        elif prior_status == "FAIL" and isinstance(prior["metrics"].get("failed_stages"), list):
                            p_fail_raw, pf_err = _normalize_stage_set(
                                prior["metrics"].get("failed_stages"),
                                field_name="failed_stages",
                                allow_unknown=False,
                            )
                            if pf_err is None and p_fail_raw:
                                prior_failed = p_fail_raw
                                has_valid_prior = True

            if has_valid_prior:
                merged_passed = (prior_passed | new_passed) - new_failed
                merged_failed = (prior_failed - new_passed) | new_failed
                final_status = "PASS" if (len(merged_failed) == 0 and rc_val == 0) else "PARTIAL"
                if merged_passed & GCP_FUZZ_STAGES:
                    new_has_fuzz = bool(new_passed & GCP_FUZZ_STAGES)
                    new_fsec = final_metrics.get("fuzz_seconds")
                    if new_has_fuzz:
                        if prior_fuzz_seconds is not None and _is_finite_number(new_fsec):
                            final_metrics["fuzz_seconds"] = min(prior_fuzz_seconds, new_fsec)
                    elif prior_fuzz_seconds is not None:
                        final_metrics["fuzz_seconds"] = prior_fuzz_seconds
                    else:
                        final_metrics.pop("fuzz_seconds", None)
            else:
                merged_passed = set(new_passed)
                merged_failed = set(new_failed)
                final_status = status_norm

            merged_skipped = set(GCP_HEAVY_ALL_STAGES) - (merged_passed | merged_failed)
            final_metrics["passed_stages"] = _canonical_stage_list(merged_passed)
            final_metrics["failed_stages"] = _canonical_stage_list(merged_failed)
            final_metrics["skipped_stages"] = _canonical_stage_list(merged_skipped)

        sig = compute_gate_hmac(
            key,
            schema_version=SCHEMA_VERSION,
            commit_sha=commit_sha,
            tree_oid=tree_oid,
            gate_id=gate_id,
            status=final_status,
            metrics=final_metrics,
        )
        gates[gate_id] = {
            "status": final_status,
            "recorded_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
            "runner": (runner or "").strip(),
            "dirty_worktree": False,
            "evidence": (evidence or "").strip(),
            "host": (host if host is not None else socket.gethostname()).strip() or "unknown",
            "metrics": final_metrics,
            "hmac_sha256": sig,
        }
        payload: dict[str, Any] = {
            "schema_version": SCHEMA_VERSION,
            "commit_sha": commit_sha,
            "tree_oid": tree_oid,
            "gates": gates,
        }
        target = receipt_path_for_commit(rdir, commit_sha)
        _atomic_write_json(target, payload, commit_sha)
        return target, payload


def merge_android_kvm_slot(
    repo: Path,
    slot: str,
    *,
    passed: bool = True,
    slot_metrics: dict[str, Any] | None = None,
    commit: str = "HEAD",
    evidence: str = "",
    runner: str = "scripts/verify-android-kvm-matrix.sh",
    receipts_dir: Path | None = None,
    host: str | None = None,
    remote_tree_oid: str | None = None,
    remote_dirty_worktree: bool = False,
) -> tuple[Path, dict[str, Any]]:
    """Accumulate an Android KVM matrix slot into android_kvm_smoke receipt.

    Sets status to PASS only once all 3 required slots (api23:eink, api34:eink,
    api34:standard) have passed with valid existing HMAC signatures; otherwise
    sets PARTIAL (or FAIL if the current slot failed).
    """
    slot_clean = (slot or "").strip()
    if slot_clean not in REQUIRED_ANDROID_KVM_SLOTS:
        raise AttestationError(
            f"Unknown Android KVM slot {slot!r}; expected one of {', '.join(REQUIRED_ANDROID_KVM_SLOTS)}"
        )

    rdir = receipts_dir if receipts_dir is not None else default_receipts_dir()
    commit_sha, tree_oid = _validate_recording_context(
        repo,
        commit,
        remote_tree_oid=remote_tree_oid,
        remote_dirty_worktree=remote_dirty_worktree,
    )

    with _receipt_lock(rdir, commit_sha):
        key = ensure_attest_key(rdir)
        gates = _load_existing_v2_gates(rdir, commit_sha, tree_oid)

        passed_slots: set[str] = set()
        slot_details: dict[str, Any] = {}

        # Only carry forward prior slots if the existing android_kvm_smoke entry has a valid HMAC!
        prior = gates.get("android_kvm_smoke")
        if isinstance(prior, dict) and isinstance(prior.get("metrics"), dict):
            prior_sig = str(prior.get("hmac_sha256") or "").strip().lower()
            prior_status = str(prior.get("status") or "").strip().upper()
            if RE_HEX_64.match(prior_sig) and prior.get("dirty_worktree") is False:
                expected_prior_sig = compute_gate_hmac(
                    key,
                    schema_version=SCHEMA_VERSION,
                    commit_sha=commit_sha,
                    tree_oid=tree_oid,
                    gate_id="android_kvm_smoke",
                    status=prior_status,
                    metrics=prior["metrics"],
                )
                if hmac.compare_digest(expected_prior_sig, prior_sig):
                    for s in prior["metrics"].get("slots") or []:
                        if isinstance(s, str) and s in REQUIRED_ANDROID_KVM_SLOTS:
                            passed_slots.add(s)
                    if isinstance(prior["metrics"].get("slot_details"), dict):
                        for k, v in prior["metrics"]["slot_details"].items():
                            if isinstance(k, str) and k in REQUIRED_ANDROID_KVM_SLOTS and isinstance(v, dict):
                                slot_details[k] = dict(v)

        detail_entry: dict[str, Any] = {"passed": bool(passed)}
        if isinstance(slot_metrics, dict):
            detail_entry.update(slot_metrics)
            detail_entry["passed"] = bool(passed)
        slot_details[slot_clean] = detail_entry

        if passed:
            passed_slots.add(slot_clean)
        else:
            passed_slots.discard(slot_clean)

        sorted_slots = sorted(passed_slots)
        all_passed = set(REQUIRED_ANDROID_KVM_SLOTS).issubset(passed_slots)
        if not passed:
            status_norm = "FAIL"
        elif all_passed:
            status_norm = "PASS"
        else:
            status_norm = "PARTIAL"

        metrics: dict[str, Any] = {
            "slots": sorted_slots,
            "required_slots": list(REQUIRED_ANDROID_KVM_SLOTS),
            "slot_details": slot_details,
            "all_slots_passed": all_passed,
        }
        sig = compute_gate_hmac(
            key,
            schema_version=SCHEMA_VERSION,
            commit_sha=commit_sha,
            tree_oid=tree_oid,
            gate_id="android_kvm_smoke",
            status=status_norm,
            metrics=metrics,
        )
        gates["android_kvm_smoke"] = {
            "status": status_norm,
            "recorded_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
            "runner": (runner or "").strip(),
            "dirty_worktree": False,
            "evidence": (evidence or f"android_kvm_smoke slots={','.join(sorted_slots)}").strip(),
            "host": (host if host is not None else socket.gethostname()).strip() or "unknown",
            "metrics": metrics,
            "hmac_sha256": sig,
        }
        payload: dict[str, Any] = {
            "schema_version": SCHEMA_VERSION,
            "commit_sha": commit_sha,
            "tree_oid": tree_oid,
            "gates": gates,
        }
        target = receipt_path_for_commit(rdir, commit_sha)
        _atomic_write_json(target, payload, commit_sha)
        return target, payload


def _is_exact_int(val: Any) -> bool:
    return isinstance(val, int) and not isinstance(val, bool)


def _is_finite_number(val: Any) -> bool:
    if isinstance(val, bool) or not isinstance(val, (int, float)):
        return False
    return math.isfinite(val)


def _is_fts_era_canary_track(track_name: Any) -> bool:
    return (
        isinstance(track_name, str)
        and track_name.strip().startswith(CANARY_FTS_ERA_TRACK_PREFIX)
    )


def _has_fts_era_canary_track(metrics: dict[str, Any]) -> bool:
    te = metrics.get("tracks_executed")
    if isinstance(te, list) and any(_is_fts_era_canary_track(item) for item in te):
        return True
    td = metrics.get("tracks_detail")
    if isinstance(td, dict) and any(_is_fts_era_canary_track(key) for key in td.keys()):
        return True
    return False


def get_repo_go_package_count(repo: Path | None, override: int | None = None) -> tuple[int | None, str | None]:
    """Return current Go package count via `go list ./...` (or test override)."""
    if override is not None:
        if not _is_exact_int(override) or override <= 0:
            return None, f"invalid repo_go_package_count override: {override!r}"
        return override, None

    env_val = (os.environ.get("MA_GATE_GO_PACKAGE_COUNT") or "").strip()
    if env_val:
        try:
            parsed = int(env_val)
        except ValueError:
            return None, f"invalid MA_GATE_GO_PACKAGE_COUNT={env_val!r}"
        if parsed <= 0:
            return None, f"MA_GATE_GO_PACKAGE_COUNT must be >= 1, got {parsed}"
        return parsed, None

    if repo is None:
        return None, "repo path is required to count Go packages via `go list ./...`"

    go_mod = repo / "go.mod"
    if go_mod.is_file():
        proc = subprocess.run(
            ["go", "list", "./..."],
            cwd=str(repo),
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
        )
        if proc.returncode != 0:
            return None, f"`go list ./...` failed (rc={proc.returncode}): {proc.stderr.strip()}"
        pkgs = [line.strip() for line in proc.stdout.splitlines() if line.strip()]
        if not pkgs:
            return None, "`go list ./...` returned 0 packages"
        return len(pkgs), None

    # Synthetic test repositories without go.mod: count distinct directories containing .go files.
    go_dirs: set[Path] = set()
    for p in repo.rglob("*.go"):
        if ".git" in p.parts:
            continue
        go_dirs.add(p.parent)
    if go_dirs:
        return len(go_dirs), None
    return 1, None


def _canonical_stage_list(stages: Iterable[str]) -> list[str]:
    stage_set = set(stages)
    ordered = [s for s in GCP_STAGE_ORDER if s in stage_set]
    extras = sorted(stage_set - GCP_HEAVY_ALL_STAGES)
    return ordered + extras


def _normalize_stage_set(
    raw_stages: Any,
    *,
    field_name: str = "stages",
    allow_unknown: bool = False,
) -> tuple[set[str] | None, str | None]:
    """Normalize a list of GCP stage names, transparently expanding legacy 'go-fuzz' & 'fuzz'."""
    if raw_stages is None:
        return set(), None
    if not isinstance(raw_stages, list):
        return None, f"{field_name} must be a list of strings"
    out: set[str] = set()
    for item in raw_stages:
        if not isinstance(item, str) or not item.strip():
            return None, f"{field_name} contains invalid entry: {item!r}"
        norm = item.strip().lower().replace("_", "-")
        if norm == "fuzz":
            out.update(GCP_GO_FUZZ_SUBSTAGES)
            out.add("cpp-fuzz")
        elif norm == "go-fuzz":
            out.update(GCP_GO_FUZZ_SUBSTAGES)
        elif norm in GCP_HEAVY_ALL_STAGES:
            out.add(norm)
        elif allow_unknown:
            out.add(norm)
        else:
            return None, f"{field_name} contains unknown stage: {item!r}"
    return out, None


def _normalize_skipped_stages(raw_skipped: Any) -> tuple[set[str] | None, str | None]:
    return _normalize_stage_set(raw_skipped, field_name="skipped_stages", allow_unknown=True)


def _validate_real_bubble_contact_sheets(
    metrics: dict[str, Any],
) -> tuple[list[str] | None, int | None, list[str]]:
    errors: list[str] = []
    sheets = metrics.get("contact_sheets")
    valid_sheets: list[str] | None = None
    if not isinstance(sheets, list) or len(sheets) < 1:
        errors.append(f"contact_sheets must be a non-empty list of strings (got {sheets!r})")
    else:
        seen: set[str] = set()
        bad_item = False
        cleaned: list[str] = []
        for item in sheets:
            if not isinstance(item, str) or not item.strip() or item != item.strip():
                errors.append(f"contact_sheets contains invalid entry: {item!r}")
                bad_item = True
                break
            norm = item.replace("\\", "/")
            segs = norm.split("/")
            if norm.startswith("/") or norm.endswith("/") or ".." in segs or "." in segs or "" in segs:
                errors.append(f"contact_sheets contains unsafe path entry: {item!r}")
                bad_item = True
                break
            if norm in seen:
                errors.append(f"contact_sheets contains duplicate entry: {item!r}")
                bad_item = True
                break
            seen.add(norm)
            cleaned.append(norm)
        if not bad_item:
            valid_sheets = cleaned
            missing_prefixes = [
                prefix
                for prefix in REQUIRED_REAL_BUBBLE_SHEET_PREFIXES
                if not any(s.startswith(prefix) and len(s) > len(prefix) for s in valid_sheets)
            ]
            if missing_prefixes:
                errors.append(
                    "contact_sheets must cover all 3 platform prefixes "
                    f"({', '.join(REQUIRED_REAL_BUBBLE_SHEET_PREFIXES)}); "
                    f"missing: {', '.join(missing_prefixes)}"
                )

    total = metrics.get("contact_sheets_total")
    valid_total: int | None = None
    if not _is_exact_int(total) or total < 1:
        errors.append(f"contact_sheets_total must be an exact int >= 1 (got {total!r})")
    else:
        valid_total = total
        if valid_sheets is not None and total != len(valid_sheets):
            errors.append(
                f"contact_sheets_total ({total}) must equal len(contact_sheets) ({len(valid_sheets)})"
            )

    return valid_sheets, valid_total, errors


def _strip_benign_zero_violation_phrases(line: str) -> str:
    """Strip tightly-bounded positive zero-violation summary phrases (e.g. '0 FAIL', '零 FAIL', '无未通过项')."""
    def _prefix_repl(match: re.Match[str]) -> str:
        zero_tok = (match.group("zero") or "").strip().lower()
        if zero_tok in ("0", "zero", "零") and _ZERO_COUNT_GUARD_PREFIX_RE.search(match.string[: match.start()]):
            return match.group(0)
        return " "

    cleaned = _VISUAL_AUDIT_BENIGN_EN_PREFIX_ZERO_RE.sub(_prefix_repl, line)
    cleaned = _VISUAL_AUDIT_BENIGN_EN_SUFFIX_ZERO_RE.sub(" ", cleaned)
    cleaned = _VISUAL_AUDIT_BENIGN_ZH_PREFIX_ZERO_RE.sub(_prefix_repl, cleaned)
    cleaned = _VISUAL_AUDIT_BENIGN_ZH_SUFFIX_ZERO_RE.sub(" ", cleaned)
    return cleaned


def _find_visual_audit_forbidden_markers(clean_line: str, raw_line: str) -> list[str]:
    hits: list[str] = []
    m_en_neg = _VISUAL_AUDIT_FORBIDDEN_EN_NEG_RE.search(clean_line)
    if m_en_neg:
        hits.append(repr(m_en_neg.group(0)))
    m_word = _VISUAL_AUDIT_FORBIDDEN_WORD_RE.search(clean_line)
    if m_word:
        hits.append(repr(m_word.group(0)))
    m_zh = _VISUAL_AUDIT_FORBIDDEN_ZH_RE.search(clean_line)
    if m_zh:
        hits.append(repr(m_zh.group(0)))
    if _VISUAL_AUDIT_UNCHECKED_BOX_RE.search(raw_line):
        hits.append("unchecked '[ ]' item")
    return hits


def _validate_visual_audit_report(report_text: str, contact_sheets: list[str]) -> list[str]:
    """Validate 100% contact sheet coverage, dual-stage AI sign-off, and zero FAIL/placeholder/negation markers."""
    errors: list[str] = []
    if not report_text or not report_text.strip():
        return ["visual audit report is empty"]

    lines = report_text.splitlines()
    clean_lines = [_strip_benign_zero_violation_phrases(line) for line in lines]

    forbidden_hits: list[str] = []
    line_has_forbidden: list[bool] = []
    for idx, (raw_line, clean_line) in enumerate(zip(lines, clean_lines), start=1):
        markers = _find_visual_audit_forbidden_markers(clean_line, raw_line)
        line_has_forbidden.append(bool(markers))
        if len(forbidden_hits) < 5:
            for marker in markers:
                forbidden_hits.append(f"line {idx}: {marker}")
                if len(forbidden_hits) >= 5:
                    break
    if forbidden_hits:
        errors.append(
            "visual audit report contains forbidden FAIL/negation/pending/placeholder marker(s): "
            + ", ".join(forbidden_hits)
        )

    missing_sheets: list[str] = []
    for sheet in contact_sheets:
        pat = re.compile(r"(?<![A-Za-z0-9_.-])" + re.escape(sheet) + r"(?![A-Za-z0-9_.-])")
        if not pat.search(report_text):
            missing_sheets.append(sheet)
    if missing_sheets:
        errors.append(
            f"visual audit report missing {len(missing_sheets)}/{len(contact_sheets)} contact sheet(s): "
            + ", ".join(missing_sheets)
        )

    s1_lines: list[int] = []
    s2_lines: list[int] = []
    for idx, (clean_line, has_forbidden) in enumerate(zip(clean_lines, line_has_forbidden), start=1):
        stripped = clean_line.strip()
        if not stripped or stripped.startswith("#") or has_forbidden:
            continue
        if not _VISUAL_AUDIT_APPROVAL_RE.search(stripped):
            continue
        is_s2 = bool(_VISUAL_AUDIT_S2_ROLE_RE.search(stripped))
        is_s1_explicit = bool(_VISUAL_AUDIT_S1_EXPLICIT_RE.search(stripped))
        is_s1_role = bool(_VISUAL_AUDIT_S1_ROLE_RE.search(stripped))
        is_s1 = is_s1_explicit or (is_s1_role and not is_s2)
        if is_s1:
            s1_lines.append(idx)
        if is_s2:
            s2_lines.append(idx)

    if not s1_lines:
        errors.append(
            "visual audit report missing Stage 1 (Neon/Verify / 一级视觉审查) approval sign-off"
        )
    if not s2_lines:
        errors.append(
            "visual audit report missing Stage 2 (Coordinator / 二级主控独立复核) approval sign-off"
        )
    if s1_lines and s2_lines and not any(i != j for i in s1_lines for j in s2_lines):
        errors.append(
            "Stage 1 (Neon/Verify) and Stage 2 (Coordinator) visual audit sign-offs must be on distinct lines"
        )

    return errors


def sign_real_bubble_visual_audit(
    repo: Path,
    report_path: Path,
    *,
    commit: str = "HEAD",
    out_dir: Path | None = None,
    receipts_dir: Path | None = None,
    host: str | None = None,
    remote_tree_oid: str | None = None,
    remote_dirty_worktree: bool = False,
) -> tuple[Path, dict[str, Any]]:
    """Promote an existing HMAC-valid real_bubble_5a PARTIAL/PASS receipt to PASS after dual-stage visual audit.

    INVARIANT(§6.13, §6.14): Refuses empty signing without a valid prior HMAC receipt for current clean HEAD,
    requires 100% contact sheet filename coverage in the audit report, dual-stage AI sign-off markers, and zero
    FAIL/pending placeholders before atomically re-signing status='PASS'.
    """
    rdir = receipts_dir if receipts_dir is not None else default_receipts_dir()
    commit_sha, tree_oid = _validate_recording_context(
        repo,
        commit,
        remote_tree_oid=remote_tree_oid,
        remote_dirty_worktree=remote_dirty_worktree,
    )

    report_file = Path(report_path).expanduser().resolve()
    if not report_file.is_file():
        raise AttestationError(f"Visual audit report not found: {report_file}")
    report_bytes = report_file.read_bytes()
    if not report_bytes:
        raise AttestationError(f"Visual audit report is empty: {report_file}")
    try:
        report_text = report_bytes.decode("utf-8")
    except UnicodeDecodeError as exc:
        raise AttestationError(f"Visual audit report is not valid UTF-8 ({report_file}): {exc}") from exc
    report_sha256 = hashlib.sha256(report_bytes).hexdigest()

    with _receipt_lock(rdir, commit_sha):
        key = load_attest_key(rdir)
        if key is None:
            raise AttestationError(
                f"Missing local attestation key ({attest_key_path(rdir)}); "
                "run verify-real-bubble-suite.sh --record-receipt first"
            )

        existing, read_err = read_raw_receipt(rdir, commit_sha)
        if read_err is not None or existing is None:
            raise AttestationError(
                f"No existing Schema v{SCHEMA_VERSION} receipt for {commit_sha} ({read_err or 'file missing'}); "
                "run verify-real-bubble-suite.sh --record-receipt first"
            )
        if existing.get("schema_version") != SCHEMA_VERSION:
            raise AttestationError(
                f"Existing receipt has unsupported schema_version={existing.get('schema_version')!r}; "
                "refusing visual audit sign-off"
            )
        if str(existing.get("tree_oid") or "").strip().lower() != tree_oid:
            raise AttestationError(
                f"Existing receipt tree_oid mismatch for {commit_sha}: "
                f"receipt={existing.get('tree_oid')!r} != commit^{{tree}}={tree_oid!r}"
            )

        gates = dict(existing.get("gates") or {})
        prior = gates.get("real_bubble_5a")
        if not isinstance(prior, dict) or not isinstance(prior.get("metrics"), dict):
            raise AttestationError(
                f"No existing real_bubble_5a PARTIAL receipt for {commit_sha}; "
                "run verify-real-bubble-suite.sh --browser both --with-android --require-corpus --record-receipt first"
            )
        if prior.get("dirty_worktree") is not False:
            raise AttestationError("Existing real_bubble_5a receipt has dirty_worktree != false; refusing sign-off")

        prior_status = str(prior.get("status") or "").strip().upper()
        if prior_status not in ("PARTIAL", "PASS"):
            raise AttestationError(
                f"Existing real_bubble_5a receipt has status={prior_status!r} (expected 'PARTIAL' or 'PASS'); "
                "cannot promote failed run"
            )

        prior_sig = str(prior.get("hmac_sha256") or "").strip().lower()
        prior_metrics = dict(prior["metrics"])
        expected_prior_sig = compute_gate_hmac(
            key,
            schema_version=SCHEMA_VERSION,
            commit_sha=commit_sha,
            tree_oid=tree_oid,
            gate_id="real_bubble_5a",
            status=prior_status,
            metrics=prior_metrics,
        )
        if not RE_HEX_64.match(prior_sig) or not hmac.compare_digest(expected_prior_sig, prior_sig):
            raise AttestationError(
                "Existing real_bubble_5a receipt failed HMAC-SHA256 verification (tampered or wrong key); "
                "refusing visual audit sign-off"
            )

        machine_errs = validate_gate_metrics("real_bubble_5a", prior_metrics, status="PARTIAL")
        if machine_errs:
            raise AttestationError(
                "Existing real_bubble_5a PARTIAL receipt failed machine-metric validation: "
                + "; ".join(machine_errs)
            )

        contact_sheets = [s.replace("\\", "/") for s in prior_metrics["contact_sheets"]]

        if out_dir is not None:
            out_root = Path(out_dir).expanduser().resolve()
            if not out_root.is_dir():
                raise AttestationError(f"Report output directory does not exist: {out_root}")
            missing_files: list[str] = []
            for sheet in contact_sheets:
                cand = (out_root / sheet).resolve()
                try:
                    cand.relative_to(out_root)
                except ValueError:
                    missing_files.append(sheet)
                    continue
                if not cand.is_file() or cand.stat().st_size <= 0:
                    missing_files.append(sheet)
            if missing_files:
                raise AttestationError(
                    f"Contact sheet file(s) missing or empty under {out_root}: {', '.join(missing_files)}"
                )

        report_errs = _validate_visual_audit_report(report_text, contact_sheets)
        if report_errs:
            raise AttestationError("; ".join(report_errs))

        promoted_metrics = dict(prior_metrics)
        promoted_metrics["contact_sheets"] = contact_sheets
        promoted_metrics["contact_sheets_total"] = len(contact_sheets)
        promoted_metrics["visual_audit_signed"] = True
        promoted_metrics["visual_audit_stage"] = "signed"
        promoted_metrics["visual_audit_sheets_verified"] = len(contact_sheets)
        promoted_metrics["visual_audit_report_sha256"] = report_sha256
        promoted_metrics["visual_audit_report_name"] = report_file.name

        pass_errs = validate_gate_metrics("real_bubble_5a", promoted_metrics, status="PASS")
        if pass_errs:
            raise AttestationError("Promoted real_bubble_5a metrics failed validation: " + "; ".join(pass_errs))

        new_sig = compute_gate_hmac(
            key,
            schema_version=SCHEMA_VERSION,
            commit_sha=commit_sha,
            tree_oid=tree_oid,
            gate_id="real_bubble_5a",
            status="PASS",
            metrics=promoted_metrics,
        )
        prior_evidence = str(prior.get("evidence") or "").strip()
        audit_note = f"visual_audit={report_file.name} (sha256={report_sha256[:12]}, sheets={len(contact_sheets)})"
        combined_evidence = f"{prior_evidence}; {audit_note}" if prior_evidence else audit_note

        gates["real_bubble_5a"] = {
            "status": "PASS",
            "recorded_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
            "runner": str(prior.get("runner") or "scripts/verify-real-bubble-suite.sh").strip(),
            "dirty_worktree": False,
            "evidence": combined_evidence,
            "host": (host if host is not None else socket.gethostname()).strip() or "unknown",
            "metrics": promoted_metrics,
            "hmac_sha256": new_sig,
        }
        payload: dict[str, Any] = {
            "schema_version": SCHEMA_VERSION,
            "commit_sha": commit_sha,
            "tree_oid": tree_oid,
            "gates": gates,
        }
        target = receipt_path_for_commit(rdir, commit_sha)
        _atomic_write_json(target, payload, commit_sha)
        return target, payload


def _extract_gcp_heavy_stage_sets(
    metrics: dict[str, Any],
    status: str = "PASS",
) -> tuple[set[str] | None, set[str] | None, set[str] | None, list[str]]:
    """Validate base gcp_arm64_heavy metrics for PASS/PARTIAL and return (passed, failed, skipped, errors).

    Supports both v3.3 explicit ``passed_stages`` / ``failed_stages`` receipts and legacy v3.2
    ``PASS`` receipts that only record ``skipped_stages`` (transparently expanding legacy ``go-fuzz``).
    """
    errors: list[str] = []
    status_norm = (status or "PASS").strip().upper()
    if status_norm not in ("PASS", "PARTIAL"):
        return None, None, None, [f"recorded status is {status_norm!r} (expected 'PASS' or 'PARTIAL')"]

    rc = metrics.get("remote_exit_code")
    if status_norm == "PASS":
        if not _is_exact_int(rc) or rc != 0:
            errors.append(f"remote_exit_code must be 0 for PASS (got {rc!r})")
    else:
        if not _is_exact_int(rc) or rc < 0:
            errors.append(f"remote_exit_code must be an exact non-negative int for PARTIAL (got {rc!r})")

    if metrics.get("cleanup_verified") is not True:
        errors.append(f"cleanup_verified must be true (got {metrics.get('cleanup_verified')!r})")

    sha_val = metrics.get("summary_sha256")
    if not isinstance(sha_val, str) or not sha_val.strip():
        errors.append("summary_sha256 must be a non-empty string")

    has_explicit_stages = ("passed_stages" in metrics) or ("failed_stages" in metrics)
    if has_explicit_stages:
        if "passed_stages" not in metrics or not isinstance(metrics.get("passed_stages"), list):
            errors.append("passed_stages must be a list of strings when stage-level metrics are provided")
            return None, None, None, errors
        passed_set, pass_err = _normalize_stage_set(
            metrics.get("passed_stages"), field_name="passed_stages", allow_unknown=False
        )
        if pass_err is not None or passed_set is None:
            errors.append(pass_err or "invalid passed_stages")
            return None, None, None, errors

        failed_set, fail_err = _normalize_stage_set(
            metrics.get("failed_stages"), field_name="failed_stages", allow_unknown=False
        )
        if fail_err is not None or failed_set is None:
            errors.append(fail_err or "invalid failed_stages")
            return None, None, None, errors

        overlap_pf = passed_set & failed_set
        if overlap_pf:
            errors.append(
                "passed_stages and failed_stages must be disjoint "
                f"(overlap: {', '.join(_canonical_stage_list(overlap_pf))})"
            )

        if "skipped_stages" in metrics and metrics.get("skipped_stages") is not None:
            skipped_set, skip_err = _normalize_skipped_stages(metrics.get("skipped_stages"))
            if skip_err is not None or skipped_set is None:
                errors.append(skip_err or "invalid skipped_stages")
                return None, None, None, errors
            overlap_ps = passed_set & skipped_set
            if overlap_ps:
                errors.append(
                    "passed_stages and skipped_stages must be disjoint "
                    f"(overlap: {', '.join(_canonical_stage_list(overlap_ps))})"
                )
            overlap_fs = failed_set & skipped_set
            if overlap_fs:
                errors.append(
                    "failed_stages and skipped_stages must be disjoint "
                    f"(overlap: {', '.join(_canonical_stage_list(overlap_fs))})"
                )
        else:
            skipped_set = set(GCP_HEAVY_ALL_STAGES) - (passed_set | failed_set)

        if len(passed_set) < 1:
            errors.append(
                f"passed_stages must contain at least 1 stage (cannot skip all {len(GCP_STAGE_ORDER)} heavy-verify stages)"
            )
        if status_norm == "PASS" and len(failed_set) > 0:
            errors.append(
                "PASS gcp_arm64_heavy receipt cannot contain non-empty failed_stages "
                f"({', '.join(_canonical_stage_list(failed_set))})"
            )
        if "fuzz_seconds" in metrics:
            fsec = metrics.get("fuzz_seconds")
            passed_fuzz = passed_set & GCP_FUZZ_STAGES
            if not _is_finite_number(fsec) or fsec < 0:
                errors.append(f"fuzz_seconds must be a non-negative finite number (got {fsec!r})")
            elif passed_fuzz and fsec < 60:
                errors.append(
                    f"fuzz_seconds must be >= 60 when fuzz stages passed (got {fsec!r}, "
                    f"passed_fuzz={', '.join(_canonical_stage_list(passed_fuzz))})"
                )
        return passed_set, failed_set, skipped_set, errors

    # Legacy receipt format (no passed_stages / failed_stages): only valid for PASS.
    # Pre-v3.4 legacy receipts never executed "resource-matrix", so infer coverage strictly
    # over the legacy 10 stages (never falsely granting "resource-matrix"), while still
    # rejecting all-10 or all-11 full-skip lists.
    if status_norm == "PARTIAL":
        errors.append("PARTIAL gcp_arm64_heavy receipt requires non-empty passed_stages")
        return None, None, None, errors

    skipped_set, skip_err = _normalize_skipped_stages(metrics.get("skipped_stages"))
    if skip_err is not None or skipped_set is None:
        errors.append(skip_err or "invalid skipped_stages")
        return None, None, None, errors
    if GCP_HEAVY_ALL_STAGES.issubset(skipped_set) or GCP_LEGACY_10_STAGES.issubset(skipped_set):
        errors.append(
            f"skipped_stages cannot skip all {len(GCP_STAGE_ORDER)} heavy-verify stages "
            f"({', '.join(_canonical_stage_list(GCP_HEAVY_ALL_STAGES))})"
        )
    passed_set = set(GCP_LEGACY_10_STAGES) - skipped_set
    failed_set = set()
    if "fuzz_seconds" in metrics:
        fsec = metrics.get("fuzz_seconds")
        passed_fuzz = passed_set & GCP_FUZZ_STAGES
        if not _is_finite_number(fsec) or fsec < 0:
            errors.append(f"fuzz_seconds must be a non-negative finite number (got {fsec!r})")
        elif passed_fuzz and fsec < 60:
            errors.append(
                f"fuzz_seconds must be >= 60 when fuzz stages passed (got {fsec!r}, "
                f"passed_fuzz={', '.join(_canonical_stage_list(passed_fuzz))})"
            )
    return passed_set, failed_set, skipped_set, errors


def _validate_gcp_heavy_base_metrics(
    metrics: dict[str, Any],
    *,
    status: str = "PASS",
) -> tuple[set[str] | None, list[str]]:
    """Validate base gcp_arm64_heavy metrics without enforcing full changed_files stage coverage."""
    _, _, skipped_set, errors = _extract_gcp_heavy_stage_sets(metrics, status=status)
    return skipped_set, errors


def _parse_formal_semver_tag(tag: str) -> tuple[int, int, int] | None:
    m = RE_RELEASE_ANY_TAG.match((tag or "").strip())
    if not m:
        return None
    return (int(m.group(1)), int(m.group(2)), int(m.group(3)))


def _extract_target_semver(target_tag: str) -> tuple[int, int, int] | None:
    clean = (target_tag or "").strip()
    if not clean:
        return None
    m = _RE_SEMVER_PREFIX_TAG.match(clean)
    if not m:
        return None
    return (int(m.group(1)), int(m.group(2)), int(m.group(3)))


def _list_local_formal_tags(repo: Path) -> list[tuple[tuple[int, int, int], str]]:
    out = run_git(repo, ["tag", "-l", "v[0-9]*.[0-9]*.[0-9]*"])
    tags: list[tuple[tuple[int, int, int], str]] = []
    for raw in out.splitlines():
        name = raw.strip()
        ver = _parse_formal_semver_tag(name)
        if ver is not None:
            tags.append((ver, name))
    tags.sort()
    return tags


def _resolve_verified_local_tag_sha(repo: Path, tag_name: str) -> str:
    proc = subprocess.run(
        ["git", "-C", str(repo), "rev-parse", "--verify", f"refs/tags/{tag_name}^{{commit}}"],
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
    )
    sha = proc.stdout.strip().lower()
    if proc.returncode != 0 or not RE_FULL_SHA.match(sha):
        raise AttestationError(
            f"Published GitHub Release tag {tag_name!r} is missing locally in {repo}; "
            "run `git fetch --tags origin` and retry"
        )
    return sha


def _verify_local_tag_exists(repo: Path, tag_name: str) -> str:
    _resolve_verified_local_tag_sha(repo, tag_name)
    return tag_name


def _select_published_release_tag(
    repo: Path,
    payload: Any,
    target_ver: tuple[int, int, int] | None,
    *,
    target_head_sha: str | None = None,
    source_label: str,
) -> str:
    if not isinstance(payload, list):
        raise AttestationError(
            f"GitHub Releases response from {source_label} must be a JSON array (got {type(payload).__name__})"
        )
    candidates: list[tuple[tuple[int, int, int], str]] = []
    seen_tags: set[str] = set()
    for item in payload:
        if not isinstance(item, dict):
            continue
        if item.get("draft") is not False or item.get("prerelease") is not False:
            continue
        tag_name = str(item.get("tag_name") or "").strip()
        ver = _parse_formal_semver_tag(tag_name)
        if ver is None or tag_name in seen_tags:
            continue
        if target_ver is not None and not (ver < target_ver):
            continue
        seen_tags.add(tag_name)
        candidates.append((ver, tag_name))
    candidates.sort(reverse=True)
    for _ver, tag_name in candidates:
        _verify_local_tag_exists(repo, tag_name)
        if target_ver is None:
            assert target_head_sha is not None
            tag_commit_sha = _resolve_verified_local_tag_sha(repo, tag_name)
            if _is_git_ancestor(repo, target_head_sha, tag_commit_sha):
                continue
        return tag_name
    return ""


def resolve_prev_published_release_tag(
    repo: Path,
    target_tag: str = "",
    *,
    head: str = "HEAD",
    gh_repo: str = "",
    allow_git_tag_fallback: bool = False,
) -> str:
    """Resolve the previous published (non-draft, non-prerelease) formal GitHub Release tag.

    4-level data source priority:
      1. Explicit fail-closed env injection:
         MA_PREPUSH_GITHUB_RELEASES_JSON / MA_GITHUB_RELEASES_JSON /
         MA_PREPUSH_GITHUB_RELEASES_FILE / MA_GITHUB_RELEASES_FILE.
      2. Fast-return "" when repository has zero prior local formal semver tags.
      3. Local semver fallback when MA_PREPUSH_GITHUB_RUNS_JSON / MA_PREPUSH_GITHUB_RUNS_FILE
         is set (offline pre-push tests) or allow_git_tag_fallback=True.
      4. Fail-closed `gh api repos/<gh_repo>/releases?per_page=100`.
    """
    target_ver = _extract_target_semver(target_tag)
    target_head_sha: str | None = None
    if target_ver is None:
        target_head_sha = resolve_full_commit_sha(repo, head, require_in_repo=True)

    # Priority 1: Explicit Releases JSON / File injection (fail-closed)
    for env_key in ("MA_PREPUSH_GITHUB_RELEASES_JSON", "MA_GITHUB_RELEASES_JSON"):
        raw_json = (os.environ.get(env_key) or "").strip()
        if raw_json:
            try:
                payload = json.loads(raw_json)
            except json.JSONDecodeError as exc:
                raise AttestationError(f"Invalid JSON in {env_key}: {exc}") from exc
            return _select_published_release_tag(
                repo,
                payload,
                target_ver,
                target_head_sha=target_head_sha,
                source_label=env_key,
            )

    for env_key in ("MA_PREPUSH_GITHUB_RELEASES_FILE", "MA_GITHUB_RELEASES_FILE"):
        raw_path = (os.environ.get(env_key) or "").strip()
        if raw_path:
            file_path = Path(os.path.expanduser(raw_path))
            if not file_path.is_file():
                raise AttestationError(f"GitHub Releases file from {env_key} does not exist: {file_path}")
            try:
                payload = json.loads(file_path.read_text(encoding="utf-8"))
            except (OSError, json.JSONDecodeError) as exc:
                raise AttestationError(f"Failed to read/parse GitHub Releases file {file_path} ({env_key}): {exc}") from exc
            return _select_published_release_tag(
                repo,
                payload,
                target_ver,
                target_head_sha=target_head_sha,
                source_label=f"{env_key}={file_path}",
            )

    # Priority 2: Fast-return "" when repo has zero historical local formal tags
    local_tags = _list_local_formal_tags(repo)
    if target_ver is not None:
        prior_local = [(v, n) for v, n in local_tags if v < target_ver]
    else:
        assert target_head_sha is not None
        prior_local = [
            (v, n)
            for v, n in local_tags
            if not _is_git_ancestor(repo, target_head_sha, _resolve_verified_local_tag_sha(repo, n))
        ]
    if not prior_local:
        return ""

    # Priority 3: Offline test runs env or explicit allow_git_tag_fallback -> local semver sort
    has_runs_mock = bool(
        (os.environ.get("MA_PREPUSH_GITHUB_RUNS_JSON") or "").strip()
        or (os.environ.get("MA_PREPUSH_GITHUB_RUNS_FILE") or "").strip()
    )
    if has_runs_mock or allow_git_tag_fallback:
        return _verify_local_tag_exists(repo, prior_local[-1][1])

    # Priority 4: Default fail-closed `gh api repos/<gh_repo>/releases?per_page=100`
    resolved_gh_repo = (
        (gh_repo or "").strip()
        or (os.environ.get("MA_PREPUSH_GH_REPO") or "").strip()
        or "xJogger/MangaAlpha"
    )
    endpoint = f"repos/{resolved_gh_repo}/releases?per_page=100"
    try:
        proc = subprocess.run(
            ["gh", "api", endpoint],
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
        )
    except FileNotFoundError as exc:
        raise AttestationError(
            f"gh CLI is required to query published releases ({endpoint}); "
            "install/authenticate `gh` or pass an explicit --base"
        ) from exc
    if proc.returncode != 0:
        err_msg = (proc.stderr or "").strip()
        raise AttestationError(
            f"Failed to query GitHub Releases via `gh api {endpoint}` (rc={proc.returncode}): {err_msg}"
        )
    try:
        payload = json.loads(proc.stdout)
    except json.JSONDecodeError as exc:
        raise AttestationError(f"Invalid JSON from `gh api {endpoint}`: {exc}") from exc

    return _select_published_release_tag(
        repo,
        payload,
        target_ver,
        target_head_sha=target_head_sha,
        source_label=f"gh api {endpoint}",
    )


def validate_gate_metrics(
    gate_id: str,
    metrics: dict[str, Any],
    *,
    status: str = "PASS",
    changed_files: list[str] | None = None,
    tag: str = "",
    repo: Path | None = None,
    repo_go_package_count: int | None = None,
) -> list[str]:
    """Validate gate-specific hard machine metrics. Returns list of failure reasons (empty = valid)."""
    errors: list[str] = []
    if not isinstance(metrics, dict):
        return ["metrics must be a JSON object"]

    if gate_id == "fast_ci":
        for key in FAST_CI_REQUIRED_RC_KEYS:
            val = metrics.get(key)
            if not _is_exact_int(val) or val != 0:
                errors.append(f"{key} must be 0 (got {val!r})")
        for key, val in sorted(metrics.items()):
            if key.endswith("_rc") and key not in FAST_CI_REQUIRED_RC_KEYS:
                if not _is_exact_int(val) or val != 0:
                    errors.append(f"{key} must be 0 (got {val!r})")
        if metrics.get("docs_drift_checked") is True:
            drc = metrics.get("docs_drift_rc")
            if not _is_exact_int(drc) or drc != 0:
                errors.append(f"docs_drift_rc must be 0 when docs_drift_checked=true (got {drc!r})")
        pv = metrics.get("privacy_violations")
        if not _is_exact_int(pv) or pv != 0:
            errors.append(f"privacy_violations must be 0 (got {pv!r})")
        if repo is not None and (repo / ".golangci.yml").is_file():
            if metrics.get("golangci_lint_checked") is not True:
                errors.append(
                    "golangci_lint_checked must be true for repos with .golangci.yml "
                    f"(got {metrics.get('golangci_lint_checked')!r})"
                )
            if (repo / "tsconfig.ui.json").is_file() or "ui_tsc_checked" in metrics:
                if metrics.get("ui_tsc_checked") is not True:
                    errors.append(
                        "ui_tsc_checked must be true for repos with .golangci.yml "
                        f"(got {metrics.get('ui_tsc_checked')!r})"
                    )

    elif gate_id == "go_race":
        if metrics.get("full_suite") is not True:
            errors.append(f"full_suite must be true (got {metrics.get('full_suite')!r})")
        pkg_count, count_err = get_repo_go_package_count(repo, override=repo_go_package_count)
        if count_err is not None or pkg_count is None:
            errors.append(count_err or "unable to determine repo Go package count")
        else:
            passed_pkgs = metrics.get("packages_passed")
            if not _is_exact_int(passed_pkgs) or passed_pkgs < pkg_count:
                errors.append(
                    f"packages_passed must be >= {pkg_count} (current repo Go packages), got {passed_pkgs!r}"
                )
        if "packages_failed" in metrics:
            pf = metrics.get("packages_failed")
            if not _is_exact_int(pf) or pf != 0:
                errors.append(f"packages_failed must be 0 (got {pf!r})")

    elif gate_id == "cpp_fuzz_60s":
        ftp = metrics.get("fuzz_targets_passed")
        if not _is_exact_int(ftp) or ftp < 2:
            errors.append(f"fuzz_targets_passed must be >= 2 (got {ftp!r})")
        mfs = metrics.get("min_fuzz_seconds")
        if not _is_finite_number(mfs) or mfs < 60:
            errors.append(f"min_fuzz_seconds must be >= 60 (got {mfs!r})")
        crashes = metrics.get("crashes")
        if not _is_exact_int(crashes) or crashes != 0:
            errors.append(f"crashes must be 0 (got {crashes!r})")

    elif gate_id == "web_e2e_dual":
        browsers = metrics.get("browsers")
        if not isinstance(browsers, list) or not all(isinstance(b, str) for b in browsers):
            errors.append(f"browsers must be a list of strings (got {browsers!r})")
        elif sorted(browsers) != ["chromium", "webkit"]:
            errors.append(f"sorted(browsers) must be ['chromium', 'webkit'] (got {sorted(browsers)!r})")
        sp = metrics.get("suites_passed")
        if not _is_exact_int(sp) or sp != 10:
            errors.append(f"suites_passed must be 10 (got {sp!r})")
        sf = metrics.get("suites_failed")
        if not _is_exact_int(sf) or sf != 0:
            errors.append(f"suites_failed must be 0 (got {sf!r})")

    elif gate_id == "real_bubble_5a":
        status_norm = (status or "PASS").strip().upper()
        browsers = metrics.get("browsers")
        if not isinstance(browsers, list) or not all(isinstance(b, str) for b in browsers):
            errors.append(f"browsers must be a list of strings (got {browsers!r})")
        elif sorted(browsers) != ["chromium", "webkit"]:
            errors.append(f"sorted(browsers) must be ['chromium', 'webkit'] (got {sorted(browsers)!r})")
        if metrics.get("with_android") is not True:
            errors.append(f"with_android must be true (got {metrics.get('with_android')!r})")
        zt = metrics.get("zero_tolerance_violations")
        if not _is_exact_int(zt) or zt != 0:
            errors.append(f"zero_tolerance_violations must be 0 (got {zt!r})")
        _, sheets_total, sheet_errs = _validate_real_bubble_contact_sheets(metrics)
        errors.extend(sheet_errs)
        # INVARIANT(§6.13, §6.14): real_bubble_5a PASS requires completed dual-stage visual audit sign-off.
        if status_norm == "PASS":
            if metrics.get("visual_audit_signed") is not True:
                errors.append(
                    f"visual_audit_signed must be true for PASS (got {metrics.get('visual_audit_signed')!r})"
                )
            verified_cnt = metrics.get("visual_audit_sheets_verified")
            if not _is_exact_int(verified_cnt) or verified_cnt < 1:
                errors.append(
                    f"visual_audit_sheets_verified must be an exact int >= 1 (got {verified_cnt!r})"
                )
            elif sheets_total is not None and verified_cnt < sheets_total:
                errors.append(
                    f"visual_audit_sheets_verified ({verified_cnt}) must be >= contact_sheets_total ({sheets_total})"
                )
            report_sha = metrics.get("visual_audit_report_sha256")
            if not isinstance(report_sha, str) or not RE_LOWER_HEX_64.match(report_sha):
                errors.append(
                    "visual_audit_report_sha256 must be a 64-char lowercase hex SHA-256 "
                    f"(got {report_sha!r})"
                )
            stage_val = metrics.get("visual_audit_stage")
            if stage_val is not None and stage_val != "signed":
                errors.append(
                    f"visual_audit_stage must be 'signed' for PASS when present (got {stage_val!r})"
                )

    elif gate_id == "android_kvm_smoke":
        slots = metrics.get("slots")
        if not isinstance(slots, list) or not all(isinstance(s, str) for s in slots):
            errors.append(f"slots must be a list of strings (got {slots!r})")
        else:
            missing_slots = sorted(set(REQUIRED_ANDROID_KVM_SLOTS) - set(slots))
            if missing_slots:
                errors.append(f"missing required Android KVM slots: {', '.join(missing_slots)}")
        # INVARIANT(§6.13): require all 3 slots in slot_details with passed=True, matching flavor, and exact int sdk_int.
        slot_details = metrics.get("slot_details")
        if not isinstance(slot_details, dict):
            errors.append(f"slot_details must be a JSON object containing all 3 slots (got {slot_details!r})")
        else:
            for req_slot in REQUIRED_ANDROID_KVM_SLOTS:
                expected_api, expected_flavor = ANDROID_KVM_SLOT_EXPECTATIONS[req_slot]
                info = slot_details.get(req_slot)
                if not isinstance(info, dict):
                    errors.append(f"slot_details missing required slot {req_slot}")
                    continue
                if info.get("passed") is not True:
                    errors.append(f"slot {req_slot} must record passed=true (got {info.get('passed')!r})")
                if info.get("flavor") != expected_flavor:
                    errors.append(
                        f"slot {req_slot} flavor mismatch: expected {expected_flavor!r}, got {info.get('flavor')!r}"
                    )
                sdk_int = info.get("sdk_int")
                if not _is_exact_int(sdk_int) or sdk_int != expected_api:
                    errors.append(
                        f"slot {req_slot} sdk_int mismatch: expected exact int {expected_api}, got {sdk_int!r}"
                    )

    elif gate_id == "gcp_arm64_heavy":
        passed_set, failed_set, _, base_errs = _extract_gcp_heavy_stage_sets(metrics, status=status)
        errors.extend(base_errs)
        if passed_set is not None and failed_set is not None:
            req_stages, stage_reasons = compute_required_gcp_stages(changed_files or [])
            for stage in req_stages:
                sample = ", ".join(stage_reasons[stage][:3])
                if stage in failed_set:
                    errors.append(
                        f"required stage {stage!r} failed (triggered by {sample})"
                    )
                elif stage not in passed_set:
                    errors.append(
                        f"cannot skip required stage {stage!r} (triggered by {sample})"
                    )
            extra_failed = [s for s in _canonical_stage_list(failed_set) if s not in req_stages]
            if extra_failed:
                errors.append(f"head_failed_stages: {', '.join(extra_failed)}")

    elif gate_id == "local_real_upgrade_canary":
        if metrics.get("sandbox_passed") is not True:
            errors.append(f"sandbox_passed must be true (got {metrics.get('sandbox_passed')!r})")
        if metrics.get("live_25600_passed") is not True:
            errors.append(f"live_25600_passed must be true (got {metrics.get('live_25600_passed')!r})")
        shm = metrics.get("sandbox_health_ms")
        if not _is_finite_number(shm) or not (0 < shm <= 3000):
            errors.append(f"sandbox_health_ms must satisfy 0 < ms <= 3000 (got {shm!r})")
        lhm = metrics.get("live_health_ms")
        if not _is_finite_number(lhm) or not (0 < lhm <= 3000):
            errors.append(f"live_health_ms must satisfy 0 < ms <= 3000 (got {lhm!r})")
        # INVARIANT(§2.9, §6.13): Standard tracks enforce a 5 min (300000 ms) UpgradeMaintenanceGate
        # convergence budget, while full-FTS rebuild tracks (prefix "fts_era") allow up to 7 min
        # (420000 ms); aux migration (<= 20000 ms), initial/live /health, and warm restart (<= 3000 ms)
        # stay fixed, and per-track detail checks keep standard tracks capped at 300000 ms.
        has_fts_era_track = _has_fts_era_canary_track(metrics)
        top_convergence_limit_ms = (
            CANARY_FTS_ERA_CONVERGENCE_LIMIT_MS
            if has_fts_era_track
            else CANARY_STANDARD_CONVERGENCE_LIMIT_MS
        )
        scmm = metrics.get("sandbox_core_migration_ms")
        if not _is_finite_number(scmm) or not (0 < scmm <= top_convergence_limit_ms):
            errors.append(
                f"sandbox_core_migration_ms must satisfy 0 < ms <= {top_convergence_limit_ms} (got {scmm!r})"
            )
        sacmm = metrics.get("sandbox_aux_core_migration_ms")
        if not _is_finite_number(sacmm) or not (0 < sacmm <= 20000):
            errors.append(f"sandbox_aux_core_migration_ms must satisfy 0 < ms <= 20000 (got {sacmm!r})")
        if "sandbox_upgrade_gate_ms" in metrics:
            sugm = metrics.get("sandbox_upgrade_gate_ms")
            if not _is_finite_number(sugm) or not (0 < sugm <= top_convergence_limit_ms):
                errors.append(
                    f"sandbox_upgrade_gate_ms must satisfy 0 < ms <= {top_convergence_limit_ms} (got {sugm!r})"
                )
        sffm = metrics.get("sandbox_full_fts_ms")
        if not _is_finite_number(sffm) or not (0 < sffm <= top_convergence_limit_ms):
            errors.append(
                f"sandbox_full_fts_ms must satisfy 0 < ms <= {top_convergence_limit_ms} (got {sffm!r})"
            )
        swrm = metrics.get("sandbox_warm_restart_ms")
        if not _is_finite_number(swrm) or not (0 < swrm <= 3000):
            errors.append(f"sandbox_warm_restart_ms must satisfy 0 < ms <= 3000 (got {swrm!r})")
        ec = metrics.get("error_count")
        if not _is_exact_int(ec) or ec != 0:
            errors.append(f"error_count must be 0 (got {ec!r})")
        bc = metrics.get("sqlite_busy_count")
        if not _is_exact_int(bc) or bc != 0:
            errors.append(f"sqlite_busy_count must be 0 (got {bc!r})")
        if metrics.get("conservation_audit_passed") is not True:
            errors.append(
                f"conservation_audit_passed must be true (got {metrics.get('conservation_audit_passed')!r})"
            )
        if metrics.get("thumbnail_http_probes_passed") is not True:
            errors.append(
                f"thumbnail_http_probes_passed must be true (got {metrics.get('thumbnail_http_probes_passed')!r})"
            )
        thp = metrics.get("thumbnail_http_probes_checked")
        if not _is_exact_int(thp) or thp < 2:
            errors.append(
                f"thumbnail_http_probes_checked must be an exact int >= 2 (got {thp!r})"
            )
        # Multi-track historical backup upgrade metrics (backward compatible with legacy receipts
        # that omit tracks_executed / historical_backup_tracks_passed / tracks_detail).
        if "tracks_detail" in metrics:
            td = metrics.get("tracks_detail")
            if not isinstance(td, dict):
                errors.append(f"tracks_detail must be a JSON object (got {td!r})")
            else:
                for t_name, t_info in td.items():
                    if not isinstance(t_name, str) or not t_name.strip():
                        errors.append(f"tracks_detail contains invalid track name: {t_name!r}")
                        break
                    if not isinstance(t_info, dict):
                        errors.append(f"tracks_detail[{t_name!r}] must be a JSON object")
                        break
                    if t_info.get("passed") is not True:
                        errors.append(
                            f"tracks_detail[{t_name!r}].passed must be true (got {t_info.get('passed')!r})"
                        )
                    track_limit = (
                        CANARY_FTS_ERA_CONVERGENCE_LIMIT_MS
                        if _is_fts_era_canary_track(t_name)
                        else CANARY_STANDARD_CONVERGENCE_LIMIT_MS
                    )
                    for field in CANARY_TRACK_CONVERGENCE_FIELDS:
                        if field in t_info and t_info[field] is not None:
                            val = t_info[field]
                            if not _is_finite_number(val) or not (0 < val <= track_limit):
                                errors.append(
                                    f"tracks_detail[{t_name!r}].{field} must satisfy "
                                    f"0 < ms <= {track_limit} (got {val!r})"
                                )
        has_tracks_fields = (
            "tracks_executed" in metrics
            or "historical_backup_tracks_passed" in metrics
            or "tracks_detail" in metrics
        )
        if has_tracks_fields:
            if metrics.get("historical_backup_tracks_passed") is not True:
                errors.append(
                    "historical_backup_tracks_passed must be true when multi-track metrics are present "
                    f"(got {metrics.get('historical_backup_tracks_passed')!r})"
                )
            te = metrics.get("tracks_executed")
            if (
                not isinstance(te, list)
                or len(te) < 1
                or not all(isinstance(x, str) and bool(x.strip()) for x in te)
            ):
                errors.append(
                    f"tracks_executed must be a non-empty list of strings (got {te!r})"
                )
            else:
                te_set = {x.strip() for x in te}
                require_both_tracks = (
                    metrics.get("live_25600_upgraded") is True
                    or metrics.get("single_track_mode") is not True
                )
                if require_both_tracks:
                    missing_tracks = [
                        t for t in REQUIRED_CANARY_BACKUP_TRACKS if t not in te_set
                    ]
                    if missing_tracks:
                        errors.append(
                            "tracks_executed missing required historical backup track(s): "
                            f"{', '.join(missing_tracks)} (got {sorted(te_set)!r})"
                        )

    else:
        errors.append(f"unknown gate_id: {gate_id!r}")

    return errors


class ReceiptVerificationResult(tuple):
    """6-tuple (ok, passed, missing, failed, invalid_reasons, raw_receipt) with inheritance metadata."""

    inherited_gates: dict[str, Any]
    missing_gcp_stages: list[str]
    covered_gcp_stages: list[str]
    failed_gcp_stages: list[str]
    inherited_gcp_stages: dict[str, str]

    def __new__(
        cls,
        verified: bool,
        passed_gates: list[str],
        missing_gates: list[str],
        failed_gates: list[str],
        invalid_reasons: dict[str, str],
        raw_receipt: dict[str, Any] | None,
        *,
        inherited_gates: dict[str, Any] | None = None,
        missing_gcp_stages: list[str] | None = None,
        covered_gcp_stages: list[str] | None = None,
        failed_gcp_stages: list[str] | None = None,
        inherited_gcp_stages: dict[str, str] | None = None,
    ) -> ReceiptVerificationResult:
        obj = super().__new__(
            cls,
            (
                verified,
                passed_gates,
                missing_gates,
                failed_gates,
                invalid_reasons,
                raw_receipt,
            ),
        )
        obj.inherited_gates = dict(inherited_gates or {})
        obj.missing_gcp_stages = list(missing_gcp_stages or [])
        obj.covered_gcp_stages = list(covered_gcp_stages or [])
        obj.failed_gcp_stages = list(failed_gcp_stages or [])
        obj.inherited_gcp_stages = dict(inherited_gcp_stages or {})
        return obj

    @property
    def verified(self) -> bool:
        return bool(self[0])

    @property
    def passed_gates(self) -> list[str]:
        return self[1]

    @property
    def missing_gates(self) -> list[str]:
        return self[2]

    @property
    def failed_gates(self) -> list[str]:
        return self[3]

    @property
    def invalid_reasons(self) -> dict[str, str]:
        return self[4]

    @property
    def raw_receipt(self) -> dict[str, Any] | None:
        return self[5]

    def to_dict(self) -> dict[str, Any]:
        return {
            "verified": bool(self[0]),
            "passed_gates": list(self[1]),
            "missing_gates": list(self[2]),
            "failed_gates": list(self[3]),
            "invalid_reasons": dict(self[4]),
            "raw_receipt": self[5],
            "inherited_gates": dict(self.inherited_gates),
            "covered_gcp_stages": list(self.covered_gcp_stages),
            "missing_gcp_stages": list(self.missing_gcp_stages),
            "failed_gcp_stages": list(self.failed_gcp_stages),
            "inherited_gcp_stages": dict(self.inherited_gcp_stages),
        }


def _git_diff_name_only(repo: Path, old_sha: str, new_sha: str) -> list[str]:
    proc = subprocess.run(
        [
            "git",
            "-C",
            str(repo),
            "-c",
            "core.quotePath=false",
            "diff",
            "--no-renames",
            "-z",
            "--name-only",
            f"{old_sha}..{new_sha}",
        ],
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
    )
    if proc.returncode != 0:
        err = proc.stderr.decode("utf-8", errors="replace").strip()
        raise RuntimeError(f"git diff {old_sha}..{new_sha} failed (rc={proc.returncode}): {err}")
    return [
        normalize_repo_path(entry.decode("utf-8", errors="replace"))
        for entry in proc.stdout.split(b"\x00")
        if entry
    ]


def _is_git_ancestor(repo: Path, ancestor_sha: str, descendant_sha: str) -> bool:
    proc = subprocess.run(
        ["git", "-C", str(repo), "merge-base", "--is-ancestor", ancestor_sha, descendant_sha],
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
    )
    return proc.returncode == 0


def _enumerate_candidate_ancestors(repo: Path, head_sha: str, base_ref: str = "") -> list[str]:
    """Enumerate bounded candidate ancestor commits (excluding head_sha) from nearest to farthest."""
    head_norm = head_sha.strip().lower()
    base_clean = (base_ref or "").strip()
    if base_clean:
        try:
            base_sha = resolve_full_commit_sha(repo, base_clean, require_in_repo=True)
        except (AttestationError, ValueError, RuntimeError):
            base_sha = ""
        if base_sha == head_norm:
            return []
        if base_sha and _is_git_ancestor(repo, base_sha, head_norm):
            try:
                out = run_git(
                    repo,
                    [
                        "rev-list",
                        f"--max-count={MAX_ANCESTOR_SEARCH_WITH_BASE + 1}",
                        f"{base_sha}..{head_norm}",
                    ],
                )
            except RuntimeError:
                return []
            between = [
                ln.strip().lower()
                for ln in out.splitlines()
                if ln.strip() and ln.strip().lower() != head_norm
            ]
            if len(between) < MAX_ANCESTOR_SEARCH_WITH_BASE:
                between.append(base_sha)
            return between[:MAX_ANCESTOR_SEARCH_WITH_BASE]

    try:
        out = run_git(
            repo,
            ["rev-list", f"--max-count={MAX_ANCESTOR_SEARCH_NO_BASE + 1}", head_norm],
        )
    except RuntimeError:
        return []
    ancestors = [
        ln.strip().lower()
        for ln in out.splitlines()
        if ln.strip() and ln.strip().lower() != head_norm
    ]
    return ancestors[:MAX_ANCESTOR_SEARCH_NO_BASE]


def _validate_head_gate_entry_envelope(
    receipts_dir: Path,
    sha: str,
    gate: str,
    entry: Any,
    *,
    schema_ver: Any,
    tree_err: str | None,
    receipt_tree_oid: str,
    resolved_tree_oid: str,
    key: bytes | None,
    allow_partial: bool = False,
) -> tuple[dict[str, Any] | None, str | None]:
    """Validate Schema v2 envelope, tree_oid, dirty_worktree, HMAC, and status for a head gate entry."""
    if not isinstance(entry, dict):
        return None, "gate receipt entry must be a JSON object"
    if schema_ver != SCHEMA_VERSION:
        return None, (
            f"unsupported schema_version={schema_ver!r} (expected {SCHEMA_VERSION}; "
            "legacy schema v1 receipts are rejected)"
        )
    if tree_err is not None:
        return None, tree_err
    if not RE_FULL_SHA.match(receipt_tree_oid) or receipt_tree_oid != resolved_tree_oid:
        return None, (
            f"tree_oid mismatch: receipt={receipt_tree_oid!r} != commit^{{tree}}={resolved_tree_oid!r}"
        )
    if key is None:
        return None, f"missing local attestation key ({attest_key_path(receipts_dir)})"
    if entry.get("dirty_worktree") is not False:
        return None, f"dirty_worktree must be false (got {entry.get('dirty_worktree')!r})"

    status = str(entry.get("status") or "").strip().upper()
    metrics = entry.get("metrics")
    if not isinstance(metrics, dict):
        return None, "missing or non-object 'metrics' in gate receipt"

    sig = entry.get("hmac_sha256")
    if not isinstance(sig, str) or not sig.strip():
        return None, "missing hmac_sha256 signature"

    sig_norm = sig.strip().lower()
    expected_sig = compute_gate_hmac(
        key,
        schema_version=SCHEMA_VERSION,
        commit_sha=sha,
        tree_oid=receipt_tree_oid,
        gate_id=gate,
        status=status,
        metrics=metrics,
    )
    if not RE_HEX_64.match(sig_norm) or not hmac.compare_digest(expected_sig, sig_norm):
        return None, "hmac_sha256 signature mismatch (tampered receipt or wrong key)"

    allowed_statuses = ("PASS", "PARTIAL") if allow_partial else ("PASS",)
    if status not in allowed_statuses:
        if gate == "real_bubble_5a" and status == "PARTIAL":
            total_sheets = metrics.get("contact_sheets_total")
            sheet_hint = (
                f" ({total_sheets} contact sheet(s))"
                if _is_exact_int(total_sheets) and total_sheets > 0
                else ""
            )
            return None, (
                f"real_bubble_5a is PARTIAL (awaiting dual-stage AI visual audit sign-off{sheet_hint}); "
                "complete 100% contact-sheet visual audit and run: "
                "bash scripts/verify-real-bubble-suite.sh --sign-visual-audit <audit_report.md> --out-dir <report_dir>"
            )
        expected_desc = "'PASS' or 'PARTIAL'" if allow_partial else "'PASS'"
        return None, f"recorded status is {status!r} (expected {expected_desc})"

    return metrics, None


def verify_receipts(
    receipts_dir: Path,
    full_sha: str,
    required_gates: list[str],
    *,
    repo: Path | None = None,
    changed_files: list[str] | None = None,
    tag: str = "",
    expected_tree_oid: str | None = None,
    repo_go_package_count: int | None = None,
    base_ref: str = "",
    allow_inheritance: bool = True,
) -> ReceiptVerificationResult:
    """Strictly verify Schema v2 receipts, HMAC signatures, tree_oid, hard metrics, and untouched-subtree inheritance.

    Returns a 6-tuple ReceiptVerificationResult:
      (verified, passed_gates, missing_gates, failed_gates, invalid_reasons, raw_receipt)
    with `.inherited_gates`, `.covered_gcp_stages`, `.missing_gcp_stages`,
    `.failed_gcp_stages`, `.inherited_gcp_stages`, and `.to_dict()`.
    """
    sha = full_sha.strip().lower()
    receipt, read_err = read_raw_receipt(receipts_dir, sha)

    passed: list[str] = []
    missing: list[str] = []
    failed: list[str] = []
    invalid_reasons: dict[str, str] = {}
    inherited_gates: dict[str, Any] = {}
    covered_gcp_stages: list[str] = []
    missing_gcp_stages: list[str] = []
    failed_gcp_stages: list[str] = []
    inherited_gcp_stages: dict[str, str] = {}

    req_gcp_stages, gcp_stage_reasons = compute_required_gcp_stages(changed_files or [])

    if read_err is not None:
        for gate in required_gates:
            failed.append(gate)
            invalid_reasons[gate] = read_err
        if "gcp_arm64_heavy" in required_gates:
            missing_gcp_stages = list(req_gcp_stages)
        return ReceiptVerificationResult(
            False,
            passed,
            missing,
            failed,
            invalid_reasons,
            None,
            inherited_gates=inherited_gates,
            missing_gcp_stages=missing_gcp_stages,
            covered_gcp_stages=covered_gcp_stages,
            failed_gcp_stages=failed_gcp_stages,
            inherited_gcp_stages=inherited_gcp_stages,
        )

    if receipt is not None:
        gates_map_raw = receipt.get("gates")
        if not isinstance(gates_map_raw, dict):
            for gate in required_gates:
                failed.append(gate)
                invalid_reasons[gate] = "receipt 'gates' field is not an object"
            if "gcp_arm64_heavy" in required_gates:
                missing_gcp_stages = list(req_gcp_stages)
            return ReceiptVerificationResult(
                False,
                passed,
                missing,
                failed,
                invalid_reasons,
                receipt,
                inherited_gates=inherited_gates,
                missing_gcp_stages=missing_gcp_stages,
                covered_gcp_stages=covered_gcp_stages,
                failed_gcp_stages=failed_gcp_stages,
                inherited_gcp_stages=inherited_gcp_stages,
            )
        gates_map: dict[str, Any] = gates_map_raw
    else:
        gates_map = {}

    if not required_gates:
        return ReceiptVerificationResult(
            True,
            passed,
            missing,
            failed,
            invalid_reasons,
            receipt,
            inherited_gates=inherited_gates,
            missing_gcp_stages=missing_gcp_stages,
            covered_gcp_stages=covered_gcp_stages,
            failed_gcp_stages=failed_gcp_stages,
            inherited_gcp_stages=inherited_gcp_stages,
        )

    # Resolve expected tree OID from git if not explicitly supplied.
    resolved_tree_oid = (expected_tree_oid or "").strip().lower()
    tree_err: str | None = None
    if not resolved_tree_oid:
        if repo is not None:
            try:
                resolved_tree_oid = resolve_commit_tree_oid(repo, sha)
            except RuntimeError as exc:
                tree_err = f"failed to resolve git tree_oid for {sha}: {exc}"
        else:
            tree_err = "repo or expected_tree_oid is required to verify tree_oid"

    schema_ver = receipt.get("schema_version") if receipt is not None else None
    receipt_tree_oid = str(receipt.get("tree_oid") or "").strip().lower() if receipt is not None else ""

    # Anti-Masking Guard (head envelope): if <head_sha>.json exists with invalid schema_version
    # or mismatched tree_oid, reject all required gates immediately without ancestor inheritance.
    if receipt is not None:
        head_envelope_err: str | None = None
        if schema_ver != SCHEMA_VERSION:
            head_envelope_err = (
                f"unsupported schema_version={schema_ver!r} (expected {SCHEMA_VERSION}; "
                "legacy schema v1 receipts are rejected)"
            )
        elif tree_err is not None:
            head_envelope_err = tree_err
        elif not RE_FULL_SHA.match(receipt_tree_oid) or receipt_tree_oid != resolved_tree_oid:
            head_envelope_err = (
                f"tree_oid mismatch: receipt={receipt_tree_oid!r} != commit^{{tree}}={resolved_tree_oid!r}"
            )
        if head_envelope_err is not None:
            for gate in required_gates:
                failed.append(gate)
                invalid_reasons[gate] = head_envelope_err
            if "gcp_arm64_heavy" in required_gates:
                missing_gcp_stages = list(req_gcp_stages)
            return ReceiptVerificationResult(
                False,
                passed,
                missing,
                failed,
                invalid_reasons,
                receipt,
                inherited_gates=inherited_gates,
                missing_gcp_stages=missing_gcp_stages,
                covered_gcp_stages=covered_gcp_stages,
                failed_gcp_stages=failed_gcp_stages,
                inherited_gcp_stages=inherited_gcp_stages,
            )

    key = load_attest_key(receipts_dir)

    # Lazy caches for bounded ancestor inheritance checks
    ancestors_loaded = False
    candidate_ancestors: list[str] = []
    anc_receipt_state_cache: dict[str, tuple[str, dict[str, Any] | None]] = {}
    anc_tree_cache: dict[str, str | None] = {}
    anc_delta_files_cache: dict[str, list[str] | None] = {}
    anc_delta_gcp_stages_cache: dict[str, set[str] | None] = {}
    anc_gcp_state_cache: dict[str, tuple[str, set[str] | None, set[str] | None]] = {}

    def _get_candidate_ancestors() -> list[str]:
        nonlocal ancestors_loaded, candidate_ancestors
        if not ancestors_loaded:
            ancestors_loaded = True
            if allow_inheritance and repo is not None and key is not None:
                candidate_ancestors = _enumerate_candidate_ancestors(repo, sha, base_ref=base_ref)
        return candidate_ancestors

    def _get_anc_tree(anc_sha: str) -> str | None:
        if anc_sha not in anc_tree_cache:
            if repo is None:
                anc_tree_cache[anc_sha] = None
            else:
                try:
                    anc_tree_cache[anc_sha] = resolve_commit_tree_oid(repo, anc_sha)
                except RuntimeError:
                    anc_tree_cache[anc_sha] = None
        return anc_tree_cache[anc_sha]

    def _inspect_anc_receipt(anc_sha: str) -> tuple[str, dict[str, Any] | None]:
        """Classify ancestor receipt top-level as ('absent', None), ('invalid', None), or ('valid', data)."""
        if anc_sha not in anc_receipt_state_cache:
            if not receipt_path_for_commit(receipts_dir, anc_sha).is_file():
                anc_receipt_state_cache[anc_sha] = ("absent", None)
            else:
                data, err = read_raw_receipt(receipts_dir, anc_sha)
                if (
                    err is not None
                    or data is None
                    or data.get("schema_version") != SCHEMA_VERSION
                    or not isinstance(data.get("gates"), dict)
                ):
                    anc_receipt_state_cache[anc_sha] = ("invalid", None)
                else:
                    anc_tree = str(data.get("tree_oid") or "").strip().lower()
                    expected_anc_tree = _get_anc_tree(anc_sha)
                    if not expected_anc_tree or not RE_FULL_SHA.match(anc_tree) or anc_tree != expected_anc_tree:
                        anc_receipt_state_cache[anc_sha] = ("invalid", None)
                    else:
                        anc_receipt_state_cache[anc_sha] = ("valid", data)
        return anc_receipt_state_cache[anc_sha]

    def _get_anc_delta_files(anc_sha: str) -> list[str] | None:
        if anc_sha not in anc_delta_files_cache:
            if repo is None:
                anc_delta_files_cache[anc_sha] = None
            else:
                try:
                    anc_delta_files_cache[anc_sha] = _git_diff_name_only(repo, anc_sha, sha)
                except RuntimeError:
                    anc_delta_files_cache[anc_sha] = None
        return anc_delta_files_cache[anc_sha]

    def _get_anc_delta_gcp_stages(anc_sha: str) -> set[str] | None:
        if anc_sha not in anc_delta_gcp_stages_cache:
            dfiles = _get_anc_delta_files(anc_sha)
            if dfiles is None:
                anc_delta_gcp_stages_cache[anc_sha] = None
            else:
                dstages, _ = compute_required_gcp_stages(dfiles)
                anc_delta_gcp_stages_cache[anc_sha] = set(dstages)
        return anc_delta_gcp_stages_cache[anc_sha]

    def _inspect_anc_entry(
        anc_sha: str,
        gate_id: str,
        *,
        allow_partial: bool = False,
    ) -> tuple[str, dict[str, Any] | None, str]:
        """Classify ancestor gate entry as ('absent', None, ''), ('invalid', None, ''), or ('valid', metrics, status)."""
        if key is None:
            return "invalid", None, ""
        rec_state, anc_data = _inspect_anc_receipt(anc_sha)
        if rec_state == "absent":
            return "absent", None, ""
        if rec_state != "valid" or anc_data is None:
            return "invalid", None, ""
        anc_gates = anc_data["gates"]
        if gate_id not in anc_gates:
            return "absent", None, ""
        anc_entry = anc_gates.get(gate_id)
        if not isinstance(anc_entry, dict):
            return "invalid", None, ""
        if anc_entry.get("dirty_worktree") is not False:
            return "invalid", None, ""
        anc_status = str(anc_entry.get("status") or "").strip().upper()
        allowed_statuses = ("PASS", "PARTIAL") if allow_partial else ("PASS",)
        if anc_status not in allowed_statuses:
            return "invalid", None, anc_status
        anc_metrics = anc_entry.get("metrics")
        if not isinstance(anc_metrics, dict):
            return "invalid", None, anc_status
        anc_tree = str(anc_data.get("tree_oid") or "").strip().lower()
        sig = anc_entry.get("hmac_sha256")
        if not isinstance(sig, str) or not sig.strip():
            return "invalid", None, anc_status
        sig_norm = sig.strip().lower()
        expected_sig = compute_gate_hmac(
            key,
            schema_version=SCHEMA_VERSION,
            commit_sha=anc_sha,
            tree_oid=anc_tree,
            gate_id=gate_id,
            status=anc_status,
            metrics=anc_metrics,
        )
        if not RE_HEX_64.match(sig_norm) or not hmac.compare_digest(expected_sig, sig_norm):
            return "invalid", None, anc_status
        return "pass", anc_metrics, anc_status

    def _get_anc_gcp_state(anc_sha: str) -> tuple[str, set[str] | None, set[str] | None]:
        """Classify ancestor gcp_arm64_heavy as ('absent', None, None), ('invalid', None, None), or ('valid', passed, failed)."""
        if anc_sha not in anc_gcp_state_cache:
            entry_state, anc_metrics, anc_status = _inspect_anc_entry(
                anc_sha, "gcp_arm64_heavy", allow_partial=True
            )
            if entry_state != "pass" or anc_metrics is None:
                anc_gcp_state_cache[anc_sha] = (entry_state, None, None)
            else:
                anc_passed, anc_failed, _, base_errs = _extract_gcp_heavy_stage_sets(
                    anc_metrics, status=anc_status
                )
                if base_errs or anc_passed is None or anc_failed is None:
                    anc_gcp_state_cache[anc_sha] = ("invalid", None, None)
                else:
                    anc_gcp_state_cache[anc_sha] = ("valid", anc_passed, anc_failed)
        return anc_gcp_state_cache[anc_sha]

    for gate in required_gates:
        if gate == "gcp_arm64_heavy":
            head_has_entry = gate in gates_map
            head_status = ""
            head_passed: set[str] = set()
            head_failed: set[str] = set()
            if head_has_entry:
                raw_entry = gates_map.get(gate)
                head_status = (
                    str(raw_entry.get("status") or "").strip().upper()
                    if isinstance(raw_entry, dict)
                    else ""
                )
                head_metrics, env_err = _validate_head_gate_entry_envelope(
                    receipts_dir,
                    sha,
                    gate,
                    raw_entry,
                    schema_ver=schema_ver,
                    tree_err=tree_err,
                    receipt_tree_oid=receipt_tree_oid,
                    resolved_tree_oid=resolved_tree_oid,
                    key=key,
                    allow_partial=True,
                )
                if env_err is not None or head_metrics is None:
                    # Anti-Masking Guard: invalid/FAIL/tampered head entry blocks immediately without ancestor fallback.
                    failed.append(gate)
                    invalid_reasons[gate] = env_err or "invalid gcp_arm64_heavy receipt"
                    missing_gcp_stages = list(req_gcp_stages)
                    covered_gcp_stages = []
                    failed_gcp_stages = []
                    inherited_gcp_stages = {}
                    continue
                hp, hf, _, base_errs = _extract_gcp_heavy_stage_sets(head_metrics, status=head_status)
                if base_errs or hp is None or hf is None:
                    failed.append(gate)
                    invalid_reasons[gate] = "; ".join(base_errs) if base_errs else "invalid gcp_arm64_heavy metrics"
                    missing_gcp_stages = list(req_gcp_stages)
                    covered_gcp_stages = []
                    failed_gcp_stages = []
                    inherited_gcp_stages = {}
                    continue
                head_passed = hp
                head_failed = hf

            if not req_gcp_stages:
                if head_has_entry:
                    if head_status == "PASS" and not head_failed:
                        passed.append(gate)
                    else:
                        failed.append(gate)
                        if head_failed:
                            failed_gcp_stages = _canonical_stage_list(head_failed)
                            invalid_reasons[gate] = (
                                f"head_failed_stages: {', '.join(failed_gcp_stages)} "
                                f"(recorded status is {head_status!r})"
                            )
                        else:
                            invalid_reasons[gate] = f"recorded status is {head_status!r} (expected 'PASS')"
                else:
                    missing.append(gate)
                continue

            # INVARIANT(§6.13): 1A sub-stage verification — any explicit failure on HEAD
            # (whether required or non-required) blocks verification consistently without
            # ancestor fallback; head.passed_stages cover directly; remaining stages scan
            # ancestors with per-stage anti-masking (never cross a corrupt/unclean ancestor
            # or a newer failed stage).
            direct_covered = {s for s in req_gcp_stages if s in head_passed and s not in head_failed}
            failed_gcp_stages = _canonical_stage_list(head_failed)
            remaining_stages = [s for s in req_gcp_stages if s not in direct_covered and s not in head_failed]
            stage_sources: dict[str, str] = {}

            if remaining_stages:
                ancs = _get_candidate_ancestors()
                for stage in remaining_stages:
                    found_anc = ""
                    for anc_sha in ancs:
                        gcp_state, anc_passed, anc_failed = _get_anc_gcp_state(anc_sha)
                        if gcp_state == "invalid":
                            # Anti-Masking Guard: never cross a corrupted/FAIL/tampered/unclean ancestor.
                            break
                        if gcp_state == "absent" or anc_passed is None or anc_failed is None:
                            continue
                        if stage in anc_failed:
                            # Anti-Masking Guard: never jump over a newer failed ancestor to a grandparent PASS.
                            break
                        if stage not in anc_passed:
                            continue
                        delta_stages = _get_anc_delta_gcp_stages(anc_sha)
                        if delta_stages is None or stage in delta_stages:
                            continue
                        found_anc = anc_sha
                        break
                    if found_anc:
                        stage_sources[stage] = found_anc

            inherited_gcp_stages = {s: stage_sources[s] for s in req_gcp_stages if s in stage_sources}
            covered_gcp_stages = [s for s in req_gcp_stages if s in direct_covered or s in stage_sources]
            missing_gcp_stages = [s for s in req_gcp_stages if s not in direct_covered and s not in stage_sources]
            if inherited_gcp_stages:
                inherited_gates[gate] = inherited_gcp_stages

            if not missing_gcp_stages and not head_failed:
                passed.append(gate)
            elif head_has_entry:
                failed.append(gate)
                parts: list[str] = []
                for s in req_gcp_stages:
                    if s in head_failed:
                        parts.append(
                            f"required stage {s!r} failed (triggered by {', '.join(gcp_stage_reasons[s][:3])})"
                        )
                if head_failed:
                    parts.append(
                        f"head_failed_stages: {', '.join(failed_gcp_stages)}"
                    )
                for s in missing_gcp_stages:
                    if s not in head_failed:
                        parts.append(
                            f"cannot skip required stage {s!r} (triggered by {', '.join(gcp_stage_reasons[s][:3])})"
                        )
                invalid_reasons[gate] = "; ".join(parts)
            else:
                missing.append(gate)
            continue

        # Non-GCP gates
        if gate in gates_map:
            head_metrics, env_err = _validate_head_gate_entry_envelope(
                receipts_dir,
                sha,
                gate,
                gates_map.get(gate),
                schema_ver=schema_ver,
                tree_err=tree_err,
                receipt_tree_oid=receipt_tree_oid,
                resolved_tree_oid=resolved_tree_oid,
                key=key,
            )
            if env_err is not None or head_metrics is None:
                # Anti-Masking Guard: never mask a failing/PARTIAL/tampered head receipt with an ancestor.
                failed.append(gate)
                invalid_reasons[gate] = env_err or f"invalid {gate} receipt"
                continue
            metric_errors = validate_gate_metrics(
                gate,
                head_metrics,
                status="PASS",
                changed_files=changed_files,
                tag=tag,
                repo=repo,
                repo_go_package_count=repo_go_package_count,
            )
            if metric_errors:
                failed.append(gate)
                invalid_reasons[gate] = "; ".join(metric_errors)
                continue
            passed.append(gate)
            continue

        # Gate absent on <head_sha>: check untouched-subtree (or pure-unit-test canary) ancestor inheritance.
        # INVARIANT(§6.13): fast_ci never inherits; local_real_upgrade_canary inherits ONLY when
        # ancestor..HEAD delta is 100% pure unit/script tests with zero failing/tampered intermediate ancestors.
        is_pure_test_only_gate = gate in PURE_TEST_ONLY_INHERITABLE_GATES
        if not is_pure_test_only_gate and (gate in NON_INHERITABLE_GATES or gate not in INHERITABLE_GATES):
            missing.append(gate)
            continue

        inherited_sha = ""
        for anc_sha in _get_candidate_ancestors():
            entry_state, anc_metrics, _ = _inspect_anc_entry(anc_sha, gate)
            if entry_state == "invalid":
                # Anti-Masking Guard: never cross a corrupted/FAIL/PARTIAL/tampered ancestor to an older PASS.
                break
            if entry_state == "absent" or anc_metrics is None:
                continue
            anc_metric_errors = validate_gate_metrics(
                gate,
                anc_metrics,
                status="PASS",
                changed_files=None,
                tag=tag,
                repo=repo,
                repo_go_package_count=repo_go_package_count,
            )
            if anc_metric_errors:
                # Anti-Masking Guard: explicit gate entry with invalid metrics blocks older fallback.
                break
            delta_files = _get_anc_delta_files(anc_sha)
            if delta_files is None:
                continue
            if is_pure_test_only_gate:
                if not is_pure_unit_test_only_delta(delta_files):
                    continue
            elif any(matches_gate_watch(f, gate, include_runners=True) for f in delta_files):
                continue
            inherited_sha = anc_sha
            break

        if inherited_sha:
            inherited_gates[gate] = inherited_sha
            passed.append(gate)
        else:
            missing.append(gate)

    ok = len(missing) == 0 and len(failed) == 0
    return ReceiptVerificationResult(
        ok,
        passed,
        missing,
        failed,
        invalid_reasons,
        receipt,
        inherited_gates=inherited_gates,
        missing_gcp_stages=missing_gcp_stages,
        covered_gcp_stages=covered_gcp_stages,
        failed_gcp_stages=failed_gcp_stages,
        inherited_gcp_stages=inherited_gcp_stages,
    )


def verify_receipts_with_details(
    receipts_dir: Path,
    full_sha: str,
    required_gates: list[str],
    *,
    repo: Path | None = None,
    changed_files: list[str] | None = None,
    tag: str = "",
    expected_tree_oid: str | None = None,
    repo_go_package_count: int | None = None,
    base_ref: str = "",
    allow_inheritance: bool = True,
) -> dict[str, Any]:
    """Verify Schema v2 receipts and return a structured result dict including inherited_gates & missing_gcp_stages."""
    return verify_receipts(
        receipts_dir,
        full_sha,
        required_gates,
        repo=repo,
        changed_files=changed_files,
        tag=tag,
        expected_tree_oid=expected_tree_oid,
        repo_go_package_count=repo_go_package_count,
        base_ref=base_ref,
        allow_inheritance=allow_inheritance,
    ).to_dict()


def _build_cli_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(description="Internal runner attestation CLI (Schema v2).")
    sub = p.add_subparsers(dest="cmd", required=True)

    rec = sub.add_parser("record", help="Record an HMAC-attested Schema v2 gate receipt")
    rec.add_argument("--repo", default=".", help="Path to Git repository")
    rec.add_argument("--receipts-dir", default="", help="Optional receipts directory override")
    rec.add_argument("--gate", required=True, choices=GATE_ORDER, help="Gate ID")
    rec.add_argument("--status", required=True, choices=("PASS", "FAIL", "PARTIAL"), help="Gate status")
    rec.add_argument("--commit", default="HEAD", help="Commit SHA or git ref (default: HEAD)")
    rec.add_argument("--runner", required=True, help="Authoritative runner script identifier")
    rec.add_argument("--evidence", default="", help="Evidence summary")
    rec.add_argument("--metrics-json", required=True, help="JSON object string of machine metrics")
    rec.add_argument("--host", default=None, help="Optional host label")
    rec.add_argument("--remote-tree-oid", default=None, help="Remote clean worktree tree OID for remote attestation")
    rec.add_argument("--remote-dirty-worktree", action="store_true", help="Flag remote worktree dirty (causes rejection)")

    slot = sub.add_parser("merge-android-slot", help="Accumulate an Android KVM matrix slot")
    slot.add_argument("--repo", default=".", help="Path to Git repository")
    slot.add_argument("--receipts-dir", default="", help="Optional receipts directory override")
    slot.add_argument("--slot", required=True, choices=REQUIRED_ANDROID_KVM_SLOTS, help="Android KVM slot")
    slot.add_argument("--passed", required=True, choices=("true", "false"), help="Whether this slot passed")
    slot.add_argument("--commit", default="HEAD", help="Commit SHA or git ref (default: HEAD)")
    slot.add_argument("--runner", default="scripts/verify-android-kvm-matrix.sh", help="Runner identifier")
    slot.add_argument("--evidence", default="", help="Evidence summary")
    slot.add_argument("--slot-metrics-json", default="{}", help="Optional per-slot JSON metrics")
    slot.add_argument("--host", default=None, help="Optional host label")
    slot.add_argument("--remote-tree-oid", default=None, help="Remote tree OID")

    sva = sub.add_parser(
        "sign-visual-audit",
        help="Promote an HMAC-valid real_bubble_5a PARTIAL receipt to PASS after dual-stage AI visual audit",
    )
    sva.add_argument("--repo", default=".", help="Path to Git repository")
    sva.add_argument("--receipts-dir", default="", help="Optional receipts directory override")
    sva.add_argument("--commit", default="HEAD", help="Commit SHA or git ref (default: HEAD)")
    sva.add_argument("--report", required=True, help="Path to dual-stage visual audit Markdown report")
    sva.add_argument("--out-dir", default="", help="Optional report directory to verify contact sheet files exist")
    sva.add_argument("--host", default=None, help="Optional host label")
    sva.add_argument("--remote-tree-oid", default=None, help="Remote clean worktree tree OID")
    sva.add_argument("--remote-dirty-worktree", action="store_true", help="Flag remote worktree dirty")
    return p


def main(argv: list[str] | None = None) -> int:
    parser = _build_cli_parser()
    args = parser.parse_args(argv)
    repo = Path(args.repo).expanduser().resolve()
    rdir = Path(os.path.expanduser(args.receipts_dir)).resolve() if args.receipts_dir.strip() else default_receipts_dir()

    try:
        if args.cmd == "record":
            status_upper = str(args.status).strip().upper()
            if args.gate == "real_bubble_5a" and status_upper == "PASS":
                raise AttestationError(
                    "Refusing CLI `record --gate real_bubble_5a --status PASS`: "
                    "real_bubble_5a must first be recorded as PARTIAL via "
                    "`bash scripts/verify-real-bubble-suite.sh --browser both --with-android --require-corpus --record-receipt` "
                    "and promoted to PASS via `sign-visual-audit` "
                    "(`bash scripts/verify-real-bubble-suite.sh --sign-visual-audit <audit_report.md> --out-dir <report_dir>`)"
                )
            if args.gate == "android_kvm_smoke":
                raise AttestationError(
                    "Refusing CLI `record --gate android_kvm_smoke`: "
                    "android_kvm_smoke must accumulate all 3 required slots via `merge-android-slot` "
                    "(`bash scripts/verify-android-kvm-matrix.sh --slot all --record-receipt`)"
                )
            metrics = json.loads(args.metrics_json)
            rpath, payload = record_attested_receipt(
                repo,
                args.gate,
                args.status,
                metrics,
                commit=args.commit,
                evidence=args.evidence,
                runner=args.runner,
                receipts_dir=rdir,
                host=args.host,
                remote_tree_oid=args.remote_tree_oid,
                remote_dirty_worktree=args.remote_dirty_worktree,
            )
            recorded_status = payload["gates"][args.gate]["status"]
            print(
                f"[GATE-ATTEST] Recorded {args.gate}={recorded_status} (schema v{SCHEMA_VERSION}) "
                f"for {payload['commit_sha']} (tree={payload['tree_oid'][:12]}) -> {rpath}"
            )
            return 0
        if args.cmd == "merge-android-slot":
            slot_metrics = json.loads(args.slot_metrics_json)
            passed_bool = args.passed == "true"
            rpath, payload = merge_android_kvm_slot(
                repo,
                args.slot,
                passed=passed_bool,
                slot_metrics=slot_metrics,
                commit=args.commit,
                evidence=args.evidence,
                runner=args.runner,
                receipts_dir=rdir,
                host=args.host,
                remote_tree_oid=args.remote_tree_oid,
            )
            gate_entry = payload["gates"]["android_kvm_smoke"]
            slots_str = ",".join(gate_entry["metrics"]["slots"])
            print(
                f"[GATE-ATTEST] Merged android_kvm_smoke slot={args.slot} passed={passed_bool} -> "
                f"status={gate_entry['status']} slots=[{slots_str}] for {payload['commit_sha']} -> {rpath}"
            )
            return 0
        if args.cmd == "sign-visual-audit":
            out_dir_arg = Path(os.path.expanduser(args.out_dir)).resolve() if args.out_dir.strip() else None
            rpath, payload = sign_real_bubble_visual_audit(
                repo,
                Path(args.report),
                commit=args.commit,
                out_dir=out_dir_arg,
                receipts_dir=rdir,
                host=args.host,
                remote_tree_oid=args.remote_tree_oid,
                remote_dirty_worktree=args.remote_dirty_worktree,
            )
            gate_entry = payload["gates"]["real_bubble_5a"]
            verified_sheets = gate_entry["metrics"]["visual_audit_sheets_verified"]
            report_sha = gate_entry["metrics"]["visual_audit_report_sha256"]
            print(
                f"[GATE-ATTEST] Promoted real_bubble_5a PARTIAL -> PASS "
                f"(sheets={verified_sheets}, report_sha256={report_sha[:12]}) "
                f"for {payload['commit_sha']} (tree={payload['tree_oid'][:12]}) -> {rpath}"
            )
            return 0
    except (AttestationError, ValueError, RuntimeError, OSError, json.JSONDecodeError) as exc:
        print(f"[GATE-ATTEST ERROR] {exc}", file=sys.stderr)
        return 2
    return 2


if __name__ == "__main__":
    raise SystemExit(main())
