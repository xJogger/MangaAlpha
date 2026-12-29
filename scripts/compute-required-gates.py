#!/usr/bin/env python3
"""Blast-radius required-gate calculator and Schema v2 receipt verifier (WP3).

Computes the exact set of required verification gates from ``git diff
--no-renames -z --name-only <base>..<head>`` and an optional release ``--tag``,
and verifies HMAC-attested Schema v2 JSON receipts stored outside the repo at:
``${MA_GATE_RECEIPTS_DIR:-$HOME/.local/share/fake-komga-115/gate-receipts}/<40-char-sha>.json``.

Manual receipt recording CLI flags have been permanently removed; receipts are
only attested by authoritative runner scripts via ``scripts/lib/gate_attestation.py``.
In particular, ``scripts/verify-fast-ci.sh`` executes
``python3 scripts/privacy-history-scan.py --working-tree`` alongside UI bundle,
JS/Python unit tests, dual-OS ``go vet``, and optional sibling docs drift checks.
"""

from __future__ import annotations

import argparse
import json
import os
from pathlib import Path
import re
import subprocess
import sys
from typing import Any

_LIB_DIR = str(Path(__file__).resolve().parent / "lib")
if _LIB_DIR not in sys.path:
    sys.path.insert(0, _LIB_DIR)

import gate_attestation  # noqa: E402


EMPTY_TREE_OID = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
DEFAULT_RECEIPTS_REL = gate_attestation.DEFAULT_RECEIPTS_REL
SCHEMA_VERSION = gate_attestation.SCHEMA_VERSION
GATE_ORDER: tuple[str, ...] = gate_attestation.GATE_ORDER
GCP_GO_FUZZ_SUBSTAGES: tuple[str, ...] = gate_attestation.GCP_GO_FUZZ_SUBSTAGES
GCP_STAGE_ORDER: tuple[str, ...] = gate_attestation.GCP_STAGE_ORDER

RE_FULL_SHA = gate_attestation.RE_FULL_SHA
RE_RELEASE_ANY_TAG = gate_attestation.RE_RELEASE_ANY_TAG
RE_RELEASE_ANDROID_TAG = gate_attestation.RE_RELEASE_ANDROID_TAG

GATE_PATH_RULES: dict[str, tuple[str, ...]] = gate_attestation.GATE_PATH_RULES
GATE_PATH_EXCLUDE_RULES: dict[str, tuple[str, ...]] = gate_attestation.GATE_PATH_EXCLUDE_RULES
GCP_STAGE_PATH_RULES = gate_attestation.GCP_STAGE_PATH_RULES

GATE_COMMANDS: dict[str, str] = {
    "fast_ci": "bash scripts/verify-fast-ci.sh",
    "go_race": "bash scripts/go-test-race.sh --record-receipt",
    "cpp_fuzz_60s": "bash scripts/heavy-verify/run-all.sh --only-cpp-fuzz --fuzz-seconds 60 --record-receipt",
    "web_e2e_dual": "bash scripts/verify-web-e2e-dual.sh --record-receipt",
    "real_bubble_5a": (
        "bash scripts/verify-real-bubble-suite.sh --browser both --with-android --require-corpus --record-receipt"
    ),
    "android_kvm_smoke": "bash scripts/verify-android-kvm-matrix.sh --slot all --record-receipt",
    "gcp_arm64_heavy": "run-release-heavy-verify.sh --auto",
    "local_real_upgrade_canary": "verify-local-upgrade-canary --with-live-25600",
}

compile_glob = gate_attestation.compile_glob
normalize_repo_path = gate_attestation.normalize_repo_path
compute_required_gcp_stages = gate_attestation.compute_required_gcp_stages
recommended_gcp_skip_flags = gate_attestation.recommended_gcp_skip_flags
resolve_prev_published_release_tag = gate_attestation.resolve_prev_published_release_tag
COMPILED_GATE_RULES: dict[str, tuple[re.Pattern[str], ...]] = gate_attestation.COMPILED_GATE_RULES
matches_gate_watch = gate_attestation.matches_gate_watch


def match_glob(rel_path: str, pattern: str) -> bool:
    norm = normalize_repo_path(rel_path)
    return bool(compile_glob(pattern).match(norm))


def format_gate_command(
    gate_id: str,
    tag: str = "",
    *,
    required_gcp_stages: list[str] | None = None,
    missing_gcp_stages: list[str] | None = None,
) -> str:
    cmd = GATE_COMMANDS[gate_id]
    tag_clean = (tag or "").strip()
    if gate_id == "local_real_upgrade_canary" and tag_clean:
        return f"{cmd} --tag {tag_clean}"
    if gate_id == "gcp_arm64_heavy":
        target_stages = missing_gcp_stages if missing_gcp_stages else required_gcp_stages
        if target_stages:
            skips = recommended_gcp_skip_flags(target_stages)
            if skips:
                return f"run-release-heavy-verify.sh {' '.join(skips)}"
        return "run-release-heavy-verify.sh --auto"
    return cmd


def compute_required_gates(
    changed_files: list[str],
    tag: str = "",
    *,
    include_release_gates: bool = False,
) -> tuple[list[str], dict[str, list[str]]]:
    """Return ordered required gate IDs and the triggering files/reasons for each gate."""
    norm_files = sorted({normalize_repo_path(f) for f in changed_files if f and f.strip()})
    norm_files = [f for f in norm_files if f]
    tag_clean = (tag or "").strip()

    reasons: dict[str, list[str]] = {"fast_ci": ["always required"]}

    for gate in ("go_race", "cpp_fuzz_60s", "web_e2e_dual", "real_bubble_5a", "android_kvm_smoke"):
        hits = [f for f in norm_files if matches_gate_watch(f, gate, include_runners=False)]
        if hits:
            reasons[gate] = hits

    enable_release_gcp = bool(include_release_gates or (tag_clean and RE_RELEASE_ANY_TAG.match(tag_clean)))
    if enable_release_gcp:
        req_gcp_stages, gcp_stage_reasons = compute_required_gcp_stages(norm_files)
        if req_gcp_stages:
            heavy_reasons: list[str] = []
            for stage in req_gcp_stages:
                sample = ", ".join(gcp_stage_reasons[stage][:3])
                more = f" (+{len(gcp_stage_reasons[stage]) - 3} more)" if len(gcp_stage_reasons[stage]) > 3 else ""
                heavy_reasons.append(f"{stage}: {sample}{more}")
            reasons["gcp_arm64_heavy"] = heavy_reasons

    if tag_clean:
        reasons["local_real_upgrade_canary"] = [f"tag:{tag_clean} requires local real upgrade canary"]
    elif include_release_gates:
        reasons["local_real_upgrade_canary"] = ["--include-release-gates requires local real upgrade canary"]

    ordered = [g for g in GATE_ORDER if g in reasons]
    return ordered, reasons


default_receipts_dir = gate_attestation.default_receipts_dir
run_git = gate_attestation.run_git
resolve_full_commit_sha = gate_attestation.resolve_full_commit_sha
resolve_commit_tree_oid = gate_attestation.resolve_commit_tree_oid
receipt_path_for_commit = gate_attestation.receipt_path_for_commit
read_receipt = gate_attestation.read_receipt
verify_receipts = gate_attestation.verify_receipts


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


def build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(
        description="Compute required verification gates and verify Schema v2 HMAC-attested receipts."
    )
    p.add_argument("--repo", default=".", help="Path to Git repository (default: current directory)")
    p.add_argument(
        "--receipts-dir",
        default="",
        help="Receipt directory override (default: $MA_GATE_RECEIPTS_DIR or ~/.local/share/fake-komga-115/gate-receipts)",
    )
    p.add_argument("--json", action="store_true", help="Emit JSON output")
    p.add_argument("--base", default="", help="Base git ref/tag/SHA (empty diffs against empty tree; mutually exclusive with --auto-base)")
    p.add_argument(
        "--auto-base",
        action="store_true",
        help="Automatically resolve previous published (non-draft, non-prerelease) formal GitHub Release tag as base",
    )
    p.add_argument("--head", default="HEAD", help="Head git ref/tag/SHA (default: HEAD)")
    p.add_argument("--tag", default="", help="Optional target release tag (e.g. v4.7.1)")
    p.add_argument(
        "--include-release-gates",
        action="store_true",
        help="Include formal release gates (gcp_arm64_heavy sub-stages & local_real_upgrade_canary) for pre-tag checks",
    )
    p.add_argument(
        "--verify-receipts",
        action="store_true",
        help="Verify that all required gates have valid Schema v2 HMAC PASS receipts for <head>",
    )
    return p


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)

    if args.auto_base and args.base.strip():
        print("[REQUIRED-GATES ERROR] --auto-base and --base are mutually exclusive", file=sys.stderr)
        return 2

    repo = Path(args.repo).expanduser().resolve()
    receipts_dir = (
        Path(os.path.expanduser(args.receipts_dir)).resolve()
        if args.receipts_dir.strip()
        else default_receipts_dir()
    )

    try:
        head_sha = resolve_full_commit_sha(repo, args.head)
        head_tree_oid = resolve_commit_tree_oid(repo, head_sha)
        if args.auto_base:
            resolved_base = resolve_prev_published_release_tag(repo, args.tag, head=head_sha)
        else:
            resolved_base = args.base.strip()
        changed_files = get_changed_files(repo, resolved_base, head_sha)
    except (gate_attestation.AttestationError, ValueError, RuntimeError) as exc:
        print(f"[REQUIRED-GATES ERROR] {exc}", file=sys.stderr)
        return 2

    required, reasons = compute_required_gates(
        changed_files,
        tag=args.tag,
        include_release_gates=args.include_release_gates,
    )
    tag_clean = (args.tag or "").strip()
    enable_release_gcp = bool(args.include_release_gates or (tag_clean and RE_RELEASE_ANY_TAG.match(tag_clean)))
    if enable_release_gcp:
        req_gcp_stages, gcp_stage_reasons = compute_required_gcp_stages(changed_files)
    else:
        req_gcp_stages, gcp_stage_reasons = [], {}
    rec_skip_flags = recommended_gcp_skip_flags(req_gcp_stages)

    receipt_file = receipt_path_for_commit(receipts_dir, head_sha)
    verified: bool | None = None
    passed_gates: list[str] = []
    missing_gates: list[str] = []
    failed_gates: list[str] = []
    invalid_reasons: dict[str, str] = {}
    inherited_gates: dict[str, Any] = {}
    covered_gcp_stages: list[str] = []
    missing_gcp_stages: list[str] = []
    failed_gcp_stages: list[str] = []
    inherited_gcp_stages: dict[str, str] = {}

    if args.verify_receipts:
        vr = verify_receipts(
            receipts_dir,
            head_sha,
            required,
            repo=repo,
            changed_files=changed_files,
            tag=args.tag,
            expected_tree_oid=head_tree_oid,
            base_ref=resolved_base,
        )
        verified, passed_gates, missing_gates, failed_gates, invalid_reasons, _ = vr
        inherited_gates = vr.inherited_gates
        covered_gcp_stages = vr.covered_gcp_stages
        missing_gcp_stages = vr.missing_gcp_stages
        failed_gcp_stages = vr.failed_gcp_stages
        inherited_gcp_stages = vr.inherited_gcp_stages

    commands = {
        g: format_gate_command(
            g,
            tag=args.tag,
            required_gcp_stages=req_gcp_stages if g == "gcp_arm64_heavy" else None,
            missing_gcp_stages=missing_gcp_stages if (g == "gcp_arm64_heavy" and args.verify_receipts) else None,
        )
        for g in required
    }
    result: dict[str, Any] = {
        "schema_version": SCHEMA_VERSION,
        "base": resolved_base,
        "resolved_base": resolved_base,
        "head": args.head,
        "head_commit_sha": head_sha,
        "head_tree_oid": head_tree_oid,
        "tag": args.tag,
        "include_release_gates": bool(args.include_release_gates),
        "changed_file_count": len(changed_files),
        "changed_files": changed_files,
        "required_gates": required,
        "gate_reasons": {g: reasons[g][:10] for g in required},
        "required_gcp_stages": req_gcp_stages,
        "gcp_stage_reasons": {s: gcp_stage_reasons[s][:10] for s in req_gcp_stages},
        "recommended_gcp_skip_flags": rec_skip_flags,
        "gate_commands": commands,
        "receipt_file": str(receipt_file),
    }
    if args.verify_receipts:
        result["verified"] = bool(verified)
        result["passed_gates"] = passed_gates
        result["missing_gates"] = missing_gates
        result["failed_gates"] = failed_gates
        result["invalid_reasons"] = invalid_reasons
        result["covered_gcp_stages"] = covered_gcp_stages
        result["missing_gcp_stages"] = missing_gcp_stages
        result["failed_gcp_stages"] = failed_gcp_stages
        result["inherited_gcp_stages"] = inherited_gcp_stages
        result["inherited_gates"] = inherited_gates

    if args.json:
        print(json.dumps(result, ensure_ascii=False, indent=2))
    else:
        print(f"Commit : {head_sha}")
        print(f"Tree   : {head_tree_oid}")
        if args.tag:
            print(f"Tag    : {args.tag}")
        print(f"Diff   : {resolved_base or '<empty-tree>'}..{args.head} ({len(changed_files)} changed files)")
        if req_gcp_stages:
            print(f"GCP    : stages=[{', '.join(req_gcp_stages)}] skip_flags=[{' '.join(rec_skip_flags)}]")
        print("Required gates:")
        for g in required:
            sample = ", ".join(reasons[g][:3])
            more = f" (+{len(reasons[g]) - 3} more)" if len(reasons[g]) > 3 else ""
            print(f"  - {g:<25} (trigger: {sample}{more})")
            print(f"      cmd: {commands[g]}")
        if args.verify_receipts:
            if inherited_gates:
                print(f"Inherited gates: {json.dumps(inherited_gates, ensure_ascii=False)}")
            if verified:
                print(
                    f"[GATES PASS] All {len(required)} required Schema v{SCHEMA_VERSION} "
                    f"gate receipts verified in {receipt_file}"
                )
            else:
                print(
                    f"[GATES FAIL] Missing/invalid Schema v{SCHEMA_VERSION} gate receipts for "
                    f"{head_sha} (receipt: {receipt_file}):",
                    file=sys.stderr,
                )
                for g in missing_gates:
                    extra = f" (missing stages: {', '.join(missing_gcp_stages)})" if g == "gcp_arm64_heavy" and missing_gcp_stages else ""
                    print(f"  - MISSING {g}{extra}: {commands[g]}", file=sys.stderr)
                for g in failed_gates:
                    reason = invalid_reasons.get(g, "failed validation")
                    print(f"  - FAILED  {g}: {reason}", file=sys.stderr)
                    print(f"      run: {commands[g]}", file=sys.stderr)

    if args.verify_receipts and not verified:
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
