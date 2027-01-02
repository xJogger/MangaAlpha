"""Real-Git E2E tests for scripts/git-hooks/pre-push Layer 2 four non-waivable pre-locks."""

from __future__ import annotations

import json
import os
from pathlib import Path
import shutil
import stat
import subprocess
import sys
import tempfile
import unittest


REPO_ROOT = Path(__file__).resolve().parents[1]
SCRIPTS_DIR = REPO_ROOT / "scripts"
LIB_DIR = SCRIPTS_DIR / "lib"
if str(LIB_DIR) not in sys.path:
    sys.path.insert(0, str(LIB_DIR))

import gate_attestation  # noqa: E402

PRIVACY_SCANNER = SCRIPTS_DIR / "privacy-history-scan.py"
GATES_TOOL = SCRIPTS_DIR / "compute-required-gates.py"
GATE_ATTESTATION_LIB = LIB_DIR / "gate_attestation.py"
GATE_POLICY_LIB = LIB_DIR / "gate_inheritance_policy.py"
PRE_PUSH_HOOK = SCRIPTS_DIR / "git-hooks" / "pre-push"


def _git_env(extra: dict[str, str] | None = None) -> dict[str, str]:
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


def _run(
    cmd: list[str],
    *,
    cwd: Path,
    env: dict[str, str] | None = None,
    check: bool = True,
) -> subprocess.CompletedProcess[str]:
    proc = subprocess.run(
        cmd,
        cwd=str(cwd),
        env=env if env is not None else _git_env(),
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
    )
    if check and proc.returncode != 0:
        raise AssertionError(
            f"Command {cmd!r} failed (rc={proc.returncode})\nSTDOUT:\n{proc.stdout}\nSTDERR:\n{proc.stderr}"
        )
    return proc


def _passing_runs_payload(
    sha: str,
    *,
    ci_overrides: dict[str, object] | None = None,
    ext_overrides: dict[str, object] | None = None,
    extra_runs: list[dict[str, object]] | None = None,
) -> dict[str, object]:
    ci_run: dict[str, object] = {
        "id": 1001,
        "name": "CI",
        "path": ".github/workflows/test.yml",
        "head_branch": "main",
        "head_sha": sha,
        "event": "push",
        "status": "completed",
        "conclusion": "success",
        "run_attempt": 1,
    }
    ext_run: dict[str, object] = {
        "id": 1002,
        "name": "Extended Verification",
        "path": ".github/workflows/extended-verify.yml",
        "head_branch": "main",
        "head_sha": sha,
        "event": "push",
        "status": "completed",
        "conclusion": "success",
        "run_attempt": 1,
    }
    if ci_overrides:
        ci_run.update(ci_overrides)
    if ext_overrides:
        ext_run.update(ext_overrides)
    runs = [ci_run, ext_run]
    if extra_runs:
        runs.extend(extra_runs)
    return {"total_count": len(runs), "workflow_runs": runs}


def _write_drift_stub(path: Path, exit_code: int, record_file: Path | None = None) -> Path:
    rec_snippet = ""
    if record_file is not None:
        rec_snippet = (
            f"Path({str(record_file)!r}).write_text(json.dumps(sys.argv[1:]), encoding='utf-8')\n"
        )
    path.write_text(
        "#!/usr/bin/env python3\n"
        "import json\n"
        "from pathlib import Path\n"
        "import sys\n"
        f"{rec_snippet}"
        f"if {exit_code} != 0:\n"
        "    print('simulated docs config drift detected', file=sys.stderr)\n"
        f"sys.exit({exit_code})\n",
        encoding="utf-8",
    )
    os.chmod(path, 0o755)
    return path


def _with_waiver(env: dict[str, str]) -> dict[str, str]:
    out = dict(env)
    out["MA_GATE_WAIVER_APPROVED_BY_USER"] = "1"
    out["MA_GATE_WAIVER_REASON"] = "Emergency release explicitly approved by maintainer"
    return out


class PrePushLayer2HardLocksTests(unittest.TestCase):
    def _setup_repo(self, root: Path) -> tuple[Path, Path, Path, dict[str, str]]:
        bare = root / "remote.git"
        _run(["git", "init", "-q", "--bare", str(bare)], cwd=root)

        clone = root / "clone"
        _run(["git", "clone", "-q", str(bare), str(clone)], cwd=root)
        _run(["git", "checkout", "-q", "-b", "main"], cwd=clone)

        (clone / "scripts" / "git-hooks").mkdir(parents=True)
        (clone / "scripts" / "lib").mkdir(parents=True)
        shutil.copy2(PRIVACY_SCANNER, clone / "scripts" / "privacy-history-scan.py")
        shutil.copy2(GATES_TOOL, clone / "scripts" / "compute-required-gates.py")
        shutil.copy2(GATE_ATTESTATION_LIB, clone / "scripts" / "lib" / "gate_attestation.py")
        shutil.copy2(GATE_POLICY_LIB, clone / "scripts" / "lib" / "gate_inheritance_policy.py")
        shutil.copy2(PRE_PUSH_HOOK, clone / "scripts" / "git-hooks" / "pre-push")
        os.chmod(clone / "scripts" / "git-hooks" / "pre-push", 0o755)
        _run(["git", "config", "core.hooksPath", "scripts/git-hooks"], cwd=clone)

        (clone / "README.md").write_text("# Synthetic Test Repo\n", encoding="utf-8")
        _run(["git", "add", "."], cwd=clone)
        _run(["git", "commit", "-q", "-m", "chore: bootstrap"], cwd=clone)

        receipts = root / "receipts"
        denylist = root / "empty-denylist.txt"
        denylist.write_text("# empty test denylist\n", encoding="utf-8")
        absent_drift = root / "no-check-drift.py"

        base_env = _git_env({
            "MA_GATE_RECEIPTS_DIR": str(receipts),
            "MA_PRIVACY_DENYLIST_FILE": str(denylist),
            "MA_PREPUSH_DOCS_DRIFT_SCRIPT": str(absent_drift),
        })
        # Push main alone first (must succeed without triggering Layer 2 tag locks).
        _run(["git", "push", "-q", "-u", "origin", "main"], cwd=clone, env=base_env)
        return bare, clone, receipts, base_env

    def test_lock_2_1_blocks_mixed_branch_and_vtag_push_non_waivable(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-prepush-lock21-") as td:
            root = Path(td)
            bare, clone, receipts, base_env = self._setup_repo(root)

            (clone / "docs.md").write_text("release prep\n", encoding="utf-8")
            _run(["git", "add", "docs.md"], cwd=clone)
            _run(["git", "commit", "-q", "-m", "docs: prep v4.5.9"], cwd=clone)
            head_sha = _run(["git", "rev-parse", "HEAD"], cwd=clone).stdout.strip()
            _run(["git", "tag", "v4.5.9"], cwd=clone)

            drift_ok = _write_drift_stub(root / "drift_ok.py", 0)
            env = _with_waiver(
                dict(
                    base_env,
                    MA_PREPUSH_DOCS_DRIFT_SCRIPT=str(drift_ok),
                    MA_PREPUSH_GITHUB_RUNS_JSON=json.dumps(_passing_runs_payload(head_sha)),
                )
            )

            # 1. Mixed main + v4.5.9 push MUST be blocked by Lock 2.1 even with waiver.
            res = _run(["git", "push", "origin", "main", "v4.5.9"], cwd=clone, env=env, check=False)
            self.assertNotEqual(res.returncode, 0, "Lock 2.1 must block mixed main + v* tag push")
            self.assertIn("LOCK 2.1", res.stderr)
            self.assertFalse((receipts / "waiver-audit.jsonl").exists())
            remote_tags = _run(["git", "tag", "-l"], cwd=bare).stdout.splitlines()
            self.assertNotIn("v4.5.9", remote_tags)

            # 2. Mixed non-main feature branch + v4.5.9 push MUST also be blocked by Lock 2.1.
            _run(["git", "branch", "feat/side"], cwd=clone)
            res_feat = _run(["git", "push", "origin", "feat/side", "v4.5.9"], cwd=clone, env=env, check=False)
            self.assertNotEqual(res_feat.returncode, 0, "Lock 2.1 must block mixed feature branch + v* tag push")
            self.assertIn("LOCK 2.1", res_feat.stderr)
            self.assertFalse((receipts / "waiver-audit.jsonl").exists())

            # 3. Pushing main alone succeeds cleanly.
            ok_main = _run(["git", "push", "origin", "main"], cwd=clone, env=base_env, check=False)
            self.assertEqual(ok_main.returncode, 0, ok_main.stderr)

    def test_lock_2_2_blocks_tag_not_matching_remote_main_head_non_waivable(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-prepush-lock22-") as td:
            root = Path(td)
            _, clone, receipts, base_env = self._setup_repo(root)

            first_sha = _run(["git", "rev-parse", "HEAD"], cwd=clone).stdout.strip()
            (clone / "README.md").write_text("# v2\n", encoding="utf-8")
            _run(["git", "add", "README.md"], cwd=clone)
            _run(["git", "commit", "-q", "-m", "docs: advance main"], cwd=clone)
            _run(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)

            # Case A: tag on older commit (HEAD~1) behind origin/main -> blocked by Lock 2.2
            _run(["git", "tag", "v4.5.9", first_sha], cwd=clone)
            env_a = _with_waiver(
                dict(base_env, MA_PREPUSH_GITHUB_RUNS_JSON=json.dumps(_passing_runs_payload(first_sha)))
            )
            res_a = _run(["git", "push", "origin", "v4.5.9"], cwd=clone, env=env_a, check=False)
            self.assertNotEqual(res_a.returncode, 0, "Lock 2.2 must block tag behind origin/main")
            self.assertIn("LOCK 2.2", res_a.stderr)
            self.assertFalse((receipts / "waiver-audit.jsonl").exists())

            # Case B: annotated tag on a feature branch not equal to origin/main -> blocked by Lock 2.2
            _run(["git", "checkout", "-q", "-b", "feat/off-main"], cwd=clone)
            (clone / "branch.txt").write_text("off-main\n", encoding="utf-8")
            _run(["git", "add", "branch.txt"], cwd=clone)
            _run(["git", "commit", "-q", "-m", "feat: off-main commit"], cwd=clone)
            feat_sha = _run(["git", "rev-parse", "HEAD"], cwd=clone).stdout.strip()
            _run(["git", "tag", "-a", "v4.5.10", "-m", "annotated off-main tag"], cwd=clone)
            env_b = _with_waiver(
                dict(base_env, MA_PREPUSH_GITHUB_RUNS_JSON=json.dumps(_passing_runs_payload(feat_sha)))
            )
            res_b = _run(["git", "push", "origin", "v4.5.10"], cwd=clone, env=env_b, check=False)
            self.assertNotEqual(res_b.returncode, 0, "Lock 2.2 must block annotated tag on non-main branch")
            self.assertIn("LOCK 2.2", res_b.stderr)
            self.assertFalse((receipts / "waiver-audit.jsonl").exists())

            # Case C: local unpushed commit on main (ahead of origin/main) -> blocked by Lock 2.2
            _run(["git", "checkout", "-q", "main"], cwd=clone)
            (clone / "ahead.txt").write_text("unpushed\n", encoding="utf-8")
            _run(["git", "add", "ahead.txt"], cwd=clone)
            _run(["git", "commit", "-q", "-m", "chore: unpushed main commit"], cwd=clone)
            ahead_sha = _run(["git", "rev-parse", "HEAD"], cwd=clone).stdout.strip()
            _run(["git", "tag", "v4.5.11"], cwd=clone)
            env_c = _with_waiver(
                dict(base_env, MA_PREPUSH_GITHUB_RUNS_JSON=json.dumps(_passing_runs_payload(ahead_sha)))
            )
            res_c = _run(["git", "push", "origin", "v4.5.11"], cwd=clone, env=env_c, check=False)
            self.assertNotEqual(res_c.returncode, 0, "Lock 2.2 must block tag ahead of origin/main")
            self.assertIn("LOCK 2.2", res_c.stderr)
            self.assertFalse((receipts / "waiver-audit.jsonl").exists())

    def test_lock_2_3_blocks_docs_drift_failure_non_waivable(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-prepush-lock23-") as td:
            root = Path(td)
            _, clone, receipts, base_env = self._setup_repo(root)
            head_sha = _run(["git", "rev-parse", "HEAD"], cwd=clone).stdout.strip()
            _run(["git", "tag", "v4.5.9"], cwd=clone)

            args_record = root / "drift_args.json"
            drift_fail = _write_drift_stub(root / "check_drift.py", 1, record_file=args_record)
            env = _with_waiver(
                dict(
                    base_env,
                    MA_PREPUSH_DOCS_DRIFT_SCRIPT=str(drift_fail),
                    MA_PREPUSH_GITHUB_RUNS_JSON=json.dumps(_passing_runs_payload(head_sha)),
                )
            )

            res = _run(["git", "push", "origin", "v4.5.9"], cwd=clone, env=env, check=False)
            self.assertNotEqual(res.returncode, 0, "Lock 2.3 must block when check_drift.py returns non-zero")
            self.assertIn("LOCK 2.3", res.stderr)
            self.assertIn("simulated docs config drift detected", res.stderr)
            self.assertFalse((receipts / "waiver-audit.jsonl").exists())
            recorded_args = json.loads(args_record.read_text(encoding="utf-8"))
            self.assertEqual(recorded_args, ["--source-repo", str(clone.resolve())])

    def test_lock_2_4_blocks_unclean_cloud_workflows_non_waivable(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-prepush-lock24-") as td:
            root = Path(td)
            _, clone, receipts, base_env = self._setup_repo(root)
            head_sha = _run(["git", "rev-parse", "HEAD"], cwd=clone).stdout.strip()
            other_sha = ("0" if head_sha[0] != "0" else "1") + head_sha[1:]
            _run(["git", "tag", "v4.5.9"], cwd=clone)

            cases: list[tuple[str, dict[str, object]]] = [
                (
                    "ci_in_progress",
                    _passing_runs_payload(head_sha, ci_overrides={"status": "in_progress", "conclusion": None}),
                ),
                (
                    "extended_verification_failed",
                    _passing_runs_payload(head_sha, ext_overrides={"conclusion": "failure"}),
                ),
                (
                    "ci_attempt_2",
                    _passing_runs_payload(head_sha, ci_overrides={"run_attempt": 2}),
                ),
                (
                    "extended_verification_attempt_2",
                    _passing_runs_payload(head_sha, ext_overrides={"run_attempt": 2}),
                ),
                (
                    "missing_extended_verification",
                    {"total_count": 1, "workflow_runs": [_passing_runs_payload(head_sha)["workflow_runs"][0]]},
                ),
                (
                    "missing_ci",
                    {"total_count": 1, "workflow_runs": [_passing_runs_payload(head_sha)["workflow_runs"][1]]},
                ),
                (
                    "wrong_head_sha",
                    _passing_runs_payload(other_sha),
                ),
                (
                    "failed_main_run_with_later_dispatch_pass",
                    _passing_runs_payload(
                        head_sha,
                        extra_runs=[
                            {
                                "id": 1003,
                                "name": "CI",
                                "path": ".github/workflows/test.yml",
                                "head_branch": "main",
                                "head_sha": head_sha,
                                "event": "push",
                                "status": "completed",
                                "conclusion": "failure",
                                "run_attempt": 1,
                            }
                        ],
                    ),
                ),
                (
                    "feature_branch_only_pass_rejected",
                    _passing_runs_payload(
                        head_sha,
                        ci_overrides={"head_branch": "feat/x"},
                        ext_overrides={"head_branch": "feat/x"},
                    ),
                ),
                (
                    "ci_feature_branch_only_rejected",
                    _passing_runs_payload(
                        head_sha,
                        ci_overrides={"head_branch": "feat/x"},
                    ),
                ),
                (
                    "main_success_plus_in_progress",
                    _passing_runs_payload(
                        head_sha,
                        extra_runs=[
                            {
                                "id": 1004,
                                "name": "CI",
                                "path": ".github/workflows/test.yml",
                                "head_branch": "main",
                                "head_sha": head_sha,
                                "event": "push",
                                "status": "in_progress",
                                "conclusion": None,
                                "run_attempt": 1,
                            }
                        ],
                    ),
                ),
                (
                    "main_success_plus_queued",
                    _passing_runs_payload(
                        head_sha,
                        extra_runs=[
                            {
                                "id": 1005,
                                "name": "Extended Verification",
                                "path": ".github/workflows/extended-verify.yml",
                                "head_branch": "main",
                                "head_sha": head_sha,
                                "event": "push",
                                "status": "queued",
                                "conclusion": None,
                                "run_attempt": 1,
                            }
                        ],
                    ),
                ),
                (
                    "main_success_plus_cancelled",
                    _passing_runs_payload(
                        head_sha,
                        extra_runs=[
                            {
                                "id": 1006,
                                "name": "Extended Verification",
                                "path": ".github/workflows/extended-verify.yml",
                                "head_branch": "main",
                                "head_sha": head_sha,
                                "event": "push",
                                "status": "completed",
                                "conclusion": "cancelled",
                                "run_attempt": 1,
                            }
                        ],
                    ),
                ),
                (
                    "main_success_plus_skipped",
                    _passing_runs_payload(
                        head_sha,
                        extra_runs=[
                            {
                                "id": 1007,
                                "name": "CI",
                                "path": ".github/workflows/test.yml",
                                "head_branch": "main",
                                "head_sha": head_sha,
                                "event": "push",
                                "status": "completed",
                                "conclusion": "skipped",
                                "run_attempt": 1,
                            }
                        ],
                    ),
                ),
            ]

            for label, payload in cases:
                with self.subTest(case=label):
                    env = _with_waiver(
                        dict(base_env, MA_PREPUSH_GITHUB_RUNS_JSON=json.dumps(payload))
                    )
                    res = _run(["git", "push", "origin", "v4.5.9"], cwd=clone, env=env, check=False)
                    self.assertNotEqual(res.returncode, 0, f"Lock 2.4 must block case={label}")
                    self.assertIn("LOCK 2.4", res.stderr, f"expected LOCK 2.4 in stderr for {label}: {res.stderr}")
                    self.assertFalse((receipts / "waiver-audit.jsonl").exists())

            # Missing mock file -> blocked by Lock 2.4
            with self.subTest(case="missing_runs_file"):
                env = _with_waiver(
                    dict(base_env, MA_PREPUSH_GITHUB_RUNS_FILE=str(root / "does-not-exist.json"))
                )
                res = _run(["git", "push", "origin", "v4.5.9"], cwd=clone, env=env, check=False)
                self.assertNotEqual(res.returncode, 0)
                self.assertIn("LOCK 2.4", res.stderr)

            # Invalid JSON file -> blocked by Lock 2.4
            with self.subTest(case="invalid_json_file"):
                bad_file = root / "bad.json"
                bad_file.write_text("{not-valid-json", encoding="utf-8")
                env = _with_waiver(dict(base_env, MA_PREPUSH_GITHUB_RUNS_FILE=str(bad_file)))
                res = _run(["git", "push", "origin", "v4.5.9"], cwd=clone, env=env, check=False)
                self.assertNotEqual(res.returncode, 0)
                self.assertIn("LOCK 2.4", res.stderr)

            # No mock stubs and no gh binary on PATH -> blocked by Lock 2.4
            with self.subTest(case="missing_gh_cli"):
                no_gh_bin = root / "no-gh-bin"
                no_gh_bin.mkdir()
                for tool in ("bash", "sh", "git", "python3", "mktemp", "rm", "tr", "awk", "cp", "head", "cat", "dirname"):
                    found = shutil.which(tool)
                    if found:
                        os.symlink(found, no_gh_bin / tool)
                env = _with_waiver(dict(base_env, PATH=str(no_gh_bin)))
                res = _run(["git", "push", "origin", "v4.5.9"], cwd=clone, env=env, check=False)
                self.assertNotEqual(res.returncode, 0)
                self.assertIn("LOCK 2.4", res.stderr)
                self.assertIn("gh", res.stderr.lower())
                self.assertFalse((receipts / "waiver-audit.jsonl").exists())

    def test_all_four_prelocks_pass_and_enter_layer2_receipts_without_record_receipt_cli(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-prepush-pass-") as td:
            root = Path(td)
            bare, clone, receipts, base_env = self._setup_repo(root)
            head_sha = _run(["git", "rev-parse", "HEAD"], cwd=clone).stdout.strip()

            # Use an annotated tag to verify ^{commit} dereferencing works across Locks 2.2, 2.4 & Layer 2.
            _run(["git", "tag", "-a", "v4.5.9", "-m", "Release v4.5.9"], cwd=clone)

            args_record = root / "drift_pass_args.json"
            drift_ok = _write_drift_stub(root / "check_drift_ok.py", 0, record_file=args_record)
            runs_file = root / "gh_runs_pass.json"
            runs_file.write_text(json.dumps(_passing_runs_payload(head_sha)), encoding="utf-8")

            env_pass_prelocks = dict(
                base_env,
                MA_PREPUSH_DOCS_DRIFT_SCRIPT=str(drift_ok),
                MA_PREPUSH_GITHUB_RUNS_FILE=str(runs_file),
            )

            # 1. Without receipts or waiver: passes all 4 pre-locks and enters Layer 2 receipt gate.
            res_missing = _run(["git", "push", "origin", "v4.5.9"], cwd=clone, env=env_pass_prelocks, check=False)
            self.assertNotEqual(res_missing.returncode, 0, "Missing receipts must still block in Layer 2")
            self.assertNotIn("LOCK 2.", res_missing.stderr)
            self.assertIn("[LAYER 2]", res_missing.stderr)
            self.assertIn("missing required gate receipts", res_missing.stderr)
            self.assertIn("fast_ci", res_missing.stderr)
            self.assertIn("run :", res_missing.stderr)
            self.assertNotIn("--record-receipt", res_missing.stderr)
            self.assertEqual(
                json.loads(args_record.read_text(encoding="utf-8")),
                ["--source-repo", str(clone.resolve())],
            )

            # 2. With all 4 pre-locks green + valid 2A waiver: Layer 2 receipt stage honors waiver and pushes tag.
            res_waived = _run(
                ["git", "push", "origin", "v4.5.9"],
                cwd=clone,
                env=_with_waiver(env_pass_prelocks),
                check=False,
            )
            self.assertEqual(res_waived.returncode, 0, res_waived.stderr)
            self.assertIn("2A HUMAN-APPROVED GATE WAIVER ACTIVE", res_waived.stderr)

            audit_path = receipts / "waiver-audit.jsonl"
            self.assertTrue(audit_path.is_file())
            self.assertEqual(stat.S_IMODE(audit_path.stat().st_mode), 0o600)
            entry = json.loads(audit_path.read_text(encoding="utf-8").splitlines()[0])
            self.assertEqual(entry["tag"], "v4.5.9")
            self.assertEqual(entry["commit_sha"], head_sha)

            remote_tags = _run(["git", "tag", "-l"], cwd=bare).stdout.splitlines()
            self.assertIn("v4.5.9", remote_tags)

            # 3. Deleting a v* tag is blocked by Lock 0 by default, and with Lock 0 break-glass
            #    succeeds cleanly without triggering Locks 2.1-2.4.
            res_delete_blocked = _run(["git", "push", "origin", ":refs/tags/v4.5.9"], cwd=clone, env=base_env, check=False)
            self.assertNotEqual(res_delete_blocked.returncode, 0, "Lock 0 must block remote v* tag deletion by default")
            self.assertIn("[LOCK 0]", res_delete_blocked.stderr)

            lock0_env = dict(
                base_env,
                MA_ALLOW_TAG_REWRITE_APPROVED_BY_USER="1",
                MA_ALLOW_TAG_REWRITE_REASON="test cleanup approved",
            )
            res_delete = _run(["git", "push", "origin", ":refs/tags/v4.5.9"], cwd=clone, env=lock0_env, check=False)
            self.assertEqual(res_delete.returncode, 0, res_delete.stderr)

    def test_lock_2_3_blocks_invalid_android_versioncode_tags_non_waivable(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-prepush-vercode-") as td:
            root = Path(td)
            _, clone, receipts, base_env = self._setup_repo(root)
            head_sha = _run(["git", "rev-parse", "HEAD"], cwd=clone).stdout.strip()
            env = _with_waiver(
                dict(base_env, MA_PREPUSH_GITHUB_RUNS_JSON=json.dumps(_passing_runs_payload(head_sha)))
            )

            # Non-prerelease tags overflowing Android versionCode or with leading zeros MUST be blocked by Lock 2.3!
            for bad_tag in ("v4.7.100", "v4.100.0", "v1000.0.0", "v04.7.1", "v4.07.1", "v4.7", "v4.7.1.2"):
                with self.subTest(bad_tag=bad_tag):
                    _run(["git", "tag", bad_tag], cwd=clone)
                    res = _run(["git", "push", "origin", bad_tag], cwd=clone, env=env, check=False)
                    self.assertNotEqual(res.returncode, 0, f"Lock 2.3 must block invalid tag {bad_tag}")
                    self.assertIn("LOCK 2.3", res.stderr)
                    self.assertFalse((receipts / "waiver-audit.jsonl").exists())

            # Prerelease tag containing '-' is NOT blocked by formal Android versionCode check.
            _run(["git", "tag", "v4.7.100-rc.1"], cwd=clone)
            res_rc = _run(["git", "push", "origin", "v4.7.100-rc.1"], cwd=clone, env=env, check=False)
            self.assertEqual(res_rc.returncode, 0, res_rc.stderr)

            # Valid max boundary tag v999.99.99 passes Lock 2.3 (reaches Layer 2 receipt gate / waiver).
            _run(["git", "tag", "v999.99.99"], cwd=clone)
            res_max = _run(
                ["git", "push", "origin", "v999.99.99"],
                cwd=clone,
                env=dict(base_env, MA_PREPUSH_GITHUB_RUNS_JSON=json.dumps(_passing_runs_payload(head_sha))),
                check=False,
            )
            self.assertNotEqual(res_max.returncode, 0)
            self.assertNotIn("LOCK 2.3", res_max.stderr)
            self.assertIn("[LAYER 2]", res_max.stderr)

    def test_lock_2_3_blocks_buildinfo_version_mismatch_non_waivable(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-prepush-buildinfo-") as td:
            root = Path(td)
            _, clone, receipts, base_env = self._setup_repo(root)

            bi_path = clone / "internal" / "buildinfo" / "buildinfo.go"
            bi_path.parent.mkdir(parents=True, exist_ok=True)
            bi_path.write_text('package buildinfo\n\nvar Version = "v4.7.0"\n', encoding="utf-8")
            _run(["git", "add", "internal/buildinfo/buildinfo.go"], cwd=clone)
            _run(["git", "commit", "-q", "-m", "chore: set buildinfo v4.7.0"], cwd=clone)
            _run(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)
            sha1 = _run(["git", "rev-parse", "HEAD"], cwd=clone).stdout.strip()

            env1 = _with_waiver(
                dict(base_env, MA_PREPUSH_GITHUB_RUNS_JSON=json.dumps(_passing_runs_payload(sha1)))
            )

            # 1. Formal tag v4.7.1 with buildinfo.Version == "v4.7.0" -> NON-WAIVABLE Lock 2.3 block!
            _run(["git", "tag", "v4.7.1"], cwd=clone)
            r_mismatch = _run(["git", "push", "origin", "v4.7.1"], cwd=clone, env=env1, check=False)
            self.assertNotEqual(r_mismatch.returncode, 0, "Lock 2.3 must block buildinfo.Version mismatch")
            self.assertIn("LOCK 2.3", r_mismatch.stderr)
            self.assertIn("buildinfo.go", r_mismatch.stderr)
            self.assertIn("v4.7.0", r_mismatch.stderr)
            self.assertFalse((receipts / "waiver-audit.jsonl").exists())

            # 2. Prerelease tag v4.7.1-rc.1 is NOT blocked by formal buildinfo.Version check.
            _run(["git", "tag", "v4.7.1-rc.1"], cwd=clone)
            r_rc = _run(["git", "push", "origin", "v4.7.1-rc.1"], cwd=clone, env=env1, check=False)
            self.assertEqual(r_rc.returncode, 0, r_rc.stderr)

            # 3. Missing / commented-out var Version -> NON-WAIVABLE Lock 2.3 block!
            bi_path.write_text('package buildinfo\n\n// var Version = "v4.7.1"\n', encoding="utf-8")
            _run(["git", "add", "internal/buildinfo/buildinfo.go"], cwd=clone)
            _run(["git", "commit", "-q", "-m", "chore: comment out Version"], cwd=clone)
            _run(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)
            sha2 = _run(["git", "rev-parse", "HEAD"], cwd=clone).stdout.strip()
            _run(["git", "tag", "-f", "v4.7.1"], cwd=clone)
            env2 = _with_waiver(
                dict(base_env, MA_PREPUSH_GITHUB_RUNS_JSON=json.dumps(_passing_runs_payload(sha2)))
            )
            r_missing_var = _run(["git", "push", "origin", "v4.7.1"], cwd=clone, env=env2, check=False)
            self.assertNotEqual(r_missing_var.returncode, 0, "Lock 2.3 must block missing var Version")
            self.assertIn("LOCK 2.3", r_missing_var.stderr)
            self.assertFalse((receipts / "waiver-audit.jsonl").exists())

            # 4. Block comment spoof /* var Version = "v4.7.1" */ above real v4.7.0 -> STILL BLOCKED by Lock 2.3!
            bi_path.write_text(
                'package buildinfo\n\n/* var Version = "v4.7.1" */\nvar Version = "v4.7.0"\n',
                encoding="utf-8",
            )
            _run(["git", "add", "internal/buildinfo/buildinfo.go"], cwd=clone)
            _run(["git", "commit", "-q", "-m", "chore: spoofed block comment Version"], cwd=clone)
            _run(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)
            sha_spoof = _run(["git", "rev-parse", "HEAD"], cwd=clone).stdout.strip()
            _run(["git", "tag", "-f", "v4.7.1"], cwd=clone)
            r_spoof = _run(
                ["git", "push", "origin", "v4.7.1"],
                cwd=clone,
                env=_with_waiver(dict(base_env, MA_PREPUSH_GITHUB_RUNS_JSON=json.dumps(_passing_runs_payload(sha_spoof)))),
                check=False,
            )
            self.assertNotEqual(r_spoof.returncode, 0, "Lock 2.3 must ignore /* var Version = ... */ block comments")
            self.assertIn("LOCK 2.3", r_spoof.stderr)
            self.assertIn("v4.7.0", r_spoof.stderr)
            self.assertFalse((receipts / "waiver-audit.jsonl").exists())

            # 5. Grouped var ( ... Version = "v4.7.1" ... ) declaration block -> passes Lock 2.3 cleanly!
            bi_path.write_text(
                'package buildinfo\n\nvar (\n\tOther = "ignored"\n\tVersion = "v4.7.1"\n)\n',
                encoding="utf-8",
            )
            _run(["git", "add", "internal/buildinfo/buildinfo.go"], cwd=clone)
            _run(["git", "commit", "-q", "-m", "chore: grouped var Version v4.7.1"], cwd=clone)
            _run(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)
            sha_grouped = _run(["git", "rev-parse", "HEAD"], cwd=clone).stdout.strip()
            _run(["git", "tag", "-f", "v4.7.1"], cwd=clone)
            r_grouped = _run(
                ["git", "push", "origin", "v4.7.1"],
                cwd=clone,
                env=_with_waiver(dict(base_env, MA_PREPUSH_GITHUB_RUNS_JSON=json.dumps(_passing_runs_payload(sha_grouped)))),
                check=False,
            )
            self.assertEqual(r_grouped.returncode, 0, r_grouped.stderr)
            lock0_del_env = dict(
                base_env,
                MA_ALLOW_TAG_REWRITE_APPROVED_BY_USER="1",
                MA_ALLOW_TAG_REWRITE_REASON="test cleanup between buildinfo syntax variants",
            )
            _run(["git", "push", "-q", "origin", ":refs/tags/v4.7.1"], cwd=clone, env=lock0_del_env)

            # 6. Typed raw-string literal in var block -> passes Lock 2.3 cleanly!
            bi_path.write_text(
                'package buildinfo\n\nvar (\n\tVersion string = `v4.7.1`\n)\n',
                encoding="utf-8",
            )
            _run(["git", "add", "internal/buildinfo/buildinfo.go"], cwd=clone)
            _run(["git", "commit", "-q", "-m", "chore: raw string Version v4.7.1"], cwd=clone)
            _run(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)
            sha_raw = _run(["git", "rev-parse", "HEAD"], cwd=clone).stdout.strip()
            _run(["git", "tag", "-f", "v4.7.1"], cwd=clone)
            r_raw = _run(
                ["git", "push", "origin", "v4.7.1"],
                cwd=clone,
                env=_with_waiver(dict(base_env, MA_PREPUSH_GITHUB_RUNS_JSON=json.dumps(_passing_runs_payload(sha_raw)))),
                check=False,
            )
            self.assertEqual(r_raw.returncode, 0, r_raw.stderr)
            _run(["git", "push", "-q", "origin", ":refs/tags/v4.7.1"], cwd=clone, env=lock0_del_env)

            # 7. Matching single-line var Version = "v4.7.1" -> passes Lock 2.3 cleanly!
            bi_path.write_text('package buildinfo\n\nvar Version = "v4.7.1"\n', encoding="utf-8")
            _run(["git", "add", "internal/buildinfo/buildinfo.go"], cwd=clone)
            _run(["git", "commit", "-q", "-m", "chore: bump buildinfo v4.7.1"], cwd=clone)
            _run(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)
            sha3 = _run(["git", "rev-parse", "HEAD"], cwd=clone).stdout.strip()
            _run(["git", "tag", "-f", "v4.7.1"], cwd=clone)
            r_ok = _run(
                ["git", "push", "origin", "v4.7.1"],
                cwd=clone,
                env=_with_waiver(dict(base_env, MA_PREPUSH_GITHUB_RUNS_JSON=json.dumps(_passing_runs_payload(sha3)))),
                check=False,
            )
            self.assertEqual(r_ok.returncode, 0, r_ok.stderr)

    def test_pre_push_auto_base_skips_abandoned_tag_and_inherits_ancestor_receipts_e2e(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-prepush-v32-e2e-") as td:
            root = Path(td)
            bare, clone, receipts, base_env = self._setup_repo(root)

            def valid_fast_ci() -> dict[str, object]:
                return {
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

            def valid_canary() -> dict[str, object]:
                return {
                    "sandbox_passed": True,
                    "live_25600_passed": True,
                    "sandbox_health_ms": 220,
                    "live_health_ms": 180,
                    "sandbox_core_migration_ms": 3800,
                    "sandbox_aux_core_migration_ms": 1500,
                    "sandbox_full_fts_ms": 95000,
                    "sandbox_warm_restart_ms": 190,
                    "error_count": 0,
                    "sqlite_busy_count": 0,
                    "conservation_audit_passed": True,
                    "thumbnail_http_probes_passed": True,
                    "thumbnail_http_probes_checked": 2,
                }

            # 1. Seed published v4.6.0 baseline tag
            bi_path = clone / "internal" / "buildinfo" / "buildinfo.go"
            bi_path.parent.mkdir(parents=True, exist_ok=True)
            bi_path.write_text('package buildinfo\n\nvar Version = "v4.6.0"\n', encoding="utf-8")
            _run(["git", "add", "."], cwd=clone)
            _run(["git", "commit", "-q", "-m", "release: v4.6.0"], cwd=clone)
            _run(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)
            _run(["git", "tag", "v4.6.0"], cwd=clone)

            # 2. Abandoned draft tag v4.7.0 touches internal/database + android + buildinfo=v4.7.1,
            #    and attests heavy gates (go_race, android_kvm_smoke, gcp_arm64_heavy[soak,docker,apk]).
            (clone / "internal" / "database").mkdir(parents=True, exist_ok=True)
            (clone / "internal" / "database" / "store.go").write_text("package database\n", encoding="utf-8")
            (clone / "android" / "app" / "src" / "main").mkdir(parents=True, exist_ok=True)
            (clone / "android" / "app" / "src" / "main" / "App.kt").write_text("class App\n", encoding="utf-8")
            bi_path.write_text('package buildinfo\n\nvar Version = "v4.7.1"\n', encoding="utf-8")
            _run(["git", "add", "."], cwd=clone)
            _run(["git", "commit", "-q", "-m", "feat: abandoned v4.7.0 code"], cwd=clone)
            sha_470 = _run(["git", "rev-parse", "HEAD"], cwd=clone).stdout.strip()
            _run(["git", "tag", "v4.7.0"], cwd=clone)

            gate_attestation.record_attested_receipt(
                clone,
                "go_race",
                "PASS",
                {"full_suite": True, "packages_passed": 2, "packages_failed": 0},
                commit=sha_470,
                runner="scripts/go-test-race.sh",
                receipts_dir=receipts,
            )
            for slot, api, flav in (("api23:eink", 23, "eink"), ("api34:eink", 34, "eink"), ("api34:standard", 34, "standard")):
                gate_attestation.merge_android_kvm_slot(
                    clone, slot, passed=True, slot_metrics={"sdk_int": api, "flavor": flav}, commit=sha_470, receipts_dir=receipts
                )
            gate_attestation.record_attested_receipt(
                clone,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "c" * 64,
                    "fuzz_seconds": 180,
                    "passed_stages": ["go-fuzz:kobo", "soak", "resource-matrix", "docker", "apk"],
                    "failed_stages": [],
                },
                commit=sha_470,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )

            # 3. Final release commit v4.7.1 ONLY adds docs/release-notes/v4.7.1.md (untouched Go/Android subtrees!)
            rn_dir = clone / "docs" / "release-notes"
            rn_dir.mkdir(parents=True, exist_ok=True)
            (rn_dir / "v4.7.1.md").write_text("# MangaAlpha v4.7.1\n\n- Ready.\n", encoding="utf-8")
            _run(["git", "add", "."], cwd=clone)
            _run(["git", "commit", "-q", "-m", "docs: release notes v4.7.1"], cwd=clone)
            _run(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)
            sha_471 = _run(["git", "rev-parse", "HEAD"], cwd=clone).stdout.strip()
            _run(["git", "tag", "v4.7.1"], cwd=clone)

            # On sha_471 attest ONLY fast_ci + local_real_upgrade_canary (NOT go_race / android_kvm_smoke / gcp_arm64_heavy)
            gate_attestation.record_attested_receipt(
                clone, "fast_ci", "PASS", valid_fast_ci(), commit=sha_471, runner="scripts/verify-fast-ci.sh", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone,
                "local_real_upgrade_canary",
                "PASS",
                valid_canary(),
                commit=sha_471,
                runner="verify-local-upgrade-canary",
                receipts_dir=receipts,
            )

            # Releases JSON marks v4.7.0 as draft (abandoned) and v4.6.0 as published.
            releases_json = json.dumps([
                {"tag_name": "v4.7.0", "draft": True, "prerelease": False},
                {"tag_name": "v4.6.0", "draft": False, "prerelease": False},
            ])
            env_471 = dict(
                base_env,
                MA_PREPUSH_GITHUB_RUNS_JSON=json.dumps(_passing_runs_payload(sha_471)),
                MA_PREPUSH_GITHUB_RELEASES_JSON=releases_json,
            )

            # A. Bad Releases JSON -> compute-required-gates exits 2 -> NON-WAIVABLE hard block even with 2A waiver!
            r_bad_rel = _run(
                ["git", "push", "origin", "v4.7.1"],
                cwd=clone,
                env=_with_waiver(dict(env_471, MA_PREPUSH_GITHUB_RELEASES_JSON="{broken")),
                check=False,
            )
            self.assertNotEqual(r_bad_rel.returncode, 0, "rc=2 baseline error must be NON-WAIVABLE")
            self.assertIn("rc=2", r_bad_rel.stderr)
            self.assertFalse((receipts / "waiver-audit.jsonl").exists())

            # B. Published release missing locally -> exits 2 -> NON-WAIVABLE hard block even with 2A waiver!
            r_missing_local = _run(
                ["git", "push", "origin", "v4.7.1"],
                cwd=clone,
                env=_with_waiver(
                    dict(
                        env_471,
                        MA_PREPUSH_GITHUB_RELEASES_JSON=json.dumps([
                            {"tag_name": "v4.5.0", "draft": False, "prerelease": False}
                        ]),
                    )
                ),
                check=False,
            )
            self.assertNotEqual(r_missing_local.returncode, 0, "missing local published tag must be NON-WAIVABLE")
            self.assertIn("git fetch --tags origin", r_missing_local.stderr)
            self.assertFalse((receipts / "waiver-audit.jsonl").exists())

            # C. Valid Releases JSON skipping abandoned v4.7.0 -> diffs v4.6.0..v4.7.1, inherits go_race +
            #    android_kvm_smoke + gcp_arm64_heavy[soak,docker,apk] from v4.7.0 ancestor -> PASSES without waiver!
            r_pass = _run(["git", "push", "origin", "v4.7.1"], cwd=clone, env=env_471, check=False)
            self.assertEqual(r_pass.returncode, 0, r_pass.stdout + r_pass.stderr)
            self.assertIn("[PRE-PUSH PASS][LAYER 2]", r_pass.stderr)
            remote_tags = _run(["git", "tag", "-l"], cwd=bare).stdout.splitlines()
            self.assertIn("v4.7.1", remote_tags)


if __name__ == "__main__":
    unittest.main()
