"""Schema v2 HMAC attestation, tamper detection, negative metrics, and PARTIAL receipt tests."""

from __future__ import annotations

import hashlib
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
    ATTEST_TOOL,
    SCRIPTS_DIR,
    copy_gate_lib_files,
    git_env,
    init_temp_repo,
    run_cmd,
    run_gates_cli,
    valid_fast_ci_metrics,
    valid_go_race_metrics,
    valid_real_bubble_partial_metrics,
    valid_real_bubble_pass_metrics,
    write_raw_signed_gate,
)


class SchemaV2AttestationAndHmacTests(unittest.TestCase):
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

    def test_receipt_record_verify_permissions_and_sha_invalidation(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-gates-rcpt-") as td:
            root = Path(td)
            repo = init_temp_repo(root)
            receipts = root / "receipts"
            base = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            (repo / "internal" / "natsort").mkdir(parents=True)
            (repo / "internal" / "natsort" / "a.go").write_text("package natsort\n", encoding="utf-8")
            run_cmd(["git", "add", "internal/natsort/a.go"], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "feat: add sort"], cwd=repo)
            sha1 = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            self.assertEqual(len(sha1), 40)

            # Missing receipts -> verify returns 1
            fail_miss = self._run_gates(
                repo, receipts, ["--base", base, "--head", sha1, "--verify-receipts", "--json"], check=False
            )
            self.assertEqual(fail_miss.returncode, 1)
            self.assertEqual(json.loads(fail_miss.stdout)["missing_gates"], ["fast_ci", "go_race"])

            # Record fast_ci=PASS, go_race=FAIL via gate_attestation -> still fails
            gate_attestation.record_attested_receipt(
                repo,
                "fast_ci",
                "PASS",
                valid_fast_ci_metrics(),
                commit=sha1[:10],
                runner="scripts/verify-fast-ci.sh",
                evidence="ok",
                receipts_dir=receipts,
            )
            gate_attestation.record_attested_receipt(
                repo,
                "go_race",
                "FAIL",
                valid_go_race_metrics(packages_passed=1, packages_failed=1),
                commit="HEAD",
                runner="scripts/go-test-race.sh",
                evidence="race",
                receipts_dir=receipts,
            )
            fail_bad = self._run_gates(
                repo, receipts, ["--base", base, "--head", sha1, "--verify-receipts", "--json"], check=False
            )
            self.assertEqual(fail_bad.returncode, 1)
            self.assertEqual(json.loads(fail_bad.stdout)["failed_gates"], ["go_race"])

            # Update go_race=PASS -> verifies cleanly & key/receipt file modes are 0600 (dir 0700)
            gate_attestation.record_attested_receipt(
                repo,
                "go_race",
                "PASS",
                valid_go_race_metrics(packages_passed=1),
                commit=sha1,
                runner="scripts/go-test-race.sh",
                evidence="all green",
                receipts_dir=receipts,
            )
            ok_res = self._run_gates(
                repo, receipts, ["--base", base, "--head", sha1, "--verify-receipts", "--json"], check=False
            )
            self.assertEqual(ok_res.returncode, 0, ok_res.stderr + ok_res.stdout)
            rfile = receipts / f"{sha1}.json"
            kfile = receipts / ".attest.key"
            self.assertTrue(rfile.is_file())
            self.assertTrue(kfile.is_file())
            self.assertEqual(stat.S_IMODE(receipts.stat().st_mode), 0o700)
            self.assertEqual(stat.S_IMODE(rfile.stat().st_mode), 0o600)
            self.assertEqual(stat.S_IMODE(kfile.stat().st_mode), 0o600)
            self.assertEqual(len(kfile.read_text(encoding="utf-8").strip()), 64)

            # Edit 1 line -> new commit SHA -> previous SHA receipt MUST immediately be invalid!
            (repo / "internal" / "natsort" / "a.go").write_text("package natsort // 1 line edit\n", encoding="utf-8")
            run_cmd(["git", "add", "internal/natsort/a.go"], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "chore: 1-line tweak"], cwd=repo)
            sha2 = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            self.assertNotEqual(sha1, sha2)

            invalidated = self._run_gates(
                repo, receipts, ["--base", base, "--head", sha2, "--verify-receipts", "--json"], check=False
            )
            self.assertEqual(invalidated.returncode, 1)
            self.assertEqual(json.loads(invalidated.stdout)["missing_gates"], ["fast_ci", "go_race"])

    def test_negative_hmac_tamper_metric_tamper_tree_mismatch_and_legacy_v1_rejected(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-gates-tamper-") as td:
            root = Path(td)
            repo = init_temp_repo(root)
            receipts = root / "receipts"
            sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            rfile, _ = gate_attestation.record_attested_receipt(
                repo,
                "fast_ci",
                "PASS",
                valid_fast_ci_metrics(),
                commit=sha,
                runner="scripts/verify-fast-ci.sh",
                receipts_dir=receipts,
            )
            orig_data = json.loads(rfile.read_text(encoding="utf-8"))

            # Baseline valid
            res_ok = self._run_gates(repo, receipts, ["--head", sha, "--verify-receipts", "--json"])
            self.assertEqual(res_ok.returncode, 0, res_ok.stdout + res_ok.stderr)

            # 1. Flip 1 hex char of hmac_sha256 -> REJECTED
            bad_hmac = json.loads(json.dumps(orig_data))
            sig = bad_hmac["gates"]["fast_ci"]["hmac_sha256"]
            bad_hmac["gates"]["fast_ci"]["hmac_sha256"] = ("0" if sig[0] != "0" else "1") + sig[1:]
            rfile.write_text(json.dumps(bad_hmac), encoding="utf-8")
            res = self._run_gates(repo, receipts, ["--head", sha, "--verify-receipts", "--json"])
            self.assertEqual(res.returncode, 1)
            payload = json.loads(res.stdout)
            self.assertEqual(payload["failed_gates"], ["fast_ci"])
            self.assertIn("hmac_sha256", payload["invalid_reasons"]["fast_ci"])

            # 2. Missing hmac_sha256 -> REJECTED
            no_hmac = json.loads(json.dumps(orig_data))
            del no_hmac["gates"]["fast_ci"]["hmac_sha256"]
            rfile.write_text(json.dumps(no_hmac), encoding="utf-8")
            res = self._run_gates(repo, receipts, ["--head", sha, "--verify-receipts", "--json"])
            self.assertEqual(res.returncode, 1)
            self.assertIn("missing hmac_sha256", json.loads(res.stdout)["invalid_reasons"]["fast_ci"])

            # 3. Mutate JSON metric without re-signing -> REJECTED by HMAC
            bad_metric = json.loads(json.dumps(orig_data))
            bad_metric["gates"]["fast_ci"]["metrics"]["docs_drift_checked"] = True
            rfile.write_text(json.dumps(bad_metric), encoding="utf-8")
            res = self._run_gates(repo, receipts, ["--head", sha, "--verify-receipts", "--json"])
            self.assertEqual(res.returncode, 1)
            self.assertIn("hmac_sha256", json.loads(res.stdout)["invalid_reasons"]["fast_ci"])

            # 4. Mutate tree_oid -> REJECTED
            bad_tree = json.loads(json.dumps(orig_data))
            bad_tree["tree_oid"] = "a" * 40
            rfile.write_text(json.dumps(bad_tree), encoding="utf-8")
            res = self._run_gates(repo, receipts, ["--head", sha, "--verify-receipts", "--json"])
            self.assertEqual(res.returncode, 1)
            self.assertIn("tree_oid", json.loads(res.stdout)["invalid_reasons"]["fast_ci"])

            # 5. Legacy schema_version: 1 receipt -> REJECTED
            legacy_v1 = {
                "schema_version": 1,
                "commit_sha": sha,
                "gates": {
                    "fast_ci": {
                        "status": "PASS",
                        "recorded_at": "2026-12-17T00:00:00Z",
                        "evidence": "legacy",
                        "host": "old",
                    }
                },
            }
            rfile.write_text(json.dumps(legacy_v1), encoding="utf-8")
            res = self._run_gates(repo, receipts, ["--head", sha, "--verify-receipts", "--json"])
            self.assertEqual(res.returncode, 1)
            payload = json.loads(res.stdout)
            self.assertEqual(payload["failed_gates"], ["fast_ci"])
            self.assertIn("schema_version", payload["invalid_reasons"]["fast_ci"])

            # 6. dirty_worktree=True -> REJECTED
            dirty_entry = json.loads(json.dumps(orig_data))
            dirty_entry["gates"]["fast_ci"]["dirty_worktree"] = True
            rfile.write_text(json.dumps(dirty_entry), encoding="utf-8")
            res = self._run_gates(repo, receipts, ["--head", sha, "--verify-receipts", "--json"])
            self.assertEqual(res.returncode, 1)
            self.assertIn("dirty_worktree", json.loads(res.stdout)["invalid_reasons"]["fast_ci"])

    def test_negative_partial_11_package_go_race_and_remote_attestation(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-gates-gorace-") as td:
            root = Path(td)
            repo = init_temp_repo(root)
            receipts = root / "receipts"
            base = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            (repo / "internal" / "natsort").mkdir(parents=True)
            (repo / "internal" / "natsort" / "cmp.go").write_text("package natsort\n", encoding="utf-8")
            run_cmd(["git", "add", "."], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "feat: natsort"], cwd=repo)
            sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            tree_oid = run_cmd(["git", "rev-parse", f"{sha}^{{tree}}"], cwd=repo).stdout.strip()

            gate_attestation.record_attested_receipt(
                repo, "fast_ci", "PASS", valid_fast_ci_metrics(), commit=sha, runner="scripts/verify-fast-ci.sh", receipts_dir=receipts
            )

            # Valid HMAC but partial 11 packages when repo has 33 packages -> REJECTED!
            gate_attestation.record_attested_receipt(
                repo, "go_race", "PASS", valid_go_race_metrics(packages_passed=11), commit=sha, runner="scripts/go-test-race.sh", receipts_dir=receipts
            )
            res_11 = self._run_gates(
                repo,
                receipts,
                ["--base", base, "--head", sha, "--verify-receipts", "--json"],
                env_extra={"MA_GATE_GO_PACKAGE_COUNT": "33"},
            )
            self.assertEqual(res_11.returncode, 1)
            p11 = json.loads(res_11.stdout)
            self.assertEqual(p11["failed_gates"], ["go_race"])
            self.assertIn("33", p11["invalid_reasons"]["go_race"])

            # full_suite=False even with 33 packages -> REJECTED!
            gate_attestation.record_attested_receipt(
                repo, "go_race", "PASS", valid_go_race_metrics(packages_passed=33, full_suite=False), commit=sha, runner="scripts/go-test-race.sh", receipts_dir=receipts
            )
            res_nofull = self._run_gates(
                repo,
                receipts,
                ["--base", base, "--head", sha, "--verify-receipts", "--json"],
                env_extra={"MA_GATE_GO_PACKAGE_COUNT": "33"},
            )
            self.assertEqual(res_nofull.returncode, 1)
            self.assertIn("full_suite", json.loads(res_nofull.stdout)["invalid_reasons"]["go_race"])

            # Full 33 packages -> PASS!
            gate_attestation.record_attested_receipt(
                repo, "go_race", "PASS", valid_go_race_metrics(packages_passed=33), commit=sha, runner="scripts/go-test-race.sh", receipts_dir=receipts
            )
            res_ok = self._run_gates(
                repo,
                receipts,
                ["--base", base, "--head", sha, "--verify-receipts", "--json"],
                env_extra={"MA_GATE_GO_PACKAGE_COUNT": "33"},
            )
            self.assertEqual(res_ok.returncode, 0, res_ok.stdout + res_ok.stderr)

            # Remote attestation check: dirty local repo still refuses local signing,
            # accepts remote signing ONLY when remote_tree_oid matches local commit^{tree} & remote_dirty=False.
            (repo / "local_untracked.txt").write_text("dirty\n", encoding="utf-8")
            with self.assertRaises(gate_attestation.AttestationError):
                gate_attestation.record_attested_receipt(
                    repo, "fast_ci", "PASS", valid_fast_ci_metrics(), commit=sha, receipts_dir=receipts
                )
            with self.assertRaises(gate_attestation.AttestationError):
                gate_attestation.record_attested_receipt(
                    repo, "fast_ci", "PASS", valid_fast_ci_metrics(), commit=sha, receipts_dir=receipts,
                    remote_tree_oid="f" * 40,
                )
            with self.assertRaises(gate_attestation.AttestationError):
                gate_attestation.record_attested_receipt(
                    repo, "fast_ci", "PASS", valid_fast_ci_metrics(), commit=sha, receipts_dir=receipts,
                    remote_tree_oid=tree_oid, remote_dirty_worktree=True,
                )
            gate_attestation.record_attested_receipt(
                repo, "fast_ci", "PASS", valid_fast_ci_metrics(), commit=sha, receipts_dir=receipts,
                remote_tree_oid=tree_oid, remote_dirty_worktree=False,
            )

    def test_negative_metrics_for_fast_ci_cpp_fuzz_web_e2e_real_bubble_and_android_slots(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-gates-metrics-") as td:
            root = Path(td)
            repo = init_temp_repo(root)
            receipts = root / "receipts"
            sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            # fast_ci negative
            gate_attestation.record_attested_receipt(
                repo, "fast_ci", "PASS", valid_fast_ci_metrics(privacy_violations=1), commit=sha, receipts_dir=receipts
            )
            ok, _, _, failed, reasons, _ = gate_attestation.verify_receipts(receipts, sha, ["fast_ci"], repo=repo)
            self.assertFalse(ok)
            self.assertEqual(failed, ["fast_ci"])
            self.assertIn("privacy_violations", reasons["fast_ci"])

            # Real repo (.golangci.yml present): fast_ci receipt MUST fail-closed if golangci_lint_checked != True
            # or ui_tsc_checked != True (when tsconfig.ui.json or ui_tsc_checked is present).
            real_repo = init_temp_repo(root / "real-repo-case")
            (real_repo / ".golangci.yml").write_text("version: '2'\n", encoding="utf-8")
            (real_repo / "tsconfig.ui.json").write_text("{}\n", encoding="utf-8")
            run_cmd(["git", "add", "."], cwd=real_repo)
            run_cmd(["git", "commit", "-q", "-m", "chore: add golangci and tsconfig"], cwd=real_repo)
            real_sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=real_repo).stdout.strip()
            real_receipts = root / "real-receipts"

            for bad_label, bad_overrides, expected_key in (
                ("missing_golangci", {}, "golangci_lint_checked"),
                ("false_golangci", {"golangci_lint_checked": False, "ui_tsc_checked": True}, "golangci_lint_checked"),
                ("false_ui_tsc", {"golangci_lint_checked": True, "ui_tsc_checked": False}, "ui_tsc_checked"),
            ):
                gate_attestation.record_attested_receipt(
                    real_repo,
                    "fast_ci",
                    "PASS",
                    valid_fast_ci_metrics(**bad_overrides),
                    commit=real_sha,
                    receipts_dir=real_receipts,
                )
                ok, _, _, failed, reasons, _ = gate_attestation.verify_receipts(
                    real_receipts, real_sha, ["fast_ci"], repo=real_repo
                )
                self.assertFalse(ok, f"expected real repo reject for {bad_label}")
                self.assertEqual(failed, ["fast_ci"])
                self.assertIn(expected_key, reasons["fast_ci"])

            gate_attestation.record_attested_receipt(
                real_repo,
                "fast_ci",
                "PASS",
                valid_fast_ci_metrics(golangci_lint_checked=True, ui_tsc_checked=True),
                commit=real_sha,
                receipts_dir=real_receipts,
            )
            ok, _, _, failed, reasons, _ = gate_attestation.verify_receipts(
                real_receipts, real_sha, ["fast_ci"], repo=real_repo
            )
            self.assertTrue(ok, f"expected real repo fast_ci PASS with golangci_lint_checked & ui_tsc_checked: {reasons}")

            # cpp_fuzz_60s negative & positive
            for bad_m in (
                {"fuzz_targets_passed": 1, "min_fuzz_seconds": 60, "crashes": 0},
                {"fuzz_targets_passed": 2, "min_fuzz_seconds": 59, "crashes": 0},
                {"fuzz_targets_passed": 2, "min_fuzz_seconds": 60, "crashes": 1},
            ):
                gate_attestation.record_attested_receipt(repo, "cpp_fuzz_60s", "PASS", bad_m, commit=sha, receipts_dir=receipts)
                ok, _, _, failed, _, _ = gate_attestation.verify_receipts(receipts, sha, ["cpp_fuzz_60s"], repo=repo)
                self.assertFalse(ok, f"expected cpp_fuzz_60s reject for {bad_m}")
            gate_attestation.record_attested_receipt(
                repo, "cpp_fuzz_60s", "PASS", {"fuzz_targets_passed": 2, "min_fuzz_seconds": 60, "crashes": 0},
                commit=sha, receipts_dir=receipts,
            )
            ok, _, _, _, _, _ = gate_attestation.verify_receipts(receipts, sha, ["cpp_fuzz_60s"], repo=repo)
            self.assertTrue(ok)

            # web_e2e_dual negative & positive
            for bad_m in (
                {"browsers": ["chromium"], "suites_passed": 10, "suites_failed": 0},
                {"browsers": ["chromium", "webkit"], "suites_passed": 8, "suites_failed": 0},
                {"browsers": ["chromium", "webkit"], "suites_passed": 10, "suites_failed": 1},
            ):
                gate_attestation.record_attested_receipt(repo, "web_e2e_dual", "PASS", bad_m, commit=sha, receipts_dir=receipts)
                ok, _, _, _, _, _ = gate_attestation.verify_receipts(receipts, sha, ["web_e2e_dual"], repo=repo)
                self.assertFalse(ok, f"expected web_e2e_dual reject for {bad_m}")
            gate_attestation.record_attested_receipt(
                repo, "web_e2e_dual", "PASS", {"browsers": ["webkit", "chromium"], "suites_passed": 10, "suites_failed": 0},
                commit=sha, receipts_dir=receipts,
            )
            ok, _, _, _, _, _ = gate_attestation.verify_receipts(receipts, sha, ["web_e2e_dual"], repo=repo)
            self.assertTrue(ok)

            # real_bubble_5a negative & positive (including PARTIAL vs PASS dual-stage visual audit requirements)
            base_rb_pass = valid_real_bubble_pass_metrics()
            for bad_m in (
                valid_real_bubble_pass_metrics(browsers=["chromium"]),
                valid_real_bubble_pass_metrics(with_android=False),
                valid_real_bubble_pass_metrics(zero_tolerance_violations=1),
                {"browsers": ["chromium", "webkit"], "with_android": True, "zero_tolerance_violations": 0},
                valid_real_bubble_partial_metrics(),
                valid_real_bubble_pass_metrics(contact_sheets=[], contact_sheets_total=0),
                valid_real_bubble_pass_metrics(
                    contact_sheets=["web-chromium/contact_sheet_part1.png", "web-webkit/contact_sheet_part1.png"]
                ),
                valid_real_bubble_pass_metrics(
                    contact_sheets=["android/android_emu_sheet.png", "web-webkit/contact_sheet_part1.png"]
                ),
                valid_real_bubble_pass_metrics(
                    contact_sheets=["android/android_emu_sheet.png", "web-chromium/contact_sheet_part1.png"]
                ),
                valid_real_bubble_pass_metrics(
                    contact_sheets=[
                        "android/",
                        "web-chromium/contact_sheet_part1.png",
                        "web-webkit/contact_sheet_part1.png",
                    ]
                ),
                valid_real_bubble_pass_metrics(contact_sheets_total=2),
                valid_real_bubble_pass_metrics(visual_audit_signed=False),
                valid_real_bubble_pass_metrics(visual_audit_sheets_verified=2),
                valid_real_bubble_pass_metrics(visual_audit_report_sha256="A" * 64),
                valid_real_bubble_pass_metrics(visual_audit_report_sha256="deadbeef"),
                valid_real_bubble_pass_metrics(visual_audit_stage="awaiting_visual_audit"),
            ):
                gate_attestation.record_attested_receipt(repo, "real_bubble_5a", "PASS", bad_m, commit=sha, receipts_dir=receipts)
                ok, _, _, _, _, _ = gate_attestation.verify_receipts(receipts, sha, ["real_bubble_5a"], repo=repo)
                self.assertFalse(ok, f"expected real_bubble_5a reject for {bad_m}")

            # PARTIAL status passes machine-only metric validation, yet verify_receipts MUST block PARTIAL!
            partial_m = valid_real_bubble_partial_metrics()
            self.assertEqual(gate_attestation.validate_gate_metrics("real_bubble_5a", partial_m, status="PARTIAL"), [])
            self.assertTrue(
                gate_attestation.validate_gate_metrics(
                    "real_bubble_5a",
                    valid_real_bubble_partial_metrics(contact_sheets=[], contact_sheets_total=0),
                    status="PARTIAL",
                )
            )
            for missing_prefix, incomplete_sheets in (
                ("android/", ["web-chromium/contact_sheet_part1.png", "web-webkit/contact_sheet_part1.png"]),
                ("web-chromium/", ["android/android_emu_sheet.png", "web-webkit/contact_sheet_part1.png"]),
                ("web-webkit/", ["android/android_emu_sheet.png", "web-chromium/contact_sheet_part1.png"]),
            ):
                prefix_errs = gate_attestation.validate_gate_metrics(
                    "real_bubble_5a",
                    valid_real_bubble_partial_metrics(contact_sheets=incomplete_sheets),
                    status="PARTIAL",
                )
                self.assertTrue(
                    any(missing_prefix in e for e in prefix_errs),
                    f"expected missing prefix {missing_prefix!r} error, got {prefix_errs}",
                )
            gate_attestation.record_attested_receipt(repo, "real_bubble_5a", "PARTIAL", partial_m, commit=sha, receipts_dir=receipts)
            ok, _, _, failed, reasons, _ = gate_attestation.verify_receipts(receipts, sha, ["real_bubble_5a"], repo=repo)
            self.assertFalse(ok, "PARTIAL real_bubble_5a must never pass verify_receipts")
            self.assertEqual(failed, ["real_bubble_5a"])
            self.assertIn("--sign-visual-audit", reasons["real_bubble_5a"])
            self.assertIn("--out-dir <report_dir>", reasons["real_bubble_5a"])

            gate_attestation.record_attested_receipt(
                repo, "real_bubble_5a", "PASS", base_rb_pass, commit=sha, receipts_dir=receipts,
            )
            ok, _, _, _, reasons, _ = gate_attestation.verify_receipts(receipts, sha, ["real_bubble_5a"], repo=repo)
            self.assertTrue(ok, reasons)

            # android_kvm_smoke slot accumulation + anti-tamper on merge + sdk_int/flavor enforcement
            rpath, p1 = gate_attestation.merge_android_kvm_slot(
                repo, "api23:eink", passed=True, slot_metrics={"sdk_int": 23, "flavor": "eink"}, commit=sha, receipts_dir=receipts
            )
            self.assertEqual(p1["gates"]["android_kvm_smoke"]["status"], "PARTIAL")
            ok, _, _, failed, _, _ = gate_attestation.verify_receipts(receipts, sha, ["android_kvm_smoke"], repo=repo)
            self.assertFalse(ok)
            self.assertEqual(failed, ["android_kvm_smoke"])

            # Tamper JSON to sneak in api34:standard before next merge -> must be ignored!
            raw = json.loads(rpath.read_text(encoding="utf-8"))
            raw["gates"]["android_kvm_smoke"]["metrics"]["slots"] = ["api23:eink", "api34:standard"]
            rpath.write_text(json.dumps(raw), encoding="utf-8")
            _, p2 = gate_attestation.merge_android_kvm_slot(
                repo, "api34:eink", passed=True, slot_metrics={"sdk_int": 34, "flavor": "eink"}, commit=sha, receipts_dir=receipts
            )
            self.assertEqual(p2["gates"]["android_kvm_smoke"]["status"], "PARTIAL")
            self.assertEqual(p2["gates"]["android_kvm_smoke"]["metrics"]["slots"], ["api34:eink"])

            # Negative: spoof sdk_int=34 for api23:eink -> verify_receipts MUST reject!
            gate_attestation.merge_android_kvm_slot(
                repo, "api23:eink", passed=True, slot_metrics={"sdk_int": 34, "flavor": "eink"}, commit=sha, receipts_dir=receipts
            )
            gate_attestation.merge_android_kvm_slot(
                repo, "api34:standard", passed=True, slot_metrics={"sdk_int": 34, "flavor": "standard"}, commit=sha, receipts_dir=receipts
            )
            ok, _, _, failed, reasons, _ = gate_attestation.verify_receipts(receipts, sha, ["android_kvm_smoke"], repo=repo)
            self.assertFalse(ok, "spoofed sdk_int=34 on api23:eink must be rejected by verify_receipts")
            self.assertEqual(failed, ["android_kvm_smoke"])
            self.assertIn("sdk_int", reasons["android_kvm_smoke"])

            # Negative: wrong flavor, missing slot_details, bool/string sdk_int -> verify_receipts MUST reject!
            for bad_android_m, expect_substr in (
                (
                    {
                        "slots": ["api23:eink", "api34:eink", "api34:standard"],
                        "slot_details": {
                            "api23:eink": {"passed": True, "flavor": "standard", "sdk_int": 23},
                            "api34:eink": {"passed": True, "flavor": "eink", "sdk_int": 34},
                            "api34:standard": {"passed": True, "flavor": "standard", "sdk_int": 34},
                        },
                    },
                    "flavor",
                ),
                (
                    {
                        "slots": ["api23:eink", "api34:eink", "api34:standard"],
                        "slot_details": {
                            "api23:eink": {"passed": True, "flavor": "eink", "sdk_int": "23"},
                            "api34:eink": {"passed": True, "flavor": "eink", "sdk_int": 34},
                            "api34:standard": {"passed": True, "flavor": "standard", "sdk_int": 34},
                        },
                    },
                    "sdk_int",
                ),
                (
                    {
                        "slots": ["api23:eink", "api34:eink", "api34:standard"],
                        "slot_details": {
                            "api23:eink": {"passed": True, "flavor": "eink", "sdk_int": 23},
                            "api34:eink": {"passed": True, "flavor": "eink", "sdk_int": 34},
                        },
                    },
                    "api34:standard",
                ),
                (
                    {
                        "slots": ["api23:eink", "api34:eink", "api34:standard"],
                        "slot_details": {
                            "api23:eink": {"passed": False, "flavor": "eink", "sdk_int": 23},
                            "api34:eink": {"passed": True, "flavor": "eink", "sdk_int": 34},
                            "api34:standard": {"passed": True, "flavor": "standard", "sdk_int": 34},
                        },
                    },
                    "passed=true",
                ),
            ):
                gate_attestation.record_attested_receipt(
                    repo, "android_kvm_smoke", "PASS", bad_android_m, commit=sha, receipts_dir=receipts
                )
                ok, _, _, failed, reasons, _ = gate_attestation.verify_receipts(receipts, sha, ["android_kvm_smoke"], repo=repo)
                self.assertFalse(ok, f"expected android_kvm_smoke reject for {bad_android_m}")
                self.assertIn(expect_substr, reasons["android_kvm_smoke"])

            # Complete all 3 slots legitimately with real sdk_int & flavor -> PASS
            gate_attestation.merge_android_kvm_slot(
                repo, "api34:eink", passed=True, slot_metrics={"sdk_int": 34, "flavor": "eink"}, commit=sha, receipts_dir=receipts
            )
            gate_attestation.merge_android_kvm_slot(
                repo, "api23:eink", passed=True, slot_metrics={"sdk_int": 23, "flavor": "eink"}, commit=sha, receipts_dir=receipts
            )
            _, p3 = gate_attestation.merge_android_kvm_slot(
                repo, "api34:standard", passed=True, slot_metrics={"sdk_int": 34, "flavor": "standard"}, commit=sha, receipts_dir=receipts
            )
            self.assertEqual(p3["gates"]["android_kvm_smoke"]["status"], "PASS")
            self.assertEqual(
                p3["gates"]["android_kvm_smoke"]["metrics"]["slots"],
                ["api23:eink", "api34:eink", "api34:standard"],
            )
            ok, _, _, _, reasons, _ = gate_attestation.verify_receipts(receipts, sha, ["android_kvm_smoke"], repo=repo)
            self.assertTrue(ok, reasons)

    def test_local_signing_rejects_non_head_commit_while_remote_tree_oid_allows_it(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-gates-nonhead-") as td:
            root = Path(td)
            repo = init_temp_repo(root)
            receipts = root / "receipts"
            sha1 = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            tree1 = run_cmd(["git", "rev-parse", f"{sha1}^{{tree}}"], cwd=repo).stdout.strip()

            (repo / "next.txt").write_text("advance head\n", encoding="utf-8")
            run_cmd(["git", "add", "next.txt"], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "chore: second commit"], cwd=repo)
            sha2 = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            self.assertNotEqual(sha1, sha2)

            # Local signing against older non-HEAD commit MUST be refused even on a clean worktree!
            with self.assertRaises(gate_attestation.AttestationError) as ctx_rec:
                gate_attestation.record_attested_receipt(
                    repo, "fast_ci", "PASS", valid_fast_ci_metrics(), commit=sha1, receipts_dir=receipts
                )
            self.assertIn("non-HEAD", str(ctx_rec.exception))
            self.assertFalse((receipts / f"{sha1}.json").exists())

            with self.assertRaises(gate_attestation.AttestationError) as ctx_slot:
                gate_attestation.merge_android_kvm_slot(
                    repo,
                    "api23:eink",
                    passed=True,
                    slot_metrics={"sdk_int": 23, "flavor": "eink"},
                    commit=sha1,
                    receipts_dir=receipts,
                )
            self.assertIn("non-HEAD", str(ctx_slot.exception))
            self.assertFalse((receipts / f"{sha1}.json").exists())

            # Remote attestation for sha1 succeeds when remote_tree_oid matches sha1^{tree}
            gate_attestation.record_attested_receipt(
                repo,
                "fast_ci",
                "PASS",
                valid_fast_ci_metrics(),
                commit=sha1,
                receipts_dir=receipts,
                remote_tree_oid=tree1,
                remote_dirty_worktree=False,
            )
            ok, _, _, _, reasons, _ = gate_attestation.verify_receipts(receipts, sha1, ["fast_ci"], repo=repo)
            self.assertTrue(ok, reasons)

    def test_cli_record_blocks_real_bubble_pass_and_android_kvm_bypass(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-gates-cliblock-") as td:
            root = Path(td)
            repo = init_temp_repo(root)
            receipts = root / "receipts"
            sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            # 1. CLI `record --gate real_bubble_5a --status PASS` MUST be hard-blocked!
            r_rb_pass = run_cmd(
                [
                    sys.executable,
                    str(ATTEST_TOOL),
                    "record",
                    "--repo",
                    str(repo),
                    "--receipts-dir",
                    str(receipts),
                    "--gate",
                    "real_bubble_5a",
                    "--status",
                    "PASS",
                    "--commit",
                    sha,
                    "--runner",
                    "manual-bypass",
                    "--metrics-json",
                    json.dumps(valid_real_bubble_pass_metrics()),
                ],
                cwd=repo,
                check=False,
            )
            self.assertNotEqual(r_rb_pass.returncode, 0, "CLI record must block real_bubble_5a PASS bypass")
            self.assertIn("sign-visual-audit", r_rb_pass.stderr)
            self.assertFalse((receipts / f"{sha}.json").exists())

            # 2. CLI `record --gate android_kvm_smoke` (any status) MUST be hard-blocked!
            for st in ("PASS", "PARTIAL", "FAIL"):
                r_and = run_cmd(
                    [
                        sys.executable,
                        str(ATTEST_TOOL),
                        "record",
                        "--repo",
                        str(repo),
                        "--receipts-dir",
                        str(receipts),
                        "--gate",
                        "android_kvm_smoke",
                        "--status",
                        st,
                        "--commit",
                        sha,
                        "--runner",
                        "manual-bypass",
                        "--metrics-json",
                        json.dumps({"slots": ["api23:eink", "api34:eink", "api34:standard"]}),
                    ],
                    cwd=repo,
                    check=False,
                )
                self.assertNotEqual(r_and.returncode, 0, f"CLI record must block android_kvm_smoke ({st}) bypass")
                self.assertIn("merge-android-slot", r_and.stderr)
                self.assertFalse((receipts / f"{sha}.json").exists())

            # 3. CLI `record --gate real_bubble_5a --status PARTIAL` remains allowed for verify-real-bubble-suite.sh!
            r_rb_partial = run_cmd(
                [
                    sys.executable,
                    str(ATTEST_TOOL),
                    "record",
                    "--repo",
                    str(repo),
                    "--receipts-dir",
                    str(receipts),
                    "--gate",
                    "real_bubble_5a",
                    "--status",
                    "PARTIAL",
                    "--commit",
                    sha,
                    "--runner",
                    "scripts/verify-real-bubble-suite.sh",
                    "--metrics-json",
                    json.dumps(valid_real_bubble_partial_metrics()),
                ],
                cwd=repo,
                check=False,
            )
            self.assertEqual(r_rb_partial.returncode, 0, r_rb_partial.stderr)
            rec = json.loads((receipts / f"{sha}.json").read_text(encoding="utf-8"))
            self.assertEqual(rec["gates"]["real_bubble_5a"]["status"], "PARTIAL")

    def test_visual_audit_report_rejects_negations_and_allows_benign_zero_summaries(self) -> None:
        sheets = [
            "android/android_emu_sheet.png",
            "web-chromium/contact_sheet_part1.png",
            "web-webkit/contact_sheet_part1.png",
        ]
        sheet_block = "\n".join(f"- `{s}`: clean" for s in sheets)

        # 1. Negation sign-offs MUST be rejected BOTH as forbidden markers AND missing Stage 1 / Stage 2 approvals!
        neg_dual = "\n".join([
            "# Audit",
            sheet_block,
            "- Stage 1 (Neon): NOT APPROVED",
            "- Stage 2 (Coordinator): 尚未通过",
        ])
        errs_dual = gate_attestation._validate_visual_audit_report(neg_dual, sheets)
        self.assertTrue(any("NOT APPROVED" in e for e in errs_dual), errs_dual)
        self.assertTrue(any("尚未通过" in e for e in errs_dual), errs_dual)
        self.assertTrue(any("Stage 1" in e for e in errs_dual), errs_dual)
        self.assertTrue(any("Stage 2" in e for e in errs_dual), errs_dual)

        neg_phrases = [
            "NOT APPROVED",
            "NOT PASSED",
            "NOT SIGNED",
            "NOT OK",
            "NOT VERIFIED",
            "DISAPPROVED",
            "REJECTED",
            "UNAPPROVED",
            "尚未通过",
            "未能通过",
            "未获通过",
            "不可通过",
            "不予通过",
            "未签字",
            "拒绝通过",
            "驳回",
            "待定",
        ]
        for phrase in neg_phrases:
            with self.subTest(neg_phrase=phrase):
                rep = "\n".join([
                    "# Audit",
                    sheet_block,
                    f"- Stage 1 (Neon): {phrase}",
                    "- Stage 2 (Coordinator): APPROVED",
                ])
                errs = gate_attestation._validate_visual_audit_report(rep, sheets)
                self.assertTrue(errs, f"expected rejection for negation phrase {phrase!r}")
                self.assertTrue(any("Stage 1" in e for e in errs), f"negated Stage 1 must not approve ({phrase!r}): {errs}")

        # 2. Positive zero-violation summaries MUST pass cleanly!
        benign_summary_report = "\n".join([
            "# 5A Visual Audit",
            "- Summary: 0 FAIL, 0 failed, `0` FAIL, **0 FAIL**, FAIL: 0, Failed: 0, FAIL (0)",
            "- 汇总：零 FAIL，0 项未通过，无未通过项，0 处待审，未通过：0，待审：0",
            sheet_block,
            "- Stage 1 (Neon): 0 FAIL，无未通过项，已签字 PASS",
            "- Stage 2 (Coordinator): 零 FAIL，复核通过 APPROVED",
        ])
        self.assertEqual(
            gate_attestation._validate_visual_audit_report(benign_summary_report, sheets),
            [],
        )

        # 3. Non-zero failures, index-0 failures, prose after FAIL: 0, and TBD/TODO/REJECTED remain HARD BLOCKED!
        for bad_line in (
            "Summary: 1 FAIL",
            "Summary: 10 FAIL",
            "Summary: 0.5 FAIL",
            "case 0 FAIL",
            "#0 FAIL",
            "case_3: FAIL: 0 bubbles detected",
            "0 FAIL, 1 failed",
            "第 0 项未通过",
            "非零 FAIL",
            "not 0 FAIL",
            "1 项未通过",
            "10 项未通过",
            "2 处待审",
            "0 TBD",
            "0 TODO",
            "0 REJECTED",
        ):
            with self.subTest(bad_line=bad_line):
                rep = "\n".join([
                    "# Audit",
                    sheet_block,
                    f"- {bad_line}",
                    "- Stage 1 (Neon): PASS",
                    "- Stage 2 (Coordinator): APPROVED",
                ])
                errs = gate_attestation._validate_visual_audit_report(rep, sheets)
                self.assertTrue(errs, f"expected hard block for {bad_line!r}")

        # 4. '无未通过项' alone without an actual approval word must NOT satisfy Stage 1 sign-off!
        no_verb_rep = "\n".join([
            "# Audit",
            sheet_block,
            "- Stage 1 (Neon): 无未通过项",
            "- Stage 2 (Coordinator): APPROVED",
        ])
        no_verb_errs = gate_attestation._validate_visual_audit_report(no_verb_rep, sheets)
        self.assertTrue(any("Stage 1" in e for e in no_verb_errs), no_verb_errs)

    def test_real_bubble_5a_runner_partial_receipt_and_dual_visual_audit_signoff_e2e(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-runner-rb5a-") as td:
            root = Path(td)
            repo = init_temp_repo(root)
            receipts = root / "receipts"
            (repo / "scripts" / "lib").mkdir(parents=True, exist_ok=True)
            (repo / "web" / "reader").mkdir(parents=True, exist_ok=True)
            (repo / "internal" / "httpserver" / "static" / "reader_dist" / "models").mkdir(parents=True, exist_ok=True)

            shutil.copy2(SCRIPTS_DIR / "verify-real-bubble-suite.sh", repo / "scripts" / "verify-real-bubble-suite.sh")
            copy_gate_lib_files(repo)
            shutil.copy2(LIB_DIR / "real_bubble_ratchet.py", repo / "scripts" / "lib" / "real_bubble_ratchet.py")
            os.chmod(repo / "scripts" / "verify-real-bubble-suite.sh", 0o755)
            (repo / "internal" / "httpserver" / "static" / "reader_dist" / "models" / "bubble_core.wasm").write_bytes(
                b"\x00asm\x01\x00\x00\x00"
            )

            # Stub Web real_bubble_visual.e2e.py: emits 2 sheets for chromium, 1 sheet for webkit + clean results.json
            (repo / "web" / "reader" / "real_bubble_visual.e2e.py").write_text(
                "import argparse, json\n"
                "from pathlib import Path\n"
                "p = argparse.ArgumentParser()\n"
                "p.add_argument('--server-bin')\n"
                "p.add_argument('--corpus-dir')\n"
                "p.add_argument('--out-dir', required=True)\n"
                "p.add_argument('--browser', required=True)\n"
                "p.add_argument('--commit-sha')\n"
                "p.add_argument('--require-corpus', action='store_true')\n"
                "p.add_argument('--no-ratchet', action='store_true')\n"
                "p.add_argument('--ratchet-baseline', default='')\n"
                "a, _ = p.parse_known_args()\n"
                "out = Path(a.out_dir)\n"
                "out.mkdir(parents=True, exist_ok=True)\n"
                "parts = 2 if a.browser == 'chromium' else 1\n"
                "sheets = []\n"
                "for idx in range(1, parts + 1):\n"
                "    fn = f'contact_sheet_part{idx}.png'\n"
                "    (out / fn).write_bytes(b'\\x89PNG\\r\\n\\x1a\\nstub')\n"
                "    sheets.append({'file': fn})\n"
                "(out / 'results.json').write_text(json.dumps({\n"
                "    'browser': a.browser,\n"
                "    'passed': True,\n"
                "    'pageErrors': [],\n"
                "    'pageCrashes': 0,\n"
                "    'workerErrors': [],\n"
                "    'circuitBreakerTripped': False,\n"
                "    'samePageRefetches': 0,\n"
                "    'wasmFetches': 1,\n"
                "    'modelFetches': 1,\n"
                "    'conflicts': {\n"
                "        'skipped': False,\n"
                "        'passed': True,\n"
                "        'checks': {\n"
                "            'C1': {'passed': True},\n"
                "            'C2': {'passed': True},\n"
                "            'C3': {'passed': True},\n"
                "            'C5': {'passed': True},\n"
                "        },\n"
                "    },\n"
                "    'results': [],\n"
                "    'contactSheets': sheets,\n"
                "}), encoding='utf-8')\n",
                encoding="utf-8",
            )
            # Stub Android verify-android-real-bubble.sh: emits android_emu_sheet.png + clean summary JSON
            (repo / "scripts" / "verify-android-real-bubble.sh").write_text(
                "#!/usr/bin/env bash\n"
                "set -euo pipefail\n"
                "out=''\n"
                "while [[ $# -gt 0 ]]; do\n"
                "  if [[ \"$1\" == '--out-dir' ]]; then out=\"$2\"; shift 2; else shift; fi\n"
                "done\n"
                "mkdir -p \"$out\"\n"
                "printf '\\x89PNG\\r\\n\\x1a\\nstub' > \"$out/android_emu_sheet.png\"\n"
                "cat > \"$out/android_real_bubble_summary.json\" <<'JSON'\n"
                "{\"passed\":true,\"crashes\":0,\"fatalErrors\":0,\"anrs\":0,\"ooms\":0,\"circuitBreakerTripped\":false,\"modeA\":{\"passed\":true},\"modeB\":{\"passed\":true},\"cases\":[]}\n"
                "JSON\n",
                encoding="utf-8",
            )
            os.chmod(repo / "scripts" / "verify-android-real-bubble.sh", 0o755)
            run_cmd(["git", "add", "."], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "chore: stub real bubble suite"], cwd=repo)
            sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            corpus_dir = root / "corpus"
            corpus_dir.mkdir()
            (corpus_dir / "manifest.json").write_text('{"cases": []}\n', encoding="utf-8")
            fake_server = root / "fake-server"
            fake_server.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            os.chmod(fake_server, 0o755)
            out_dir = root / "rb-out"
            env = git_env({
                "MA_GATE_RECEIPTS_DIR": str(receipts),
                "PYTHON_BIN": sys.executable,
            })

            expected_sheets = [
                "android/android_emu_sheet.png",
                "web-chromium/contact_sheet_part1.png",
                "web-chromium/contact_sheet_part2.png",
                "web-webkit/contact_sheet_part1.png",
            ]

            def write_audit(name: str, body: str) -> Path:
                p = root / name
                p.write_text(body, encoding="utf-8")
                return p

            valid_audit_body = "\n".join([
                "# 5A Real-Manga Bubble Visual Audit Report",
                "",
                "- Summary: 0 FAIL, 0 failed, 零 FAIL, 0 项未通过, 无未通过项, 0 处待审",
                "",
                "## Contact Sheets Inspected (100%)",
                "- `android/android_emu_sheet.png`: clean edges, zero clip, PASS",
                "- `web-chromium/contact_sheet_part1.png`: clean cutout, PASS",
                "- `web-chromium/contact_sheet_part2.png`: clean cutout, PASS",
                "- `web-webkit/contact_sheet_part1.png`: clean cutout, PASS",
                "",
                "## Dual-Stage AI Sign-Off",
                "- 一级视觉审查（Neon / Verify）：全部 4 张拼图逐张审阅通过，0 FAIL，已签字 PASS",
                "- 二级独立复核（主控 / Coordinator）：独立复核 Neon 全部拼图无异常，无未通过项，复核通过 APPROVED",
                "",
            ])
            valid_audit = write_audit("valid-audit.md", valid_audit_body)

            # 1a. Empty signing BEFORE any receipt / attestation key exists MUST be refused!
            r_empty = run_cmd(
                [
                    "bash", "scripts/verify-real-bubble-suite.sh",
                    "--sign-visual-audit", str(valid_audit),
                    "--receipts-dir", str(receipts),
                ],
                cwd=repo,
                env=env,
                check=False,
            )
            self.assertNotEqual(r_empty.returncode, 0, "sign-visual-audit without prior PARTIAL receipt must fail")
            self.assertIn("--record-receipt first", r_empty.stderr)

            # 1b. Existing receipt containing only fast_ci (key exists, real_bubble_5a missing) MUST also be refused!
            gate_attestation.record_attested_receipt(
                repo, "fast_ci", "PASS", valid_fast_ci_metrics(), commit=sha, receipts_dir=receipts
            )
            r_no_rb = run_cmd(
                [
                    "bash", "scripts/verify-real-bubble-suite.sh",
                    "--sign-visual-audit", str(valid_audit),
                    "--receipts-dir", str(receipts),
                ],
                cwd=repo,
                env=env,
                check=False,
            )
            self.assertNotEqual(r_no_rb.returncode, 0, "sign-visual-audit without real_bubble_5a entry must fail")
            self.assertIn("No existing real_bubble_5a PARTIAL receipt", r_no_rb.stderr)

            # 2. Run verify-real-bubble-suite.sh --record-receipt -> emits PARTIAL receipt with all 4 contact sheets!
            r_run = run_cmd(
                [
                    "bash", "scripts/verify-real-bubble-suite.sh",
                    "--browser", "both",
                    "--with-android",
                    "--require-corpus",
                    "--corpus-dir", str(corpus_dir),
                    "--server-bin", str(fake_server),
                    "--out-dir", str(out_dir),
                    "--record-receipt",
                    "--receipts-dir", str(receipts),
                ],
                cwd=repo,
                env=env,
                check=False,
            )
            self.assertEqual(r_run.returncode, 0, r_run.stdout + r_run.stderr)
            rfile = receipts / f"{sha}.json"
            self.assertTrue(rfile.is_file())
            rec_partial = json.loads(rfile.read_text(encoding="utf-8"))
            rb_entry = rec_partial["gates"]["real_bubble_5a"]
            self.assertEqual(rb_entry["status"], "PARTIAL")
            self.assertEqual(rb_entry["metrics"]["contact_sheets"], expected_sheets)
            self.assertEqual(rb_entry["metrics"]["contact_sheets_total"], 4)
            self.assertIs(rb_entry["metrics"]["visual_audit_signed"], False)
            self.assertEqual(rb_entry["metrics"]["visual_audit_stage"], "awaiting_visual_audit")

            # verify_receipts MUST reject PARTIAL and instruct --sign-visual-audit
            ok, _, _, failed, reasons, _ = gate_attestation.verify_receipts(receipts, sha, ["real_bubble_5a"], repo=repo)
            self.assertFalse(ok)
            self.assertEqual(failed, ["real_bubble_5a"])
            self.assertIn("--sign-visual-audit", reasons["real_bubble_5a"])

            # 3. Negative sign-visual-audit checks: missing sheet, substring trick, missing stage 1/2, combined line, forbidden FAIL/pending
            neg_reports: list[tuple[str, str, str]] = [
                (
                    "missing_one_sheet",
                    valid_audit_body.replace("- `web-webkit/contact_sheet_part1.png`: clean cutout, PASS\n", ""),
                    "web-webkit/contact_sheet_part1.png",
                ),
                (
                    "substring_sheet_trick",
                    valid_audit_body.replace("web-webkit/contact_sheet_part1.png", "web-webkit/contact_sheet_part10.png"),
                    "web-webkit/contact_sheet_part1.png",
                ),
                (
                    "missing_stage2",
                    "\n".join(ln for ln in valid_audit_body.splitlines() if "Coordinator" not in ln),
                    "Stage 2",
                ),
                (
                    "missing_stage1_even_when_stage2_mentions_neon",
                    "\n".join(ln for ln in valid_audit_body.splitlines() if "一级视觉审查" not in ln),
                    "Stage 1",
                ),
                (
                    "combined_single_line_signoff",
                    "\n".join([
                        "- `android/android_emu_sheet.png`",
                        "- `web-chromium/contact_sheet_part1.png`",
                        "- `web-chromium/contact_sheet_part2.png`",
                        "- `web-webkit/contact_sheet_part1.png`",
                        "- 一级 Neon 与 二级 Coordinator 联合签字 PASS",
                    ]),
                    "distinct lines",
                ),
                (
                    "contains_fail_word",
                    valid_audit_body + "\n- Extra note: minor FAIL observed\n",
                    "FAIL",
                ),
                (
                    "contains_zh_pending",
                    valid_audit_body + "\n- 备注：待审\n",
                    "待审",
                ),
                (
                    "contains_unchecked_box",
                    valid_audit_body + "\n- [ ] remaining manual check\n",
                    "unchecked",
                ),
                (
                    "negated_dual_signoff",
                    "\n".join([
                        "- `android/android_emu_sheet.png`",
                        "- `web-chromium/contact_sheet_part1.png`",
                        "- `web-chromium/contact_sheet_part2.png`",
                        "- `web-webkit/contact_sheet_part1.png`",
                        "- Stage 1 (Neon): NOT APPROVED",
                        "- Stage 2 (Coordinator): 尚未通过",
                    ]),
                    "NOT APPROVED",
                ),
            ]
            for label, body, expect_err in neg_reports:
                with self.subTest(case=label):
                    bad_rep = write_audit(f"bad-{label}.md", body)
                    res_bad = run_cmd(
                        [
                            "bash", "scripts/verify-real-bubble-suite.sh",
                            "--sign-visual-audit", str(bad_rep),
                            "--out-dir", str(out_dir),
                            "--receipts-dir", str(receipts),
                        ],
                        cwd=repo,
                        env=env,
                        check=False,
                    )
                    self.assertNotEqual(res_bad.returncode, 0, f"expected reject for {label}")
                    self.assertIn(expect_err, res_bad.stderr, f"unexpected stderr for {label}: {res_bad.stderr}")
                    still = json.loads(rfile.read_text(encoding="utf-8"))
                    self.assertEqual(still["gates"]["real_bubble_5a"]["status"], "PARTIAL")

            # Missing physical sheet in --out-dir must also reject!
            empty_out = root / "empty-out"
            empty_out.mkdir()
            r_bad_dir = run_cmd(
                [
                    "bash", "scripts/verify-real-bubble-suite.sh",
                    "--sign-visual-audit", str(valid_audit),
                    "--out-dir", str(empty_out),
                    "--receipts-dir", str(receipts),
                ],
                cwd=repo,
                env=env,
                check=False,
            )
            self.assertNotEqual(r_bad_dir.returncode, 0)
            self.assertIn("missing or empty", r_bad_dir.stderr)

            # Dirty worktree must reject sign-visual-audit!
            (repo / "dirty_untracked.txt").write_text("wip\n", encoding="utf-8")
            r_dirty = run_cmd(
                [
                    "bash", "scripts/verify-real-bubble-suite.sh",
                    "--sign-visual-audit", str(valid_audit),
                    "--receipts-dir", str(receipts),
                ],
                cwd=repo,
                env=env,
                check=False,
            )
            self.assertNotEqual(r_dirty.returncode, 0)
            self.assertIn("dirty", r_dirty.stderr)
            (repo / "dirty_untracked.txt").unlink()

            # Tampered PARTIAL receipt HMAC MUST refuse sign-visual-audit!
            orig_partial_text = rfile.read_text(encoding="utf-8")
            tampered_partial = json.loads(orig_partial_text)
            orig_sig = tampered_partial["gates"]["real_bubble_5a"]["hmac_sha256"]
            tampered_partial["gates"]["real_bubble_5a"]["hmac_sha256"] = ("0" if orig_sig[0] != "0" else "1") + orig_sig[1:]
            rfile.write_text(json.dumps(tampered_partial), encoding="utf-8")
            r_bad_sig = run_cmd(
                [
                    "bash", "scripts/verify-real-bubble-suite.sh",
                    "--sign-visual-audit", str(valid_audit),
                    "--receipts-dir", str(receipts),
                ],
                cwd=repo,
                env=env,
                check=False,
            )
            self.assertNotEqual(r_bad_sig.returncode, 0, "tampered PARTIAL receipt must refuse sign-visual-audit")
            self.assertIn("HMAC-SHA256", r_bad_sig.stderr)
            rfile.write_text(orig_partial_text, encoding="utf-8")

            # 4. Valid 100%-coverage dual-signed audit promotes PARTIAL -> PASS and passes verify_receipts!
            r_pass = run_cmd(
                [
                    "bash", "scripts/verify-real-bubble-suite.sh",
                    "--sign-visual-audit", str(valid_audit),
                    "--out-dir", str(out_dir),
                    "--receipts-dir", str(receipts),
                ],
                cwd=repo,
                env=env,
                check=False,
            )
            self.assertEqual(r_pass.returncode, 0, r_pass.stdout + r_pass.stderr)
            rec_pass = json.loads(rfile.read_text(encoding="utf-8"))
            promoted = rec_pass["gates"]["real_bubble_5a"]
            self.assertEqual(promoted["status"], "PASS")
            self.assertIs(promoted["metrics"]["visual_audit_signed"], True)
            self.assertEqual(promoted["metrics"]["visual_audit_stage"], "signed")
            self.assertEqual(promoted["metrics"]["visual_audit_sheets_verified"], 4)
            self.assertEqual(
                promoted["metrics"]["visual_audit_report_sha256"],
                hashlib.sha256(valid_audit.read_bytes()).hexdigest(),
            )
            self.assertEqual(promoted["metrics"]["visual_audit_report_name"], "valid-audit.md")

            ok, passed, _, failed, reasons, _ = gate_attestation.verify_receipts(
                receipts, sha, ["real_bubble_5a"], repo=repo
            )
            self.assertTrue(ok, f"expected promoted PASS receipt to verify, got failed={failed} reasons={reasons}")
            self.assertEqual(passed, ["real_bubble_5a"])

            # 5. Tampering ANY promoted field breaks HMAC verification!
            tampered = json.loads(rfile.read_text(encoding="utf-8"))
            tampered["gates"]["real_bubble_5a"]["metrics"]["visual_audit_report_name"] = "forged.md"
            rfile.write_text(json.dumps(tampered), encoding="utf-8")
            ok_tamper, _, _, failed_t, reasons_t, _ = gate_attestation.verify_receipts(
                receipts, sha, ["real_bubble_5a"], repo=repo
            )
            self.assertFalse(ok_tamper)
            self.assertEqual(failed_t, ["real_bubble_5a"])
            self.assertIn("hmac_sha256", reasons_t["real_bubble_5a"])


class PartialAndLegacyGcpReceiptTests(unittest.TestCase):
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

    def test_legacy_go_fuzz_receipt_backward_compatibility(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-v33-legacy-") as td:
            root = Path(td)
            repo = init_temp_repo(root)
            receipts = root / "receipts"
            sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            # 1. Legacy v3.2 PASS receipt on disk (NO passed_stages / failed_stages, skipped=["cpp-fuzz", "apk"])
            #    must infer ALL 6 go-fuzz:* + soak + docker as passed (without schema error and WITHOUT falsely
            #    granting the newer v3.4 "resource-matrix" stage)!
            write_raw_signed_gate(
                repo,
                receipts,
                sha,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "1" * 64,
                    "skipped_stages": ["cpp-fuzz", "apk"],
                },
            )
            # Non-resource-matrix files (natsort + scanner) pass cleanly on legacy v3.2 receipt.
            vr_ok = gate_attestation.verify_receipts_with_details(
                receipts,
                sha,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/natsort/sort.go", "internal/scanner/manager.go"],
            )
            self.assertTrue(vr_ok["verified"], vr_ok)
            self.assertEqual(vr_ok["missing_gcp_stages"], [])
            self.assertEqual(vr_ok["failed_gcp_stages"], [])
            self.assertEqual(
                vr_ok["covered_gcp_stages"],
                [
                    "go-fuzz:archive",
                    "go-fuzz:extmeta",
                    "go-fuzz:natsort",
                    "go-fuzz:kobo",
                    "go-fuzz:cd2watch",
                    "soak",
                    "docker",
                ],
            )
            # Resource-matrix files report ONLY "resource-matrix" missing (never falsely covered by v3.2 receipt).
            vr_need_rm = gate_attestation.verify_receipts_with_details(
                receipts,
                sha,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/archive/zip.go", "internal/cjk/cjk.go"],
            )
            self.assertFalse(vr_need_rm["verified"])
            self.assertEqual(vr_need_rm["missing_gcp_stages"], ["resource-matrix"])
            self.assertEqual(
                vr_need_rm["covered_gcp_stages"],
                [
                    "go-fuzz:archive",
                    "go-fuzz:extmeta",
                    "go-fuzz:kobo",
                    "go-fuzz:cd2watch",
                    "go-fuzz:cjk",
                    "soak",
                    "docker",
                ],
            )

            # 2. Legacy v3.2 PASS receipt skipping "go-fuzz" must expand to all 6 go-fuzz:* skipped!
            write_raw_signed_gate(
                repo,
                receipts,
                sha,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "2" * 64,
                    "skipped_stages": ["go-fuzz", "cpp-fuzz", "apk"],
                },
            )
            vr_skip = gate_attestation.verify_receipts_with_details(
                receipts,
                sha,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/cjk/cjk_unicode_test.go"],
            )
            self.assertFalse(vr_skip["verified"])
            self.assertEqual(vr_skip["failed_gates"], ["gcp_arm64_heavy"])
            self.assertEqual(vr_skip["missing_gcp_stages"], ["go-fuzz:cjk"])

            # 3. Same-commit accumulation on top of legacy v3.2 PASS receipt preserves inferred soak+docker!
            _, merged_payload = gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "3" * 64,
                    "passed_stages": ["go-fuzz:cjk"],
                    "failed_stages": [],
                },
                commit=sha,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            m_entry = merged_payload["gates"]["gcp_arm64_heavy"]
            self.assertEqual(m_entry["status"], "PASS")
            self.assertEqual(m_entry["metrics"]["passed_stages"], ["go-fuzz:cjk", "soak", "docker"])
            self.assertEqual(m_entry["metrics"]["failed_stages"], [])

            # 4. Legacy "go-fuzz" shorthand inside passed_stages expands to all 6 go-fuzz:*
            passed_set, failed_set, _, errs = gate_attestation._extract_gcp_heavy_stage_sets(
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "4" * 64,
                    "passed_stages": ["go-fuzz"],
                    "failed_stages": [],
                },
                status="PASS",
            )
            self.assertEqual(errs, [])
            self.assertEqual(passed_set, set(gate_attestation.GCP_GO_FUZZ_SUBSTAGES))
            self.assertEqual(failed_set, set())

    def test_1a_partial_receipt_same_commit_accumulation_cross_commit_inheritance_and_anti_masking(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-v33-1a-partial-") as td:
            root = Path(td)
            repo = init_temp_repo(root)
            receipts = root / "receipts"
            base_sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            def commit_files(files: dict[str, str], msg: str) -> str:
                for rel, body in files.items():
                    p = repo / rel
                    p.parent.mkdir(parents=True, exist_ok=True)
                    p.write_text(body, encoding="utf-8")
                    run_cmd(["git", "add", rel], cwd=repo)
                run_cmd(["git", "commit", "-q", "-m", msg], cwd=repo)
                return run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            # Commit C1 touches archive + natsort + kobo
            c1 = commit_files(
                {
                    "internal/archive/zip.go": "package archive\n",
                    "internal/natsort/fuzz_test.go": "package natsort\n",
                    "internal/kobo/sync.go": "package kobo\n",
                },
                "feat: touch archive, natsort test, kobo",
            )
            # Required stages on base..C1: go-fuzz:archive, go-fuzz:natsort, go-fuzz:kobo, soak, docker

            # A. Invalid PARTIAL / PASS recording preconditions MUST be rejected with AttestationError!
            invalid_cases: list[tuple[str, dict[str, object]]] = [
                # cleanup_verified != True MUST ALWAYS be rejected for both PARTIAL and PASS!
                (
                    "PARTIAL",
                    {
                        "remote_exit_code": 1,
                        "cleanup_verified": False,
                        "summary_sha256": "a" * 64,
                        "passed_stages": ["go-fuzz:archive"],
                        "failed_stages": ["go-fuzz:kobo"],
                    },
                ),
                (
                    "PASS",
                    {
                        "remote_exit_code": 0,
                        "cleanup_verified": False,
                        "summary_sha256": "a" * 64,
                        "passed_stages": ["go-fuzz:archive"],
                        "failed_stages": [],
                    },
                ),
                # PARTIAL with empty passed_stages
                (
                    "PARTIAL",
                    {
                        "remote_exit_code": 1,
                        "cleanup_verified": True,
                        "summary_sha256": "a" * 64,
                        "passed_stages": [],
                        "failed_stages": ["go-fuzz:kobo"],
                    },
                ),
                # Overlapping passed_stages & failed_stages
                (
                    "PARTIAL",
                    {
                        "remote_exit_code": 1,
                        "cleanup_verified": True,
                        "summary_sha256": "a" * 64,
                        "passed_stages": ["go-fuzz:archive", "go-fuzz:kobo"],
                        "failed_stages": ["go-fuzz:kobo"],
                    },
                ),
                # Missing summary_sha256 or bad remote_exit_code
                (
                    "PARTIAL",
                    {
                        "remote_exit_code": 1,
                        "cleanup_verified": True,
                        "summary_sha256": "",
                        "passed_stages": ["go-fuzz:archive"],
                        "failed_stages": ["go-fuzz:kobo"],
                    },
                ),
                (
                    "PARTIAL",
                    {
                        "remote_exit_code": True,
                        "cleanup_verified": True,
                        "summary_sha256": "a" * 64,
                        "passed_stages": ["go-fuzz:archive"],
                        "failed_stages": ["go-fuzz:kobo"],
                    },
                ),
                # Unknown stage name
                (
                    "PARTIAL",
                    {
                        "remote_exit_code": 1,
                        "cleanup_verified": True,
                        "summary_sha256": "a" * 64,
                        "passed_stages": ["go-fuzz:nonexistent"],
                        "failed_stages": [],
                    },
                ),
                # PASS with non-empty failed_stages or non-zero exit code
                (
                    "PASS",
                    {
                        "remote_exit_code": 0,
                        "cleanup_verified": True,
                        "summary_sha256": "a" * 64,
                        "passed_stages": ["go-fuzz:archive"],
                        "failed_stages": ["go-fuzz:kobo"],
                    },
                ),
                (
                    "PASS",
                    {
                        "remote_exit_code": 1,
                        "cleanup_verified": True,
                        "summary_sha256": "a" * 64,
                        "passed_stages": ["go-fuzz:archive"],
                        "failed_stages": [],
                    },
                ),
            ]
            for st, bad_m in invalid_cases:
                with self.subTest(status=st, bad_m=bad_m):
                    with self.assertRaises(gate_attestation.AttestationError):
                        gate_attestation.record_attested_receipt(
                            repo, "gcp_arm64_heavy", st, bad_m, commit=c1, receipts_dir=receipts
                        )

            # B. Mint valid PARTIAL on C1 (go-fuzz:archive & go-fuzz:natsort PASS; go-fuzz:kobo & soak FAIL)
            _, p_c1 = gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PARTIAL",
                {
                    "remote_exit_code": 1,
                    "cleanup_verified": True,
                    "summary_sha256": "a" * 64,
                    "passed_stages": ["go-fuzz:natsort", "go-fuzz:archive"],
                    "failed_stages": ["go-fuzz:kobo", "soak"],
                },
                commit=c1,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            c1_entry = p_c1["gates"]["gcp_arm64_heavy"]
            self.assertEqual(c1_entry["status"], "PARTIAL")
            self.assertEqual(c1_entry["metrics"]["passed_stages"], ["go-fuzz:archive", "go-fuzz:natsort"])
            self.assertEqual(c1_entry["metrics"]["failed_stages"], ["go-fuzz:kobo", "soak"])
            self.assertEqual(len(c1_entry["metrics"]["skipped_stages"]), 7)

            # Unrecovered PARTIAL on head MUST FAIL compute-required-gates --verify-receipts --json
            res_c1_partial = self._run_gates(
                repo, receipts, ["--base", base_sha, "--head", c1, "--tag", "v4.8.0", "--verify-receipts", "--json"]
            )
            self.assertEqual(res_c1_partial.returncode, 1)
            d_c1_p = json.loads(res_c1_partial.stdout)
            self.assertFalse(d_c1_p["verified"])
            self.assertIn("gcp_arm64_heavy", d_c1_p["failed_gates"])
            self.assertEqual(
                d_c1_p["required_gcp_stages"],
                ["go-fuzz:archive", "go-fuzz:natsort", "go-fuzz:kobo", "soak", "resource-matrix", "docker"],
            )
            self.assertEqual(d_c1_p["covered_gcp_stages"], ["go-fuzz:archive", "go-fuzz:natsort"])
            self.assertEqual(d_c1_p["failed_gcp_stages"], ["go-fuzz:kobo", "soak"])
            self.assertEqual(d_c1_p["missing_gcp_stages"], ["go-fuzz:kobo", "soak", "resource-matrix", "docker"])
            self.assertEqual(d_c1_p["inherited_gcp_stages"], {})
            self.assertEqual(
                d_c1_p["gate_commands"]["gcp_arm64_heavy"],
                "run-release-heavy-verify.sh --go-fuzz-packages kobo --skip-cpp-fuzz --skip-apk",
            )

            # C. Same-commit accumulation step 1: passing ONLY go-fuzz:kobo leaves soak in failed_stages -> STILL PARTIAL!
            _, p_c1_step2 = gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "b" * 64,
                    "passed_stages": ["go-fuzz:kobo"],
                    "failed_stages": [],
                },
                commit=c1,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            e2 = p_c1_step2["gates"]["gcp_arm64_heavy"]
            self.assertEqual(e2["status"], "PARTIAL")
            self.assertEqual(e2["metrics"]["passed_stages"], ["go-fuzz:archive", "go-fuzz:natsort", "go-fuzz:kobo"])
            self.assertEqual(e2["metrics"]["failed_stages"], ["soak"])

            # Same-commit accumulation step 2: passing soak + resource-matrix + docker clears failed_stages -> upgrades to PASS!
            _, p_c1_step3 = gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "c" * 64,
                    "passed_stages": ["soak", "resource-matrix", "docker"],
                    "failed_stages": [],
                },
                commit=c1,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            e3 = p_c1_step3["gates"]["gcp_arm64_heavy"]
            self.assertEqual(e3["status"], "PASS")
            self.assertEqual(
                e3["metrics"]["passed_stages"],
                ["go-fuzz:archive", "go-fuzz:natsort", "go-fuzz:kobo", "soak", "resource-matrix", "docker"],
            )
            self.assertEqual(e3["metrics"]["failed_stages"], [])
            vr_c1_ok = gate_attestation.verify_receipts_with_details(
                receipts,
                c1,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/archive/zip.go", "internal/natsort/fuzz_test.go", "internal/kobo/sync.go"],
                base_ref=base_sha,
            )
            self.assertTrue(vr_c1_ok["verified"], vr_c1_ok)
            self.assertEqual(vr_c1_ok["missing_gcp_stages"], [])
            self.assertEqual(vr_c1_ok["failed_gcp_stages"], [])

            # Same-commit regression: if a newly failed stage was previously passed, it is removed from passed_stages!
            _, p_c1_reg = gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PARTIAL",
                {
                    "remote_exit_code": 1,
                    "cleanup_verified": True,
                    "summary_sha256": "d" * 64,
                    "passed_stages": ["go-fuzz:archive"],
                    "failed_stages": ["go-fuzz:kobo"],
                },
                commit=c1,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            e_reg = p_c1_reg["gates"]["gcp_arm64_heavy"]
            self.assertEqual(e_reg["status"], "PARTIAL")
            self.assertNotIn("go-fuzz:kobo", e_reg["metrics"]["passed_stages"])
            self.assertEqual(e_reg["metrics"]["failed_stages"], ["go-fuzz:kobo"])

            # D. Cross-commit inheritance from PARTIAL ancestor (C1_p -> C2 fixes internal/kobo/sync.go):
            run_cmd(["git", "checkout", "-q", base_sha], cwd=repo)
            c_part_anc = commit_files(
                {
                    "internal/archive/zip.go": "package archive // v2\n",
                    "internal/natsort/fuzz_test.go": "package natsort // v2\n",
                    "internal/kobo/sync.go": "package kobo // v2\n",
                },
                "feat: partial anc",
            )
            gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PARTIAL",
                {
                    "remote_exit_code": 1,
                    "cleanup_verified": True,
                    "summary_sha256": "e" * 64,
                    "passed_stages": ["go-fuzz:archive", "go-fuzz:natsort", "resource-matrix"],
                    "failed_stages": ["go-fuzz:kobo"],
                },
                commit=c_part_anc,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            c_kobo_fix = commit_files(
                {"internal/kobo/sync.go": "package kobo // v3 fixed\n"},
                "fix: kobo sync",
            )
            res_c2 = self._run_gates(
                repo,
                receipts,
                ["--base", base_sha, "--head", c_kobo_fix, "--tag", "v4.8.0", "--verify-receipts", "--json"],
            )
            self.assertEqual(res_c2.returncode, 1)
            d_c2 = json.loads(res_c2.stdout)
            self.assertEqual(
                d_c2["inherited_gcp_stages"],
                {"go-fuzz:archive": c_part_anc, "go-fuzz:natsort": c_part_anc, "resource-matrix": c_part_anc},
            )
            self.assertEqual(d_c2["covered_gcp_stages"], ["go-fuzz:archive", "go-fuzz:natsort", "resource-matrix"])
            self.assertEqual(d_c2["missing_gcp_stages"], ["go-fuzz:kobo", "soak", "docker"])
            self.assertEqual(d_c2["failed_gcp_stages"], [])

            # Run ONLY go-fuzz:kobo + soak + docker on c_kobo_fix -> combines with inherited archive+natsort+resource-matrix -> PASS!
            gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "f" * 64,
                    "passed_stages": ["go-fuzz:kobo", "soak", "docker"],
                    "failed_stages": [],
                },
                commit=c_kobo_fix,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            vr_c2_ok = gate_attestation.verify_receipts_with_details(
                receipts,
                c_kobo_fix,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/archive/zip.go", "internal/natsort/fuzz_test.go", "internal/kobo/sync.go"],
                base_ref=base_sha,
            )
            self.assertTrue(vr_c2_ok["verified"], vr_c2_ok)
            self.assertEqual(
                vr_c2_ok["inherited_gcp_stages"],
                {"go-fuzz:archive": c_part_anc, "go-fuzz:natsort": c_part_anc, "resource-matrix": c_part_anc},
            )
            self.assertEqual(vr_c2_ok["missing_gcp_stages"], [])

            # E. ANTI-MASKING: failing go-fuzz:kobo on <anc> MUST block inheriting go-fuzz:kobo: PASS
            #    from <grandparent> even when <head> only edits README.md!
            run_cmd(["git", "checkout", "-q", base_sha], cwd=repo)
            gp = commit_files({"internal/kobo/sync.go": "package kobo // gp\n"}, "feat: gp kobo")
            gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "1" * 64,
                    "passed_stages": ["go-fuzz:kobo", "soak", "docker"],
                    "failed_stages": [],
                },
                commit=gp,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            anc = commit_files({"docs/anc.md": "anc note\n"}, "docs: anc")
            gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PARTIAL",
                {
                    "remote_exit_code": 1,
                    "cleanup_verified": True,
                    "summary_sha256": "2" * 64,
                    "passed_stages": ["go-fuzz:archive"],
                    "failed_stages": ["go-fuzz:kobo"],
                },
                commit=anc,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            head_readme = commit_files({"README.md": "# Edited README only\n"}, "docs: readme only")
            vr_am = gate_attestation.verify_receipts_with_details(
                receipts,
                head_readme,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/kobo/sync.go", "docs/anc.md", "README.md"],
                base_ref=base_sha,
            )
            self.assertFalse(vr_am["verified"], "anti-masking must block grandparent go-fuzz:kobo PASS!")
            self.assertEqual(vr_am["missing_gates"], ["gcp_arm64_heavy"])
            self.assertIn("go-fuzz:kobo", vr_am["missing_gcp_stages"])
            self.assertNotIn("go-fuzz:kobo", vr_am["inherited_gcp_stages"])
            # Untouched skipped stages (soak, docker) that did NOT fail on anc can still legally inherit from gp
            self.assertEqual(vr_am["inherited_gcp_stages"], {"soak": gp, "docker": gp})

            # Anti-masking with cleanup_verified=False on ancestor MUST break walk for ALL stages!
            write_raw_signed_gate(
                repo,
                receipts,
                anc,
                "gcp_arm64_heavy",
                "PARTIAL",
                {
                    "remote_exit_code": 1,
                    "cleanup_verified": False,
                    "summary_sha256": "3" * 64,
                    "passed_stages": ["go-fuzz:archive"],
                    "failed_stages": ["go-fuzz:kobo"],
                },
            )
            vr_unclean = gate_attestation.verify_receipts_with_details(
                receipts,
                head_readme,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/kobo/sync.go", "docs/anc.md", "README.md"],
                base_ref=base_sha,
            )
            self.assertFalse(vr_unclean["verified"])
            self.assertEqual(vr_unclean["inherited_gcp_stages"], {})
            self.assertEqual(vr_unclean["missing_gcp_stages"], ["go-fuzz:kobo", "soak", "docker"])


if __name__ == "__main__":
    unittest.main()
