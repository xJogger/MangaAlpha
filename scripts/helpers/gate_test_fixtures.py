"""Shared test fixtures and helpers for privacy scanner, gate attestation, and pre-push tests."""

from __future__ import annotations

import json
import os
from pathlib import Path
import shutil
import subprocess
import sys


REPO_ROOT = Path(__file__).resolve().parents[2]
SCRIPTS_DIR = REPO_ROOT / "scripts"
LIB_DIR = SCRIPTS_DIR / "lib"
if str(LIB_DIR) not in sys.path:
    sys.path.insert(0, str(LIB_DIR))

import gate_attestation  # noqa: E402

PRIVACY_SCANNER = SCRIPTS_DIR / "privacy-history-scan.py"
GATES_TOOL = SCRIPTS_DIR / "compute-required-gates.py"
ATTEST_TOOL = LIB_DIR / "gate_attestation.py"
INHERITANCE_POLICY_TOOL = LIB_DIR / "gate_inheritance_policy.py"
PRE_PUSH_HOOK = SCRIPTS_DIR / "git-hooks" / "pre-push"


def copy_gate_lib_files(repo: Path) -> None:
    """Copy gate_attestation.py and its required sibling gate_inheritance_policy.py into a temp repo."""
    lib_dir = repo / "scripts" / "lib"
    lib_dir.mkdir(parents=True, exist_ok=True)
    shutil.copy2(ATTEST_TOOL, lib_dir / "gate_attestation.py")
    shutil.copy2(INHERITANCE_POLICY_TOOL, lib_dir / "gate_inheritance_policy.py")


def valid_fast_ci_metrics(**overrides: object) -> dict[str, object]:
    m: dict[str, object] = {
        "privacy_rc": 0,
        "privacy_violations": 0,
        "ui_bundle_rc": 0,
        "node_tests_rc": 0,
        "py_tests_rc": 0,
        "go_vet_rc": 0,
        "go_vet_windows_rc": 0,
        "docs_drift_checked": False,
        "docs_drift_rc": 0,
    }
    m.update(overrides)
    return m


def valid_go_race_metrics(packages_passed: int = 1, **overrides: object) -> dict[str, object]:
    m: dict[str, object] = {
        "full_suite": True,
        "packages_passed": packages_passed,
        "packages_failed": 0,
        "perfbench_included": False,
        "duration_seconds": 3,
    }
    m.update(overrides)
    return m


def valid_real_bubble_partial_metrics(
    contact_sheets: list[str] | None = None,
    **overrides: object,
) -> dict[str, object]:
    sheets = (
        list(contact_sheets)
        if contact_sheets is not None
        else [
            "android/android_emu_sheet.png",
            "web-chromium/contact_sheet_part1.png",
            "web-webkit/contact_sheet_part1.png",
        ]
    )
    m: dict[str, object] = {
        "browsers": ["chromium", "webkit"],
        "with_android": True,
        "zero_tolerance_violations": 0,
        "verdict": "VERDICT: PASS",
        "ratchet_active": True,
        "contact_sheets": sheets,
        "contact_sheets_total": len(sheets),
        "visual_audit_signed": False,
        "visual_audit_stage": "awaiting_visual_audit",
    }
    m.update(overrides)
    return m


def valid_real_bubble_pass_metrics(
    contact_sheets: list[str] | None = None,
    **overrides: object,
) -> dict[str, object]:
    m = valid_real_bubble_partial_metrics(contact_sheets=contact_sheets)
    sheets = m["contact_sheets"]
    assert isinstance(sheets, list)
    m.update(
        {
            "visual_audit_signed": True,
            "visual_audit_stage": "signed",
            "visual_audit_sheets_verified": len(sheets),
            "visual_audit_report_sha256": "a" * 64,
            "visual_audit_report_name": "visual-audit.md",
        }
    )
    m.update(overrides)
    return m


def valid_canary_metrics(**overrides: object) -> dict[str, object]:
    m: dict[str, object] = {
        "sandbox_passed": True,
        "live_25600_passed": True,
        "sandbox_health_ms": 240,
        "live_health_ms": 190,
        "sandbox_core_migration_ms": 4200,
        "sandbox_aux_core_migration_ms": 1800,
        "sandbox_full_fts_ms": 111340,
        "sandbox_warm_restart_ms": 210,
        "error_count": 0,
        "sqlite_busy_count": 0,
        "conservation_audit_passed": True,
        "thumbnail_http_probes_passed": True,
        "thumbnail_http_probes_checked": 2,
    }
    m.update(overrides)
    return m


def write_raw_signed_gate(
    repo: Path,
    receipts_dir: Path,
    commit_sha: str,
    gate_id: str,
    status: str,
    metrics: dict[str, object],
    *,
    runner: str = "test-raw-signer",
) -> Path:
    """Write a genuine HMAC-signed Schema v2 gate entry directly (bypassing record-time validation)
    to test verify_receipts defense-in-depth and legacy receipt compatibility.
    """
    sha = commit_sha.strip().lower()
    tree_oid = gate_attestation.resolve_commit_tree_oid(repo, sha)
    key = gate_attestation.ensure_attest_key(receipts_dir)
    existing = gate_attestation.read_receipt(receipts_dir, sha)
    gates: dict[str, object] = {}
    if isinstance(existing, dict) and isinstance(existing.get("gates"), dict):
        gates = dict(existing["gates"])
    sig = gate_attestation.compute_gate_hmac(
        key,
        schema_version=gate_attestation.SCHEMA_VERSION,
        commit_sha=sha,
        tree_oid=tree_oid,
        gate_id=gate_id,
        status=status.upper(),
        metrics=metrics,
    )
    gates[gate_id] = {
        "status": status.upper(),
        "recorded_at": "2026-12-21T00:00:00Z",
        "runner": runner,
        "dirty_worktree": False,
        "evidence": "raw-signed-test",
        "host": "test-host",
        "metrics": metrics,
        "hmac_sha256": sig,
    }
    payload = {
        "schema_version": gate_attestation.SCHEMA_VERSION,
        "commit_sha": sha,
        "tree_oid": tree_oid,
        "gates": gates,
    }
    target = gate_attestation.receipt_path_for_commit(receipts_dir, sha)
    target.parent.mkdir(parents=True, exist_ok=True)
    target.write_text(json.dumps(payload, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    return target


def mock_github_runs_json(commit_sha: str) -> str:
    return json.dumps(
        {
            "total_count": 2,
            "workflow_runs": [
                {
                    "id": 1001,
                    "name": "CI",
                    "path": ".github/workflows/test.yml",
                    "head_branch": "main",
                    "head_sha": commit_sha,
                    "status": "completed",
                    "conclusion": "success",
                    "run_attempt": 1,
                    "event": "push",
                },
                {
                    "id": 1002,
                    "name": "Extended Verification",
                    "path": ".github/workflows/extended-verify.yml",
                    "head_branch": "main",
                    "head_sha": commit_sha,
                    "status": "completed",
                    "conclusion": "success",
                    "run_attempt": 1,
                    "event": "push",
                },
            ],
        }
    )


def git_env(extra: dict[str, str] | None = None) -> dict[str, str]:
    env = {
        "PATH": os.environ.get("PATH", "/usr/bin:/bin"),
        "HOME": os.environ.get("HOME", "/tmp"),
        "GIT_AUTHOR_NAME": "Test Runner",
        "GIT_AUTHOR_EMAIL": "runner@example.test",
        "GIT_COMMITTER_NAME": "Test Runner",
        "GIT_COMMITTER_EMAIL": "runner@example.test",
        "GIT_CONFIG_NOSYSTEM": "1",
        "PYTHONDONTWRITEBYTECODE": "1",
    }
    if extra:
        env.update(extra)
    return env


def run_cmd(
    cmd: list[str],
    *,
    cwd: Path,
    env: dict[str, str] | None = None,
    check: bool = True,
) -> subprocess.CompletedProcess[str]:
    proc = subprocess.run(
        cmd,
        cwd=str(cwd),
        env=env if env is not None else git_env(),
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
    )
    if check and proc.returncode != 0:
        raise AssertionError(
            f"Command {cmd!r} failed (rc={proc.returncode})\nSTDOUT:\n{proc.stdout}\nSTDERR:\n{proc.stderr}"
        )
    return proc


def init_temp_repo(root: Path) -> Path:
    repo = root / "work"
    repo.mkdir(parents=True, exist_ok=True)
    run_cmd(["git", "init", "-q", "-b", "main"], cwd=repo)
    (repo / "README.md").write_text("# Synthetic Test Repo\n", encoding="utf-8")
    run_cmd(["git", "add", "README.md"], cwd=repo)
    run_cmd(["git", "commit", "-q", "-m", "chore: init"], cwd=repo)
    return repo


def run_gates_cli(
    repo: Path,
    receipts_dir: Path,
    extra_args: list[str],
    *,
    check: bool = False,
    env_extra: dict[str, str] | None = None,
) -> subprocess.CompletedProcess[str]:
    return run_cmd(
        [
            sys.executable,
            str(GATES_TOOL),
            "--repo",
            str(repo),
            "--receipts-dir",
            str(receipts_dir),
            *extra_args,
        ],
        cwd=repo,
        env=git_env(env_extra),
        check=check,
    )


def setup_pre_push_clone_with_hook(root: Path) -> tuple[Path, Path, Path, Path]:
    bare = root / "remote.git"
    run_cmd(["git", "init", "-q", "--bare", str(bare)], cwd=root)

    clone = root / "clone"
    run_cmd(["git", "clone", "-q", str(bare), str(clone)], cwd=root)
    run_cmd(["git", "checkout", "-q", "-b", "main"], cwd=clone)

    # Copy the real scripts into the temporary repo so pre-push resolves them cleanly via REPO_ROOT.
    (clone / "scripts" / "git-hooks").mkdir(parents=True)
    shutil.copy2(PRIVACY_SCANNER, clone / "scripts" / "privacy-history-scan.py")
    shutil.copy2(GATES_TOOL, clone / "scripts" / "compute-required-gates.py")
    copy_gate_lib_files(clone)
    shutil.copy2(PRE_PUSH_HOOK, clone / "scripts" / "git-hooks" / "pre-push")
    os.chmod(clone / "scripts" / "git-hooks" / "pre-push", 0o755)
    run_cmd(["git", "config", "core.hooksPath", "scripts/git-hooks"], cwd=clone)

    (clone / "README.md").write_text("# Demo Repo\n", encoding="utf-8")
    run_cmd(["git", "add", "."], cwd=clone)
    run_cmd(["git", "commit", "-q", "-m", "chore: bootstrap repo with guards"], cwd=clone)
    run_cmd(["git", "tag", "v9.9.8"], cwd=clone)

    receipts = root / "receipts"
    denylist = root / "empty-denylist.txt"
    denylist.write_text("# test empty denylist\n", encoding="utf-8")

    init_sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=clone).stdout.strip()
    env = git_env({
        "MA_GATE_RECEIPTS_DIR": str(receipts),
        "MA_PRIVACY_DENYLIST_FILE": str(denylist),
    })
    tag_env = dict(env, MA_PREPUSH_GITHUB_RUNS_JSON=mock_github_runs_json(init_sha))

    # Attest required Schema v2 receipts (fast_ci + local_real_upgrade_canary) for baseline tag v9.9.8
    gate_attestation.record_attested_receipt(
        clone, "fast_ci", "PASS", valid_fast_ci_metrics(), commit=init_sha, runner="scripts/verify-fast-ci.sh", evidence="bootstrap", receipts_dir=receipts
    )
    gate_attestation.record_attested_receipt(
        clone, "local_real_upgrade_canary", "PASS", valid_canary_metrics(), commit=init_sha, runner="verify-local-upgrade-canary", evidence="bootstrap", receipts_dir=receipts
    )
    # Push main FIRST, then push tag v9.9.8 separately (compatible with pre-push Layer 2)
    run_cmd(["git", "push", "-q", "-u", "origin", "main"], cwd=clone, env=env)
    run_cmd(["git", "push", "-q", "origin", "v9.9.8"], cwd=clone, env=tag_env)
    return bare, clone, receipts, denylist
