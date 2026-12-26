"""Unit & isolated synthetic git-repo tests for scripts/verify-mutation-audit.py."""

from __future__ import annotations

import contextlib
import hashlib
import importlib.util
import io
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest import mock


REPO_ROOT = Path(__file__).resolve().parents[1]
AUDITOR_SCRIPT = REPO_ROOT / "scripts" / "verify-mutation-audit.py"


def _load_auditor_module():
    spec = importlib.util.spec_from_file_location("verify_mutation_audit_mod", AUDITOR_SCRIPT)
    assert spec is not None and spec.loader is not None
    mod = importlib.util.module_from_spec(spec)
    sys.modules["verify_mutation_audit_mod"] = mod
    spec.loader.exec_module(mod)
    return mod


def _git(cwd: Path, *args: str) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        ["git", "-C", str(cwd), *args],
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        check=True,
    )


def _make_synthetic_go_repo(root: Path) -> Path:
    repo = root / "repo"
    (repo / "guard").mkdir(parents=True, exist_ok=True)
    (repo / "go.mod").write_text("module example.invalid/muttest\n\ngo 1.22\n", encoding="utf-8")
    (repo / "guard" / "gate.go").write_text(
        "package guard\n\n"
        "func AllowSize(n int) bool {\n"
        "\treturn n > 0\n"
        "}\n\n"
        "func UntestedGuard(flag bool) bool {\n"
        "\tif flag {\n"
        "\t\treturn true\n"
        "\t}\n"
        "\treturn false\n"
        "}\n",
        encoding="utf-8",
    )
    (repo / "guard" / "gate_test.go").write_text(
        "package guard\n\n"
        "import \"testing\"\n\n"
        "func TestAllowSizeBoundary(t *testing.T) {\n"
        "\tif AllowSize(0) {\n"
        "\t\tt.Fatal(\"zero size must be rejected\")\n"
        "\t}\n"
        "\tif !AllowSize(1) {\n"
        "\t\tt.Fatal(\"positive size must be allowed\")\n"
        "\t}\n"
        "}\n\n"
        "func TestWeakUntestedGuard(t *testing.T) {\n"
        "\t_ = UntestedGuard(true)\n"
        "}\n",
        encoding="utf-8",
    )
    _git(repo, "init", "-q")
    _git(repo, "config", "user.email", "test@example.invalid")
    _git(repo, "config", "user.name", "Mutation Test")
    _git(repo, "add", ".")
    _git(repo, "commit", "-q", "-m", "init synthetic go module")
    return repo


def _sha256(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()


def _worktree_count(repo: Path) -> int:
    out = _git(repo, "worktree", "list", "--porcelain").stdout
    return sum(1 for line in out.splitlines() if line.startswith("worktree "))


class VerifyMutationAuditTests(unittest.TestCase):
    def test_real_catalog_anchors_are_unique_and_present(self) -> None:
        mod = _load_auditor_module()
        self.assertGreaterEqual(len(mod.MUTANT_CATALOG), 15)
        errors = mod.validate_catalog_anchors(REPO_ROOT, mod.MUTANT_CATALOG)
        self.assertEqual(errors, [], f"Real catalog anchor drift detected: {errors}")

    def test_apply_anchor_mutation_edge_cases(self) -> None:
        mod = _load_auditor_module()
        text = "a > 0\nb > 0\nc == 1\n"

        replaced, err = mod.apply_anchor_mutation(text, "c == 1", "c != 1")
        self.assertIsNone(err)
        self.assertEqual(replaced, "a > 0\nb > 0\nc != 1\n")

        _, err_missing = mod.apply_anchor_mutation(text, "not_present", "x")
        self.assertEqual(err_missing, "ANCHOR_MISSING")

        _, err_ambig = mod.apply_anchor_mutation(text, "> 0", ">= 0")
        self.assertEqual(err_ambig, "ANCHOR_AMBIGUOUS")

        _, err_noop = mod.apply_anchor_mutation(text, "c == 1", "c == 1")
        self.assertEqual(err_noop, "INVALID_MUTANT")

    def test_classify_go_test_outcome_strict_rules(self) -> None:
        mod = _load_auditor_module()

        status, _ = mod.classify_go_test_outcome(1, "--- FAIL: TestX (0.01s)\nFAIL\tpkg\t0.02s\n", "", False)
        self.assertEqual(status, "KILLED")

        status, _ = mod.classify_go_test_outcome(0, "ok  \tpkg\t0.02s\n", "", False)
        self.assertEqual(status, "SURVIVED")

        status, _ = mod.classify_go_test_outcome(
            0, "testing: warning: no tests to run\nPASS\nok  \tpkg\t0.01s\n", "", False
        )
        self.assertEqual(status, "NO_TESTS_MATCHED")

        status, _ = mod.classify_go_test_outcome(
            1, "FAIL\tpkg [build failed]\n", "# pkg\nfile.go:10: undefined: foo\n", False
        )
        self.assertEqual(status, "BUILD_ERROR")

        status, _ = mod.classify_go_test_outcome(
            1,
            "testing: invalid regexp for -test.run: error parsing regexp: missing closing ): `^TestBroken(`\n",
            "",
            False,
        )
        self.assertEqual(status, "ERROR")

        status, _ = mod.classify_go_test_outcome(-1, "", "", True)
        self.assertEqual(status, "TIMEOUT")

    def test_validate_catalog_anchors_rejects_invalid_test_regex(self) -> None:
        mod = _load_auditor_module()
        with tempfile.TemporaryDirectory(prefix="ma-mut-re-") as td:
            root = Path(td)
            repo = _make_synthetic_go_repo(root)
            bad_spec = mod.MutantSpec(
                id="T_BAD_REGEX",
                category="test",
                description="malformed regex must be rejected upfront",
                file="guard/gate.go",
                anchor="\treturn n > 0",
                mutated="\treturn n >= 0",
                package="./guard",
                test_regex="^TestUnclosed(",
            )
            errors = mod.validate_catalog_anchors(repo, (bad_spec,))
            self.assertEqual(len(errors), 1, errors)
            self.assertIn("invalid test_regex", errors[0])

    def test_isolated_worktree_kill_survive_missing_build_error_and_zero_pollution(self) -> None:
        mod = _load_auditor_module()
        with tempfile.TemporaryDirectory(prefix="ma-mut-ut-") as td:
            root = Path(td)
            repo = _make_synthetic_go_repo(root)
            tmp_work_root = root / "tmp-wt"
            gate_file = repo / "guard" / "gate.go"
            orig_hash = _sha256(gate_file)

            killed_spec = mod.MutantSpec(
                id="T01_kill",
                category="test",
                description="flip > to >= caught by boundary test",
                file="guard/gate.go",
                anchor="\treturn n > 0",
                mutated="\treturn n >= 0",
                package="./guard",
                test_regex="^TestAllowSizeBoundary$",
            )
            survive_spec = mod.MutantSpec(
                id="T02_survive",
                category="test",
                description="weak test misses flipped branch",
                file="guard/gate.go",
                anchor="\tif flag {\n\t\treturn true\n\t}",
                mutated="\tif !flag {\n\t\treturn true\n\t}",
                package="./guard",
                test_regex="^TestWeakUntestedGuard$",
            )
            missing_spec = mod.MutantSpec(
                id="T03_missing",
                category="test",
                description="missing anchor must fail explicitly",
                file="guard/gate.go",
                anchor="nonexistent_anchor_xyz",
                mutated="replacement_xyz",
                package="./guard",
                test_regex="^TestAllowSizeBoundary$",
            )
            build_err_spec = mod.MutantSpec(
                id="T04_build_error",
                category="test",
                description="invalid Go syntax must be BUILD_ERROR not KILLED",
                file="guard/gate.go",
                anchor="\treturn n > 0",
                mutated="\treturn undefinedIdent > 0",
                package="./guard",
                test_regex="^TestAllowSizeBoundary$",
            )

            # 1. 100% kill score via CLI main() -> exit code 0, main worktree untouched, zero leftover worktrees.
            buf_ok = io.StringIO()
            with mock.patch.object(mod, "MUTANT_CATALOG", (killed_spec,)), contextlib.redirect_stdout(buf_ok):
                rc_ok = mod.main(["--repo", str(repo), "--workers", "1", "--json"])
            self.assertEqual(rc_ok, 0, buf_ok.getvalue())
            ok_report = json.loads(buf_ok.getvalue())
            self.assertTrue(ok_report["ok"], ok_report)
            self.assertEqual(ok_report["killed"], 1)
            self.assertEqual(ok_report["survived"], 0)
            self.assertEqual(ok_report["errors"], 0)
            self.assertEqual(ok_report["kill_rate_pct"], 100.0)
            self.assertEqual(_sha256(gate_file), orig_hash)
            self.assertEqual(_worktree_count(repo), 1)

            # 2. Mixed batch with survivor, missing anchor, and build error -> CLI MUST exit non-zero (1).
            buf_fail = io.StringIO()
            with mock.patch.object(
                mod,
                "MUTANT_CATALOG",
                (killed_spec, survive_spec, missing_spec, build_err_spec),
            ), contextlib.redirect_stdout(buf_fail):
                rc_fail = mod.main(["--repo", str(repo), "--workers", "1", "--json"])
            self.assertEqual(rc_fail, 1, buf_fail.getvalue())
            fail_report = json.loads(buf_fail.getvalue())
            self.assertFalse(fail_report["ok"])
            by_id = {r["id"]: r["status"] for r in fail_report["results"]}
            self.assertEqual(by_id["T01_kill"], "KILLED")
            self.assertEqual(by_id["T02_survive"], "SURVIVED")
            self.assertEqual(by_id["T03_missing"], "ANCHOR_MISSING")
            self.assertEqual(by_id["T04_build_error"], "BUILD_ERROR")
            self.assertEqual(fail_report["killed"], 1)
            self.assertEqual(fail_report["survived"], 1)
            self.assertEqual(fail_report["errors"], 2)
            self.assertEqual(_sha256(gate_file), orig_hash)
            self.assertEqual(_worktree_count(repo), 1)
            self.assertFalse(tmp_work_root.exists())

    def test_worktree_pool_cleans_up_unconditionally_on_interrupt(self) -> None:
        mod = _load_auditor_module()
        with tempfile.TemporaryDirectory(prefix="ma-mut-intr-") as td:
            root = Path(td)
            repo = _make_synthetic_go_repo(root)
            tmp_work_root = root / "tmp-wt"
            captured_dirs: list[Path] = []

            with self.assertRaises(KeyboardInterrupt):
                with mod.TempWorktreePool(repo, 2, tmp_root=tmp_work_root) as wts:
                    captured_dirs.extend(wts)
                    self.assertEqual(len(wts), 2)
                    self.assertEqual(_worktree_count(repo), 3)
                    raise KeyboardInterrupt("simulated abort")

            for wt in captured_dirs:
                self.assertFalse(wt.exists(), f"leaked worktree directory: {wt}")
            self.assertEqual(_worktree_count(repo), 1)
            self.assertEqual(list(tmp_work_root.iterdir()), [])

    def test_cli_list_and_unknown_only_id(self) -> None:
        proc_list = subprocess.run(
            [sys.executable, str(AUDITOR_SCRIPT), "--list", "--json"],
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            check=False,
        )
        self.assertEqual(proc_list.returncode, 0, proc_list.stderr)
        items = json.loads(proc_list.stdout)
        self.assertGreaterEqual(len(items), 15)

        proc_bad = subprocess.run(
            [sys.executable, str(AUDITOR_SCRIPT), "--only", "NO_SUCH_MUTANT"],
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            check=False,
        )
        self.assertEqual(proc_bad.returncode, 2)


if __name__ == "__main__":
    unittest.main()
