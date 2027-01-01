#!/usr/bin/env python3
"""Unit tests for scripts/verify-komga-openapi-parity.py and OpenAPI v1.30.3 fixture."""

from __future__ import annotations

import json
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

REPO_ROOT = Path(__file__).resolve().parent.parent
SCRIPT_PATH = REPO_ROOT / "scripts" / "verify-komga-openapi-parity.py"
FIXTURE_PATH = REPO_ROOT / "tests" / "fixtures" / "komga-openapi-v1.30.3-paths.json"


def _run_gate(*extra_args: str) -> tuple[int, str, str]:
    proc = subprocess.run(
        [sys.executable, str(SCRIPT_PATH), *extra_args],
        capture_output=True,
        text=True,
        check=False,
    )
    return proc.returncode, proc.stdout, proc.stderr


def _copy_httpserver_go(dst_repo: Path) -> Path:
    src_dir = REPO_ROOT / "internal" / "httpserver"
    dst_dir = dst_repo / "internal" / "httpserver"
    dst_dir.mkdir(parents=True, exist_ok=True)
    for go_file in src_dir.glob("*.go"):
        if not go_file.name.endswith("_test.go"):
            shutil.copy2(go_file, dst_dir / go_file.name)
    return dst_dir


class TestKomgaOpenAPIParityGate(unittest.TestCase):
    def test_fixture_schema_and_size(self) -> None:
        self.assertTrue(FIXTURE_PATH.is_file(), f"missing fixture: {FIXTURE_PATH}")
        raw_bytes = FIXTURE_PATH.read_bytes()
        self.assertLess(len(raw_bytes), 25 * 1024, "fixture must stay < 25 KB")
        data = json.loads(raw_bytes.decode("utf-8"))
        self.assertEqual(data.get("komgaVersion"), "1.30.3")
        self.assertEqual(data.get("totalPaths"), 142)
        paths = data.get("paths")
        self.assertIsInstance(paths, dict)
        self.assertEqual(len(paths), 142)
        valid_methods = {"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD"}
        for path, methods in paths.items():
            self.assertTrue(path.startswith("/"), f"invalid path: {path}")
            self.assertIsInstance(methods, list)
            self.assertGreater(len(methods), 0, f"empty methods for {path}")
            for method in methods:
                self.assertIn(method, valid_methods)

    def test_real_repo_passes_json_gate(self) -> None:
        rc, stdout, stderr = _run_gate("--json")
        self.assertEqual(rc, 0, f"gate failed: stderr={stderr}\nstdout={stdout}")
        report = json.loads(stdout)
        self.assertEqual(report["schema_version"], 1)
        self.assertEqual(report["tool"], "verify-komga-openapi-parity")
        self.assertEqual(report["status"], "passed")
        self.assertTrue(report["ok"])
        self.assertTrue(report["stop_condition_met"])
        self.assertEqual(report["summary"]["total_findings"], 0)
        self.assertEqual(report["unmapped_gap"], [])

        meta = report["metadata"]
        self.assertEqual(meta["komga_version"], "1.30.3")
        self.assertEqual(meta["total_openapi_paths"], 142)
        self.assertEqual(meta["unmapped_gap_count"], 0)
        self.assertEqual(
            meta["implemented_count"] + meta["deliberately_out_of_scope_count"],
            meta["total_openapi_operations"],
        )

        impl_set = {(row["method"], row["path"]) for row in report["implemented"]}
        required_new_groups = [
            # Group 1
            ("GET", "/api/v1/series/latest"),
            # Group 2
            ("GET", "/api/v1/series/alphabetical-groups"),
            ("POST", "/api/v1/series/list/alphabetical-groups"),
            # Group 3
            ("GET", "/api/v1/series/release-dates"),
            ("GET", "/api/v2/series/release-years"),
            # Group 4
            ("GET", "/api/v2/genres"),
            ("GET", "/api/v2/tags"),
            ("GET", "/api/v2/publishers"),
            ("GET", "/api/v2/languages"),
            ("GET", "/api/v2/age-ratings"),
            ("GET", "/api/v2/sharing-labels"),
            ("GET", "/api/v2/authors/names"),
            ("GET", "/api/v2/authors/roles"),
            ("GET", "/api/v1/languages"),
            ("GET", "/api/v1/authors/roles"),
            ("GET", "/api/v1/sharing-labels"),
            # Group 5
            ("GET", "/api/v1/readlists/{id}/read-progress/tachiyomi"),
            ("PUT", "/api/v1/readlists/{id}/read-progress/tachiyomi"),
            # Group 6
            ("GET", "/api/v1/books/{bookId}/progression"),
            ("PUT", "/api/v1/books/{bookId}/progression"),
        ]
        for op in required_new_groups:
            self.assertIn(op, impl_set, f"expected implemented route missing: {op}")

        extra_paths = {row["path"] for row in report["extra_routes"]}
        self.assertIn("/sse/v1/events", extra_paths)
        self.assertIn("/opds/v1.2/catalog", extra_paths)

    def test_markdown_matrix_output(self) -> None:
        rc, stdout, stderr = _run_gate("--markdown")
        self.assertEqual(rc, 0, f"--markdown failed: {stderr}")
        for expected in (
            "Komga OpenAPI v1.30.3",
            "142",
            "Mihon",
            "KMReader",
            "Paperback",
            "KOReader",
            "Readium",
            "zero_implicit_unpack_violation",
            "jvm_or_komga_private_admin",
            "mangaalpha_admin_or_storage_lifecycle",
            "komga_v3_experimental",
            "/api/v1/books/{bookId}/progression",
            "/api/v2/age-ratings",
        ):
            self.assertIn(expected, stdout)

    def test_missing_declared_route_fails(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_repo = Path(tmp)
            dst_dir = _copy_httpserver_go(tmp_repo)
            parity_go = dst_dir / "komga_v2_parity.go"
            orig = parity_go.read_text(encoding="utf-8")
            target = 'r.Put("/books/{bookID}/progression", s.putKomgaBookProgression)'
            self.assertIn(target, orig)
            parity_go.write_text(orig.replace(target, ""), encoding="utf-8")

            rc, stdout, _ = _run_gate(
                "--repo", str(tmp_repo), "--fixture", str(FIXTURE_PATH), "--json"
            )
            self.assertEqual(rc, 1)
            report = json.loads(stdout)
            self.assertFalse(report["ok"])
            codes = {f["code"] for f in report["findings"]}
            self.assertIn("MISSING_DECLARED_ROUTE", codes)
            self.assertIn("UNMAPPED_OPENAPI_GAP", codes)

    def test_commented_out_route_is_not_counted(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_repo = Path(tmp)
            dst_dir = _copy_httpserver_go(tmp_repo)
            parity_go = dst_dir / "komga_v2_parity.go"
            orig = parity_go.read_text(encoding="utf-8")
            target = 'r.With(s.withCatalogRevisionHeader).Get("/series/latest", s.komgaSeriesUpdated)'
            self.assertIn(target, orig)
            parity_go.write_text(
                orig.replace(target, "// " + target), encoding="utf-8"
            )

            rc, stdout, _ = _run_gate(
                "--repo", str(tmp_repo), "--fixture", str(FIXTURE_PATH), "--json"
            )
            self.assertEqual(rc, 1)
            report = json.loads(stdout)
            self.assertFalse(report["ok"])
            self.assertTrue(
                any(
                    f["code"] == "MISSING_DECLARED_ROUTE"
                    and f["path"] == "/api/v1/series/latest"
                    for f in report["findings"]
                )
            )

    def test_unmapped_openapi_gap_fails(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_fixture = Path(tmp) / "fixture.json"
            data = json.loads(FIXTURE_PATH.read_text(encoding="utf-8"))
            data["paths"]["/api/v1/future-unmapped-endpoint"] = ["GET"]
            tmp_fixture.write_text(json.dumps(data), encoding="utf-8")

            rc, stdout, _ = _run_gate("--fixture", str(tmp_fixture), "--json")
            self.assertEqual(rc, 1)
            report = json.loads(stdout)
            self.assertFalse(report["ok"])
            self.assertEqual(
                report["unmapped_gap"],
                [{"method": "GET", "path": "/api/v1/future-unmapped-endpoint"}],
            )
            self.assertTrue(
                any(f["code"] == "UNMAPPED_OPENAPI_GAP" for f in report["findings"])
            )

    def test_stale_out_of_scope_fails(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tmp_repo = Path(tmp)
            dst_dir = _copy_httpserver_go(tmp_repo)
            parity_go = dst_dir / "komga_v2_parity.go"
            orig = parity_go.read_text(encoding="utf-8")
            anchor = 'r.Get("/sharing-labels", s.parityStringsHandler(scopeCol, s.seriesSQLFetcher(specSharingLabels)))'
            self.assertIn(anchor, orig)
            injected = anchor + '\n\tr.Get("/releases", s.emptyList)'
            parity_go.write_text(orig.replace(anchor, injected), encoding="utf-8")

            rc, stdout, _ = _run_gate(
                "--repo", str(tmp_repo), "--fixture", str(FIXTURE_PATH), "--json"
            )
            self.assertEqual(rc, 1)
            report = json.loads(stdout)
            self.assertFalse(report["ok"])
            self.assertTrue(
                any(
                    f["code"] == "STALE_OUT_OF_SCOPE"
                    and f["path"] == "/api/v1/releases"
                    for f in report["findings"]
                )
            )


if __name__ == "__main__":
    unittest.main()
