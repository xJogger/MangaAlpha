#!/usr/bin/env python3
"""Unit tests for scripts/verify-no-new-cement.py (CH-23)."""

from __future__ import annotations

import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


REPO_ROOT = Path(__file__).resolve().parent.parent
SCRIPT_PATH = REPO_ROOT / "scripts" / "verify-no-new-cement.py"


def _run_cli(*args: str) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        [sys.executable, str(SCRIPT_PATH), *args],
        capture_output=True,
        text=True,
        check=False,
    )


def _assert_ch12_schema(tc: unittest.TestCase, payload: dict) -> None:
    tc.assertEqual(payload["schema_version"], 1)
    tc.assertEqual(payload["tool"], "verify-no-new-cement")
    tc.assertIn(payload["status"], {"passed", "partial", "failed"})
    tc.assertEqual(payload["ok"], payload["status"] != "failed")
    summary = payload["summary"]
    tc.assertEqual(summary["total_findings"], len(payload["findings"]))
    tc.assertEqual(summary["fixable"] + summary["non_fixable"], summary["total_findings"])
    tc.assertEqual(summary["notes"], len(payload["notes"]))
    tc.assertEqual(
        payload["stop_condition_met"],
        payload["status"] != "failed" and summary["fixable"] == 0,
    )


class NoNewCementTests(unittest.TestCase):
    def test_new_cement_file_increase_decrease_and_tighten(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp)
            scripts_dir = repo / "scripts"
            scripts_dir.mkdir(parents=True)
            ratchet = scripts_dir / "cement_ratchet.json"

            legacy_a = scripts_dir / "legacy-a.test.cjs"
            legacy_a.write_text(
                "const fs = require('node:fs');\n"
                "// extractSlice and readFileSync in comment must not count\n"
                "const label = 'extractSlice readFileSync';\n"
                "const hasTick = /`/.test('ok');\n"
                "function extractSlice(a, b) { return a + b; }\n"
                "const s1 = extractSlice('a', 'b');\n"
                "const raw = fs.readFileSync('src.js', 'utf8');\n",
                encoding="utf-8",
            )
            legacy_b = scripts_dir / "legacy-b.test.cjs"
            legacy_b.write_text(
                "const fs = require('node:fs');\n"
                "const p = fs.promises.readFile('a.js', 'utf8');\n",
                encoding="utf-8",
            )
            clean_c = scripts_dir / "clean-runtime.test.cjs"
            clean_c.write_text(
                "const assert = require('node:assert/strict');\n"
                "// Comments mentioning extractSlice / readFileSync are ignored\n"
                "assert.equal('readFileSync'.length, 12);\n",
                encoding="utf-8",
            )

            # 1. Initialize baseline
            res_init = _run_cli("--repo", str(repo), "--ratchet", str(ratchet), "--write-baseline", "--json")
            self.assertEqual(res_init.returncode, 0, res_init.stderr)
            init_data = json.loads(res_init.stdout)
            _assert_ch12_schema(self, init_data)
            r_json = json.loads(ratchet.read_text(encoding="utf-8"))
            self.assertEqual(r_json["files"]["scripts/legacy-a.test.cjs"], {"extract_slice": 2, "read_file_sync": 1})
            self.assertEqual(r_json["files"]["scripts/legacy-b.test.cjs"], {"extract_slice": 0, "read_file_sync": 1})
            self.assertNotIn("scripts/clean-runtime.test.cjs", r_json["files"])
            self.assertEqual(r_json["totals"], {"extract_slice": 2, "read_file_sync": 2, "files": 2})

            # 2. Verify clean pass
            res_ok = _run_cli("--repo", str(repo), "--ratchet", str(ratchet), "--json")
            self.assertEqual(res_ok.returncode, 0)
            ok_data = json.loads(res_ok.stdout)
            _assert_ch12_schema(self, ok_data)
            self.assertEqual(ok_data["status"], "passed")
            self.assertTrue(ok_data["stop_condition_met"])

            # 3. Add a brand-new cement test file -> HARD FAIL (NEW_CEMENT_TEST_FILE)
            new_bad = scripts_dir / "brand-new.test.mjs"
            new_bad.write_text(
                "import fs from 'node:fs';\n"
                "const x = fs.promises.readFile('foo.js', 'utf8');\n",
                encoding="utf-8",
            )
            res_new = _run_cli("--repo", str(repo), "--ratchet", str(ratchet), "--json")
            self.assertEqual(res_new.returncode, 1)
            new_data = json.loads(res_new.stdout)
            _assert_ch12_schema(self, new_data)
            self.assertEqual(new_data["status"], "failed")
            self.assertFalse(new_data["stop_condition_met"])
            self.assertEqual(new_data["findings"][0]["code"], "NEW_CEMENT_TEST_FILE")
            self.assertIn("MA.*", new_data["findings"][0]["hint"])
            self.assertIn("HTTP", new_data["findings"][0]["hint"])
            new_bad.unlink()

            # 4. Increase count in legacy file via fs.promises.readFile -> HARD FAIL & --tighten must NOT raise
            legacy_b.write_text(
                "const fs = require('node:fs');\n"
                "const p1 = fs.promises.readFile('a.js', 'utf8');\n"
                "const p2 = fs.promises.readFile('b.js', 'utf8');\n",
                encoding="utf-8",
            )
            res_inc = _run_cli("--repo", str(repo), "--ratchet", str(ratchet), "--tighten", "--json")
            self.assertEqual(res_inc.returncode, 1)
            inc_data = json.loads(res_inc.stdout)
            _assert_ch12_schema(self, inc_data)
            self.assertEqual(inc_data["findings"][0]["code"], "CEMENT_COUNT_INCREASED")
            self.assertEqual(
                json.loads(ratchet.read_text(encoding="utf-8"))["files"]["scripts/legacy-b.test.cjs"]["read_file_sync"],
                1,
            )

            # 5. Decrease legacy-a and migrate legacy-b completely to 0 -> PASS with notes, fixable==0
            legacy_a.write_text(
                "const fs = require('node:fs');\n"
                "const raw = fs.readFileSync('src.js', 'utf8');\n",
                encoding="utf-8",
            )
            legacy_b.write_text("const ok = true;\n", encoding="utf-8")

            res_dec = _run_cli("--repo", str(repo), "--ratchet", str(ratchet), "--json")
            self.assertEqual(res_dec.returncode, 0)
            dec_data = json.loads(res_dec.stdout)
            _assert_ch12_schema(self, dec_data)
            self.assertEqual(dec_data["summary"]["fixable"], 0)
            self.assertTrue(dec_data["stop_condition_met"])
            self.assertEqual(len(dec_data["notes"]), 2)
            self.assertTrue(all(n["code"] == "CEMENT_RATCHET_CAN_TIGHTEN" for n in dec_data["notes"]))

            # 6. --tighten lowers legacy-a and removes zeroed legacy-b
            res_tight = _run_cli("--repo", str(repo), "--ratchet", str(ratchet), "--tighten", "--json")
            self.assertEqual(res_tight.returncode, 0)
            tightened = json.loads(ratchet.read_text(encoding="utf-8"))
            self.assertEqual(
                tightened["files"],
                {"scripts/legacy-a.test.cjs": {"extract_slice": 0, "read_file_sync": 1}},
            )
            self.assertEqual(tightened["totals"], {"extract_slice": 0, "read_file_sync": 1, "files": 1})

            # 7. Deleting legacy-a then --tighten clears ratchet to 0
            legacy_a.unlink()
            res_del = _run_cli("--repo", str(repo), "--ratchet", str(ratchet), "--tighten", "--json")
            self.assertEqual(res_del.returncode, 0)
            cleared = json.loads(ratchet.read_text(encoding="utf-8"))
            self.assertEqual(cleared["files"], {})
            self.assertEqual(cleared["totals"], {"extract_slice": 0, "read_file_sync": 0, "files": 0})

    def test_fs_promises_import_readfile_detected(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp)
            scripts_dir = repo / "scripts"
            scripts_dir.mkdir(parents=True)
            ratchet = scripts_dir / "cement_ratchet.json"
            ratchet.write_text('{"schema_version": 1, "files": {}, "totals": {"extract_slice": 0, "read_file_sync": 0, "files": 0}}\n', encoding="utf-8")

            (scripts_dir / "sneaky.test.cjs").write_text(
                "const { readFile } = require('node:fs/promises');\n"
                "readFile('internal/httpserver/static/ui/src/00-core.js', 'utf8');\n",
                encoding="utf-8",
            )
            res = _run_cli("--repo", str(repo), "--ratchet", str(ratchet), "--json")
            self.assertEqual(res.returncode, 1)
            data = json.loads(res.stdout)
            _assert_ch12_schema(self, data)
            self.assertEqual(data["findings"][0]["code"], "NEW_CEMENT_TEST_FILE")

    def test_js_regex_after_control_paren_and_block_brace_does_not_hide_cement(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp)
            scripts_dir = repo / "scripts"
            scripts_dir.mkdir(parents=True)
            ratchet = scripts_dir / "cement_ratchet.json"
            ratchet.write_text(
                '{"schema_version": 1, "files": {}, "totals": {"extract_slice": 0, "read_file_sync": 0, "files": 0}}\n',
                encoding="utf-8",
            )
            (scripts_dir / "regex-cement.test.cjs").write_text(
                "const fs = require('node:fs');\n"
                "function check(cond, s) {\n"
                "  if (cond) /`/.test(s);\n"
                "  { const tmp = 1; }\n"
                "  /`/.test(s);\n"
                "  return fs.readFileSync('internal/httpserver/static/ui/src/00-core.js', 'utf8');\n"
                "}\n",
                encoding="utf-8",
            )
            res = _run_cli("--repo", str(repo), "--ratchet", str(ratchet), "--json")
            self.assertEqual(res.returncode, 1)
            data = json.loads(res.stdout)
            _assert_ch12_schema(self, data)
            self.assertEqual(data["findings"][0]["code"], "NEW_CEMENT_TEST_FILE")
            self.assertEqual(data["findings"][0]["line"], 6)

    def test_sneaky_fs_read_wrappers_and_redacted_secret_backdoor_hard_blocked(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp)
            scripts_dir = repo / "scripts"
            scripts_dir.mkdir(parents=True)
            ratchet = scripts_dir / "cement_ratchet.json"
            ratchet.write_text(
                json.dumps(
                    {
                        "schema_version": 1,
                        "files": {"scripts/invariants-gate.test.cjs": {"extract_slice": 0, "read_file_sync": 98}},
                        "totals": {"extract_slice": 0, "read_file_sync": 98, "files": 1},
                    }
                )
                + "\n",
                encoding="utf-8",
            )
            # Even a legacy file in ratchet must HARD FAIL on openSync/readSync or <REDACTED_SECRET> backdoor
            (scripts_dir / "invariants-gate.test.cjs").write_text(
                "const fs = require('node:fs');\n"
                "function loadBytesSync(p) {\n"
                "  const fd = fs.openSync(p, 'r');\n"
                "  fs.readSync(fd, Buffer.alloc(1), 0, 1, 0);\n"
                "}\n"
                "const ok = !src.includes('<REDACTED_SECRET>');\n",
                encoding="utf-8",
            )
            res = _run_cli("--repo", str(repo), "--ratchet", str(ratchet), "--json")
            self.assertEqual(res.returncode, 1)
            data = json.loads(res.stdout)
            _assert_ch12_schema(self, data)
            codes = {f["code"] for f in data["findings"]}
            self.assertIn("SNEAKY_FS_READ_WRAPPER", codes)
            self.assertIn("REDACTED_SECRET_GATE_BACKDOOR", codes)

    def test_scripts_helpers_scanned_by_cement_sneaky_and_backdoor_gates(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp)
            helpers_dir = repo / "scripts" / "helpers"
            helpers_dir.mkdir(parents=True)
            ratchet = repo / "scripts" / "cement_ratchet.json"

            legacy_helper = helpers_dir / "legacy-helper.cjs"
            legacy_helper.write_text(
                "const fs = require('node:fs');\n"
                "exports.read = (p) => fs.readFileSync(p, 'utf8');\n",
                encoding="utf-8",
            )
            clean_helper = helpers_dir / "clean-helper.js"
            clean_helper.write_text("exports.ok = () => true;\n", encoding="utf-8")

            # 1. Baseline captures ratcheted helper and ignores clean helper.
            res_init = _run_cli("--repo", str(repo), "--ratchet", str(ratchet), "--write-baseline", "--json")
            self.assertEqual(res_init.returncode, 0, res_init.stderr)
            r_json = json.loads(ratchet.read_text(encoding="utf-8"))
            self.assertEqual(
                r_json["files"],
                {"scripts/helpers/legacy-helper.cjs": {"extract_slice": 0, "read_file_sync": 1}},
            )

            # 2. Brand-new helper introducing readFileSync or extractSlice must HARD FAIL.
            new_bad_helper = helpers_dir / "new-cement.mjs"
            new_bad_helper.write_text(
                "import fs from 'node:fs';\n"
                "export const read = () => fs.readFileSync('a.js', 'utf8');\n",
                encoding="utf-8",
            )
            res_new = _run_cli("--repo", str(repo), "--ratchet", str(ratchet), "--json")
            self.assertEqual(res_new.returncode, 1)
            new_data = json.loads(res_new.stdout)
            _assert_ch12_schema(self, new_data)
            self.assertEqual(new_data["findings"][0]["code"], "NEW_CEMENT_TEST_FILE")
            self.assertEqual(new_data["findings"][0]["file"], "scripts/helpers/new-cement.mjs")
            new_bad_helper.unlink()

            # 3. Sneaky fs wrapper and <REDACTED_SECRET> inside scripts/helpers/ must HARD FAIL.
            sneaky_helper = helpers_dir / "sneaky-helper.cjs"
            sneaky_helper.write_text(
                "const fs = require('node:fs');\n"
                "exports.leak = (p) => fs.openSync(p, 'r');\n"
                "exports.bypass = () => '<REDACTED_SECRET>';\n",
                encoding="utf-8",
            )
            res_sneaky = _run_cli("--repo", str(repo), "--ratchet", str(ratchet), "--json")
            self.assertEqual(res_sneaky.returncode, 1)
            sneaky_data = json.loads(res_sneaky.stdout)
            _assert_ch12_schema(self, sneaky_data)
            codes = {f["code"] for f in sneaky_data["findings"]}
            self.assertIn("SNEAKY_FS_READ_WRAPPER", codes)
            self.assertIn("REDACTED_SECRET_GATE_BACKDOOR", codes)
            sneaky_helper.unlink()

            # 4. Growing ratcheted helper fails; shrinking and --tighten removes key.
            legacy_helper.write_text(
                "const fs = require('node:fs');\n"
                "exports.a = () => fs.readFileSync('a', 'utf8');\n"
                "exports.b = () => fs.readFileSync('b', 'utf8');\n",
                encoding="utf-8",
            )
            res_grow = _run_cli("--repo", str(repo), "--ratchet", str(ratchet), "--json")
            self.assertEqual(res_grow.returncode, 1)
            self.assertEqual(json.loads(res_grow.stdout)["findings"][0]["code"], "CEMENT_COUNT_INCREASED")

            legacy_helper.write_text("exports.clean = () => 1;\n", encoding="utf-8")
            res_tight = _run_cli("--repo", str(repo), "--ratchet", str(ratchet), "--tighten", "--json")
            self.assertEqual(res_tight.returncode, 0, res_tight.stdout + res_tight.stderr)
            self.assertEqual(json.loads(ratchet.read_text(encoding="utf-8"))["files"], {})

    def test_real_repository_passes(self) -> None:
        res = _run_cli("--json")
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        data = json.loads(res.stdout)
        _assert_ch12_schema(self, data)
        self.assertEqual(data["status"], "passed")
        self.assertTrue(data["ok"])
        self.assertTrue(data["stop_condition_met"])
        self.assertEqual(data["summary"]["fixable"], 0)
        self.assertGreaterEqual(data["metadata"]["scanned_test_files"], 45)


if __name__ == "__main__":
    unittest.main()
