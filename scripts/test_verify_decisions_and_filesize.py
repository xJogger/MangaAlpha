"""Unit & CLI tests for split-budget verify-decisions.py and verify-file-size-ratchet.py."""

from __future__ import annotations

import importlib.util
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


REPO_ROOT = Path(__file__).resolve().parents[1]
DECISIONS_SCRIPT = REPO_ROOT / "scripts" / "verify-decisions.py"
FILESIZE_SCRIPT = REPO_ROOT / "scripts" / "verify-file-size-ratchet.py"


def _load_mod(name: str, path: Path):
    spec = importlib.util.spec_from_file_location(name, path)
    assert spec is not None and spec.loader is not None
    mod = importlib.util.module_from_spec(spec)
    sys.modules[name] = mod
    spec.loader.exec_module(mod)
    return mod


def _make_decisions_repo(root: Path, *, extra_ud: str = "", extra_at_entries: list[str] | None = None) -> Path:
    (root / "docs").mkdir(parents=True, exist_ok=True)
    (root / "pkg").mkdir(parents=True, exist_ok=True)
    (root / "docs" / "INVARIANTS.md").write_text("# Inv\n[DECISIONS.md](DECISIONS.md)\n", encoding="utf-8")

    go_lines = [
        "package pkg",
        "const (",
        "\tc01 = 1",
        "\tc02 = 2",
        "\tc03 = 3",
        "\tc04 = 4",
        "\tc05 = 5",
        "\tc06 = 6",
        "\tc07 = 7",
        "\tc08 = 8",
        "\tc09 = 9",
        "\tc10 = 10",
    ]
    for i in range(11, 35):
        go_lines.append(f"\tc{i:02d} = {i}")
    go_lines.append(")")
    (root / "pkg" / "c.go").write_text("\n".join(go_lines) + "\n", encoding="utf-8")

    ud_lines = [f"- **UD-{i:02d}** 主权规则 {i}。" for i in range(1, 9)]
    if extra_ud:
        ud_lines.append(extra_ud)
    at_lines = [f"- **AT-{i:02d}** 阈值 {i}：`pkg/c.go: c{i:02d} = {i}`" for i in range(1, 11)]
    if extra_at_entries:
        at_lines.extend(extra_at_entries)

    doc = (
        "# Decisions\n\n"
        "## 一、 用户主权决策区（UD-01 ~ UD-08）\n\n"
        + "\n".join(ud_lines)
        + "\n\n## 二、 AI 工程折中透明区（AT-01 ~ AT-10）\n\n"
        + "\n".join(at_lines)
        + "\n"
    )
    (root / "docs" / "DECISIONS.md").write_text(doc, encoding="utf-8")
    return root


class SplitBudgetVerifyDecisionsTests(unittest.TestCase):
    def test_allows_large_at_table_above_old_5400_cap_while_keeping_ud_lean(self) -> None:
        mod = _load_mod("verify_decisions_split_mod", DECISIONS_SCRIPT)
        with tempfile.TemporaryDirectory(prefix="ma-dec-split-") as td:
            extra_at = [
                f"- **AT-{i:02d}** 后台机器对账阈值 {i:02d}：`pkg/c.go: c{i:02d} = {i}`（说明：{'稳健性边界描述' * 12}）"
                for i in range(11, 35)
            ]
            repo = _make_decisions_repo(Path(td), extra_at_entries=extra_at)
            res = mod.verify_repo(repo)
            self.assertTrue(res["ok"], res["errors"])
            self.assertGreater(res["size_bytes"], 5400)
            self.assertLessEqual(res["size_bytes"], mod.MAX_DECISIONS_BYTES)
            self.assertLessEqual(res["ud_section_bytes"], mod.MAX_UD_SECTION_BYTES)

    def test_rejects_bloated_ud_section_and_oversized_single_at_entry(self) -> None:
        mod = _load_mod("verify_decisions_split_mod", DECISIONS_SCRIPT)
        with tempfile.TemporaryDirectory(prefix="ma-dec-ud-over-") as td:
            repo = _make_decisions_repo(Path(td), extra_ud="- **UD-09** " + ("主权长文" * 350))
            res = mod.verify_repo(repo)
            self.assertFalse(res["ok"])
            self.assertGreater(res["ud_section_bytes"], mod.MAX_UD_SECTION_BYTES)
            self.assertTrue(any("upper UD-* section" in e for e in res["errors"]), res["errors"])

        with tempfile.TemporaryDirectory(prefix="ma-dec-at-entry-over-") as td:
            huge_entry = "- **AT-11** 过长条目：`pkg/c.go: c11 = 11` " + ("冗长说明" * 120)
            repo = _make_decisions_repo(Path(td), extra_at_entries=[huge_entry])
            res = mod.verify_repo(repo)
            self.assertFalse(res["ok"])
            self.assertTrue(any("AT-11" in e and "per-entry limit" in e for e in res["errors"]), res["errors"])


class FileSizeRatchetTests(unittest.TestCase):
    def _write_lines(self, path: Path, n: int, prefix: str = "// line") -> None:
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text("\n".join(f"{prefix} {i}" for i in range(1, n + 1)) + "\n", encoding="utf-8")

    def test_real_repository_passes_ch12_gate_json(self) -> None:
        proc = subprocess.run(
            [sys.executable, str(FILESIZE_SCRIPT), "--repo", str(REPO_ROOT), "--json"],
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            check=False,
        )
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        data = json.loads(proc.stdout)
        self.assertEqual(data["tool"], "verify-file-size-ratchet")
        self.assertEqual(data["status"], "passed")
        self.assertTrue(data["ok"])
        self.assertTrue(data["stop_condition_met"])
        self.assertEqual(data["summary"]["fixable"], 0)
        self.assertGreater(data["metadata"]["scanned_prod_files"], 50)
        self.assertGreater(data["metadata"]["scanned_test_files"], 20)

    def test_enforces_new_file_caps_ratchet_ceiling_tighten_deletion_and_exclusions(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-fs-ratchet-") as td:
            repo = Path(td)
            # Legacy oversized files + healthy files + excluded third-party/generated files
            self._write_lines(repo / "internal/legacy/fat.go", 1800)
            self._write_lines(repo / "scripts/legacy.test.cjs", 2400)
            self._write_lines(repo / "internal/clean/ok.go", 300)
            self._write_lines(repo / "android/app/src/main/jni/stb_image_resize2.h", 6000)
            self._write_lines(repo / "internal/httpserver/static/ui/app.js", 9000)
            self._write_lines(repo / "node_modules/pkg/index.js", 5000)
            (repo / "internal/gen/zz_generated_big.go").parent.mkdir(parents=True, exist_ok=True)
            (repo / "internal/gen/zz_generated_big.go").write_text(
                "// Code generated by tool. DO NOT EDIT.\n" + "\n".join("// x" for _ in range(3000)) + "\n",
                encoding="utf-8",
            )

            # 1) --init-if-missing creates baseline cleanly (only the 2 real oversized files)
            r_init = subprocess.run(
                [sys.executable, str(FILESIZE_SCRIPT), "--repo", str(repo), "--init-if-missing", "--json"],
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
                check=False,
            )
            self.assertEqual(r_init.returncode, 0, r_init.stdout + r_init.stderr)
            ratchet_file = repo / "scripts" / "file_size_ratchet.json"
            ratchet_data = json.loads(ratchet_file.read_text(encoding="utf-8"))
            self.assertEqual(
                sorted(ratchet_data["entries"].keys()),
                ["internal/legacy/fat.go", "scripts/legacy.test.cjs"],
            )

            # 2) New prod > 1500L and new test / scripts/helpers > 2000L MUST fail with actionable prescriptions
            self._write_lines(repo / "internal/newmod/too_big.go", 1501)
            self._write_lines(repo / "scripts/new_big.test.cjs", 2001)
            self._write_lines(repo / "scripts/helpers/new_big_helper.cjs", 2001)
            self._write_lines(repo / "scripts/helpers/new_big_fixture.py", 2001, prefix="# line")
            self._write_lines(repo / "scripts/helpers/ok_helper.mjs", 2000)
            self._write_lines(repo / "scripts/helpers/ok_helper.js", 500)
            r_new = subprocess.run(
                [sys.executable, str(FILESIZE_SCRIPT), "--repo", str(repo), "--json"],
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
                check=False,
            )
            self.assertEqual(r_new.returncode, 1)
            d_new = json.loads(r_new.stdout)
            self.assertEqual(d_new["status"], "failed")
            self.assertFalse(d_new["stop_condition_met"])
            self.assertEqual(d_new["summary"]["fixable"], 4)
            codes = {f["file"]: (f["code"], f["category"], f["limit"]) for f in d_new["findings"]}
            self.assertEqual(
                codes,
                {
                    "internal/newmod/too_big.go": ("NEW_FILE_OVER_LIMIT", "prod", 1500),
                    "scripts/new_big.test.cjs": ("NEW_FILE_OVER_LIMIT", "test", 2000),
                    "scripts/helpers/new_big_helper.cjs": ("NEW_FILE_OVER_LIMIT", "test", 2000),
                    "scripts/helpers/new_big_fixture.py": ("NEW_FILE_OVER_LIMIT", "test", 2000),
                },
            )
            (repo / "internal/newmod/too_big.go").unlink()
            (repo / "scripts/new_big.test.cjs").unlink()
            (repo / "scripts/helpers/new_big_helper.cjs").unlink()
            (repo / "scripts/helpers/new_big_fixture.py").unlink()

            # 3) Growing existing ratcheted file by +1 line MUST fail (even with --init-if-missing!)
            self._write_lines(repo / "internal/legacy/fat.go", 1801)
            r_grow = subprocess.run(
                [sys.executable, str(FILESIZE_SCRIPT), "--repo", str(repo), "--init-if-missing", "--json"],
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
                check=False,
            )
            self.assertEqual(r_grow.returncode, 1)
            d_grow = json.loads(r_grow.stdout)
            self.assertEqual(d_grow["findings"][0]["code"], "RATCHET_EXCEEDED")

            # 4) Shrink fat.go below 1500L (1450L) and shrink legacy.test.cjs to 2200L -> --tighten
            #    MUST physically delete fat.go key and lower legacy.test.cjs ceiling to 2200!
            self._write_lines(repo / "internal/legacy/fat.go", 1450)
            self._write_lines(repo / "scripts/legacy.test.cjs", 2200)
            r_tighten = subprocess.run(
                [sys.executable, str(FILESIZE_SCRIPT), "--repo", str(repo), "--tighten", "--json"],
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
                check=False,
            )
            self.assertEqual(r_tighten.returncode, 0, r_tighten.stdout + r_tighten.stderr)
            d_tighten = json.loads(r_tighten.stdout)
            self.assertEqual(d_tighten["status"], "passed")
            self.assertTrue(d_tighten["stop_condition_met"])
            self.assertEqual(d_tighten["metadata"]["removed_count"], 1)
            self.assertEqual(d_tighten["metadata"]["tightened_count"], 1)

            after = json.loads(ratchet_file.read_text(encoding="utf-8"))
            self.assertNotIn("internal/legacy/fat.go", after["entries"])
            self.assertEqual(after["entries"]["scripts/legacy.test.cjs"]["max_lines"], 2200)

            # 5) Deleting legacy.test.cjs -> --tighten physically deletes remaining key
            (repo / "scripts/legacy.test.cjs").unlink()
            r_del = subprocess.run(
                [sys.executable, str(FILESIZE_SCRIPT), "--repo", str(repo), "--tighten", "--json"],
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
                check=False,
            )
            self.assertEqual(r_del.returncode, 0)
            after_del = json.loads(ratchet_file.read_text(encoding="utf-8"))
            self.assertEqual(after_del["entries"], {})


if __name__ == "__main__":
    unittest.main()
