"""Unit & E2E tests for scripts/verify-decisions.py."""

from __future__ import annotations

import importlib.util
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


REPO_ROOT = Path(__file__).resolve().parents[1]
VERIFIER_SCRIPT = REPO_ROOT / "scripts" / "verify-decisions.py"


def _load_verifier_module():
    spec = importlib.util.spec_from_file_location("verify_decisions_mod", VERIFIER_SCRIPT)
    assert spec is not None and spec.loader is not None
    mod = importlib.util.module_from_spec(spec)
    sys.modules["verify_decisions_mod"] = mod
    spec.loader.exec_module(mod)
    return mod


def _make_valid_synthetic_repo(root: Path) -> Path:
    (root / "docs").mkdir(parents=True, exist_ok=True)
    (root / "pkg").mkdir(parents=True, exist_ok=True)

    (root / "docs" / "INVARIANTS.md").write_text(
        "# Invariants\n\nSee [docs/DECISIONS.md](DECISIONS.md).\n",
        encoding="utf-8",
    )

    (root / "pkg" / "limits.go").write_text(
        "package pkg\n\n"
        'import "time"\n\n'
        "const (\n"
        "\tcacheKB = -16384 // negative KB\n"
        "\tmaxBytes = 32 << 20\n"
        "\tmaxPixels = 40_000_000\n"
        "\tscratchBytes = 900 * 1024\n"
        "\tbusyGrace = 250 * time.Millisecond\n"
        "\tcooldown = time.Hour\n"
        "\tdefaultQPS = 1.0\n"
        "\tinlineLimit = 500\n"
        "\tburstMax = 20\n"
        "\tlistCap = 2000\n"
        ")\n\n"
        "var queueTimeout = 3 * time.Second\n"
        "var nonDeferBudget = 4 * time.Second\n",
        encoding="utf-8",
    )

    ud_lines = [f"- **UD-{i:02d}** 决策 {i}：主权约束 {i}。" for i in range(1, 9)]
    at_lines = [
        "- **AT-01** 缓存：`pkg/limits.go: cacheKB = -16384`",
        "- **AT-02** 分组：`pkg/limits.go: maxBytes = 32 << 20`",
        "- **AT-03** 溢出页索引 (无代码常量)：强制走覆盖索引。",
        "- **AT-04** 读页降级：`pkg/limits.go: busyGrace = 250 * time.Millisecond`",
        "- **AT-05** 不分页：`pkg/limits.go: listCap = 2000`",
        "- **AT-06** 像素与超时：`pkg/limits.go: maxPixels = 40_000_000`, `pkg/limits.go: scratchBytes = 900 * 1024`, `pkg/limits.go: queueTimeout = 3 * time.Second`",
        "- **AT-07** 冷封面：`pkg/limits.go: nonDeferBudget = 4 * time.Second`",
        "- **AT-08** 突发桶：`pkg/limits.go: burstMax = 20`",
        "- **AT-09** 冷却与 QPS：`pkg/limits.go: cooldown = time.Hour`, `pkg/limits.go: defaultQPS = 1.0`",
        "- **AT-10** FTS：`pkg/limits.go: inlineLimit = 500`",
    ]
    decisions_md = (
        "# Decisions\n\n"
        "## 一、 用户主权决策区（UD-01 ~ UD-08 · AI 禁改）\n\n"
        + "\n".join(ud_lines)
        + "\n\n## 二、 AI 工程折中透明区（AT-01 ~ AT-10 · 源码常量强绑定）\n\n"
        + "\n".join(at_lines)
        + "\n"
    )
    (root / "docs" / "DECISIONS.md").write_text(decisions_md, encoding="utf-8")
    return root


class VerifyDecisionsTests(unittest.TestCase):
    def test_real_repository_passes_cli_and_json(self) -> None:
        mod = _load_verifier_module()
        proc = subprocess.run(
            [sys.executable, str(VERIFIER_SCRIPT), "--repo", str(REPO_ROOT)],
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            check=False,
        )
        self.assertEqual(proc.returncode, 0, f"STDOUT:\n{proc.stdout}\nSTDERR:\n{proc.stderr}")
        self.assertRegex(proc.stdout, r"OK: ud=8 at=\d+")

        proc_json = subprocess.run(
            [sys.executable, str(VERIFIER_SCRIPT), "--repo", str(REPO_ROOT), "--json"],
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            check=False,
        )
        self.assertEqual(proc_json.returncode, 0, proc_json.stderr)
        data = json.loads(proc_json.stdout)
        self.assertTrue(data["ok"])
        self.assertEqual(data["ud"], 8)
        self.assertGreaterEqual(data["at"], 11)
        self.assertGreaterEqual(data["bindings"], 33)
        self.assertLessEqual(data["ud_section_bytes"], mod.MAX_UD_SECTION_BYTES)
        self.assertLessEqual(data["size_bytes"], mod.MAX_DECISIONS_BYTES)
        self.assertEqual(data["errors"], [])

    def test_synthetic_valid_repo_and_equivalent_expressions_pass(self) -> None:
        mod = _load_verifier_module()
        with tempfile.TemporaryDirectory(prefix="ma-dec-ok-") as td:
            repo = _make_valid_synthetic_repo(Path(td))
            res = mod.verify_repo(repo)
            self.assertTrue(res["ok"], res["errors"])
            self.assertEqual(res["ud"], 8)
            self.assertEqual(res["at"], 10)
            self.assertEqual(res["bindings"], 12)

            # Equivalent numeric/duration representations (33554432 == 32 << 20, 4s == 4 * time.Second).
            dec_path = repo / "docs" / "DECISIONS.md"
            text = dec_path.read_text(encoding="utf-8")
            text = text.replace("32 << 20", "33554432").replace("4 * time.Second", "4s")
            dec_path.write_text(text, encoding="utf-8")
            res2 = mod.verify_repo(repo)
            self.assertTrue(res2["ok"], res2["errors"])

    def test_rejects_oversized_decisions_doc(self) -> None:
        mod = _load_verifier_module()
        with tempfile.TemporaryDirectory(prefix="ma-dec-size-") as td:
            repo = _make_valid_synthetic_repo(Path(td))
            dec_path = repo / "docs" / "DECISIONS.md"
            dec_path.write_text(
                dec_path.read_text(encoding="utf-8") + "\n" + ("中" * 8500) + "\n",
                encoding="utf-8",
            )
            res = mod.verify_repo(repo)
            self.assertFalse(res["ok"])
            self.assertGreater(res["size_bytes"], mod.MAX_DECISIONS_BYTES)
            self.assertTrue(
                any(f"exceeds limit {mod.MAX_DECISIONS_BYTES}" in e for e in res["errors"]),
                res["errors"],
            )

    def test_rejects_missing_ud_missing_at_and_unbound_at(self) -> None:
        mod = _load_verifier_module()
        with tempfile.TemporaryDirectory(prefix="ma-dec-missing-") as td:
            repo = _make_valid_synthetic_repo(Path(td))
            dec_path = repo / "docs" / "DECISIONS.md"
            orig = dec_path.read_text(encoding="utf-8")

            # Missing UD-08
            dec_path.write_text(
                "\n".join(l for l in orig.splitlines() if "UD-08" not in l) + "\n",
                encoding="utf-8",
            )
            res_ud = mod.verify_repo(repo)
            self.assertFalse(res_ud["ok"])
            self.assertTrue(any("UD-08" in e for e in res_ud["errors"]), res_ud["errors"])

            # Missing AT-10
            dec_path.write_text(
                "\n".join(l for l in orig.splitlines() if "AT-10" not in l) + "\n",
                encoding="utf-8",
            )
            res_at = mod.verify_repo(repo)
            self.assertFalse(res_at["ok"])
            self.assertTrue(any("AT-10" in e for e in res_at["errors"]), res_at["errors"])

            # AT-03 without (无代码常量) and without binding -> rejected
            dec_path.write_text(orig.replace("(无代码常量)", ""), encoding="utf-8")
            res_unbound = mod.verify_repo(repo)
            self.assertFalse(res_unbound["ok"])
            self.assertTrue(any("AT-03" in e and "无代码常量" in e for e in res_unbound["errors"]), res_unbound["errors"])

    def test_rejects_constant_value_drift_shift_and_duration(self) -> None:
        mod = _load_verifier_module()
        cases = [
            ("shift_drift", "maxBytes = 32 << 20", "maxBytes = 64 << 20", "maxBytes"),
            ("duration_drift", "queueTimeout = 3 * time.Second", "queueTimeout = 5 * time.Second", "queueTimeout"),
            ("hour_drift", "cooldown = time.Hour", "cooldown = 2 * time.Hour", "cooldown"),
            ("negative_int_drift", "cacheKB = -16384", "cacheKB = -32768", "cacheKB"),
            ("float_drift", "defaultQPS = 1.0", "defaultQPS = 2.5", "defaultQPS"),
        ]
        for label, old, new, needle in cases:
            with self.subTest(case=label):
                with tempfile.TemporaryDirectory(prefix="ma-dec-drift-") as td:
                    repo = _make_valid_synthetic_repo(Path(td))
                    src_path = repo / "pkg" / "limits.go"
                    src_path.write_text(src_path.read_text(encoding="utf-8").replace(old, new), encoding="utf-8")
                    res = mod.verify_repo(repo)
                    self.assertFalse(res["ok"], f"{label} must fail")
                    self.assertTrue(
                        any("constant drift" in e and needle in e for e in res["errors"]),
                        res["errors"],
                    )

    def test_rejects_deleted_commented_or_function_local_constant(self) -> None:
        mod = _load_verifier_module()
        with tempfile.TemporaryDirectory(prefix="ma-dec-del-") as td:
            repo = _make_valid_synthetic_repo(Path(td))
            src_path = repo / "pkg" / "limits.go"
            orig_src = src_path.read_text(encoding="utf-8")

            # 1. Deleted constant -> rejected
            src_path.write_text(orig_src.replace("\tinlineLimit = 500\n", ""), encoding="utf-8")
            res_del = mod.verify_repo(repo)
            self.assertFalse(res_del["ok"])
            self.assertTrue(any("inlineLimit" in e and "not found" in e for e in res_del["errors"]), res_del["errors"])

            # 2. Commented-out + function-local decoy MUST NOT satisfy top-level check!
            src_path.write_text(
                orig_src.replace("\tinlineLimit = 500\n", "\t// inlineLimit = 500\n")
                + "\nfunc decoy() int {\n\tconst inlineLimit = 500\n\treturn inlineLimit\n}\n",
                encoding="utf-8",
            )
            res_decoy = mod.verify_repo(repo)
            self.assertFalse(res_decoy["ok"])
            self.assertTrue(
                any("inlineLimit" in e and "not found" in e for e in res_decoy["errors"]),
                res_decoy["errors"],
            )

    def test_rejects_legacy_tradeoffs_file_broken_invariants_link_and_path_traversal(self) -> None:
        mod = _load_verifier_module()
        with tempfile.TemporaryDirectory(prefix="ma-dec-misc-") as td:
            repo = _make_valid_synthetic_repo(Path(td))

            # 1. Legacy file still exists -> rejected
            legacy = repo / "docs" / "AI_ARCHITECTURAL_TRADEOFFS.md"
            legacy.write_text("# old\n", encoding="utf-8")
            res_legacy = mod.verify_repo(repo)
            self.assertFalse(res_legacy["ok"])
            self.assertTrue(any("AI_ARCHITECTURAL_TRADEOFFS.md" in e for e in res_legacy["errors"]))
            legacy.unlink()

            # 2. docs/INVARIANTS.md missing DECISIONS.md link -> rejected
            inv = repo / "docs" / "INVARIANTS.md"
            inv.write_text("# Invariants without link\n", encoding="utf-8")
            res_inv = mod.verify_repo(repo)
            self.assertFalse(res_inv["ok"])
            self.assertTrue(any("INVARIANTS.md" in e for e in res_inv["errors"]))
            inv.write_text("# Invariants\n[DECISIONS.md](DECISIONS.md)\n", encoding="utf-8")

            # 3. Path traversal in binding -> rejected
            dec = repo / "docs" / "DECISIONS.md"
            dec.write_text(
                dec.read_text(encoding="utf-8").replace("pkg/limits.go: inlineLimit", "../outside.go: inlineLimit"),
                encoding="utf-8",
            )
            res_trav = mod.verify_repo(repo)
            self.assertFalse(res_trav["ok"])
            self.assertTrue(any("traversal" in e for e in res_trav["errors"]), res_trav["errors"])


if __name__ == "__main__":
    unittest.main()
