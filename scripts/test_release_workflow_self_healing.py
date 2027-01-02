"""Unit and real-Git E2E tests for post-v4.11 release workflow self-healing (WF-01..WF-03)."""

from __future__ import annotations

import importlib.util
import json
import os
from pathlib import Path
import re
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
import gate_inheritance_policy  # noqa: E402

_GATES_SPEC = importlib.util.spec_from_file_location("compute_required_gates_mod", SCRIPTS_DIR / "compute-required-gates.py")
assert _GATES_SPEC is not None and _GATES_SPEC.loader is not None
compute_required_gates_mod = importlib.util.module_from_spec(_GATES_SPEC)
_GATES_SPEC.loader.exec_module(compute_required_gates_mod)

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


def _run(cmd: list[str], *, cwd: Path, env: dict[str, str] | None = None, stdin_text: str | None = None, check: bool = True) -> subprocess.CompletedProcess[str]:
    proc = subprocess.run(cmd, cwd=str(cwd), env=env if env is not None else _git_env(), input=stdin_text, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
    if check and proc.returncode != 0:
        raise AssertionError(f"Command {cmd!r} failed (rc={proc.returncode})\nSTDOUT:\n{proc.stdout}\nSTDERR:\n{proc.stderr}")
    return proc


def _passing_runs_json(sha: str) -> str:
    return json.dumps({
        "total_count": 2,
        "workflow_runs": [
            {"id": 101, "name": "CI", "path": ".github/workflows/test.yml", "head_branch": "main", "head_sha": sha, "status": "completed", "conclusion": "success", "run_attempt": 1},
            {"id": 102, "name": "Extended Verification", "path": ".github/workflows/extended-verify.yml", "head_branch": "main", "head_sha": sha, "status": "completed", "conclusion": "success", "run_attempt": 1},
        ],
    })


def _valid_fast_ci() -> dict[str, object]:
    return {"privacy_rc": 0, "privacy_violations": 0, "ui_bundle_rc": 0, "node_tests_rc": 0, "py_tests_rc": 0, "go_vet_rc": 0, "go_vet_windows_rc": 0, "docs_drift_checked": False, "docs_drift_rc": 0}


def _valid_canary() -> dict[str, object]:
    return {
        "sandbox_passed": True, "live_25600_passed": True, "sandbox_health_ms": 220, "live_health_ms": 180,
        "sandbox_core_migration_ms": 3800, "sandbox_aux_core_migration_ms": 1500, "sandbox_full_fts_ms": 95000,
        "sandbox_warm_restart_ms": 190, "error_count": 0, "sqlite_busy_count": 0,
        "conservation_audit_passed": True, "thumbnail_http_probes_passed": True, "thumbnail_http_probes_checked": 2,
    }


def _valid_web_e2e() -> dict[str, object]:
    return {"browsers": ["chromium", "webkit"], "suites_passed": 10, "suites_failed": 0}


def _valid_go_race(packages_passed: int = 2) -> dict[str, object]:
    return {"full_suite": True, "packages_passed": packages_passed, "packages_failed": 0}


class TestPrePushLock0StatefulRetract(unittest.TestCase):
    def _setup_repo_with_remote_tag(self, root: Path, tag: str = "v4.11.0") -> tuple[Path, Path, Path, dict[str, str], str]:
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

        (clone / "README.md").write_text("# Synthetic Repo\n", encoding="utf-8")
        _run(["git", "add", "."], cwd=clone)
        _run(["git", "commit", "-q", "-m", "chore: init"], cwd=clone)
        init_sha = _run(["git", "rev-parse", "HEAD"], cwd=clone).stdout.strip()

        receipts = root / "receipts"
        denylist = root / "empty-denylist.txt"
        denylist.write_text("# empty\n", encoding="utf-8")
        base_env = _git_env({"MA_GATE_RECEIPTS_DIR": str(receipts), "MA_PRIVACY_DENYLIST_FILE": str(denylist), "MA_PREPUSH_DOCS_DRIFT_SCRIPT": str(root / "no-drift.py")})
        _run(["git", "push", "-q", "-u", "origin", "main"], cwd=clone, env=base_env)
        gate_attestation.record_attested_receipt(clone, "fast_ci", "PASS", _valid_fast_ci(), commit=init_sha, runner="scripts/verify-fast-ci.sh", receipts_dir=receipts)
        gate_attestation.record_attested_receipt(clone, "local_real_upgrade_canary", "PASS", _valid_canary(), commit=init_sha, runner="verify-local-upgrade-canary", receipts_dir=receipts)
        _run(["git", "tag", tag], cwd=clone)
        _run(["git", "push", "-q", "origin", tag], cwd=clone, env=dict(base_env, MA_PREPUSH_GITHUB_RUNS_JSON=_passing_runs_json(init_sha), MA_PREPUSH_GITHUB_RELEASES_JSON="[]"))
        return bare, clone, receipts, base_env, init_sha

    def test_lock0_blocks_by_default_and_allows_404_and_draft_with_0600_audit(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-wf01-ok-") as td:
            root = Path(td)
            bare, clone, receipts, base_env, init_sha = self._setup_repo_with_remote_tag(root, "v4.11.0")
            audit_path = receipts / "tag-retract-audit.jsonl"

            for extra in ({}, {"MA_ALLOW_UNPUBLISHED_TAG_RETRACT": "1"}, {"MA_ALLOW_UNPUBLISHED_TAG_RETRACT": "1", "MA_UNPUBLISHED_TAG_RETRACT_REASON": "   \t\n "}, {"MA_UNPUBLISHED_TAG_RETRACT_REASON": "missing enable flag"}):
                res = _run(["git", "push", "origin", ":refs/tags/v4.11.0"], cwd=clone, env=dict(base_env, **extra), check=False)
                self.assertNotEqual(res.returncode, 0, f"expected Lock 0 block for {extra}")
                self.assertIn("[LOCK 0]", res.stderr)
            self.assertFalse(audit_path.exists())

            env_404 = dict(base_env, MA_ALLOW_UNPUBLISHED_TAG_RETRACT="1", MA_UNPUBLISHED_TAG_RETRACT_REASON="fix flaky test before publish", MA_PREPUSH_GH_RELEASE_MOCK='404:{"message":"Not Found"}')
            r_del = _run(["git", "push", "origin", ":refs/tags/v4.11.0"], cwd=clone, env=env_404, check=False)
            self.assertEqual(r_del.returncode, 0, r_del.stderr)
            self.assertIn("[PRE-PUSH AUDIT][LOCK 0 PRE-PUBLIC TAG RETRACT]", r_del.stderr)
            self.assertNotIn("v4.11.0", _run(["git", "tag", "-l"], cwd=bare).stdout.splitlines())

            self.assertTrue(audit_path.is_file())
            self.assertEqual(stat.S_IMODE(audit_path.parent.stat().st_mode), 0o700)
            self.assertEqual(stat.S_IMODE(audit_path.stat().st_mode), 0o600)
            rec1 = json.loads(audit_path.read_text(encoding="utf-8").splitlines()[0])
            self.assertEqual((rec1["tag"], rec1["action"], rec1["remote_oid"], rec1["release_state"], rec1["reason"]), ("v4.11.0", "delete", init_sha, "absent", "fix flaky test before publish"))
            self.assertTrue(rec1["timestamp"])

            _run(["git", "push", "-q", "origin", "v4.11.0"], cwd=clone, env=dict(base_env, MA_PREPUSH_GITHUB_RUNS_JSON=_passing_runs_json(init_sha), MA_PREPUSH_GITHUB_RELEASES_JSON="[]"))
            (clone / "README.md").write_text("# Updated\n", encoding="utf-8")
            _run(["git", "add", "README.md"], cwd=clone)
            _run(["git", "commit", "-q", "-m", "docs: update"], cwd=clone)
            _run(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)
            sha2 = _run(["git", "rev-parse", "HEAD"], cwd=clone).stdout.strip()
            _run(["git", "tag", "-f", "v4.11.0", sha2], cwd=clone)

            env_draft = dict(
                base_env,
                MA_ALLOW_UNPUBLISHED_TAG_RETRACT="1",
                MA_UNPUBLISHED_TAG_RETRACT_REASON="repoint draft tag after fix",
                MA_PREPUSH_GH_RELEASE_HTTP_CODE="200",
                MA_PREPUSH_GH_RELEASE_JSON='{"id":42,"draft":true,"tag_name":"v4.11.0"}',
                MA_PREPUSH_GITHUB_RUNS_JSON=_passing_runs_json(sha2),
                MA_PREPUSH_GITHUB_RELEASES_JSON="[]",
            )
            r_ow_l2 = _run(["git", "push", "-f", "origin", "v4.11.0"], cwd=clone, env=env_draft, check=False)
            self.assertNotEqual(r_ow_l2.returncode, 0)
            self.assertIn("[PRE-PUSH AUDIT][LOCK 0 PRE-PUBLIC TAG RETRACT]", r_ow_l2.stderr)
            self.assertIn("[LAYER 2]", r_ow_l2.stderr)
            # Deferred audit commit: blocked downstream push must NOT append a phantom overwrite audit line!
            self.assertEqual(len(audit_path.read_text(encoding="utf-8").splitlines()), 1)

            gate_attestation.record_attested_receipt(clone, "fast_ci", "PASS", _valid_fast_ci(), commit=sha2, runner="scripts/verify-fast-ci.sh", receipts_dir=receipts)
            gate_attestation.record_attested_receipt(clone, "local_real_upgrade_canary", "PASS", _valid_canary(), commit=sha2, runner="verify-local-upgrade-canary", receipts_dir=receipts)
            r_ow_ok = _run(["git", "push", "-f", "origin", "v4.11.0"], cwd=clone, env=env_draft, check=False)
            self.assertEqual(r_ow_ok.returncode, 0, r_ow_ok.stderr)
            self.assertEqual(_run(["git", "rev-parse", "refs/tags/v4.11.0"], cwd=bare).stdout.strip(), sha2)
            rec_last = json.loads(audit_path.read_text(encoding="utf-8").splitlines()[-1])
            self.assertEqual((rec_last["action"], rec_last["release_state"], rec_last["remote_oid"], rec_last["local_oid"]), ("overwrite", "draft", init_sha, sha2))

    def test_lock0_fail_closes_published_errors_bad_json_missing_gh_and_gh_api(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-wf01-failclosed-") as td:
            root = Path(td)
            bare, clone, receipts, base_env, init_sha = self._setup_repo_with_remote_tag(root, "v4.11.0")
            audit_path = receipts / "tag-retract-audit.jsonl"
            retract_base = dict(base_env, MA_ALLOW_UNPUBLISHED_TAG_RETRACT="1", MA_UNPUBLISHED_TAG_RETRACT_REASON="attempt retract")

            r_pub = _run(["git", "push", "origin", ":refs/tags/v4.11.0"], cwd=clone, env=dict(retract_base, MA_PREPUSH_GH_RELEASE_MOCK='200:{"draft":false,"tag_name":"v4.11.0"}'), check=False)
            self.assertNotEqual(r_pub.returncode, 0)
            self.assertIn("[LOCK 0]", r_pub.stderr)
            self.assertIn("draft=false", r_pub.stderr)
            self.assertIn("v4.11.0", _run(["git", "tag", "-l"], cwd=bare).stdout.splitlines())
            self.assertFalse(audit_path.exists())

            bad_mocks = [
                ("http_500", '500:{"message":"Internal Server Error"}'),
                ("http_403", '403:{"message":"Forbidden"}'),
                ("http_401", '401:{"message":"Bad credentials"}'),
                ("http_429", '429:{"message":"rate limit"}'),
                ("http_302", '302:{}'),
                ("bad_json", '200:{not-json'),
                ("json_list", '200:[{"draft":true}]'),
                ("missing_draft", '200:{"tag_name":"v4.11.0"}'),
                ("string_draft", '200:{"draft":"true"}'),
                ("int_draft", '200:{"draft":1}'),
                ("null_draft", '200:{"draft":null}'),
                ("no_colon", "200"),
                ("non_numeric_code", 'abc:{"draft":true}'),
            ]
            for label, mock_val in bad_mocks:
                with self.subTest(case=label):
                    res = _run(["git", "push", "origin", ":refs/tags/v4.11.0"], cwd=clone, env=dict(retract_base, MA_PREPUSH_GH_RELEASE_MOCK=mock_val), check=False)
                    self.assertNotEqual(res.returncode, 0, f"{label} must Fail-Close")
                    self.assertIn("[LOCK 0]", res.stderr)
            self.assertFalse(audit_path.exists())

            bad_tag_res = _run([str(clone / "scripts" / "git-hooks" / "pre-push"), "origin", str(bare)], cwd=clone, env=dict(retract_base, MA_PREPUSH_GH_RELEASE_MOCK='404:{}'), stdin_text=f"(delete) {'0' * 40} refs/tags/v1..2 {init_sha}\n", check=False)
            self.assertNotEqual(bad_tag_res.returncode, 0)
            self.assertIn("[LOCK 0]", bad_tag_res.stderr)

            no_gh_bin = root / "no-gh-bin"
            no_gh_bin.mkdir()
            for tool in ("bash", "sh", "git", "python3", "mktemp", "rm", "tr", "awk", "cp", "head", "cat", "dirname"):
                found = shutil.which(tool)
                if found:
                    os.symlink(found, no_gh_bin / tool)
            r_no_gh = _run(["git", "push", "origin", ":refs/tags/v4.11.0"], cwd=clone, env=dict(retract_base, PATH=str(no_gh_bin)), check=False)
            self.assertNotEqual(r_no_gh.returncode, 0)
            self.assertIn("[LOCK 0]", r_no_gh.stderr)
            self.assertIn("gh", r_no_gh.stderr.lower())

            fake_gh = no_gh_bin / "gh"
            fake_gh.write_text(
                "#!/usr/bin/env bash\n"
                "case \"${FAKE_GH_CASE:-}\" in\n"
                "  published) printf 'HTTP/2 200\\r\\n\\r\\n{\"draft\":false}\\n'; exit 0 ;;\n"
                "  err500)    printf 'HTTP/2 500\\r\\n\\r\\n{\"message\":\"boom\"}\\n'; exit 1 ;;\n"
                "  bad200rc)  printf 'HTTP/2 200\\r\\n\\r\\n{\"draft\":true}\\n'; exit 1 ;;\n"
                "  repo404)   printf 'HTTP/2 404\\r\\n\\r\\n{\"message\":\"Not Found\"}\\n'; exit 1 ;;\n"
                "  absent404)\n"
                "    if [[ \"$*\" == *\"releases/tags/\"* ]]; then\n"
                "      printf 'HTTP/2 404\\r\\n\\r\\n{\"message\":\"Not Found\"}\\n'; exit 1\n"
                "    fi\n"
                "    printf 'HTTP/2 200\\r\\n\\r\\n[]\\n'; exit 0 ;;\n"
                "  realdraft404)\n"
                "    if [[ \"$*\" == *\"releases/tags/\"* ]]; then\n"
                "      printf 'HTTP/2 404\\r\\n\\r\\n{\"message\":\"Not Found\"}\\n'; exit 1\n"
                "    fi\n"
                "    printf 'HTTP/2 200\\r\\n\\r\\n[{\"tag_name\":\"v4.11.0\",\"draft\":true}]\\n'; exit 0 ;;\n"
                "  draft200)  printf 'HTTP/1.1 100 Continue\\r\\n\\r\\nHTTP/2 200\\r\\n\\r\\n{\"draft\":true}\\n'; exit 0 ;;\n"
                "esac\n"
                "echo 'network error' >&2; exit 1\n",
                encoding="utf-8",
            )
            os.chmod(fake_gh, 0o755)

            for bad_case in ("published", "err500", "bad200rc", "repo404", "network"):
                with self.subTest(fake_gh_case=bad_case):
                    res = _run(["git", "push", "origin", ":refs/tags/v4.11.0"], cwd=clone, env=dict(retract_base, PATH=str(no_gh_bin), FAKE_GH_CASE=bad_case), check=False)
                    self.assertNotEqual(res.returncode, 0, f"gh case={bad_case} must block")
                    self.assertIn("[LOCK 0]", res.stderr)

            # Real GitHub URL must strictly reject any MA_PREPUSH_GH_RELEASE_* / MA_PREPUSH_GH_REPO mock injection!
            for gh_url in ("https://github.com/xJogger/MangaAlpha.git", "git@github.com:xJogger/MangaAlpha.git"):
                res_gh_inj = _run(
                    [str(clone / "scripts" / "git-hooks" / "pre-push"), "origin", gh_url],
                    cwd=clone,
                    env=dict(retract_base, MA_PREPUSH_GH_RELEASE_STATUS="404"),
                    stdin_text=f"(delete) {'0' * 40} refs/tags/v4.11.0 {init_sha}\n",
                    check=False,
                )
                self.assertNotEqual(res_gh_inj.returncode, 0)
                self.assertIn("forbidden on real GitHub remotes", res_gh_inj.stderr)

            # Real GitHub URL derives owner/repo directly from remote URL (e.g., fork/repo) and resolves 404->draft via releases list!
            res_real_draft = _run(
                [str(clone / "scripts" / "git-hooks" / "pre-push"), "origin", "https://github.com/xJogger/MangaAlpha.git"],
                cwd=clone,
                env=dict(retract_base, PATH=str(no_gh_bin), FAKE_GH_CASE="realdraft404"),
                stdin_text=f"(delete) {'0' * 40} refs/tags/v4.11.0 {init_sha}\n",
                check=False,
            )
            self.assertEqual(res_real_draft.returncode, 0, res_real_draft.stderr)
            last_rec = json.loads(audit_path.read_text(encoding="utf-8").splitlines()[-1])
            self.assertEqual((last_rec["release_state"], last_rec["release_state_source"], last_rec["repo_slug"]), ("draft", "gh_api", "xJogger/MangaAlpha"))

            # Receipts dir inside repository root must fail-close!
            res_in_repo = _run(
                ["git", "push", "origin", ":refs/tags/v4.11.0"],
                cwd=clone,
                env=dict(retract_base, MA_GATE_RECEIPTS_DIR=str(clone / ".in-repo-receipts"), MA_PREPUSH_GH_RELEASE_STATUS="404"),
                check=False,
            )
            self.assertNotEqual(res_in_repo.returncode, 0)
            self.assertIn("outside repository root", res_in_repo.stderr)

            r_gh_404 = _run(["git", "push", "origin", ":refs/tags/v4.11.0"], cwd=clone, env=dict(retract_base, PATH=str(no_gh_bin), FAKE_GH_CASE="absent404"), check=False)
            self.assertEqual(r_gh_404.returncode, 0, r_gh_404.stderr)
            self.assertIn("[PRE-PUSH AUDIT][LOCK 0 PRE-PUBLIC TAG RETRACT]", r_gh_404.stderr)

            repush_env = dict(base_env, MA_PREPUSH_GITHUB_RUNS_JSON=_passing_runs_json(init_sha), MA_PREPUSH_GITHUB_RELEASES_JSON="[]")
            _run(["git", "push", "-q", "origin", "v4.11.0"], cwd=clone, env=repush_env)
            r_gh_draft = _run(["git", "push", "origin", ":refs/tags/v4.11.0"], cwd=clone, env=dict(retract_base, PATH=str(no_gh_bin), FAKE_GH_CASE="draft200"), check=False)
            self.assertEqual(r_gh_draft.returncode, 0, r_gh_draft.stderr)
            self.assertEqual(json.loads(audit_path.read_text(encoding="utf-8").splitlines()[-1])["release_state"], "draft")

            _run(["git", "push", "-q", "origin", "v4.11.0"], cwd=clone, env=repush_env)
            r_human = _run(
                ["git", "push", "origin", ":refs/tags/v4.11.0"],
                cwd=clone,
                env=dict(retract_base, MA_PREPUSH_GH_RELEASE_MOCK='200:{"draft":false}', MA_ALLOW_TAG_REWRITE_APPROVED_BY_USER="1", MA_ALLOW_TAG_REWRITE_REASON="explicit human override"),
                check=False,
            )
            self.assertEqual(r_human.returncode, 0, r_human.stderr)
            self.assertIn("LOCK 0 TAG REWRITE BREAK-GLASS ACTIVE", r_human.stderr)


class TestPureUnitTestGateInheritance(unittest.TestCase):
    def test_web_e2e_dual_excludes_go_tests_only_and_pure_test_delta_classifier(self) -> None:
        go_test_only = [
            "internal/httpserver/komga_test.go",
            "internal/archive/zip_test.go",
            "internal/kobo/sync_test.go",
            "internal/thumbnail/service_test.go",
            "cmd/server/main_test.go",
        ]
        gates, _ = compute_required_gates_mod.compute_required_gates(go_test_only)
        self.assertIn("go_race", gates)
        self.assertNotIn("web_e2e_dual", gates)

        for prod_file in ("internal/httpserver/sse.go", "internal/archive/zip.go", "cmd/server/main.go", "web/reader/progress.e2e.py", "web/reader/host/KomgaHostBridge.ts"):
            with self.subTest(prod_file=prod_file):
                req, _ = compute_required_gates_mod.compute_required_gates([prod_file])
                self.assertIn("web_e2e_dual", req)

        self.assertTrue(gate_inheritance_policy.is_pure_unit_test_only_delta([]))
        self.assertTrue(gate_inheritance_policy.is_pure_unit_test_only_delta([
            "internal/httpserver/foo_test.go",
            "cmd/server/main_test.go",
            "scripts/invariants-gate.test.cjs",
            "scripts/helpers/bubble-detector-test-harness.cjs",
            "scripts/helpers/gate_test_fixtures.py",
            "scripts/test_release_workflow_self_healing.py",
            "android/app/src/test/java/FooTest.kt",
            "android/app/src/testStandard/java/StdTest.kt",
            "android/app/src/testEink/java/EinkTest.kt",
            "android/app/src/androidTest/java/InstrTest.kt",
            "android/app/src/main/jni/tests/host_bubble_detector_test.cpp",
        ]))
        for bad_delta in (
            None, [""], ["README.md"], ["docs/release-notes/v4.11.1.md"], ["internal/httpserver/sse.go"],
            ["scripts/verify-fast-ci.sh"], ["scripts/lib/gate_attestation.py"], ["scripts/lib/test_nested.py"],
            ["scripts/helpers/../lib/gate_attestation.py"],
            ["web/reader/progress.e2e.py"], ["android/app/src/main/java/App.kt"],
            ["android/app/src/test/../main/java/App.kt"], ["internal/httpserver/foo_test.go", "README.md"],
        ):
            with self.subTest(bad_delta=bad_delta):
                self.assertFalse(gate_inheritance_policy.is_pure_unit_test_only_delta(bad_delta))

    def test_real_git_web_e2e_and_canary_pure_test_inheritance_with_anti_masking(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-wf02-inherit-") as td:
            root = Path(td)
            repo = root / "repo"
            repo.mkdir()
            receipts = root / "receipts"
            _run(["git", "init", "-q"], cwd=repo)

            def commit_files(files: dict[str, str], msg: str) -> str:
                for rel, content in files.items():
                    p = repo / rel
                    p.parent.mkdir(parents=True, exist_ok=True)
                    p.write_text(content, encoding="utf-8")
                    _run(["git", "add", rel], cwd=repo)
                _run(["git", "commit", "-q", "-m", msg], cwd=repo)
                return _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            base_sha = commit_files({"README.md": "# base\n"}, "chore: base")
            anc0 = commit_files({"internal/httpserver/sse.go": "package httpserver\n", "docs/release-notes/v4.11.1.md": "# v4.11.1\n"}, "feat: rc")
            gate_attestation.record_attested_receipt(repo, "fast_ci", "PASS", _valid_fast_ci(), commit=anc0, receipts_dir=receipts)
            gate_attestation.record_attested_receipt(repo, "go_race", "PASS", _valid_go_race(), commit=anc0, receipts_dir=receipts)
            gate_attestation.record_attested_receipt(repo, "web_e2e_dual", "PASS", _valid_web_e2e(), commit=anc0, receipts_dir=receipts)
            gate_attestation.record_attested_receipt(repo, "local_real_upgrade_canary", "PASS", _valid_canary(), commit=anc0, receipts_dir=receipts)
            gate_attestation.record_attested_receipt(
                repo, "gcp_arm64_heavy", "PASS",
                {"remote_exit_code": 0, "cleanup_verified": True, "summary_sha256": "a" * 64, "fuzz_seconds": 180, "passed_stages": ["soak", "docker"], "failed_stages": []},
                commit=anc0, receipts_dir=receipts,
            )

            # 1. Pure Go/JS/Py test commit inherits web_e2e_dual + local_real_upgrade_canary + gcp; fast_ci & go_race stay missing.
            c_pure_tests = commit_files(
                {"internal/httpserver/sse_test.go": "package httpserver\n", "scripts/test_dummy.py": "# test\n", "scripts/dummy.test.cjs": "// test\n"},
                "test: fix flaky unit tests",
            )
            vr_missing = gate_attestation.verify_receipts_with_details(
                receipts, c_pure_tests, ["fast_ci", "go_race", "web_e2e_dual", "gcp_arm64_heavy", "local_real_upgrade_canary"],
                repo=repo, changed_files=["internal/httpserver/sse.go", "docs/release-notes/v4.11.1.md", "internal/httpserver/sse_test.go"],
                tag="v4.11.1", base_ref=base_sha,
            )
            self.assertFalse(vr_missing["verified"])
            self.assertEqual(vr_missing["missing_gates"], ["fast_ci", "go_race"])
            self.assertEqual(vr_missing["inherited_gates"]["web_e2e_dual"], anc0)
            self.assertEqual(vr_missing["inherited_gates"]["local_real_upgrade_canary"], anc0)
            self.assertEqual(vr_missing["inherited_gates"]["gcp_arm64_heavy"], {"soak": anc0, "docker": anc0})

            gate_attestation.record_attested_receipt(repo, "fast_ci", "PASS", _valid_fast_ci(), commit=c_pure_tests, receipts_dir=receipts)
            gate_attestation.record_attested_receipt(repo, "go_race", "PASS", _valid_go_race(), commit=c_pure_tests, receipts_dir=receipts)
            cli_ok = _run(
                [sys.executable, str(GATES_TOOL), "--repo", str(repo), "--receipts-dir", str(receipts), "--base", base_sha, "--head", c_pure_tests, "--tag", "v4.11.1", "--verify-receipts", "--json"],
                cwd=REPO_ROOT, check=False,
            )
            self.assertEqual(cli_ok.returncode, 0, cli_ok.stdout + cli_ok.stderr)
            cli_payload = json.loads(cli_ok.stdout)
            self.assertTrue(cli_payload["verified"])
            self.assertEqual(cli_payload["inherited_gates"]["web_e2e_dual"], anc0)
            self.assertEqual(cli_payload["inherited_gates"]["local_real_upgrade_canary"], anc0)

            # 1b. Android pure unit test commit also inherits local_real_upgrade_canary cleanly.
            _run(["git", "checkout", "-q", anc0], cwd=repo)
            c_android_test = commit_files({"android/app/src/test/java/A.kt": "class A\n", "android/app/src/main/jni/tests/host_x.cpp": "// ok\n"}, "test: android unit")
            vr_android_canary = gate_attestation.verify_receipts_with_details(receipts, c_android_test, ["local_real_upgrade_canary"], repo=repo, tag="v4.11.1", base_ref=base_sha)
            self.assertTrue(vr_android_canary["verified"])
            self.assertEqual(vr_android_canary["inherited_gates"]["local_real_upgrade_canary"], anc0)

            # 2. Anti-masking: intermediate FAIL canary ancestor blocks inheriting anc0 PASS!
            _run(["git", "checkout", "-q", anc0], cwd=repo)
            c_fail_anc = commit_files({"internal/httpserver/a_test.go": "package httpserver\n"}, "test: mid fail")
            gate_attestation.record_attested_receipt(repo, "local_real_upgrade_canary", "FAIL", dict(_valid_canary(), error_count=1), commit=c_fail_anc, receipts_dir=receipts)
            c_after_fail = commit_files({"internal/httpserver/b_test.go": "package httpserver\n"}, "test: after fail")
            vr_masked = gate_attestation.verify_receipts_with_details(receipts, c_after_fail, ["local_real_upgrade_canary"], repo=repo, tag="v4.11.1", base_ref=base_sha)
            self.assertFalse(vr_masked["verified"])
            self.assertEqual(vr_masked["missing_gates"], ["local_real_upgrade_canary"])
            self.assertNotIn("local_real_upgrade_canary", vr_masked["inherited_gates"])

            # 3. Anti-masking: head itself failing canary reports failed_gates (never inherits anc0)!
            _run(["git", "checkout", "-q", anc0], cwd=repo)
            c_head_fail = commit_files({"internal/httpserver/c_test.go": "package httpserver\n"}, "test: head fail")
            gate_attestation.record_attested_receipt(repo, "local_real_upgrade_canary", "FAIL", dict(_valid_canary(), error_count=2), commit=c_head_fail, receipts_dir=receipts)
            vr_head_fail = gate_attestation.verify_receipts_with_details(receipts, c_head_fail, ["local_real_upgrade_canary"], repo=repo, tag="v4.11.1", base_ref=base_sha)
            self.assertFalse(vr_head_fail["verified"])
            self.assertEqual(vr_head_fail["failed_gates"], ["local_real_upgrade_canary"])

            # 4. Non-test deltas MUST block local_real_upgrade_canary (and prod/e2e/runner block web_e2e_dual)!
            for rel, expected_blocked in (
                ("README.md", ["local_real_upgrade_canary"]),
                ("internal/httpserver/sse.go", ["web_e2e_dual", "local_real_upgrade_canary"]),
                ("web/reader/progress.e2e.py", ["web_e2e_dual", "local_real_upgrade_canary"]),
                ("scripts/verify-web-e2e-dual.sh", ["web_e2e_dual", "local_real_upgrade_canary"]),
            ):
                with self.subTest(rel=rel):
                    _run(["git", "checkout", "-q", anc0], cwd=repo)
                    c_block = commit_files({rel: "// changed\n"}, f"chore: touch {rel}")
                    vr_b = gate_attestation.verify_receipts_with_details(receipts, c_block, expected_blocked, repo=repo, tag="v4.11.1", base_ref=base_sha)
                    self.assertFalse(vr_b["verified"])
                    self.assertEqual(vr_b["missing_gates"], expected_blocked)


class TestReleaseAndExtendedWorkflows(unittest.TestCase):
    def test_release_yml_removes_duplicate_bare_go_test_and_keeps_ci_precheck(self) -> None:
        release_yml = (REPO_ROOT / ".github" / "workflows" / "release.yml").read_text(encoding="utf-8")
        for token in ("Verify commit passed CI", ".github/workflows/test.yml", '.head_branch == "main"', ".run_attempt == 1", "bash scripts/build-reader.sh", "go vet ./...", "--draft", "--verify-tag"):
            self.assertIn(token, release_yml)
        self.assertNotIn("run: go test ./...", release_yml)
        self.assertIsNone(re.search(r"^\s*schedule\s*:", release_yml, re.MULTILINE))
        self.assertIsNone(re.search(r"^\s*-?\s*cron\s*:", release_yml, re.MULTILINE))

    def test_extended_verify_enables_windows_smoke_on_release_prep_files_only(self) -> None:
        verify_yml = (REPO_ROOT / ".github" / "workflows" / "extended-verify.yml").read_text(encoding="utf-8")
        m = re.search(r"- name:\s*Classify changed paths\r?\n[\s\S]*?\n([ ]+)run:\s*\|\r?\n([\s\S]*?)(?=\n(?:[ ]{6}- |[ ]{2}[A-Za-z0-9_-]+:)|$)", verify_yml)
        assert m is not None
        indent = " " * (len(m.group(1)) + 2)
        script = "\n".join(line[len(indent):] if line.startswith(indent) else line for line in m.group(2).splitlines())

        with tempfile.TemporaryDirectory(prefix="ma-wf03-ext-") as td:
            root = Path(td)
            _run(["git", "init", "-q"], cwd=root)

            def commit_rel(rel: str, body: str) -> str:
                p = root / rel
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_text(body, encoding="utf-8")
                _run(["git", "add", rel], cwd=root)
                _run(["git", "commit", "-q", "-m", f"chore: {rel}"], cwd=root)
                return _run(["git", "rev-parse", "HEAD"], cwd=root).stdout.strip()

            def run_filter(before_sha: str) -> dict[str, str]:
                out_file = root / "gh-output.txt"
                out_file.write_text("", encoding="utf-8")
                env = _git_env({"GITHUB_OUTPUT": str(out_file), "EVENT_NAME": "push", "REF_NAME": "main", "REF_TYPE": "branch", "FULL_REF": "refs/heads/main", "PR_BASE_SHA": "", "PUSH_BEFORE": before_sha, "INPUT_RUN_READER_E2E": "", "INPUT_RUN_ANDROID_UNIT": "", "INPUT_RUN_WINDOWS_UNIT": ""})
                _run(["bash", "-c", script], cwd=root, env=env)
                return dict(ln.split("=", 1) for ln in out_file.read_text(encoding="utf-8").splitlines() if "=" in ln)

            s0 = commit_rel("README.md", "base\n")
            s1 = commit_rel("docs/release-notes/v4.11.1.md", "# v4.11.1\n")
            self.assertEqual(run_filter(s0), {"should_run_reader": "false", "should_run_android": "false", "should_run_windows": "true"})
            s2 = commit_rel("internal/buildinfo/buildinfo.go", 'package buildinfo\nvar Version = "v4.11.1"\n')
            self.assertEqual(run_filter(s1), {"should_run_reader": "false", "should_run_android": "true", "should_run_windows": "true"})
            commit_rel("internal/httpserver/komga.go", "package httpserver\n")
            self.assertEqual(run_filter(s2), {"should_run_reader": "true", "should_run_android": "true", "should_run_windows": "false"})


if __name__ == "__main__":
    unittest.main()
