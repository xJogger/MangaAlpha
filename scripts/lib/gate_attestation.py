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
from typing import Any, Iterator

try:
    import fcntl  # type: ignore[import-not-found]
except ImportError:  # pragma: no cover - non-POSIX fallback
    fcntl = None  # type: ignore[assignment]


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

GCP_HEAVY_ALL_STAGES: frozenset[str] = frozenset({
    "go-fuzz",
    "cpp-fuzz",
    "soak",
    "docker",
    "apk",
})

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
RE_RELEASE_MINOR_TAG = re.compile(r"^v[0-9]+\.[0-9]+\.0$")
RE_RELEASE_PATCH_TAG = re.compile(r"^v[0-9]+\.[0-9]+\.[1-9][0-9]*$")
RE_RELEASE_ANY_TAG = re.compile(r"^v[0-9]+\.[0-9]+\.[0-9]+$")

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


# Blast-radius rules for patch-release skipped_stages validation in gcp_arm64_heavy.
# Each entry maps forbidden skipped stage(s) to the triggering path globs.
GCP_HEAVY_FORBIDDEN_SKIP_RULES: tuple[tuple[tuple[str, ...], tuple[re.Pattern[str], ...], str], ...] = (
    (
        ("apk",),
        tuple(compile_glob(p) for p in ("android/**", "mobile/**", "**/*.mabm")),
        "android/**, mobile/**, or **/*.mabm",
    ),
    (
        ("cpp-fuzz", "apk"),
        tuple(compile_glob(p) for p in ("**/jni/**",)),
        "**/jni/**",
    ),
    (
        ("go-fuzz", "soak"),
        tuple(compile_glob(p) for p in ("cmd/**", "internal/**", "go.mod", "go.sum")),
        "cmd/**, internal/**, go.mod, or go.sum",
    ),
    (
        ("docker",),
        tuple(compile_glob(p) for p in ("Dockerfile*", "./docker-compose*.yml", "docker/**", "cmd/server/**")),
        "Dockerfile*, ./docker-compose*.yml, docker/**, or cmd/server/**",
    ),
)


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
        sig = compute_gate_hmac(
            key,
            schema_version=SCHEMA_VERSION,
            commit_sha=commit_sha,
            tree_oid=tree_oid,
            gate_id=gate_id,
            status=status_norm,
            metrics=metrics,
        )
        gates = _load_existing_v2_gates(rdir, commit_sha, tree_oid)
        gates[gate_id] = {
            "status": status_norm,
            "recorded_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
            "runner": (runner or "").strip(),
            "dirty_worktree": False,
            "evidence": (evidence or "").strip(),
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


def _normalize_skipped_stages(raw_skipped: Any) -> tuple[set[str] | None, str | None]:
    if raw_skipped is None:
        return set(), None
    if not isinstance(raw_skipped, list):
        return None, "skipped_stages must be a list of strings"
    out: set[str] = set()
    for item in raw_skipped:
        if not isinstance(item, str) or not item.strip():
            return None, f"skipped_stages contains invalid entry: {item!r}"
        norm = item.strip().lower().replace("_", "-")
        if norm == "fuzz":
            out.add("go-fuzz")
            out.add("cpp-fuzz")
        else:
            out.add(norm)
    return out, None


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
        if not _is_exact_int(sp) or sp != 12:
            errors.append(f"suites_passed must be 12 (got {sp!r})")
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
        rc = metrics.get("remote_exit_code")
        if not _is_exact_int(rc) or rc != 0:
            errors.append(f"remote_exit_code must be 0 (got {rc!r})")
        if metrics.get("cleanup_verified") is not True:
            errors.append(f"cleanup_verified must be true (got {metrics.get('cleanup_verified')!r})")
        sha_val = metrics.get("summary_sha256")
        if not isinstance(sha_val, str) or not sha_val.strip():
            errors.append("summary_sha256 must be a non-empty string")

        skipped_set, skip_err = _normalize_skipped_stages(metrics.get("skipped_stages"))
        if skip_err is not None or skipped_set is None:
            errors.append(skip_err or "invalid skipped_stages")
        else:
            if GCP_HEAVY_ALL_STAGES.issubset(skipped_set):
                errors.append(
                    "skipped_stages cannot skip all 5 heavy-verify stages "
                    f"({', '.join(sorted(GCP_HEAVY_ALL_STAGES))})"
                )
            tag_clean = (tag or "").strip()
            if tag_clean and RE_RELEASE_MINOR_TAG.match(tag_clean):
                if skipped_set:
                    errors.append(
                        f"release tag {tag_clean} (vX.Y.0) forbids skipping any stages "
                        f"(got skipped_stages={sorted(skipped_set)})"
                    )
            else:
                norm_files = [
                    f.replace("\\", "/").lstrip("./")
                    for f in (changed_files or [])
                    if isinstance(f, str) and f.strip()
                ]
                for forbidden_stages, patterns, label in GCP_HEAVY_FORBIDDEN_SKIP_RULES:
                    hits = [f for f in norm_files if any(p.match(f) for p in patterns)]
                    if not hits:
                        continue
                    violated = sorted(s for s in forbidden_stages if s in skipped_set)
                    if violated:
                        sample = ", ".join(hits[:3])
                        errors.append(
                            f"cannot skip {', '.join(violated)} when changed files match {label} (e.g. {sample})"
                        )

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
        # INVARIANT(§2.9, §6.13): UpgradeMaintenanceGate convergence budget is 5 min (300000 ms),
        # while initial /health, live /health, and second warm restart must stay <= 3000 ms.
        scmm = metrics.get("sandbox_core_migration_ms")
        if not _is_finite_number(scmm) or not (0 < scmm <= 300000):
            errors.append(f"sandbox_core_migration_ms must satisfy 0 < ms <= 300000 (got {scmm!r})")
        if "sandbox_upgrade_gate_ms" in metrics:
            sugm = metrics.get("sandbox_upgrade_gate_ms")
            if not _is_finite_number(sugm) or not (0 < sugm <= 300000):
                errors.append(f"sandbox_upgrade_gate_ms must satisfy 0 < ms <= 300000 (got {sugm!r})")
        sffm = metrics.get("sandbox_full_fts_ms")
        if not _is_finite_number(sffm) or not (0 < sffm <= 300000):
            errors.append(f"sandbox_full_fts_ms must satisfy 0 < ms <= 300000 (got {sffm!r})")
        swrm = metrics.get("sandbox_warm_restart_ms")
        if not _is_finite_number(swrm) or not (0 < swrm <= 3000):
            errors.append(f"sandbox_warm_restart_ms must satisfy 0 < ms <= 3000 (got {swrm!r})")
        ec = metrics.get("error_count")
        if not _is_exact_int(ec) or ec != 0:
            errors.append(f"error_count must be 0 (got {ec!r})")
        bc = metrics.get("sqlite_busy_count")
        if not _is_exact_int(bc) or bc != 0:
            errors.append(f"sqlite_busy_count must be 0 (got {bc!r})")

    else:
        errors.append(f"unknown gate_id: {gate_id!r}")

    return errors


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
) -> tuple[bool, list[str], list[str], list[str], dict[str, str], dict[str, Any] | None]:
    """Strictly verify Schema v2 receipts, HMAC signatures, tree_oid, and hard gate metrics.

    Returns:
      (verified, passed_gates, missing_gates, failed_gates, invalid_reasons, raw_receipt)
    """
    sha = full_sha.strip().lower()
    receipt, read_err = read_raw_receipt(receipts_dir, sha)

    passed: list[str] = []
    missing: list[str] = []
    failed: list[str] = []
    invalid_reasons: dict[str, str] = {}

    if read_err is not None:
        for gate in required_gates:
            failed.append(gate)
            invalid_reasons[gate] = read_err
        return False, passed, missing, failed, invalid_reasons, None

    if receipt is None:
        return len(required_gates) == 0, passed, list(required_gates), failed, invalid_reasons, None

    gates_map = receipt.get("gates")
    if not isinstance(gates_map, dict):
        for gate in required_gates:
            failed.append(gate)
            invalid_reasons[gate] = "receipt 'gates' field is not an object"
        return False, passed, missing, failed, invalid_reasons, receipt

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

    schema_ver = receipt.get("schema_version")
    receipt_tree_oid = str(receipt.get("tree_oid") or "").strip().lower()
    key = load_attest_key(receipts_dir)

    for gate in required_gates:
        if gate not in gates_map:
            missing.append(gate)
            continue

        entry = gates_map.get(gate)
        if not isinstance(entry, dict):
            failed.append(gate)
            invalid_reasons[gate] = "gate receipt entry must be a JSON object"
            continue

        if schema_ver != SCHEMA_VERSION:
            failed.append(gate)
            invalid_reasons[gate] = (
                f"unsupported schema_version={schema_ver!r} (expected {SCHEMA_VERSION}; "
                "legacy schema v1 receipts are rejected)"
            )
            continue

        if tree_err is not None:
            failed.append(gate)
            invalid_reasons[gate] = tree_err
            continue

        if not RE_FULL_SHA.match(receipt_tree_oid) or receipt_tree_oid != resolved_tree_oid:
            failed.append(gate)
            invalid_reasons[gate] = (
                f"tree_oid mismatch: receipt={receipt_tree_oid!r} != commit^{{tree}}={resolved_tree_oid!r}"
            )
            continue

        if key is None:
            failed.append(gate)
            invalid_reasons[gate] = f"missing local attestation key ({attest_key_path(receipts_dir)})"
            continue

        if entry.get("dirty_worktree") is not False:
            failed.append(gate)
            invalid_reasons[gate] = f"dirty_worktree must be false (got {entry.get('dirty_worktree')!r})"
            continue

        status = str(entry.get("status") or "").strip().upper()
        metrics = entry.get("metrics")
        if not isinstance(metrics, dict):
            failed.append(gate)
            invalid_reasons[gate] = "missing or non-object 'metrics' in gate receipt"
            continue

        sig = entry.get("hmac_sha256")
        if not isinstance(sig, str) or not sig.strip():
            failed.append(gate)
            invalid_reasons[gate] = "missing hmac_sha256 signature"
            continue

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
            failed.append(gate)
            invalid_reasons[gate] = "hmac_sha256 signature mismatch (tampered receipt or wrong key)"
            continue

        if status != "PASS":
            failed.append(gate)
            if gate == "real_bubble_5a" and status == "PARTIAL":
                total_sheets = metrics.get("contact_sheets_total")
                sheet_hint = (
                    f" ({total_sheets} contact sheet(s))"
                    if _is_exact_int(total_sheets) and total_sheets > 0
                    else ""
                )
                invalid_reasons[gate] = (
                    f"real_bubble_5a is PARTIAL (awaiting dual-stage AI visual audit sign-off{sheet_hint}); "
                    "complete 100% contact-sheet visual audit and run: "
                    "bash scripts/verify-real-bubble-suite.sh --sign-visual-audit <audit_report.md> --out-dir <report_dir>"
                )
            else:
                invalid_reasons[gate] = f"recorded status is {status!r} (expected 'PASS')"
            continue

        metric_errors = validate_gate_metrics(
            gate,
            metrics,
            status=status,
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

    ok = len(missing) == 0 and len(failed) == 0
    return ok, passed, missing, failed, invalid_reasons, receipt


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
            print(
                f"[GATE-ATTEST] Recorded {args.gate}={args.status} (schema v{SCHEMA_VERSION}) "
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
