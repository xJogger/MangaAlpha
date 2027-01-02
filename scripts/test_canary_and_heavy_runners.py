"""Tests for local_real_upgrade_canary metrics and authoritative verification runner scripts."""

from __future__ import annotations

import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest


REPO_ROOT = Path(__file__).resolve().parents[1]
LIB_DIR = REPO_ROOT / "scripts" / "lib"
HELPERS_DIR = REPO_ROOT / "scripts" / "helpers"
for _p in (LIB_DIR, HELPERS_DIR):
    if str(_p) not in sys.path:
        sys.path.insert(0, str(_p))

import gate_attestation  # noqa: E402
from gate_test_fixtures import (  # noqa: E402
    GATES_TOOL,
    PRIVACY_SCANNER,
    SCRIPTS_DIR,
    copy_gate_lib_files,
    git_env,
    init_temp_repo,
    run_cmd,
    run_gates_cli,
    valid_canary_metrics,
    valid_fast_ci_metrics,
    write_raw_signed_gate,
)


class CanaryGateAndAuthoritativeRunnersTests(unittest.TestCase):
    def _run_gates(
        self,
        repo: Path,
        receipts_dir: Path,
        extra_args: list[str],
        *,
        check: bool = False,
        env_extra: dict[str, str] | None = None,
    ) -> subprocess.CompletedProcess[str]:
        return run_gates_cli(repo, receipts_dir, extra_args, check=check, env_extra=env_extra)

    def test_local_real_upgrade_canary_mandatory_on_tag_and_threshold_checks(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-gates-canary-") as td:
            root = Path(td)
            repo = init_temp_repo(root)
            receipts = root / "receipts"
            sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            gate_attestation.record_attested_receipt(
                repo, "fast_ci", "PASS", valid_fast_ci_metrics(), commit=sha, receipts_dir=receipts
            )

            # Without canary receipt on --tag v4.5.3 -> fails with missing local_real_upgrade_canary
            res_miss = self._run_gates(repo, receipts, ["--head", sha, "--tag", "v4.5.3", "--verify-receipts", "--json"])
            self.assertEqual(res_miss.returncode, 1)
            self.assertEqual(json.loads(res_miss.stdout)["missing_gates"], ["local_real_upgrade_canary"])

            # Invalid thresholds -> REJECTED
            for bad_override in (
                {"sandbox_passed": False},
                {"live_25600_passed": False},
                {"sandbox_health_ms": 0},
                {"sandbox_health_ms": 3001},
                {"live_health_ms": -1},
                {"live_health_ms": 3001},
                {"sandbox_core_migration_ms": 0},
                {"sandbox_core_migration_ms": 300001},
                {"sandbox_aux_core_migration_ms": 0},
                {"sandbox_aux_core_migration_ms": -1},
                {"sandbox_aux_core_migration_ms": 20001},
                {"sandbox_aux_core_migration_ms": 20000.5},
                {"sandbox_aux_core_migration_ms": None},
                {"sandbox_aux_core_migration_ms": "1800"},
                {"sandbox_aux_core_migration_ms": True},
                {"sandbox_upgrade_gate_ms": 0},
                {"sandbox_upgrade_gate_ms": -1},
                {"sandbox_upgrade_gate_ms": 300001},
                {"sandbox_upgrade_gate_ms": None},
                {"sandbox_full_fts_ms": 0},
                {"sandbox_full_fts_ms": 300001},
                {"sandbox_warm_restart_ms": 0},
                {"sandbox_warm_restart_ms": -1},
                {"sandbox_warm_restart_ms": 3001},
                {"sandbox_warm_restart_ms": None},
                {"error_count": 1},
                {"sqlite_busy_count": 1},
                {"conservation_audit_passed": False},
                {"conservation_audit_passed": None},
                {"conservation_audit_passed": 1},
                {"thumbnail_http_probes_passed": False},
                {"thumbnail_http_probes_passed": None},
                {"thumbnail_http_probes_passed": 1},
                {"thumbnail_http_probes_checked": 0},
                {"thumbnail_http_probes_checked": 1},
                {"thumbnail_http_probes_checked": -1},
                {"thumbnail_http_probes_checked": True},
                {"thumbnail_http_probes_checked": False},
                {"thumbnail_http_probes_checked": 2.0},
                {"thumbnail_http_probes_checked": 2.5},
                {"thumbnail_http_probes_checked": "2"},
                {"thumbnail_http_probes_checked": None},
            ):
                gate_attestation.record_attested_receipt(
                    repo, "local_real_upgrade_canary", "PASS", valid_canary_metrics(**bad_override),
                    commit=sha, runner="verify-local-upgrade-canary", receipts_dir=receipts,
                )
                res_bad = self._run_gates(repo, receipts, ["--head", sha, "--tag", "v4.5.3", "--verify-receipts", "--json"])
                self.assertEqual(res_bad.returncode, 1, f"expected threshold reject for {bad_override}")
                self.assertEqual(json.loads(res_bad.stdout)["failed_gates"], ["local_real_upgrade_canary"])

            # Omitting mandatory canary metrics MUST also be rejected
            for mandatory_field in (
                "sandbox_warm_restart_ms",
                "sandbox_aux_core_migration_ms",
                "conservation_audit_passed",
                "thumbnail_http_probes_passed",
                "thumbnail_http_probes_checked",
            ):
                missing_m = valid_canary_metrics()
                del missing_m[mandatory_field]
                gate_attestation.record_attested_receipt(
                    repo, "local_real_upgrade_canary", "PASS", missing_m,
                    commit=sha, runner="verify-local-upgrade-canary", receipts_dir=receipts,
                )
                res_missing = self._run_gates(repo, receipts, ["--head", sha, "--tag", "v4.5.3", "--verify-receipts", "--json"])
                self.assertEqual(res_missing.returncode, 1, f"missing {mandatory_field} must be rejected")
                payload_missing = json.loads(res_missing.stdout)
                self.assertEqual(payload_missing["failed_gates"], ["local_real_upgrade_canary"])
                self.assertIn(mandatory_field, payload_missing["invalid_reasons"]["local_real_upgrade_canary"])

            # NaN / Inf must also be rejected directly by metric validator
            for nan_field in (
                "sandbox_health_ms",
                "sandbox_warm_restart_ms",
                "sandbox_upgrade_gate_ms",
                "sandbox_aux_core_migration_ms",
            ):
                for bad_float in (float("nan"), float("inf")):
                    errs_nan = gate_attestation.validate_gate_metrics(
                        "local_real_upgrade_canary", valid_canary_metrics(**{nan_field: bad_float})
                    )
                    self.assertTrue(errs_nan, f"expected {bad_float} rejection for {nan_field}")

            # Valid canary thresholds at exact upper bounds (without optional sandbox_upgrade_gate_ms) -> PASS!
            gate_attestation.record_attested_receipt(
                repo,
                "local_real_upgrade_canary",
                "PASS",
                valid_canary_metrics(
                    sandbox_health_ms=3000,
                    live_health_ms=3000,
                    sandbox_core_migration_ms=300000,
                    sandbox_aux_core_migration_ms=20000,
                    sandbox_full_fts_ms=300000,
                    sandbox_warm_restart_ms=3000,
                ),
                commit=sha,
                runner="verify-local-upgrade-canary",
                receipts_dir=receipts,
            )
            res_ok = self._run_gates(repo, receipts, ["--head", sha, "--tag", "v4.5.3", "--verify-receipts", "--json"])
            self.assertEqual(res_ok.returncode, 0, res_ok.stdout + res_ok.stderr)

            # Valid canary thresholds with optional sandbox_upgrade_gate_ms=300000 -> PASS!
            gate_attestation.record_attested_receipt(
                repo,
                "local_real_upgrade_canary",
                "PASS",
                valid_canary_metrics(
                    sandbox_health_ms=3000,
                    live_health_ms=3000,
                    sandbox_core_migration_ms=300000,
                    sandbox_upgrade_gate_ms=300000,
                    sandbox_full_fts_ms=300000,
                    sandbox_warm_restart_ms=3000,
                ),
                commit=sha,
                runner="verify-local-upgrade-canary",
                receipts_dir=receipts,
            )
            res_ok_gate = self._run_gates(repo, receipts, ["--head", sha, "--tag", "v4.5.3", "--verify-receipts", "--json"])
            self.assertEqual(res_ok_gate.returncode, 0, res_ok_gate.stdout + res_ok_gate.stderr)

    def test_dirty_worktree_and_partial_flags_cannot_forge_head_receipts(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-gates-forge-") as td:
            root = Path(td)
            repo = init_temp_repo(root)
            receipts = root / "receipts"
            (repo / "scripts" / "lib").mkdir(parents=True, exist_ok=True)
            shutil.copy2(SCRIPTS_DIR / "go-test-race.sh", repo / "scripts" / "go-test-race.sh")
            shutil.copy2(SCRIPTS_DIR / "verify-real-bubble-suite.sh", repo / "scripts" / "verify-real-bubble-suite.sh")
            shutil.copy2(GATES_TOOL, repo / "scripts" / "compute-required-gates.py")
            copy_gate_lib_files(repo)
            os.chmod(repo / "scripts" / "go-test-race.sh", 0o755)
            os.chmod(repo / "scripts" / "verify-real-bubble-suite.sh", 0o755)

            (repo / "go.mod").write_text("module example.com/forgeguard\n\ngo 1.22\n", encoding="utf-8")
            (repo / "pkg_test.go").write_text(
                'package forgeguard\nimport "testing"\nfunc TestOk(t *testing.T) {}\n',
                encoding="utf-8",
            )
            (repo / "subpkg").mkdir()
            (repo / "subpkg" / "sub_test.go").write_text(
                'package subpkg\nimport "testing"\nfunc TestSub(t *testing.T) {}\n',
                encoding="utf-8",
            )
            run_cmd(["git", "add", "."], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "chore: minimal 2-pkg go repo"], cwd=repo)
            head_sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            env = git_env({"MA_GATE_RECEIPTS_DIR": str(receipts)})

            # 1a. go-test-race.sh on dirty worktree (untracked .go file) MUST refuse MA_RECORD_GATE_RECEIPT=1 & --record-receipt
            (repo / "untracked_stub.go").write_text("package forgeguard\n", encoding="utf-8")
            forced_dirty = run_cmd(
                ["bash", "scripts/go-test-race.sh"],
                cwd=repo,
                env=dict(env, MA_RECORD_GATE_RECEIPT="1"),
                check=False,
            )
            self.assertNotEqual(forced_dirty.returncode, 0, "MA_RECORD_GATE_RECEIPT=1 must reject dirty/untracked worktree")
            self.assertFalse((receipts / f"{head_sha}.json").exists())

            forced_flag_dirty = run_cmd(
                ["bash", "scripts/go-test-race.sh", "--record-receipt"],
                cwd=repo,
                env=env,
                check=False,
            )
            self.assertNotEqual(forced_flag_dirty.returncode, 0, "--record-receipt must reject dirty/untracked worktree")
            self.assertFalse((receipts / f"{head_sha}.json").exists())

            # Default dev run on dirty worktree passes tests cleanly without writing a forged receipt
            dev_dirty = run_cmd(["bash", "scripts/go-test-race.sh"], cwd=repo, env=env, check=False)
            self.assertEqual(dev_dirty.returncode, 0, dev_dirty.stderr)
            self.assertFalse((receipts / f"{head_sha}.json").exists())

            # 1b. Clean worktree partial package run MUST NOT record receipt, and --record-receipt MUST fail!
            (repo / "untracked_stub.go").unlink()
            partial_forced = run_cmd(
                ["bash", "scripts/go-test-race.sh", "--record-receipt", "./subpkg"],
                cwd=repo,
                env=env,
                check=False,
            )
            self.assertNotEqual(partial_forced.returncode, 0, "partial package filter must refuse --record-receipt")
            self.assertFalse((receipts / f"{head_sha}.json").exists())

            partial_plain = run_cmd(["bash", "scripts/go-test-race.sh", "./subpkg"], cwd=repo, env=env, check=False)
            self.assertEqual(partial_plain.returncode, 0, partial_plain.stderr)
            self.assertFalse((receipts / f"{head_sha}.json").exists(), "partial package run must never write go_race receipt")

            # 1c. Clean worktree full run with --record-receipt writes valid Schema v2 HMAC go_race receipt
            clean_run = run_cmd(["bash", "scripts/go-test-race.sh", "--record-receipt"], cwd=repo, env=env, check=False)
            self.assertEqual(clean_run.returncode, 0, clean_run.stderr)
            rfile = receipts / f"{head_sha}.json"
            self.assertTrue(rfile.is_file())
            data = json.loads(rfile.read_text(encoding="utf-8"))
            self.assertEqual(data["schema_version"], 2)
            self.assertTrue(data["gates"]["go_race"]["metrics"]["full_suite"])
            self.assertEqual(data["gates"]["go_race"]["metrics"]["packages_passed"], 2)
            self.assertEqual(data["gates"]["go_race"]["dirty_worktree"], False)
            self.assertEqual(len(data["gates"]["go_race"]["hmac_sha256"]), 64)

            ok, passed, missing, failed, reasons, _ = gate_attestation.verify_receipts(
                receipts, head_sha, ["go_race"], repo=repo
            )
            self.assertTrue(ok, f"expected valid go_race receipt, got failed={failed} reasons={reasons}")
            self.assertEqual(passed, ["go_race"])

            # 2. verify-real-bubble-suite.sh --record-receipt rejects partial flags and dirty worktree upfront
            for bad_args in (
                ["--browser", "chromium", "--with-android", "--record-receipt"],
                ["--browser", "both", "--record-receipt"],
                ["--browser", "both", "--with-android", "--skip-conflicts", "--record-receipt"],
                ["--browser", "both", "--with-android", "--max-cases", "2", "--record-receipt"],
                ["--browser", "both", "--with-android", "--no-ratchet", "--record-receipt"],
                ["--browser", "both", "--with-android", "--init-ratchet-baseline", "--record-receipt"],
            ):
                proc = run_cmd(["bash", "scripts/verify-real-bubble-suite.sh", *bad_args], cwd=repo, env=env, check=False)
                self.assertNotEqual(proc.returncode, 0, f"partial flags {bad_args} must refuse --record-receipt")
                self.assertIn("Refusing --record-receipt", proc.stderr)

            # Full flags on dirty worktree (untracked file) must also be rejected!
            (repo / "dirty_untracked.txt").write_text("dirty\n", encoding="utf-8")
            dirty_5a = run_cmd(
                ["bash", "scripts/verify-real-bubble-suite.sh", "--browser", "both", "--with-android", "--record-receipt"],
                cwd=repo,
                env=env,
                check=False,
            )
            self.assertNotEqual(dirty_5a.returncode, 0, "dirty worktree must refuse --record-receipt")
            self.assertIn("Refusing --record-receipt", dirty_5a.stderr)

    def test_verify_fast_ci_runner_clean_dirty_and_docs_drift(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-runner-fastci-") as td:
            root = Path(td)
            repo = init_temp_repo(root)
            receipts = root / "receipts"
            denylist = root / "empty-denylist.txt"
            denylist.write_text("# empty\n", encoding="utf-8")

            (repo / "scripts" / "lib").mkdir(parents=True, exist_ok=True)
            shutil.copy2(SCRIPTS_DIR / "verify-fast-ci.sh", repo / "scripts" / "verify-fast-ci.sh")
            shutil.copy2(PRIVACY_SCANNER, repo / "scripts" / "privacy-history-scan.py")
            copy_gate_lib_files(repo)
            shutil.copy2(GATES_TOOL, repo / "scripts" / "compute-required-gates.py")
            os.chmod(repo / "scripts" / "verify-fast-ci.sh", 0o755)

            (repo / "scripts" / "ui-bundle.cjs").write_text("process.exit(0);\n", encoding="utf-8")
            (repo / "scripts" / "sample.test.cjs").write_text(
                "const test = require('node:test'); test('ok', () => {});\n", encoding="utf-8"
            )
            (repo / "scripts" / "test_sample.py").write_text(
                "import unittest\nclass T(unittest.TestCase):\n    def test_ok(self): self.assertTrue(True)\n",
                encoding="utf-8",
            )
            (repo / "go.mod").write_text("module example.com/fastci\n\ngo 1.22\n", encoding="utf-8")
            (repo / "main.go").write_text("package main\nfunc main() {}\n", encoding="utf-8")
            run_cmd(["git", "add", "."], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "chore: bootstrap fast_ci fixture"], cwd=repo)
            sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            env = git_env({
                "MA_GATE_RECEIPTS_DIR": str(receipts),
                "MA_PRIVACY_DENYLIST_FILE": str(denylist),
                "MA_DOCS_REPO": str(root / "absent-docs-repo"),
            })

            # 1. Clean run attests fast_ci=PASS with docs_drift_checked=False
            r1 = run_cmd(["bash", "scripts/verify-fast-ci.sh"], cwd=repo, env=env, check=False)
            self.assertEqual(r1.returncode, 0, r1.stdout + r1.stderr)
            rec = json.loads((receipts / f"{sha}.json").read_text(encoding="utf-8"))
            self.assertEqual(rec["gates"]["fast_ci"]["status"], "PASS")
            self.assertFalse(rec["gates"]["fast_ci"]["metrics"]["docs_drift_checked"])
            ok, _, _, _, reasons, _ = gate_attestation.verify_receipts(receipts, sha, ["fast_ci"], repo=repo)
            self.assertTrue(ok, reasons)

            # 2. Sibling docs repo with check_drift.py -> docs_drift_checked=True
            docs_repo = root / "MangaAlpha-docs"
            drift_py = docs_repo / "tools" / "docs-capture" / "check_drift.py"
            drift_py.parent.mkdir(parents=True, exist_ok=True)
            drift_py.write_text(
                "import sys\nassert '--source-repo' in sys.argv\nprint('drift ok')\n",
                encoding="utf-8",
            )
            env_docs = dict(env, MA_DOCS_REPO=str(docs_repo))
            r2 = run_cmd(["bash", "scripts/verify-fast-ci.sh"], cwd=repo, env=env_docs, check=False)
            self.assertEqual(r2.returncode, 0, r2.stdout + r2.stderr)
            rec2 = json.loads((receipts / f"{sha}.json").read_text(encoding="utf-8"))
            self.assertTrue(rec2["gates"]["fast_ci"]["metrics"]["docs_drift_checked"])
            self.assertEqual(rec2["gates"]["fast_ci"]["metrics"]["docs_drift_rc"], 0)

            # 2b. DOCS_REPO_DIR takes precedence over absent MA_DOCS_REPO (aligned with pre-push)
            env_docs_dir = dict(env, DOCS_REPO_DIR=str(docs_repo))
            r2b = run_cmd(["bash", "scripts/verify-fast-ci.sh"], cwd=repo, env=env_docs_dir, check=False)
            self.assertEqual(r2b.returncode, 0, r2b.stdout + r2b.stderr)
            rec2b = json.loads((receipts / f"{sha}.json").read_text(encoding="utf-8"))
            self.assertTrue(rec2b["gates"]["fast_ci"]["metrics"]["docs_drift_checked"])
            self.assertEqual(rec2b["gates"]["fast_ci"]["metrics"]["docs_drift_rc"], 0)

            # 3. Dirty worktree -> default refuses receipt; --no-receipt passes cleanly
            (repo / "dirty.txt").write_text("wip\n", encoding="utf-8")
            r_dirty_fail = run_cmd(["bash", "scripts/verify-fast-ci.sh"], cwd=repo, env=env, check=False)
            self.assertNotEqual(r_dirty_fail.returncode, 0)
            r_dirty_ok = run_cmd(["bash", "scripts/verify-fast-ci.sh", "--no-receipt"], cwd=repo, env=env, check=False)
            self.assertEqual(r_dirty_ok.returncode, 0, r_dirty_ok.stdout + r_dirty_ok.stderr)

    def test_verify_fast_ci_runner_does_not_swallow_ui_bundle_failure_when_reader_return_js_is_valid(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-runner-fastci-fail-") as td:
            root = Path(td)
            repo = init_temp_repo(root)
            receipts = root / "receipts"
            denylist = root / "empty-denylist.txt"
            denylist.write_text("# empty\n", encoding="utf-8")

            (repo / "scripts" / "lib").mkdir(parents=True, exist_ok=True)
            (repo / "android" / "app" / "src" / "main" / "assets").mkdir(parents=True, exist_ok=True)
            shutil.copy2(SCRIPTS_DIR / "verify-fast-ci.sh", repo / "scripts" / "verify-fast-ci.sh")
            shutil.copy2(PRIVACY_SCANNER, repo / "scripts" / "privacy-history-scan.py")
            copy_gate_lib_files(repo)
            shutil.copy2(GATES_TOOL, repo / "scripts" / "compute-required-gates.py")
            os.chmod(repo / "scripts" / "verify-fast-ci.sh", 0o755)

            # ui-bundle.cjs fails (exit 1) while reader-return.js is syntactically valid (node --check exits 0)
            (repo / "scripts" / "ui-bundle.cjs").write_text("console.error('bundle drift'); process.exit(1);\n", encoding="utf-8")
            (repo / "android" / "app" / "src" / "main" / "assets" / "reader-return.js").write_text("var returnOk = 1;\n", encoding="utf-8")
            (repo / "scripts" / "sample.test.cjs").write_text(
                "const test = require('node:test'); test('ok', () => {});\n", encoding="utf-8"
            )
            (repo / "scripts" / "test_sample.py").write_text(
                "import unittest\nclass T(unittest.TestCase):\n    def test_ok(self): self.assertTrue(True)\n",
                encoding="utf-8",
            )
            (repo / "go.mod").write_text("module example.com/fastcifail\n\ngo 1.22\n", encoding="utf-8")
            (repo / "main.go").write_text("package main\nfunc main() {}\n", encoding="utf-8")
            run_cmd(["git", "add", "."], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "chore: ui-bundle fail fixture"], cwd=repo)
            sha1 = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            env = git_env({
                "MA_GATE_RECEIPTS_DIR": str(receipts),
                "MA_PRIVACY_DENYLIST_FILE": str(denylist),
                "MA_DOCS_REPO": str(root / "absent-docs-repo"),
            })

            r_fail = run_cmd(["bash", "scripts/verify-fast-ci.sh"], cwd=repo, env=env, check=False)
            self.assertNotEqual(r_fail.returncode, 0, "verify-fast-ci.sh must fail when ui-bundle.cjs exits 1 even if reader-return.js is valid")
            self.assertFalse((receipts / f"{sha1}.json").exists(), "must never attest fast_ci receipt on ui-bundle failure")

            # Conversely, ui-bundle.cjs exits 0 while reader-return.js has a syntax error -> must fail and write no receipt
            (repo / "scripts" / "ui-bundle.cjs").write_text("process.exit(0);\n", encoding="utf-8")
            (repo / "android" / "app" / "src" / "main" / "assets" / "reader-return.js").write_text("function broken( {\n", encoding="utf-8")
            run_cmd(["git", "add", "."], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "chore: broken reader-return.js fixture"], cwd=repo)
            sha2 = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            r_syntax_fail = run_cmd(["bash", "scripts/verify-fast-ci.sh"], cwd=repo, env=env, check=False)
            self.assertNotEqual(r_syntax_fail.returncode, 0, "verify-fast-ci.sh must fail on reader-return.js syntax error")
            self.assertFalse((receipts / f"{sha2}.json").exists(), "must never attest fast_ci receipt on reader-return.js syntax error")

            # Mid-run HEAD drift (TOCTOU): test advances HEAD cleanly mid-run -> runner must reject attestation!
            (repo / "android" / "app" / "src" / "main" / "assets" / "reader-return.js").write_text("var returnOk = 2;\n", encoding="utf-8")
            (repo / "scripts" / "test_sample.py").write_text(
                "import subprocess, unittest\n"
                "class T(unittest.TestCase):\n"
                "    def test_drift(self):\n"
                "        subprocess.run(['git', 'commit', '--allow-empty', '-q', '-m', 'mid-run drift'], check=True)\n",
                encoding="utf-8",
            )
            run_cmd(["git", "add", "."], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "chore: head drift fixture"], cwd=repo)
            sha_before = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            r_drift = run_cmd(["bash", "scripts/verify-fast-ci.sh"], cwd=repo, env=env, check=False)
            sha_after = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            self.assertNotEqual(sha_before, sha_after)
            self.assertNotEqual(r_drift.returncode, 0, "verify-fast-ci.sh must reject mid-run HEAD drift")
            self.assertIn("drifted", r_drift.stderr)
            self.assertFalse((receipts / f"{sha_before}.json").exists())
            self.assertFalse((receipts / f"{sha_after}.json").exists())

    def test_verify_fast_ci_runner_fail_closed_in_real_repo_and_home_local_bin_lookup(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-runner-fastci-real-") as td:
            root = Path(td)
            repo = init_temp_repo(root / "repo")
            receipts = root / "receipts"
            denylist = root / "empty-denylist.txt"
            denylist.write_text("# empty\n", encoding="utf-8")

            (repo / "scripts" / "lib").mkdir(parents=True, exist_ok=True)
            shutil.copy2(SCRIPTS_DIR / "verify-fast-ci.sh", repo / "scripts" / "verify-fast-ci.sh")
            shutil.copy2(PRIVACY_SCANNER, repo / "scripts" / "privacy-history-scan.py")
            copy_gate_lib_files(repo)
            shutil.copy2(GATES_TOOL, repo / "scripts" / "compute-required-gates.py")
            os.chmod(repo / "scripts" / "verify-fast-ci.sh", 0o755)

            # Presence of .golangci.yml marks a real repository (fail-closed in receipt mode).
            (repo / ".golangci.yml").write_text("version: '2'\n", encoding="utf-8")
            (repo / "tsconfig.ui.json").write_text("{}\n", encoding="utf-8")
            # Stub ui-bundle.cjs requires --require-tsc when attesting receipt and prints OK [tsc]:
            (repo / "scripts" / "ui-bundle.cjs").write_text(
                "const args = process.argv.slice(2);\n"
                "if (process.env.EXPECT_REQUIRE_TSC === '1' && !args.includes('--require-tsc')) {\n"
                "  console.error('missing --require-tsc'); process.exit(1);\n"
                "}\n"
                "if (args.includes('--require-tsc')) console.log('OK [tsc]: 0 blocked errors');\n"
                "process.exit(0);\n",
                encoding="utf-8",
            )
            (repo / "scripts" / "sample.test.cjs").write_text(
                "const test = require('node:test'); test('ok', () => {});\n", encoding="utf-8"
            )
            (repo / "scripts" / "test_sample.py").write_text(
                "import unittest\nclass T(unittest.TestCase):\n    def test_ok(self): self.assertTrue(True)\n",
                encoding="utf-8",
            )
            (repo / "go.mod").write_text("module example.com/fastcireal\n\ngo 1.22\n", encoding="utf-8")
            (repo / "main.go").write_text("package main\nfunc main() {}\n", encoding="utf-8")
            run_cmd(["git", "add", "."], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "chore: real repo fast_ci fixture"], cwd=repo)
            sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            # Build an isolated PATH with go/node/python3/bash/standard utils, WITHOUT golangci-lint or govulncheck.
            fake_home = root / "home"
            fake_home.mkdir()
            fake_gopath = root / "gopath"
            fake_gopath.mkdir()
            clean_bin = root / "clean-bin"
            clean_bin.mkdir()
            for tool in ("go", "node", "python3", "bash"):
                resolved = shutil.which(tool)
                if resolved:
                    os.symlink(resolved, clean_bin / tool)
            isolated_path = f"{clean_bin}:/usr/bin:/bin"

            base_env = git_env({
                "HOME": str(fake_home),
                "GOPATH": str(fake_gopath),
                "GOBIN": "",
                "PATH": isolated_path,
                "MA_GATE_RECEIPTS_DIR": str(receipts),
                "MA_PRIVACY_DENYLIST_FILE": str(denylist),
                "MA_DOCS_REPO": str(root / "absent-docs-repo"),
                "EXPECT_REQUIRE_TSC": "1",
            })

            # 1. Missing golangci-lint in authoritative receipt mode MUST fail-closed and attest nothing!
            r_no_lint = run_cmd(["bash", "scripts/verify-fast-ci.sh"], cwd=repo, env=base_env, check=False)
            self.assertNotEqual(r_no_lint.returncode, 0, "must fail-closed when golangci-lint is missing in real repo")
            self.assertIn("golangci-lint not found", r_no_lint.stderr)
            self.assertFalse((receipts / f"{sha}.json").exists())

            # 2. Place golangci-lint in $HOME/.local/bin (not in PATH) -> resolved by resolve_go_tool(),
            #    but missing govulncheck without MA_FAST_CI_OFFLINE=1 MUST still fail-closed!
            local_bin = fake_home / ".local" / "bin"
            local_bin.mkdir(parents=True, exist_ok=True)
            stub_lint = local_bin / "golangci-lint"
            stub_lint.write_text("#!/usr/bin/env bash\nexit 0\n", encoding="utf-8")
            os.chmod(stub_lint, 0o755)

            r_no_vuln = run_cmd(["bash", "scripts/verify-fast-ci.sh"], cwd=repo, env=base_env, check=False)
            self.assertNotEqual(r_no_vuln.returncode, 0, "must fail-closed when govulncheck is missing and not offline")
            self.assertIn("govulncheck not found", r_no_vuln.stderr)
            self.assertFalse((receipts / f"{sha}.json").exists())

            # 3. With MA_FAST_CI_OFFLINE=1 + golangci-lint in ~/.local/bin -> passes and attests valid receipt!
            offline_env = dict(base_env, MA_FAST_CI_OFFLINE="1")
            r_offline_ok = run_cmd(["bash", "scripts/verify-fast-ci.sh"], cwd=repo, env=offline_env, check=False)
            self.assertEqual(r_offline_ok.returncode, 0, r_offline_ok.stdout + r_offline_ok.stderr)
            rec = json.loads((receipts / f"{sha}.json").read_text(encoding="utf-8"))
            self.assertTrue(rec["gates"]["fast_ci"]["metrics"]["golangci_lint_checked"])
            self.assertFalse(rec["gates"]["fast_ci"]["metrics"]["govulncheck_checked"])
            self.assertTrue(rec["gates"]["fast_ci"]["metrics"]["ui_tsc_checked"])
            ok, _, _, _, reasons, _ = gate_attestation.verify_receipts(receipts, sha, ["fast_ci"], repo=repo)
            self.assertTrue(ok, reasons)

            # 4. With stub govulncheck in ~/.local/bin and online mode -> both golangci_lint_checked & govulncheck_checked True!
            stub_vuln = local_bin / "govulncheck"
            stub_vuln.write_text("#!/usr/bin/env bash\nexit 0\n", encoding="utf-8")
            os.chmod(stub_vuln, 0o755)
            r_online_ok = run_cmd(["bash", "scripts/verify-fast-ci.sh"], cwd=repo, env=base_env, check=False)
            self.assertEqual(r_online_ok.returncode, 0, r_online_ok.stdout + r_online_ok.stderr)
            rec2 = json.loads((receipts / f"{sha}.json").read_text(encoding="utf-8"))
            self.assertTrue(rec2["gates"]["fast_ci"]["metrics"]["golangci_lint_checked"])
            self.assertTrue(rec2["gates"]["fast_ci"]["metrics"]["govulncheck_checked"])
            self.assertTrue(rec2["gates"]["fast_ci"]["metrics"]["ui_tsc_checked"])

    def test_verify_web_e2e_dual_runner_runs_10_of_10_and_attests(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-runner-webe2e-") as td:
            root = Path(td)
            repo = init_temp_repo(root)
            receipts = root / "receipts"
            (repo / "scripts" / "lib").mkdir(parents=True, exist_ok=True)
            (repo / "web" / "reader").mkdir(parents=True, exist_ok=True)
            shutil.copy2(SCRIPTS_DIR / "verify-web-e2e-dual.sh", repo / "scripts" / "verify-web-e2e-dual.sh")
            copy_gate_lib_files(repo)
            os.chmod(repo / "scripts" / "verify-web-e2e-dual.sh", 0o755)

            log_file = root / "runs.log"
            for name in ("bubble", "kobo", "progress", "series_detail", "swipe"):
                (repo / "web" / "reader" / f"{name}.e2e.py").write_text(
                    "import os, sys\n"
                    f"open({str(log_file)!r}, 'a').write(os.environ['FK115_E2E_BROWSER'] + ':{name}\\n')\n",
                    encoding="utf-8",
                )
            # real_bubble_visual.e2e.py MUST be excluded!
            (repo / "web" / "reader" / "real_bubble_visual.e2e.py").write_text(
                "raise SystemExit('real_bubble_visual must not be invoked by web_e2e_dual')\n",
                encoding="utf-8",
            )
            run_cmd(["git", "add", "."], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "chore: stub 5 e2e suites"], cwd=repo)
            sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            fake_server = root / "fake-server"
            fake_server.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            os.chmod(fake_server, 0o755)

            env = git_env({
                "MA_GATE_RECEIPTS_DIR": str(receipts),
                "PLAYWRIGHT_PYTHON": sys.executable,
            })
            res = run_cmd(
                ["bash", "scripts/verify-web-e2e-dual.sh", "--server-bin", str(fake_server), "--record-receipt"],
                cwd=repo,
                env=env,
                check=False,
            )
            self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
            lines = log_file.read_text(encoding="utf-8").splitlines()
            self.assertEqual(len(lines), 10)
            ok, _, _, _, reasons, _ = gate_attestation.verify_receipts(receipts, sha, ["web_e2e_dual"], repo=repo)
            self.assertTrue(ok, reasons)

    def test_verify_android_kvm_matrix_runner_accumulates_three_slots_with_wrapper(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-runner-kvm-") as td:
            root = Path(td)
            repo = init_temp_repo(root)
            receipts = root / "receipts"
            (repo / "scripts" / "lib").mkdir(parents=True, exist_ok=True)
            shutil.copy2(SCRIPTS_DIR / "verify-android-kvm-matrix.sh", repo / "scripts" / "verify-android-kvm-matrix.sh")
            copy_gate_lib_files(repo)
            os.chmod(repo / "scripts" / "verify-android-kvm-matrix.sh", 0o755)

            # Stub smoke runner inside temp repo: writes real sdkInt (from wrapper FAKE_EMU_API) and flavor
            (repo / "scripts" / "verify-android-emu-smoke.sh").write_text(
                "#!/usr/bin/env bash\n"
                "set -euo pipefail\n"
                "out=''\n"
                "flavor=''\n"
                "while [[ $# -gt 0 ]]; do\n"
                "  case \"$1\" in\n"
                "    --out-dir) out=\"$2\"; shift 2 ;;\n"
                "    --flavor) flavor=\"$2\"; shift 2 ;;\n"
                "    *) shift ;;\n"
                "  esac\n"
                "done\n"
                "mkdir -p \"$out\"\n"
                "sdk=\"${FAKE_EMU_SDK_OVERRIDE:-${FAKE_EMU_API:-34}}\"\n"
                "rep_flavor=\"${FAKE_EMU_FLAVOR_OVERRIDE:-${flavor}}\"\n"
                "if [[ \"${FAKE_EMU_SKIP_SUMMARY:-0}\" != \"1\" ]]; then\n"
                "  printf '{\"status\":\"passed\",\"flavor\":\"%s\",\"device\":{\"sdkInt\":%s}}\\n' \"$rep_flavor\" \"$sdk\" > \"$out/smoke-summary.json\"\n"
                "fi\n",
                encoding="utf-8",
            )
            os.chmod(repo / "scripts" / "verify-android-emu-smoke.sh", 0o755)
            run_cmd(["git", "add", "."], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "chore: stub android kvm matrix"], cwd=repo)
            sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            # Stub ANDROID_EMU_WRAPPER outside repo
            wrapper_log = root / "wrapper.log"
            wrapper = root / "fake-emu-wrapper.sh"
            wrapper.write_text(
                "#!/usr/bin/env bash\n"
                "set -euo pipefail\n"
                "api=''\n"
                "while [[ $# -gt 0 ]]; do\n"
                "  case \"$1\" in\n"
                "    --api) api=\"$2\"; shift 2 ;;\n"
                "    --) shift; break ;;\n"
                "    *) shift ;;\n"
                "  esac\n"
                "done\n"
                f"echo \"api=$api\" >> {str(wrapper_log)!r}\n"
                "export FAKE_EMU_API=\"$api\"\n"
                "exec \"$@\"\n",
                encoding="utf-8",
            )
            os.chmod(wrapper, 0o755)

            apk_dir = root / "apks"
            apk_dir.mkdir()
            (apk_dir / "mangaalpha-arm64.apk").write_bytes(b"PK\x03\x04")
            (apk_dir / "mangaalpha-eink.apk").write_bytes(b"PK\x03\x04")
            fake_server = root / "fake-server"
            fake_server.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            os.chmod(fake_server, 0o755)

            env = git_env({
                "MA_GATE_RECEIPTS_DIR": str(receipts),
                "ANDROID_EMU_WRAPPER": str(wrapper),
            })

            # Negative: spoofing sdkInt=34 when running api23:eink MUST be blocked by runner without attesting!
            r_spoof_sdk = run_cmd(
                [
                    "bash", "scripts/verify-android-kvm-matrix.sh",
                    "--slot", "api23:eink",
                    "--apk-dir", str(apk_dir),
                    "--server-bin", str(fake_server),
                    "--out-dir", str(root / "out-spoof-sdk"),
                    "--record-receipt",
                ],
                cwd=repo,
                env=dict(env, FAKE_EMU_SDK_OVERRIDE="34"),
                check=False,
            )
            self.assertNotEqual(r_spoof_sdk.returncode, 0, "runner must reject sdkInt=34 masquerading as api23:eink")
            self.assertIn("sdkInt mismatch", r_spoof_sdk.stderr)
            self.assertFalse((receipts / f"{sha}.json").exists(), "runner must refuse to attest receipt on sdkInt mismatch")

            # Negative: mismatched flavor or missing smoke-summary.json MUST also be blocked without attesting!
            r_spoof_flavor = run_cmd(
                [
                    "bash", "scripts/verify-android-kvm-matrix.sh",
                    "--slot", "api23:eink",
                    "--apk-dir", str(apk_dir),
                    "--server-bin", str(fake_server),
                    "--out-dir", str(root / "out-spoof-flavor"),
                    "--record-receipt",
                ],
                cwd=repo,
                env=dict(env, FAKE_EMU_FLAVOR_OVERRIDE="standard"),
                check=False,
            )
            self.assertNotEqual(r_spoof_flavor.returncode, 0, "runner must reject wrong flavor in smoke-summary.json")
            self.assertIn("flavor mismatch", r_spoof_flavor.stderr)
            self.assertFalse((receipts / f"{sha}.json").exists())

            r_missing_summary = run_cmd(
                [
                    "bash", "scripts/verify-android-kvm-matrix.sh",
                    "--slot", "api23:eink",
                    "--apk-dir", str(apk_dir),
                    "--server-bin", str(fake_server),
                    "--out-dir", str(root / "out-missing-summary"),
                    "--record-receipt",
                ],
                cwd=repo,
                env=dict(env, FAKE_EMU_SKIP_SUMMARY="1"),
                check=False,
            )
            self.assertNotEqual(r_missing_summary.returncode, 0, "runner must reject missing smoke-summary.json")
            self.assertIn("Missing smoke-summary.json", r_missing_summary.stderr)
            self.assertFalse((receipts / f"{sha}.json").exists())

            # Clear wrapper log before legitimate positive run assertions
            wrapper_log.write_text("", encoding="utf-8")

            # Single slot -> PARTIAL (with real sdk_int=23)
            r1 = run_cmd(
                [
                    "bash", "scripts/verify-android-kvm-matrix.sh",
                    "--slot", "api23:eink",
                    "--apk-dir", str(apk_dir),
                    "--server-bin", str(fake_server),
                    "--out-dir", str(root / "out1"),
                    "--record-receipt",
                ],
                cwd=repo,
                env=env,
                check=False,
            )
            self.assertEqual(r1.returncode, 0, r1.stdout + r1.stderr)
            rec1 = json.loads((receipts / f"{sha}.json").read_text(encoding="utf-8"))
            self.assertEqual(rec1["gates"]["android_kvm_smoke"]["status"], "PARTIAL")
            self.assertEqual(rec1["gates"]["android_kvm_smoke"]["metrics"]["slots"], ["api23:eink"])
            self.assertEqual(rec1["gates"]["android_kvm_smoke"]["metrics"]["slot_details"]["api23:eink"]["sdk_int"], 23)
            self.assertEqual(rec1["gates"]["android_kvm_smoke"]["metrics"]["slot_details"]["api23:eink"]["flavor"], "eink")

            # All slots -> PASS
            r_all = run_cmd(
                [
                    "bash", "scripts/verify-android-kvm-matrix.sh",
                    "--slot", "all",
                    "--apk-dir", str(apk_dir),
                    "--server-bin", str(fake_server),
                    "--out-dir", str(root / "out-all"),
                    "--record-receipt",
                ],
                cwd=repo,
                env=env,
                check=False,
            )
            self.assertEqual(r_all.returncode, 0, r_all.stdout + r_all.stderr)
            ok, _, _, _, reasons, _ = gate_attestation.verify_receipts(receipts, sha, ["android_kvm_smoke"], repo=repo)
            self.assertTrue(ok, reasons)
            w_lines = wrapper_log.read_text(encoding="utf-8").splitlines()
            self.assertEqual(w_lines, ["api=23", "api=23", "api=34", "api=34"])


class HeavyVerifyRunnersAndMultiTrackTests(unittest.TestCase):
    def test_heavy_verify_run_all_rejects_short_fuzz_or_dirty_worktree_on_record_receipt(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-runner-heavy-") as td:
            root = Path(td)
            repo = init_temp_repo(root)
            (repo / "scripts" / "heavy-verify").mkdir(parents=True, exist_ok=True)
            (repo / "scripts" / "lib").mkdir(parents=True, exist_ok=True)
            for runner_name in ("run-all.sh", "go_fuzz_runner.sh", "cpp_fuzz_runner.sh"):
                dst = repo / "scripts" / "heavy-verify" / runner_name
                shutil.copy2(SCRIPTS_DIR / "heavy-verify" / runner_name, dst)
                os.chmod(dst, 0o755)
            copy_gate_lib_files(repo)
            run_cmd(["git", "add", "."], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "chore: heavy verify script"], cwd=repo)

            # --fuzz-seconds 30 with --record-receipt MUST fail upfront
            r_short = run_cmd(
                ["bash", "scripts/heavy-verify/run-all.sh", "--only-cpp-fuzz", "--fuzz-seconds", "30", "--record-receipt"],
                cwd=repo,
                check=False,
            )
            self.assertNotEqual(r_short.returncode, 0)
            self.assertIn("--fuzz-seconds must be >= 60", r_short.stderr)

            # Dirty worktree with --fuzz-seconds 60 --record-receipt MUST fail upfront
            (repo / "dirty.txt").write_text("dirty\n", encoding="utf-8")
            r_dirty = run_cmd(
                ["bash", "scripts/heavy-verify/run-all.sh", "--only-cpp-fuzz", "--fuzz-seconds", "60", "--record-receipt"],
                cwd=repo,
                check=False,
            )
            self.assertNotEqual(r_dirty.returncode, 0)
            self.assertIn("working tree is dirty", r_dirty.stderr)

    def test_heavy_verify_run_all_auto_mounts_optional_llvm_compat_libs(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-runner-compat-") as td:
            root = Path(td)
            repo = init_temp_repo(root)
            (repo / "scripts" / "heavy-verify").mkdir(parents=True, exist_ok=True)
            (repo / "scripts" / "lib").mkdir(parents=True, exist_ok=True)
            (repo / "android" / "app" / "src" / "main" / "jni" / "tests").mkdir(parents=True, exist_ok=True)
            for runner_name in ("run-all.sh", "go_fuzz_runner.sh", "cpp_fuzz_runner.sh"):
                dst = repo / "scripts" / "heavy-verify" / runner_name
                shutil.copy2(SCRIPTS_DIR / "heavy-verify" / runner_name, dst)
                os.chmod(dst, 0o755)
            copy_gate_lib_files(repo)

            # Fake clang++ that records LD_LIBRARY_PATH and emits a tiny succeeding stub fuzzer binary
            fake_bin = root / "bin"
            fake_bin.mkdir()
            ld_log = root / "ld_path.log"
            fake_clang = fake_bin / "clang++"
            fake_clang.write_text(
                "#!/usr/bin/env bash\n"
                "set -euo pipefail\n"
                f"printf '%s\\n' \"${{LD_LIBRARY_PATH:-}}\" >> {str(ld_log)!r}\n"
                "out=''\n"
                "while [[ $# -gt 0 ]]; do\n"
                "  if [[ \"$1\" == '-o' ]]; then out=\"$2\"; shift 2; else shift; fi\n"
                "done\n"
                "printf '#!/usr/bin/env bash\\nexit 0\\n' > \"$out\"\n"
                "chmod +x \"$out\"\n",
                encoding="utf-8",
            )
            os.chmod(fake_clang, 0o755)

            # 1. Compat dirs absent under fake HOME -> runs cleanly with zero error, no phantom paths injected
            fake_home_absent = root / "home-absent"
            fake_home_absent.mkdir()
            env_absent = git_env({
                "HOME": str(fake_home_absent),
                "PATH": f"{fake_bin}:{os.environ.get('PATH', '/usr/bin:/bin')}",
                "LD_LIBRARY_PATH": "/existing/lib",
            })
            r_abs = run_cmd(
                [
                    "bash", "scripts/heavy-verify/run-all.sh",
                    "--only-cpp-fuzz", "--fuzz-seconds", "1", "--no-receipt",
                    "--out-dir", str(root / "out-absent"),
                ],
                cwd=repo,
                env=env_absent,
                check=False,
            )
            self.assertEqual(r_abs.returncode, 0, r_abs.stdout + r_abs.stderr)
            self.assertEqual(ld_log.read_text(encoding="utf-8").splitlines()[0], "/existing/lib")

            # 2. Compat dirs present under fake HOME -> prepended once (deduplicated) ahead of existing LD_LIBRARY_PATH
            ld_log.write_text("", encoding="utf-8")
            fake_home_present = root / "home-present"
            compat_lib = fake_home_present / ".local" / "opt" / "llvm-18.1.8" / "compat-libs" / "lib" / "x86_64-linux-gnu"
            compat_usr = fake_home_present / ".local" / "opt" / "llvm-18.1.8" / "compat-libs" / "usr" / "lib" / "x86_64-linux-gnu"
            compat_lib.mkdir(parents=True)
            compat_usr.mkdir(parents=True)
            env_present = git_env({
                "HOME": str(fake_home_present),
                "PATH": f"{fake_bin}:{os.environ.get('PATH', '/usr/bin:/bin')}",
                "LD_LIBRARY_PATH": f"{compat_usr}:/existing/lib",
            })
            r_pres = run_cmd(
                [
                    "bash", "scripts/heavy-verify/run-all.sh",
                    "--only-cpp-fuzz", "--fuzz-seconds", "1", "--no-receipt",
                    "--out-dir", str(root / "out-present"),
                ],
                cwd=repo,
                env=env_present,
                check=False,
            )
            self.assertEqual(r_pres.returncode, 0, r_pres.stdout + r_pres.stderr)
            recorded_ld = ld_log.read_text(encoding="utf-8").splitlines()[0]
            self.assertEqual(recorded_ld, f"{compat_lib}:{compat_usr}:/existing/lib")

            # 3. aarch64-linux-gnu compat dirs present under fake HOME -> auto-mounted cleanly
            ld_log.write_text("", encoding="utf-8")
            fake_home_arm64 = root / "home-arm64"
            arm_lib = fake_home_arm64 / ".local" / "opt" / "llvm-18.1.8" / "compat-libs" / "lib" / "aarch64-linux-gnu"
            arm_usr = fake_home_arm64 / ".local" / "opt" / "llvm-18.1.8" / "compat-libs" / "usr" / "lib" / "aarch64-linux-gnu"
            arm_lib.mkdir(parents=True)
            arm_usr.mkdir(parents=True)
            env_arm64 = git_env({
                "HOME": str(fake_home_arm64),
                "PATH": f"{fake_bin}:{os.environ.get('PATH', '/usr/bin:/bin')}",
                "LD_LIBRARY_PATH": "/existing/lib",
            })
            r_arm64 = run_cmd(
                [
                    "bash", "scripts/heavy-verify/run-all.sh",
                    "--only-cpp-fuzz", "--fuzz-seconds", "1", "--no-receipt",
                    "--out-dir", str(root / "out-arm64"),
                ],
                cwd=repo,
                env=env_arm64,
                check=False,
            )
            self.assertEqual(r_arm64.returncode, 0, r_arm64.stdout + r_arm64.stderr)
            recorded_arm_ld = ld_log.read_text(encoding="utf-8").splitlines()[0]
            self.assertEqual(recorded_arm_ld, f"{arm_lib}:{arm_usr}:/existing/lib")

    def test_heavy_verify_runners_syntax_cli_validation_and_fail_fast_json(self) -> None:
        hv_dir = SCRIPTS_DIR / "heavy-verify"
        run_all = hv_dir / "run-all.sh"
        go_runner = hv_dir / "go_fuzz_runner.sh"
        cpp_runner = hv_dir / "cpp_fuzz_runner.sh"

        # 1. bash -n syntax check + executable bit + --help on all 3 scripts
        for script in (run_all, go_runner, cpp_runner):
            with self.subTest(script=script.name):
                self.assertTrue(script.is_file(), f"missing {script}")
                self.assertTrue(os.access(script, os.X_OK), f"{script} must be executable")
                syn = run_cmd(["bash", "-n", str(script)], cwd=REPO_ROOT, check=False)
                self.assertEqual(syn.returncode, 0, syn.stderr)
                hlp = run_cmd(["bash", str(script), "--help"], cwd=REPO_ROOT, check=False)
                self.assertEqual(hlp.returncode, 0, hlp.stderr)

        # 2. Invalid --packages / --go-fuzz-packages exit 2
        for bad_args in (
            [str(go_runner), "--packages", "bogus"],
            [str(go_runner), "--packages", ""],
            [str(go_runner), "--packages", "archive,"],
            [str(go_runner), "--packages", "archive,,kobo"],
            [str(run_all), "--go-fuzz-packages", "bogus"],
            [str(run_all), "--go-fuzz-packages", ""],
            [str(run_all), "--go-fuzz-packages", "archive,"],
            [str(run_all), "--go-fuzz-packages", "archive", "--skip-go-fuzz"],
            [str(run_all), "--go-fuzz-packages", "archive", "--only-cpp-fuzz"],
        ):
            with self.subTest(bad_args=bad_args):
                res = run_cmd(["bash", *bad_args], cwd=REPO_ROOT, check=False)
                self.assertEqual(res.returncode, 2, f"expected exit 2 for {bad_args}, got {res.returncode}: {res.stderr}")

        # 3. Synthetic offline smoke: run-all.sh with --fail-fast when clang++ is absent
        #    MUST still write heavy-verify.json with passedStages/failedStages/skippedStages/abortedByFailFast!
        with tempfile.TemporaryDirectory(prefix="ma-v33-hv-smoke-") as td:
            root = Path(td)
            no_clang_bin = root / "bin"
            no_clang_bin.mkdir()
            for tool in ("bash", "sh", "env", "python3", "git", "mktemp", "mkdir", "rm", "cp", "cat", "date", "tr", "tee", "dirname", "ls", "find", "wc"):
                found = shutil.which(tool)
                if found:
                    os.symlink(found, no_clang_bin / tool)

            out_ff = root / "out-failfast"
            env_noclang = git_env({"PATH": str(no_clang_bin)})
            res_ff = run_cmd(
                [
                    "bash",
                    str(run_all),
                    "--out-dir",
                    str(out_ff),
                    "--skip-go-fuzz",
                    "--no-receipt",
                    "--fail-fast",
                ],
                cwd=REPO_ROOT,
                env=env_noclang,
                check=False,
            )
            self.assertEqual(res_ff.returncode, 1, res_ff.stdout + res_ff.stderr)
            hv_json = out_ff / "heavy-verify.json"
            self.assertTrue(hv_json.is_file(), "heavy-verify.json must be written even after --fail-fast")
            summary = json.loads(hv_json.read_text(encoding="utf-8"))
            self.assertFalse(summary["passed"])
            self.assertTrue(summary["abortedByFailFast"])
            self.assertEqual(summary["passedStages"], [])
            self.assertEqual(summary["failedStages"], ["cpp-fuzz"])
            self.assertEqual(
                summary["skippedStages"],
                [*gate_attestation.GCP_GO_FUZZ_SUBSTAGES, "soak", "resource-matrix", "docker", "apk"],
            )
            # Confirm soak/resource-matrix/docker/apk recorded skipped due to --fail-fast
            stage_map = {st["stage"]: st for st in summary["stages"]}
            for later in ("soak", "resource-matrix", "docker", "apk"):
                self.assertEqual(stage_map[later]["status"], "SKIPPED")
                self.assertIn("--fail-fast", stage_map[later]["detail"])

            # 4. All-skipped smoke exits 0 and populates all 11 canonical stages in skippedStages
            out_skip = root / "out-allskip"
            res_skip = run_cmd(
                [
                    "bash",
                    str(run_all),
                    "--out-dir",
                    str(out_skip),
                    "--skip-fuzz",
                    "--skip-soak",
                    "--skip-resource-matrix",
                    "--skip-docker",
                    "--skip-apk",
                    "--no-receipt",
                ],
                cwd=REPO_ROOT,
                env=env_noclang,
                check=False,
            )
            self.assertEqual(res_skip.returncode, 0, res_skip.stdout + res_skip.stderr)
            s_skip = json.loads((out_skip / "heavy-verify.json").read_text(encoding="utf-8"))
            self.assertTrue(s_skip["passed"])
            self.assertFalse(s_skip["abortedByFailFast"])
            self.assertEqual(s_skip["passedStages"], [])
            self.assertEqual(s_skip["failedStages"], [])
            self.assertEqual(s_skip["skippedStages"], list(gate_attestation.GCP_STAGE_ORDER))

            # 5. Synthetic go_fuzz_runner.sh --packages + --fail-fast + CoordinateFuzzing shutdown-race guard smoke
            fake_go_bin = root / "fake-go-bin"
            fake_go_bin.mkdir()
            for tool in ("bash", "sh", "env", "python3", "git", "mktemp", "mkdir", "rm", "cp", "cat", "date", "tr", "tee", "dirname", "ls", "rmdir"):
                found = shutil.which(tool)
                if found:
                    os.symlink(found, fake_go_bin / tool)
            fake_go = fake_go_bin / "go"
            fake_go.write_text(
                "#!/usr/bin/env bash\n"
                "case \"$*\" in\n"
                "  *FuzzLessProperties*)\n"
                "    echo 'fuzz: elapsed: 2s, execs: 100'\n"
                "    echo '--- FAIL: FuzzLessProperties (2.01s)'\n"
                "    echo '    context deadline exceeded'\n"
                "    echo 'FAIL'\n"
                "    exit 1\n"
                "    ;;\n"
                "  *FuzzKoboSyncTokenAndRoutes*)\n"
                "    echo 'panic: synthetic kobo crash'\n"
                "    exit 1\n"
                "    ;;\n"
                "  *)\n"
                "    echo 'PASS'\n"
                "    exit 0\n"
                "    ;;\n"
                "esac\n",
                encoding="utf-8",
            )
            os.chmod(fake_go, 0o755)
            out_gofuzz = root / "out-gofuzz"
            tsv_gofuzz = root / "go-fuzz.tsv"
            res_gf = run_cmd(
                [
                    "bash",
                    str(go_runner),
                    "--repo-root",
                    str(REPO_ROOT),
                    "--out-dir",
                    str(out_gofuzz),
                    "--results-tsv",
                    str(tsv_gofuzz),
                    "--packages",
                    "natsort,kobo,cjk",
                    "--fuzz-seconds",
                    "2",
                    "--fail-fast",
                ],
                cwd=REPO_ROOT,
                env=git_env({"PATH": str(fake_go_bin)}),
                check=False,
            )
            self.assertEqual(res_gf.returncode, 1, res_gf.stdout + res_gf.stderr)
            rows = {}
            for ln in tsv_gofuzz.read_text(encoding="utf-8").splitlines():
                st_name, st_val, _dur, st_det = ln.split("\t", 3)
                rows[st_name] = (st_val, st_det)
            # natsort passed (shutdown-race guard tolerated bare context deadline exceeded after >=2s)
            self.assertEqual(rows["go-fuzz:natsort"][0], "PASS")
            # kobo failed on real panic
            self.assertEqual(rows["go-fuzz:kobo"][0], "FAIL")
            # cjk was selected but skipped due to --fail-fast
            self.assertEqual(rows["go-fuzz:cjk"][0], "SKIPPED")
            self.assertIn("--fail-fast", rows["go-fuzz:cjk"][1])
            # unselected packages skipped by --packages
            for unsel in ("go-fuzz:archive", "go-fuzz:extmeta", "go-fuzz:cd2watch"):
                self.assertEqual(rows[unsel][0], "SKIPPED")
                self.assertIn("--packages", rows[unsel][1])

            # 6. End-to-end run-all.sh -> go_fuzz_runner.sh --fail-fast produces 1A heavy-verify.json
            out_runall_gf = root / "out-runall-gofuzz"
            res_ra_gf = run_cmd(
                [
                    "bash",
                    str(run_all),
                    "--out-dir",
                    str(out_runall_gf),
                    "--go-fuzz-packages",
                    "natsort,kobo,cjk",
                    "--fuzz-seconds",
                    "2",
                    "--skip-cpp-fuzz",
                    "--skip-soak",
                    "--skip-resource-matrix",
                    "--skip-docker",
                    "--skip-apk",
                    "--fail-fast",
                    "--no-receipt",
                ],
                cwd=REPO_ROOT,
                env=git_env({"PATH": str(fake_go_bin)}),
                check=False,
            )
            self.assertEqual(res_ra_gf.returncode, 1, res_ra_gf.stdout + res_ra_gf.stderr)
            s_ra_gf = json.loads((out_runall_gf / "heavy-verify.json").read_text(encoding="utf-8"))
            self.assertFalse(s_ra_gf["passed"])
            self.assertTrue(s_ra_gf["abortedByFailFast"])
            self.assertEqual(s_ra_gf["passedStages"], ["go-fuzz:natsort"])
            self.assertEqual(s_ra_gf["failedStages"], ["go-fuzz:kobo"])
            self.assertEqual(
                s_ra_gf["skippedStages"],
                [
                    "go-fuzz:archive",
                    "go-fuzz:extmeta",
                    "go-fuzz:cd2watch",
                    "go-fuzz:cjk",
                    "cpp-fuzz",
                    "soak",
                    "resource-matrix",
                    "docker",
                    "apk",
                ],
            )

    def test_wp34_head_non_required_fail_fuzz_seconds_guard_and_interrupted_runners(self) -> None:
        # 1. HEAD PARTIAL with a failed non-required stage MUST block verify_receipts consistently!
        with tempfile.TemporaryDirectory(prefix="ma-wp34-checks-") as td:
            root = Path(td)
            repo = init_temp_repo(root)
            receipts = root / "receipts"
            (repo / "internal" / "cjk").mkdir(parents=True)
            (repo / "internal" / "cjk" / "cjk_unicode_test.go").write_text("package cjk\n", encoding="utf-8")
            run_cmd(["git", "add", "."], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "test: cjk fuzz test"], cwd=repo)
            head_sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PARTIAL",
                {
                    "remote_exit_code": 1,
                    "cleanup_verified": True,
                    "summary_sha256": "a" * 64,
                    "fuzz_seconds": 180,
                    "passed_stages": ["go-fuzz:cjk"],
                    "failed_stages": ["docker"],
                },
                commit=head_sha,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            vr_nonreq = gate_attestation.verify_receipts_with_details(
                receipts,
                head_sha,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/cjk/cjk_unicode_test.go"],
            )
            self.assertFalse(vr_nonreq["verified"], "failed non-required stage on HEAD must block verify_receipts")
            self.assertEqual(vr_nonreq["failed_gates"], ["gcp_arm64_heavy"])
            self.assertEqual(vr_nonreq["failed_gcp_stages"], ["docker"])
            self.assertIn("head_failed_stages", vr_nonreq["invalid_reasons"]["gcp_arm64_heavy"])
            self.assertIn("docker", vr_nonreq["invalid_reasons"]["gcp_arm64_heavy"])

            # 2. fuzz_seconds >= 60 enforcement when fuzz stages passed (and legacy omission compatibility)
            bad_fuzz_metrics = {
                "remote_exit_code": 0,
                "cleanup_verified": True,
                "summary_sha256": "b" * 64,
                "fuzz_seconds": 3,
                "passed_stages": ["go-fuzz:cjk"],
                "failed_stages": [],
            }
            val_errs = gate_attestation.validate_gate_metrics(
                "gcp_arm64_heavy",
                bad_fuzz_metrics,
                status="PASS",
                changed_files=["internal/cjk/cjk_unicode_test.go"],
            )
            self.assertTrue(any("fuzz_seconds" in e for e in val_errs), val_errs)
            with self.assertRaises(gate_attestation.AttestationError):
                gate_attestation.record_attested_receipt(
                    repo,
                    "gcp_arm64_heavy",
                    "PASS",
                    bad_fuzz_metrics,
                    commit=head_sha,
                    runner="run-release-heavy-verify.sh",
                    receipts_dir=receipts,
                )
            # Raw-signed tampered receipt with fuzz_seconds=3 MUST also fail verify_receipts!
            write_raw_signed_gate(repo, receipts, head_sha, "gcp_arm64_heavy", "PASS", bad_fuzz_metrics)
            vr_bad_fsec = gate_attestation.verify_receipts_with_details(
                receipts,
                head_sha,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/cjk/cjk_unicode_test.go"],
            )
            self.assertFalse(vr_bad_fsec["verified"])
            self.assertEqual(vr_bad_fsec["failed_gates"], ["gcp_arm64_heavy"])
            self.assertIn("fuzz_seconds", vr_bad_fsec["invalid_reasons"]["gcp_arm64_heavy"])

            # fuzz_seconds=180 PASSES!
            good_fuzz_metrics = dict(bad_fuzz_metrics, fuzz_seconds=180)
            self.assertEqual(
                gate_attestation.validate_gate_metrics(
                    "gcp_arm64_heavy",
                    good_fuzz_metrics,
                    status="PASS",
                    changed_files=["internal/cjk/cjk_unicode_test.go"],
                ),
                [],
            )
            gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PASS",
                good_fuzz_metrics,
                commit=head_sha,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            vr_good_fsec = gate_attestation.verify_receipts_with_details(
                receipts,
                head_sha,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/cjk/cjk_unicode_test.go"],
            )
            self.assertTrue(vr_good_fsec["verified"], vr_good_fsec)

            # Same-commit follow-up non-fuzz stage (docker, fuzz_seconds=3) preserves prior fuzz_seconds=180!
            _, merged_nonfuzz = gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "c" * 64,
                    "fuzz_seconds": 3,
                    "passed_stages": ["docker"],
                    "failed_stages": [],
                },
                commit=head_sha,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            self.assertEqual(merged_nonfuzz["gates"]["gcp_arm64_heavy"]["metrics"]["fuzz_seconds"], 180)
            vr_merged = gate_attestation.verify_receipts_with_details(
                receipts,
                head_sha,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/cjk/cjk_unicode_test.go", "Dockerfile"],
            )
            self.assertTrue(vr_merged["verified"], vr_merged)

            # Omitting fuzz_seconds (legacy receipt) STILL passes!
            legacy_no_fsec = {
                "remote_exit_code": 0,
                "cleanup_verified": True,
                "summary_sha256": "d" * 64,
                "passed_stages": ["go-fuzz:cjk"],
                "failed_stages": [],
            }
            self.assertEqual(
                gate_attestation.validate_gate_metrics(
                    "gcp_arm64_heavy",
                    legacy_no_fsec,
                    status="PASS",
                    changed_files=["internal/cjk/cjk_unicode_test.go"],
                ),
                [],
            )

        # 3. Interrupted go_fuzz_runner.sh / cpp_fuzz_runner.sh (OOM/SIGKILL/set-e abort without TSV row)
        #    MUST populate non-empty failedStages in heavy-verify.json!
        with tempfile.TemporaryDirectory(prefix="ma-wp34-interrupted-") as td:
            root = Path(td)
            fake_repo = init_temp_repo(root)
            hv = fake_repo / "scripts" / "heavy-verify"
            hv.mkdir(parents=True)
            shutil.copy2(SCRIPTS_DIR / "heavy-verify" / "run-all.sh", hv / "run-all.sh")
            os.chmod(hv / "run-all.sh", 0o755)

            # Stub go_fuzz_runner.sh that writes PASS for natsort, then exits 137 (OOM) before writing kobo/cjk
            stub_go = hv / "go_fuzz_runner.sh"
            stub_go.write_text(
                "#!/usr/bin/env bash\n"
                "tsv=''\n"
                "while [[ $# -gt 0 ]]; do\n"
                "  case \"$1\" in\n"
                "    --results-tsv) tsv=\"$2\"; shift 2 ;;\n"
                "    *) shift ;;\n"
                "  esac\n"
                "done\n"
                "printf 'go-fuzz:natsort\\tPASS\\t1\\tok\\n' >> \"$tsv\"\n"
                "exit 137\n",
                encoding="utf-8",
            )
            os.chmod(stub_go, 0o755)

            # Stub cpp_fuzz_runner.sh that exits 137 without writing any TSV row
            stub_cpp = hv / "cpp_fuzz_runner.sh"
            stub_cpp.write_text("#!/usr/bin/env bash\nexit 137\n", encoding="utf-8")
            os.chmod(stub_cpp, 0o755)

            # 3a: Interrupted go_fuzz_runner.sh with --fail-fast -> kobo FAIL, cjk SKIPPED
            out_go_ff = root / "out-go-ff"
            r_go_ff = run_cmd(
                [
                    "bash", str(hv / "run-all.sh"),
                    "--out-dir", str(out_go_ff),
                    "--go-fuzz-packages", "natsort,kobo,cjk",
                    "--skip-cpp-fuzz", "--skip-soak", "--skip-resource-matrix", "--skip-docker", "--skip-apk",
                    "--fail-fast", "--no-receipt",
                ],
                cwd=fake_repo,
                check=False,
            )
            self.assertEqual(r_go_ff.returncode, 1, r_go_ff.stdout + r_go_ff.stderr)
            s_go_ff = json.loads((out_go_ff / "heavy-verify.json").read_text(encoding="utf-8"))
            self.assertFalse(s_go_ff["passed"])
            self.assertEqual(s_go_ff["passedStages"], ["go-fuzz:natsort"])
            self.assertEqual(s_go_ff["failedStages"], ["go-fuzz:kobo"])
            self.assertIn("go-fuzz:cjk", s_go_ff["skippedStages"])

            # 3b: Interrupted go_fuzz_runner.sh with --no-fail-fast -> BOTH kobo & cjk FAIL
            out_go_noff = root / "out-go-noff"
            r_go_noff = run_cmd(
                [
                    "bash", str(hv / "run-all.sh"),
                    "--out-dir", str(out_go_noff),
                    "--go-fuzz-packages", "natsort,kobo,cjk",
                    "--skip-cpp-fuzz", "--skip-soak", "--skip-resource-matrix", "--skip-docker", "--skip-apk",
                    "--no-fail-fast", "--no-receipt",
                ],
                cwd=fake_repo,
                check=False,
            )
            self.assertEqual(r_go_noff.returncode, 1, r_go_noff.stdout + r_go_noff.stderr)
            s_go_noff = json.loads((out_go_noff / "heavy-verify.json").read_text(encoding="utf-8"))
            self.assertFalse(s_go_noff["passed"])
            self.assertEqual(s_go_noff["passedStages"], ["go-fuzz:natsort"])
            self.assertEqual(s_go_noff["failedStages"], ["go-fuzz:kobo", "go-fuzz:cjk"])

            # 3c: Interrupted cpp_fuzz_runner.sh -> cpp-fuzz FAIL with runner rc detail
            out_cpp_int = root / "out-cpp-int"
            r_cpp_int = run_cmd(
                [
                    "bash", str(hv / "run-all.sh"),
                    "--out-dir", str(out_cpp_int),
                    "--skip-go-fuzz", "--skip-soak", "--skip-resource-matrix", "--skip-docker", "--skip-apk",
                    "--fail-fast", "--no-receipt",
                ],
                cwd=fake_repo,
                check=False,
            )
            self.assertEqual(r_cpp_int.returncode, 1, r_cpp_int.stdout + r_cpp_int.stderr)
            s_cpp_int = json.loads((out_cpp_int / "heavy-verify.json").read_text(encoding="utf-8"))
            self.assertFalse(s_cpp_int["passed"])
            self.assertEqual(s_cpp_int["failedStages"], ["cpp-fuzz"])
            cpp_row = next(st for st in s_cpp_int["stages"] if st["stage"] == "cpp-fuzz")
            self.assertIn("rc=137", cpp_row["detail"])

    def test_wp2_matrix_eleven_stage_routing_legacy_10stage_compat_canary_multitrack_and_race_lock(self) -> None:
        # 1. Verify exact 11-stage GCP_STAGE_ORDER positioning
        self.assertEqual(len(gate_attestation.GCP_STAGE_ORDER), 11)
        soak_idx = gate_attestation.GCP_STAGE_ORDER.index("soak")
        rm_idx = gate_attestation.GCP_STAGE_ORDER.index("resource-matrix")
        docker_idx = gate_attestation.GCP_STAGE_ORDER.index("docker")
        self.assertEqual(rm_idx, soak_idx + 1)
        self.assertEqual(docker_idx, rm_idx + 1)

        # 2. Verify resource-matrix positive triggers vs zero-trigger exclusions
        rm_positive = [
            "cmd/server/main.go",
            "cmd/perfseed/main.go",
            "internal/app/app.go",
            "internal/database/store.go",
            "internal/bangumi/archive_index.go",
            "internal/extmeta/index.go",
            "internal/cache/cache.go",
            "internal/archive/zip.go",
            "internal/thumbnail/service.go",
            "internal/cjk/cjk.go",
            "internal/httpserver/low_bandwidth.go",
            "internal/httpserver/auth_middleware.go",
            "internal/httpserver/maintenance_gate.go",
            "go.mod",
            "go.sum",
            "scripts/heavy-verify/resource_matrix_runner.py",
            "scripts/heavy-verify/run-all.sh",
        ]
        for rel in rm_positive:
            stages, _ = gate_attestation.compute_required_gcp_stages([rel])
            self.assertIn("resource-matrix", stages, f"{rel} must trigger resource-matrix (got {stages})")

        rm_negative = [
            "docs/GUIDE.md",
            "README.md",
            "internal/httpserver/static/ui/src/00-core.js",
            "internal/httpserver/static/ui/app.css",
            "android/app/src/main/App.kt",
            "web/reader/host/BubbleHost.ts",
            "internal/kobo/service.go",
            "internal/httpserver/kobo.go",
            "internal/scanner/manager.go",
            "internal/database/store_test.go",
            "internal/buildinfo/buildinfo.go",
            "internal/testutil/helper.go",
            "internal/testsqlplan/analyzer.go",
            "internal/perfbench/bench.go",
        ]
        for rel in rm_negative:
            stages, _ = gate_attestation.compute_required_gcp_stages([rel])
            self.assertNotIn("resource-matrix", stages, f"{rel} must NOT trigger resource-matrix (got {stages})")

        # 3. Historical 10-stage ancestor receipt compatibility (no schema error; inherits old 10 stages, leaves resource-matrix uncovered)
        with tempfile.TemporaryDirectory(prefix="ma-wp2-legacy10-") as td:
            root = Path(td)
            repo = init_temp_repo(root)
            receipts = root / "receipts"
            base_sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            (repo / "internal" / "database").mkdir(parents=True)
            (repo / "internal" / "database" / "store.go").write_text("package database\n", encoding="utf-8")
            (repo / "android" / "app" / "src" / "main").mkdir(parents=True)
            (repo / "android" / "app" / "src" / "main" / "App.kt").write_text("class App\n", encoding="utf-8")
            run_cmd(["git", "add", "."], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "feat: db + android"], cwd=repo)
            anc10 = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            # Write a pre-WP2 10-stage explicit receipt (missing "resource-matrix" in passed/failed/skipped)
            write_raw_signed_gate(
                repo,
                receipts,
                anc10,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "e" * 64,
                    "fuzz_seconds": 180,
                    "passed_stages": ["go-fuzz:kobo", "soak", "docker", "apk"],
                    "failed_stages": [],
                    "skipped_stages": [
                        "go-fuzz:archive", "go-fuzz:extmeta", "go-fuzz:natsort",
                        "go-fuzz:cd2watch", "go-fuzz:cjk", "cpp-fuzz",
                    ],
                },
            )
            (repo / "docs").mkdir(parents=True)
            (repo / "docs" / "note.md").write_text("# doc\n", encoding="utf-8")
            run_cmd(["git", "add", "."], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "docs: follow-up"], cwd=repo)
            head_sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            # When changed_files require resource-matrix -> inherits old 4 stages cleanly, ONLY resource-matrix missing!
            vr_rm = gate_attestation.verify_receipts_with_details(
                receipts,
                head_sha,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/database/store.go", "android/app/src/main/App.kt", "docs/note.md"],
                base_ref=base_sha,
            )
            self.assertFalse(vr_rm["verified"])
            self.assertEqual(vr_rm["failed_gates"], [])
            self.assertEqual(vr_rm["missing_gates"], ["gcp_arm64_heavy"])
            self.assertEqual(vr_rm["missing_gcp_stages"], ["resource-matrix"])
            self.assertEqual(
                vr_rm["inherited_gcp_stages"],
                {"go-fuzz:kobo": anc10, "soak": anc10, "docker": anc10, "apk": anc10},
            )

            # When changed_files do NOT require resource-matrix (only android) -> PASSES via 10-stage ancestor!
            vr_apk = gate_attestation.verify_receipts_with_details(
                receipts,
                head_sha,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["android/app/src/main/App.kt", "docs/note.md"],
                base_ref=base_sha,
            )
            self.assertTrue(vr_apk["verified"], vr_apk)
            self.assertEqual(vr_apk["inherited_gcp_stages"], {"apk": anc10})

            # 4. local_real_upgrade_canary multi-track metrics validation (backward compatible with legacy receipts)
            # 4a. Legacy canary receipt omitting tracks_* fields STILL passes
            self.assertEqual(
                gate_attestation.validate_gate_metrics("local_real_upgrade_canary", valid_canary_metrics()),
                [],
            )
            # 4b. Full dual-track live receipt passes
            dual_ok = valid_canary_metrics(
                live_25600_upgraded=True,
                tracks_executed=["adjacent", "cross_era_v470"],
                historical_backup_tracks_passed=True,
                tracks_detail={
                    "adjacent": {"passed": True, "upgrade_ms": 1200},
                    "cross_era_v470": {"passed": True, "upgrade_ms": 4800},
                },
            )
            self.assertEqual(
                gate_attestation.validate_gate_metrics("local_real_upgrade_canary", dual_ok),
                [],
            )
            # 4c. Single-track non-live dev mode passes with ["adjacent"]
            single_dev = valid_canary_metrics(
                live_25600_upgraded=False,
                single_track_mode=True,
                tracks_executed=["adjacent"],
                historical_backup_tracks_passed=True,
            )
            self.assertEqual(
                gate_attestation.validate_gate_metrics("local_real_upgrade_canary", single_dev),
                [],
            )
            # 4d. Reject invalid multi-track combinations
            for bad_mt in (
                {"tracks_executed": ["adjacent", "cross_era_v470"], "historical_backup_tracks_passed": False},
                {"tracks_executed": ["adjacent", "cross_era_v470"]},
                {"historical_backup_tracks_passed": True},
                {"tracks_executed": ["adjacent"], "historical_backup_tracks_passed": True},
                {"tracks_executed": ["cross_era_v470"], "historical_backup_tracks_passed": True},
                # Cannot bypass dual-track with single_track_mode=True when live_25600_upgraded=True!
                {
                    "live_25600_upgraded": True,
                    "single_track_mode": True,
                    "tracks_executed": ["adjacent"],
                    "historical_backup_tracks_passed": True,
                },
                {
                    "tracks_executed": ["adjacent", "cross_era_v470"],
                    "historical_backup_tracks_passed": True,
                    "tracks_detail": "not-a-dict",
                },
                {
                    "tracks_executed": ["adjacent", "cross_era_v470"],
                    "historical_backup_tracks_passed": True,
                    "tracks_detail": {"adjacent": {"passed": False}},
                },
                # tracks_detail entry missing "passed" key must be rejected!
                {
                    "tracks_executed": ["adjacent", "cross_era_v470"],
                    "historical_backup_tracks_passed": True,
                    "tracks_detail": {
                        "adjacent": {"upgrade_ms": 1200},
                        "cross_era_v470": {"passed": True},
                    },
                },
                # tracks_detail alone without tracks_executed / historical_backup_tracks_passed must be rejected!
                {
                    "tracks_detail": {
                        "adjacent": {"passed": True},
                        "cross_era_v470": {"passed": True},
                    },
                },
            ):
                errs = gate_attestation.validate_gate_metrics(
                    "local_real_upgrade_canary", valid_canary_metrics(**bad_mt)
                )
                self.assertTrue(errs, f"expected multi-track rejection for {bad_mt}")

        # 5. scripts/go-test-race.sh ma-heavy-lock auto-wrap & anti-recursion guard
        with tempfile.TemporaryDirectory(prefix="ma-wp2-racelock-") as td:
            root = Path(td)
            stub_bin = root / "bin"
            stub_bin.mkdir()
            for tool in ("bash", "sh", "env", "git", "date", "tr", "dirname"):
                found = shutil.which(tool)
                if found:
                    os.symlink(found, stub_bin / tool)

            lock_log = root / "lock-invocations.txt"
            go_log = root / "go-invocations.txt"

            # Stub ma-heavy-lock that records invocation (including whether MA_HEAVY_LOCK_HELD was leaked)
            # and deliberately does NOT set MA_HEAVY_LOCK_HELD=1 to prove internal anti-recursion works!
            stub_lock = stub_bin / "ma-heavy-lock"
            stub_lock.write_text(
                "#!/usr/bin/env bash\n"
                f"printf 'HELD=%s ARGS=%s\\n' \"${{MA_HEAVY_LOCK_HELD:-unset}}\" \"$*\" >> {str(lock_log)!r}\n"
                "while [[ $# -gt 0 ]]; do\n"
                "  if [[ \"$1\" == \"--\" ]]; then shift; break; fi\n"
                "  shift\n"
                "done\n"
                "exec \"$@\"\n",
                encoding="utf-8",
            )
            os.chmod(stub_lock, 0o755)

            stub_go = stub_bin / "go"
            stub_go.write_text(
                "#!/usr/bin/env bash\n"
                f"printf '%s\\n' \"$*\" >> {str(go_log)!r}\n"
                "if [[ \"$1\" == \"list\" ]]; then\n"
                "  echo 'example.test/pkg/a'\n"
                "  exit 0\n"
                "fi\n"
                "exit 0\n",
                encoding="utf-8",
            )
            os.chmod(stub_go, 0o755)

            race_script = SCRIPTS_DIR / "go-test-race.sh"

            # 5a. When ma-heavy-lock is on PATH and MA_HEAVY_LOCK_HELD is unset -> wraps ONCE without recursion!
            res_wrap = run_cmd(
                ["bash", str(race_script), "--no-receipt", "./example"],
                cwd=REPO_ROOT,
                env=git_env({"PATH": str(stub_bin)}),
                check=False,
            )
            self.assertEqual(res_wrap.returncode, 0, res_wrap.stdout + res_wrap.stderr)
            lock_lines = lock_log.read_text(encoding="utf-8").splitlines()
            self.assertEqual(len(lock_lines), 1, f"expected exactly 1 lock invocation, got {lock_lines}")
            self.assertIn("HELD=unset", lock_lines[0])
            self.assertIn("--label go-test-race --", lock_lines[0])

            # 5b. When MA_HEAVY_LOCK_HELD=1 -> skips lock completely!
            lock_log.unlink()
            res_held = run_cmd(
                ["bash", str(race_script), "--no-receipt", "./example"],
                cwd=REPO_ROOT,
                env=git_env({"PATH": str(stub_bin), "MA_HEAVY_LOCK_HELD": "1"}),
                check=False,
            )
            self.assertEqual(res_held.returncode, 0, res_held.stdout + res_held.stderr)
            self.assertFalse(lock_log.exists(), "lock must not be invoked when MA_HEAVY_LOCK_HELD=1")

            # 5c. Without ma-heavy-lock on PATH (CI environment) -> runs directly with exit 0!
            stub_lock.unlink()
            res_ci = run_cmd(
                ["bash", str(race_script), "--no-receipt", "./example"],
                cwd=REPO_ROOT,
                env=git_env({"PATH": str(stub_bin)}),
                check=False,
            )
            self.assertEqual(res_ci.returncode, 0, res_ci.stdout + res_ci.stderr)


if __name__ == "__main__":
    unittest.main()
