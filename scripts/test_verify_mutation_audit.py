"""Focused unit & synthetic git-repo tests for `--diff` incremental mutation mode in verify-mutation-audit.py."""

from __future__ import annotations

import contextlib
import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import time
import unittest


REPO_ROOT = Path(__file__).resolve().parents[1]
AUDITOR_SCRIPT = REPO_ROOT / "scripts" / "verify-mutation-audit.py"


def _load_auditor_module():
    spec = importlib.util.spec_from_file_location("verify_mutation_audit_diff_mod", AUDITOR_SCRIPT)
    assert spec is not None and spec.loader is not None
    mod = importlib.util.module_from_spec(spec)
    sys.modules["verify_mutation_audit_diff_mod"] = mod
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


def _init_git_repo(repo: Path) -> None:
    repo.mkdir(parents=True, exist_ok=True)
    _git(repo, "init", "-q")
    _git(repo, "config", "user.email", "test@example.invalid")
    _git(repo, "config", "user.name", "Diff Mutation Test")


def _commit_all(repo: Path, msg: str) -> None:
    _git(repo, "add", "-A")
    _git(repo, "commit", "-q", "-m", msg)


def _sha256(path: Path) -> str:
    return hashlib.sha256(path.read_bytes()).hexdigest()


def _worktree_count(repo: Path) -> int:
    out = _git(repo, "worktree", "list", "--porcelain").stdout
    return sum(1 for line in out.splitlines() if line.startswith("worktree "))


def _assert_ch12_schema(tc: unittest.TestCase, report: dict) -> None:
    tc.assertEqual(report.get("schema_version"), 1)
    tc.assertEqual(report.get("tool"), "verify-mutation-audit")
    tc.assertEqual(report.get("mode"), "diff")
    tc.assertIn(report.get("status"), {"passed", "partial", "failed"})
    tc.assertIsInstance(report.get("stop_condition_met"), bool)
    tc.assertIsInstance(report.get("ok"), bool)
    for key in ("total", "killed", "survived", "errors", "kill_rate_pct", "results", "findings", "notes", "summary"):
        tc.assertIn(key, report, f"missing required report key {key!r}")
    summary = report["summary"]
    tc.assertEqual(set(summary.keys()), {"total_findings", "fixable", "non_fixable", "notes"})
    tc.assertEqual(summary["total_findings"], len(report["findings"]))
    tc.assertEqual(summary["fixable"] + summary["non_fixable"], summary["total_findings"])
    tc.assertEqual(summary["notes"], len(report["notes"]))
    tc.assertEqual(report["ok"], report["status"] != "failed")
    tc.assertEqual(
        report["stop_condition_met"],
        report["status"] != "failed" and summary["fixable"] == 0,
    )


class VerifyMutationAuditDiffTests(unittest.TestCase):
    def test_lexical_extractor_ignores_strings_comments_tags_generics_jsx_and_non_prod_files(self) -> None:
        mod = _load_auditor_module()
        with tempfile.TemporaryDirectory(prefix="ma-diff-lex-") as td:
            root = Path(td)

            # Go file with comments, strings, raw strings, struct tags, consts, and struct literals only.
            go_non_mutable = (
                "package sample\n\n"
                "import (\n"
                "\t\"fmt\"\n"
                ")\n\n"
                "const DefaultFlag = true\n\n"
                "type Config struct {\n"
                "\tEnabled bool `json:\"enabled\" validate:\"x>=0 && y<10\"`\n"
                "}\n\n"
                "func Noise() Config {\n"
                "\t// if a < b && c == true {\n"
                "\t/*\n"
                "\tif x <= 10 || y != 0 {\n"
                "\t\treturn true\n"
                "\t}\n"
                "\t*/\n"
                "\tmsg := \"a < b && c >= d && ok == true\"\n"
                "\traw := `if x > 0 {\n"
                "\t\treturn false\n"
                "\t}`\n"
                "\t_ = fmt.Sprint(msg, raw)\n"
                "\treturn Config{\n"
                "\t\tEnabled: true,\n"
                "\t}\n"
                "}\n"
            )
            all_lines = set(range(1, len(go_non_mutable.splitlines()) + 1))
            go_muts = mod.extract_diff_mutants_from_file(root, "pkg/noise.go", go_non_mutable, all_lines)
            self.assertEqual(go_muts, [], f"expected zero mutations from Go noise, got: {go_muts}")

            # TSX file with imports, interfaces, type aliases, generics, JSX, regex, template literals, comments, object literals.
            tsx_non_mutable = (
                "import React from 'react';\n"
                "export interface Item {\n"
                "  flag: boolean;\n"
                "}\n"
                "export type ListMap = {\n"
                "  ok: boolean;\n"
                "};\n"
                "const CONST_FLAG = true;\n"
                "export function View() {\n"
                "  // if (a < b && c === true) return false;\n"
                "  /* x <= y || z !== 0 */\n"
                "  const items: Array<string> = [];\n"
                "  const lookup = new Map<string, number>();\n"
                "  const re = /a <= b && c === true/g;\n"
                "  const text = 'x < y && ok === false';\n"
                "  const tpl = `a >= b && c != d`;\n"
                "  const cfg = { enabled: true, strict: false };\n"
                "  return <div data-ok=\"x>0\"><span>{items.length}</span></div>;\n"
                "}\n"
            )
            tsx_lines = set(range(1, len(tsx_non_mutable.splitlines()) + 1))
            tsx_muts = mod.extract_diff_mutants_from_file(root, "web/View.tsx", tsx_non_mutable, tsx_lines)
            self.assertEqual(tsx_muts, [], f"expected zero mutations from TSX noise, got: {tsx_muts}")

            # Non-production / generated / test files must be filtered out completely.
            sample_code = "package p\nfunc F(x int) bool { return x > 0 }\n"
            generated_go = "// Code generated by tool. DO NOT EDIT.\n" + sample_code
            for rel, txt in (
                ("pkg/a_test.go", sample_code),
                ("vendor/pkg/a.go", sample_code),
                ("pkg/a.pb.go", sample_code),
                ("pkg/a_gen.go", sample_code),
                ("pkg/generated.go", generated_go),
                ("web/a.test.js", "if (x > 0) return true;\n"),
                ("web/a.spec.ts", "if (x > 0) return true;\n"),
                ("node_modules/pkg/index.js", "if (x > 0) return true;\n"),
                ("dist/app.js", "if (x > 0) return true;\n"),
                ("internal/httpserver/static/reader_dist/app.js", "if (x > 0) return true;\n"),
                ("scripts/helper.cjs", "if (x > 0) return true;\n"),
                ("docs/README.md", "if (x > 0) return true;\n"),
            ):
                self.assertIsNone(
                    mod.classify_diff_production_language(rel, txt),
                    f"expected {rel!r} to be excluded as non-production",
                )

    def test_diff_list_extracts_exact_operators_and_honors_max_mutants_cap_and_head_only(self) -> None:
        mod = _load_auditor_module()
        with tempfile.TemporaryDirectory(prefix="ma-diff-list-") as td:
            repo = Path(td) / "repo"
            _init_git_repo(repo)
            (repo / "go.mod").write_text("module example.invalid/difflist\n\ngo 1.22\n", encoding="utf-8")
            (repo / "core").mkdir(parents=True, exist_ok=True)
            (repo / "web").mkdir(parents=True, exist_ok=True)

            # Base commit: untouched boundary lines must NOT appear in HEAD~1..HEAD diff.
            (repo / "core" / "rules.go").write_text(
                "package core\n\n"
                "func Existing(n int) bool {\n"
                "\treturn n > 100\n"
                "}\n",
                encoding="utf-8",
            )
            (repo / "web" / "logic.js").write_text(
                "function existing(v) {\n"
                "  return v === 0;\n"
                "}\n"
                "module.exports = { existing };\n",
                encoding="utf-8",
            )
            _commit_all(repo, "base commit")

            # Commit 2: add exact comparison, logical, and boolean boundaries in Go and JS.
            (repo / "core" / "rules.go").write_text(
                "package core\n\n"
                "func Existing(n int) bool {\n"
                "\treturn n > 100\n"
                "}\n\n"
                "func Added(a, b int, ok bool) bool {\n"
                "\tif a < b && b >= 2 {\n"
                "\t\treturn ok == true\n"
                "\t}\n"
                "\treturn false\n"
                "}\n",
                encoding="utf-8",
            )
            (repo / "web" / "logic.js").write_text(
                "function existing(v) {\n"
                "  return v === 0;\n"
                "}\n"
                "function added(x, y) {\n"
                "  if (x <= y || x !== 5) {\n"
                "    return true;\n"
                "  }\n"
                "  return x > 0;\n"
                "}\n"
                "module.exports = { existing, added };\n",
                encoding="utf-8",
            )
            _commit_all(repo, "add go and js boundary functions")

            # 1. --diff HEAD~1..HEAD --list --json extracts only added lines & zero worktrees created.
            buf = io.StringIO()
            with contextlib.redirect_stdout(buf):
                rc = mod.main(["--repo", str(repo), "--diff", "HEAD~1..HEAD", "--list", "--json"])
            self.assertEqual(rc, 0, buf.getvalue())
            payload = json.loads(buf.getvalue())
            self.assertEqual(payload["diff_range"], "HEAD~1..HEAD")
            self.assertEqual(_worktree_count(repo), 1)
            ops = {(m["file"], m["original_operator"], m["mutated_operator"]) for m in payload["mutants"]}
            expected_ops = {
                ("core/rules.go", "<", "<="),
                ("core/rules.go", "&&", "||"),
                ("core/rules.go", ">=", ">"),
                ("core/rules.go", "==", "!="),
                ("core/rules.go", "true", "false"),
                ("core/rules.go", "false", "true"),
                ("web/logic.js", "<=", "<"),
                ("web/logic.js", "||", "&&"),
                ("web/logic.js", "!==", "==="),
                ("web/logic.js", "true", "false"),
                ("web/logic.js", ">", ">="),
            }
            self.assertEqual(ops, expected_ops)
            # Untouched lines (line 4 in rules.go, line 2 in logic.js) must NOT be mutated.
            self.assertFalse(any(m["file"] == "core/rules.go" and m["line_no"] == 4 for m in payload["mutants"]))
            self.assertFalse(any(m["file"] == "web/logic.js" and m["line_no"] == 2 for m in payload["mutants"]))

            # 2. Single-ref shorthand (--diff HEAD~1) normalizes to HEAD~1..HEAD and respects --max-mutants cap.
            buf_cap = io.StringIO()
            with contextlib.redirect_stdout(buf_cap):
                rc_cap = mod.main(["--repo", str(repo), "--diff", "HEAD~1", "--max-mutants", "3", "--list", "--json"])
            self.assertEqual(rc_cap, 0, buf_cap.getvalue())
            cap_payload = json.loads(buf_cap.getvalue())
            self.assertEqual(cap_payload["diff_range"], "HEAD~1..HEAD")
            self.assertEqual(cap_payload["selected"], 3)
            self.assertEqual(len(cap_payload["mutants"]), 3)
            self.assertGreater(cap_payload["total_candidates"], 3)
            note_codes = [n["code"] for n in cap_payload["notes"]]
            self.assertIn("DIFF_MUTANTS_CAPPED", note_codes)
            # Selected mutants must remain deterministically sorted by (file, line_no, col).
            sort_keys = [(m["file"], m["line_no"], m["col"]) for m in cap_payload["mutants"]]
            self.assertEqual(sort_keys, sorted(sort_keys))

            # 3. Working-tree overlay vs --head-only.
            (repo / "core" / "rules.go").write_text(
                (repo / "core" / "rules.go").read_text(encoding="utf-8")
                + "\nfunc Uncommitted(z int) bool {\n\treturn z != 42\n}\n",
                encoding="utf-8",
            )
            wt_muts, _ = mod.discover_diff_mutants(repo, "HEAD~1..HEAD", head_only=False)
            head_muts, _ = mod.discover_diff_mutants(repo, "HEAD~1..HEAD", head_only=True)
            self.assertTrue(any(m.original_operator == "!=" and m.file == "core/rules.go" for m in wt_muts))
            self.assertFalse(any(m.original_operator == "!=" and m.file == "core/rules.go" for m in head_muts))

    def test_go_and_js_execution_kill_survive_unmapped_and_zero_pollution(self) -> None:
        mod = _load_auditor_module()
        with tempfile.TemporaryDirectory(prefix="ma-diff-exec-") as td:
            root = Path(td)
            repo = root / "repo"
            tmp_work_root = root / "tmp-wt"
            _init_git_repo(repo)
            (repo / "go.mod").write_text("module example.invalid/diffexec\n\ngo 1.22\n", encoding="utf-8")
            (repo / "guard").mkdir(parents=True, exist_ok=True)
            (repo / "web").mkdir(parents=True, exist_ok=True)

            # Base commit
            (repo / "guard" / "gate.go").write_text(
                "package guard\n\n"
                "func Base(n int) bool {\n"
                "\treturn n > 0\n"
                "}\n",
                encoding="utf-8",
            )
            (repo / "guard" / "gate_test.go").write_text(
                "package guard\n\n"
                "import \"testing\"\n\n"
                "func TestBase(t *testing.T) {\n"
                "\tif Base(0) || !Base(1) {\n"
                "\t\tt.Fatal(\"base boundary failed\")\n"
                "\t}\n"
                "}\n",
                encoding="utf-8",
            )
            (repo / "web" / "calc.js").write_text(
                "function base(n) {\n"
                "  return n > 0;\n"
                "}\n"
                "module.exports = { base };\n",
                encoding="utf-8",
            )
            (repo / "web" / "calc.test.cjs").write_text(
                "const test = require('node:test');\n"
                "const assert = require('node:assert/strict');\n"
                "const { base } = require('./calc.js');\n"
                "test('base', () => {\n"
                "  assert.equal(base(0), false);\n"
                "  assert.equal(base(1), true);\n"
                "});\n",
                encoding="utf-8",
            )
            _commit_all(repo, "initial commit")

            # Commit 2: strictly tested Go (duplicate line!) + strictly tested JS -> 100% KILLED (passed).
            (repo / "guard" / "gate.go").write_text(
                "package guard\n\n"
                "func Base(n int) bool {\n"
                "\treturn n > 0\n"
                "}\n\n"
                "func CheckPositive(n int) bool {\n"
                "\treturn n > 0\n"
                "}\n",
                encoding="utf-8",
            )
            (repo / "guard" / "gate_test.go").write_text(
                "package guard\n\n"
                "import \"testing\"\n\n"
                "func TestBaseAndPositive(t *testing.T) {\n"
                "\tif Base(0) || !Base(1) {\n"
                "\t\tt.Fatal(\"base boundary failed\")\n"
                "\t}\n"
                "\tif CheckPositive(0) || !CheckPositive(1) {\n"
                "\t\tt.Fatal(\"positive boundary failed\")\n"
                "\t}\n"
                "}\n",
                encoding="utf-8",
            )
            (repo / "web" / "calc.js").write_text(
                "function base(n) {\n"
                "  return n > 0;\n"
                "}\n"
                "function isAtLeastTen(n) {\n"
                "  return n >= 10;\n"
                "}\n"
                "module.exports = { base, isAtLeastTen };\n",
                encoding="utf-8",
            )
            (repo / "web" / "calc.test.cjs").write_text(
                "const test = require('node:test');\n"
                "const assert = require('node:assert/strict');\n"
                "const { base, isAtLeastTen } = require('./calc.js');\n"
                "test('boundaries', () => {\n"
                "  assert.equal(base(0), false);\n"
                "  assert.equal(base(1), true);\n"
                "  assert.equal(isAtLeastTen(9), false);\n"
                "  assert.equal(isAtLeastTen(10), true);\n"
                "});\n",
                encoding="utf-8",
            )
            _commit_all(repo, "add well-tested go and js boundaries")

            gate_hash_before = _sha256(repo / "guard" / "gate.go")
            calc_hash_before = _sha256(repo / "web" / "calc.js")

            pass_report = mod.run_diff_mutation_audit(
                repo,
                "HEAD~1..HEAD",
                workers=2,
                timeout_seconds=15.0,
                tmp_root=tmp_work_root,
            )
            _assert_ch12_schema(self, pass_report)
            self.assertTrue(pass_report["ok"], pass_report)
            self.assertEqual(pass_report["status"], "passed")
            self.assertTrue(pass_report["stop_condition_met"])
            self.assertEqual(pass_report["total"], 2)
            self.assertEqual(pass_report["killed"], 2)
            self.assertEqual(pass_report["survived"], 0)
            self.assertEqual(pass_report["errors"], 0)
            self.assertEqual(pass_report["kill_rate_pct"], 100.0)
            self.assertEqual(_sha256(repo / "guard" / "gate.go"), gate_hash_before)
            self.assertEqual(_sha256(repo / "web" / "calc.js"), calc_hash_before)
            self.assertEqual(_worktree_count(repo), 1)
            self.assertEqual(list(tmp_work_root.iterdir()), [])

            # Commit 3: add weakly tested Go + weakly tested JS -> SURVIVED -> failed + fixable findings.
            (repo / "guard" / "gate.go").write_text(
                (repo / "guard" / "gate.go").read_text(encoding="utf-8")
                + "\nfunc WeakGo(n int) bool {\n\treturn n < 5\n}\n",
                encoding="utf-8",
            )
            (repo / "web" / "calc.js").write_text(
                (repo / "web" / "calc.js").read_text(encoding="utf-8").replace(
                    "module.exports = { base, isAtLeastTen };",
                    "function weakJs(a, b) {\n  return a === b;\n}\nmodule.exports = { base, isAtLeastTen, weakJs };",
                ),
                encoding="utf-8",
            )
            _commit_all(repo, "add untested go and js boundaries")

            gate_hash_3 = _sha256(repo / "guard" / "gate.go")
            calc_hash_3 = _sha256(repo / "web" / "calc.js")

            buf_fail = io.StringIO()
            with contextlib.redirect_stdout(buf_fail):
                rc_fail = mod.main(["--repo", str(repo), "--diff", "HEAD~1..HEAD", "--workers", "1", "--json"])
            self.assertEqual(rc_fail, 1, buf_fail.getvalue())
            fail_report = json.loads(buf_fail.getvalue())
            _assert_ch12_schema(self, fail_report)
            self.assertFalse(fail_report["ok"])
            self.assertEqual(fail_report["status"], "failed")
            self.assertFalse(fail_report["stop_condition_met"])
            self.assertEqual(fail_report["survived"], 2)
            self.assertEqual(fail_report["summary"]["fixable"], 2)
            self.assertEqual(fail_report["summary"]["non_fixable"], 0)
            self.assertTrue(all(f["code"] == "MUTANT_SURVIVED" and f["fixable"] is True for f in fail_report["findings"]))
            self.assertEqual(_sha256(repo / "guard" / "gate.go"), gate_hash_3)
            self.assertEqual(_sha256(repo / "web" / "calc.js"), calc_hash_3)
            self.assertEqual(_worktree_count(repo), 1)

            # Commit 4: add an unmapped JS file with no mapped test -> NO_TESTS_MATCHED + NO_MAPPED_JS_TEST + partial.
            (repo / "web" / "orphan.js").write_text(
                "function orphanCheck(x) {\n"
                "  return x > 1;\n"
                "}\n"
                "module.exports = { orphanCheck };\n",
                encoding="utf-8",
            )
            _commit_all(repo, "add unmapped js file")
            partial_report = mod.run_diff_mutation_audit(
                repo,
                "HEAD~1..HEAD",
                workers=1,
                timeout_seconds=15.0,
                tmp_root=tmp_work_root,
            )
            _assert_ch12_schema(self, partial_report)
            self.assertTrue(partial_report["ok"])
            self.assertEqual(partial_report["status"], "partial")
            self.assertTrue(partial_report["stop_condition_met"])
            self.assertEqual(partial_report["errors"], 1)
            self.assertEqual(partial_report["results"][0]["status"], "NO_TESTS_MATCHED")
            self.assertEqual(partial_report["summary"]["fixable"], 0)
            self.assertEqual(partial_report["summary"]["non_fixable"], 1)
            self.assertIn("NO_MAPPED_JS_TEST", [n["code"] for n in partial_report["notes"]])
            buf_partial_cli = io.StringIO()
            with contextlib.redirect_stdout(buf_partial_cli):
                rc_partial = mod.main(["--repo", str(repo), "--diff", "HEAD~1..HEAD", "--workers", "1", "--json"])
            self.assertEqual(rc_partial, 0, buf_partial_cli.getvalue())
            self.assertEqual(_worktree_count(repo), 1)

    def test_empty_or_docs_only_diff_passes_gracefully_with_ch12_note(self) -> None:
        mod = _load_auditor_module()
        with tempfile.TemporaryDirectory(prefix="ma-diff-empty-") as td:
            repo = Path(td) / "repo"
            _init_git_repo(repo)
            (repo / "README.md").write_text("# Hello\n", encoding="utf-8")
            _commit_all(repo, "init docs")

            (repo / "README.md").write_text("# Hello\n\nUpdated docs with x < y && ok == true.\n", encoding="utf-8")
            _commit_all(repo, "docs only edit")

            buf = io.StringIO()
            with contextlib.redirect_stdout(buf):
                rc = mod.main(["--repo", str(repo), "--diff", "HEAD~1..HEAD", "--json"])
            self.assertEqual(rc, 0, buf.getvalue())
            report = json.loads(buf.getvalue())
            _assert_ch12_schema(self, report)
            self.assertTrue(report["ok"])
            self.assertEqual(report["status"], "passed")
            self.assertTrue(report["stop_condition_met"])
            self.assertEqual(report["total"], 0)
            self.assertEqual(report["killed"], 0)
            self.assertEqual(report["survived"], 0)
            self.assertEqual(report["errors"], 0)
            self.assertEqual(report["summary"]["total_findings"], 0)
            self.assertIn("NO_MUTABLE_DIFF_LINES", [n["code"] for n in report["notes"]])
            self.assertEqual(_worktree_count(repo), 1)

    def test_edge_cases_untested_go_pkg_node_outcome_classifier_and_invalid_diff(self) -> None:
        mod = _load_auditor_module()

        # 1. classify_node_test_outcome strict classification.
        self.assertEqual(mod.classify_node_test_outcome(-1, "", "", True)[0], "TIMEOUT")
        self.assertEqual(mod.classify_node_test_outcome(1, "", "SyntaxError: Unexpected token", False)[0], "BUILD_ERROR")
        self.assertEqual(mod.classify_node_test_outcome(0, "# tests 0\n# pass 0\n", "", False)[0], "NO_TESTS_MATCHED")
        self.assertEqual(mod.classify_node_test_outcome(0, "# tests 2\n# pass 2\n", "", False)[0], "SURVIVED")
        self.assertEqual(mod.classify_node_test_outcome(1, "not ok 1 - fails\nAssertionError\n", "", False)[0], "KILLED")

        with tempfile.TemporaryDirectory(prefix="ma-diff-edge-") as td:
            root = Path(td)
            repo = root / "repo"
            tmp_work_root = root / "tmp-wt"
            _init_git_repo(repo)
            (repo / "go.mod").write_text("module example.invalid/diffedge\n\ngo 1.22\n", encoding="utf-8")
            (repo / "notest").mkdir(parents=True, exist_ok=True)
            (repo / "notest" / "only.go").write_text("package notest\n\nfunc Init() {}\n", encoding="utf-8")
            _commit_all(repo, "init untested pkg")

            # Add both a Tier-1 assignment and Tier-0 conditional in a package with zero *_test.go.
            (repo / "notest" / "only.go").write_text(
                "package notest\n\n"
                "func Init() {\n"
                "\tflag := true\n"
                "\t_ = flag\n"
                "}\n\n"
                "func Guard(n int) bool {\n"
                "\treturn n > 0\n"
                "}\n",
                encoding="utf-8",
            )
            _commit_all(repo, "add untested go guard")

            # Cap to 1 -> Tier-0 comparison (`n > 0`) must win over Tier-1 assignment (`flag := true`).
            selected, meta = mod.discover_diff_mutants(repo, "HEAD~1..HEAD", max_mutants=1)
            self.assertEqual(len(selected), 1)
            self.assertEqual(selected[0].original_operator, ">")
            self.assertIn("DIFF_MUTANTS_CAPPED", [n["code"] for n in meta["notes"]])

            # Executing against a Go package with zero *_test.go must report NO_TESTS_MATCHED (partial, never SURVIVED).
            report = mod.run_diff_mutation_audit(
                repo,
                "HEAD~1..HEAD",
                max_mutants=1,
                workers=1,
                timeout_seconds=15.0,
                tmp_root=tmp_work_root,
            )
            _assert_ch12_schema(self, report)
            self.assertTrue(report["ok"])
            self.assertEqual(report["status"], "partial")
            self.assertTrue(report["stop_condition_met"])
            self.assertEqual(report["survived"], 0)
            self.assertEqual(report["errors"], 1)
            self.assertEqual(report["results"][0]["status"], "NO_TESTS_MATCHED")
            self.assertEqual(_worktree_count(repo), 1)

            # Invalid git ref in --diff must exit cleanly with code 2.
            err_buf = io.StringIO()
            with contextlib.redirect_stderr(err_buf):
                rc_bad = mod.main(["--repo", str(repo), "--diff", "nonexistent_ref_xyz..HEAD", "--list"])
            self.assertEqual(rc_bad, 2)
            self.assertIn("[ERROR]", err_buf.getvalue())

    def test_diff_round_robin_sampling_prevents_alphabetical_package_starvation(self) -> None:
        mod = _load_auditor_module()
        with tempfile.TemporaryDirectory(prefix="ma-diff-rr-") as td:
            repo = Path(td) / "repo"
            _init_git_repo(repo)
            (repo / "go.mod").write_text("module example.invalid/diffrr\n\ngo 1.22\n", encoding="utf-8")
            for pkg in ("alpha", "beta", "gamma"):
                (repo / pkg).mkdir(parents=True, exist_ok=True)
                (repo / pkg / f"{pkg[0]}.go").write_text(f"package {pkg}\n\nfunc Init() {{}}\n", encoding="utf-8")
            _commit_all(repo, "base packages")

            def _make_boundaries(pkg: str, count: int) -> str:
                lines = [f"package {pkg}", "", "func Init() {}", "", "func Check(n int) int {", "\thits := 0"]
                for idx in range(count):
                    lines.append(f"\tif n > {idx} {{")
                    lines.append("\t\thits++")
                    lines.append("\t}")
                lines.append("\treturn hits")
                lines.append("}")
                return "\n".join(lines) + "\n"

            (repo / "alpha" / "a.go").write_text(_make_boundaries("alpha", 40), encoding="utf-8")
            (repo / "beta" / "b.go").write_text(_make_boundaries("beta", 5), encoding="utf-8")
            (repo / "gamma" / "c.go").write_text(_make_boundaries("gamma", 5), encoding="utf-8")
            _commit_all(repo, "add multi-package boundaries")

            selected, meta = mod.discover_diff_mutants(repo, "HEAD~1..HEAD", max_mutants=12)
            self.assertEqual(meta["total_candidates"], 50)
            self.assertEqual(len(selected), 12)
            counts: dict[str, int] = {}
            for m in selected:
                counts[m.package] = counts.get(m.package, 0) + 1
            self.assertEqual(counts, {"./alpha": 4, "./beta": 4, "./gamma": 4})

    def test_timeout_defaults_diff_60s_vs_anchor_15s_and_explicit_override(self) -> None:
        mod = _load_auditor_module()
        parser = mod.build_arg_parser()

        anchor_args = parser.parse_args([])
        self.assertEqual(anchor_args.timeout, 15.0)
        self.assertEqual(anchor_args.timeout, mod.DEFAULT_MUTANT_TIMEOUT_SECONDS)

        diff_args = parser.parse_args(["--diff", "HEAD~1..HEAD"])
        self.assertEqual(diff_args.timeout, 60.0)
        self.assertEqual(diff_args.timeout, mod.DEFAULT_DIFF_MUTANT_TIMEOUT_SECONDS)

        override_diff = parser.parse_args(["--diff", "HEAD~1..HEAD", "--timeout", "12.5"])
        self.assertEqual(override_diff.timeout, 12.5)

        override_anchor = parser.parse_args(["--timeout", "9"])
        self.assertEqual(override_anchor.timeout, 9.0)

        # Go internal -timeout panic must also classify as TIMEOUT, never KILLED.
        st, _ = mod.classify_go_test_outcome(
            2,
            "panic: test timed out after 15s\nFAIL\tpkg\t15.001s\n",
            "",
            False,
        )
        self.assertEqual(st, "TIMEOUT")

    def test_process_group_timeout_kills_grandchild_without_orphans(self) -> None:
        mod = _load_auditor_module()
        with tempfile.TemporaryDirectory(prefix="ma-diff-pgkill-") as td:
            root = Path(td)
            pid_file = root / "grandchild.pid"
            # Spawn a python parent that launches a long-sleeping grandchild in the same process group.
            helper_script = (
                "import pathlib, subprocess, sys, time\n"
                f"pid_path = pathlib.Path({str(pid_file)!r})\n"
                "child = subprocess.Popen([sys.executable, '-c', 'import time; time.sleep(120)'])\n"
                "pid_path.write_text(str(child.pid), encoding='utf-8')\n"
                "time.sleep(120)\n"
            )
            started = time.monotonic()
            rc, _out, _err, timed_out = mod._run_process_group_command(
                [sys.executable, "-c", helper_script],
                cwd=root,
                timeout_seconds=0.8,
            )
            elapsed = time.monotonic() - started
            self.assertTrue(timed_out)
            self.assertEqual(rc, -1)
            self.assertLess(elapsed, 6.0)
            self.assertTrue(pid_file.is_file(), "grandchild pid file should have been written before timeout")
            grandchild_pid = int(pid_file.read_text(encoding="utf-8").strip())

            # Poll briefly for kernel teardown, then confirm grandchild PID is dead (no orphan process).
            dead = False
            for _ in range(25):
                try:
                    os.kill(grandchild_pid, 0)
                except ProcessLookupError:
                    dead = True
                    break
                time.sleep(0.05)
            self.assertTrue(dead, f"grandchild process {grandchild_pid} survived process-group timeout SIGKILL")

            # End-to-end JS --diff timeout test: spawns a grandchild sleeper and ensures TIMEOUT + zero survivors.
            repo = root / "repo"
            tmp_wt = root / "tmp-wt"
            _init_git_repo(repo)
            (repo / "web").mkdir(parents=True, exist_ok=True)
            (repo / "web" / "slow.js").write_text("function base() { return 0; }\nmodule.exports = { base };\n", encoding="utf-8")
            (repo / "web" / "slow.test.cjs").write_text("const test = require('node:test');\ntest('ok', () => {});\n", encoding="utf-8")
            _commit_all(repo, "init slow js")

            e2e_pid_file = root / "node_grandchild.pid"
            (repo / "web" / "slow.js").write_text(
                "function base() { return 0; }\n"
                "function check(n) { return n > 0; }\n"
                "module.exports = { base, check };\n",
                encoding="utf-8",
            )
            (repo / "web" / "slow.test.cjs").write_text(
                "const test = require('node:test');\n"
                "const fs = require('node:fs');\n"
                "const { spawn } = require('node:child_process');\n"
                "const { check } = require('./slow.js');\n"
                "test('spawns grandchild and hangs', async () => {\n"
                "  check(1);\n"
                f"  const child = spawn(process.execPath, ['-e', 'setInterval(() => {{}}, 1000);']);\n"
                f"  fs.writeFileSync({str(e2e_pid_file)!r}, String(child.pid));\n"
                "  await new Promise(() => {});\n"
                "});\n",
                encoding="utf-8",
            )
            _commit_all(repo, "add hanging node test with grandchild")

            report = mod.run_diff_mutation_audit(
                repo,
                "HEAD~1..HEAD",
                workers=1,
                timeout_seconds=1.2,
                tmp_root=tmp_wt,
            )
            _assert_ch12_schema(self, report)
            self.assertEqual(report["results"][0]["status"], "TIMEOUT")
            self.assertTrue(e2e_pid_file.is_file())
            node_child_pid = int(e2e_pid_file.read_text(encoding="utf-8").strip())
            node_dead = False
            for _ in range(25):
                try:
                    os.kill(node_child_pid, 0)
                except ProcessLookupError:
                    node_dead = True
                    break
                time.sleep(0.05)
            self.assertTrue(node_dead, f"node grandchild {node_child_pid} leaked after TIMEOUT")
            self.assertEqual(_worktree_count(repo), 1)

    def test_js_regex_after_control_paren_and_block_brace_does_not_swallow_code(self) -> None:
        mod = _load_auditor_module()
        with tempfile.TemporaryDirectory(prefix="ma-diff-re-") as td:
            root = Path(td)
            src = (
                "export function check(cond, s, x) {\n"
                "  if (cond) /`/.test(s);\n"
                "  { const tmp = 1; }\n"
                "  /`/.test(s);\n"
                "  return x > 0;\n"
                "}\n"
            )
            muts = mod.extract_diff_mutants_from_file(root, "web/check.js", src, {1, 2, 3, 4, 5, 6})
            ops = [(m.line_no, m.original_operator, m.mutated_operator) for m in muts]
            self.assertEqual(ops, [(5, ">", ">=")])

    def test_ch12_three_state_contract_hard_errors_vs_soft_partial(self) -> None:
        mod = _load_auditor_module()
        meta = {
            "diff_range": "HEAD~1..HEAD",
            "max_mutants": 40,
            "total_candidates": 2,
            "notes": [],
        }

        def _mk_res(idx: int, status: str) -> object:
            return mod.DiffMutantResult(
                id=f"DM-{idx:03d}",
                category="cmp_boundary",
                language="js",
                file="web/a.js",
                line_no=idx,
                col=10,
                original_operator=">",
                mutated_operator=">=",
                original_line="return x > 0;",
                mutated_line="return x >= 0;",
                package="",
                test_regex="",
                test_targets=["web/a.test.cjs"],
                status=status,
                duration_seconds=0.05,
                detail=f"synthetic {status}",
            )

        # 1) Hard infrastructure/build/anchor errors with killed == 0 MUST fail with stop_condition_met == False.
        for hard_status in ("BUILD_ERROR", "ANCHOR_MISSING", "INVALID_MUTANT", "ERROR"):
            rep = mod._build_ch12_diff_report(
                meta=meta,
                ordered_results=[_mk_res(1, hard_status)],
                duration_seconds=0.1,
                warmup_seconds=0.0,
                workers_used=1,
                timeout_seconds=5.0,
            )
            _assert_ch12_schema(self, rep)
            self.assertEqual(rep["status"], "failed", hard_status)
            self.assertFalse(rep["ok"], hard_status)
            self.assertFalse(rep["stop_condition_met"], hard_status)
            self.assertEqual(rep["findings"][0]["severity"], "error", hard_status)
            self.assertFalse(rep["findings"][0]["fixable"], hard_status)

        # 2) Hard error mixed with KILLED (killed > 0) MUST STILL be "failed" (never downgraded to "partial").
        for hard_status in ("BUILD_ERROR", "ANCHOR_MISSING", "ERROR"):
            rep_mixed = mod._build_ch12_diff_report(
                meta=meta,
                ordered_results=[_mk_res(1, "KILLED"), _mk_res(2, hard_status)],
                duration_seconds=0.1,
                warmup_seconds=0.0,
                workers_used=1,
                timeout_seconds=5.0,
            )
            _assert_ch12_schema(self, rep_mixed)
            self.assertEqual(rep_mixed["status"], "failed", hard_status)
            self.assertFalse(rep_mixed["ok"], hard_status)
            self.assertFalse(rep_mixed["stop_condition_met"], hard_status)

        # 3) Soft environmental outcomes (NO_TESTS_MATCHED / TIMEOUT) without SURVIVED or hard errors -> "partial", ok=True, stop_condition_met=True.
        for soft_results in (
            [_mk_res(1, "NO_TESTS_MATCHED")],
            [_mk_res(1, "TIMEOUT")],
            [_mk_res(1, "KILLED"), _mk_res(2, "TIMEOUT")],
        ):
            rep_soft = mod._build_ch12_diff_report(
                meta=meta,
                ordered_results=soft_results,
                duration_seconds=0.1,
                warmup_seconds=0.0,
                workers_used=1,
                timeout_seconds=5.0,
            )
            _assert_ch12_schema(self, rep_soft)
            self.assertEqual(rep_soft["status"], "partial")
            self.assertTrue(rep_soft["ok"])
            self.assertTrue(rep_soft["stop_condition_met"])
            self.assertTrue(all(f["severity"] == "warning" and not f["fixable"] for f in rep_soft["findings"]))

        # 4) End-to-end CLI verification: a mapped JS test throwing SyntaxError (BUILD_ERROR) alongside a KILLED mutant exits 1 with status=failed & stop_condition_met=False.
        with tempfile.TemporaryDirectory(prefix="ma-diff-ch12-e2e-") as td:
            repo = Path(td) / "repo"
            _init_git_repo(repo)
            (repo / "web").mkdir(parents=True, exist_ok=True)
            (repo / "web" / "good.js").write_text("module.exports = { f: (n) => n > 0 };\n", encoding="utf-8")
            (repo / "web" / "good.test.cjs").write_text(
                "const test = require('node:test');\n"
                "const assert = require('node:assert/strict');\n"
                "const { f } = require('./good.js');\n"
                "test('good', () => { assert.equal(f(0), false); assert.equal(f(1), true); });\n",
                encoding="utf-8",
            )
            (repo / "web" / "broken.js").write_text("module.exports = { g: (n) => n > 0 };\n", encoding="utf-8")
            (repo / "web" / "broken.test.cjs").write_text(
                "const missing = require('./nonexistent_dep_xyz.js');\n",
                encoding="utf-8",
            )
            _commit_all(repo, "base")

            (repo / "web" / "good.js").write_text(
                "module.exports = { f: (n) => n > 0, f2: (n) => n >= 2 };\n",
                encoding="utf-8",
            )
            (repo / "web" / "good.test.cjs").write_text(
                "const test = require('node:test');\n"
                "const assert = require('node:assert/strict');\n"
                "const { f, f2 } = require('./good.js');\n"
                "test('good', () => {\n"
                "  assert.equal(f(0), false); assert.equal(f(1), true);\n"
                "  assert.equal(f2(1), false); assert.equal(f2(2), true);\n"
                "});\n",
                encoding="utf-8",
            )
            (repo / "web" / "broken.js").write_text(
                "module.exports = { g: (n) => n > 0, g2: (n) => n < 5 };\n",
                encoding="utf-8",
            )
            _commit_all(repo, "add killed + build_error mutants")

            buf = io.StringIO()
            with contextlib.redirect_stdout(buf):
                rc = mod.main(["--repo", str(repo), "--diff", "HEAD~1..HEAD", "--workers", "1", "--json"])
            self.assertEqual(rc, 1, buf.getvalue())
            e2e_rep = json.loads(buf.getvalue())
            _assert_ch12_schema(self, e2e_rep)
            self.assertEqual(e2e_rep["status"], "failed")
            self.assertFalse(e2e_rep["ok"])
            self.assertFalse(e2e_rep["stop_condition_met"])
            self.assertGreaterEqual(e2e_rep["killed"], 1)
            self.assertGreaterEqual(e2e_rep["errors"], 1)
            self.assertTrue(any(r["status"] == "KILLED" for r in e2e_rep["results"]))
            self.assertTrue(any(r["status"] == "BUILD_ERROR" for r in e2e_rep["results"]))


if __name__ == "__main__":
    unittest.main()
