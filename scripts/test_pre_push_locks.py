"""Real-Git E2E tests for scripts/git-hooks/pre-push Lock 0, Layer 1, Layer 2, and DECISIONS."""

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
LIB_DIR = REPO_ROOT / "scripts" / "lib"
HELPERS_DIR = REPO_ROOT / "scripts" / "helpers"
for _p in (LIB_DIR, HELPERS_DIR):
    if str(_p) not in sys.path:
        sys.path.insert(0, str(_p))

import gate_attestation  # noqa: E402
from gate_test_fixtures import (  # noqa: E402
    SCRIPTS_DIR,
    git_env,
    mock_github_runs_json,
    run_cmd,
    setup_pre_push_clone_with_hook,
    valid_canary_metrics,
    valid_fast_ci_metrics,
    valid_go_race_metrics,
    valid_real_bubble_partial_metrics,
)


class PrePushHookE2ETests(unittest.TestCase):
    def test_pre_push_layer1_hard_blocks_secrets_even_with_waiver_and_layer2_enforces_tags(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-prepush-e2e-") as td:
            root = Path(td)
            _, clone, receipts, denylist = setup_pre_push_clone_with_hook(root)
            base_env = git_env({
                "MA_GATE_RECEIPTS_DIR": str(receipts),
                "MA_PRIVACY_DENYLIST_FILE": str(denylist),
            })

            # 1. Layer 1: branch push with secret MUST fail even if waiver env vars are set!
            run_cmd(["git", "checkout", "-q", "-b", "feat/leak-branch"], cwd=clone)
            fake_hf = "hf_" + "Q1w2E3r4T5y6U7i8O9p0A1s2"
            (clone / "leak.txt").write_text(f"secret={fake_hf}\n", encoding="utf-8")
            run_cmd(["git", "add", "leak.txt"], cwd=clone)
            run_cmd(["git", "commit", "-q", "-m", "feat: oops secret"], cwd=clone)
            # Even after deleting the file in a follow-up commit, history still contains it!
            run_cmd(["git", "rm", "-q", "leak.txt"], cwd=clone)
            run_cmd(["git", "commit", "-q", "-m", "chore: delete oops file"], cwd=clone)

            waiver_env = dict(
                base_env,
                MA_GATE_WAIVER_APPROVED_BY_USER="1",
                MA_GATE_WAIVER_REASON="Attempt to bypass layer 1 must never succeed",
            )
            leak_push = run_cmd(["git", "push", "origin", "feat/leak-branch"], cwd=clone, env=waiver_env, check=False)
            self.assertNotEqual(leak_push.returncode, 0, "Layer 1 MUST hard-block secret pushes even with waiver!")
            self.assertIn("LAYER 1", leak_push.stderr)
            self.assertFalse((receipts / "waiver-audit.jsonl").exists())

            # 2. Clean dev branch touching Go code pushes cleanly without Layer 2 receipts
            run_cmd(["git", "checkout", "-q", "main"], cwd=clone)
            run_cmd(["git", "checkout", "-q", "-b", "feat/clean-work"], cwd=clone)
            (clone / "internal" / "natsort").mkdir(parents=True, exist_ok=True)
            (clone / "internal" / "natsort" / "cmp.go").write_text("package natsort\n", encoding="utf-8")
            run_cmd(["git", "add", "internal/natsort/cmp.go"], cwd=clone)
            run_cmd(["git", "commit", "-q", "-m", "feat: clean natsort"], cwd=clone)

            branch_push = run_cmd(["git", "push", "origin", "feat/clean-work"], cwd=clone, env=base_env, check=False)
            self.assertEqual(branch_push.returncode, 0, branch_push.stderr)

            # Fast-forward main and push main FIRST before tagging v9.9.9
            run_cmd(["git", "checkout", "-q", "main"], cwd=clone)
            run_cmd(["git", "merge", "-q", "--ff-only", "feat/clean-work"], cwd=clone)
            run_cmd(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)

            # 3. Formal release tag v9.9.9 without receipts -> HARD BLOCKED by Layer 2
            run_cmd(["git", "tag", "v9.9.9"], cwd=clone)
            tag_sha = run_cmd(["git", "rev-parse", "v9.9.9^{commit}"], cwd=clone).stdout.strip()
            tag9_env = dict(base_env, MA_PREPUSH_GITHUB_RUNS_JSON=mock_github_runs_json(tag_sha))
            blocked_tag = run_cmd(["git", "push", "origin", "v9.9.9"], cwd=clone, env=tag9_env, check=False)
            self.assertNotEqual(blocked_tag.returncode, 0, "Missing receipts MUST block formal v9.9.9 tag push!")
            self.assertIn("LAYER 2", blocked_tag.stderr)
            self.assertIn("go_race", blocked_tag.stderr)

            # 3b. Too-short waiver reason (< 8 chars) & multi-line newline padding bypass MUST STILL BE BLOCKED!
            for bad_reason in ("   too   ", "\n\n\n\n\n\n\n\nx", " \t\n  ok  \n\t "):
                short_waiver_env = dict(
                    tag9_env,
                    MA_GATE_WAIVER_APPROVED_BY_USER="1",
                    MA_GATE_WAIVER_REASON=bad_reason,
                )
                blocked_short = run_cmd(["git", "push", "origin", "v9.9.9"], cwd=clone, env=short_waiver_env, check=False)
                self.assertNotEqual(blocked_short.returncode, 0, f"waiver reason {bad_reason!r} must be blocked")

            # 4. Attest required Schema v2 receipts (fast_ci + go_race + gcp_arm64_heavy[go-fuzz,soak,docker] + canary) -> v9.9.9 PASSES!
            gate_attestation.record_attested_receipt(
                clone, "fast_ci", "PASS", valid_fast_ci_metrics(), commit=tag_sha, runner="scripts/verify-fast-ci.sh", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone, "go_race", "PASS", valid_go_race_metrics(packages_passed=1), commit=tag_sha, runner="scripts/go-test-race.sh", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "a" * 64,
                    "skipped_stages": ["cpp-fuzz", "apk"],
                },
                commit=tag_sha,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            gate_attestation.record_attested_receipt(
                clone, "local_real_upgrade_canary", "PASS", valid_canary_metrics(), commit=tag_sha, runner="verify-local-upgrade-canary", receipts_dir=receipts
            )
            ok_tag = run_cmd(["git", "push", "origin", "v9.9.9"], cwd=clone, env=tag9_env, check=False)
            self.assertEqual(ok_tag.returncode, 0, ok_tag.stderr)
            self.assertIn("LAYER 2", ok_tag.stderr)

            # 5. New commit on main -> push main FIRST, then formal tag v9.9.10 with valid 2A human waiver -> ALLOWED + audit logged!
            (clone / "internal" / "database").mkdir(parents=True, exist_ok=True)
            (clone / "internal" / "database" / "patch.go").write_text("package database\n", encoding="utf-8")
            run_cmd(["git", "add", "internal/database/patch.go"], cwd=clone)
            run_cmd(["git", "commit", "-q", "-m", "fix: hotfix db"], cwd=clone)
            run_cmd(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)
            run_cmd(["git", "tag", "v9.9.10"], cwd=clone)
            tag10_sha = run_cmd(["git", "rev-parse", "v9.9.10^{commit}"], cwd=clone).stdout.strip()

            approved_env = dict(
                base_env,
                MA_PREPUSH_GITHUB_RUNS_JSON=mock_github_runs_json(tag10_sha),
                MA_GATE_WAIVER_APPROVED_BY_USER="1",
                MA_GATE_WAIVER_REASON="Emergency\n  hotfix\texplicitly approved by maintainer",
            )
            waived_push = run_cmd(["git", "push", "origin", "v9.9.10"], cwd=clone, env=approved_env, check=False)
            self.assertEqual(waived_push.returncode, 0, waived_push.stderr)
            self.assertIn("2A HUMAN-APPROVED GATE WAIVER ACTIVE", waived_push.stderr)

            audit_path = receipts / "waiver-audit.jsonl"
            self.assertTrue(audit_path.is_file())
            self.assertEqual(stat.S_IMODE(audit_path.stat().st_mode), 0o600)
            lines = [line for line in audit_path.read_text(encoding="utf-8").splitlines() if line.strip()]
            self.assertEqual(len(lines), 1)
            entry = json.loads(lines[0])
            self.assertTrue(entry["timestamp_cst"].endswith("+08:00"), entry["timestamp_cst"])
            self.assertEqual(entry["tag"], "v9.9.10")
            self.assertEqual(entry["commit_sha"], tag10_sha)
            self.assertEqual(
                entry["skipped_gates"],
                ["fast_ci", "go_race", "gcp_arm64_heavy", "local_real_upgrade_canary"],
            )
            self.assertEqual(entry["reason"], "Emergency hotfix explicitly approved by maintainer")

    def test_pre_push_lock_2_3_enforces_changelog_draft_and_blocks_real_bubble_partial_until_signed(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-prepush-o2c-o4-") as td:
            root = Path(td)
            _, clone, receipts, denylist = setup_pre_push_clone_with_hook(root)
            base_env = git_env({
                "MA_GATE_RECEIPTS_DIR": str(receipts),
                "MA_PRIVACY_DENYLIST_FILE": str(denylist),
            })

            # Create a sibling MangaAlpha-docs repo with a passing check_drift.py
            docs_repo = root / "MangaAlpha-docs"
            drift_py = docs_repo / "tools" / "docs-capture" / "check_drift.py"
            drift_py.parent.mkdir(parents=True, exist_ok=True)
            drift_py.write_text("import sys\nsys.exit(0)\n", encoding="utf-8")

            # Commit a bubble host file so real_bubble_5a (+ web_e2e_dual, android_kvm_smoke) is required!
            (clone / "web" / "reader" / "host").mkdir(parents=True, exist_ok=True)
            (clone / "web" / "reader" / "host" / "BubbleGuardDemo.ts").write_text("export const ok = 1;\n", encoding="utf-8")
            run_cmd(["git", "add", "."], cwd=clone)
            run_cmd(["git", "commit", "-q", "-m", "feat: touch bubble host"], cwd=clone)
            run_cmd(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)

            run_cmd(["git", "tag", "v9.9.9"], cwd=clone)
            run_cmd(["git", "tag", "v9.9.9-rc.1"], cwd=clone)
            tag_sha = run_cmd(["git", "rev-parse", "v9.9.9^{commit}"], cwd=clone).stdout.strip()

            # Attest all required gates EXCEPT promote real_bubble_5a (leave it PARTIAL first)
            gate_attestation.record_attested_receipt(
                clone, "fast_ci", "PASS", valid_fast_ci_metrics(), commit=tag_sha, runner="scripts/verify-fast-ci.sh", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone,
                "web_e2e_dual",
                "PASS",
                {"browsers": ["chromium", "webkit"], "suites_passed": 10, "suites_failed": 0},
                commit=tag_sha,
                runner="scripts/verify-web-e2e-dual.sh",
                receipts_dir=receipts,
            )
            for slot, api, flav in (("api23:eink", 23, "eink"), ("api34:eink", 34, "eink"), ("api34:standard", 34, "standard")):
                gate_attestation.merge_android_kvm_slot(
                    clone, slot, passed=True, slot_metrics={"sdk_int": api, "flavor": flav}, commit=tag_sha, receipts_dir=receipts
                )
            gate_attestation.record_attested_receipt(
                clone,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "b" * 64,
                    "skipped_stages": ["go-fuzz", "cpp-fuzz", "soak", "docker"],
                },
                commit=tag_sha,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            gate_attestation.record_attested_receipt(
                clone, "local_real_upgrade_canary", "PASS", valid_canary_metrics(), commit=tag_sha, runner="verify-local-upgrade-canary", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone,
                "real_bubble_5a",
                "PARTIAL",
                valid_real_bubble_partial_metrics(),
                commit=tag_sha,
                runner="scripts/verify-real-bubble-suite.sh",
                receipts_dir=receipts,
            )

            tag_env = dict(
                base_env,
                MA_PREPUSH_GITHUB_RUNS_JSON=mock_github_runs_json(tag_sha),
                DOCS_REPO_DIR=str(docs_repo),
            )
            waiver_env = dict(
                tag_env,
                MA_GATE_WAIVER_APPROVED_BY_USER="1",
                MA_GATE_WAIVER_REASON="Lock 2.3 must remain strictly non-waivable",
            )

            # O2c-1: Missing docs/changelog/v9.9.9.md -> BLOCKED by Lock 2.3 even with waiver!
            r_miss_cl = run_cmd(["git", "push", "origin", "v9.9.9"], cwd=clone, env=waiver_env, check=False)
            self.assertNotEqual(r_miss_cl.returncode, 0, "Lock 2.3 must block missing changelog/vX.Y.Z.md")
            self.assertIn("LOCK 2.3", r_miss_cl.stderr)
            self.assertIn("docs/changelog/v9.9.9.md", r_miss_cl.stderr)
            self.assertFalse((receipts / "waiver-audit.jsonl").exists())

            # O2c-2: Blank / whitespace-only docs/changelog/v9.9.9.md -> BLOCKED by Lock 2.3 even with waiver!
            cl_file = docs_repo / "docs" / "changelog" / "v9.9.9.md"
            cl_file.parent.mkdir(parents=True, exist_ok=True)
            cl_file.write_text("   \n\t\n", encoding="utf-8")
            r_blank_cl = run_cmd(["git", "push", "origin", "v9.9.9"], cwd=clone, env=waiver_env, check=False)
            self.assertNotEqual(r_blank_cl.returncode, 0, "Lock 2.3 must block blank changelog/vX.Y.Z.md")
            self.assertIn("LOCK 2.3", r_blank_cl.stderr)
            self.assertFalse((receipts / "waiver-audit.jsonl").exists())

            # O2c-3: Prerelease tag v9.9.9-rc.1 is NOT blocked for missing formal changelog/v9.9.9-rc.1.md
            r_rc = run_cmd(["git", "push", "origin", "v9.9.9-rc.1"], cwd=clone, env=tag_env, check=False)
            self.assertEqual(r_rc.returncode, 0, r_rc.stderr)

            # O2c-4: Populate non-empty changelog/v9.9.9.md -> passes Lock 2.3, then O4 blocks PARTIAL real_bubble_5a!
            cl_file.write_text("# v9.9.9\n\n- Ready draft.\n", encoding="utf-8")
            r_partial_block = run_cmd(["git", "push", "origin", "v9.9.9"], cwd=clone, env=tag_env, check=False)
            self.assertNotEqual(r_partial_block.returncode, 0, "PARTIAL real_bubble_5a receipt must block tag push")
            self.assertNotIn("LOCK 2.3", r_partial_block.stderr)
            self.assertIn("real_bubble_5a", r_partial_block.stderr)
            self.assertIn("--sign-visual-audit", r_partial_block.stderr)

            # O4: Sign visual audit report -> promotes real_bubble_5a to PASS -> tag push succeeds!
            audit_md = root / "visual-audit-v999.md"
            audit_md.write_text(
                "\n".join([
                    "# Real-Bubble Visual Audit",
                    "- `android/android_emu_sheet.png`: PASS",
                    "- `web-chromium/contact_sheet_part1.png`: PASS",
                    "- `web-webkit/contact_sheet_part1.png`: PASS",
                    "- Stage 1 (Neon/Verify): SIGNED PASS",
                    "- Stage 2 (Coordinator): APPROVED PASS",
                ]) + "\n",
                encoding="utf-8",
            )
            gate_attestation.sign_real_bubble_visual_audit(
                clone, audit_md, commit=tag_sha, receipts_dir=receipts
            )
            r_ok = run_cmd(["git", "push", "origin", "v9.9.9"], cwd=clone, env=tag_env, check=False)
            self.assertEqual(r_ok.returncode, 0, r_ok.stderr)
            self.assertIn("[PRE-PUSH PASS][LAYER 2]", r_ok.stderr)

    def test_pre_push_lock23_requires_repo_release_notes_when_dir_present(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-prepush-relnotes-") as td:
            root = Path(td)
            _, clone, receipts, denylist = setup_pre_push_clone_with_hook(root)
            base_env = os.environ.copy()
            base_env.update({
                "MA_GATE_RECEIPTS_DIR": str(receipts),
                "MA_PRIVACY_DENYLIST_FILE": str(denylist),
                "DOCS_REPO_DIR": str(root / "no-docs-repo"),
            })

            # Create docs/release-notes/ with only an older release note, missing v9.9.9.md
            rn_dir = clone / "docs" / "release-notes"
            rn_dir.mkdir(parents=True, exist_ok=True)
            (rn_dir / "v9.9.8.md").write_text("# v9.9.8\n", encoding="utf-8")
            run_cmd(["git", "add", "docs/release-notes/v9.9.8.md"], cwd=clone)
            run_cmd(["git", "commit", "-q", "-m", "docs: add older release notes"], cwd=clone)
            run_cmd(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)
            run_cmd(["git", "tag", "v9.9.9"], cwd=clone)
            sha1 = run_cmd(["git", "rev-parse", "v9.9.9^{commit}"], cwd=clone).stdout.strip()
            gate_attestation.record_attested_receipt(
                clone, "fast_ci", "PASS", valid_fast_ci_metrics(), commit=sha1, runner="scripts/verify-fast-ci.sh", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone, "go_race", "PASS", {"full_suite": True, "packages_passed": 2}, commit=sha1, runner="scripts/go-test-race.sh", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone, "local_real_upgrade_canary", "PASS", valid_canary_metrics(), commit=sha1, runner="verify-local-upgrade-canary", receipts_dir=receipts
            )
            waiver_env = dict(
                base_env,
                MA_PREPUSH_GITHUB_RUNS_JSON=mock_github_runs_json(sha1),
                MA_GATE_WAIVER_APPROVED_BY_USER="1",
                MA_GATE_WAIVER_REASON="Lock 2.3 release-notes check must remain non-waivable",
            )
            r_missing = run_cmd(["git", "push", "origin", "v9.9.9"], cwd=clone, env=waiver_env, check=False)
            self.assertNotEqual(r_missing.returncode, 0, "Lock 2.3 must block missing docs/release-notes/v9.9.9.md")
            self.assertIn("LOCK 2.3", r_missing.stderr)
            self.assertIn("docs/release-notes/v9.9.9.md", r_missing.stderr)

            # Whitespace-only docs/release-notes/v9.9.9.md -> STILL BLOCKED
            (rn_dir / "v9.9.9.md").write_text("  \n\t\n", encoding="utf-8")
            run_cmd(["git", "add", "docs/release-notes/v9.9.9.md"], cwd=clone)
            run_cmd(["git", "commit", "-q", "-m", "docs: blank release notes"], cwd=clone)
            run_cmd(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)
            run_cmd(["git", "tag", "-f", "v9.9.9"], cwd=clone)
            sha2 = run_cmd(["git", "rev-parse", "v9.9.9^{commit}"], cwd=clone).stdout.strip()
            r_blank = run_cmd(
                ["git", "push", "origin", "v9.9.9"],
                cwd=clone,
                env=dict(waiver_env, MA_PREPUSH_GITHUB_RUNS_JSON=mock_github_runs_json(sha2)),
                check=False,
            )
            self.assertNotEqual(r_blank.returncode, 0, "Lock 2.3 must block blank docs/release-notes/v9.9.9.md")
            self.assertIn("LOCK 2.3", r_blank.stderr)

            # Non-empty docs/release-notes/v9.9.9.md -> PASSES Lock 2.3 & pushes cleanly
            (rn_dir / "v9.9.9.md").write_text("# MangaAlpha v9.9.9\n\n- Ready.\n", encoding="utf-8")
            run_cmd(["git", "add", "docs/release-notes/v9.9.9.md"], cwd=clone)
            run_cmd(["git", "commit", "-q", "-m", "docs: add v9.9.9 release notes"], cwd=clone)
            run_cmd(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)
            run_cmd(["git", "tag", "-f", "v9.9.9"], cwd=clone)
            sha3 = run_cmd(["git", "rev-parse", "v9.9.9^{commit}"], cwd=clone).stdout.strip()
            gate_attestation.record_attested_receipt(
                clone, "fast_ci", "PASS", valid_fast_ci_metrics(), commit=sha3, runner="scripts/verify-fast-ci.sh", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone, "go_race", "PASS", {"full_suite": True, "packages_passed": 2}, commit=sha3, runner="scripts/go-test-race.sh", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone, "local_real_upgrade_canary", "PASS", valid_canary_metrics(), commit=sha3, runner="verify-local-upgrade-canary", receipts_dir=receipts
            )
            r_ok = run_cmd(
                ["git", "push", "origin", "v9.9.9"],
                cwd=clone,
                env=dict(base_env, MA_PREPUSH_GITHUB_RUNS_JSON=mock_github_runs_json(sha3)),
                check=False,
            )
            self.assertEqual(r_ok.returncode, 0, r_ok.stderr)
            self.assertIn("[PRE-PUSH PASS][LAYER 2]", r_ok.stderr)

    def test_pre_push_lock_2_3_forbids_codename_on_non_major_release_notes_and_allows_major_zero_zero(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-prepush-lock23-codename-") as td:
            root = Path(td)
            bare, clone, receipts, denylist = setup_pre_push_clone_with_hook(root)
            base_env = git_env({
                "MA_GATE_RECEIPTS_DIR": str(receipts),
                "MA_PRIVACY_DENYLIST_FILE": str(denylist),
                "DOCS_REPO_DIR": str(root / "no-docs-repo"),
            })

            bi_dir = clone / "internal" / "buildinfo"
            bi_dir.mkdir(parents=True, exist_ok=True)
            rn_dir = clone / "docs" / "release-notes"
            rn_dir.mkdir(parents=True, exist_ok=True)

            # 1) Minor tag v9.9.9 carrying codename in release-notes first 15 lines -> BLOCKED (NON-WAIVABLE)
            (bi_dir / "buildinfo.go").write_text(
                'package buildinfo\nvar Version = "v9.9.9"\nconst (\n\tCodename = "星辰"\n\tCodenameEN = "Starlight"\n)\n',
                encoding="utf-8",
            )
            (rn_dir / "v9.9.9.md").write_text(
                "# MangaAlpha v9.9.9（代号：星辰 / Starlight）\n\n`v9.9.9` 发布说明。\n",
                encoding="utf-8",
            )
            run_cmd(["git", "add", "internal/buildinfo/buildinfo.go", "docs/release-notes/v9.9.9.md"], cwd=clone)
            run_cmd(["git", "commit", "-q", "-m", "docs: minor release notes with forbidden codename"], cwd=clone)
            run_cmd(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)
            run_cmd(["git", "tag", "v9.9.9"], cwd=clone)
            sha1 = run_cmd(["git", "rev-parse", "v9.9.9^{commit}"], cwd=clone).stdout.strip()
            gate_attestation.record_attested_receipt(
                clone, "fast_ci", "PASS", valid_fast_ci_metrics(), commit=sha1, runner="scripts/verify-fast-ci.sh", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone, "go_race", "PASS", {"full_suite": True, "packages_passed": 2}, commit=sha1, runner="scripts/go-test-race.sh", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone, "local_real_upgrade_canary", "PASS", valid_canary_metrics(), commit=sha1, runner="verify-local-upgrade-canary", receipts_dir=receipts
            )
            waiver_env = dict(
                base_env,
                MA_PREPUSH_GITHUB_RUNS_JSON=mock_github_runs_json(sha1),
                MA_GATE_WAIVER_APPROVED_BY_USER="1",
                MA_GATE_WAIVER_REASON="Lock 2.3 codename check must remain non-waivable",
            )
            r_blocked = run_cmd(["git", "push", "origin", "v9.9.9"], cwd=clone, env=waiver_env, check=False)
            self.assertNotEqual(r_blocked.returncode, 0, "Lock 2.3 must block codename on non-major release notes")
            self.assertIn("LOCK 2.3", r_blocked.stderr)
            self.assertIn("vX.0.0", r_blocked.stderr)

            # 2) Clean minor tag v9.9.9 (no codename) -> PASSES
            (rn_dir / "v9.9.9.md").write_text("# MangaAlpha v9.9.9\n\n`v9.9.9` 常规更新说明。\n", encoding="utf-8")
            run_cmd(["git", "add", "docs/release-notes/v9.9.9.md"], cwd=clone)
            run_cmd(["git", "commit", "-q", "-m", "docs: clean minor release notes"], cwd=clone)
            run_cmd(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)
            run_cmd(["git", "tag", "-f", "v9.9.9"], cwd=clone)
            sha2 = run_cmd(["git", "rev-parse", "v9.9.9^{commit}"], cwd=clone).stdout.strip()
            gate_attestation.record_attested_receipt(
                clone, "fast_ci", "PASS", valid_fast_ci_metrics(), commit=sha2, runner="scripts/verify-fast-ci.sh", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone, "go_race", "PASS", {"full_suite": True, "packages_passed": 2}, commit=sha2, runner="scripts/go-test-race.sh", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone, "local_real_upgrade_canary", "PASS", valid_canary_metrics(), commit=sha2, runner="verify-local-upgrade-canary", receipts_dir=receipts
            )
            r_minor_ok = run_cmd(
                ["git", "push", "origin", "v9.9.9"],
                cwd=clone,
                env=dict(base_env, MA_PREPUSH_GITHUB_RUNS_JSON=mock_github_runs_json(sha2)),
                check=False,
            )
            self.assertEqual(r_minor_ok.returncode, 0, r_minor_ok.stderr)

            # 3) First major tag v5.0.0 WITH codename -> ALLOWED
            (bi_dir / "buildinfo.go").write_text(
                'package buildinfo\nvar Version = "v5.0.0"\nconst (\n\tCodename = "星辰"\n\tCodenameEN = "Starlight"\n)\n',
                encoding="utf-8",
            )
            (rn_dir / "v5.0.0.md").write_text(
                "# MangaAlpha v5.0.0（代号：星辰 / Starlight）\n\n`v5.0.0` 大版本首发。\n",
                encoding="utf-8",
            )
            run_cmd(["git", "add", "internal/buildinfo/buildinfo.go", "docs/release-notes/v5.0.0.md"], cwd=clone)
            run_cmd(["git", "commit", "-q", "-m", "docs: major v5.0.0 release notes with codename"], cwd=clone)
            run_cmd(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)
            run_cmd(["git", "tag", "v5.0.0"], cwd=clone)
            sha3 = run_cmd(["git", "rev-parse", "v5.0.0^{commit}"], cwd=clone).stdout.strip()
            gate_attestation.record_attested_receipt(
                clone, "fast_ci", "PASS", valid_fast_ci_metrics(), commit=sha3, runner="scripts/verify-fast-ci.sh", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone, "go_race", "PASS", {"full_suite": True, "packages_passed": 2}, commit=sha3, runner="scripts/go-test-race.sh", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone, "local_real_upgrade_canary", "PASS", valid_canary_metrics(), commit=sha3, runner="verify-local-upgrade-canary", receipts_dir=receipts
            )
            r_major_ok = run_cmd(
                ["git", "push", "origin", "v5.0.0"],
                cwd=clone,
                env=dict(base_env, MA_PREPUSH_GITHUB_RUNS_JSON=mock_github_runs_json(sha3)),
                check=False,
            )
            self.assertEqual(r_major_ok.returncode, 0, r_major_ok.stderr)
            self.assertIn("[PRE-PUSH PASS][LAYER 2]", r_major_ok.stderr)

    def test_pre_push_lock_0_blocks_vtag_overwrite_and_delete_with_explicit_break_glass(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-prepush-lock0-") as td:
            root = Path(td)
            bare, clone, receipts, denylist = setup_pre_push_clone_with_hook(root)
            base_env = git_env({
                "MA_GATE_RECEIPTS_DIR": str(receipts),
                "MA_PRIVACY_DENYLIST_FILE": str(denylist),
            })

            # Advance main by one commit and push main.
            (clone / "README.md").write_text("# Demo Repo v2\n", encoding="utf-8")
            run_cmd(["git", "add", "README.md"], cwd=clone)
            run_cmd(["git", "commit", "-q", "-m", "docs: advance main"], cwd=clone)
            run_cmd(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)
            new_sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=clone).stdout.strip()
            tag_env = dict(base_env, MA_PREPUSH_GITHUB_RUNS_JSON=mock_github_runs_json(new_sha))

            # 1. Brand-new v* tag (v9.9.9) passes Lock 0 and enters Layer 2 (blocked by missing receipts, NOT Lock 0).
            run_cmd(["git", "tag", "v9.9.9"], cwd=clone)
            r_new = run_cmd(["git", "push", "origin", "v9.9.9"], cwd=clone, env=tag_env, check=False)
            self.assertNotEqual(r_new.returncode, 0)
            self.assertNotIn("LOCK 0", r_new.stderr)
            self.assertIn("[LAYER 2]", r_new.stderr)

            # 2. Overwriting existing remote v9.9.8 MUST be blocked by Lock 0 even with MA_GATE_WAIVER_*!
            run_cmd(["git", "tag", "-f", "v9.9.8", new_sha], cwd=clone)
            waiver_only_env = dict(
                tag_env,
                MA_GATE_WAIVER_APPROVED_BY_USER="1",
                MA_GATE_WAIVER_REASON="MA_GATE_WAIVER must NEVER unlock Lock 0",
            )
            r_ow_blocked = run_cmd(["git", "push", "-f", "origin", "v9.9.8"], cwd=clone, env=waiver_only_env, check=False)
            self.assertNotEqual(r_ow_blocked.returncode, 0, "Lock 0 must block force-overwriting remote v9.9.8")
            self.assertIn("[LOCK 0]", r_ow_blocked.stderr)
            self.assertIn("overwrite", r_ow_blocked.stderr)

            # 2b. Partial Lock 0 break-glass (missing reason, whitespace reason, or missing =1) MUST stay blocked!
            for partial in (
                {"MA_ALLOW_TAG_REWRITE_APPROVED_BY_USER": "1"},
                {"MA_ALLOW_TAG_REWRITE_APPROVED_BY_USER": "1", "MA_ALLOW_TAG_REWRITE_REASON": "   \n\t  "},
                {"MA_ALLOW_TAG_REWRITE_REASON": "missing approval flag"},
            ):
                r_part = run_cmd(
                    ["git", "push", "-f", "origin", "v9.9.8"],
                    cwd=clone,
                    env=dict(tag_env, **partial),
                    check=False,
                )
                self.assertNotEqual(r_part.returncode, 0, f"partial break-glass {partial} must remain blocked")
                self.assertIn("[LOCK 0]", r_part.stderr)

            # 2c. Stale local cache (remote_oid = 000... on stdin) MUST still be caught via ls-remote!
            stale_proc = subprocess.run(
                [str(clone / "scripts" / "git-hooks" / "pre-push"), "origin", str(bare)],
                input=f"refs/tags/v9.9.8 {new_sha} refs/tags/v9.9.8 {'0' * 40}\n",
                cwd=str(clone),
                env=tag_env,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
                check=False,
            )
            self.assertNotEqual(stale_proc.returncode, 0, "Lock 0 ls-remote fallback must catch stale-cache overwrite")
            self.assertIn("[LOCK 0]", stale_proc.stderr)
            self.assertIn("overwrite", stale_proc.stderr)

            # 3. Deleting existing remote v9.9.8 MUST be blocked by Lock 0 even with MA_GATE_WAIVER_*!
            r_del_blocked = run_cmd(
                ["git", "push", "origin", ":refs/tags/v9.9.8"],
                cwd=clone,
                env=waiver_only_env,
                check=False,
            )
            self.assertNotEqual(r_del_blocked.returncode, 0, "Lock 0 must block deleting remote v9.9.8")
            self.assertIn("[LOCK 0]", r_del_blocked.stderr)
            self.assertIn("delete", r_del_blocked.stderr)
            self.assertIn("v9.9.8", run_cmd(["git", "tag", "-l"], cwd=bare).stdout.splitlines())

            # 4. Dual Lock 0 break-glass unlocks overwrite (still runs Layer 2!) and delete cleanly!
            lock0_unlock = {
                "MA_ALLOW_TAG_REWRITE_APPROVED_BY_USER": "1",
                "MA_ALLOW_TAG_REWRITE_REASON": "Maintainer explicitly approved test tag rewrite",
            }
            # 4a. Overwrite unlocked at Lock 0 still requires Layer 2 receipts (or 2A waiver).
            r_ow_layer2 = run_cmd(
                ["git", "push", "-f", "origin", "v9.9.8"],
                cwd=clone,
                env=dict(tag_env, **lock0_unlock),
                check=False,
            )
            self.assertNotEqual(r_ow_layer2.returncode, 0)
            self.assertIn("LOCK 0 TAG REWRITE BREAK-GLASS ACTIVE", r_ow_layer2.stderr)
            self.assertIn("[LAYER 2]", r_ow_layer2.stderr)

            # With receipts attested on new_sha, unlocked overwrite succeeds.
            gate_attestation.record_attested_receipt(
                clone, "fast_ci", "PASS", valid_fast_ci_metrics(), commit=new_sha, runner="scripts/verify-fast-ci.sh", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone, "local_real_upgrade_canary", "PASS", valid_canary_metrics(), commit=new_sha, runner="verify-local-upgrade-canary", receipts_dir=receipts
            )
            r_ow_ok = run_cmd(
                ["git", "push", "-f", "origin", "v9.9.8"],
                cwd=clone,
                env=dict(tag_env, **lock0_unlock),
                check=False,
            )
            self.assertEqual(r_ow_ok.returncode, 0, r_ow_ok.stderr)
            self.assertIn("LOCK 0 TAG REWRITE BREAK-GLASS ACTIVE", r_ow_ok.stderr)

            # 4b. Delete unlocked at Lock 0 succeeds without triggering Layer 2.
            r_del_ok = run_cmd(
                ["git", "push", "origin", ":refs/tags/v9.9.8"],
                cwd=clone,
                env=dict(base_env, **lock0_unlock),
                check=False,
            )
            self.assertEqual(r_del_ok.returncode, 0, r_del_ok.stderr)
            self.assertIn("LOCK 0 TAG REWRITE BREAK-GLASS ACTIVE", r_del_ok.stderr)
            self.assertNotIn("v9.9.8", run_cmd(["git", "tag", "-l"], cwd=bare).stdout.splitlines())

            # 5. Non-v* branch & non-v* tag push/overwrite/delete are unaffected by Lock 0.
            run_cmd(["git", "checkout", "-q", "-b", "feat/temp"], cwd=clone)
            run_cmd(["git", "push", "-q", "origin", "feat/temp"], cwd=clone, env=base_env)
            r_del_branch = run_cmd(["git", "push", "origin", ":refs/heads/feat/temp"], cwd=clone, env=base_env, check=False)
            self.assertEqual(r_del_branch.returncode, 0, r_del_branch.stderr)

            run_cmd(["git", "tag", "demo-tag"], cwd=clone)
            run_cmd(["git", "push", "-q", "origin", "demo-tag"], cwd=clone, env=base_env)
            r_del_nonv = run_cmd(["git", "push", "origin", ":refs/tags/demo-tag"], cwd=clone, env=base_env, check=False)
            self.assertEqual(r_del_nonv.returncode, 0, r_del_nonv.stderr)

    def test_pre_push_verifies_decisions_ledger_when_present(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-prepush-dec-") as td:
            root = Path(td)
            _, clone, receipts, denylist = setup_pre_push_clone_with_hook(root)
            base_env = git_env({
                "MA_GATE_RECEIPTS_DIR": str(receipts),
                "MA_PRIVACY_DENYLIST_FILE": str(denylist),
            })

            # Install verify-decisions.py and a valid docs/DECISIONS.md + Go source into clone.
            shutil.copy2(SCRIPTS_DIR / "verify-decisions.py", clone / "scripts" / "verify-decisions.py")
            (clone / "docs").mkdir(exist_ok=True)
            (clone / "pkg").mkdir(exist_ok=True)
            (clone / "docs" / "INVARIANTS.md").write_text("# Inv\n[DECISIONS.md](DECISIONS.md)\n", encoding="utf-8")
            (clone / "pkg" / "cfg.go").write_text("package pkg\nconst limitA = 42\n", encoding="utf-8")
            ud = "\n".join(f"- **UD-{i:02d}** 规则 {i}。" for i in range(1, 9))
            at = "\n".join(
                f"- **AT-{i:02d}** 阈值 {i}：`pkg/cfg.go: limitA = 42`"
                for i in range(1, 11)
            )
            (clone / "docs" / "DECISIONS.md").write_text(
                f"# Decisions\n\n## 一、 用户主权决策区（UD-01 ~ UD-08）\n\n{ud}\n\n"
                f"## 二、 AI 工程折中透明区（AT-01 ~ AT-10）\n\n{at}\n",
                encoding="utf-8",
            )
            run_cmd(["git", "add", "."], cwd=clone)
            run_cmd(["git", "commit", "-q", "-m", "docs: add valid decisions ledger"], cwd=clone)

            r_pass = run_cmd(["git", "push", "origin", "main"], cwd=clone, env=base_env, check=False)
            self.assertEqual(r_pass.returncode, 0, r_pass.stderr)

            # Introduce constant drift -> branch push MUST be blocked by pre-push decisions check!
            (clone / "pkg" / "cfg.go").write_text("package pkg\nconst limitA = 99\n", encoding="utf-8")
            run_cmd(["git", "add", "pkg/cfg.go"], cwd=clone)
            run_cmd(["git", "commit", "-q", "-m", "feat: drift limitA"], cwd=clone)

            r_drift = run_cmd(["git", "push", "origin", "main"], cwd=clone, env=base_env, check=False)
            self.assertNotEqual(r_drift.returncode, 0, "pre-push must block drifted docs/DECISIONS.md")
            self.assertIn("[PRE-PUSH BLOCKED][DECISIONS]", r_drift.stderr)
            self.assertIn("limitA", r_drift.stderr)

            # Restore valid constant, then delete docs/DECISIONS.md while verify-decisions.py remains -> MUST fail-closed!
            (clone / "pkg" / "cfg.go").write_text("package pkg\nconst limitA = 42\n", encoding="utf-8")
            (clone / "docs" / "DECISIONS.md").unlink()
            run_cmd(["git", "add", "-A"], cwd=clone)
            run_cmd(["git", "commit", "-q", "-m", "chore: accidentally delete DECISIONS.md"], cwd=clone)
            r_missing_doc = run_cmd(["git", "push", "origin", "main"], cwd=clone, env=base_env, check=False)
            self.assertNotEqual(r_missing_doc.returncode, 0, "pre-push must fail-closed when docs/DECISIONS.md is deleted")
            self.assertIn("[PRE-PUSH BLOCKED][DECISIONS]", r_missing_doc.stderr)

            # Restore docs/DECISIONS.md, then delete scripts/verify-decisions.py -> MUST also fail-closed!
            (clone / "docs" / "DECISIONS.md").write_text(
                f"# Decisions\n\n## 一、 用户主权决策区（UD-01 ~ UD-08）\n\n{ud}\n\n"
                f"## 二、 AI 工程折中透明区（AT-01 ~ AT-10）\n\n{at}\n",
                encoding="utf-8",
            )
            (clone / "scripts" / "verify-decisions.py").unlink()
            run_cmd(["git", "add", "-A"], cwd=clone)
            run_cmd(["git", "commit", "-q", "-m", "chore: accidentally delete verify-decisions.py"], cwd=clone)
            r_missing_verifier = run_cmd(["git", "push", "origin", "main"], cwd=clone, env=base_env, check=False)
            self.assertNotEqual(r_missing_verifier.returncode, 0, "pre-push must fail-closed when verify-decisions.py is deleted")
            self.assertIn("[PRE-PUSH BLOCKED][DECISIONS]", r_missing_verifier.stderr)


if __name__ == "__main__":
    unittest.main()
