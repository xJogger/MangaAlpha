#!/usr/bin/env python3
"""Unit tests for scripts/verify-bestbefore.py (CH-04)."""

from __future__ import annotations

import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


REPO_ROOT = Path(__file__).resolve().parent.parent
SCRIPT_PATH = REPO_ROOT / "scripts" / "verify-bestbefore.py"


def _run_cli(*args: str) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        [sys.executable, str(SCRIPT_PATH), *args],
        capture_output=True,
        text=True,
        check=False,
    )


def _assert_ch12_schema(tc: unittest.TestCase, payload: dict) -> None:
    tc.assertEqual(payload["schema_version"], 1)
    tc.assertEqual(payload["tool"], "verify-bestbefore")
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
    tc.assertFalse(payload["metadata"]["expiry_enforced"])


class BestBeforeVerifierTests(unittest.TestCase):
    def test_valid_dual_formats_across_languages_and_zero_time_bomb(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp)

            # Go: line + block comments, including ancient past version v1.0.0 (MUST NOT fail!)
            (repo / "legacy.go").write_text(
                'package demo\n'
                '// BESTBEFORE(v1.0.0): ancient version shim still must NOT break compilation\n'
                '/* BESTBEFORE(v4.11): remove dual-key session fallback after client migration */\n'
                '// Regular prose mentioning BESTBEFORE conventions without colon or parens\n'
                'const fake = "// BESTBEFORE\\n// BESTBEFORE: TODO"\n'
                'const raw = `\n// BESTBEFORE(4.0.0): ignored inside raw string\n// BESTBEFORE\n`\n',
                encoding="utf-8",
            )

            # JS/TS: regex literal with backtick before a valid BESTBEFORE comment + string literal ignored
            (repo / "ui.ts").write_text(
                'const hasBacktick = /`/.test("ok");\n'
                'const strSample = "// BESTBEFORE: TBD";\n'
                '// BESTBEFORE: 2020-01-01 — past date must never act as a time bomb\n'
                '/* BESTBEFORE(milestone-v5): drop legacy compat shim after v5 rollout */\n',
                encoding="utf-8",
            )

            # Python: both standalone and inline parenthetical format + docstring ignored
            (repo / "worker.py").write_text(
                '"""Docstring mentioning\n# BESTBEFORE\n# BESTBEFORE: TODO\n"""\n'
                '# BESTBEFORE: v4.11 — remove diagnostic fallback once calibrated\n'
                '# (strict hard gates remain in synthetic suites; BESTBEFORE: v4.11).\n'
                'MSG = "# BESTBEFORE: soon"\n',
                encoding="utf-8",
            )

            # Lua: line comment + long block comment + long string ignored
            (repo / "plugin.lua").write_text(
                '-- BESTBEFORE: drop after KOReader 2025.10 baseline is universal\n'
                '--[[ BESTBEFORE(v4.12.0): remove old cover query parameter fallback ]]\n'
                'local s = [[ -- BESTBEFORE: TODO ]]\n',
                encoding="utf-8",
            )

            # Shell: valid comment + quoted strings ignored + ${#var} ignored
            (repo / "check.sh").write_text(
                '#!/usr/bin/env bash\n'
                'echo "# BESTBEFORE: TBD"\n'
                'len=${#HOME}\n'
                '# BESTBEFORE(v5.0.0): drop legacy flag compatibility alias\n',
                encoding="utf-8",
            )

            # Markdown docs are excluded from code scanning
            (repo / "README.md").write_text("# BESTBEFORE\n// BESTBEFORE: TODO\n", encoding="utf-8")

            res = _run_cli("--repo", str(repo), "--json")
            self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
            data = json.loads(res.stdout)
            _assert_ch12_schema(self, data)
            self.assertEqual(data["status"], "passed")
            self.assertEqual(data["summary"]["total_findings"], 0)
            self.assertEqual(data["metadata"]["valid_marker_count"], 9)
            self.assertEqual(len(data["notes"]), 9)
            self.assertTrue(data["stop_condition_met"])

    def test_malformed_and_placeholder_markers_fail(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp)
            (repo / "bad.go").write_text(
                "package demo\n"
                "// BESTBEFORE\n"
                "// BESTBEFORE(v5.0.0) missing colon\n"
                "// BESTBEFORE(v5.0.0):\n"
                "// BESTBEFORE(v5.0.0): TBD\n"
                "// BESTBEFORE(4.0.0): missing leading v\n"
                "// BESTBEFORE(v5.0.0): hi\n",
                encoding="utf-8",
            )
            (repo / "bad.py").write_text(
                "# BESTBEFORE: TODO\n"
                "# BESTBEFORE: soon\n"
                "# BESTBEFORE: later\n"
                "# BESTBEFORE: ???\n"
                "# BESTBEFORE:\n",
                encoding="utf-8",
            )
            (repo / "bad.lua").write_text(
                "-- BESTBEFORE: fixme\n",
                encoding="utf-8",
            )

            res = _run_cli("--repo", str(repo), "--json")
            self.assertEqual(res.returncode, 1)
            data = json.loads(res.stdout)
            _assert_ch12_schema(self, data)
            self.assertEqual(data["status"], "failed")
            self.assertFalse(data["ok"])
            self.assertFalse(data["stop_condition_met"])
            self.assertEqual(data["summary"]["total_findings"], 12)
            self.assertEqual(data["summary"]["fixable"], 12)

            codes = {f["code"] for f in data["findings"]}
            self.assertIn("BESTBEFORE_MISSING_TRIGGER", codes)
            self.assertIn("BESTBEFORE_MISSING_COLON", codes)
            self.assertIn("BESTBEFORE_EMPTY_REASON", codes)
            self.assertIn("BESTBEFORE_PLACEHOLDER_REASON", codes)
            self.assertIn("BESTBEFORE_INVALID_TARGET", codes)
            self.assertIn("BESTBEFORE_REASON_TOO_SHORT", codes)

    def test_js_regex_after_control_paren_and_block_brace_preserves_subsequent_comments(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp)
            (repo / "edge.js").write_text(
                "function check(cond, s) {\n"
                "  if (cond) /`/.test(s);\n"
                "  { const x = 1; }\n"
                "  /`/.test(s);\n"
                "  // BESTBEFORE(v5.0.0): remove legacy compat helper after rollout\n"
                "  // BESTBEFORE: TODO\n"
                "}\n",
                encoding="utf-8",
            )
            res = _run_cli("--repo", str(repo), "--json")
            self.assertEqual(res.returncode, 1)
            data = json.loads(res.stdout)
            _assert_ch12_schema(self, data)
            self.assertEqual(data["metadata"]["valid_marker_count"], 1)
            self.assertEqual(data["summary"]["total_findings"], 1)
            self.assertEqual(data["findings"][0]["code"], "BESTBEFORE_PLACEHOLDER_REASON")
            self.assertEqual(data["findings"][0]["line"], 6)

    def test_real_repository_passes_and_tracks_known_markers(self) -> None:
        res = _run_cli("--json")
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        data = json.loads(res.stdout)
        _assert_ch12_schema(self, data)
        self.assertEqual(data["status"], "passed")
        self.assertEqual(data["summary"]["fixable"], 0)
        self.assertTrue(data["stop_condition_met"])

        marker_locs = {(m["file"], m["line"]) for m in data["metadata"]["markers"]}
        self.assertIn(("scripts/lib/real_bubble_ratchet.py", 891), marker_locs)
        self.assertIn(("scripts/test_real_bubble_ratchet.py", 1196), marker_locs)
        self.assertIn(("web/reader/real_bubble_visual.e2e.py", 1128), marker_locs)
        self.assertGreaterEqual(data["metadata"]["valid_marker_count"], 3)


if __name__ == "__main__":
    unittest.main()
