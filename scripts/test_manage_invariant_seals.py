#!/usr/bin/env python3
"""Unit tests for scripts/manage-invariant-seals.py."""

from __future__ import annotations

import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

SCRIPT_PATH = Path(__file__).resolve().parent / "manage-invariant-seals.py"


def run_cli(repo_root: Path, *args: str) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        [sys.executable, str(SCRIPT_PATH), *args, "--repo-root", str(repo_root)],
        capture_output=True,
        text=True,
        check=False,
    )


def write_bytes(root: Path, rel: str, content: bytes) -> Path:
    path = root / Path(*rel.split("/"))
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(content)
    return path


class TestManageInvariantSeals(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.root = Path(self._tmp.name)
        write_bytes(self.root, "docs/invariants/seals/.gitkeep", b"")

    def tearDown(self) -> None:
        self._tmp.cleanup()

    def test_empty_seals_dir_verifies_ok(self) -> None:
        res = run_cli(self.root, "verify", "--json")
        self.assertEqual(res.returncode, 0, res.stderr)
        data = json.loads(res.stdout)
        self.assertTrue(data["ok"])
        self.assertEqual(data["shard_count"], 0)
        self.assertEqual(data["seal_count"], 0)
        self.assertEqual(data["errors"], [])

    def test_dir_seal_ignores_test_files_and_breaks_on_prod_change(self) -> None:
        write_bytes(self.root, "cmd/perfseed/main.go", b"package main\nfunc main() {}\n")
        write_bytes(self.root, "cmd/perfseed/helper.go", b"package main\nfunc helper() int { return 1 }\n")
        write_bytes(self.root, "cmd/perfseed/testdata/sample.json", b"{}\n")
        write_bytes(self.root, "cmd/perfseed/.DS_Store", b"ignored\n")

        seal_res = run_cli(
            self.root,
            "seal",
            "cmd/perfseed",
            "--reason",
            "纯离线合成造数 CLI，不进生产二进制，零跨层运行时暗坑",
        )
        self.assertEqual(seal_res.returncode, 0, seal_res.stderr)

        shard_path = self.root / "docs/invariants/seals/cmd__perfseed.json"
        self.assertTrue(shard_path.is_file())
        shard = json.loads(shard_path.read_text(encoding="utf-8"))
        self.assertEqual(shard["schema_version"], 1)
        entry = shard["seals"]["cmd/perfseed"]
        self.assertEqual(entry["kind"], "dir")
        self.assertEqual(entry["file_count"], 2)
        self.assertEqual(len(entry["prod_sha256"]), 64)

        # Adding / modifying unit tests of all supported patterns MUST NOT break the seal.
        write_bytes(self.root, "cmd/perfseed/foo_test.go", b"package main\n// test\n")
        write_bytes(self.root, "cmd/perfseed/bar.test.cjs", b"// node test\n")
        write_bytes(self.root, "cmd/perfseed/test_x.py", b"# python test\n")
        write_bytes(self.root, "cmd/perfseed/FooTest.kt", b"// kotlin test\n")
        write_bytes(self.root, "cmd/perfseed/testdata/extra.txt", b"fixture\n")

        verify_after_tests = run_cli(self.root, "verify", "--json")
        self.assertEqual(verify_after_tests.returncode, 0, verify_after_tests.stderr + verify_after_tests.stdout)
        self.assertTrue(json.loads(verify_after_tests.stdout)["ok"])

        # Changing 1 byte in a production file MUST fail with STALE_SEAL.
        write_bytes(self.root, "cmd/perfseed/helper.go", b"package main\nfunc helper() int { return 2 }\n")
        verify_broken = run_cli(self.root, "verify", "--json")
        self.assertEqual(verify_broken.returncode, 1)
        report = json.loads(verify_broken.stdout)
        self.assertFalse(report["ok"])
        codes = [e["code"] for e in report["errors"]]
        self.assertIn("STALE_SEAL", codes)
        self.assertIn("生产代码已变更导致 pass 铅封崩断", report["errors"][0]["message"])

        # Re-running seal refreshes the fingerprint cleanly.
        refresh_res = run_cli(
            self.root,
            "seal",
            "cmd/perfseed",
            "--reason",
            "纯离线合成造数 CLI，不进生产二进制，零跨层运行时暗坑",
        )
        self.assertEqual(refresh_res.returncode, 0, refresh_res.stderr)
        verify_refreshed = run_cli(self.root, "verify", "--json")
        self.assertEqual(verify_refreshed.returncode, 0, verify_refreshed.stderr)
        self.assertTrue(json.loads(verify_refreshed.stdout)["ok"])

    def test_single_file_seal_breaks_on_1byte_change_and_unseal_cleans_shard(self) -> None:
        write_bytes(self.root, "internal/demo/alpha.go", b"package demo\nconst A = 1\n")
        write_bytes(self.root, "internal/demo/beta.go", b"package demo\nconst B = 2\n")

        r1 = run_cli(self.root, "seal", "internal/demo/alpha.go", "--reason", "纯辅助结构体定义，无跨层状态耦合")
        self.assertEqual(r1.returncode, 0, r1.stderr)
        r2 = run_cli(self.root, "seal", "internal/demo/beta.go", "--reason", "纯辅助结构体定义，无跨层状态耦合")
        self.assertEqual(r2.returncode, 0, r2.stderr)

        shard_path = self.root / "docs/invariants/seals/internal__demo.json"
        self.assertTrue(shard_path.is_file())
        shard = json.loads(shard_path.read_text(encoding="utf-8"))
        self.assertEqual(sorted(shard["seals"].keys()), ["internal/demo/alpha.go", "internal/demo/beta.go"])
        self.assertEqual(shard["seals"]["internal/demo/alpha.go"]["kind"], "file")
        self.assertEqual(shard["seals"]["internal/demo/alpha.go"]["file_count"], 1)

        # Modify 1 byte in alpha.go -> STALE_SEAL.
        write_bytes(self.root, "internal/demo/alpha.go", b"package demo\nconst A = 9\n")
        v_broken = run_cli(self.root, "verify", "--json")
        self.assertEqual(v_broken.returncode, 1)
        report = json.loads(v_broken.stdout)
        self.assertEqual([e["code"] for e in report["errors"]], ["STALE_SEAL"])
        self.assertEqual(report["errors"][0]["target"], "internal/demo/alpha.go")

        # Unseal alpha.go keeps shard with beta.go; unsealing beta.go deletes empty shard.
        u1 = run_cli(self.root, "unseal", "internal/demo/alpha.go")
        self.assertEqual(u1.returncode, 0, u1.stderr)
        self.assertTrue(shard_path.is_file())
        self.assertEqual(run_cli(self.root, "verify").returncode, 0)

        u2 = run_cli(self.root, "unseal", "internal/demo/beta.go")
        self.assertEqual(u2.returncode, 0, u2.stderr)
        self.assertFalse(shard_path.exists())
        self.assertEqual(run_cli(self.root, "verify").returncode, 0)

    def test_crlf_and_lf_produce_identical_hashes(self) -> None:
        write_bytes(self.root, "internal/norm/file.go", b"package norm\r\nvar X = 1\r\n")
        r = run_cli(self.root, "seal", "internal/norm/file.go", "--reason", "跨平台换行一致性校验样本文件")
        self.assertEqual(r.returncode, 0, r.stderr)
        shard_path = self.root / "docs/invariants/seals/internal__norm.json"
        sha_crlf = json.loads(shard_path.read_text(encoding="utf-8"))["seals"]["internal/norm/file.go"]["prod_sha256"]

        # Switch file to LF-only; verify must still pass with identical sha256.
        write_bytes(self.root, "internal/norm/file.go", b"package norm\nvar X = 1\n")
        v = run_cli(self.root, "verify", "--json")
        self.assertEqual(v.returncode, 0, v.stderr + v.stdout)
        report = json.loads(v.stdout)
        self.assertEqual(report["seals"]["internal/norm/file.go"]["prod_sha256"], sha_crlf)

    def test_mutual_exclusion_with_invariant_anchor_on_seal_and_verify(self) -> None:
        write_bytes(
            self.root,
            "internal/anchored/a.go",
            b"package anchored\n// keep plan fast INVARIANT(\xc2\xa72.9)\nfunc f() {}\n",
        )
        r = run_cli(self.root, "seal", "internal/anchored", "--reason", "尝试对含锚点目录强行签发铅封")
        self.assertEqual(r.returncode, 1)
        self.assertIn("MUTUAL_EXCLUSION", r.stderr)

        # Now seal a clean file, then inject an INVARIANT(§2.9) anchor and manually forge hash -> verify MUST reject.
        write_bytes(self.root, "internal/anchored/clean.go", b"package anchored\nfunc g() {}\n")
        r_clean = run_cli(self.root, "seal", "internal/anchored/clean.go", "--reason", "纯工具函数文件，无隐藏契约")
        self.assertEqual(r_clean.returncode, 0, r_clean.stderr)

        # Inject anchor into clean.go and update shard hash to isolate MUTUAL_EXCLUSION check.
        new_src = b"package anchored\n// INVARIANT(\xc2\xa72.9)\nfunc g() {}\n"
        write_bytes(self.root, "internal/anchored/clean.go", new_src)
        import hashlib

        shard_path = self.root / "docs/invariants/seals/internal__anchored.json"
        shard = json.loads(shard_path.read_text(encoding="utf-8"))
        shard["seals"]["internal/anchored/clean.go"]["prod_sha256"] = hashlib.sha256(new_src).hexdigest()
        shard_path.write_text(json.dumps(shard, indent=2) + "\n", encoding="utf-8")

        v = run_cli(self.root, "verify", "--json")
        self.assertEqual(v.returncode, 1)
        report = json.loads(v.stdout)
        self.assertIn("MUTUAL_EXCLUSION", [e["code"] for e in report["errors"]])

    def test_rejects_short_and_perfunctory_reasons(self) -> None:
        write_bytes(self.root, "internal/clean/a.go", b"package clean\n")
        for bad_reason in ["ok", "pass", "todo", "short7!", "ok ok ok ok", "pass   todo   test", "        "]:
            res = run_cli(self.root, "seal", "internal/clean", "--reason", bad_reason)
            self.assertEqual(res.returncode, 1, f"expected rejection for reason={bad_reason!r}")
            self.assertIn("INVALID_REASON", res.stderr)

    def test_rejects_duplicate_targets_and_overlapping_seals(self) -> None:
        write_bytes(self.root, "internal/pkg/sub/a.go", b"package sub\n")
        write_bytes(self.root, "internal/pkg/top.go", b"package pkg\n")

        r = run_cli(self.root, "seal", "internal/pkg", "--reason", "顶层目录已完成全面审计无跨层暗坑")
        self.assertEqual(r.returncode, 0, r.stderr)

        # Attempting to seal nested dir or file under internal/pkg must fail.
        r_sub = run_cli(self.root, "seal", "internal/pkg/sub", "--reason", "嵌套子目录尝试重复铅封测试")
        self.assertEqual(r_sub.returncode, 1)
        self.assertIn("OVERLAPPING_SEALS", r_sub.stderr)

        r_file = run_cli(self.root, "seal", "internal/pkg/top.go", "--reason", "嵌套子文件尝试重复铅封测试")
        self.assertEqual(r_file.returncode, 1)
        self.assertIn("OVERLAPPING_SEALS", r_file.stderr)

        # Manually plant an overlapping shard and a duplicate target shard -> verify MUST catch both.
        shard_pkg = json.loads((self.root / "docs/invariants/seals/internal__pkg.json").read_text(encoding="utf-8"))
        dup_shard = self.root / "docs/invariants/seals/dup_copy.json"
        dup_shard.write_text(json.dumps(shard_pkg, indent=2) + "\n", encoding="utf-8")

        v_dup = run_cli(self.root, "verify", "--json")
        self.assertEqual(v_dup.returncode, 1)
        codes = {e["code"] for e in json.loads(v_dup.stdout)["errors"]}
        self.assertIn("DUPLICATE_TARGET", codes)
        dup_shard.unlink()

        # Manually plant overlapping nested dir shard.
        import hashlib

        sub_sha = hashlib.sha256(b"internal/pkg/sub/a.go\x00package sub\n\x00").hexdigest()
        overlap_shard = self.root / "docs/invariants/seals/internal__pkg__sub.json"
        overlap_shard.write_text(
            json.dumps(
                {
                    "schema_version": 1,
                    "seals": {
                        "internal/pkg/sub": {
                            "file_count": 1,
                            "kind": "dir",
                            "prod_sha256": sub_sha,
                            "reason": "手工植入的重叠子目录铅封测试",
                        }
                    },
                },
                indent=2,
            )
            + "\n",
            encoding="utf-8",
        )
        v_overlap = run_cli(self.root, "verify", "--json")
        self.assertEqual(v_overlap.returncode, 1)
        codes_overlap = {e["code"] for e in json.loads(v_overlap.stdout)["errors"]}
        self.assertIn("OVERLAPPING_SEALS", codes_overlap)

    def test_root_file_uses_root_shard_name(self) -> None:
        write_bytes(self.root, "topfile.go", b"package top\n")
        r = run_cli(self.root, "seal", "topfile.go", "--reason", "根目录独立文件铅封测试样本")
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertTrue((self.root / "docs/invariants/seals/_root.json").is_file())
        self.assertEqual(run_cli(self.root, "verify").returncode, 0)


if __name__ == "__main__":
    unittest.main()
