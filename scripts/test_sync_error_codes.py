"""Unit tests for scripts/sync-error-codes.py."""

from __future__ import annotations

import importlib.util
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


REPO_ROOT = Path(__file__).resolve().parents[1]
SYNC_SCRIPT = REPO_ROOT / "scripts" / "sync-error-codes.py"


def _load_sync_module():
    spec = importlib.util.spec_from_file_location("sync_error_codes_mod", SYNC_SCRIPT)
    assert spec is not None and spec.loader is not None
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


class SyncErrorCodesTests(unittest.TestCase):
    def test_real_repo_check_passes(self) -> None:
        proc = subprocess.run(
            [sys.executable, str(SYNC_SCRIPT), "--check", "--repo", str(REPO_ROOT)],
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
        )
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertIn("OK:", proc.stdout)

    def test_write_check_and_drift_detection_roundtrip(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-errcodes-") as td:
            root = Path(td)
            src = root / "error_codes.json"
            out = root / "ERRORCODES.md"
            sample = {
                "schemaVersion": "1.0",
                "requiredLocales": ["zh-CN", "en"],
                "active": [
                    {
                        "code": "ALPHA_ERR",
                        "layer": "httpserver",
                        "httpOrScope": "400",
                        "description": "Alpha error description.",
                        "messages": {
                            "zh-CN": "示例错误一。",
                            "en": "Sample error one.",
                            "zh-TW": "範例錯誤一。",
                        },
                    },
                    {
                        "code": "BETA_ERR",
                        "layer": "archive, httpserver",
                        "httpOrScope": "422",
                        "description": "Beta error description.",
                        "messages": {
                            "zh-CN": "示例错误二。",
                            "en": "Sample error two.",
                        },
                    },
                ],
                "retired": [
                    {
                        "code": "LEGACY_ERR",
                        "retiredSince": "v4.10.0",
                        "replacement": "ALPHA_ERR",
                        "reason": "Replaced by ALPHA_ERR.",
                    },
                    {
                        "code": "REMOVED_ERR",
                        "retiredSince": "v4.10.0",
                        "replacement": "-",
                        "reason": "Feature removed.",
                    },
                ],
            }
            src.write_text(json.dumps(sample, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")

            r_write = subprocess.run(
                [sys.executable, str(SYNC_SCRIPT), "--write", "--source", str(src), "--output", str(out)],
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
            )
            self.assertEqual(r_write.returncode, 0, r_write.stdout + r_write.stderr)
            md = out.read_text(encoding="utf-8")
            self.assertIn("| `ALPHA_ERR` | `httpserver` | 400 | Alpha error description. |", md)
            self.assertIn("| `LEGACY_ERR` | v4.10.0 | `ALPHA_ERR` | Replaced by ALPHA_ERR. |", md)
            self.assertIn("| `REMOVED_ERR` | v4.10.0 | - | Feature removed. |", md)

            r_check = subprocess.run(
                [sys.executable, str(SYNC_SCRIPT), "--check", "--source", str(src), "--output", str(out)],
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
            )
            self.assertEqual(r_check.returncode, 0, r_check.stdout + r_check.stderr)

            # Mutate 1 byte in rendered markdown -> --check MUST fail.
            out.write_text(md + "\n", encoding="utf-8")
            r_drift = subprocess.run(
                [sys.executable, str(SYNC_SCRIPT), "--check", "--source", str(src), "--output", str(out)],
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
            )
            self.assertNotEqual(r_drift.returncode, 0)
            self.assertIn("drifted", r_drift.stderr)

    def test_rejects_flat_ui_fields_missing_locales_unsorted_and_tombstone_reuse(self) -> None:
        mod = _load_sync_module()

        bad = {
            "schemaVersion": "1.0",
            "requiredLocales": ["zh-CN", "en"],
            "active": [
                {
                    "code": "Z_ERR",
                    "layer": "httpserver",
                    "httpOrScope": "400",
                    "description": "Z",
                    "uiZh": "legacy flat field",
                    "messages": {"zh-CN": "中文"},
                },
                {
                    "code": "A_ERR",
                    "layer": "httpserver",
                    "httpOrScope": "400",
                    "description": "A",
                    "messages": {"zh-CN": "中文", "en": "English"},
                },
            ],
            "retired": [
                {
                    "code": "A_ERR",
                    "retiredSince": "v4.10.0",
                    "replacement": "-",
                    "reason": "retired",
                },
            ],
        }
        errs = "\n".join(mod.validate_registry(bad))
        self.assertIn("unexpected keys ['uiZh']", errs)
        self.assertIn("missing non-empty required locale 'en'", errs)
        self.assertIn("active codes must be sorted ascending", errs)
        self.assertIn("tombstone reuse violation: A_ERR", errs)

    def test_rejects_duplicate_json_keys(self) -> None:
        mod = _load_sync_module()
        with tempfile.TemporaryDirectory(prefix="ma-errcodes-dup-") as td:
            p = Path(td) / "dup.json"
            p.write_text('{"schemaVersion":"1.0","schemaVersion":"1.0"}\n', encoding="utf-8")
            with self.assertRaises(ValueError) as ctx:
                mod.load_json_strict(p)
            self.assertIn("duplicate JSON object key", str(ctx.exception))


if __name__ == "__main__":
    unittest.main()
