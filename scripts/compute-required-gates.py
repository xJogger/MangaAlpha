#!/usr/bin/env python3
"""Blast-radius required-gate calculator and commit-bound gate receipt manager (WP4.2).

Computes the exact set of required verification gates from ``git diff --name-only
<base>..<head>`` and an optional release ``--tag``, and records/verifies
40-character-commit-SHA-bound JSON pass receipts stored outside the repository at:
``${MA_GATE_RECEIPTS_DIR:-$HOME/.local/share/fake-komga-115/gate-receipts}/<40-char-sha>.json``.
"""

from __future__ import annotations

import argparse
from datetime import datetime, timezone
import json
import os
from pathlib import Path
import re
import socket
import subprocess
import sys
import tempfile
from typing import Any


EMPTY_TREE_OID = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
DEFAULT_RECEIPTS_REL = os.path.join(".local", "share", "fake-komga-115", "gate-receipts")

GATE_ORDER: tuple[str, ...] = (
    "fast_ci",
    "go_race",
    "cpp_fuzz_60s",
    "web_e2e_dual",
    "real_bubble_5a",
    "android_kvm_smoke",
    "gcp_arm64_heavy",
)

RE_FULL_SHA = re.compile(r"^[0-9a-fA-F]{40}$")
RE_RELEASE_MINOR_TAG = re.compile(r"^v[0-9]+\.[0-9]+\.0$")
RE_RELEASE_ANY_TAG = re.compile(r"^v[0-9]+\.[0-9]+\.[0-9]+$")

GATE_PATH_RULES: dict[str, tuple[str, ...]] = {
    "go_race": (
        "cmd/**",
        "internal/**",
        "mobile/**",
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
    "gcp_arm64_heavy": (
        "internal/database/**",
        "internal/fswatch/**",
        "internal/cd2watch/**",
        "internal/archive/**",
        "internal/extmeta/**",
        "cmd/server/**",
        "Dockerfile",
        "./docker-compose*.yml",
        "docker/**",
        "android/app/src/main/jni/**",
        "*.mabm",
        "mobile/**",
    ),
}

GATE_COMMANDS: dict[str, str] = {
    "fast_ci": (
        "python3 scripts/privacy-history-scan.py --working-tree && "
        "node scripts/ui-bundle.cjs --check && node --test scripts/*.test.cjs && "
        "PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=scripts/lib python3 -m unittest discover -s scripts -p 'test_*.py' -v && "
        "go vet ./... && GOOS=windows GOARCH=amd64 go vet ./..."
    ),
    "go_race": "MA_RECORD_GATE_RECEIPT=1 bash scripts/go-test-race.sh",
    "cpp_fuzz_60s": "bash scripts/heavy-verify/run-all.sh --only-cpp-fuzz --fuzz-seconds 60",
    "web_e2e_dual": (
        "bash scripts/build-reader.sh && CGO_ENABLED=0 go build -o <server_bin> ./cmd/server && "
        "for b in chromium webkit; do "
        "for s in progress.e2e.py series_detail.e2e.py eink.e2e.py swipe.e2e.py kobo.e2e.py bubble.e2e.py; do "
        "FK115_E2E_BROWSER=$b python3 web/reader/$s <server_bin> || exit 1; "
        "done; done"
    ),
    "real_bubble_5a": (
        "bash scripts/verify-real-bubble-suite.sh --browser both --with-android --require-corpus --record-receipt"
    ),
    "android_kvm_smoke": (
        "for f in standard eink; do "
        "bash scripts/verify-android-emu-smoke.sh --flavor $f --apk <path/to/app-$f.apk> --out-dir <out-dir>/$f || exit 1; "
        "done"
    ),
    "gcp_arm64_heavy": "bash scripts/heavy-verify/run-all.sh --fuzz-seconds 60 --scale c1 --soak-seconds 300",
}


def compile_glob(pattern: str) -> re.Pattern[str]:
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


COMPILED_GATE_RULES: dict[str, tuple[re.Pattern[str], ...]] = {
    gate: tuple(compile_glob(pat) for pat in patterns)
    for gate, patterns in GATE_PATH_RULES.items()
}


def match_glob(rel_path: str, pattern: str) -> bool:
    norm = rel_path.replace("\\", "/").lstrip("./")
    return bool(compile_glob(pattern).match(norm))


def compute_required_gates(
    changed_files: list[str],
    tag: str = "",
) -> tuple[list[str], dict[str, list[str]]]:
    """Return ordered required gate IDs and the triggering files/reasons for each gate."""
    norm_files = sorted({f.replace("\\", "/").lstrip("./") for f in changed_files if f and f.strip()})
    tag_clean = (tag or "").strip()

    reasons: dict[str, list[str]] = {"fast_ci": ["always required"]}

    for gate in ("go_race", "cpp_fuzz_60s", "web_e2e_dual", "real_bubble_5a", "android_kvm_smoke"):
        pats = COMPILED_GATE_RULES[gate]
        hits = [f for f in norm_files if any(p.match(f) for p in pats)]
        if hits:
            reasons[gate] = hits

    heavy_reasons: list[str] = []
    if tag_clean and RE_RELEASE_MINOR_TAG.match(tag_clean):
        heavy_reasons.append(f"tag:{tag_clean} matches vX.Y.0")
    if tag_clean and RE_RELEASE_ANY_TAG.match(tag_clean):
        pats = COMPILED_GATE_RULES["gcp_arm64_heavy"]
        heavy_hits = [f for f in norm_files if any(p.match(f) for p in pats)]
        heavy_reasons.extend(heavy_hits)
    if heavy_reasons:
        reasons["gcp_arm64_heavy"] = heavy_reasons

    ordered = [g for g in GATE_ORDER if g in reasons]
    return ordered, reasons


def default_receipts_dir() -> Path:
    env_dir = (os.environ.get("MA_GATE_RECEIPTS_DIR") or "").strip()
    if env_dir:
        return Path(os.path.expanduser(env_dir))
    return Path.home() / DEFAULT_RECEIPTS_REL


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


def resolve_full_commit_sha(repo: Path, ref_or_sha: str) -> str:
    token = (ref_or_sha or "").strip()
    if not token:
        raise ValueError("Commit SHA or git ref must not be empty")
    if RE_FULL_SHA.match(token):
        # Verify via git when inside a git repo if possible; still accept explicit 40-char SHA directly.
        proc = subprocess.run(
            ["git", "-C", str(repo), "rev-parse", "--verify", f"{token}^{{commit}}"],
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
        )
        if proc.returncode == 0 and RE_FULL_SHA.match(proc.stdout.strip()):
            return proc.stdout.strip().lower()
        return token.lower()
    resolved = run_git(repo, ["rev-parse", "--verify", f"{token}^{{commit}}"]).strip().lower()
    if not RE_FULL_SHA.match(resolved):
        raise RuntimeError(f"Failed to resolve {token!r} to a 40-character commit SHA (got {resolved!r})")
    return resolved


def get_changed_files(repo: Path, base: str, head: str) -> list[str]:
    head_sha = resolve_full_commit_sha(repo, head)
    base_clean = (base or "").strip()
    if not base_clean:
        diff_args = ["-c", "core.quotePath=false", "diff", "--no-renames", "-z", "--name-only", EMPTY_TREE_OID, head_sha]
    else:
        base_sha = resolve_full_commit_sha(repo, base_clean)
        diff_args = ["-c", "core.quotePath=false", "diff", "--no-renames", "-z", "--name-only", f"{base_sha}..{head_sha}"]
    proc = subprocess.run(
        ["git", "-C", str(repo), *diff_args],
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
    )
    if proc.returncode != 0:
        err = proc.stderr.decode("utf-8", errors="replace").strip()
        raise RuntimeError(f"git {' '.join(diff_args)} failed (rc={proc.returncode}): {err}")
    return [
        entry.decode("utf-8", errors="replace")
        for entry in proc.stdout.split(b"\x00")
        if entry
    ]


def receipt_path_for_commit(receipts_dir: Path, full_sha: str) -> Path:
    sha = full_sha.strip().lower()
    if not RE_FULL_SHA.match(sha):
        raise ValueError(f"Receipt requires a full 40-char hex commit SHA, got {full_sha!r}")
    return receipts_dir / f"{sha}.json"


def read_receipt(receipts_dir: Path, full_sha: str) -> dict[str, Any] | None:
    path = receipt_path_for_commit(receipts_dir, full_sha)
    if not path.is_file():
        return None
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError):
        return None
    if not isinstance(data, dict):
        return None
    if str(data.get("commit_sha") or "").strip().lower() != full_sha.strip().lower():
        return None
    gates = data.get("gates")
    if not isinstance(gates, dict):
        return None
    return data


def record_receipt(
    receipts_dir: Path,
    full_sha: str,
    gate_id: str,
    status: str,
    evidence: str,
    *,
    host: str | None = None,
) -> tuple[Path, dict[str, Any]]:
    sha = full_sha.strip().lower()
    if not RE_FULL_SHA.match(sha):
        raise ValueError(f"Expected 40-character hex commit SHA, got {full_sha!r}")
    if gate_id not in GATE_ORDER:
        raise ValueError(f"Unknown gate_id {gate_id!r}; expected one of {', '.join(GATE_ORDER)}")
    status_norm = status.strip().upper()
    if status_norm not in ("PASS", "FAIL"):
        raise ValueError(f"Invalid --status {status!r}; expected PASS or FAIL")

    receipts_dir.mkdir(parents=True, exist_ok=True)
    try:
        os.chmod(receipts_dir, 0o700)
    except OSError:
        pass

    existing = read_receipt(receipts_dir, sha)
    gates: dict[str, Any] = dict(existing["gates"]) if existing else {}
    gates[gate_id] = {
        "status": status_norm,
        "recorded_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "evidence": evidence.strip(),
        "host": (host if host is not None else socket.gethostname()).strip() or "unknown",
    }
    payload: dict[str, Any] = {
        "schema_version": 1,
        "commit_sha": sha,
        "gates": gates,
    }

    target = receipt_path_for_commit(receipts_dir, sha)
    fd, tmp_name = tempfile.mkstemp(prefix=f".{sha}.", suffix=".tmp", dir=str(receipts_dir))
    try:
        os.chmod(tmp_name, 0o600)
        with os.fdopen(fd, "w", encoding="utf-8") as fh:
            fh.write(json.dumps(payload, ensure_ascii=False, indent=2) + "\n")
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
    return target, payload


def verify_receipts(
    receipts_dir: Path,
    full_sha: str,
    required_gates: list[str],
) -> tuple[bool, list[str], list[str], list[str], dict[str, Any] | None]:
    receipt = read_receipt(receipts_dir, full_sha)
    gates_map = receipt.get("gates", {}) if isinstance(receipt, dict) else {}

    passed: list[str] = []
    missing: list[str] = []
    failed: list[str] = []
    for gate in required_gates:
        entry = gates_map.get(gate)
        if not isinstance(entry, dict) or not entry.get("status"):
            missing.append(gate)
        elif str(entry.get("status")).upper() == "PASS":
            passed.append(gate)
        else:
            failed.append(gate)
    return (len(missing) == 0 and len(failed) == 0), passed, missing, failed, receipt


def build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(description="Compute required verification gates and manage commit-bound pass receipts.")
    p.add_argument("--repo", default=".", help="Path to Git repository (default: current directory)")
    p.add_argument(
        "--receipts-dir",
        default="",
        help="Receipt directory override (default: $MA_GATE_RECEIPTS_DIR or ~/.local/share/fake-komga-115/gate-receipts)",
    )
    p.add_argument("--json", action="store_true", help="Emit JSON output")

    # Record mode
    p.add_argument(
        "--record-receipt",
        dest="record_gate",
        default="",
        help=f"Record a gate receipt for one of: {', '.join(GATE_ORDER)}",
    )
    p.add_argument("--commit", default="HEAD", help="Commit SHA or git ref for --record-receipt (default: HEAD)")
    p.add_argument("--status", default="", help="Gate status for --record-receipt: PASS or FAIL")
    p.add_argument("--evidence", default="", help="Evidence summary for --record-receipt")
    p.add_argument("--host", default=None, help="Optional host label override for --record-receipt")

    # Compute / Verify mode
    p.add_argument("--base", default="", help="Base git ref/tag/SHA (empty diffs against empty tree)")
    p.add_argument("--head", default="HEAD", help="Head git ref/tag/SHA (default: HEAD)")
    p.add_argument("--tag", default="", help="Optional target release tag (e.g. v4.6.0 or v4.5.2)")
    p.add_argument(
        "--verify-receipts",
        action="store_true",
        help="Verify that all required gates have PASS receipts for the resolved 40-char <head> SHA",
    )
    return p


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)

    repo = Path(args.repo).expanduser().resolve()
    receipts_dir = (
        Path(os.path.expanduser(args.receipts_dir)).resolve()
        if args.receipts_dir.strip()
        else default_receipts_dir()
    )

    if args.record_gate.strip():
        if not args.status.strip():
            parser.error("--record-receipt requires --status PASS|FAIL")
        try:
            full_sha = resolve_full_commit_sha(repo, args.commit)
            rpath, payload = record_receipt(
                receipts_dir,
                full_sha,
                args.record_gate.strip(),
                args.status,
                args.evidence,
                host=args.host,
            )
        except (ValueError, RuntimeError, OSError) as exc:
            print(f"[GATE-RECEIPT ERROR] {exc}", file=sys.stderr)
            return 2

        if args.json:
            print(json.dumps({"receipt_file": str(rpath), **payload}, ensure_ascii=False, indent=2))
        else:
            print(
                f"[GATE-RECEIPT] Recorded {args.record_gate.strip()}={args.status.strip().upper()} "
                f"for {full_sha} -> {rpath}"
            )
        return 0

    try:
        head_sha = resolve_full_commit_sha(repo, args.head)
        changed_files = get_changed_files(repo, args.base, head_sha)
    except (ValueError, RuntimeError) as exc:
        print(f"[REQUIRED-GATES ERROR] {exc}", file=sys.stderr)
        return 2

    required, reasons = compute_required_gates(changed_files, tag=args.tag)
    receipt_file = receipt_path_for_commit(receipts_dir, head_sha)
    verified: bool | None = None
    passed_gates: list[str] = []
    missing_gates: list[str] = []
    failed_gates: list[str] = []

    if args.verify_receipts:
        verified, passed_gates, missing_gates, failed_gates, _ = verify_receipts(
            receipts_dir, head_sha, required
        )

    commands = {g: GATE_COMMANDS[g] for g in required}
    result: dict[str, Any] = {
        "base": args.base,
        "head": args.head,
        "head_commit_sha": head_sha,
        "tag": args.tag,
        "changed_file_count": len(changed_files),
        "changed_files": changed_files,
        "required_gates": required,
        "gate_reasons": {g: reasons[g][:10] for g in required},
        "gate_commands": commands,
        "receipt_file": str(receipt_file),
    }
    if args.verify_receipts:
        result["verified"] = bool(verified)
        result["passed_gates"] = passed_gates
        result["missing_gates"] = missing_gates
        result["failed_gates"] = failed_gates

    if args.json:
        print(json.dumps(result, ensure_ascii=False, indent=2))
    else:
        print(f"Commit : {head_sha}")
        if args.tag:
            print(f"Tag    : {args.tag}")
        print(f"Diff   : {args.base or '<empty-tree>'}..{args.head} ({len(changed_files)} changed files)")
        print("Required gates:")
        for g in required:
            sample = ", ".join(reasons[g][:3])
            more = f" (+{len(reasons[g]) - 3} more)" if len(reasons[g]) > 3 else ""
            print(f"  - {g:<18} (trigger: {sample}{more})")
            print(f"      cmd: {GATE_COMMANDS[g]}")
        if args.verify_receipts:
            if verified:
                print(f"[GATES PASS] All {len(required)} required gate receipts verified in {receipt_file}")
            else:
                print(
                    f"[GATES FAIL] Missing/unpassed gate receipts for {head_sha} (receipt: {receipt_file}):",
                    file=sys.stderr,
                )
                for g in missing_gates:
                    print(f"  - MISSING {g}: {GATE_COMMANDS[g]}", file=sys.stderr)
                    print(
                        f"      record: python3 scripts/compute-required-gates.py "
                        f"--record-receipt {g} --commit {head_sha} --status PASS --evidence \"<summary>\"",
                        file=sys.stderr,
                    )
                for g in failed_gates:
                    print(f"  - FAILED  {g}: {GATE_COMMANDS[g]}", file=sys.stderr)

    if args.verify_receipts and not verified:
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
