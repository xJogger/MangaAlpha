#!/usr/bin/env python3
# INVARIANT(§6.13)
"""Blast-radius path exclusions and pure-unit-test inheritance policy for release gates.

Centralizes two narrow, fail-closed release-gate optimizations so `gate_attestation.py`
and `compute-required-gates.py` stay aligned without growing monolithic:
  1. `GATE_PATH_EXCLUDE_RULES`: excludes Go test-only files (`**/*_test.go`) from
     `web_e2e_dual` blast-radius triggering and ancestor invalidation (since `*_test.go`
     files are never compiled into the tested server binary; `go_race` still runs).
  2. `PURE_UNIT_TEST_ONLY_PATTERNS` / `is_pure_unit_test_only_delta`: allows
     `local_real_upgrade_canary` to inherit a verified ancestor PASS receipt ONLY when
     100% of `ancestor..HEAD` changed files are pure unit/script test files (zero
     production source, docs, build config, workflow, or runner changes) and anti-masking
     guards pass. `fast_ci` remains strictly non-inheritable.
"""

from __future__ import annotations

import re
from typing import Iterable


GATE_PATH_EXCLUDE_RULES: dict[str, tuple[str, ...]] = {
    "web_e2e_dual": (
        "**/*_test.go",
    ),
}

PURE_UNIT_TEST_ONLY_PATTERNS: tuple[str, ...] = (
    "**/*_test.go",
    "scripts/*.test.cjs",
    "scripts/helpers/**",
    "scripts/test_*.py",
    "android/app/src/test/**",
    "android/app/src/testStandard/**",
    "android/app/src/testEink/**",
    "android/app/src/androidTest/**",
    "android/app/src/main/jni/tests/**",
)

PURE_TEST_ONLY_INHERITABLE_GATES: frozenset[str] = frozenset({
    "local_real_upgrade_canary",
})


def _normalize_repo_path(rel_path: str) -> str:
    """Normalize a repository-relative path without stripping leading dots."""
    norm = rel_path.replace("\\", "/").strip()
    while norm.startswith("./"):
        norm = norm[2:]
    while norm.startswith("/"):
        norm = norm[1:]
    return norm


def _compile_glob(pattern: str) -> re.Pattern[str]:
    """Compile a repository-relative glob pattern into a regex (matching gate_attestation)."""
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


COMPILED_GATE_EXCLUDE_RULES: dict[str, tuple[re.Pattern[str], ...]] = {
    gate: tuple(_compile_glob(pat) for pat in patterns)
    for gate, patterns in GATE_PATH_EXCLUDE_RULES.items()
}

COMPILED_PURE_UNIT_TEST_PATTERNS: tuple[re.Pattern[str], ...] = tuple(
    _compile_glob(pat) for pat in PURE_UNIT_TEST_ONLY_PATTERNS
)


def is_gate_path_excluded(rel_path: str, gate: str) -> bool:
    """Return True if rel_path is explicitly excluded from triggering/invalidating gate."""
    norm = _normalize_repo_path(rel_path)
    if not norm:
        return False
    return any(p.match(norm) for p in COMPILED_GATE_EXCLUDE_RULES.get(gate, ()))


def matches_gate_watch(
    rel_path: str,
    gate: str,
    *,
    include_patterns: Iterable[re.Pattern[str]],
    runner_patterns: Iterable[re.Pattern[str]] = (),
) -> bool:
    """Return True if rel_path triggers/invalidates gate (runner edits are never excluded)."""
    norm = _normalize_repo_path(rel_path)
    if not norm:
        return False
    if any(p.match(norm) for p in runner_patterns):
        return True
    if not any(p.match(norm) for p in include_patterns):
        return False
    return not is_gate_path_excluded(norm, gate)


def is_pure_unit_test_only_delta(delta_files: Iterable[str] | None) -> bool:
    """Return True iff every file in delta_files strictly matches PURE_UNIT_TEST_ONLY_PATTERNS.

    Empty deltas (identical git trees) return True; None, malformed entries, path-traversal
    segments ('..'), or any non-whitelist file (docs, prod code, workflows, runners, scripts/lib)
    fail-closed and return False.
    """
    if delta_files is None:
        return False
    for entry in delta_files:
        if not isinstance(entry, str):
            return False
        norm = _normalize_repo_path(entry)
        if not norm or ".." in norm.split("/"):
            return False
        if not any(p.match(norm) for p in COMPILED_PURE_UNIT_TEST_PATTERNS):
            return False
    return True
