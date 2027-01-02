"""Tests for scripts/compute-required-gates.py blast-radius routing, auto-base, and inheritance."""

from __future__ import annotations

import importlib.util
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
    SCRIPTS_DIR,
    init_temp_repo,
    mock_github_runs_json,
    run_cmd,
    run_gates_cli,
    valid_canary_metrics,
    valid_fast_ci_metrics,
    valid_go_race_metrics,
    valid_real_bubble_partial_metrics,
    valid_real_bubble_pass_metrics,
    write_raw_signed_gate,
)


class ComputeRequiredGatesTests(unittest.TestCase):
    def _run_gates(
        self,
        repo: Path,
        receipts_dir: Path,
        extra_args: list[str],
        *,
        check: bool = True,
        env_extra: dict[str, str] | None = None,
    ) -> subprocess.CompletedProcess[str]:
        return run_gates_cli(repo, receipts_dir, extra_args, check=check, env_extra=env_extra)

    def test_record_receipt_cli_backdoor_is_removed(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-gates-nobackdoor-") as td:
            root = Path(td)
            repo = init_temp_repo(root)
            receipts = root / "receipts"
            head = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            for forbidden_args in (
                ["--record-receipt", "fast_ci", "--commit", head, "--status", "PASS", "--evidence", "ok"],
                ["--record-receipt", "fast_ci"],
                ["--status", "PASS"],
                ["--evidence", "fake"],
                ["--host", "fakehost"],
            ):
                res = self._run_gates(repo, receipts, forbidden_args, check=False)
                self.assertNotEqual(res.returncode, 0, f"removed CLI flag {forbidden_args} must fail!")
                self.assertIn("unrecognized arguments", res.stderr)

            # Text verify failure output must NOT advertise manual `--record-receipt` hints
            fail_txt = self._run_gates(repo, receipts, ["--head", head, "--verify-receipts"], check=False)
            self.assertEqual(fail_txt.returncode, 1)
            self.assertNotIn("compute-required-gates.py --record-receipt", fail_txt.stdout + fail_txt.stderr)

    def test_blast_radius_matrix_across_domains_and_tags(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-gates-matrix-") as td:
            root = Path(td)
            repo = init_temp_repo(root)
            receipts = root / "receipts"
            base = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            def commit_files(files: list[str], msg: str) -> str:
                for rel in files:
                    p = repo / rel
                    p.parent.mkdir(parents=True, exist_ok=True)
                    p.write_text(f"// {msg}\n", encoding="utf-8")
                    run_cmd(["git", "add", rel], cwd=repo)
                run_cmd(["git", "commit", "-q", "-m", msg], cwd=repo)
                return run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            # 1. Docs-only change without tag -> only fast_ci (no local_real_upgrade_canary)
            c_docs = commit_files(["docs/GUIDE.md"], "docs: update guide")
            r_docs_notag = json.loads(
                self._run_gates(repo, receipts, ["--base", base, "--head", c_docs, "--json"]).stdout
            )
            self.assertEqual(r_docs_notag["required_gates"], ["fast_ci"])

            # Docs-only change with patch tag v4.5.2 -> requires local_real_upgrade_canary with --tag
            r_docs_patch = json.loads(
                self._run_gates(repo, receipts, ["--base", base, "--head", c_docs, "--tag", "v4.5.2", "--json"]).stdout
            )
            self.assertEqual(r_docs_patch["required_gates"], ["fast_ci", "local_real_upgrade_canary"])
            self.assertEqual(r_docs_patch["required_gcp_stages"], [])
            self.assertEqual(r_docs_patch["recommended_gcp_skip_flags"], [])
            self.assertEqual(
                r_docs_patch["gate_commands"]["local_real_upgrade_canary"],
                "verify-local-upgrade-canary --with-live-25600 --tag v4.5.2",
            )

            # Same docs-only change on v4.6.0 has NO .0 tail special-case: gcp_arm64_heavy is NOT required!
            r_docs_zero = json.loads(
                self._run_gates(repo, receipts, ["--base", base, "--head", c_docs, "--tag", "v4.6.0", "--json"]).stdout
            )
            self.assertEqual(
                r_docs_zero["required_gates"],
                ["fast_ci", "local_real_upgrade_canary"],
            )
            self.assertEqual(r_docs_zero["required_gcp_stages"], [])
            self.assertEqual(r_docs_zero["recommended_gcp_skip_flags"], [])

            # 1b. buildinfo-only change on v4.6.0 -> go_race + canary, NO gcp_arm64_heavy (excluded from soak/docker)
            c_bi = commit_files(["internal/buildinfo/buildinfo.go"], "chore: bump version")
            r_bi = json.loads(
                self._run_gates(repo, receipts, ["--base", c_docs, "--head", c_bi, "--tag", "v4.6.0", "--json"]).stdout
            )
            self.assertEqual(r_bi["required_gates"], ["fast_ci", "go_race", "local_real_upgrade_canary"])
            self.assertEqual(r_bi["required_gcp_stages"], [])

            # 2. Fuzz-covered Go package (internal/natsort) -> go_race + gcp_arm64_heavy (5 dependent go-fuzz:* + soak + docker; excludes go-fuzz:cjk)
            c_go = commit_files(["internal/natsort/sort.go"], "fix: natsort")
            r_go = json.loads(
                self._run_gates(repo, receipts, ["--base", c_bi, "--head", c_go, "--tag", "v4.5.2", "--json"]).stdout
            )
            self.assertEqual(
                r_go["required_gates"],
                ["fast_ci", "go_race", "gcp_arm64_heavy", "local_real_upgrade_canary"],
            )
            self.assertEqual(
                r_go["required_gcp_stages"],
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
            self.assertEqual(
                r_go["recommended_gcp_skip_flags"],
                [
                    "--go-fuzz-packages",
                    "archive,extmeta,natsort,kobo,cd2watch",
                    "--skip-cpp-fuzz",
                    "--skip-resource-matrix",
                    "--skip-apk",
                ],
            )

            # 3. internal/database production code -> go-fuzz:kobo + soak + resource-matrix + docker
            c_db = commit_files(["internal/database/store.go"], "fix: db tx")
            r_db = json.loads(
                self._run_gates(repo, receipts, ["--base", c_go, "--head", c_db, "--tag", "v4.5.2", "--json"]).stdout
            )
            self.assertEqual(
                r_db["required_gates"],
                ["fast_ci", "go_race", "gcp_arm64_heavy", "local_real_upgrade_canary"],
            )
            self.assertEqual(r_db["required_gcp_stages"], ["go-fuzz:kobo", "soak", "resource-matrix", "docker"])
            self.assertEqual(
                r_db["recommended_gcp_skip_flags"],
                ["--go-fuzz-packages", "kobo", "--skip-cpp-fuzz", "--skip-apk"],
            )
            self.assertEqual(
                r_db["gate_commands"]["gcp_arm64_heavy"],
                "run-release-heavy-verify.sh --go-fuzz-packages kobo --skip-cpp-fuzz --skip-apk",
            )

            # 3b. internal/bangumi/** -> go-fuzz:extmeta + soak + resource-matrix + docker
            c_bgm = commit_files(["internal/bangumi/archive_index.go"], "fix: bangumi archive index")
            r_bgm = json.loads(
                self._run_gates(repo, receipts, ["--base", c_db, "--head", c_bgm, "--tag", "v4.5.2", "--json"]).stdout
            )
            self.assertEqual(
                r_bgm["required_gates"],
                ["fast_ci", "go_race", "gcp_arm64_heavy", "local_real_upgrade_canary"],
            )
            self.assertEqual(r_bgm["required_gcp_stages"], ["go-fuzz:extmeta", "soak", "resource-matrix", "docker"])

            # 3c. Non-fuzz internal package (internal/scanner) -> soak + docker only (skips all go-fuzz & resource-matrix)
            c_scan = commit_files(["internal/scanner/manager.go"], "fix: scanner")
            r_scan = json.loads(
                self._run_gates(repo, receipts, ["--base", c_bgm, "--head", c_scan, "--tag", "v4.5.2", "--json"]).stdout
            )
            self.assertEqual(r_scan["required_gcp_stages"], ["soak", "docker"])
            self.assertEqual(
                r_scan["recommended_gcp_skip_flags"],
                ["--skip-go-fuzz", "--skip-cpp-fuzz", "--skip-resource-matrix", "--skip-apk"],
            )
            self.assertEqual(
                r_scan["gate_commands"]["gcp_arm64_heavy"],
                "run-release-heavy-verify.sh --skip-go-fuzz --skip-cpp-fuzz --skip-resource-matrix --skip-apk",
            )

            # 4. Bubble JNI + WASM + host changes -> cpp_fuzz_60s, web_e2e_dual, real_bubble_5a, android_kvm_smoke, gcp_arm64_heavy (cpp-fuzz, apk), canary
            c_bubble = commit_files(
                [
                    "android/app/src/main/jni/bubble_detector_core.cpp",
                    "web/reader/host/NaturalBubbleStickerEngine.ts",
                    "web/reader/public/models/bubble_core.wasm",
                ],
                "feat: bubble core tweak",
            )
            r_bubble = json.loads(
                self._run_gates(repo, receipts, ["--base", c_scan, "--head", c_bubble, "--tag", "v4.5.2", "--json"]).stdout
            )
            self.assertEqual(
                r_bubble["required_gates"],
                [
                    "fast_ci",
                    "cpp_fuzz_60s",
                    "web_e2e_dual",
                    "real_bubble_5a",
                    "android_kvm_smoke",
                    "gcp_arm64_heavy",
                    "local_real_upgrade_canary",
                ],
            )
            self.assertEqual(r_bubble["required_gcp_stages"], ["cpp-fuzz", "apk"])

            # 5. Android reader overlay / NativeReaderActivity touches real_bubble_5a + android_kvm_smoke + gcp(apk)
            c_android_overlay = commit_files(
                ["android/app/src/main/java/io/github/xjogger/fakekomga115/NativeReaderActivity.kt"],
                "fix: reader overlay gesture",
            )
            r_overlay = json.loads(
                self._run_gates(repo, receipts, ["--base", c_bubble, "--head", c_android_overlay, "--tag", "v4.5.2", "--json"]).stdout
            )
            self.assertEqual(
                r_overlay["required_gates"],
                ["fast_ci", "real_bubble_5a", "android_kvm_smoke", "gcp_arm64_heavy", "local_real_upgrade_canary"],
            )
            self.assertEqual(r_overlay["required_gcp_stages"], ["apk"])

            # 6. Rename/move controlled file OUT of bubble directory -> MUST still trigger real_bubble_5a!
            run_cmd(["git", "mv", "web/reader/host/NaturalBubbleStickerEngine.ts", "docs/archived_engine.md"], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "refactor: move engine out"], cwd=repo)
            c_mv = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            r_mv = json.loads(
                self._run_gates(repo, receipts, ["--base", c_android_overlay, "--head", c_mv, "--tag", "v4.5.2", "--json"]).stdout
            )
            self.assertIn("real_bubble_5a", r_mv["required_gates"], f"rename out of controlled dir missed gate: {r_mv}")

            # 7. Path rules (apply-host.py, build-bubble-wasm.sh, PagerViewer/WebtoonViewer/PageActions, case-insensitive *bubble*, root docker-compose*.yml)
            prev = c_mv
            for rel_path, expected_gate in (
                ("web/reader/apply-host.py", "real_bubble_5a"),
                ("scripts/build-bubble-wasm.sh", "real_bubble_5a"),
                ("android/app/src/main/java/io/github/xjogger/fakekomga115/reader/viewer/PagerViewer.kt", "real_bubble_5a"),
                ("android/app/src/main/java/io/github/xjogger/fakekomga115/reader/viewer/WebtoonViewer.kt", "real_bubble_5a"),
                ("android/app/src/main/java/io/github/xjogger/fakekomga115/reader/ui/PageActionsSheet.kt", "real_bubble_5a"),
                ("web/reader/host/custom_BUBBLE_helper.ts", "real_bubble_5a"),
                ("docker-compose.prod.yml", "gcp_arm64_heavy"),
            ):
                cur = commit_files([rel_path], f"chore: touch {rel_path}")
                res = json.loads(
                    self._run_gates(repo, receipts, ["--base", prev, "--head", cur, "--tag", "v4.5.2", "--json"]).stdout
                )
                self.assertIn(expected_gate, res["required_gates"], f"{rel_path} must trigger {expected_gate}: {res}")
                prev = cur

            # Nested non-root docker-compose.yml must NOT trigger root-only gcp_arm64_heavy rule
            c_sub_dc = commit_files(["docs/examples/docker-compose.yml"], "docs: example compose")
            r_sub_dc = json.loads(
                self._run_gates(repo, receipts, ["--base", prev, "--head", c_sub_dc, "--tag", "v4.5.2", "--json"]).stdout
            )
            self.assertNotIn("gcp_arm64_heavy", r_sub_dc["required_gates"])

    def test_gate_commands_point_to_authoritative_runners(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-gates-cmds-") as td:
            root = Path(td)
            repo = init_temp_repo(root)
            receipts = root / "receipts"
            base = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            for rel in (
                "internal/bangumi/archive_index.go",
                "android/app/src/main/jni/bubble_detector_core.cpp",
                "web/reader/host/sample.ts",
                "android/app/src/main/Sample.kt",
            ):
                target = repo / rel
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_text("// test\n", encoding="utf-8")
            run_cmd(["git", "add", "."], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "chore: touch all domains"], cwd=repo)
            head = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            out = json.loads(
                self._run_gates(repo, receipts, ["--base", base, "--head", head, "--tag", "v4.5.3", "--json"]).stdout
            )
            self.assertEqual(len(out["required_gates"]), 8)
            cmds = out["gate_commands"]
            self.assertIn("scripts/verify-fast-ci.sh", cmds["fast_ci"])
            self.assertIn("scripts/go-test-race.sh --record-receipt", cmds["go_race"])
            self.assertIn("scripts/heavy-verify/run-all.sh", cmds["cpp_fuzz_60s"])
            self.assertIn("scripts/verify-web-e2e-dual.sh --record-receipt", cmds["web_e2e_dual"])
            self.assertIn(
                "scripts/verify-real-bubble-suite.sh --browser both --with-android --require-corpus --record-receipt",
                cmds["real_bubble_5a"],
            )
            self.assertIn("scripts/verify-android-kvm-matrix.sh --slot all --record-receipt", cmds["android_kvm_smoke"])
            self.assertIn("run-release-heavy-verify.sh", cmds["gcp_arm64_heavy"])
            self.assertEqual(
                cmds["local_real_upgrade_canary"],
                "verify-local-upgrade-canary --with-live-25600 --tag v4.5.3",
            )

            # Authoritative runner scripts exist and are executable
            for runner_name in (
                "verify-fast-ci.sh",
                "verify-web-e2e-dual.sh",
                "verify-android-kvm-matrix.sh",
                "go-test-race.sh",
                "verify-real-bubble-suite.sh",
            ):
                p = SCRIPTS_DIR / runner_name
                self.assertTrue(p.is_file(), f"missing runner script {p}")
                self.assertNotEqual(p.stat().st_mode & 0o111, 0, f"{p} must be executable")

    def test_tests_contracts_triggers_go_race_and_blocks_inheritance(self) -> None:
        spec = importlib.util.spec_from_file_location("compute_required_gates_mod", GATES_TOOL)
        assert spec is not None and spec.loader is not None
        mod = importlib.util.module_from_spec(spec)
        sys.modules["compute_required_gates_mod"] = mod
        spec.loader.exec_module(mod)

        # 1. Direct compute_required_gates check on cross-repo contract manifests and golden fixtures
        self.assertIn("tests/contracts/eink_offload/**", gate_attestation.GATE_PATH_RULES["go_race"])
        self.assertIn("tests/contracts/eink_offload/**", gate_attestation.GCP_STAGE_PATH_RULES["docker"]["include"])
        for rel in (
            "tests/contracts/feedback/schema_manifest.json",
            "tests/contracts/feedback/diagnostics_bundle_meta.golden.json",
            "tests/contracts/eink_offload/schema_manifest.json",
            "tests/contracts/eink_offload/auth_status_capabilities.golden.json",
            "tests/contracts/eink_offload/offload_fallback_headers.golden.json",
            "tests/contracts/eink_offload/offload_presets_and_query.golden.json",
        ):
            required, reasons = mod.compute_required_gates([rel])
            self.assertEqual(required, ["fast_ci", "go_race"], f"{rel} must trigger fast_ci + go_race: {required}")
            self.assertEqual(reasons["go_race"], [rel])

        for rel in (
            "tests/contracts/eink_offload/schema_manifest.json",
            "tests/contracts/eink_offload/auth_status_capabilities.golden.json",
        ):
            req_rel, reasons_rel = mod.compute_required_gates([rel], include_release_gates=True)
            self.assertEqual(
                req_rel,
                ["fast_ci", "go_race", "gcp_arm64_heavy", "local_real_upgrade_canary"],
                f"{rel} release gates mismatch: {req_rel}",
            )
            self.assertEqual(reasons_rel["go_race"], [rel])
            gcp_stages, gcp_reasons = gate_attestation.compute_required_gcp_stages([rel])
            self.assertEqual(gcp_stages, ["docker"], f"{rel} must route docker stage: {gcp_stages} ({gcp_reasons})")
            self.assertEqual(gcp_reasons["docker"], [rel])

        # 2. Ancestor inheritance MUST NOT reuse parent go_race PASS when child edits tests/contracts/**
        with tempfile.TemporaryDirectory(prefix="ma-gates-contracts-") as td:
            root = Path(td)
            repo = init_temp_repo(root)
            receipts = root / "receipts"
            base_sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            go_file = repo / "internal" / "feedback" / "service.go"
            go_file.parent.mkdir(parents=True, exist_ok=True)
            go_file.write_text("package feedback\n", encoding="utf-8")
            run_cmd(["git", "add", "."], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "feat: feedback seed"], cwd=repo)
            anc_sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            gate_attestation.record_attested_receipt(
                repo,
                "go_race",
                "PASS",
                valid_go_race_metrics(packages_passed=1),
                commit=anc_sha,
                runner="scripts/go-test-race.sh",
                receipts_dir=receipts,
            )

            contract_file = repo / "tests" / "contracts" / "feedback" / "schema_manifest.json"
            contract_file.parent.mkdir(parents=True, exist_ok=True)
            contract_file.write_text('{"schemaVersion":"1.0"}\n', encoding="utf-8")
            run_cmd(["git", "add", "."], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "test: edit contract manifest"], cwd=repo)
            head_sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            cli_out = json.loads(
                self._run_gates(repo, receipts, ["--base", anc_sha, "--head", head_sha, "--json"]).stdout
            )
            self.assertEqual(cli_out["required_gates"], ["fast_ci", "go_race"])
            self.assertEqual(
                cli_out["gate_reasons"]["go_race"],
                ["tests/contracts/feedback/schema_manifest.json"],
            )

            vr = gate_attestation.verify_receipts_with_details(
                receipts,
                head_sha,
                ["go_race"],
                repo=repo,
                base_ref=base_sha,
            )
            self.assertFalse(vr["verified"], "editing tests/contracts/** must invalidate ancestor go_race receipt")
            self.assertEqual(vr["missing_gates"], ["go_race"])
            self.assertEqual(vr["inherited_gates"], {})

            # 3. Ancestor inheritance MUST NOT reuse parent go_race or docker stage when child edits tests/contracts/eink_offload/**
            gate_attestation.record_attested_receipt(
                repo,
                "go_race",
                "PASS",
                valid_go_race_metrics(packages_passed=1),
                commit=head_sha,
                runner="scripts/go-test-race.sh",
                receipts_dir=receipts,
            )
            eink_contract = repo / "tests" / "contracts" / "eink_offload" / "schema_manifest.json"
            eink_contract.parent.mkdir(parents=True, exist_ok=True)
            eink_contract.write_text('{"schemaVersion":"1.2"}\n', encoding="utf-8")
            run_cmd(["git", "add", "."], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "test: edit eink_offload contract manifest"], cwd=repo)
            eink_head = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            eink_cli = json.loads(
                self._run_gates(
                    repo,
                    receipts,
                    ["--base", head_sha, "--head", eink_head, "--include-release-gates", "--json"],
                ).stdout
            )
            self.assertEqual(
                eink_cli["required_gates"],
                ["fast_ci", "go_race", "gcp_arm64_heavy", "local_real_upgrade_canary"],
            )
            self.assertEqual(
                eink_cli["gate_reasons"]["go_race"],
                ["tests/contracts/eink_offload/schema_manifest.json"],
            )
            self.assertEqual(eink_cli["required_gcp_stages"], ["docker"])

            vr_eink = gate_attestation.verify_receipts_with_details(
                receipts,
                eink_head,
                ["go_race"],
                repo=repo,
                base_ref=base_sha,
            )
            self.assertFalse(
                vr_eink["verified"],
                "editing tests/contracts/eink_offload/** must invalidate ancestor go_race receipt",
            )
            self.assertEqual(vr_eink["missing_gates"], ["go_race"])
            self.assertEqual(vr_eink["inherited_gates"], {})


class GcpStageRoutingAutoBaseAndInheritanceTests(unittest.TestCase):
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

    def test_gcp_arm64_heavy_skipped_stages_blast_radius_no_dot_zero_assumption(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-gates-gcp-") as td:
            root = Path(td)
            repo = init_temp_repo(root)
            receipts = root / "receipts"

            seq = [0]

            def commit_rel(rel: str) -> str:
                seq[0] += 1
                p = repo / rel
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_text(f"// change {seq[0]}\n", encoding="utf-8")
                run_cmd(["git", "add", rel], cwd=repo)
                run_cmd(["git", "commit", "-q", "-m", f"chore: {rel} #{seq[0]}"], cwd=repo)
                return run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            def attest_heavy(sha: str, skipped: list[str], **extra: object) -> None:
                m: dict[str, object] = {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "a" * 64,
                    "skipped_stages": skipped,
                }
                m.update(extra)
                gate_attestation.record_attested_receipt(
                    repo, "gcp_arm64_heavy", "PASS", m, commit=sha, runner="run-release-heavy-verify.sh", receipts_dir=receipts
                )

            # 1. v4.6.0 (.0 tag) uses identical blast-radius rules (no .0 tail assumption):
            #    docs-only change allows skipping unrelated stages (just not all 5).
            c_docs = commit_rel("docs/NOTES.md")
            attest_heavy(c_docs, ["apk", "cpp-fuzz", "go-fuzz", "docker"])
            ok, _, _, failed, reasons, _ = gate_attestation.verify_receipts(
                receipts, c_docs, ["gcp_arm64_heavy"], repo=repo, changed_files=["docs/NOTES.md"], tag="v4.6.0"
            )
            self.assertTrue(ok, f"v4.6.0 must allow skipping unrelated stages on docs-only change: {reasons}")

            # 2. Blast-radius conflict checks across all 5 sub-stages (identical on v4.6.0 and v4.5.3):
            conflict_cases = [
                ("internal/archive/zip.go", ["go-fuzz"], "go-fuzz", "v4.5.3"),
                ("internal/archive/fuzz_test.go", ["go-fuzz"], "go-fuzz", "v4.6.0"),
                ("internal/extmeta/match.go", ["fuzz"], "go-fuzz", "v4.5.3"),
                ("internal/localfs/scan.go", ["go-fuzz"], "go-fuzz", "v4.5.3"),
                ("go.mod", ["go-fuzz"], "go-fuzz", "v4.5.3"),
                ("android/app/src/main/jni/bubble_detector_core.cpp", ["cpp-fuzz"], "cpp-fuzz", "v4.5.3"),
                ("android/app/src/main/jni/bubble_detector_core.cpp", ["fuzz"], "cpp-fuzz", "v4.6.0"),
                ("android/app/src/main/jni/bubble_detector_core.cpp", ["apk"], "apk", "v4.5.3"),
                ("internal/database/store.go", ["soak"], "soak", "v4.6.0"),
                ("internal/database/store.go", ["docker"], "docker", "v4.5.3"),
                ("internal/bangumi/archive_index.go", ["soak"], "soak", "v4.5.3"),
                ("cmd/perfseed/main.go", ["soak"], "soak", "v4.5.3"),
                ("scripts/heavy-verify/soak_and_chaos.py", ["soak"], "soak", "v4.5.3"),
                ("Dockerfile", ["docker"], "docker", "v4.5.3"),
                (".dockerignore", ["docker"], "docker", "v4.5.3"),
                ("docker-compose.yml", ["docker"], "docker", "v4.5.3"),
                ("docker-compose.prod.yml", ["docker"], "docker", "v4.5.3"),
                ("docker/entrypoint.sh", ["docker"], "docker", "v4.5.3"),
                ("cmd/server/main.go", ["docker"], "docker", "v4.5.3"),
                ("scripts/heavy-verify/arm64_prod_and_apk.sh", ["docker"], "docker", "v4.5.3"),
                ("scripts/heavy-verify/arm64_prod_and_apk.sh", ["apk"], "apk", "v4.5.3"),
                ("android/app/src/main/App.kt", ["apk"], "apk", "v4.5.3"),
                ("mobile/bridge.go", ["apk"], "apk", "v4.5.3"),
                ("android/app/src/standard/assets/model.mabm", ["apk"], "apk", "v4.5.3"),
                ("web/reader/host/Foo.ts", ["apk"], "apk", "v4.5.3"),
                ("scripts/heavy-verify/run-all.sh", ["go-fuzz"], "go-fuzz", "v4.5.3"),
            ]
            for rel, skipped, expect_token, tag_val in conflict_cases:
                sha = commit_rel(rel)
                attest_heavy(sha, skipped)
                ok, _, _, failed, reasons, _ = gate_attestation.verify_receipts(
                    receipts, sha, ["gcp_arm64_heavy"], repo=repo, changed_files=[rel], tag=tag_val
                )
                self.assertFalse(ok, f"expected conflict for {rel} ({tag_val}) with skipped={skipped}")
                self.assertIn(expect_token, reasons["gcp_arm64_heavy"])

            # 2b. Skipping all 10 legacy or all 11 stages is ALWAYS rejected both at record-time and verify-time!
            c_all_skip = commit_rel("docs/ALL_SKIP.md")
            for full_skip in (
                ["go-fuzz", "cpp-fuzz", "soak", "docker", "apk"],
                ["fuzz", "soak", "docker", "apk"],
                list(gate_attestation.GCP_STAGE_ORDER),
            ):
                with self.assertRaises(gate_attestation.AttestationError):
                    attest_heavy(c_all_skip, full_skip)
                write_raw_signed_gate(
                    repo,
                    receipts,
                    c_all_skip,
                    "gcp_arm64_heavy",
                    "PASS",
                    {
                        "remote_exit_code": 0,
                        "cleanup_verified": True,
                        "summary_sha256": "a" * 64,
                        "skipped_stages": full_skip,
                    },
                )
                ok, _, _, failed, reasons, _ = gate_attestation.verify_receipts(
                    receipts, c_all_skip, ["gcp_arm64_heavy"], repo=repo, changed_files=["docs/ALL_SKIP.md"], tag="v4.5.3"
                )
                self.assertFalse(ok, f"expected all-stages skip reject for {full_skip}")
                self.assertEqual(failed, ["gcp_arm64_heavy"])
                self.assertIn(f"all {len(gate_attestation.GCP_STAGE_ORDER)}", reasons["gcp_arm64_heavy"])

            # 2c. Nested non-root docker-compose.yml and docker/*.md do NOT trigger docker stage conflict
            for safe_rel in ("docs/examples/docker-compose.yml", "docker/DOCKERHUB_README.md"):
                c_safe = commit_rel(safe_rel)
                attest_heavy(c_safe, ["docker", "apk", "cpp-fuzz", "go-fuzz"])
                ok, _, _, _, reasons, _ = gate_attestation.verify_receipts(
                    receipts, c_safe, ["gcp_arm64_heavy"], repo=repo, changed_files=[safe_rel], tag="v4.5.3"
                )
                self.assertTrue(ok, f"unexpected rejection for {safe_rel}: {reasons}")

            # 3. Allowed skips: non-fuzz Go change (internal/scanner) requires soak+docker, may skip go-fuzz/cpp-fuzz/resource-matrix/apk;
            #    while internal/bangumi/parser.go requires go-fuzz:extmeta + soak + resource-matrix + docker!
            c_scan = commit_rel("internal/scanner/manager.go")
            attest_heavy(c_scan, ["go-fuzz", "cpp-fuzz", "resource-matrix", "apk"])
            for tag_val in ("v4.5.3", "v4.6.0"):
                ok, _, _, _, reasons, _ = gate_attestation.verify_receipts(
                    receipts, c_scan, ["gcp_arm64_heavy"], repo=repo, changed_files=["internal/scanner/manager.go"], tag=tag_val
                )
                self.assertTrue(ok, f"unexpected rejection on {tag_val}: {reasons}")
            c_bgm = commit_rel("internal/bangumi/parser.go")
            gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "a" * 64,
                    "fuzz_seconds": 180,
                    "passed_stages": ["go-fuzz:extmeta", "soak", "resource-matrix", "docker"],
                    "failed_stages": [],
                },
                commit=c_bgm,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            ok_bgm, _, _, _, reasons_bgm, _ = gate_attestation.verify_receipts(
                receipts, c_bgm, ["gcp_arm64_heavy"], repo=repo, changed_files=["internal/bangumi/parser.go"], tag="v4.6.0"
            )
            self.assertTrue(ok_bgm, f"unexpected rejection for bangumi with go-fuzz:extmeta + resource-matrix covered: {reasons_bgm}")

            # 4. Bad remote_exit_code / cleanup_verified / summary_sha256 -> REJECTED at record-time AND verify-time
            for bad_extra in (
                {"remote_exit_code": 1},
                {"cleanup_verified": False},
                {"summary_sha256": ""},
            ):
                with self.assertRaises(gate_attestation.AttestationError):
                    attest_heavy(c_bgm, [], **bad_extra)
                bad_raw: dict[str, object] = {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "a" * 64,
                    "skipped_stages": [],
                }
                bad_raw.update(bad_extra)
                write_raw_signed_gate(repo, receipts, c_bgm, "gcp_arm64_heavy", "PASS", bad_raw)
                ok, _, _, _, _, _ = gate_attestation.verify_receipts(
                    receipts, c_bgm, ["gcp_arm64_heavy"], repo=repo, changed_files=["internal/bangumi/parser.go"], tag="v4.5.3"
                )
                self.assertFalse(ok, f"expected reject for {bad_extra}")

    def test_five_stage_gcp_routing_include_exclude_and_include_release_gates_flag(self) -> None:
        # 1. Exact include/exclude matrix for compute_required_gcp_stages
        cases: list[tuple[list[str], list[str]]] = [
            # Excluded markdown, tests, buildinfo, static UI, perfbench, nested compose
            (["README.md", "docs/GUIDE.md", "docker/DOCKERHUB_README.md", "internal/extmeta/AGENTS.md"], []),
            (["internal/buildinfo/buildinfo.go", "internal/httpserver/static/ui/src/app.js"], []),
            (["internal/testutil/helper.go", "internal/testsqlplan/analyzer.go", "internal/perfbench/bench.go"], []),
            (["internal/database/store_test.go", "internal/bangumi/index_test.go"], []),
            (["internal/localfs/scan_test.go", "internal/localfs/sub/deep_test.go"], []),
            (["internal/importedcover/cover_test.go", "internal/netguard/ssrf_test.go"], []),
            (["android/src/test/RootTest.kt", "android/app/src/test/UnitTest.kt", "android/app/src/androidTest/InstrTest.kt"], []),
            (["android/app/src/testStandard/java/FooTest.kt", "android/app/src/testEink/java/BarTest.kt"], []),
            (["web/reader/root.test.ts", "web/reader/host/bubble.test.cjs", "web/reader/tests/a.ts", "web/reader/host/tests/b.ts"], []),
            (["web/reader/bubble.e2e.py", "web/reader/sub/swipe.e2e.py", "web/reader/e2e_harness.py"], []),
            (["docs/examples/docker-compose.yml"], []),
            # 6 Go fuzz packages' *_test.go trigger ONLY their own go-fuzz:<pkg> (excluded from soak/docker & sibling fuzzers)
            (["internal/archive/fuzz_test.go"], ["go-fuzz:archive"]),
            (["internal/cjk/cjk_unicode_test.go"], ["go-fuzz:cjk"]),
            (["internal/extmeta/fuzz_test.go"], ["go-fuzz:extmeta"]),
            (["internal/kobo/fuzz_test.go"], ["go-fuzz:kobo"]),
            (["internal/einkimg/fuzz_test.go"], ["go-fuzz:kobo"]),
            (["internal/einkimg/pipeline.go"], ["go-fuzz:kobo", "soak", "resource-matrix", "docker"]),
            (["internal/natsort/fuzz_test.go"], ["go-fuzz:natsort"]),
            (["internal/cd2watch/proto_fuzz_test.go"], ["go-fuzz:cd2watch"]),
            # 3 non-fuzz dep packages' prod .go trigger only their dependent go-fuzz:* + soak + docker
            (["internal/localfs/scan.go"], ["go-fuzz:archive", "go-fuzz:kobo", "go-fuzz:cd2watch", "soak", "docker"]),
            (["internal/importedcover/cover.go"], ["go-fuzz:archive", "soak", "docker"]),
            (["internal/netguard/ssrf.go"], ["go-fuzz:extmeta", "soak", "docker"]),
            (["internal/cryptwrap/decorator.go"], ["go-fuzz:archive", "go-fuzz:kobo", "soak", "resource-matrix", "docker"]),
            (["internal/cryptwrap/cryptwrap_test.go"], []),
            (["internal/gdrive/client.go"], ["go-fuzz:archive", "go-fuzz:kobo", "soak", "resource-matrix", "docker"]),
            (["internal/gdrive/gdrive_test.go"], []),
            (["internal/remotemount/manager.go"], ["go-fuzz:archive", "go-fuzz:kobo", "soak", "resource-matrix", "docker"]),
            (["internal/remotemount/remotemount_test.go"], []),
            # cpp-fuzz vs jni/tests calibration: fuzz_*.cpp -> cpp-fuzz only; host_*/test_*/*_test.cpp -> []
            (["android/app/src/main/jni/bubble_detector_core.cpp"], ["cpp-fuzz", "apk"]),
            (["android/app/src/main/jni/bubble_core.cpp"], ["cpp-fuzz", "apk"]),
            (["android/app/src/main/jni/tests/fuzz_bubble_detector.cpp"], ["cpp-fuzz"]),
            (["android/app/src/main/jni/tests/fuzz_spatial_color_filter.cpp"], ["cpp-fuzz"]),
            (["android/app/src/main/jni/tests/host_bubble_detector_test.cpp"], []),
            (["android/app/src/main/jni/tests/host_filter_golden_test.cpp"], []),
            (["custom/jni/tests/test_unit.cpp"], []),
            # soak / resource-matrix routing
            (["cmd/perfseed/main.go"], ["soak", "resource-matrix"]),
            (["scripts/heavy-verify/soak_and_chaos.py"], ["soak"]),
            (["scripts/heavy-verify/resource_matrix_runner.py"], ["resource-matrix"]),
            # Direct fuzz dependencies + resource-matrix:
            # - internal/bangumi/** -> go-fuzz:extmeta (+ soak + resource-matrix + docker), excluding *_test.go
            (["internal/bangumi/magazine.go"], ["go-fuzz:extmeta", "soak", "resource-matrix", "docker"]),
            (["internal/bangumi/magazine_test.go"], []),
            # - internal/httpserver/{kobo*,server,auth*}.go, internal/database/**, internal/cache/**, internal/id/** -> go-fuzz:kobo
            (["internal/httpserver/kobo.go"], ["go-fuzz:kobo", "soak", "docker"]),
            (["internal/httpserver/kobo_sync.go"], ["go-fuzz:kobo", "soak", "docker"]),
            (["internal/httpserver/server.go"], ["go-fuzz:kobo", "soak", "docker"]),
            (["internal/httpserver/auth_middleware.go"], ["go-fuzz:kobo", "soak", "resource-matrix", "docker"]),
            (["internal/httpserver/kobo_test.go", "internal/httpserver/auth_test.go"], []),
            (["internal/httpserver/static/ui/src/00-core.js"], []),
            (["internal/database/kobo.go"], ["go-fuzz:kobo", "soak", "resource-matrix", "docker"]),
            (["internal/database/store.go"], ["go-fuzz:kobo", "soak", "resource-matrix", "docker"]),
            (["internal/database/models.go"], ["go-fuzz:archive", "go-fuzz:kobo", "soak", "resource-matrix", "docker"]),
            (["internal/cache/cache.go"], ["go-fuzz:kobo", "soak", "resource-matrix", "docker"]),
            (["internal/cache/cache_test.go"], []),
            (["internal/id/tsid.go"], ["go-fuzz:kobo", "soak", "docker"]),
            (["internal/id/tsid_test.go"], []),
            # soak + resource-matrix + docker vs soak + docker only
            (["cmd/server/main.go"], ["soak", "resource-matrix", "docker"]),
            (["internal/scanner/manager.go"], ["soak", "docker"]),
            # docker-only
            (["Dockerfile"], ["docker"]),
            (["Dockerfile.arm64"], ["docker"]),
            ([".dockerignore"], ["docker"]),
            (["./.dockerignore"], ["docker"]),
            (["docker-compose.yml"], ["docker"]),
            (["./docker-compose.prod.yml"], ["docker"]),
            (["docker/entrypoint.sh"], ["docker"]),
            (["scripts/build-bubble-wasm.sh"], ["docker"]),
            (["tests/contracts/eink_offload/schema_manifest.json"], ["docker"]),
            (["tests/contracts/eink_offload/offload_fallback_headers.golden.json"], ["docker"]),
            # docker + apk
            (["scripts/heavy-verify/arm64_prod_and_apk.sh"], ["docker", "apk"]),
            (["scripts/build-reader.sh"], ["docker", "apk"]),
            # apk-only
            (["android/app/src/main/Main.kt"], ["apk"]),
            (["mobile/bridge.go"], ["apk"]),
            (["mobile/bridge_test.go"], []),
            (["web/reader/host/App.ts"], ["apk"]),
            (["models/micro.mabm"], ["apk"]),
            (["scripts/lib/android_harness/smoke_runner.py"], ["apk"]),
            (["scripts/verify-android-emu-smoke.sh"], ["apk"]),
            # go.mod / go.sum -> all 6 go-fuzz:* + soak + resource-matrix + docker + apk (not cpp-fuzz)
            (["go.mod"], [*gate_attestation.GCP_GO_FUZZ_SUBSTAGES, "soak", "resource-matrix", "docker", "apk"]),
            (["go.sum"], [*gate_attestation.GCP_GO_FUZZ_SUBSTAGES, "soak", "resource-matrix", "docker", "apk"]),
            # run-all.sh -> all 11 stages
            (["scripts/heavy-verify/run-all.sh"], list(gate_attestation.GCP_STAGE_ORDER)),
        ]
        for files, expected_stages in cases:
            with self.subTest(files=files):
                got_stages, reasons = gate_attestation.compute_required_gcp_stages(files)
                self.assertEqual(got_stages, expected_stages, f"files={files} reasons={reasons}")

        for stage in ("go-fuzz:kobo", "soak", "resource-matrix", "docker"):
            self.assertIn(
                "internal/einkimg/**",
                gate_attestation.GCP_STAGE_PATH_RULES[stage]["include"],
                f"stage {stage} include list must explicitly contain internal/einkimg/**",
            )
        go_fuzz_runner_src = (SCRIPTS_DIR / "heavy-verify" / "go_fuzz_runner.sh").read_text(encoding="utf-8")
        self.assertIn("./internal/einkimg:FuzzEinkOffloadPipeline", go_fuzz_runner_src)
        for stage in ("go-fuzz:archive", "go-fuzz:kobo", "resource-matrix"):
            self.assertIn(
                "internal/remotemount/**",
                gate_attestation.GCP_STAGE_PATH_RULES[stage]["include"],
                f"stage {stage} include list must explicitly contain internal/remotemount/**",
            )
            self.assertIn(
                "internal/remotemount/**/*_test.go",
                gate_attestation.GCP_STAGE_PATH_RULES[stage]["exclude"],
                f"stage {stage} exclude list must explicitly contain internal/remotemount/**/*_test.go",
            )
        self.assertTrue(
            any(pat.match("internal/remotemount/manager.go") for pat in gate_attestation.COMPILED_GATE_RULES["go_race"]),
            "internal/remotemount/manager.go must trigger go_race",
        )
        self.assertIn("./internal/remotemount:FuzzRemoteMountCursorAndManifest", go_fuzz_runner_src)

        # 2. --include-release-gates (pre-tag) and prerelease tag behavior via CLI
        with tempfile.TemporaryDirectory(prefix="ma-v32-stages-") as td:
            root = Path(td)
            repo = init_temp_repo(root)
            receipts = root / "receipts"
            base = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            (repo / "cmd" / "perfseed").mkdir(parents=True)
            (repo / "cmd" / "perfseed" / "main.go").write_text("package main\n", encoding="utf-8")
            run_cmd(["git", "add", "."], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "feat: perfseed"], cwd=repo)
            c1 = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            # Without --tag and without --include-release-gates -> no gcp_arm64_heavy, no canary
            r_dev = json.loads(self._run_gates(repo, receipts, ["--base", base, "--head", c1, "--json"]).stdout)
            self.assertEqual(r_dev["required_gates"], ["fast_ci", "go_race"])
            self.assertEqual(r_dev["required_gcp_stages"], [])
            self.assertEqual(r_dev["recommended_gcp_skip_flags"], [])

            # Prerelease tag without --include-release-gates -> no gcp_arm64_heavy
            r_rc = json.loads(
                self._run_gates(repo, receipts, ["--base", base, "--head", c1, "--tag", "v4.7.0-rc.1", "--json"]).stdout
            )
            self.assertNotIn("gcp_arm64_heavy", r_rc["required_gates"])
            self.assertEqual(r_rc["required_gcp_stages"], [])

            # --include-release-gates without --tag -> enables gcp_arm64_heavy + canary with soak + resource-matrix!
            r_pre = json.loads(
                self._run_gates(
                    repo, receipts, ["--base", base, "--head", c1, "--include-release-gates", "--json"]
                ).stdout
            )
            self.assertEqual(
                r_pre["required_gates"],
                ["fast_ci", "go_race", "gcp_arm64_heavy", "local_real_upgrade_canary"],
            )
            self.assertEqual(r_pre["required_gcp_stages"], ["soak", "resource-matrix"])
            self.assertEqual(
                r_pre["recommended_gcp_skip_flags"],
                ["--skip-go-fuzz", "--skip-cpp-fuzz", "--skip-docker", "--skip-apk"],
            )
            self.assertEqual(
                r_pre["gate_commands"]["gcp_arm64_heavy"],
                "run-release-heavy-verify.sh --skip-go-fuzz --skip-cpp-fuzz --skip-docker --skip-apk",
            )

            # Touch run-all.sh -> all 10 stages required -> recommended_gcp_skip_flags=[], cmd uses --auto
            (repo / "scripts" / "heavy-verify").mkdir(parents=True)
            (repo / "scripts" / "heavy-verify" / "run-all.sh").write_text("#!/bin/sh\n", encoding="utf-8")
            run_cmd(["git", "add", "."], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "chore: heavy verify runner"], cwd=repo)
            c2 = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            r_all10 = json.loads(
                self._run_gates(repo, receipts, ["--base", c1, "--head", c2, "--tag", "v4.8.0", "--json"]).stdout
            )
            self.assertEqual(r_all10["required_gcp_stages"], list(gate_attestation.GCP_STAGE_ORDER))
            self.assertEqual(r_all10["recommended_gcp_skip_flags"], [])
            self.assertEqual(r_all10["gate_commands"]["gcp_arm64_heavy"], "run-release-heavy-verify.sh --auto")

    def test_ten_stage_fine_grained_routing_test_isolation_and_runner_decoupling(self) -> None:
        cases: list[tuple[list[str], list[str], list[str]]] = [
            # Exact *_test.go isolation across fuzz packages
            (
                ["internal/cjk/cjk_unicode_test.go", "internal/cd2watch/proto_fuzz_test.go"],
                ["go-fuzz:cd2watch", "go-fuzz:cjk"],
                ["--go-fuzz-packages", "cd2watch,cjk", "--skip-cpp-fuzz", "--skip-soak", "--skip-resource-matrix", "--skip-docker", "--skip-apk"],
            ),
            (
                ["internal/archive/fuzz_test.go"],
                ["go-fuzz:archive"],
                ["--go-fuzz-packages", "archive", "--skip-cpp-fuzz", "--skip-soak", "--skip-resource-matrix", "--skip-docker", "--skip-apk"],
            ),
            (
                ["internal/natsort/fuzz_test.go"],
                ["go-fuzz:natsort"],
                ["--go-fuzz-packages", "natsort", "--skip-cpp-fuzz", "--skip-soak", "--skip-resource-matrix", "--skip-docker", "--skip-apk"],
            ),
            # Production code in internal/archive triggers go-fuzz:archive + go-fuzz:kobo + soak + resource-matrix + docker
            (
                ["internal/archive/zip.go"],
                ["go-fuzz:archive", "go-fuzz:kobo", "soak", "resource-matrix", "docker"],
                ["--go-fuzz-packages", "archive,kobo", "--skip-cpp-fuzz", "--skip-apk"],
            ),
            # Production code in internal/cjk triggers 5 go-fuzz:* (NOT natsort) + soak + resource-matrix + docker
            (
                ["internal/cjk/cjk.go"],
                [
                    "go-fuzz:archive",
                    "go-fuzz:extmeta",
                    "go-fuzz:kobo",
                    "go-fuzz:cd2watch",
                    "go-fuzz:cjk",
                    "soak",
                    "resource-matrix",
                    "docker",
                ],
                ["--go-fuzz-packages", "archive,extmeta,kobo,cd2watch,cjk", "--skip-cpp-fuzz", "--skip-apk"],
            ),
            # Runner script decoupling: each decoupled runner triggers ONLY its own stage(s)!
            (
                ["scripts/heavy-verify/go_fuzz_runner.sh"],
                list(gate_attestation.GCP_GO_FUZZ_SUBSTAGES),
                ["--skip-cpp-fuzz", "--skip-soak", "--skip-resource-matrix", "--skip-docker", "--skip-apk"],
            ),
            (
                ["scripts/heavy-verify/cpp_fuzz_runner.sh"],
                ["cpp-fuzz"],
                ["--skip-go-fuzz", "--skip-soak", "--skip-resource-matrix", "--skip-docker", "--skip-apk"],
            ),
            (
                ["scripts/heavy-verify/soak_and_chaos.py"],
                ["soak"],
                ["--skip-go-fuzz", "--skip-cpp-fuzz", "--skip-resource-matrix", "--skip-docker", "--skip-apk"],
            ),
            (
                ["scripts/heavy-verify/resource_matrix_runner.py"],
                ["resource-matrix"],
                ["--skip-go-fuzz", "--skip-cpp-fuzz", "--skip-soak", "--skip-docker", "--skip-apk"],
            ),
            (
                ["scripts/heavy-verify/arm64_prod_and_apk.sh"],
                ["docker", "apk"],
                ["--skip-go-fuzz", "--skip-cpp-fuzz", "--skip-soak", "--skip-resource-matrix"],
            ),
            (
                ["scripts/heavy-verify/run-all.sh"],
                list(gate_attestation.GCP_STAGE_ORDER),
                [],
            ),
        ]
        for files, expected_stages, expected_flags in cases:
            with self.subTest(files=files):
                got_stages, reasons = gate_attestation.compute_required_gcp_stages(files)
                self.assertEqual(got_stages, expected_stages, f"files={files} reasons={reasons}")
                self.assertEqual(gate_attestation.recommended_gcp_skip_flags(got_stages), expected_flags)

        # Editing cpp_fuzz_runner.sh must also invalidate cpp_fuzz_60s ancestor inheritance!
        with tempfile.TemporaryDirectory(prefix="ma-v33-cpp-runner-inv-") as td:
            root = Path(td)
            repo = init_temp_repo(root)
            receipts = root / "receipts"
            base = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            (repo / "android" / "app" / "src" / "main" / "jni").mkdir(parents=True)
            (repo / "android" / "app" / "src" / "main" / "jni" / "core.cpp").write_text("// ok\n", encoding="utf-8")
            run_cmd(["git", "add", "."], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "feat: jni"], cwd=repo)
            c1 = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            gate_attestation.record_attested_receipt(
                repo,
                "cpp_fuzz_60s",
                "PASS",
                {"fuzz_targets_passed": 2, "min_fuzz_seconds": 60, "crashes": 0},
                commit=c1,
                receipts_dir=receipts,
            )
            (repo / "scripts" / "heavy-verify").mkdir(parents=True)
            (repo / "scripts" / "heavy-verify" / "cpp_fuzz_runner.sh").write_text("#!/bin/sh\n", encoding="utf-8")
            run_cmd(["git", "add", "."], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "chore: edit cpp_fuzz_runner"], cwd=repo)
            c2 = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            vr = gate_attestation.verify_receipts_with_details(
                receipts, c2, ["cpp_fuzz_60s"], repo=repo, base_ref=base
            )
            self.assertFalse(vr["verified"])
            self.assertEqual(vr["missing_gates"], ["cpp_fuzz_60s"])

    def test_resolve_prev_published_release_tag_four_priority_levels_and_cli_auto_base(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-v32-autobase-") as td:
            root = Path(td)
            repo = init_temp_repo(root)
            receipts = root / "receipts"

            # Priority 2: 0 historical formal tags -> fast-returns "" without gh or env vars!
            no_gh_bin = root / "no-gh-bin"
            no_gh_bin.mkdir()
            for tool in ("git", "python3"):
                found = shutil.which(tool)
                if found:
                    os.symlink(found, no_gh_bin / tool)
            r_zero = self._run_gates(
                repo,
                receipts,
                ["--auto-base", "--tag", "v4.6.0", "--json"],
                env_extra={"PATH": str(no_gh_bin)},
            )
            self.assertEqual(r_zero.returncode, 0, r_zero.stderr)
            self.assertEqual(json.loads(r_zero.stdout)["resolved_base"], "")

            # Create v4.5.9, v4.6.0, and abandoned v4.7.0 locally
            run_cmd(["git", "tag", "v4.5.9"], cwd=repo)
            (repo / "a.txt").write_text("4.6.0\n", encoding="utf-8")
            run_cmd(["git", "add", "a.txt"], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "release v4.6.0"], cwd=repo)
            run_cmd(["git", "tag", "v4.6.0"], cwd=repo)

            (repo / "internal" / "database").mkdir(parents=True)
            (repo / "internal" / "database" / "x.go").write_text("package database\n", encoding="utf-8")
            run_cmd(["git", "add", "."], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "abandoned v4.7.0"], cwd=repo)
            run_cmd(["git", "tag", "v4.7.0"], cwd=repo)

            (repo / "docs").mkdir(parents=True)
            (repo / "docs" / "notes.md").write_text("# v4.7.1\n", encoding="utf-8")
            run_cmd(["git", "add", "."], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "docs v4.7.1"], cwd=repo)
            head_sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            # CLI mutual exclusion: --auto-base + --base -> exit 2
            r_mutex = self._run_gates(repo, receipts, ["--auto-base", "--base", "v4.6.0", "--json"])
            self.assertEqual(r_mutex.returncode, 2)
            self.assertIn("mutually exclusive", r_mutex.stderr)

            # Priority 1 (JSON env): skips draft v4.7.0, prerelease v4.6.1, non-formal v04.6.9; selects v4.6.0 even out-of-order!
            releases_payload = [
                {"tag_name": "v4.7.0", "draft": True, "prerelease": False},
                {"tag_name": "v4.6.9", "draft": False, "prerelease": True},
                {"tag_name": "v4.7.0-rc.1", "draft": False, "prerelease": False},
                {"tag_name": "v04.6.5", "draft": False, "prerelease": False},
                {"tag_name": "v4.5.9", "draft": False, "prerelease": False},
                {"tag_name": "v4.6.0", "draft": False, "prerelease": False},
                {"tag_name": "v4.7.1", "draft": False, "prerelease": False},
            ]
            # With --tag v4.7.1 -> picks v4.6.0 (and sees internal/database/x.go changed since v4.6.0!)
            r_p1 = self._run_gates(
                repo,
                receipts,
                ["--auto-base", "--head", head_sha, "--tag", "v4.7.1", "--json"],
                env_extra={"MA_PREPUSH_GITHUB_RELEASES_JSON": json.dumps(releases_payload)},
            )
            self.assertEqual(r_p1.returncode, 0, r_p1.stderr)
            d_p1 = json.loads(r_p1.stdout)
            self.assertEqual(d_p1["resolved_base"], "v4.6.0")
            self.assertIn("internal/database/x.go", d_p1["changed_files"])
            self.assertEqual(d_p1["required_gcp_stages"], ["go-fuzz:kobo", "soak", "resource-matrix", "docker"])

            # Without --tag (pre-tag check via MA_GITHUB_RELEASES_FILE) -> picks highest published (v4.6.0 if v4.7.1 not published)
            rel_file = root / "releases.json"
            rel_file.write_text(
                json.dumps([
                    {"tag_name": "v4.7.0", "draft": True, "prerelease": False},
                    {"tag_name": "v4.6.0", "draft": False, "prerelease": False},
                ]),
                encoding="utf-8",
            )
            r_p1_file = self._run_gates(
                repo,
                receipts,
                ["--auto-base", "--head", head_sha, "--include-release-gates", "--json"],
                env_extra={"MA_GITHUB_RELEASES_FILE": str(rel_file)},
            )
            self.assertEqual(r_p1_file.returncode, 0, r_p1_file.stderr)
            self.assertEqual(json.loads(r_p1_file.stdout)["resolved_base"], "v4.6.0")

            # Priority 1 empty [] -> resolved_base == ""
            r_empty = self._run_gates(
                repo,
                receipts,
                ["--auto-base", "--tag", "v4.7.1", "--json"],
                env_extra={"MA_GITHUB_RELEASES_JSON": "[]"},
            )
            self.assertEqual(r_empty.returncode, 0, r_empty.stderr)
            self.assertEqual(json.loads(r_empty.stdout)["resolved_base"], "")

            # Priority 1 fail-closed: invalid JSON, non-list JSON, missing file, and missing local tag -> exit 2!
            for label, bad_env, expect_err in (
                ("bad_json", {"MA_PREPUSH_GITHUB_RELEASES_JSON": "{broken"}, "Invalid JSON"),
                ("non_list", {"MA_GITHUB_RELEASES_JSON": '{"message":"bad creds"}'}, "JSON array"),
                ("missing_file", {"MA_PREPUSH_GITHUB_RELEASES_FILE": str(root / "nope.json")}, "does not exist"),
                (
                    "missing_local_tag",
                    {"MA_PREPUSH_GITHUB_RELEASES_JSON": json.dumps([{"tag_name": "v4.6.5", "draft": False, "prerelease": False}])},
                    "git fetch --tags origin",
                ),
            ):
                with self.subTest(case=label):
                    r_bad = self._run_gates(repo, receipts, ["--auto-base", "--tag", "v4.7.1", "--json"], env_extra=bad_env)
                    self.assertEqual(r_bad.returncode, 2, f"expected exit 2 for {label}, got {r_bad.returncode}")
                    self.assertIn(expect_err, r_bad.stderr)

            # Priority 3: MA_PREPUSH_GITHUB_RUNS_JSON -> falls back to local semver tag v4.7.0
            r_p3 = self._run_gates(
                repo,
                receipts,
                ["--auto-base", "--tag", "v4.7.1", "--json"],
                env_extra={"MA_PREPUSH_GITHUB_RUNS_JSON": mock_github_runs_json(head_sha)},
            )
            self.assertEqual(r_p3.returncode, 0, r_p3.stderr)
            self.assertEqual(json.loads(r_p3.stdout)["resolved_base"], "v4.7.0")

            # Priority 3 via allow_git_tag_fallback=True
            self.assertEqual(
                gate_attestation.resolve_prev_published_release_tag(repo, "v4.7.1", allow_git_tag_fallback=True),
                "v4.7.0",
            )

            # Priority 4: No env vars + historical local tags exist -> calls `gh api` fail-closed!
            r_p4_nogh = self._run_gates(
                repo,
                receipts,
                ["--auto-base", "--tag", "v4.7.1", "--json"],
                env_extra={"PATH": str(no_gh_bin)},
            )
            self.assertEqual(r_p4_nogh.returncode, 2)
            self.assertIn("gh", r_p4_nogh.stderr.lower())

            # Fake `gh` returning published v4.6.0 & draft v4.7.0 -> selects v4.6.0!
            gh_bin = root / "fake-gh-bin"
            gh_bin.mkdir()
            for tool in ("git", "python3"):
                found = shutil.which(tool)
                if found:
                    os.symlink(found, gh_bin / tool)
            fake_gh = gh_bin / "gh"
            fake_gh.write_text(
                "#!/usr/bin/env python3\n"
                "import json, sys\n"
                "assert sys.argv[1] == 'api' and 'releases?per_page=100' in sys.argv[2], sys.argv\n"
                "print(json.dumps([\n"
                "  {'tag_name': 'v4.7.0', 'draft': True, 'prerelease': False},\n"
                "  {'tag_name': 'v4.6.0', 'draft': False, 'prerelease': False},\n"
                "]))\n",
                encoding="utf-8",
            )
            os.chmod(fake_gh, 0o755)
            r_p4_ok = self._run_gates(
                repo,
                receipts,
                ["--auto-base", "--tag", "v4.7.1", "--json"],
                env_extra={"PATH": str(gh_bin)},
            )
            self.assertEqual(r_p4_ok.returncode, 0, r_p4_ok.stderr)
            self.assertEqual(json.loads(r_p4_ok.stdout)["resolved_base"], "v4.6.0")

            # P1-1: Without --tag, exclude published tags coinciding with --head or descendants of --head.
            run_cmd(["git", "tag", "v4.7.1", head_sha], cwd=repo)
            sha_460 = run_cmd(["git", "rev-parse", "v4.6.0^{commit}"], cwd=repo).stdout.strip()
            sha_459 = run_cmd(["git", "rev-parse", "v4.5.9^{commit}"], cwd=repo).stdout.strip()
            published_all = json.dumps([
                {"tag_name": "v4.7.1", "draft": False, "prerelease": False},
                {"tag_name": "v4.7.0", "draft": True, "prerelease": False},
                {"tag_name": "v4.6.0", "draft": False, "prerelease": False},
                {"tag_name": "v4.5.9", "draft": False, "prerelease": False},
            ])
            # HEAD == v4.7.1 (published) with no --tag -> skips v4.7.1 and backtracks to v4.6.0!
            r_head_eq = self._run_gates(
                repo,
                receipts,
                ["--auto-base", "--head", "HEAD", "--include-release-gates", "--json"],
                env_extra={"MA_PREPUSH_GITHUB_RELEASES_JSON": published_all},
            )
            self.assertEqual(r_head_eq.returncode, 0, r_head_eq.stderr)
            d_head_eq = json.loads(r_head_eq.stdout)
            self.assertEqual(d_head_eq["resolved_base"], "v4.6.0")
            self.assertIn("internal/database/x.go", d_head_eq["changed_files"])

            # --head <v4.6.0 SHA> with no --tag -> skips descendant v4.7.1 and coinciding v4.6.0 -> selects v4.5.9!
            r_old_head = self._run_gates(
                repo,
                receipts,
                ["--auto-base", "--head", sha_460, "--include-release-gates", "--json"],
                env_extra={"MA_PREPUSH_GITHUB_RELEASES_JSON": published_all},
            )
            self.assertEqual(r_old_head.returncode, 0, r_old_head.stderr)
            self.assertEqual(json.loads(r_old_head.stdout)["resolved_base"], "v4.5.9")

            # --head <v4.5.9 SHA> with no --tag -> all published tags are >= head -> returns ""!
            r_oldest = self._run_gates(
                repo,
                receipts,
                ["--auto-base", "--head", sha_459, "--json"],
                env_extra={"MA_PREPUSH_GITHUB_RELEASES_JSON": published_all},
            )
            self.assertEqual(r_oldest.returncode, 0, r_oldest.stderr)
            self.assertEqual(json.loads(r_oldest.stdout)["resolved_base"], "")

            # Fail-closed preserved when a higher published tag is missing locally even with target_tag == ""!
            r_missing_higher = self._run_gates(
                repo,
                receipts,
                ["--auto-base", "--head", head_sha, "--json"],
                env_extra={
                    "MA_PREPUSH_GITHUB_RELEASES_JSON": json.dumps([
                        {"tag_name": "v4.7.2", "draft": False, "prerelease": False},
                        {"tag_name": "v4.6.0", "draft": False, "prerelease": False},
                    ])
                },
            )
            self.assertEqual(r_missing_higher.returncode, 2)
            self.assertIn("git fetch --tags origin", r_missing_higher.stderr)

            # Priority 2/3 local fallback also excludes head & descendants of head when target_tag == ""
            self.assertEqual(
                gate_attestation.resolve_prev_published_release_tag(
                    repo, "", head=head_sha, allow_git_tag_fallback=True
                ),
                "v4.7.0",
            )
            self.assertEqual(
                gate_attestation.resolve_prev_published_release_tag(
                    repo, "", head=sha_460, allow_git_tag_fallback=True
                ),
                "v4.5.9",
            )
            self.assertEqual(
                gate_attestation.resolve_prev_published_release_tag(
                    repo, "", head=sha_459, allow_git_tag_fallback=True
                ),
                "",
            )

    def test_ancestor_receipt_inheritance_eight_positive_and_negative_cases(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-v32-inherit-") as td:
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

            def attest_all_heavy_on_head(sha: str, *, gcp_skipped: list[str] | None = None) -> None:
                gate_attestation.record_attested_receipt(
                    repo, "fast_ci", "PASS", valid_fast_ci_metrics(), commit=sha, receipts_dir=receipts
                )
                gate_attestation.record_attested_receipt(
                    repo, "local_real_upgrade_canary", "PASS", valid_canary_metrics(), commit=sha, receipts_dir=receipts
                )
                gate_attestation.record_attested_receipt(
                    repo, "go_race", "PASS", valid_go_race_metrics(packages_passed=1), commit=sha, receipts_dir=receipts
                )
                gate_attestation.record_attested_receipt(
                    repo,
                    "cpp_fuzz_60s",
                    "PASS",
                    {"fuzz_targets_passed": 2, "min_fuzz_seconds": 60, "crashes": 0},
                    commit=sha,
                    receipts_dir=receipts,
                )
                gate_attestation.record_attested_receipt(
                    repo,
                    "web_e2e_dual",
                    "PASS",
                    {"browsers": ["chromium", "webkit"], "suites_passed": 10, "suites_failed": 0},
                    commit=sha,
                    receipts_dir=receipts,
                )
                gate_attestation.record_attested_receipt(
                    repo,
                    "real_bubble_5a",
                    "PASS",
                    valid_real_bubble_pass_metrics(),
                    commit=sha,
                    receipts_dir=receipts,
                )
                for slot, api, flav in (("api23:eink", 23, "eink"), ("api34:eink", 34, "eink"), ("api34:standard", 34, "standard")):
                    gate_attestation.merge_android_kvm_slot(
                        repo, slot, passed=True, slot_metrics={"sdk_int": api, "flavor": flav}, commit=sha, receipts_dir=receipts
                    )
                gate_attestation.record_attested_receipt(
                    repo,
                    "gcp_arm64_heavy",
                    "PASS",
                    {
                        "remote_exit_code": 0,
                        "cleanup_verified": True,
                        "summary_sha256": "a" * 64,
                        "fuzz_seconds": 180,
                        "passed_stages": [
                            s for s in gate_attestation.GCP_STAGE_ORDER if s not in set(gcp_skipped or [])
                        ],
                        "failed_stages": [],
                    },
                    commit=sha,
                    receipts_dir=receipts,
                )

            # Seed commit anc0 touching all domains and attesting all 8 gates
            anc0 = commit_files(
                {
                    "internal/database/store.go": "package database\n",
                    "android/app/src/main/jni/bubble_detector_core.cpp": "// v1\n",
                    "web/reader/host/BubbleHost.ts": "export const a = 1;\n",
                    "android/app/src/main/App.kt": "class App\n",
                },
                "feat: touch all domains",
            )
            attest_all_heavy_on_head(anc0, gcp_skipped=[])

            # Case 1 (Positive) + Case 2 (Negative NON_INHERITABLE_GATES):
            # Docs-only commit on top of anc0 inherits all 6 heavy gates, NEVER fast_ci / local_real_upgrade_canary!
            c_docs = commit_files({"docs/release-notes/v4.7.1.md": "# v4.7.1\n"}, "docs: release notes")
            res_c1 = self._run_gates(
                repo, receipts, ["--base", base_sha, "--head", c_docs, "--tag", "v4.7.1", "--verify-receipts", "--json"]
            )
            self.assertEqual(res_c1.returncode, 1)
            d_c1 = json.loads(res_c1.stdout)
            self.assertEqual(d_c1["missing_gates"], ["fast_ci", "local_real_upgrade_canary"])
            self.assertEqual(d_c1["failed_gates"], [])
            self.assertEqual(d_c1["missing_gcp_stages"], [])
            for g in ("go_race", "cpp_fuzz_60s", "web_e2e_dual", "real_bubble_5a", "android_kvm_smoke"):
                self.assertEqual(d_c1["inherited_gates"][g], anc0)
            self.assertEqual(
                d_c1["inherited_gates"]["gcp_arm64_heavy"],
                {
                    "go-fuzz:kobo": anc0,
                    "cpp-fuzz": anc0,
                    "soak": anc0,
                    "resource-matrix": anc0,
                    "docker": anc0,
                    "apk": anc0,
                },
            )

            # Attest ONLY fast_ci + canary on c_docs -> full PASS!
            gate_attestation.record_attested_receipt(
                repo, "fast_ci", "PASS", valid_fast_ci_metrics(), commit=c_docs, receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                repo, "local_real_upgrade_canary", "PASS", valid_canary_metrics(), commit=c_docs, receipts_dir=receipts
            )
            res_c1_ok = self._run_gates(
                repo, receipts, ["--base", base_sha, "--head", c_docs, "--tag", "v4.7.1", "--verify-receipts", "--json"]
            )
            self.assertEqual(res_c1_ok.returncode, 0, res_c1_ok.stdout + res_c1_ok.stderr)
            self.assertTrue(json.loads(res_c1_ok.stdout)["verified"])

            # Case 3 (Negative): Touching Go code invalidates go_race + soak/resource-matrix/docker, while untouched android/bubble/cpp inherit!
            c_go_edit = commit_files({"internal/database/store.go": "package database // edit\n"}, "fix: db")
            vr_c3 = gate_attestation.verify_receipts_with_details(
                receipts,
                c_go_edit,
                ["go_race", "cpp_fuzz_60s", "web_e2e_dual", "real_bubble_5a", "android_kvm_smoke", "gcp_arm64_heavy"],
                repo=repo,
                changed_files=[
                    "internal/database/store.go",
                    "android/app/src/main/jni/bubble_detector_core.cpp",
                    "web/reader/host/BubbleHost.ts",
                    "android/app/src/main/App.kt",
                ],
                base_ref=base_sha,
            )
            self.assertFalse(vr_c3["verified"])
            self.assertEqual(vr_c3["missing_gates"], ["go_race", "gcp_arm64_heavy"])
            self.assertEqual(vr_c3["missing_gcp_stages"], ["go-fuzz:kobo", "soak", "resource-matrix", "docker"])
            self.assertEqual(vr_c3["inherited_gates"]["android_kvm_smoke"], anc0)
            self.assertEqual(vr_c3["inherited_gates"]["real_bubble_5a"], anc0)
            self.assertEqual(vr_c3["inherited_gates"]["gcp_arm64_heavy"], {"cpp-fuzz": anc0, "apk": anc0})

            # Case 4 (Negative): Runner script changes invalidate inheritance via GATE_RUNNER_EXTRA_RULES!
            runner_cases = [
                ("scripts/go-test-race.sh", "go_race"),
                ("scripts/heavy-verify/run-all.sh", "cpp_fuzz_60s"),
                ("scripts/verify-web-e2e-dual.sh", "web_e2e_dual"),
                ("scripts/build-reader.sh", "web_e2e_dual"),
                ("scripts/lib/real_bubble_ratchet.py", "real_bubble_5a"),
                ("scripts/lib/android_harness/real_bubble_runner.py", "real_bubble_5a"),
                ("scripts/build-reader.sh", "real_bubble_5a"),
                ("scripts/verify-android-kvm-matrix.sh", "android_kvm_smoke"),
                ("scripts/verify-android-emu-smoke.sh", "android_kvm_smoke"),
                ("scripts/lib/android_harness/smoke_runner.py", "android_kvm_smoke"),
            ]
            for runner_rel, invalidated_gate in runner_cases:
                with self.subTest(runner=runner_rel, gate=invalidated_gate):
                    run_cmd(["git", "checkout", "-q", anc0], cwd=repo)
                    c_run = commit_files({runner_rel: "# edited runner\n"}, f"chore: edit {runner_rel}")
                    vr = gate_attestation.verify_receipts_with_details(
                        receipts, c_run, [invalidated_gate], repo=repo, base_ref=base_sha
                    )
                    self.assertFalse(vr["verified"], f"editing {runner_rel} must invalidate {invalidated_gate}")
                    self.assertEqual(vr["missing_gates"], [invalidated_gate])

            # Case 5 (Negative — Anti-Masking Guard on <head_sha>):
            # Head has FAIL / PARTIAL / tampered HMAC / bad base metrics -> MUST FAIL and never inherit anc0!
            run_cmd(["git", "checkout", "-q", anc0], cwd=repo)
            c_mask = commit_files({"docs/mask.md": "mask test\n"}, "docs: mask check")
            gate_attestation.record_attested_receipt(
                repo, "go_race", "FAIL", valid_go_race_metrics(packages_passed=1, packages_failed=1), commit=c_mask, receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                repo, "real_bubble_5a", "PARTIAL", valid_real_bubble_partial_metrics(), commit=c_mask, receipts_dir=receipts
            )
            write_raw_signed_gate(
                repo,
                receipts,
                c_mask,
                "gcp_arm64_heavy",
                "PASS",
                {"remote_exit_code": 1, "cleanup_verified": True, "summary_sha256": "a" * 64, "skipped_stages": []},
            )
            vr_mask = gate_attestation.verify_receipts_with_details(
                receipts,
                c_mask,
                ["go_race", "real_bubble_5a", "gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/database/store.go"],
                base_ref=base_sha,
            )
            self.assertFalse(vr_mask["verified"])
            self.assertEqual(vr_mask["failed_gates"], ["go_race", "real_bubble_5a", "gcp_arm64_heavy"])
            self.assertEqual(vr_mask["inherited_gates"], {})
            self.assertEqual(vr_mask["missing_gcp_stages"], ["go-fuzz:kobo", "soak", "resource-matrix", "docker"])

            # Tampered HMAC on head go_race also triggers Anti-Masking Guard
            mask_rfile = receipts / f"{c_mask}.json"
            raw_mask = json.loads(mask_rfile.read_text(encoding="utf-8"))
            raw_mask["gates"]["go_race"]["status"] = "PASS"  # breaks HMAC
            mask_rfile.write_text(json.dumps(raw_mask), encoding="utf-8")
            vr_tamper_head = gate_attestation.verify_receipts_with_details(
                receipts, c_mask, ["go_race"], repo=repo, base_ref=base_sha
            )
            self.assertFalse(vr_tamper_head["verified"])
            self.assertEqual(vr_tamper_head["failed_gates"], ["go_race"])
            self.assertIn("hmac_sha256", vr_tamper_head["invalid_reasons"]["go_race"])

            # Case 6 (Negative — Invalid Ancestor): PARTIAL / tampered / legacy v1 ancestor is never inherited!
            run_cmd(["git", "checkout", "-q", base_sha], cwd=repo)
            bad_anc = commit_files({"web/reader/host/BubbleTwo.ts": "export const b = 2;\n"}, "feat: bubble two")
            gate_attestation.record_attested_receipt(
                repo, "real_bubble_5a", "PARTIAL", valid_real_bubble_partial_metrics(), commit=bad_anc, receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                repo, "web_e2e_dual", "PASS", {"browsers": ["chromium", "webkit"], "suites_passed": 10, "suites_failed": 0},
                commit=bad_anc, receipts_dir=receipts,
            )
            # Tamper web_e2e_dual HMAC on ancestor
            bad_anc_file = receipts / f"{bad_anc}.json"
            bad_anc_data = json.loads(bad_anc_file.read_text(encoding="utf-8"))
            sig = bad_anc_data["gates"]["web_e2e_dual"]["hmac_sha256"]
            bad_anc_data["gates"]["web_e2e_dual"]["hmac_sha256"] = ("0" if sig[0] != "0" else "1") + sig[1:]
            bad_anc_file.write_text(json.dumps(bad_anc_data), encoding="utf-8")

            c_after_bad = commit_files({"docs/after_bad.md": "ok\n"}, "docs: after bad anc")
            vr_bad_anc = gate_attestation.verify_receipts_with_details(
                receipts, c_after_bad, ["real_bubble_5a", "web_e2e_dual"], repo=repo, base_ref=base_sha
            )
            self.assertFalse(vr_bad_anc["verified"])
            self.assertEqual(vr_bad_anc["missing_gates"], ["real_bubble_5a", "web_e2e_dual"])
            self.assertEqual(vr_bad_anc["inherited_gates"], {})

            # Case 7 (Positive & Negative — gcp_arm64_heavy per-stage compositional inheritance):
            run_cmd(["git", "checkout", "-q", base_sha], cwd=repo)
            c_apk_anc = commit_files({"android/app/src/main/Comp.kt": "class Comp\n"}, "feat: android comp")
            gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "1" * 64,
                    "skipped_stages": ["go-fuzz", "cpp-fuzz", "soak", "docker"],
                },
                commit=c_apk_anc,
                receipts_dir=receipts,
            )
            c_db_anc = commit_files({"internal/database/comp.go": "package database\n"}, "feat: db comp")
            gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "2" * 64,
                    "fuzz_seconds": 180,
                    "passed_stages": ["go-fuzz:kobo", "soak", "resource-matrix", "docker"],
                    "failed_stages": [],
                },
                commit=c_db_anc,
                receipts_dir=receipts,
            )
            c_comp_docs = commit_files({"docs/comp.md": "ok\n"}, "docs: comp")
            vr_comp = gate_attestation.verify_receipts_with_details(
                receipts,
                c_comp_docs,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["android/app/src/main/Comp.kt", "internal/database/comp.go", "docs/comp.md"],
                base_ref=base_sha,
            )
            self.assertTrue(vr_comp["verified"], vr_comp)
            self.assertEqual(vr_comp["missing_gcp_stages"], [])
            self.assertEqual(
                vr_comp["inherited_gates"]["gcp_arm64_heavy"],
                {
                    "go-fuzz:kobo": c_db_anc,
                    "soak": c_db_anc,
                    "resource-matrix": c_db_anc,
                    "docker": c_db_anc,
                    "apk": c_apk_anc,
                },
            )

            # Now edit Android again -> apk invalidated while go-fuzz:kobo+soak+resource-matrix+docker remain inherited from c_db_anc!
            c_comp_apk2 = commit_files({"android/app/src/main/Comp.kt": "class Comp2\n"}, "fix: android comp2")
            r_partial_gcp = self._run_gates(
                repo,
                receipts,
                ["--base", base_sha, "--head", c_comp_apk2, "--tag", "v4.7.1", "--verify-receipts", "--json"],
            )
            self.assertEqual(r_partial_gcp.returncode, 1)
            d_partial = json.loads(r_partial_gcp.stdout)
            self.assertEqual(d_partial["missing_gcp_stages"], ["apk"])
            self.assertEqual(
                d_partial["inherited_gates"]["gcp_arm64_heavy"],
                {"go-fuzz:kobo": c_db_anc, "soak": c_db_anc, "resource-matrix": c_db_anc, "docker": c_db_anc},
            )
            self.assertEqual(
                d_partial["gate_commands"]["gcp_arm64_heavy"],
                "run-release-heavy-verify.sh --skip-go-fuzz --skip-cpp-fuzz --skip-soak --skip-resource-matrix --skip-docker",
            )
            # Run ONLY apk on c_comp_apk2 -> combines head(apk) + c_db_anc(go-fuzz:kobo, soak, resource-matrix, docker) -> PASS!
            gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "3" * 64,
                    "skipped_stages": ["go-fuzz", "cpp-fuzz", "soak", "resource-matrix", "docker"],
                },
                commit=c_comp_apk2,
                receipts_dir=receipts,
            )
            vr_combined = gate_attestation.verify_receipts_with_details(
                receipts,
                c_comp_apk2,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["android/app/src/main/Comp.kt", "internal/database/comp.go"],
                base_ref=base_sha,
            )
            self.assertTrue(vr_combined["verified"], vr_combined)
            self.assertEqual(vr_combined["missing_gcp_stages"], [])
            self.assertEqual(
                vr_combined["inherited_gates"]["gcp_arm64_heavy"],
                {"go-fuzz:kobo": c_db_anc, "soak": c_db_anc, "resource-matrix": c_db_anc, "docker": c_db_anc},
            )

            # Case 8 (Boundary — 20-commit cap without base_ref vs 50-commit cap with base_ref, including base itself):
            run_cmd(["git", "checkout", "-q", base_sha], cwd=repo)
            b_chain = commit_files({"internal/natsort/chain.go": "package natsort\n"}, "feat: chain base")
            gate_attestation.record_attested_receipt(
                repo, "go_race", "PASS", valid_go_race_metrics(packages_passed=1), commit=b_chain, receipts_dir=receipts
            )
            cur = b_chain
            for idx in range(25):
                cur = commit_files({"docs/chain.md": f"step {idx}\n"}, f"docs: step {idx}")
            # Depth 25: NOT inherited without base_ref (cap 20), INHERITED with base_ref=b_chain (cap 50, base included)!
            vr_no_base = gate_attestation.verify_receipts_with_details(
                receipts, cur, ["go_race"], repo=repo, base_ref=""
            )
            self.assertFalse(vr_no_base["verified"], "depth 25 must exceed 20-commit cap when base_ref is empty")
            vr_with_base = gate_attestation.verify_receipts_with_details(
                receipts, cur, ["go_race"], repo=repo, base_ref=b_chain
            )
            self.assertTrue(vr_with_base["verified"], vr_with_base)
            self.assertEqual(vr_with_base["inherited_gates"]["go_race"], b_chain)

            # Push 27 more docs commits -> depth 52 > 50 cap -> NOT inherited even with base_ref=b_chain!
            for idx in range(25, 52):
                cur = commit_files({"docs/chain.md": f"step {idx}\n"}, f"docs: step {idx}")
            vr_over_50 = gate_attestation.verify_receipts_with_details(
                receipts, cur, ["go_race"], repo=repo, base_ref=b_chain
            )
            self.assertFalse(vr_over_50["verified"], "depth 52 must exceed 50-commit cap even with base_ref")
            self.assertEqual(vr_over_50["missing_gates"], ["go_race"])

            # Case 9 (Nit-1): base_ref resolving to head_sha must return [] ancestors (never cross base_ref!)
            self.assertEqual(gate_attestation._enumerate_candidate_ancestors(repo, c_docs, base_ref=c_docs), [])
            vr_same_base = gate_attestation.verify_receipts_with_details(
                receipts, c_docs, ["go_race"], repo=repo, base_ref=c_docs
            )
            self.assertFalse(vr_same_base["verified"])
            self.assertEqual(vr_same_base["missing_gates"], ["go_race"])
            self.assertEqual(vr_same_base["inherited_gates"], {})

            # Case 10 (P1-4 — Head top-level envelope guard):
            # <head> has schema_version=1 or tampered tree_oid and does NOT contain go_race/gcp_arm64_heavy ->
            # MUST mark all required gates as failed and refuse ancestor inheritance!
            run_cmd(["git", "checkout", "-q", anc0], cwd=repo)
            c_v1_head = commit_files({"docs/v1_head.md": "v1\n"}, "docs: v1 head receipt")
            (receipts / f"{c_v1_head}.json").write_text(
                json.dumps({
                    "schema_version": 1,
                    "commit_sha": c_v1_head,
                    "tree_oid": gate_attestation.resolve_commit_tree_oid(repo, c_v1_head),
                    "gates": {},
                }),
                encoding="utf-8",
            )
            vr_v1_head = gate_attestation.verify_receipts_with_details(
                receipts,
                c_v1_head,
                ["go_race", "gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/database/store.go"],
                base_ref=base_sha,
            )
            self.assertFalse(vr_v1_head["verified"])
            self.assertEqual(vr_v1_head["failed_gates"], ["go_race", "gcp_arm64_heavy"])
            self.assertEqual(vr_v1_head["missing_gates"], [])
            self.assertEqual(vr_v1_head["inherited_gates"], {})
            self.assertIn("schema_version", vr_v1_head["invalid_reasons"]["go_race"])
            self.assertEqual(vr_v1_head["missing_gcp_stages"], ["go-fuzz:kobo", "soak", "resource-matrix", "docker"])

            run_cmd(["git", "checkout", "-q", anc0], cwd=repo)
            c_bad_tree_head = commit_files({"docs/bad_tree.md": "bad tree\n"}, "docs: bad tree head receipt")
            real_tree = gate_attestation.resolve_commit_tree_oid(repo, c_bad_tree_head)
            wrong_tree = ("0" if real_tree[0] != "0" else "1") + real_tree[1:]
            (receipts / f"{c_bad_tree_head}.json").write_text(
                json.dumps({
                    "schema_version": 2,
                    "commit_sha": c_bad_tree_head,
                    "tree_oid": wrong_tree,
                    "gates": {},
                }),
                encoding="utf-8",
            )
            vr_bad_tree = gate_attestation.verify_receipts_with_details(
                receipts,
                c_bad_tree_head,
                ["go_race"],
                repo=repo,
                base_ref=base_sha,
            )
            self.assertFalse(vr_bad_tree["verified"])
            self.assertEqual(vr_bad_tree["failed_gates"], ["go_race"])
            self.assertEqual(vr_bad_tree["inherited_gates"], {})
            self.assertIn("tree_oid", vr_bad_tree["invalid_reasons"]["go_race"])

            # Case 11 (P1-3 — Ancestor Anti-Masking Guard):
            # A1(PASS) -> A2(FAIL / PARTIAL / tampered / corrupted / schema_v1 / bad tree_oid / bad metrics) -> A3(docs)
            # MUST break at A2 and refuse falling back to A1!
            def _make_chain_a1_a2_a3(label: str) -> tuple[str, str, str]:
                run_cmd(["git", "checkout", "-q", anc0], cwd=repo)
                a2 = commit_files({"docs/chain_mask.md": f"{label}-a2\n"}, f"docs: {label} a2")
                a3 = commit_files({"docs/chain_mask.md": f"{label}-a3\n"}, f"docs: {label} a3")
                return anc0, a2, a3

            # 11a: A2 has explicit FAIL for go_race & gcp_arm64_heavy -> A3 must NOT inherit from A1 (anc0)
            _, a2_fail, a3_fail = _make_chain_a1_a2_a3("fail")
            run_cmd(["git", "checkout", "-q", a2_fail], cwd=repo)
            gate_attestation.record_attested_receipt(
                repo, "go_race", "FAIL", valid_go_race_metrics(packages_passed=1, packages_failed=1),
                commit=a2_fail, receipts_dir=receipts,
            )
            gate_attestation.record_attested_receipt(
                repo, "gcp_arm64_heavy", "FAIL",
                {"remote_exit_code": 1, "cleanup_verified": True, "summary_sha256": "b" * 64, "skipped_stages": []},
                commit=a2_fail, receipts_dir=receipts,
            )
            vr_11a = gate_attestation.verify_receipts_with_details(
                receipts,
                a3_fail,
                ["go_race", "gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/database/store.go"],
                base_ref=base_sha,
            )
            self.assertFalse(vr_11a["verified"])
            self.assertEqual(vr_11a["missing_gates"], ["go_race", "gcp_arm64_heavy"])
            self.assertEqual(vr_11a["inherited_gates"], {})
            self.assertEqual(vr_11a["missing_gcp_stages"], ["go-fuzz:kobo", "soak", "resource-matrix", "docker"])

            # 11b: A2 has PARTIAL real_bubble_5a -> A3 must NOT inherit real_bubble_5a from A1 (anc0),
            # while unrelated absent gate go_race on valid A2 receipt MAY still inherit from A1!
            _, a2_partial, a3_partial = _make_chain_a1_a2_a3("partial")
            run_cmd(["git", "checkout", "-q", a2_partial], cwd=repo)
            gate_attestation.record_attested_receipt(
                repo, "real_bubble_5a", "PARTIAL", valid_real_bubble_partial_metrics(),
                commit=a2_partial, receipts_dir=receipts,
            )
            vr_11b = gate_attestation.verify_receipts_with_details(
                receipts,
                a3_partial,
                ["real_bubble_5a", "go_race"],
                repo=repo,
                base_ref=base_sha,
            )
            self.assertFalse(vr_11b["verified"])
            self.assertEqual(vr_11b["missing_gates"], ["real_bubble_5a"])
            self.assertEqual(vr_11b["passed_gates"], ["go_race"])
            self.assertEqual(vr_11b["inherited_gates"], {"go_race": anc0})

            # 11c: A2 has tampered HMAC on go_race -> A3 must NOT inherit from A1 (anc0)
            _, a2_tamper, a3_tamper = _make_chain_a1_a2_a3("tamper")
            run_cmd(["git", "checkout", "-q", a2_tamper], cwd=repo)
            gate_attestation.record_attested_receipt(
                repo, "go_race", "PASS", valid_go_race_metrics(packages_passed=1),
                commit=a2_tamper, receipts_dir=receipts,
            )
            t_path = receipts / f"{a2_tamper}.json"
            t_data = json.loads(t_path.read_text(encoding="utf-8"))
            t_sig = t_data["gates"]["go_race"]["hmac_sha256"]
            t_data["gates"]["go_race"]["hmac_sha256"] = ("0" if t_sig[0] != "0" else "1") + t_sig[1:]
            t_path.write_text(json.dumps(t_data), encoding="utf-8")
            vr_11c = gate_attestation.verify_receipts_with_details(
                receipts, a3_tamper, ["go_race"], repo=repo, base_ref=base_sha
            )
            self.assertFalse(vr_11c["verified"])
            self.assertEqual(vr_11c["missing_gates"], ["go_race"])
            self.assertEqual(vr_11c["inherited_gates"], {})

            # 11d: A2 has corrupted receipt JSON -> blocks ALL gates (go_race & gcp_arm64_heavy) from falling back to A1
            _, a2_corrupt, a3_corrupt = _make_chain_a1_a2_a3("corrupt")
            (receipts / f"{a2_corrupt}.json").write_text("{not-valid-json", encoding="utf-8")
            vr_11d = gate_attestation.verify_receipts_with_details(
                receipts,
                a3_corrupt,
                ["go_race", "gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/database/store.go"],
                base_ref=base_sha,
            )
            self.assertFalse(vr_11d["verified"])
            self.assertEqual(vr_11d["missing_gates"], ["go_race", "gcp_arm64_heavy"])
            self.assertEqual(vr_11d["inherited_gates"], {})

            # 11e: A2 has schema_version=1 or mismatched tree_oid -> blocks fallback to A1
            _, a2_v1, a3_v1 = _make_chain_a1_a2_a3("anc_v1")
            (receipts / f"{a2_v1}.json").write_text(
                json.dumps({
                    "schema_version": 1,
                    "commit_sha": a2_v1,
                    "tree_oid": gate_attestation.resolve_commit_tree_oid(repo, a2_v1),
                    "gates": {},
                }),
                encoding="utf-8",
            )
            vr_11e = gate_attestation.verify_receipts_with_details(
                receipts, a3_v1, ["go_race"], repo=repo, base_ref=base_sha
            )
            self.assertFalse(vr_11e["verified"])
            self.assertEqual(vr_11e["missing_gates"], ["go_race"])

            # 11f: A2 has valid PASS HMAC for go_race but invalid metrics (packages_passed=0) -> blocks fallback to A1
            _, a2_badm, a3_badm = _make_chain_a1_a2_a3("anc_badm")
            run_cmd(["git", "checkout", "-q", a2_badm], cwd=repo)
            gate_attestation.record_attested_receipt(
                repo, "go_race", "PASS", valid_go_race_metrics(packages_passed=0),
                commit=a2_badm, receipts_dir=receipts,
            )
            vr_11f = gate_attestation.verify_receipts_with_details(
                receipts, a3_badm, ["go_race"], repo=repo, base_ref=base_sha
            )
            self.assertFalse(vr_11f["verified"])
            self.assertEqual(vr_11f["missing_gates"], ["go_race"])
            self.assertEqual(vr_11f["inherited_gates"], {})


if __name__ == "__main__":
    unittest.main()
