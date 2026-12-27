"""Unit & real-Git E2E tests for WP4 (privacy-history-scan, compute-required-gates, pre-push)."""

from __future__ import annotations

import hashlib
import importlib.util
import json
import os
from pathlib import Path
import shutil
import sqlite3
import stat
import subprocess
import sys
import tempfile
import time
import unittest


REPO_ROOT = Path(__file__).resolve().parents[1]
SCRIPTS_DIR = REPO_ROOT / "scripts"
LIB_DIR = SCRIPTS_DIR / "lib"
if str(LIB_DIR) not in sys.path:
    sys.path.insert(0, str(LIB_DIR))

import gate_attestation  # noqa: E402

PRIVACY_SCANNER = SCRIPTS_DIR / "privacy-history-scan.py"
GATES_TOOL = SCRIPTS_DIR / "compute-required-gates.py"
ATTEST_TOOL = LIB_DIR / "gate_attestation.py"
PRE_PUSH_HOOK = SCRIPTS_DIR / "git-hooks" / "pre-push"


def _valid_fast_ci_metrics(**overrides: object) -> dict[str, object]:
    m: dict[str, object] = {
        "privacy_rc": 0,
        "privacy_violations": 0,
        "ui_bundle_rc": 0,
        "node_tests_rc": 0,
        "py_tests_rc": 0,
        "go_vet_rc": 0,
        "go_vet_windows_rc": 0,
        "docs_drift_checked": False,
        "docs_drift_rc": 0,
    }
    m.update(overrides)
    return m


def _valid_go_race_metrics(packages_passed: int = 1, **overrides: object) -> dict[str, object]:
    m: dict[str, object] = {
        "full_suite": True,
        "packages_passed": packages_passed,
        "packages_failed": 0,
        "perfbench_included": False,
        "duration_seconds": 3,
    }
    m.update(overrides)
    return m


def _valid_real_bubble_partial_metrics(
    contact_sheets: list[str] | None = None,
    **overrides: object,
) -> dict[str, object]:
    sheets = (
        list(contact_sheets)
        if contact_sheets is not None
        else [
            "android/android_emu_sheet.png",
            "web-chromium/contact_sheet_part1.png",
            "web-webkit/contact_sheet_part1.png",
        ]
    )
    m: dict[str, object] = {
        "browsers": ["chromium", "webkit"],
        "with_android": True,
        "zero_tolerance_violations": 0,
        "verdict": "VERDICT: PASS",
        "ratchet_active": True,
        "contact_sheets": sheets,
        "contact_sheets_total": len(sheets),
        "visual_audit_signed": False,
        "visual_audit_stage": "awaiting_visual_audit",
    }
    m.update(overrides)
    return m


def _valid_real_bubble_pass_metrics(
    contact_sheets: list[str] | None = None,
    **overrides: object,
) -> dict[str, object]:
    m = _valid_real_bubble_partial_metrics(contact_sheets=contact_sheets)
    sheets = m["contact_sheets"]
    assert isinstance(sheets, list)
    m.update(
        {
            "visual_audit_signed": True,
            "visual_audit_stage": "signed",
            "visual_audit_sheets_verified": len(sheets),
            "visual_audit_report_sha256": "a" * 64,
            "visual_audit_report_name": "visual-audit.md",
        }
    )
    m.update(overrides)
    return m


def _valid_canary_metrics(**overrides: object) -> dict[str, object]:
    m: dict[str, object] = {
        "sandbox_passed": True,
        "live_25600_passed": True,
        "sandbox_health_ms": 240,
        "live_health_ms": 190,
        "sandbox_core_migration_ms": 4200,
        "sandbox_aux_core_migration_ms": 1800,
        "sandbox_full_fts_ms": 111340,
        "sandbox_warm_restart_ms": 210,
        "error_count": 0,
        "sqlite_busy_count": 0,
        "conservation_audit_passed": True,
        "thumbnail_http_probes_passed": True,
        "thumbnail_http_probes_checked": 2,
    }
    m.update(overrides)
    return m


def _write_raw_signed_gate(
    repo: Path,
    receipts_dir: Path,
    commit_sha: str,
    gate_id: str,
    status: str,
    metrics: dict[str, object],
    *,
    runner: str = "test-raw-signer",
) -> Path:
    """Write a genuine HMAC-signed Schema v2 gate entry directly (bypassing record-time validation)
    to test verify_receipts defense-in-depth and legacy v3.2 receipt compatibility.
    """
    sha = commit_sha.strip().lower()
    tree_oid = gate_attestation.resolve_commit_tree_oid(repo, sha)
    key = gate_attestation.ensure_attest_key(receipts_dir)
    existing = gate_attestation.read_receipt(receipts_dir, sha)
    gates: dict[str, object] = {}
    if isinstance(existing, dict) and isinstance(existing.get("gates"), dict):
        gates = dict(existing["gates"])
    sig = gate_attestation.compute_gate_hmac(
        key,
        schema_version=gate_attestation.SCHEMA_VERSION,
        commit_sha=sha,
        tree_oid=tree_oid,
        gate_id=gate_id,
        status=status.upper(),
        metrics=metrics,
    )
    gates[gate_id] = {
        "status": status.upper(),
        "recorded_at": "2026-12-21T00:00:00Z",
        "runner": runner,
        "dirty_worktree": False,
        "evidence": "raw-signed-test",
        "host": "test-host",
        "metrics": metrics,
        "hmac_sha256": sig,
    }
    payload = {
        "schema_version": gate_attestation.SCHEMA_VERSION,
        "commit_sha": sha,
        "tree_oid": tree_oid,
        "gates": gates,
    }
    target = gate_attestation.receipt_path_for_commit(receipts_dir, sha)
    target.parent.mkdir(parents=True, exist_ok=True)
    target.write_text(json.dumps(payload, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    return target


def _mock_github_runs_json(commit_sha: str) -> str:
    return json.dumps(
        {
            "total_count": 2,
            "workflow_runs": [
                {
                    "id": 1001,
                    "name": "CI",
                    "path": ".github/workflows/test.yml",
                    "head_branch": "main",
                    "head_sha": commit_sha,
                    "status": "completed",
                    "conclusion": "success",
                    "run_attempt": 1,
                    "event": "push",
                },
                {
                    "id": 1002,
                    "name": "Extended Verification",
                    "path": ".github/workflows/extended-verify.yml",
                    "head_branch": "main",
                    "head_sha": commit_sha,
                    "status": "completed",
                    "conclusion": "success",
                    "run_attempt": 1,
                    "event": "push",
                },
            ],
        }
    )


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


def _run(
    cmd: list[str],
    *,
    cwd: Path,
    env: dict[str, str] | None = None,
    check: bool = True,
) -> subprocess.CompletedProcess[str]:
    proc = subprocess.run(
        cmd,
        cwd=str(cwd),
        env=env if env is not None else _git_env(),
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
    )
    if check and proc.returncode != 0:
        raise AssertionError(
            f"Command {cmd!r} failed (rc={proc.returncode})\nSTDOUT:\n{proc.stdout}\nSTDERR:\n{proc.stderr}"
        )
    return proc


def _init_temp_repo(root: Path) -> Path:
    repo = root / "work"
    repo.mkdir(parents=True, exist_ok=True)
    _run(["git", "init", "-q", "-b", "main"], cwd=repo)
    (repo / "README.md").write_text("# Synthetic Test Repo\n", encoding="utf-8")
    _run(["git", "add", "README.md"], cwd=repo)
    _run(["git", "commit", "-q", "-m", "chore: init"], cwd=repo)
    return repo


class PrivacyHistoryScannerTests(unittest.TestCase):
    def test_detects_deleted_file_secret_in_commit_history_and_masks_output(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-priv-hist-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            base_sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            fake_token = "ghp_" + "Z9y8X7w6V5u4T3s2R1q0P9o8N7"
            fake_home = "/home/" + "syntheticperson88/private/notes.txt"
            leak_file = repo / "ephemeral_leak.txt"
            leak_file.write_text(f"token={fake_token}\npath={fake_home}\n", encoding="utf-8")
            _run(["git", "add", "ephemeral_leak.txt"], cwd=repo)
            leak_commit = _run(["git", "commit", "-q", "-m", "feat: add temp file"], cwd=repo)
            self.assertEqual(leak_commit.returncode, 0)
            leak_sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            # Delete the leaked file in a subsequent commit so `git diff base..head` is empty!
            _run(["git", "rm", "-q", "ephemeral_leak.txt"], cwd=repo)
            _run(["git", "commit", "-q", "-m", "chore: remove temp file"], cwd=repo)
            head_sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            self.assertEqual(_run(["git", "diff", "--name-only", f"{base_sha}..{head_sha}"], cwd=repo).stdout.strip(), "")

            res = _run(
                [
                    sys.executable,
                    str(PRIVACY_SCANNER),
                    "--repo",
                    str(repo),
                    "--range",
                    f"{base_sha}..{head_sha}",
                    "--denylist",
                    str(root / "nonexistent-denylist.txt"),
                ],
                cwd=repo,
                check=False,
            )
            self.assertEqual(res.returncode, 1, f"expected violation, got stdout={res.stdout} stderr={res.stderr}")
            self.assertIn(leak_sha[:12], res.stderr)
            self.assertIn("ephemeral_leak.txt", res.stderr)
            self.assertIn("cloud_secret", res.stderr)
            self.assertIn("host_abs_path", res.stderr)
            # Raw secret & raw private username must NEVER leak back into terminal output!
            self.assertNotIn(fake_token, res.stderr + res.stdout)
            self.assertNotIn("syntheticperson88", res.stderr + res.stdout)

    def test_external_denylist_literal_and_regex_and_require_flag(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-priv-deny-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)

            # Missing denylist without --require-denylist -> PASS (0)
            ok_missing = _run(
                [
                    sys.executable,
                    str(PRIVACY_SCANNER),
                    "--repo",
                    str(repo),
                    "--working-tree",
                    "--denylist",
                    str(root / "absent.txt"),
                ],
                cwd=repo,
                check=False,
            )
            self.assertEqual(ok_missing.returncode, 0, ok_missing.stderr)

            # Missing denylist with --require-denylist -> exit 2
            fail_missing = _run(
                [
                    sys.executable,
                    str(PRIVACY_SCANNER),
                    "--repo",
                    str(repo),
                    "--working-tree",
                    "--denylist",
                    str(root / "absent.txt"),
                    "--require-denylist",
                ],
                cwd=repo,
                check=False,
            )
            self.assertEqual(fail_missing.returncode, 2)

            denylist = root / "fake-denylist.txt"
            denylist.write_text(
                "\n# Comment line should be ignored\n"
                "fictional-nas-box-99\n"
                "re:phantom_vault_[0-9]{4}\n",
                encoding="utf-8",
            )

            # Add tracked files matching both literal (case-insensitive) and regex
            (repo / "config.md").write_text(
                "mount = FICTIONAL-NAS-BOX-99\nbackup = PHANTOM_VAULT_4242\n",
                encoding="utf-8",
            )
            _run(["git", "add", "config.md"], cwd=repo)
            _run(["git", "commit", "-q", "-m", "docs: add sample"], cwd=repo)

            res = _run(
                [
                    sys.executable,
                    str(PRIVACY_SCANNER),
                    "--repo",
                    str(repo),
                    "--working-tree",
                    "--denylist",
                    str(denylist),
                    "--json",
                ],
                cwd=repo,
                check=False,
            )
            self.assertEqual(res.returncode, 1)
            payload = json.loads(res.stdout)
            self.assertFalse(payload["ok"])
            self.assertTrue(payload["denylist_loaded"])
            self.assertEqual(payload["denylist_rule_count"], 2)
            cats = {item["rule_category"] for item in payload["findings"]}
            self.assertEqual(cats, {"denylist_literal", "denylist_regex"})
            # Ensure masked output never exposes raw denylist values
            self.assertNotIn("FICTIONAL-NAS-BOX-99", res.stdout)
            self.assertNotIn("PHANTOM_VAULT_4242", res.stdout)

    def test_doc_cidrs_placeholders_pass_while_lan_ports_ssh_pem_and_meta_fail(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-priv-rules-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            absent_deny = str(root / "no-deny.txt")

            # 1. Clean docs with standard RFC CIDRs, doc examples, exempt placeholder homes, and test fixture marker
            (repo / "guide.md").write_text(
                "\n".join([
                    "CIDRs: 192.168.0.0/16, 10.0.0.0/8, 172.16.0.0/12, 127.0.0.1, 198.18.0.0/15",
                    "Examples: http://192.168.1.1:80 http://192.168.1.10:25600 http://10.0.0.1:8080 http://10.0.2.2:12345",
                    "Homes: /home/runner/work /home/alice/books /Users/example/data /home/fakekomga/app",
                ]) + "\n",
                encoding="utf-8",
            )
            fake_sk = "sk-" + "AbCdEfGhIjKlMnOpQrStUvWx"
            (repo / "test_fixture_allowed.py").write_text(
                f'TOKEN = "{fake_sk}"  # privacy-scan: allow-test-fixture\n',
                encoding="utf-8",
            )
            _run(["git", "add", "guide.md", "test_fixture_allowed.py"], cwd=repo)
            _run(["git", "commit", "-q", "-m", "docs: add safe examples"], cwd=repo)

            clean_res = _run(
                [sys.executable, str(PRIVACY_SCANNER), "--repo", str(repo), "--working-tree", "--denylist", absent_deny],
                cwd=repo,
                check=False,
            )
            self.assertEqual(clean_res.returncode, 0, clean_res.stderr)

            # 2. Inline marker MUST NOT work in non-test files!
            base = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            fake_pem = "-----BEGIN " + "RSA PRIVATE KEY-----"
            fake_ip_port = ".".join(("192", "168", "77", "88")) + ":19001"
            fake_ssh_ip = ".".join(("10", "88", "77", "66"))
            fake_meta_ip = ".".join(("10", "99", "88", "77"))
            fake_ssh = "ssh " + "ops@" + fake_ssh_ip
            (repo / "prod.py").write_text(
                f'KEY = "{fake_sk}"  # privacy-scan: allow-test-fixture\n'
                f'PEM = "{fake_pem}"\n'
                f'ENDPOINT = "http://{fake_ip_port}"\n'
                f'CMD = "{fake_ssh}"\n',
                encoding="utf-8",
            )
            _run(["git", "add", "prod.py"], cwd=repo)
            _run(
                ["git", "commit", "-q", "-m", "chore: debug on /home/" + "secretdev99/app"],
                cwd=repo,
                env=_git_env({"GIT_AUTHOR_EMAIL": "dev@" + fake_meta_ip}),
            )
            head = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            dirty_res = _run(
                [
                    sys.executable,
                    str(PRIVACY_SCANNER),
                    "--repo",
                    str(repo),
                    "--range",
                    f"{base}..{head}",
                    "--denylist",
                    absent_deny,
                    "--json",
                ],
                cwd=repo,
                check=False,
            )
            self.assertEqual(dirty_res.returncode, 1)
            payload = json.loads(dirty_res.stdout)
            cats = {item["rule_category"] for item in payload["findings"]}
            locs = {item["location"] for item in payload["findings"]}
            self.assertTrue({"cloud_secret", "pem_private_key", "private_lan_endpoint", "ssh_target", "host_abs_path"} <= cats)
            self.assertIn("commit_message", locs)
            self.assertIn("commit_author", locs)

    def test_non_ascii_octal_paths_b_slash_paths_and_cur_file_reset(self) -> None:
        spec = importlib.util.spec_from_file_location("privacy_history_scan_mod", PRIVACY_SCANNER)
        assert spec is not None and spec.loader is not None
        mod = importlib.util.module_from_spec(spec)
        sys.modules["privacy_history_scan_mod"] = mod
        spec.loader.exec_module(mod)

        # Direct parser checks for octal UTF-8 C-quoting and " b/" embedded in path
        self.assertEqual(mod._unquote_git_path('"a/\\344\\270\\255\\346\\226\\207.txt"'), "a/中文.txt")
        self.assertEqual(
            mod._parse_diff_git_header('diff --git "a/\\344\\270\\255/\\346\\226\\207.txt" "b/\\344\\270\\255/\\346\\226\\207.txt"'),
            ("中/文.txt", "中/文.txt"),
        )
        self.assertEqual(
            mod._parse_diff_git_header("diff --git a/dir b/sub/secret.txt b/dir b/sub/secret.txt"),
            ("dir b/sub/secret.txt", "dir b/sub/secret.txt"),
        )

        with tempfile.TemporaryDirectory(prefix="ma-priv-cjk-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            # Force quotePath=true in repo config to prove scanner overrides via -c core.quotePath=false
            _run(["git", "config", "core.quotePath", "true"], cwd=repo)
            denylist = root / "cjk-denylist.txt"
            denylist.write_text("星云秘密代号\n", encoding="utf-8")

            # Seed a test file and a binary Chinese file that will be deleted/updated in the next commit
            (repo / "test_seed.py").write_text("# seed\n", encoding="utf-8")
            (repo / "中文目录").mkdir()
            (repo / "中文目录" / "二进制.dat").write_bytes(b"\x00\x01\x02\x03")
            _run(["git", "add", "."], cwd=repo)
            _run(["git", "commit", "-q", "-m", "chore: seed"], cwd=repo)
            base_sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            # Single commit: delete test_seed.py, add Chinese path matching denylist, add "dir b/" path,
            # and add prod file with inline test-fixture marker (must NOT inherit test_seed.py identity!).
            _run(["git", "rm", "-q", "test_seed.py"], cwd=repo)
            (repo / "中文目录" / "星云秘密代号说明.txt").write_text("普通内容\n", encoding="utf-8")
            (repo / "中文目录" / "二进制.dat").write_bytes(b"\x00\x01\x02\x04")
            b_dir = repo / "dir b"
            b_dir.mkdir()
            fake_tok_1 = "ghp_" + "A1b2C3d4E5f6G7h8I9j0K1l2"
            (b_dir / "leak.txt").write_text(f"tok={fake_tok_1}\n", encoding="utf-8")
            fake_sk = "sk-" + "ZyXwVuTsRqPoNmLkJiHgFeDc"
            (repo / "zz_prod.py").write_text(
                f'KEY = "{fake_sk}"  # privacy-scan: allow-test-fixture\n',
                encoding="utf-8",
            )
            _run(["git", "add", "-A"], cwd=repo)
            _run(["git", "commit", "-q", "-m", "feat: mixed cjk and space paths"], cwd=repo)
            head_sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            res = _run(
                [
                    sys.executable, str(PRIVACY_SCANNER),
                    "--repo", str(repo),
                    "--range", f"{base_sha}..{head_sha}",
                    "--denylist", str(denylist),
                    "--json",
                ],
                cwd=repo,
                check=False,
            )
            self.assertEqual(res.returncode, 1, res.stdout + res.stderr)
            payload = json.loads(res.stdout)
            files_found = {f["file"] for f in payload["findings"]}
            self.assertIn("中文目录/星云秘密代号说明.txt", files_found)
            self.assertIn("dir b/leak.txt", files_found)
            self.assertIn("zz_prod.py", files_found)
            self.assertNotIn("test_seed.py", files_found)

    def test_detects_nul_bytes_utf16_gitattributes_binary_and_sqlite_db_in_history_and_worktree(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-priv-bin-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            absent_deny = str(root / "absent.txt")
            base_sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            fake_tok_nul = "ghp_" + "N1u2L3b4Y5t6E7s8C9a0N1a2"
            fake_tok_u16 = "gho_" + "U1t2F3s4I5x6T7e8E9n0L1e2"
            fake_tok_attr = "hf_" + "G1i2T3a4T5t6R7b8I9n0A1r2"
            fake_tok_db = "glpat-" + "S1q2L3i4T5e6D7b8L9e0A1k2"
            fake_home_db = "/home/" + "dbsecretowner99/vault"

            (repo / ".gitattributes").write_text("attr_secret.custom binary\n", encoding="utf-8")
            (repo / "nul_payload.dat").write_bytes(b"\x00\x00\x00TOKEN=" + fake_tok_nul.encode("ascii") + b"\x00\n")
            (repo / "utf16_le.txt").write_bytes(f"secret={fake_tok_u16}\n".encode("utf-16"))
            (repo / "attr_secret.custom").write_text(f"API_TOKEN={fake_tok_attr}\n", encoding="utf-8")

            # Real SQLite .db file containing both a token and a private host path
            db_path = repo / "leaked_state.db"
            conn = sqlite3.connect(str(db_path))
            conn.execute("CREATE TABLE kv (k TEXT, v TEXT)")
            conn.execute("INSERT INTO kv VALUES ('token', ?)", (fake_tok_db,))
            conn.execute("INSERT INTO kv VALUES ('dir', ?)", (fake_home_db,))
            conn.commit()
            conn.close()

            _run(["git", "add", "."], cwd=repo)
            _run(["git", "commit", "-q", "-m", "feat: add binary-disguised secrets"], cwd=repo)
            mid_sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            # 1. Working-tree scan MUST catch all 4 files!
            wt_res = _run(
                [sys.executable, str(PRIVACY_SCANNER), "--repo", str(repo), "--working-tree", "--denylist", absent_deny, "--json"],
                cwd=repo,
                check=False,
            )
            self.assertEqual(wt_res.returncode, 1, wt_res.stdout + wt_res.stderr)
            wt_files = {f["file"] for f in json.loads(wt_res.stdout)["findings"]}
            self.assertTrue(
                {"nul_payload.dat", "utf16_le.txt", "attr_secret.custom", "leaked_state.db"} <= wt_files,
                f"working-tree missed some binary/encoded secrets: {wt_files}",
            )

            # 2. Delete all 4 files in a follow-up commit; history scan MUST STILL catch all 4!
            _run(["git", "rm", "-q", "nul_payload.dat", "utf16_le.txt", "attr_secret.custom", "leaked_state.db"], cwd=repo)
            _run(["git", "commit", "-q", "-m", "chore: delete binary files"], cwd=repo)
            head_sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            self.assertNotEqual(mid_sha, head_sha)

            hist_res = _run(
                [
                    sys.executable, str(PRIVACY_SCANNER),
                    "--repo", str(repo),
                    "--range", f"{base_sha}..{head_sha}",
                    "--denylist", absent_deny,
                    "--json",
                ],
                cwd=repo,
                check=False,
            )
            self.assertEqual(hist_res.returncode, 1, hist_res.stdout + hist_res.stderr)
            hist_files = {f["file"] for f in json.loads(hist_res.stdout)["findings"]}
            self.assertTrue(
                {"nul_payload.dat", "utf16_le.txt", "attr_secret.custom", "leaked_state.db"} <= hist_files,
                f"history range missed some binary/encoded secrets: {hist_files}",
            )

    def test_first_push_to_brand_new_public_remote_scans_full_history_despite_private_remote(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-priv-newremote-") as td:
            root = Path(td)
            private_bare = root / "private.git"
            public_bare = root / "public.git"
            _run(["git", "init", "-q", "--bare", str(private_bare)], cwd=root)
            _run(["git", "init", "-q", "--bare", str(public_bare)], cwd=root)

            repo = _init_temp_repo(root)
            _run(["git", "remote", "add", "private", str(private_bare)], cwd=repo)
            _run(["git", "remote", "add", "public", str(public_bare)], cwd=repo)

            # Commit secret then delete it, and push to `private` so refs/remotes/private/main covers it!
            fake_tok = "ghp_" + "P1r2I3v4A5t6E7r8E9m0O1t2"
            (repo / "old_secret.txt").write_text(f"TOKEN={fake_tok}\n", encoding="utf-8")
            _run(["git", "add", "old_secret.txt"], cwd=repo)
            _run(["git", "commit", "-q", "-m", "feat: add private secret"], cwd=repo)
            _run(["git", "rm", "-q", "old_secret.txt"], cwd=repo)
            _run(["git", "commit", "-q", "-m", "chore: remove secret"], cwd=repo)
            _run(["git", "push", "-q", "private", "main"], cwd=repo)

            head_sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            zero_oid = "0" * 40
            absent_deny = str(root / "absent.txt")

            # First push to brand-new `public` remote (0 refs in refs/remotes/public/) MUST scan full history!
            res_pub = _run(
                [
                    sys.executable, str(PRIVACY_SCANNER),
                    "--repo", str(repo),
                    "--range", f"{zero_oid}..{head_sha}",
                    "--remote", "public",
                    "--denylist", absent_deny,
                ],
                cwd=repo,
                check=False,
            )
            self.assertEqual(res_pub.returncode, 1, "first push to new public remote must scan full history and catch old secret")
            self.assertIn("old_secret.txt", res_pub.stderr)

            # Direct URL push MUST also scan full history!
            res_url = _run(
                [
                    sys.executable, str(PRIVACY_SCANNER),
                    "--repo", str(repo),
                    "--range", f"{zero_oid}..{head_sha}",
                    "--remote", "https://example.com/demo/public.git",
                    "--denylist", absent_deny,
                ],
                cwd=repo,
                check=False,
            )
            self.assertEqual(res_url.returncode, 1, "direct URL push must scan full history and catch old secret")

    def test_user_at_private_ip_regex_no_redos_on_30k_char_line(self) -> None:
        spec = importlib.util.spec_from_file_location("privacy_history_scan_perf", PRIVACY_SCANNER)
        assert spec is not None and spec.loader is not None
        mod = importlib.util.module_from_spec(spec)
        sys.modules["privacy_history_scan_perf"] = mod
        spec.loader.exec_module(mod)

        # 30,000-char line containing repeated a.b- without '@' plus a private IP to trigger RE_BUILTIN_PREFILTER
        long_line = ("a.b-" * 7500) + " 192.168.77.88"
        empty_dl = mod.CompiledDenylist(rules=(), prefilter=None)
        t0 = time.monotonic()
        findings = mod.scan_text_line(
            long_line,
            commit="working-tree",
            location="file_content",
            rel_path="bench.txt",
            line_no=1,
            denylist=empty_dl,
        )
        elapsed = time.monotonic() - t0
        self.assertEqual(findings, [])
        self.assertLess(elapsed, 0.2, f"RE_USER_AT_PRIVATE_IP took {elapsed:.3f}s on 30k-char line (ReDoS risk!)")


class ComputeRequiredGatesTests(unittest.TestCase):
    def _run_gates(
        self,
        repo: Path,
        receipts_dir: Path,
        extra_args: list[str],
        *,
        check: bool = True,
        env_extra: dict[str, str] | None = None,
    ) -> subprocess.CompletedProcess[str]:
        return _run(
            [
                sys.executable,
                str(GATES_TOOL),
                "--repo",
                str(repo),
                "--receipts-dir",
                str(receipts_dir),
                *extra_args,
            ],
            cwd=repo,
            env=_git_env(env_extra),
            check=check,
        )

    def test_record_receipt_cli_backdoor_is_removed(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-gates-nobackdoor-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            receipts = root / "receipts"
            head = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            for forbidden_args in (
                ["--record-receipt", "fast_ci", "--commit", head, "--status", "PASS", "--evidence", "ok"],
                ["--record-receipt", "fast_ci"],
                ["--status", "PASS"],
                ["--evidence", "fake"],
                ["--host", "fakehost"],
            ):
                res = self._run_gates(repo, receipts, forbidden_args, check=False)
                self.assertNotEqual(res.returncode, 0, f"removed CLI flag {forbidden_args} must fail!")
                self.assertIn("unrecognized arguments", res.stderr)

            # Text verify failure output must NOT advertise manual `--record-receipt` hints
            fail_txt = self._run_gates(repo, receipts, ["--head", head, "--verify-receipts"], check=False)
            self.assertEqual(fail_txt.returncode, 1)
            self.assertNotIn("compute-required-gates.py --record-receipt", fail_txt.stdout + fail_txt.stderr)

    def test_blast_radius_matrix_across_domains_and_tags(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-gates-matrix-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            receipts = root / "receipts"
            base = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            def commit_files(files: list[str], msg: str) -> str:
                for rel in files:
                    p = repo / rel
                    p.parent.mkdir(parents=True, exist_ok=True)
                    p.write_text(f"// {msg}\n", encoding="utf-8")
                    _run(["git", "add", rel], cwd=repo)
                _run(["git", "commit", "-q", "-m", msg], cwd=repo)
                return _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            # 1. Docs-only change without tag -> only fast_ci (no local_real_upgrade_canary)
            c_docs = commit_files(["docs/GUIDE.md"], "docs: update guide")
            r_docs_notag = json.loads(
                self._run_gates(repo, receipts, ["--base", base, "--head", c_docs, "--json"]).stdout
            )
            self.assertEqual(r_docs_notag["required_gates"], ["fast_ci"])

            # Docs-only change with patch tag v4.5.2 -> requires local_real_upgrade_canary with --tag
            r_docs_patch = json.loads(
                self._run_gates(repo, receipts, ["--base", base, "--head", c_docs, "--tag", "v4.5.2", "--json"]).stdout
            )
            self.assertEqual(r_docs_patch["required_gates"], ["fast_ci", "local_real_upgrade_canary"])
            self.assertEqual(r_docs_patch["required_gcp_stages"], [])
            self.assertEqual(r_docs_patch["recommended_gcp_skip_flags"], [])
            self.assertEqual(
                r_docs_patch["gate_commands"]["local_real_upgrade_canary"],
                "verify-local-upgrade-canary --with-live-25600 --tag v4.5.2",
            )

            # Same docs-only change on v4.6.0 has NO .0 tail special-case: gcp_arm64_heavy is NOT required!
            r_docs_zero = json.loads(
                self._run_gates(repo, receipts, ["--base", base, "--head", c_docs, "--tag", "v4.6.0", "--json"]).stdout
            )
            self.assertEqual(
                r_docs_zero["required_gates"],
                ["fast_ci", "local_real_upgrade_canary"],
            )
            self.assertEqual(r_docs_zero["required_gcp_stages"], [])
            self.assertEqual(r_docs_zero["recommended_gcp_skip_flags"], [])

            # 1b. buildinfo-only change on v4.6.0 -> go_race + canary, NO gcp_arm64_heavy (excluded from soak/docker)
            c_bi = commit_files(["internal/buildinfo/buildinfo.go"], "chore: bump version")
            r_bi = json.loads(
                self._run_gates(repo, receipts, ["--base", c_docs, "--head", c_bi, "--tag", "v4.6.0", "--json"]).stdout
            )
            self.assertEqual(r_bi["required_gates"], ["fast_ci", "go_race", "local_real_upgrade_canary"])
            self.assertEqual(r_bi["required_gcp_stages"], [])

            # 2. Fuzz-covered Go package (internal/natsort) -> go_race + gcp_arm64_heavy (5 dependent go-fuzz:* + soak + docker; excludes go-fuzz:cjk)
            c_go = commit_files(["internal/natsort/sort.go"], "fix: natsort")
            r_go = json.loads(
                self._run_gates(repo, receipts, ["--base", c_bi, "--head", c_go, "--tag", "v4.5.2", "--json"]).stdout
            )
            self.assertEqual(
                r_go["required_gates"],
                ["fast_ci", "go_race", "gcp_arm64_heavy", "local_real_upgrade_canary"],
            )
            self.assertEqual(
                r_go["required_gcp_stages"],
                [
                    "go-fuzz:archive",
                    "go-fuzz:extmeta",
                    "go-fuzz:natsort",
                    "go-fuzz:kobo",
                    "go-fuzz:cd2watch",
                    "soak",
                    "docker",
                ],
            )
            self.assertEqual(
                r_go["recommended_gcp_skip_flags"],
                [
                    "--go-fuzz-packages",
                    "archive,extmeta,natsort,kobo,cd2watch",
                    "--skip-cpp-fuzz",
                    "--skip-resource-matrix",
                    "--skip-apk",
                ],
            )

            # 3. internal/database production code -> go-fuzz:kobo + soak + resource-matrix + docker
            c_db = commit_files(["internal/database/store.go"], "fix: db tx")
            r_db = json.loads(
                self._run_gates(repo, receipts, ["--base", c_go, "--head", c_db, "--tag", "v4.5.2", "--json"]).stdout
            )
            self.assertEqual(
                r_db["required_gates"],
                ["fast_ci", "go_race", "gcp_arm64_heavy", "local_real_upgrade_canary"],
            )
            self.assertEqual(r_db["required_gcp_stages"], ["go-fuzz:kobo", "soak", "resource-matrix", "docker"])
            self.assertEqual(
                r_db["recommended_gcp_skip_flags"],
                ["--go-fuzz-packages", "kobo", "--skip-cpp-fuzz", "--skip-apk"],
            )
            self.assertEqual(
                r_db["gate_commands"]["gcp_arm64_heavy"],
                "run-release-heavy-verify.sh --go-fuzz-packages kobo --skip-cpp-fuzz --skip-apk",
            )

            # 3b. internal/bangumi/** -> go-fuzz:extmeta + soak + resource-matrix + docker
            c_bgm = commit_files(["internal/bangumi/archive_index.go"], "fix: bangumi archive index")
            r_bgm = json.loads(
                self._run_gates(repo, receipts, ["--base", c_db, "--head", c_bgm, "--tag", "v4.5.2", "--json"]).stdout
            )
            self.assertEqual(
                r_bgm["required_gates"],
                ["fast_ci", "go_race", "gcp_arm64_heavy", "local_real_upgrade_canary"],
            )
            self.assertEqual(r_bgm["required_gcp_stages"], ["go-fuzz:extmeta", "soak", "resource-matrix", "docker"])

            # 3c. Non-fuzz internal package (internal/scanner) -> soak + docker only (skips all go-fuzz & resource-matrix)
            c_scan = commit_files(["internal/scanner/manager.go"], "fix: scanner")
            r_scan = json.loads(
                self._run_gates(repo, receipts, ["--base", c_bgm, "--head", c_scan, "--tag", "v4.5.2", "--json"]).stdout
            )
            self.assertEqual(r_scan["required_gcp_stages"], ["soak", "docker"])
            self.assertEqual(
                r_scan["recommended_gcp_skip_flags"],
                ["--skip-go-fuzz", "--skip-cpp-fuzz", "--skip-resource-matrix", "--skip-apk"],
            )
            self.assertEqual(
                r_scan["gate_commands"]["gcp_arm64_heavy"],
                "run-release-heavy-verify.sh --skip-go-fuzz --skip-cpp-fuzz --skip-resource-matrix --skip-apk",
            )

            # 4. Bubble JNI + WASM + host changes -> cpp_fuzz_60s, web_e2e_dual, real_bubble_5a, android_kvm_smoke, gcp_arm64_heavy (cpp-fuzz, apk), canary
            c_bubble = commit_files(
                [
                    "android/app/src/main/jni/bubble_detector_core.cpp",
                    "web/reader/host/NaturalBubbleStickerEngine.ts",
                    "web/reader/public/models/bubble_core.wasm",
                ],
                "feat: bubble core tweak",
            )
            r_bubble = json.loads(
                self._run_gates(repo, receipts, ["--base", c_scan, "--head", c_bubble, "--tag", "v4.5.2", "--json"]).stdout
            )
            self.assertEqual(
                r_bubble["required_gates"],
                [
                    "fast_ci",
                    "cpp_fuzz_60s",
                    "web_e2e_dual",
                    "real_bubble_5a",
                    "android_kvm_smoke",
                    "gcp_arm64_heavy",
                    "local_real_upgrade_canary",
                ],
            )
            self.assertEqual(r_bubble["required_gcp_stages"], ["cpp-fuzz", "apk"])

            # 5. Android reader overlay / NativeReaderActivity touches real_bubble_5a + android_kvm_smoke + gcp(apk)
            c_android_overlay = commit_files(
                ["android/app/src/main/java/io/github/xjogger/fakekomga115/NativeReaderActivity.kt"],
                "fix: reader overlay gesture",
            )
            r_overlay = json.loads(
                self._run_gates(repo, receipts, ["--base", c_bubble, "--head", c_android_overlay, "--tag", "v4.5.2", "--json"]).stdout
            )
            self.assertEqual(
                r_overlay["required_gates"],
                ["fast_ci", "real_bubble_5a", "android_kvm_smoke", "gcp_arm64_heavy", "local_real_upgrade_canary"],
            )
            self.assertEqual(r_overlay["required_gcp_stages"], ["apk"])

            # 6. Rename/move controlled file OUT of bubble directory -> MUST still trigger real_bubble_5a!
            _run(["git", "mv", "web/reader/host/NaturalBubbleStickerEngine.ts", "docs/archived_engine.md"], cwd=repo)
            _run(["git", "commit", "-q", "-m", "refactor: move engine out"], cwd=repo)
            c_mv = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            r_mv = json.loads(
                self._run_gates(repo, receipts, ["--base", c_android_overlay, "--head", c_mv, "--tag", "v4.5.2", "--json"]).stdout
            )
            self.assertIn("real_bubble_5a", r_mv["required_gates"], f"rename out of controlled dir missed gate: {r_mv}")

            # 7. Path rules (apply-host.py, build-bubble-wasm.sh, PagerViewer/WebtoonViewer/PageActions, case-insensitive *bubble*, root docker-compose*.yml)
            prev = c_mv
            for rel_path, expected_gate in (
                ("web/reader/apply-host.py", "real_bubble_5a"),
                ("scripts/build-bubble-wasm.sh", "real_bubble_5a"),
                ("android/app/src/main/java/io/github/xjogger/fakekomga115/reader/viewer/PagerViewer.kt", "real_bubble_5a"),
                ("android/app/src/main/java/io/github/xjogger/fakekomga115/reader/viewer/WebtoonViewer.kt", "real_bubble_5a"),
                ("android/app/src/main/java/io/github/xjogger/fakekomga115/reader/ui/PageActionsSheet.kt", "real_bubble_5a"),
                ("web/reader/host/custom_BUBBLE_helper.ts", "real_bubble_5a"),
                ("docker-compose.prod.yml", "gcp_arm64_heavy"),
            ):
                cur = commit_files([rel_path], f"chore: touch {rel_path}")
                res = json.loads(
                    self._run_gates(repo, receipts, ["--base", prev, "--head", cur, "--tag", "v4.5.2", "--json"]).stdout
                )
                self.assertIn(expected_gate, res["required_gates"], f"{rel_path} must trigger {expected_gate}: {res}")
                prev = cur

            # Nested non-root docker-compose.yml must NOT trigger root-only gcp_arm64_heavy rule
            c_sub_dc = commit_files(["docs/examples/docker-compose.yml"], "docs: example compose")
            r_sub_dc = json.loads(
                self._run_gates(repo, receipts, ["--base", prev, "--head", c_sub_dc, "--tag", "v4.5.2", "--json"]).stdout
            )
            self.assertNotIn("gcp_arm64_heavy", r_sub_dc["required_gates"])

    def test_dirty_worktree_and_partial_flags_cannot_forge_head_receipts(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-gates-forge-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            receipts = root / "receipts"
            (repo / "scripts" / "lib").mkdir(parents=True, exist_ok=True)
            shutil.copy2(SCRIPTS_DIR / "go-test-race.sh", repo / "scripts" / "go-test-race.sh")
            shutil.copy2(SCRIPTS_DIR / "verify-real-bubble-suite.sh", repo / "scripts" / "verify-real-bubble-suite.sh")
            shutil.copy2(GATES_TOOL, repo / "scripts" / "compute-required-gates.py")
            shutil.copy2(ATTEST_TOOL, repo / "scripts" / "lib" / "gate_attestation.py")
            os.chmod(repo / "scripts" / "go-test-race.sh", 0o755)
            os.chmod(repo / "scripts" / "verify-real-bubble-suite.sh", 0o755)

            (repo / "go.mod").write_text("module example.com/forgeguard\n\ngo 1.22\n", encoding="utf-8")
            (repo / "pkg_test.go").write_text(
                'package forgeguard\nimport "testing"\nfunc TestOk(t *testing.T) {}\n',
                encoding="utf-8",
            )
            (repo / "subpkg").mkdir()
            (repo / "subpkg" / "sub_test.go").write_text(
                'package subpkg\nimport "testing"\nfunc TestSub(t *testing.T) {}\n',
                encoding="utf-8",
            )
            _run(["git", "add", "."], cwd=repo)
            _run(["git", "commit", "-q", "-m", "chore: minimal 2-pkg go repo"], cwd=repo)
            head_sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            env = _git_env({"MA_GATE_RECEIPTS_DIR": str(receipts)})

            # 1a. go-test-race.sh on dirty worktree (untracked .go file) MUST refuse MA_RECORD_GATE_RECEIPT=1 & --record-receipt
            (repo / "untracked_stub.go").write_text("package forgeguard\n", encoding="utf-8")
            forced_dirty = _run(
                ["bash", "scripts/go-test-race.sh"],
                cwd=repo,
                env=dict(env, MA_RECORD_GATE_RECEIPT="1"),
                check=False,
            )
            self.assertNotEqual(forced_dirty.returncode, 0, "MA_RECORD_GATE_RECEIPT=1 must reject dirty/untracked worktree")
            self.assertFalse((receipts / f"{head_sha}.json").exists())

            forced_flag_dirty = _run(
                ["bash", "scripts/go-test-race.sh", "--record-receipt"],
                cwd=repo,
                env=env,
                check=False,
            )
            self.assertNotEqual(forced_flag_dirty.returncode, 0, "--record-receipt must reject dirty/untracked worktree")
            self.assertFalse((receipts / f"{head_sha}.json").exists())

            # Default dev run on dirty worktree passes tests cleanly without writing a forged receipt
            dev_dirty = _run(["bash", "scripts/go-test-race.sh"], cwd=repo, env=env, check=False)
            self.assertEqual(dev_dirty.returncode, 0, dev_dirty.stderr)
            self.assertFalse((receipts / f"{head_sha}.json").exists())

            # 1b. Clean worktree partial package run MUST NOT record receipt, and --record-receipt MUST fail!
            (repo / "untracked_stub.go").unlink()
            partial_forced = _run(
                ["bash", "scripts/go-test-race.sh", "--record-receipt", "./subpkg"],
                cwd=repo,
                env=env,
                check=False,
            )
            self.assertNotEqual(partial_forced.returncode, 0, "partial package filter must refuse --record-receipt")
            self.assertFalse((receipts / f"{head_sha}.json").exists())

            partial_plain = _run(["bash", "scripts/go-test-race.sh", "./subpkg"], cwd=repo, env=env, check=False)
            self.assertEqual(partial_plain.returncode, 0, partial_plain.stderr)
            self.assertFalse((receipts / f"{head_sha}.json").exists(), "partial package run must never write go_race receipt")

            # 1c. Clean worktree full run with --record-receipt writes valid Schema v2 HMAC go_race receipt
            clean_run = _run(["bash", "scripts/go-test-race.sh", "--record-receipt"], cwd=repo, env=env, check=False)
            self.assertEqual(clean_run.returncode, 0, clean_run.stderr)
            rfile = receipts / f"{head_sha}.json"
            self.assertTrue(rfile.is_file())
            data = json.loads(rfile.read_text(encoding="utf-8"))
            self.assertEqual(data["schema_version"], 2)
            self.assertTrue(data["gates"]["go_race"]["metrics"]["full_suite"])
            self.assertEqual(data["gates"]["go_race"]["metrics"]["packages_passed"], 2)
            self.assertEqual(data["gates"]["go_race"]["dirty_worktree"], False)
            self.assertEqual(len(data["gates"]["go_race"]["hmac_sha256"]), 64)

            ok, passed, missing, failed, reasons, _ = gate_attestation.verify_receipts(
                receipts, head_sha, ["go_race"], repo=repo
            )
            self.assertTrue(ok, f"expected valid go_race receipt, got failed={failed} reasons={reasons}")
            self.assertEqual(passed, ["go_race"])

            # 2. verify-real-bubble-suite.sh --record-receipt rejects partial flags and dirty worktree upfront
            for bad_args in (
                ["--browser", "chromium", "--with-android", "--record-receipt"],
                ["--browser", "both", "--record-receipt"],
                ["--browser", "both", "--with-android", "--skip-conflicts", "--record-receipt"],
                ["--browser", "both", "--with-android", "--max-cases", "2", "--record-receipt"],
                ["--browser", "both", "--with-android", "--no-ratchet", "--record-receipt"],
                ["--browser", "both", "--with-android", "--init-ratchet-baseline", "--record-receipt"],
            ):
                proc = _run(["bash", "scripts/verify-real-bubble-suite.sh", *bad_args], cwd=repo, env=env, check=False)
                self.assertNotEqual(proc.returncode, 0, f"partial flags {bad_args} must refuse --record-receipt")
                self.assertIn("Refusing --record-receipt", proc.stderr)

            # Full flags on dirty worktree (untracked file) must also be rejected!
            (repo / "dirty_untracked.txt").write_text("dirty\n", encoding="utf-8")
            dirty_5a = _run(
                ["bash", "scripts/verify-real-bubble-suite.sh", "--browser", "both", "--with-android", "--record-receipt"],
                cwd=repo,
                env=env,
                check=False,
            )
            self.assertNotEqual(dirty_5a.returncode, 0, "dirty worktree must refuse --record-receipt")
            self.assertIn("Refusing --record-receipt", dirty_5a.stderr)

    def test_receipt_record_verify_permissions_and_sha_invalidation(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-gates-rcpt-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            receipts = root / "receipts"
            base = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            (repo / "internal" / "natsort").mkdir(parents=True)
            (repo / "internal" / "natsort" / "a.go").write_text("package natsort\n", encoding="utf-8")
            _run(["git", "add", "internal/natsort/a.go"], cwd=repo)
            _run(["git", "commit", "-q", "-m", "feat: add sort"], cwd=repo)
            sha1 = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            self.assertEqual(len(sha1), 40)

            # Missing receipts -> verify returns 1
            fail_miss = self._run_gates(
                repo, receipts, ["--base", base, "--head", sha1, "--verify-receipts", "--json"], check=False
            )
            self.assertEqual(fail_miss.returncode, 1)
            self.assertEqual(json.loads(fail_miss.stdout)["missing_gates"], ["fast_ci", "go_race"])

            # Record fast_ci=PASS, go_race=FAIL via gate_attestation -> still fails
            gate_attestation.record_attested_receipt(
                repo,
                "fast_ci",
                "PASS",
                _valid_fast_ci_metrics(),
                commit=sha1[:10],
                runner="scripts/verify-fast-ci.sh",
                evidence="ok",
                receipts_dir=receipts,
            )
            gate_attestation.record_attested_receipt(
                repo,
                "go_race",
                "FAIL",
                _valid_go_race_metrics(packages_passed=1, packages_failed=1),
                commit="HEAD",
                runner="scripts/go-test-race.sh",
                evidence="race",
                receipts_dir=receipts,
            )
            fail_bad = self._run_gates(
                repo, receipts, ["--base", base, "--head", sha1, "--verify-receipts", "--json"], check=False
            )
            self.assertEqual(fail_bad.returncode, 1)
            self.assertEqual(json.loads(fail_bad.stdout)["failed_gates"], ["go_race"])

            # Update go_race=PASS -> verifies cleanly & key/receipt file modes are 0600 (dir 0700)
            gate_attestation.record_attested_receipt(
                repo,
                "go_race",
                "PASS",
                _valid_go_race_metrics(packages_passed=1),
                commit=sha1,
                runner="scripts/go-test-race.sh",
                evidence="all green",
                receipts_dir=receipts,
            )
            ok_res = self._run_gates(
                repo, receipts, ["--base", base, "--head", sha1, "--verify-receipts", "--json"], check=False
            )
            self.assertEqual(ok_res.returncode, 0, ok_res.stderr + ok_res.stdout)
            rfile = receipts / f"{sha1}.json"
            kfile = receipts / ".attest.key"
            self.assertTrue(rfile.is_file())
            self.assertTrue(kfile.is_file())
            self.assertEqual(stat.S_IMODE(receipts.stat().st_mode), 0o700)
            self.assertEqual(stat.S_IMODE(rfile.stat().st_mode), 0o600)
            self.assertEqual(stat.S_IMODE(kfile.stat().st_mode), 0o600)
            self.assertEqual(len(kfile.read_text(encoding="utf-8").strip()), 64)

            # Edit 1 line -> new commit SHA -> previous SHA receipt MUST immediately be invalid!
            (repo / "internal" / "natsort" / "a.go").write_text("package natsort // 1 line edit\n", encoding="utf-8")
            _run(["git", "add", "internal/natsort/a.go"], cwd=repo)
            _run(["git", "commit", "-q", "-m", "chore: 1-line tweak"], cwd=repo)
            sha2 = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            self.assertNotEqual(sha1, sha2)

            invalidated = self._run_gates(
                repo, receipts, ["--base", base, "--head", sha2, "--verify-receipts", "--json"], check=False
            )
            self.assertEqual(invalidated.returncode, 1)
            self.assertEqual(json.loads(invalidated.stdout)["missing_gates"], ["fast_ci", "go_race"])

    def test_gate_commands_point_to_authoritative_runners(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-gates-cmds-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            receipts = root / "receipts"
            base = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            for rel in (
                "internal/bangumi/archive_index.go",
                "android/app/src/main/jni/bubble_detector_core.cpp",
                "web/reader/host/sample.ts",
                "android/app/src/main/Sample.kt",
            ):
                target = repo / rel
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_text("// test\n", encoding="utf-8")
            _run(["git", "add", "."], cwd=repo)
            _run(["git", "commit", "-q", "-m", "chore: touch all domains"], cwd=repo)
            head = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            out = json.loads(
                self._run_gates(repo, receipts, ["--base", base, "--head", head, "--tag", "v4.5.3", "--json"]).stdout
            )
            self.assertEqual(len(out["required_gates"]), 8)
            cmds = out["gate_commands"]
            self.assertIn("scripts/verify-fast-ci.sh", cmds["fast_ci"])
            self.assertIn("scripts/go-test-race.sh --record-receipt", cmds["go_race"])
            self.assertIn("scripts/heavy-verify/run-all.sh", cmds["cpp_fuzz_60s"])
            self.assertIn("scripts/verify-web-e2e-dual.sh --record-receipt", cmds["web_e2e_dual"])
            self.assertIn(
                "scripts/verify-real-bubble-suite.sh --browser both --with-android --require-corpus --record-receipt",
                cmds["real_bubble_5a"],
            )
            self.assertIn("scripts/verify-android-kvm-matrix.sh --slot all --record-receipt", cmds["android_kvm_smoke"])
            self.assertIn("run-release-heavy-verify.sh", cmds["gcp_arm64_heavy"])
            self.assertEqual(
                cmds["local_real_upgrade_canary"],
                "verify-local-upgrade-canary --with-live-25600 --tag v4.5.3",
            )

            # Authoritative runner scripts exist and are executable
            for runner_name in (
                "verify-fast-ci.sh",
                "verify-web-e2e-dual.sh",
                "verify-android-kvm-matrix.sh",
                "go-test-race.sh",
                "verify-real-bubble-suite.sh",
            ):
                p = SCRIPTS_DIR / runner_name
                self.assertTrue(p.is_file(), f"missing runner script {p}")
                self.assertNotEqual(p.stat().st_mode & 0o111, 0, f"{p} must be executable")

    def test_tests_contracts_triggers_go_race_and_blocks_inheritance(self) -> None:
        spec = importlib.util.spec_from_file_location("compute_required_gates_mod", GATES_TOOL)
        assert spec is not None and spec.loader is not None
        mod = importlib.util.module_from_spec(spec)
        sys.modules["compute_required_gates_mod"] = mod
        spec.loader.exec_module(mod)

        # 1. Direct compute_required_gates check on cross-repo contract manifests and golden fixtures
        self.assertIn("tests/contracts/eink_offload/**", gate_attestation.GATE_PATH_RULES["go_race"])
        self.assertIn("tests/contracts/eink_offload/**", gate_attestation.GCP_STAGE_PATH_RULES["docker"]["include"])
        for rel in (
            "tests/contracts/feedback/schema_manifest.json",
            "tests/contracts/feedback/diagnostics_bundle_meta.golden.json",
            "tests/contracts/eink_offload/schema_manifest.json",
            "tests/contracts/eink_offload/auth_status_capabilities.golden.json",
            "tests/contracts/eink_offload/offload_fallback_headers.golden.json",
            "tests/contracts/eink_offload/offload_presets_and_query.golden.json",
        ):
            required, reasons = mod.compute_required_gates([rel])
            self.assertEqual(required, ["fast_ci", "go_race"], f"{rel} must trigger fast_ci + go_race: {required}")
            self.assertEqual(reasons["go_race"], [rel])

        for rel in (
            "tests/contracts/eink_offload/schema_manifest.json",
            "tests/contracts/eink_offload/auth_status_capabilities.golden.json",
        ):
            req_rel, reasons_rel = mod.compute_required_gates([rel], include_release_gates=True)
            self.assertEqual(
                req_rel,
                ["fast_ci", "go_race", "gcp_arm64_heavy", "local_real_upgrade_canary"],
                f"{rel} release gates mismatch: {req_rel}",
            )
            self.assertEqual(reasons_rel["go_race"], [rel])
            gcp_stages, gcp_reasons = gate_attestation.compute_required_gcp_stages([rel])
            self.assertEqual(gcp_stages, ["docker"], f"{rel} must route docker stage: {gcp_stages} ({gcp_reasons})")
            self.assertEqual(gcp_reasons["docker"], [rel])

        # 2. Ancestor inheritance MUST NOT reuse parent go_race PASS when child edits tests/contracts/**
        with tempfile.TemporaryDirectory(prefix="ma-gates-contracts-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            receipts = root / "receipts"
            base_sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            go_file = repo / "internal" / "feedback" / "service.go"
            go_file.parent.mkdir(parents=True, exist_ok=True)
            go_file.write_text("package feedback\n", encoding="utf-8")
            _run(["git", "add", "."], cwd=repo)
            _run(["git", "commit", "-q", "-m", "feat: feedback seed"], cwd=repo)
            anc_sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            gate_attestation.record_attested_receipt(
                repo,
                "go_race",
                "PASS",
                _valid_go_race_metrics(packages_passed=1),
                commit=anc_sha,
                runner="scripts/go-test-race.sh",
                receipts_dir=receipts,
            )

            contract_file = repo / "tests" / "contracts" / "feedback" / "schema_manifest.json"
            contract_file.parent.mkdir(parents=True, exist_ok=True)
            contract_file.write_text('{"schemaVersion":"1.0"}\n', encoding="utf-8")
            _run(["git", "add", "."], cwd=repo)
            _run(["git", "commit", "-q", "-m", "test: edit contract manifest"], cwd=repo)
            head_sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            cli_out = json.loads(
                self._run_gates(repo, receipts, ["--base", anc_sha, "--head", head_sha, "--json"]).stdout
            )
            self.assertEqual(cli_out["required_gates"], ["fast_ci", "go_race"])
            self.assertEqual(
                cli_out["gate_reasons"]["go_race"],
                ["tests/contracts/feedback/schema_manifest.json"],
            )

            vr = gate_attestation.verify_receipts_with_details(
                receipts,
                head_sha,
                ["go_race"],
                repo=repo,
                base_ref=base_sha,
            )
            self.assertFalse(vr["verified"], "editing tests/contracts/** must invalidate ancestor go_race receipt")
            self.assertEqual(vr["missing_gates"], ["go_race"])
            self.assertEqual(vr["inherited_gates"], {})

            # 3. Ancestor inheritance MUST NOT reuse parent go_race or docker stage when child edits tests/contracts/eink_offload/**
            gate_attestation.record_attested_receipt(
                repo,
                "go_race",
                "PASS",
                _valid_go_race_metrics(packages_passed=1),
                commit=head_sha,
                runner="scripts/go-test-race.sh",
                receipts_dir=receipts,
            )
            eink_contract = repo / "tests" / "contracts" / "eink_offload" / "schema_manifest.json"
            eink_contract.parent.mkdir(parents=True, exist_ok=True)
            eink_contract.write_text('{"schemaVersion":"1.2"}\n', encoding="utf-8")
            _run(["git", "add", "."], cwd=repo)
            _run(["git", "commit", "-q", "-m", "test: edit eink_offload contract manifest"], cwd=repo)
            eink_head = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            eink_cli = json.loads(
                self._run_gates(
                    repo,
                    receipts,
                    ["--base", head_sha, "--head", eink_head, "--include-release-gates", "--json"],
                ).stdout
            )
            self.assertEqual(
                eink_cli["required_gates"],
                ["fast_ci", "go_race", "gcp_arm64_heavy", "local_real_upgrade_canary"],
            )
            self.assertEqual(
                eink_cli["gate_reasons"]["go_race"],
                ["tests/contracts/eink_offload/schema_manifest.json"],
            )
            self.assertEqual(eink_cli["required_gcp_stages"], ["docker"])

            vr_eink = gate_attestation.verify_receipts_with_details(
                receipts,
                eink_head,
                ["go_race"],
                repo=repo,
                base_ref=base_sha,
            )
            self.assertFalse(
                vr_eink["verified"],
                "editing tests/contracts/eink_offload/** must invalidate ancestor go_race receipt",
            )
            self.assertEqual(vr_eink["missing_gates"], ["go_race"])
            self.assertEqual(vr_eink["inherited_gates"], {})


class SchemaV2AttestationAndNegativeGatesTests(unittest.TestCase):
    def _run_gates(
        self,
        repo: Path,
        receipts_dir: Path,
        extra_args: list[str],
        *,
        env_extra: dict[str, str] | None = None,
    ) -> subprocess.CompletedProcess[str]:
        return _run(
            [
                sys.executable,
                str(GATES_TOOL),
                "--repo",
                str(repo),
                "--receipts-dir",
                str(receipts_dir),
                *extra_args,
            ],
            cwd=repo,
            env=_git_env(env_extra),
            check=False,
        )

    def test_negative_hmac_tamper_metric_tamper_tree_mismatch_and_legacy_v1_rejected(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-gates-tamper-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            receipts = root / "receipts"
            sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            rfile, _ = gate_attestation.record_attested_receipt(
                repo,
                "fast_ci",
                "PASS",
                _valid_fast_ci_metrics(),
                commit=sha,
                runner="scripts/verify-fast-ci.sh",
                receipts_dir=receipts,
            )
            orig_data = json.loads(rfile.read_text(encoding="utf-8"))

            # Baseline valid
            res_ok = self._run_gates(repo, receipts, ["--head", sha, "--verify-receipts", "--json"])
            self.assertEqual(res_ok.returncode, 0, res_ok.stdout + res_ok.stderr)

            # 1. Flip 1 hex char of hmac_sha256 -> REJECTED
            bad_hmac = json.loads(json.dumps(orig_data))
            sig = bad_hmac["gates"]["fast_ci"]["hmac_sha256"]
            bad_hmac["gates"]["fast_ci"]["hmac_sha256"] = ("0" if sig[0] != "0" else "1") + sig[1:]
            rfile.write_text(json.dumps(bad_hmac), encoding="utf-8")
            res = self._run_gates(repo, receipts, ["--head", sha, "--verify-receipts", "--json"])
            self.assertEqual(res.returncode, 1)
            payload = json.loads(res.stdout)
            self.assertEqual(payload["failed_gates"], ["fast_ci"])
            self.assertIn("hmac_sha256", payload["invalid_reasons"]["fast_ci"])

            # 2. Missing hmac_sha256 -> REJECTED
            no_hmac = json.loads(json.dumps(orig_data))
            del no_hmac["gates"]["fast_ci"]["hmac_sha256"]
            rfile.write_text(json.dumps(no_hmac), encoding="utf-8")
            res = self._run_gates(repo, receipts, ["--head", sha, "--verify-receipts", "--json"])
            self.assertEqual(res.returncode, 1)
            self.assertIn("missing hmac_sha256", json.loads(res.stdout)["invalid_reasons"]["fast_ci"])

            # 3. Mutate JSON metric without re-signing -> REJECTED by HMAC
            bad_metric = json.loads(json.dumps(orig_data))
            bad_metric["gates"]["fast_ci"]["metrics"]["docs_drift_checked"] = True
            rfile.write_text(json.dumps(bad_metric), encoding="utf-8")
            res = self._run_gates(repo, receipts, ["--head", sha, "--verify-receipts", "--json"])
            self.assertEqual(res.returncode, 1)
            self.assertIn("hmac_sha256", json.loads(res.stdout)["invalid_reasons"]["fast_ci"])

            # 4. Mutate tree_oid -> REJECTED
            bad_tree = json.loads(json.dumps(orig_data))
            bad_tree["tree_oid"] = "a" * 40
            rfile.write_text(json.dumps(bad_tree), encoding="utf-8")
            res = self._run_gates(repo, receipts, ["--head", sha, "--verify-receipts", "--json"])
            self.assertEqual(res.returncode, 1)
            self.assertIn("tree_oid", json.loads(res.stdout)["invalid_reasons"]["fast_ci"])

            # 5. Legacy schema_version: 1 receipt -> REJECTED
            legacy_v1 = {
                "schema_version": 1,
                "commit_sha": sha,
                "gates": {
                    "fast_ci": {
                        "status": "PASS",
                        "recorded_at": "2026-12-17T00:00:00Z",
                        "evidence": "legacy",
                        "host": "old",
                    }
                },
            }
            rfile.write_text(json.dumps(legacy_v1), encoding="utf-8")
            res = self._run_gates(repo, receipts, ["--head", sha, "--verify-receipts", "--json"])
            self.assertEqual(res.returncode, 1)
            payload = json.loads(res.stdout)
            self.assertEqual(payload["failed_gates"], ["fast_ci"])
            self.assertIn("schema_version", payload["invalid_reasons"]["fast_ci"])

            # 6. dirty_worktree=True -> REJECTED
            dirty_entry = json.loads(json.dumps(orig_data))
            dirty_entry["gates"]["fast_ci"]["dirty_worktree"] = True
            rfile.write_text(json.dumps(dirty_entry), encoding="utf-8")
            res = self._run_gates(repo, receipts, ["--head", sha, "--verify-receipts", "--json"])
            self.assertEqual(res.returncode, 1)
            self.assertIn("dirty_worktree", json.loads(res.stdout)["invalid_reasons"]["fast_ci"])

    def test_negative_partial_11_package_go_race_and_remote_attestation(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-gates-gorace-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            receipts = root / "receipts"
            base = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            (repo / "internal" / "natsort").mkdir(parents=True)
            (repo / "internal" / "natsort" / "cmp.go").write_text("package natsort\n", encoding="utf-8")
            _run(["git", "add", "."], cwd=repo)
            _run(["git", "commit", "-q", "-m", "feat: natsort"], cwd=repo)
            sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            tree_oid = _run(["git", "rev-parse", f"{sha}^{{tree}}"], cwd=repo).stdout.strip()

            gate_attestation.record_attested_receipt(
                repo, "fast_ci", "PASS", _valid_fast_ci_metrics(), commit=sha, runner="scripts/verify-fast-ci.sh", receipts_dir=receipts
            )

            # Valid HMAC but partial 11 packages when repo has 33 packages -> REJECTED!
            gate_attestation.record_attested_receipt(
                repo, "go_race", "PASS", _valid_go_race_metrics(packages_passed=11), commit=sha, runner="scripts/go-test-race.sh", receipts_dir=receipts
            )
            res_11 = self._run_gates(
                repo,
                receipts,
                ["--base", base, "--head", sha, "--verify-receipts", "--json"],
                env_extra={"MA_GATE_GO_PACKAGE_COUNT": "33"},
            )
            self.assertEqual(res_11.returncode, 1)
            p11 = json.loads(res_11.stdout)
            self.assertEqual(p11["failed_gates"], ["go_race"])
            self.assertIn("33", p11["invalid_reasons"]["go_race"])

            # full_suite=False even with 33 packages -> REJECTED!
            gate_attestation.record_attested_receipt(
                repo, "go_race", "PASS", _valid_go_race_metrics(packages_passed=33, full_suite=False), commit=sha, runner="scripts/go-test-race.sh", receipts_dir=receipts
            )
            res_nofull = self._run_gates(
                repo,
                receipts,
                ["--base", base, "--head", sha, "--verify-receipts", "--json"],
                env_extra={"MA_GATE_GO_PACKAGE_COUNT": "33"},
            )
            self.assertEqual(res_nofull.returncode, 1)
            self.assertIn("full_suite", json.loads(res_nofull.stdout)["invalid_reasons"]["go_race"])

            # Full 33 packages -> PASS!
            gate_attestation.record_attested_receipt(
                repo, "go_race", "PASS", _valid_go_race_metrics(packages_passed=33), commit=sha, runner="scripts/go-test-race.sh", receipts_dir=receipts
            )
            res_ok = self._run_gates(
                repo,
                receipts,
                ["--base", base, "--head", sha, "--verify-receipts", "--json"],
                env_extra={"MA_GATE_GO_PACKAGE_COUNT": "33"},
            )
            self.assertEqual(res_ok.returncode, 0, res_ok.stdout + res_ok.stderr)

            # Remote attestation check: dirty local repo still refuses local signing,
            # accepts remote signing ONLY when remote_tree_oid matches local commit^{tree} & remote_dirty=False.
            (repo / "local_untracked.txt").write_text("dirty\n", encoding="utf-8")
            with self.assertRaises(gate_attestation.AttestationError):
                gate_attestation.record_attested_receipt(
                    repo, "fast_ci", "PASS", _valid_fast_ci_metrics(), commit=sha, receipts_dir=receipts
                )
            with self.assertRaises(gate_attestation.AttestationError):
                gate_attestation.record_attested_receipt(
                    repo, "fast_ci", "PASS", _valid_fast_ci_metrics(), commit=sha, receipts_dir=receipts,
                    remote_tree_oid="f" * 40,
                )
            with self.assertRaises(gate_attestation.AttestationError):
                gate_attestation.record_attested_receipt(
                    repo, "fast_ci", "PASS", _valid_fast_ci_metrics(), commit=sha, receipts_dir=receipts,
                    remote_tree_oid=tree_oid, remote_dirty_worktree=True,
                )
            gate_attestation.record_attested_receipt(
                repo, "fast_ci", "PASS", _valid_fast_ci_metrics(), commit=sha, receipts_dir=receipts,
                remote_tree_oid=tree_oid, remote_dirty_worktree=False,
            )

    def test_negative_metrics_for_fast_ci_cpp_fuzz_web_e2e_real_bubble_and_android_slots(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-gates-metrics-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            receipts = root / "receipts"
            sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            # fast_ci negative
            gate_attestation.record_attested_receipt(
                repo, "fast_ci", "PASS", _valid_fast_ci_metrics(privacy_violations=1), commit=sha, receipts_dir=receipts
            )
            ok, _, _, failed, reasons, _ = gate_attestation.verify_receipts(receipts, sha, ["fast_ci"], repo=repo)
            self.assertFalse(ok)
            self.assertEqual(failed, ["fast_ci"])
            self.assertIn("privacy_violations", reasons["fast_ci"])

            # Real repo (.golangci.yml present): fast_ci receipt MUST fail-closed if golangci_lint_checked != True
            # or ui_tsc_checked != True (when tsconfig.ui.json or ui_tsc_checked is present).
            real_repo = _init_temp_repo(root / "real-repo-case")
            (real_repo / ".golangci.yml").write_text("version: '2'\n", encoding="utf-8")
            (real_repo / "tsconfig.ui.json").write_text("{}\n", encoding="utf-8")
            _run(["git", "add", "."], cwd=real_repo)
            _run(["git", "commit", "-q", "-m", "chore: add golangci and tsconfig"], cwd=real_repo)
            real_sha = _run(["git", "rev-parse", "HEAD"], cwd=real_repo).stdout.strip()
            real_receipts = root / "real-receipts"

            for bad_label, bad_overrides, expected_key in (
                ("missing_golangci", {}, "golangci_lint_checked"),
                ("false_golangci", {"golangci_lint_checked": False, "ui_tsc_checked": True}, "golangci_lint_checked"),
                ("false_ui_tsc", {"golangci_lint_checked": True, "ui_tsc_checked": False}, "ui_tsc_checked"),
            ):
                gate_attestation.record_attested_receipt(
                    real_repo,
                    "fast_ci",
                    "PASS",
                    _valid_fast_ci_metrics(**bad_overrides),
                    commit=real_sha,
                    receipts_dir=real_receipts,
                )
                ok, _, _, failed, reasons, _ = gate_attestation.verify_receipts(
                    real_receipts, real_sha, ["fast_ci"], repo=real_repo
                )
                self.assertFalse(ok, f"expected real repo reject for {bad_label}")
                self.assertEqual(failed, ["fast_ci"])
                self.assertIn(expected_key, reasons["fast_ci"])

            gate_attestation.record_attested_receipt(
                real_repo,
                "fast_ci",
                "PASS",
                _valid_fast_ci_metrics(golangci_lint_checked=True, ui_tsc_checked=True),
                commit=real_sha,
                receipts_dir=real_receipts,
            )
            ok, _, _, failed, reasons, _ = gate_attestation.verify_receipts(
                real_receipts, real_sha, ["fast_ci"], repo=real_repo
            )
            self.assertTrue(ok, f"expected real repo fast_ci PASS with golangci_lint_checked & ui_tsc_checked: {reasons}")

            # cpp_fuzz_60s negative & positive
            for bad_m in (
                {"fuzz_targets_passed": 1, "min_fuzz_seconds": 60, "crashes": 0},
                {"fuzz_targets_passed": 2, "min_fuzz_seconds": 59, "crashes": 0},
                {"fuzz_targets_passed": 2, "min_fuzz_seconds": 60, "crashes": 1},
            ):
                gate_attestation.record_attested_receipt(repo, "cpp_fuzz_60s", "PASS", bad_m, commit=sha, receipts_dir=receipts)
                ok, _, _, failed, _, _ = gate_attestation.verify_receipts(receipts, sha, ["cpp_fuzz_60s"], repo=repo)
                self.assertFalse(ok, f"expected cpp_fuzz_60s reject for {bad_m}")
            gate_attestation.record_attested_receipt(
                repo, "cpp_fuzz_60s", "PASS", {"fuzz_targets_passed": 2, "min_fuzz_seconds": 60, "crashes": 0},
                commit=sha, receipts_dir=receipts,
            )
            ok, _, _, _, _, _ = gate_attestation.verify_receipts(receipts, sha, ["cpp_fuzz_60s"], repo=repo)
            self.assertTrue(ok)

            # web_e2e_dual negative & positive
            for bad_m in (
                {"browsers": ["chromium"], "suites_passed": 10, "suites_failed": 0},
                {"browsers": ["chromium", "webkit"], "suites_passed": 8, "suites_failed": 0},
                {"browsers": ["chromium", "webkit"], "suites_passed": 10, "suites_failed": 1},
            ):
                gate_attestation.record_attested_receipt(repo, "web_e2e_dual", "PASS", bad_m, commit=sha, receipts_dir=receipts)
                ok, _, _, _, _, _ = gate_attestation.verify_receipts(receipts, sha, ["web_e2e_dual"], repo=repo)
                self.assertFalse(ok, f"expected web_e2e_dual reject for {bad_m}")
            gate_attestation.record_attested_receipt(
                repo, "web_e2e_dual", "PASS", {"browsers": ["webkit", "chromium"], "suites_passed": 10, "suites_failed": 0},
                commit=sha, receipts_dir=receipts,
            )
            ok, _, _, _, _, _ = gate_attestation.verify_receipts(receipts, sha, ["web_e2e_dual"], repo=repo)
            self.assertTrue(ok)

            # real_bubble_5a negative & positive (including PARTIAL vs PASS dual-stage visual audit requirements)
            base_rb_pass = _valid_real_bubble_pass_metrics()
            for bad_m in (
                _valid_real_bubble_pass_metrics(browsers=["chromium"]),
                _valid_real_bubble_pass_metrics(with_android=False),
                _valid_real_bubble_pass_metrics(zero_tolerance_violations=1),
                {"browsers": ["chromium", "webkit"], "with_android": True, "zero_tolerance_violations": 0},
                _valid_real_bubble_partial_metrics(),
                _valid_real_bubble_pass_metrics(contact_sheets=[], contact_sheets_total=0),
                _valid_real_bubble_pass_metrics(
                    contact_sheets=["web-chromium/contact_sheet_part1.png", "web-webkit/contact_sheet_part1.png"]
                ),
                _valid_real_bubble_pass_metrics(
                    contact_sheets=["android/android_emu_sheet.png", "web-webkit/contact_sheet_part1.png"]
                ),
                _valid_real_bubble_pass_metrics(
                    contact_sheets=["android/android_emu_sheet.png", "web-chromium/contact_sheet_part1.png"]
                ),
                _valid_real_bubble_pass_metrics(
                    contact_sheets=[
                        "android/",
                        "web-chromium/contact_sheet_part1.png",
                        "web-webkit/contact_sheet_part1.png",
                    ]
                ),
                _valid_real_bubble_pass_metrics(contact_sheets_total=2),
                _valid_real_bubble_pass_metrics(visual_audit_signed=False),
                _valid_real_bubble_pass_metrics(visual_audit_sheets_verified=2),
                _valid_real_bubble_pass_metrics(visual_audit_report_sha256="A" * 64),
                _valid_real_bubble_pass_metrics(visual_audit_report_sha256="deadbeef"),
                _valid_real_bubble_pass_metrics(visual_audit_stage="awaiting_visual_audit"),
            ):
                gate_attestation.record_attested_receipt(repo, "real_bubble_5a", "PASS", bad_m, commit=sha, receipts_dir=receipts)
                ok, _, _, _, _, _ = gate_attestation.verify_receipts(receipts, sha, ["real_bubble_5a"], repo=repo)
                self.assertFalse(ok, f"expected real_bubble_5a reject for {bad_m}")

            # PARTIAL status passes machine-only metric validation, yet verify_receipts MUST block PARTIAL!
            partial_m = _valid_real_bubble_partial_metrics()
            self.assertEqual(gate_attestation.validate_gate_metrics("real_bubble_5a", partial_m, status="PARTIAL"), [])
            self.assertTrue(
                gate_attestation.validate_gate_metrics(
                    "real_bubble_5a",
                    _valid_real_bubble_partial_metrics(contact_sheets=[], contact_sheets_total=0),
                    status="PARTIAL",
                )
            )
            for missing_prefix, incomplete_sheets in (
                ("android/", ["web-chromium/contact_sheet_part1.png", "web-webkit/contact_sheet_part1.png"]),
                ("web-chromium/", ["android/android_emu_sheet.png", "web-webkit/contact_sheet_part1.png"]),
                ("web-webkit/", ["android/android_emu_sheet.png", "web-chromium/contact_sheet_part1.png"]),
            ):
                prefix_errs = gate_attestation.validate_gate_metrics(
                    "real_bubble_5a",
                    _valid_real_bubble_partial_metrics(contact_sheets=incomplete_sheets),
                    status="PARTIAL",
                )
                self.assertTrue(
                    any(missing_prefix in e for e in prefix_errs),
                    f"expected missing prefix {missing_prefix!r} error, got {prefix_errs}",
                )
            gate_attestation.record_attested_receipt(repo, "real_bubble_5a", "PARTIAL", partial_m, commit=sha, receipts_dir=receipts)
            ok, _, _, failed, reasons, _ = gate_attestation.verify_receipts(receipts, sha, ["real_bubble_5a"], repo=repo)
            self.assertFalse(ok, "PARTIAL real_bubble_5a must never pass verify_receipts")
            self.assertEqual(failed, ["real_bubble_5a"])
            self.assertIn("--sign-visual-audit", reasons["real_bubble_5a"])
            self.assertIn("--out-dir <report_dir>", reasons["real_bubble_5a"])

            gate_attestation.record_attested_receipt(
                repo, "real_bubble_5a", "PASS", base_rb_pass, commit=sha, receipts_dir=receipts,
            )
            ok, _, _, _, reasons, _ = gate_attestation.verify_receipts(receipts, sha, ["real_bubble_5a"], repo=repo)
            self.assertTrue(ok, reasons)

            # android_kvm_smoke slot accumulation + anti-tamper on merge + sdk_int/flavor enforcement
            rpath, p1 = gate_attestation.merge_android_kvm_slot(
                repo, "api23:eink", passed=True, slot_metrics={"sdk_int": 23, "flavor": "eink"}, commit=sha, receipts_dir=receipts
            )
            self.assertEqual(p1["gates"]["android_kvm_smoke"]["status"], "PARTIAL")
            ok, _, _, failed, _, _ = gate_attestation.verify_receipts(receipts, sha, ["android_kvm_smoke"], repo=repo)
            self.assertFalse(ok)
            self.assertEqual(failed, ["android_kvm_smoke"])

            # Tamper JSON to sneak in api34:standard before next merge -> must be ignored!
            raw = json.loads(rpath.read_text(encoding="utf-8"))
            raw["gates"]["android_kvm_smoke"]["metrics"]["slots"] = ["api23:eink", "api34:standard"]
            rpath.write_text(json.dumps(raw), encoding="utf-8")
            _, p2 = gate_attestation.merge_android_kvm_slot(
                repo, "api34:eink", passed=True, slot_metrics={"sdk_int": 34, "flavor": "eink"}, commit=sha, receipts_dir=receipts
            )
            self.assertEqual(p2["gates"]["android_kvm_smoke"]["status"], "PARTIAL")
            self.assertEqual(p2["gates"]["android_kvm_smoke"]["metrics"]["slots"], ["api34:eink"])

            # Negative: spoof sdk_int=34 for api23:eink -> verify_receipts MUST reject!
            gate_attestation.merge_android_kvm_slot(
                repo, "api23:eink", passed=True, slot_metrics={"sdk_int": 34, "flavor": "eink"}, commit=sha, receipts_dir=receipts
            )
            gate_attestation.merge_android_kvm_slot(
                repo, "api34:standard", passed=True, slot_metrics={"sdk_int": 34, "flavor": "standard"}, commit=sha, receipts_dir=receipts
            )
            ok, _, _, failed, reasons, _ = gate_attestation.verify_receipts(receipts, sha, ["android_kvm_smoke"], repo=repo)
            self.assertFalse(ok, "spoofed sdk_int=34 on api23:eink must be rejected by verify_receipts")
            self.assertEqual(failed, ["android_kvm_smoke"])
            self.assertIn("sdk_int", reasons["android_kvm_smoke"])

            # Negative: wrong flavor, missing slot_details, bool/string sdk_int -> verify_receipts MUST reject!
            for bad_android_m, expect_substr in (
                (
                    {
                        "slots": ["api23:eink", "api34:eink", "api34:standard"],
                        "slot_details": {
                            "api23:eink": {"passed": True, "flavor": "standard", "sdk_int": 23},
                            "api34:eink": {"passed": True, "flavor": "eink", "sdk_int": 34},
                            "api34:standard": {"passed": True, "flavor": "standard", "sdk_int": 34},
                        },
                    },
                    "flavor",
                ),
                (
                    {
                        "slots": ["api23:eink", "api34:eink", "api34:standard"],
                        "slot_details": {
                            "api23:eink": {"passed": True, "flavor": "eink", "sdk_int": "23"},
                            "api34:eink": {"passed": True, "flavor": "eink", "sdk_int": 34},
                            "api34:standard": {"passed": True, "flavor": "standard", "sdk_int": 34},
                        },
                    },
                    "sdk_int",
                ),
                (
                    {
                        "slots": ["api23:eink", "api34:eink", "api34:standard"],
                        "slot_details": {
                            "api23:eink": {"passed": True, "flavor": "eink", "sdk_int": 23},
                            "api34:eink": {"passed": True, "flavor": "eink", "sdk_int": 34},
                        },
                    },
                    "api34:standard",
                ),
                (
                    {
                        "slots": ["api23:eink", "api34:eink", "api34:standard"],
                        "slot_details": {
                            "api23:eink": {"passed": False, "flavor": "eink", "sdk_int": 23},
                            "api34:eink": {"passed": True, "flavor": "eink", "sdk_int": 34},
                            "api34:standard": {"passed": True, "flavor": "standard", "sdk_int": 34},
                        },
                    },
                    "passed=true",
                ),
            ):
                gate_attestation.record_attested_receipt(
                    repo, "android_kvm_smoke", "PASS", bad_android_m, commit=sha, receipts_dir=receipts
                )
                ok, _, _, failed, reasons, _ = gate_attestation.verify_receipts(receipts, sha, ["android_kvm_smoke"], repo=repo)
                self.assertFalse(ok, f"expected android_kvm_smoke reject for {bad_android_m}")
                self.assertIn(expect_substr, reasons["android_kvm_smoke"])

            # Complete all 3 slots legitimately with real sdk_int & flavor -> PASS
            gate_attestation.merge_android_kvm_slot(
                repo, "api34:eink", passed=True, slot_metrics={"sdk_int": 34, "flavor": "eink"}, commit=sha, receipts_dir=receipts
            )
            gate_attestation.merge_android_kvm_slot(
                repo, "api23:eink", passed=True, slot_metrics={"sdk_int": 23, "flavor": "eink"}, commit=sha, receipts_dir=receipts
            )
            _, p3 = gate_attestation.merge_android_kvm_slot(
                repo, "api34:standard", passed=True, slot_metrics={"sdk_int": 34, "flavor": "standard"}, commit=sha, receipts_dir=receipts
            )
            self.assertEqual(p3["gates"]["android_kvm_smoke"]["status"], "PASS")
            self.assertEqual(
                p3["gates"]["android_kvm_smoke"]["metrics"]["slots"],
                ["api23:eink", "api34:eink", "api34:standard"],
            )
            ok, _, _, _, reasons, _ = gate_attestation.verify_receipts(receipts, sha, ["android_kvm_smoke"], repo=repo)
            self.assertTrue(ok, reasons)

    def test_gcp_arm64_heavy_skipped_stages_blast_radius_no_dot_zero_assumption(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-gates-gcp-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            receipts = root / "receipts"

            seq = [0]

            def commit_rel(rel: str) -> str:
                seq[0] += 1
                p = repo / rel
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_text(f"// change {seq[0]}\n", encoding="utf-8")
                _run(["git", "add", rel], cwd=repo)
                _run(["git", "commit", "-q", "-m", f"chore: {rel} #{seq[0]}"], cwd=repo)
                return _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            def attest_heavy(sha: str, skipped: list[str], **extra: object) -> None:
                m: dict[str, object] = {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "a" * 64,
                    "skipped_stages": skipped,
                }
                m.update(extra)
                gate_attestation.record_attested_receipt(
                    repo, "gcp_arm64_heavy", "PASS", m, commit=sha, runner="run-release-heavy-verify.sh", receipts_dir=receipts
                )

            # 1. v4.6.0 (.0 tag) uses identical blast-radius rules (no .0 tail assumption):
            #    docs-only change allows skipping unrelated stages (just not all 5).
            c_docs = commit_rel("docs/NOTES.md")
            attest_heavy(c_docs, ["apk", "cpp-fuzz", "go-fuzz", "docker"])
            ok, _, _, failed, reasons, _ = gate_attestation.verify_receipts(
                receipts, c_docs, ["gcp_arm64_heavy"], repo=repo, changed_files=["docs/NOTES.md"], tag="v4.6.0"
            )
            self.assertTrue(ok, f"v4.6.0 must allow skipping unrelated stages on docs-only change: {reasons}")

            # 2. Blast-radius conflict checks across all 5 sub-stages (identical on v4.6.0 and v4.5.3):
            conflict_cases = [
                ("internal/archive/zip.go", ["go-fuzz"], "go-fuzz", "v4.5.3"),
                ("internal/archive/fuzz_test.go", ["go-fuzz"], "go-fuzz", "v4.6.0"),
                ("internal/extmeta/match.go", ["fuzz"], "go-fuzz", "v4.5.3"),
                ("internal/localfs/scan.go", ["go-fuzz"], "go-fuzz", "v4.5.3"),
                ("go.mod", ["go-fuzz"], "go-fuzz", "v4.5.3"),
                ("android/app/src/main/jni/bubble_detector_core.cpp", ["cpp-fuzz"], "cpp-fuzz", "v4.5.3"),
                ("android/app/src/main/jni/bubble_detector_core.cpp", ["fuzz"], "cpp-fuzz", "v4.6.0"),
                ("android/app/src/main/jni/bubble_detector_core.cpp", ["apk"], "apk", "v4.5.3"),
                ("internal/database/store.go", ["soak"], "soak", "v4.6.0"),
                ("internal/database/store.go", ["docker"], "docker", "v4.5.3"),
                ("internal/bangumi/archive_index.go", ["soak"], "soak", "v4.5.3"),
                ("cmd/perfseed/main.go", ["soak"], "soak", "v4.5.3"),
                ("scripts/heavy-verify/soak_and_chaos.py", ["soak"], "soak", "v4.5.3"),
                ("Dockerfile", ["docker"], "docker", "v4.5.3"),
                (".dockerignore", ["docker"], "docker", "v4.5.3"),
                ("docker-compose.yml", ["docker"], "docker", "v4.5.3"),
                ("docker-compose.prod.yml", ["docker"], "docker", "v4.5.3"),
                ("docker/entrypoint.sh", ["docker"], "docker", "v4.5.3"),
                ("cmd/server/main.go", ["docker"], "docker", "v4.5.3"),
                ("scripts/heavy-verify/arm64_prod_and_apk.sh", ["docker"], "docker", "v4.5.3"),
                ("scripts/heavy-verify/arm64_prod_and_apk.sh", ["apk"], "apk", "v4.5.3"),
                ("android/app/src/main/App.kt", ["apk"], "apk", "v4.5.3"),
                ("mobile/bridge.go", ["apk"], "apk", "v4.5.3"),
                ("android/app/src/standard/assets/model.mabm", ["apk"], "apk", "v4.5.3"),
                ("web/reader/host/Foo.ts", ["apk"], "apk", "v4.5.3"),
                ("scripts/heavy-verify/run-all.sh", ["go-fuzz"], "go-fuzz", "v4.5.3"),
            ]
            for rel, skipped, expect_token, tag_val in conflict_cases:
                sha = commit_rel(rel)
                attest_heavy(sha, skipped)
                ok, _, _, failed, reasons, _ = gate_attestation.verify_receipts(
                    receipts, sha, ["gcp_arm64_heavy"], repo=repo, changed_files=[rel], tag=tag_val
                )
                self.assertFalse(ok, f"expected conflict for {rel} ({tag_val}) with skipped={skipped}")
                self.assertIn(expect_token, reasons["gcp_arm64_heavy"])

            # 2b. Skipping all 10 legacy or all 11 stages is ALWAYS rejected both at record-time and verify-time!
            c_all_skip = commit_rel("docs/ALL_SKIP.md")
            for full_skip in (
                ["go-fuzz", "cpp-fuzz", "soak", "docker", "apk"],
                ["fuzz", "soak", "docker", "apk"],
                list(gate_attestation.GCP_STAGE_ORDER),
            ):
                with self.assertRaises(gate_attestation.AttestationError):
                    attest_heavy(c_all_skip, full_skip)
                _write_raw_signed_gate(
                    repo,
                    receipts,
                    c_all_skip,
                    "gcp_arm64_heavy",
                    "PASS",
                    {
                        "remote_exit_code": 0,
                        "cleanup_verified": True,
                        "summary_sha256": "a" * 64,
                        "skipped_stages": full_skip,
                    },
                )
                ok, _, _, failed, reasons, _ = gate_attestation.verify_receipts(
                    receipts, c_all_skip, ["gcp_arm64_heavy"], repo=repo, changed_files=["docs/ALL_SKIP.md"], tag="v4.5.3"
                )
                self.assertFalse(ok, f"expected all-stages skip reject for {full_skip}")
                self.assertEqual(failed, ["gcp_arm64_heavy"])
                self.assertIn(f"all {len(gate_attestation.GCP_STAGE_ORDER)}", reasons["gcp_arm64_heavy"])

            # 2c. Nested non-root docker-compose.yml and docker/*.md do NOT trigger docker stage conflict
            for safe_rel in ("docs/examples/docker-compose.yml", "docker/DOCKERHUB_README.md"):
                c_safe = commit_rel(safe_rel)
                attest_heavy(c_safe, ["docker", "apk", "cpp-fuzz", "go-fuzz"])
                ok, _, _, _, reasons, _ = gate_attestation.verify_receipts(
                    receipts, c_safe, ["gcp_arm64_heavy"], repo=repo, changed_files=[safe_rel], tag="v4.5.3"
                )
                self.assertTrue(ok, f"unexpected rejection for {safe_rel}: {reasons}")

            # 3. Allowed skips: non-fuzz Go change (internal/scanner) requires soak+docker, may skip go-fuzz/cpp-fuzz/resource-matrix/apk;
            #    while internal/bangumi/parser.go requires go-fuzz:extmeta + soak + resource-matrix + docker!
            c_scan = commit_rel("internal/scanner/manager.go")
            attest_heavy(c_scan, ["go-fuzz", "cpp-fuzz", "resource-matrix", "apk"])
            for tag_val in ("v4.5.3", "v4.6.0"):
                ok, _, _, _, reasons, _ = gate_attestation.verify_receipts(
                    receipts, c_scan, ["gcp_arm64_heavy"], repo=repo, changed_files=["internal/scanner/manager.go"], tag=tag_val
                )
                self.assertTrue(ok, f"unexpected rejection on {tag_val}: {reasons}")
            c_bgm = commit_rel("internal/bangumi/parser.go")
            gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "a" * 64,
                    "fuzz_seconds": 180,
                    "passed_stages": ["go-fuzz:extmeta", "soak", "resource-matrix", "docker"],
                    "failed_stages": [],
                },
                commit=c_bgm,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            ok_bgm, _, _, _, reasons_bgm, _ = gate_attestation.verify_receipts(
                receipts, c_bgm, ["gcp_arm64_heavy"], repo=repo, changed_files=["internal/bangumi/parser.go"], tag="v4.6.0"
            )
            self.assertTrue(ok_bgm, f"unexpected rejection for bangumi with go-fuzz:extmeta + resource-matrix covered: {reasons_bgm}")

            # 4. Bad remote_exit_code / cleanup_verified / summary_sha256 -> REJECTED at record-time AND verify-time
            for bad_extra in (
                {"remote_exit_code": 1},
                {"cleanup_verified": False},
                {"summary_sha256": ""},
            ):
                with self.assertRaises(gate_attestation.AttestationError):
                    attest_heavy(c_bgm, [], **bad_extra)
                bad_raw: dict[str, object] = {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "a" * 64,
                    "skipped_stages": [],
                }
                bad_raw.update(bad_extra)
                _write_raw_signed_gate(repo, receipts, c_bgm, "gcp_arm64_heavy", "PASS", bad_raw)
                ok, _, _, _, _, _ = gate_attestation.verify_receipts(
                    receipts, c_bgm, ["gcp_arm64_heavy"], repo=repo, changed_files=["internal/bangumi/parser.go"], tag="v4.5.3"
                )
                self.assertFalse(ok, f"expected reject for {bad_extra}")

    def test_local_real_upgrade_canary_mandatory_on_tag_and_threshold_checks(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-gates-canary-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            receipts = root / "receipts"
            sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            gate_attestation.record_attested_receipt(
                repo, "fast_ci", "PASS", _valid_fast_ci_metrics(), commit=sha, receipts_dir=receipts
            )

            # Without canary receipt on --tag v4.5.3 -> fails with missing local_real_upgrade_canary
            res_miss = self._run_gates(repo, receipts, ["--head", sha, "--tag", "v4.5.3", "--verify-receipts", "--json"])
            self.assertEqual(res_miss.returncode, 1)
            self.assertEqual(json.loads(res_miss.stdout)["missing_gates"], ["local_real_upgrade_canary"])

            # Invalid thresholds -> REJECTED
            for bad_override in (
                {"sandbox_passed": False},
                {"live_25600_passed": False},
                {"sandbox_health_ms": 0},
                {"sandbox_health_ms": 3001},
                {"live_health_ms": -1},
                {"live_health_ms": 3001},
                {"sandbox_core_migration_ms": 0},
                {"sandbox_core_migration_ms": 300001},
                {"sandbox_aux_core_migration_ms": 0},
                {"sandbox_aux_core_migration_ms": -1},
                {"sandbox_aux_core_migration_ms": 20001},
                {"sandbox_aux_core_migration_ms": 20000.5},
                {"sandbox_aux_core_migration_ms": None},
                {"sandbox_aux_core_migration_ms": "1800"},
                {"sandbox_aux_core_migration_ms": True},
                {"sandbox_upgrade_gate_ms": 0},
                {"sandbox_upgrade_gate_ms": -1},
                {"sandbox_upgrade_gate_ms": 300001},
                {"sandbox_upgrade_gate_ms": None},
                {"sandbox_full_fts_ms": 0},
                {"sandbox_full_fts_ms": 300001},
                {"sandbox_warm_restart_ms": 0},
                {"sandbox_warm_restart_ms": -1},
                {"sandbox_warm_restart_ms": 3001},
                {"sandbox_warm_restart_ms": None},
                {"error_count": 1},
                {"sqlite_busy_count": 1},
                {"conservation_audit_passed": False},
                {"conservation_audit_passed": None},
                {"conservation_audit_passed": 1},
                {"thumbnail_http_probes_passed": False},
                {"thumbnail_http_probes_passed": None},
                {"thumbnail_http_probes_passed": 1},
                {"thumbnail_http_probes_checked": 0},
                {"thumbnail_http_probes_checked": 1},
                {"thumbnail_http_probes_checked": -1},
                {"thumbnail_http_probes_checked": True},
                {"thumbnail_http_probes_checked": False},
                {"thumbnail_http_probes_checked": 2.0},
                {"thumbnail_http_probes_checked": 2.5},
                {"thumbnail_http_probes_checked": "2"},
                {"thumbnail_http_probes_checked": None},
            ):
                gate_attestation.record_attested_receipt(
                    repo, "local_real_upgrade_canary", "PASS", _valid_canary_metrics(**bad_override),
                    commit=sha, runner="verify-local-upgrade-canary", receipts_dir=receipts,
                )
                res_bad = self._run_gates(repo, receipts, ["--head", sha, "--tag", "v4.5.3", "--verify-receipts", "--json"])
                self.assertEqual(res_bad.returncode, 1, f"expected threshold reject for {bad_override}")
                self.assertEqual(json.loads(res_bad.stdout)["failed_gates"], ["local_real_upgrade_canary"])

            # Omitting mandatory canary metrics MUST also be rejected
            for mandatory_field in (
                "sandbox_warm_restart_ms",
                "sandbox_aux_core_migration_ms",
                "conservation_audit_passed",
                "thumbnail_http_probes_passed",
                "thumbnail_http_probes_checked",
            ):
                missing_m = _valid_canary_metrics()
                del missing_m[mandatory_field]
                gate_attestation.record_attested_receipt(
                    repo, "local_real_upgrade_canary", "PASS", missing_m,
                    commit=sha, runner="verify-local-upgrade-canary", receipts_dir=receipts,
                )
                res_missing = self._run_gates(repo, receipts, ["--head", sha, "--tag", "v4.5.3", "--verify-receipts", "--json"])
                self.assertEqual(res_missing.returncode, 1, f"missing {mandatory_field} must be rejected")
                payload_missing = json.loads(res_missing.stdout)
                self.assertEqual(payload_missing["failed_gates"], ["local_real_upgrade_canary"])
                self.assertIn(mandatory_field, payload_missing["invalid_reasons"]["local_real_upgrade_canary"])

            # NaN / Inf must also be rejected directly by metric validator
            for nan_field in (
                "sandbox_health_ms",
                "sandbox_warm_restart_ms",
                "sandbox_upgrade_gate_ms",
                "sandbox_aux_core_migration_ms",
            ):
                for bad_float in (float("nan"), float("inf")):
                    errs_nan = gate_attestation.validate_gate_metrics(
                        "local_real_upgrade_canary", _valid_canary_metrics(**{nan_field: bad_float})
                    )
                    self.assertTrue(errs_nan, f"expected {bad_float} rejection for {nan_field}")

            # Valid canary thresholds at exact upper bounds (without optional sandbox_upgrade_gate_ms) -> PASS!
            gate_attestation.record_attested_receipt(
                repo,
                "local_real_upgrade_canary",
                "PASS",
                _valid_canary_metrics(
                    sandbox_health_ms=3000,
                    live_health_ms=3000,
                    sandbox_core_migration_ms=300000,
                    sandbox_aux_core_migration_ms=20000,
                    sandbox_full_fts_ms=300000,
                    sandbox_warm_restart_ms=3000,
                ),
                commit=sha,
                runner="verify-local-upgrade-canary",
                receipts_dir=receipts,
            )
            res_ok = self._run_gates(repo, receipts, ["--head", sha, "--tag", "v4.5.3", "--verify-receipts", "--json"])
            self.assertEqual(res_ok.returncode, 0, res_ok.stdout + res_ok.stderr)

            # Valid canary thresholds with optional sandbox_upgrade_gate_ms=300000 -> PASS!
            gate_attestation.record_attested_receipt(
                repo,
                "local_real_upgrade_canary",
                "PASS",
                _valid_canary_metrics(
                    sandbox_health_ms=3000,
                    live_health_ms=3000,
                    sandbox_core_migration_ms=300000,
                    sandbox_upgrade_gate_ms=300000,
                    sandbox_full_fts_ms=300000,
                    sandbox_warm_restart_ms=3000,
                ),
                commit=sha,
                runner="verify-local-upgrade-canary",
                receipts_dir=receipts,
            )
            res_ok_gate = self._run_gates(repo, receipts, ["--head", sha, "--tag", "v4.5.3", "--verify-receipts", "--json"])
            self.assertEqual(res_ok_gate.returncode, 0, res_ok_gate.stdout + res_ok_gate.stderr)

    def test_local_signing_rejects_non_head_commit_while_remote_tree_oid_allows_it(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-gates-nonhead-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            receipts = root / "receipts"
            sha1 = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            tree1 = _run(["git", "rev-parse", f"{sha1}^{{tree}}"], cwd=repo).stdout.strip()

            (repo / "next.txt").write_text("advance head\n", encoding="utf-8")
            _run(["git", "add", "next.txt"], cwd=repo)
            _run(["git", "commit", "-q", "-m", "chore: second commit"], cwd=repo)
            sha2 = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            self.assertNotEqual(sha1, sha2)

            # Local signing against older non-HEAD commit MUST be refused even on a clean worktree!
            with self.assertRaises(gate_attestation.AttestationError) as ctx_rec:
                gate_attestation.record_attested_receipt(
                    repo, "fast_ci", "PASS", _valid_fast_ci_metrics(), commit=sha1, receipts_dir=receipts
                )
            self.assertIn("non-HEAD", str(ctx_rec.exception))
            self.assertFalse((receipts / f"{sha1}.json").exists())

            with self.assertRaises(gate_attestation.AttestationError) as ctx_slot:
                gate_attestation.merge_android_kvm_slot(
                    repo,
                    "api23:eink",
                    passed=True,
                    slot_metrics={"sdk_int": 23, "flavor": "eink"},
                    commit=sha1,
                    receipts_dir=receipts,
                )
            self.assertIn("non-HEAD", str(ctx_slot.exception))
            self.assertFalse((receipts / f"{sha1}.json").exists())

            # Remote attestation for sha1 succeeds when remote_tree_oid matches sha1^{tree}
            gate_attestation.record_attested_receipt(
                repo,
                "fast_ci",
                "PASS",
                _valid_fast_ci_metrics(),
                commit=sha1,
                receipts_dir=receipts,
                remote_tree_oid=tree1,
                remote_dirty_worktree=False,
            )
            ok, _, _, _, reasons, _ = gate_attestation.verify_receipts(receipts, sha1, ["fast_ci"], repo=repo)
            self.assertTrue(ok, reasons)

    def test_cli_record_blocks_real_bubble_pass_and_android_kvm_bypass(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-gates-cliblock-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            receipts = root / "receipts"
            sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            # 1. CLI `record --gate real_bubble_5a --status PASS` MUST be hard-blocked!
            r_rb_pass = _run(
                [
                    sys.executable,
                    str(ATTEST_TOOL),
                    "record",
                    "--repo",
                    str(repo),
                    "--receipts-dir",
                    str(receipts),
                    "--gate",
                    "real_bubble_5a",
                    "--status",
                    "PASS",
                    "--commit",
                    sha,
                    "--runner",
                    "manual-bypass",
                    "--metrics-json",
                    json.dumps(_valid_real_bubble_pass_metrics()),
                ],
                cwd=repo,
                check=False,
            )
            self.assertNotEqual(r_rb_pass.returncode, 0, "CLI record must block real_bubble_5a PASS bypass")
            self.assertIn("sign-visual-audit", r_rb_pass.stderr)
            self.assertFalse((receipts / f"{sha}.json").exists())

            # 2. CLI `record --gate android_kvm_smoke` (any status) MUST be hard-blocked!
            for st in ("PASS", "PARTIAL", "FAIL"):
                r_and = _run(
                    [
                        sys.executable,
                        str(ATTEST_TOOL),
                        "record",
                        "--repo",
                        str(repo),
                        "--receipts-dir",
                        str(receipts),
                        "--gate",
                        "android_kvm_smoke",
                        "--status",
                        st,
                        "--commit",
                        sha,
                        "--runner",
                        "manual-bypass",
                        "--metrics-json",
                        json.dumps({"slots": ["api23:eink", "api34:eink", "api34:standard"]}),
                    ],
                    cwd=repo,
                    check=False,
                )
                self.assertNotEqual(r_and.returncode, 0, f"CLI record must block android_kvm_smoke ({st}) bypass")
                self.assertIn("merge-android-slot", r_and.stderr)
                self.assertFalse((receipts / f"{sha}.json").exists())

            # 3. CLI `record --gate real_bubble_5a --status PARTIAL` remains allowed for verify-real-bubble-suite.sh!
            r_rb_partial = _run(
                [
                    sys.executable,
                    str(ATTEST_TOOL),
                    "record",
                    "--repo",
                    str(repo),
                    "--receipts-dir",
                    str(receipts),
                    "--gate",
                    "real_bubble_5a",
                    "--status",
                    "PARTIAL",
                    "--commit",
                    sha,
                    "--runner",
                    "scripts/verify-real-bubble-suite.sh",
                    "--metrics-json",
                    json.dumps(_valid_real_bubble_partial_metrics()),
                ],
                cwd=repo,
                check=False,
            )
            self.assertEqual(r_rb_partial.returncode, 0, r_rb_partial.stderr)
            rec = json.loads((receipts / f"{sha}.json").read_text(encoding="utf-8"))
            self.assertEqual(rec["gates"]["real_bubble_5a"]["status"], "PARTIAL")

    def test_visual_audit_report_rejects_negations_and_allows_benign_zero_summaries(self) -> None:
        sheets = [
            "android/android_emu_sheet.png",
            "web-chromium/contact_sheet_part1.png",
            "web-webkit/contact_sheet_part1.png",
        ]
        sheet_block = "\n".join(f"- `{s}`: clean" for s in sheets)

        # 1. Negation sign-offs MUST be rejected BOTH as forbidden markers AND missing Stage 1 / Stage 2 approvals!
        neg_dual = "\n".join([
            "# Audit",
            sheet_block,
            "- Stage 1 (Neon): NOT APPROVED",
            "- Stage 2 (Coordinator): 尚未通过",
        ])
        errs_dual = gate_attestation._validate_visual_audit_report(neg_dual, sheets)
        self.assertTrue(any("NOT APPROVED" in e for e in errs_dual), errs_dual)
        self.assertTrue(any("尚未通过" in e for e in errs_dual), errs_dual)
        self.assertTrue(any("Stage 1" in e for e in errs_dual), errs_dual)
        self.assertTrue(any("Stage 2" in e for e in errs_dual), errs_dual)

        neg_phrases = [
            "NOT APPROVED",
            "NOT PASSED",
            "NOT SIGNED",
            "NOT OK",
            "NOT VERIFIED",
            "DISAPPROVED",
            "REJECTED",
            "UNAPPROVED",
            "尚未通过",
            "未能通过",
            "未获通过",
            "不可通过",
            "不予通过",
            "未签字",
            "拒绝通过",
            "驳回",
            "待定",
        ]
        for phrase in neg_phrases:
            with self.subTest(neg_phrase=phrase):
                rep = "\n".join([
                    "# Audit",
                    sheet_block,
                    f"- Stage 1 (Neon): {phrase}",
                    "- Stage 2 (Coordinator): APPROVED",
                ])
                errs = gate_attestation._validate_visual_audit_report(rep, sheets)
                self.assertTrue(errs, f"expected rejection for negation phrase {phrase!r}")
                self.assertTrue(any("Stage 1" in e for e in errs), f"negated Stage 1 must not approve ({phrase!r}): {errs}")

        # 2. Positive zero-violation summaries MUST pass cleanly!
        benign_summary_report = "\n".join([
            "# 5A Visual Audit",
            "- Summary: 0 FAIL, 0 failed, `0` FAIL, **0 FAIL**, FAIL: 0, Failed: 0, FAIL (0)",
            "- 汇总：零 FAIL，0 项未通过，无未通过项，0 处待审，未通过：0，待审：0",
            sheet_block,
            "- Stage 1 (Neon): 0 FAIL，无未通过项，已签字 PASS",
            "- Stage 2 (Coordinator): 零 FAIL，复核通过 APPROVED",
        ])
        self.assertEqual(
            gate_attestation._validate_visual_audit_report(benign_summary_report, sheets),
            [],
        )

        # 3. Non-zero failures, index-0 failures, prose after FAIL: 0, and TBD/TODO/REJECTED remain HARD BLOCKED!
        for bad_line in (
            "Summary: 1 FAIL",
            "Summary: 10 FAIL",
            "Summary: 0.5 FAIL",
            "case 0 FAIL",
            "#0 FAIL",
            "case_3: FAIL: 0 bubbles detected",
            "0 FAIL, 1 failed",
            "第 0 项未通过",
            "非零 FAIL",
            "not 0 FAIL",
            "1 项未通过",
            "10 项未通过",
            "2 处待审",
            "0 TBD",
            "0 TODO",
            "0 REJECTED",
        ):
            with self.subTest(bad_line=bad_line):
                rep = "\n".join([
                    "# Audit",
                    sheet_block,
                    f"- {bad_line}",
                    "- Stage 1 (Neon): PASS",
                    "- Stage 2 (Coordinator): APPROVED",
                ])
                errs = gate_attestation._validate_visual_audit_report(rep, sheets)
                self.assertTrue(errs, f"expected hard block for {bad_line!r}")

        # 4. '无未通过项' alone without an actual approval word must NOT satisfy Stage 1 sign-off!
        no_verb_rep = "\n".join([
            "# Audit",
            sheet_block,
            "- Stage 1 (Neon): 无未通过项",
            "- Stage 2 (Coordinator): APPROVED",
        ])
        no_verb_errs = gate_attestation._validate_visual_audit_report(no_verb_rep, sheets)
        self.assertTrue(any("Stage 1" in e for e in no_verb_errs), no_verb_errs)


class AuthoritativeRunnersE2ETests(unittest.TestCase):
    def test_verify_fast_ci_runner_clean_dirty_and_docs_drift(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-runner-fastci-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            receipts = root / "receipts"
            denylist = root / "empty-denylist.txt"
            denylist.write_text("# empty\n", encoding="utf-8")

            (repo / "scripts" / "lib").mkdir(parents=True, exist_ok=True)
            shutil.copy2(SCRIPTS_DIR / "verify-fast-ci.sh", repo / "scripts" / "verify-fast-ci.sh")
            shutil.copy2(PRIVACY_SCANNER, repo / "scripts" / "privacy-history-scan.py")
            shutil.copy2(ATTEST_TOOL, repo / "scripts" / "lib" / "gate_attestation.py")
            shutil.copy2(GATES_TOOL, repo / "scripts" / "compute-required-gates.py")
            os.chmod(repo / "scripts" / "verify-fast-ci.sh", 0o755)

            (repo / "scripts" / "ui-bundle.cjs").write_text("process.exit(0);\n", encoding="utf-8")
            (repo / "scripts" / "sample.test.cjs").write_text(
                "const test = require('node:test'); test('ok', () => {});\n", encoding="utf-8"
            )
            (repo / "scripts" / "test_sample.py").write_text(
                "import unittest\nclass T(unittest.TestCase):\n    def test_ok(self): self.assertTrue(True)\n",
                encoding="utf-8",
            )
            (repo / "go.mod").write_text("module example.com/fastci\n\ngo 1.22\n", encoding="utf-8")
            (repo / "main.go").write_text("package main\nfunc main() {}\n", encoding="utf-8")
            _run(["git", "add", "."], cwd=repo)
            _run(["git", "commit", "-q", "-m", "chore: bootstrap fast_ci fixture"], cwd=repo)
            sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            env = _git_env({
                "MA_GATE_RECEIPTS_DIR": str(receipts),
                "MA_PRIVACY_DENYLIST_FILE": str(denylist),
                "MA_DOCS_REPO": str(root / "absent-docs-repo"),
            })

            # 1. Clean run attests fast_ci=PASS with docs_drift_checked=False
            r1 = _run(["bash", "scripts/verify-fast-ci.sh"], cwd=repo, env=env, check=False)
            self.assertEqual(r1.returncode, 0, r1.stdout + r1.stderr)
            rec = json.loads((receipts / f"{sha}.json").read_text(encoding="utf-8"))
            self.assertEqual(rec["gates"]["fast_ci"]["status"], "PASS")
            self.assertFalse(rec["gates"]["fast_ci"]["metrics"]["docs_drift_checked"])
            ok, _, _, _, reasons, _ = gate_attestation.verify_receipts(receipts, sha, ["fast_ci"], repo=repo)
            self.assertTrue(ok, reasons)

            # 2. Sibling docs repo with check_drift.py -> docs_drift_checked=True
            docs_repo = root / "MangaAlpha-docs"
            drift_py = docs_repo / "tools" / "docs-capture" / "check_drift.py"
            drift_py.parent.mkdir(parents=True, exist_ok=True)
            drift_py.write_text(
                "import sys\nassert '--source-repo' in sys.argv\nprint('drift ok')\n",
                encoding="utf-8",
            )
            env_docs = dict(env, MA_DOCS_REPO=str(docs_repo))
            r2 = _run(["bash", "scripts/verify-fast-ci.sh"], cwd=repo, env=env_docs, check=False)
            self.assertEqual(r2.returncode, 0, r2.stdout + r2.stderr)
            rec2 = json.loads((receipts / f"{sha}.json").read_text(encoding="utf-8"))
            self.assertTrue(rec2["gates"]["fast_ci"]["metrics"]["docs_drift_checked"])
            self.assertEqual(rec2["gates"]["fast_ci"]["metrics"]["docs_drift_rc"], 0)

            # 2b. DOCS_REPO_DIR takes precedence over absent MA_DOCS_REPO (aligned with pre-push)
            env_docs_dir = dict(env, DOCS_REPO_DIR=str(docs_repo))
            r2b = _run(["bash", "scripts/verify-fast-ci.sh"], cwd=repo, env=env_docs_dir, check=False)
            self.assertEqual(r2b.returncode, 0, r2b.stdout + r2b.stderr)
            rec2b = json.loads((receipts / f"{sha}.json").read_text(encoding="utf-8"))
            self.assertTrue(rec2b["gates"]["fast_ci"]["metrics"]["docs_drift_checked"])
            self.assertEqual(rec2b["gates"]["fast_ci"]["metrics"]["docs_drift_rc"], 0)

            # 3. Dirty worktree -> default refuses receipt; --no-receipt passes cleanly
            (repo / "dirty.txt").write_text("wip\n", encoding="utf-8")
            r_dirty_fail = _run(["bash", "scripts/verify-fast-ci.sh"], cwd=repo, env=env, check=False)
            self.assertNotEqual(r_dirty_fail.returncode, 0)
            r_dirty_ok = _run(["bash", "scripts/verify-fast-ci.sh", "--no-receipt"], cwd=repo, env=env, check=False)
            self.assertEqual(r_dirty_ok.returncode, 0, r_dirty_ok.stdout + r_dirty_ok.stderr)

    def test_verify_fast_ci_runner_does_not_swallow_ui_bundle_failure_when_reader_return_js_is_valid(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-runner-fastci-fail-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            receipts = root / "receipts"
            denylist = root / "empty-denylist.txt"
            denylist.write_text("# empty\n", encoding="utf-8")

            (repo / "scripts" / "lib").mkdir(parents=True, exist_ok=True)
            (repo / "android" / "app" / "src" / "main" / "assets").mkdir(parents=True, exist_ok=True)
            shutil.copy2(SCRIPTS_DIR / "verify-fast-ci.sh", repo / "scripts" / "verify-fast-ci.sh")
            shutil.copy2(PRIVACY_SCANNER, repo / "scripts" / "privacy-history-scan.py")
            shutil.copy2(ATTEST_TOOL, repo / "scripts" / "lib" / "gate_attestation.py")
            shutil.copy2(GATES_TOOL, repo / "scripts" / "compute-required-gates.py")
            os.chmod(repo / "scripts" / "verify-fast-ci.sh", 0o755)

            # ui-bundle.cjs fails (exit 1) while reader-return.js is syntactically valid (node --check exits 0)
            (repo / "scripts" / "ui-bundle.cjs").write_text("console.error('bundle drift'); process.exit(1);\n", encoding="utf-8")
            (repo / "android" / "app" / "src" / "main" / "assets" / "reader-return.js").write_text("var returnOk = 1;\n", encoding="utf-8")
            (repo / "scripts" / "sample.test.cjs").write_text(
                "const test = require('node:test'); test('ok', () => {});\n", encoding="utf-8"
            )
            (repo / "scripts" / "test_sample.py").write_text(
                "import unittest\nclass T(unittest.TestCase):\n    def test_ok(self): self.assertTrue(True)\n",
                encoding="utf-8",
            )
            (repo / "go.mod").write_text("module example.com/fastcifail\n\ngo 1.22\n", encoding="utf-8")
            (repo / "main.go").write_text("package main\nfunc main() {}\n", encoding="utf-8")
            _run(["git", "add", "."], cwd=repo)
            _run(["git", "commit", "-q", "-m", "chore: ui-bundle fail fixture"], cwd=repo)
            sha1 = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            env = _git_env({
                "MA_GATE_RECEIPTS_DIR": str(receipts),
                "MA_PRIVACY_DENYLIST_FILE": str(denylist),
                "MA_DOCS_REPO": str(root / "absent-docs-repo"),
            })

            r_fail = _run(["bash", "scripts/verify-fast-ci.sh"], cwd=repo, env=env, check=False)
            self.assertNotEqual(r_fail.returncode, 0, "verify-fast-ci.sh must fail when ui-bundle.cjs exits 1 even if reader-return.js is valid")
            self.assertFalse((receipts / f"{sha1}.json").exists(), "must never attest fast_ci receipt on ui-bundle failure")

            # Conversely, ui-bundle.cjs exits 0 while reader-return.js has a syntax error -> must fail and write no receipt
            (repo / "scripts" / "ui-bundle.cjs").write_text("process.exit(0);\n", encoding="utf-8")
            (repo / "android" / "app" / "src" / "main" / "assets" / "reader-return.js").write_text("function broken( {\n", encoding="utf-8")
            _run(["git", "add", "."], cwd=repo)
            _run(["git", "commit", "-q", "-m", "chore: broken reader-return.js fixture"], cwd=repo)
            sha2 = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            r_syntax_fail = _run(["bash", "scripts/verify-fast-ci.sh"], cwd=repo, env=env, check=False)
            self.assertNotEqual(r_syntax_fail.returncode, 0, "verify-fast-ci.sh must fail on reader-return.js syntax error")
            self.assertFalse((receipts / f"{sha2}.json").exists(), "must never attest fast_ci receipt on reader-return.js syntax error")

            # Mid-run HEAD drift (TOCTOU): test advances HEAD cleanly mid-run -> runner must reject attestation!
            (repo / "android" / "app" / "src" / "main" / "assets" / "reader-return.js").write_text("var returnOk = 2;\n", encoding="utf-8")
            (repo / "scripts" / "test_sample.py").write_text(
                "import subprocess, unittest\n"
                "class T(unittest.TestCase):\n"
                "    def test_drift(self):\n"
                "        subprocess.run(['git', 'commit', '--allow-empty', '-q', '-m', 'mid-run drift'], check=True)\n",
                encoding="utf-8",
            )
            _run(["git", "add", "."], cwd=repo)
            _run(["git", "commit", "-q", "-m", "chore: head drift fixture"], cwd=repo)
            sha_before = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            r_drift = _run(["bash", "scripts/verify-fast-ci.sh"], cwd=repo, env=env, check=False)
            sha_after = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            self.assertNotEqual(sha_before, sha_after)
            self.assertNotEqual(r_drift.returncode, 0, "verify-fast-ci.sh must reject mid-run HEAD drift")
            self.assertIn("drifted", r_drift.stderr)
            self.assertFalse((receipts / f"{sha_before}.json").exists())
            self.assertFalse((receipts / f"{sha_after}.json").exists())

    def test_verify_fast_ci_runner_fail_closed_in_real_repo_and_home_local_bin_lookup(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-runner-fastci-real-") as td:
            root = Path(td)
            repo = _init_temp_repo(root / "repo")
            receipts = root / "receipts"
            denylist = root / "empty-denylist.txt"
            denylist.write_text("# empty\n", encoding="utf-8")

            (repo / "scripts" / "lib").mkdir(parents=True, exist_ok=True)
            shutil.copy2(SCRIPTS_DIR / "verify-fast-ci.sh", repo / "scripts" / "verify-fast-ci.sh")
            shutil.copy2(PRIVACY_SCANNER, repo / "scripts" / "privacy-history-scan.py")
            shutil.copy2(ATTEST_TOOL, repo / "scripts" / "lib" / "gate_attestation.py")
            shutil.copy2(GATES_TOOL, repo / "scripts" / "compute-required-gates.py")
            os.chmod(repo / "scripts" / "verify-fast-ci.sh", 0o755)

            # Presence of .golangci.yml marks a real repository (fail-closed in receipt mode).
            (repo / ".golangci.yml").write_text("version: '2'\n", encoding="utf-8")
            (repo / "tsconfig.ui.json").write_text("{}\n", encoding="utf-8")
            # Stub ui-bundle.cjs requires --require-tsc when attesting receipt and prints OK [tsc]:
            (repo / "scripts" / "ui-bundle.cjs").write_text(
                "const args = process.argv.slice(2);\n"
                "if (process.env.EXPECT_REQUIRE_TSC === '1' && !args.includes('--require-tsc')) {\n"
                "  console.error('missing --require-tsc'); process.exit(1);\n"
                "}\n"
                "if (args.includes('--require-tsc')) console.log('OK [tsc]: 0 blocked errors');\n"
                "process.exit(0);\n",
                encoding="utf-8",
            )
            (repo / "scripts" / "sample.test.cjs").write_text(
                "const test = require('node:test'); test('ok', () => {});\n", encoding="utf-8"
            )
            (repo / "scripts" / "test_sample.py").write_text(
                "import unittest\nclass T(unittest.TestCase):\n    def test_ok(self): self.assertTrue(True)\n",
                encoding="utf-8",
            )
            (repo / "go.mod").write_text("module example.com/fastcireal\n\ngo 1.22\n", encoding="utf-8")
            (repo / "main.go").write_text("package main\nfunc main() {}\n", encoding="utf-8")
            _run(["git", "add", "."], cwd=repo)
            _run(["git", "commit", "-q", "-m", "chore: real repo fast_ci fixture"], cwd=repo)
            sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            # Build an isolated PATH with go/node/python3/bash/standard utils, WITHOUT golangci-lint or govulncheck.
            fake_home = root / "home"
            fake_home.mkdir()
            fake_gopath = root / "gopath"
            fake_gopath.mkdir()
            clean_bin = root / "clean-bin"
            clean_bin.mkdir()
            for tool in ("go", "node", "python3", "bash"):
                resolved = shutil.which(tool)
                if resolved:
                    os.symlink(resolved, clean_bin / tool)
            isolated_path = f"{clean_bin}:/usr/bin:/bin"

            base_env = _git_env({
                "HOME": str(fake_home),
                "GOPATH": str(fake_gopath),
                "GOBIN": "",
                "PATH": isolated_path,
                "MA_GATE_RECEIPTS_DIR": str(receipts),
                "MA_PRIVACY_DENYLIST_FILE": str(denylist),
                "MA_DOCS_REPO": str(root / "absent-docs-repo"),
                "EXPECT_REQUIRE_TSC": "1",
            })

            # 1. Missing golangci-lint in authoritative receipt mode MUST fail-closed and attest nothing!
            r_no_lint = _run(["bash", "scripts/verify-fast-ci.sh"], cwd=repo, env=base_env, check=False)
            self.assertNotEqual(r_no_lint.returncode, 0, "must fail-closed when golangci-lint is missing in real repo")
            self.assertIn("golangci-lint not found", r_no_lint.stderr)
            self.assertFalse((receipts / f"{sha}.json").exists())

            # 2. Place golangci-lint in $HOME/.local/bin (not in PATH) -> resolved by resolve_go_tool(),
            #    but missing govulncheck without MA_FAST_CI_OFFLINE=1 MUST still fail-closed!
            local_bin = fake_home / ".local" / "bin"
            local_bin.mkdir(parents=True, exist_ok=True)
            stub_lint = local_bin / "golangci-lint"
            stub_lint.write_text("#!/usr/bin/env bash\nexit 0\n", encoding="utf-8")
            os.chmod(stub_lint, 0o755)

            r_no_vuln = _run(["bash", "scripts/verify-fast-ci.sh"], cwd=repo, env=base_env, check=False)
            self.assertNotEqual(r_no_vuln.returncode, 0, "must fail-closed when govulncheck is missing and not offline")
            self.assertIn("govulncheck not found", r_no_vuln.stderr)
            self.assertFalse((receipts / f"{sha}.json").exists())

            # 3. With MA_FAST_CI_OFFLINE=1 + golangci-lint in ~/.local/bin -> passes and attests valid receipt!
            offline_env = dict(base_env, MA_FAST_CI_OFFLINE="1")
            r_offline_ok = _run(["bash", "scripts/verify-fast-ci.sh"], cwd=repo, env=offline_env, check=False)
            self.assertEqual(r_offline_ok.returncode, 0, r_offline_ok.stdout + r_offline_ok.stderr)
            rec = json.loads((receipts / f"{sha}.json").read_text(encoding="utf-8"))
            self.assertTrue(rec["gates"]["fast_ci"]["metrics"]["golangci_lint_checked"])
            self.assertFalse(rec["gates"]["fast_ci"]["metrics"]["govulncheck_checked"])
            self.assertTrue(rec["gates"]["fast_ci"]["metrics"]["ui_tsc_checked"])
            ok, _, _, _, reasons, _ = gate_attestation.verify_receipts(receipts, sha, ["fast_ci"], repo=repo)
            self.assertTrue(ok, reasons)

            # 4. With stub govulncheck in ~/.local/bin and online mode -> both golangci_lint_checked & govulncheck_checked True!
            stub_vuln = local_bin / "govulncheck"
            stub_vuln.write_text("#!/usr/bin/env bash\nexit 0\n", encoding="utf-8")
            os.chmod(stub_vuln, 0o755)
            r_online_ok = _run(["bash", "scripts/verify-fast-ci.sh"], cwd=repo, env=base_env, check=False)
            self.assertEqual(r_online_ok.returncode, 0, r_online_ok.stdout + r_online_ok.stderr)
            rec2 = json.loads((receipts / f"{sha}.json").read_text(encoding="utf-8"))
            self.assertTrue(rec2["gates"]["fast_ci"]["metrics"]["golangci_lint_checked"])
            self.assertTrue(rec2["gates"]["fast_ci"]["metrics"]["govulncheck_checked"])
            self.assertTrue(rec2["gates"]["fast_ci"]["metrics"]["ui_tsc_checked"])

    def test_verify_web_e2e_dual_runner_runs_10_of_10_and_attests(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-runner-webe2e-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            receipts = root / "receipts"
            (repo / "scripts" / "lib").mkdir(parents=True, exist_ok=True)
            (repo / "web" / "reader").mkdir(parents=True, exist_ok=True)
            shutil.copy2(SCRIPTS_DIR / "verify-web-e2e-dual.sh", repo / "scripts" / "verify-web-e2e-dual.sh")
            shutil.copy2(ATTEST_TOOL, repo / "scripts" / "lib" / "gate_attestation.py")
            os.chmod(repo / "scripts" / "verify-web-e2e-dual.sh", 0o755)

            log_file = root / "runs.log"
            for name in ("bubble", "kobo", "progress", "series_detail", "swipe"):
                (repo / "web" / "reader" / f"{name}.e2e.py").write_text(
                    "import os, sys\n"
                    f"open({str(log_file)!r}, 'a').write(os.environ['FK115_E2E_BROWSER'] + ':{name}\\n')\n",
                    encoding="utf-8",
                )
            # real_bubble_visual.e2e.py MUST be excluded!
            (repo / "web" / "reader" / "real_bubble_visual.e2e.py").write_text(
                "raise SystemExit('real_bubble_visual must not be invoked by web_e2e_dual')\n",
                encoding="utf-8",
            )
            _run(["git", "add", "."], cwd=repo)
            _run(["git", "commit", "-q", "-m", "chore: stub 5 e2e suites"], cwd=repo)
            sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            fake_server = root / "fake-server"
            fake_server.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            os.chmod(fake_server, 0o755)

            env = _git_env({
                "MA_GATE_RECEIPTS_DIR": str(receipts),
                "PLAYWRIGHT_PYTHON": sys.executable,
            })
            res = _run(
                ["bash", "scripts/verify-web-e2e-dual.sh", "--server-bin", str(fake_server), "--record-receipt"],
                cwd=repo,
                env=env,
                check=False,
            )
            self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
            lines = log_file.read_text(encoding="utf-8").splitlines()
            self.assertEqual(len(lines), 10)
            ok, _, _, _, reasons, _ = gate_attestation.verify_receipts(receipts, sha, ["web_e2e_dual"], repo=repo)
            self.assertTrue(ok, reasons)

    def test_verify_android_kvm_matrix_runner_accumulates_three_slots_with_wrapper(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-runner-kvm-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            receipts = root / "receipts"
            (repo / "scripts" / "lib").mkdir(parents=True, exist_ok=True)
            shutil.copy2(SCRIPTS_DIR / "verify-android-kvm-matrix.sh", repo / "scripts" / "verify-android-kvm-matrix.sh")
            shutil.copy2(ATTEST_TOOL, repo / "scripts" / "lib" / "gate_attestation.py")
            os.chmod(repo / "scripts" / "verify-android-kvm-matrix.sh", 0o755)

            # Stub smoke runner inside temp repo: writes real sdkInt (from wrapper FAKE_EMU_API) and flavor
            (repo / "scripts" / "verify-android-emu-smoke.sh").write_text(
                "#!/usr/bin/env bash\n"
                "set -euo pipefail\n"
                "out=''\n"
                "flavor=''\n"
                "while [[ $# -gt 0 ]]; do\n"
                "  case \"$1\" in\n"
                "    --out-dir) out=\"$2\"; shift 2 ;;\n"
                "    --flavor) flavor=\"$2\"; shift 2 ;;\n"
                "    *) shift ;;\n"
                "  esac\n"
                "done\n"
                "mkdir -p \"$out\"\n"
                "sdk=\"${FAKE_EMU_SDK_OVERRIDE:-${FAKE_EMU_API:-34}}\"\n"
                "rep_flavor=\"${FAKE_EMU_FLAVOR_OVERRIDE:-${flavor}}\"\n"
                "if [[ \"${FAKE_EMU_SKIP_SUMMARY:-0}\" != \"1\" ]]; then\n"
                "  printf '{\"status\":\"passed\",\"flavor\":\"%s\",\"device\":{\"sdkInt\":%s}}\\n' \"$rep_flavor\" \"$sdk\" > \"$out/smoke-summary.json\"\n"
                "fi\n",
                encoding="utf-8",
            )
            os.chmod(repo / "scripts" / "verify-android-emu-smoke.sh", 0o755)
            _run(["git", "add", "."], cwd=repo)
            _run(["git", "commit", "-q", "-m", "chore: stub android kvm matrix"], cwd=repo)
            sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            # Stub ANDROID_EMU_WRAPPER outside repo
            wrapper_log = root / "wrapper.log"
            wrapper = root / "fake-emu-wrapper.sh"
            wrapper.write_text(
                "#!/usr/bin/env bash\n"
                "set -euo pipefail\n"
                "api=''\n"
                "while [[ $# -gt 0 ]]; do\n"
                "  case \"$1\" in\n"
                "    --api) api=\"$2\"; shift 2 ;;\n"
                "    --) shift; break ;;\n"
                "    *) shift ;;\n"
                "  esac\n"
                "done\n"
                f"echo \"api=$api\" >> {str(wrapper_log)!r}\n"
                "export FAKE_EMU_API=\"$api\"\n"
                "exec \"$@\"\n",
                encoding="utf-8",
            )
            os.chmod(wrapper, 0o755)

            apk_dir = root / "apks"
            apk_dir.mkdir()
            (apk_dir / "mangaalpha-arm64.apk").write_bytes(b"PK\x03\x04")
            (apk_dir / "mangaalpha-eink.apk").write_bytes(b"PK\x03\x04")
            fake_server = root / "fake-server"
            fake_server.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            os.chmod(fake_server, 0o755)

            env = _git_env({
                "MA_GATE_RECEIPTS_DIR": str(receipts),
                "ANDROID_EMU_WRAPPER": str(wrapper),
            })

            # Negative: spoofing sdkInt=34 when running api23:eink MUST be blocked by runner without attesting!
            r_spoof_sdk = _run(
                [
                    "bash", "scripts/verify-android-kvm-matrix.sh",
                    "--slot", "api23:eink",
                    "--apk-dir", str(apk_dir),
                    "--server-bin", str(fake_server),
                    "--out-dir", str(root / "out-spoof-sdk"),
                    "--record-receipt",
                ],
                cwd=repo,
                env=dict(env, FAKE_EMU_SDK_OVERRIDE="34"),
                check=False,
            )
            self.assertNotEqual(r_spoof_sdk.returncode, 0, "runner must reject sdkInt=34 masquerading as api23:eink")
            self.assertIn("sdkInt mismatch", r_spoof_sdk.stderr)
            self.assertFalse((receipts / f"{sha}.json").exists(), "runner must refuse to attest receipt on sdkInt mismatch")

            # Negative: mismatched flavor or missing smoke-summary.json MUST also be blocked without attesting!
            r_spoof_flavor = _run(
                [
                    "bash", "scripts/verify-android-kvm-matrix.sh",
                    "--slot", "api23:eink",
                    "--apk-dir", str(apk_dir),
                    "--server-bin", str(fake_server),
                    "--out-dir", str(root / "out-spoof-flavor"),
                    "--record-receipt",
                ],
                cwd=repo,
                env=dict(env, FAKE_EMU_FLAVOR_OVERRIDE="standard"),
                check=False,
            )
            self.assertNotEqual(r_spoof_flavor.returncode, 0, "runner must reject wrong flavor in smoke-summary.json")
            self.assertIn("flavor mismatch", r_spoof_flavor.stderr)
            self.assertFalse((receipts / f"{sha}.json").exists())

            r_missing_summary = _run(
                [
                    "bash", "scripts/verify-android-kvm-matrix.sh",
                    "--slot", "api23:eink",
                    "--apk-dir", str(apk_dir),
                    "--server-bin", str(fake_server),
                    "--out-dir", str(root / "out-missing-summary"),
                    "--record-receipt",
                ],
                cwd=repo,
                env=dict(env, FAKE_EMU_SKIP_SUMMARY="1"),
                check=False,
            )
            self.assertNotEqual(r_missing_summary.returncode, 0, "runner must reject missing smoke-summary.json")
            self.assertIn("Missing smoke-summary.json", r_missing_summary.stderr)
            self.assertFalse((receipts / f"{sha}.json").exists())

            # Clear wrapper log before legitimate positive run assertions
            wrapper_log.write_text("", encoding="utf-8")

            # Single slot -> PARTIAL (with real sdk_int=23)
            r1 = _run(
                [
                    "bash", "scripts/verify-android-kvm-matrix.sh",
                    "--slot", "api23:eink",
                    "--apk-dir", str(apk_dir),
                    "--server-bin", str(fake_server),
                    "--out-dir", str(root / "out1"),
                    "--record-receipt",
                ],
                cwd=repo,
                env=env,
                check=False,
            )
            self.assertEqual(r1.returncode, 0, r1.stdout + r1.stderr)
            rec1 = json.loads((receipts / f"{sha}.json").read_text(encoding="utf-8"))
            self.assertEqual(rec1["gates"]["android_kvm_smoke"]["status"], "PARTIAL")
            self.assertEqual(rec1["gates"]["android_kvm_smoke"]["metrics"]["slots"], ["api23:eink"])
            self.assertEqual(rec1["gates"]["android_kvm_smoke"]["metrics"]["slot_details"]["api23:eink"]["sdk_int"], 23)
            self.assertEqual(rec1["gates"]["android_kvm_smoke"]["metrics"]["slot_details"]["api23:eink"]["flavor"], "eink")

            # All slots -> PASS
            r_all = _run(
                [
                    "bash", "scripts/verify-android-kvm-matrix.sh",
                    "--slot", "all",
                    "--apk-dir", str(apk_dir),
                    "--server-bin", str(fake_server),
                    "--out-dir", str(root / "out-all"),
                    "--record-receipt",
                ],
                cwd=repo,
                env=env,
                check=False,
            )
            self.assertEqual(r_all.returncode, 0, r_all.stdout + r_all.stderr)
            ok, _, _, _, reasons, _ = gate_attestation.verify_receipts(receipts, sha, ["android_kvm_smoke"], repo=repo)
            self.assertTrue(ok, reasons)
            w_lines = wrapper_log.read_text(encoding="utf-8").splitlines()
            self.assertEqual(w_lines, ["api=23", "api=23", "api=34", "api=34"])

    def test_heavy_verify_run_all_rejects_short_fuzz_or_dirty_worktree_on_record_receipt(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-runner-heavy-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            (repo / "scripts" / "heavy-verify").mkdir(parents=True, exist_ok=True)
            (repo / "scripts" / "lib").mkdir(parents=True, exist_ok=True)
            for runner_name in ("run-all.sh", "go_fuzz_runner.sh", "cpp_fuzz_runner.sh"):
                dst = repo / "scripts" / "heavy-verify" / runner_name
                shutil.copy2(SCRIPTS_DIR / "heavy-verify" / runner_name, dst)
                os.chmod(dst, 0o755)
            shutil.copy2(ATTEST_TOOL, repo / "scripts" / "lib" / "gate_attestation.py")
            _run(["git", "add", "."], cwd=repo)
            _run(["git", "commit", "-q", "-m", "chore: heavy verify script"], cwd=repo)

            # --fuzz-seconds 30 with --record-receipt MUST fail upfront
            r_short = _run(
                ["bash", "scripts/heavy-verify/run-all.sh", "--only-cpp-fuzz", "--fuzz-seconds", "30", "--record-receipt"],
                cwd=repo,
                check=False,
            )
            self.assertNotEqual(r_short.returncode, 0)
            self.assertIn("--fuzz-seconds must be >= 60", r_short.stderr)

            # Dirty worktree with --fuzz-seconds 60 --record-receipt MUST fail upfront
            (repo / "dirty.txt").write_text("dirty\n", encoding="utf-8")
            r_dirty = _run(
                ["bash", "scripts/heavy-verify/run-all.sh", "--only-cpp-fuzz", "--fuzz-seconds", "60", "--record-receipt"],
                cwd=repo,
                check=False,
            )
            self.assertNotEqual(r_dirty.returncode, 0)
            self.assertIn("working tree is dirty", r_dirty.stderr)

    def test_heavy_verify_run_all_auto_mounts_optional_llvm_compat_libs(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-runner-compat-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            (repo / "scripts" / "heavy-verify").mkdir(parents=True, exist_ok=True)
            (repo / "scripts" / "lib").mkdir(parents=True, exist_ok=True)
            (repo / "android" / "app" / "src" / "main" / "jni" / "tests").mkdir(parents=True, exist_ok=True)
            for runner_name in ("run-all.sh", "go_fuzz_runner.sh", "cpp_fuzz_runner.sh"):
                dst = repo / "scripts" / "heavy-verify" / runner_name
                shutil.copy2(SCRIPTS_DIR / "heavy-verify" / runner_name, dst)
                os.chmod(dst, 0o755)
            shutil.copy2(ATTEST_TOOL, repo / "scripts" / "lib" / "gate_attestation.py")

            # Fake clang++ that records LD_LIBRARY_PATH and emits a tiny succeeding stub fuzzer binary
            fake_bin = root / "bin"
            fake_bin.mkdir()
            ld_log = root / "ld_path.log"
            fake_clang = fake_bin / "clang++"
            fake_clang.write_text(
                "#!/usr/bin/env bash\n"
                "set -euo pipefail\n"
                f"printf '%s\\n' \"${{LD_LIBRARY_PATH:-}}\" >> {str(ld_log)!r}\n"
                "out=''\n"
                "while [[ $# -gt 0 ]]; do\n"
                "  if [[ \"$1\" == '-o' ]]; then out=\"$2\"; shift 2; else shift; fi\n"
                "done\n"
                "printf '#!/usr/bin/env bash\\nexit 0\\n' > \"$out\"\n"
                "chmod +x \"$out\"\n",
                encoding="utf-8",
            )
            os.chmod(fake_clang, 0o755)

            # 1. Compat dirs absent under fake HOME -> runs cleanly with zero error, no phantom paths injected
            fake_home_absent = root / "home-absent"
            fake_home_absent.mkdir()
            env_absent = _git_env({
                "HOME": str(fake_home_absent),
                "PATH": f"{fake_bin}:{os.environ.get('PATH', '/usr/bin:/bin')}",
                "LD_LIBRARY_PATH": "/existing/lib",
            })
            r_abs = _run(
                [
                    "bash", "scripts/heavy-verify/run-all.sh",
                    "--only-cpp-fuzz", "--fuzz-seconds", "1", "--no-receipt",
                    "--out-dir", str(root / "out-absent"),
                ],
                cwd=repo,
                env=env_absent,
                check=False,
            )
            self.assertEqual(r_abs.returncode, 0, r_abs.stdout + r_abs.stderr)
            self.assertEqual(ld_log.read_text(encoding="utf-8").splitlines()[0], "/existing/lib")

            # 2. Compat dirs present under fake HOME -> prepended once (deduplicated) ahead of existing LD_LIBRARY_PATH
            ld_log.write_text("", encoding="utf-8")
            fake_home_present = root / "home-present"
            compat_lib = fake_home_present / ".local" / "opt" / "llvm-18.1.8" / "compat-libs" / "lib" / "x86_64-linux-gnu"
            compat_usr = fake_home_present / ".local" / "opt" / "llvm-18.1.8" / "compat-libs" / "usr" / "lib" / "x86_64-linux-gnu"
            compat_lib.mkdir(parents=True)
            compat_usr.mkdir(parents=True)
            env_present = _git_env({
                "HOME": str(fake_home_present),
                "PATH": f"{fake_bin}:{os.environ.get('PATH', '/usr/bin:/bin')}",
                "LD_LIBRARY_PATH": f"{compat_usr}:/existing/lib",
            })
            r_pres = _run(
                [
                    "bash", "scripts/heavy-verify/run-all.sh",
                    "--only-cpp-fuzz", "--fuzz-seconds", "1", "--no-receipt",
                    "--out-dir", str(root / "out-present"),
                ],
                cwd=repo,
                env=env_present,
                check=False,
            )
            self.assertEqual(r_pres.returncode, 0, r_pres.stdout + r_pres.stderr)
            recorded_ld = ld_log.read_text(encoding="utf-8").splitlines()[0]
            self.assertEqual(recorded_ld, f"{compat_lib}:{compat_usr}:/existing/lib")

            # 3. aarch64-linux-gnu compat dirs present under fake HOME -> auto-mounted cleanly
            ld_log.write_text("", encoding="utf-8")
            fake_home_arm64 = root / "home-arm64"
            arm_lib = fake_home_arm64 / ".local" / "opt" / "llvm-18.1.8" / "compat-libs" / "lib" / "aarch64-linux-gnu"
            arm_usr = fake_home_arm64 / ".local" / "opt" / "llvm-18.1.8" / "compat-libs" / "usr" / "lib" / "aarch64-linux-gnu"
            arm_lib.mkdir(parents=True)
            arm_usr.mkdir(parents=True)
            env_arm64 = _git_env({
                "HOME": str(fake_home_arm64),
                "PATH": f"{fake_bin}:{os.environ.get('PATH', '/usr/bin:/bin')}",
                "LD_LIBRARY_PATH": "/existing/lib",
            })
            r_arm64 = _run(
                [
                    "bash", "scripts/heavy-verify/run-all.sh",
                    "--only-cpp-fuzz", "--fuzz-seconds", "1", "--no-receipt",
                    "--out-dir", str(root / "out-arm64"),
                ],
                cwd=repo,
                env=env_arm64,
                check=False,
            )
            self.assertEqual(r_arm64.returncode, 0, r_arm64.stdout + r_arm64.stderr)
            recorded_arm_ld = ld_log.read_text(encoding="utf-8").splitlines()[0]
            self.assertEqual(recorded_arm_ld, f"{arm_lib}:{arm_usr}:/existing/lib")

    def test_real_bubble_5a_runner_partial_receipt_and_dual_visual_audit_signoff_e2e(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-runner-rb5a-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            receipts = root / "receipts"
            (repo / "scripts" / "lib").mkdir(parents=True, exist_ok=True)
            (repo / "web" / "reader").mkdir(parents=True, exist_ok=True)
            (repo / "internal" / "httpserver" / "static" / "reader_dist" / "models").mkdir(parents=True, exist_ok=True)

            shutil.copy2(SCRIPTS_DIR / "verify-real-bubble-suite.sh", repo / "scripts" / "verify-real-bubble-suite.sh")
            shutil.copy2(ATTEST_TOOL, repo / "scripts" / "lib" / "gate_attestation.py")
            shutil.copy2(LIB_DIR / "real_bubble_ratchet.py", repo / "scripts" / "lib" / "real_bubble_ratchet.py")
            os.chmod(repo / "scripts" / "verify-real-bubble-suite.sh", 0o755)
            (repo / "internal" / "httpserver" / "static" / "reader_dist" / "models" / "bubble_core.wasm").write_bytes(
                b"\x00asm\x01\x00\x00\x00"
            )

            # Stub Web real_bubble_visual.e2e.py: emits 2 sheets for chromium, 1 sheet for webkit + clean results.json
            (repo / "web" / "reader" / "real_bubble_visual.e2e.py").write_text(
                "import argparse, json\n"
                "from pathlib import Path\n"
                "p = argparse.ArgumentParser()\n"
                "p.add_argument('--server-bin')\n"
                "p.add_argument('--corpus-dir')\n"
                "p.add_argument('--out-dir', required=True)\n"
                "p.add_argument('--browser', required=True)\n"
                "p.add_argument('--commit-sha')\n"
                "p.add_argument('--require-corpus', action='store_true')\n"
                "p.add_argument('--no-ratchet', action='store_true')\n"
                "p.add_argument('--ratchet-baseline', default='')\n"
                "a, _ = p.parse_known_args()\n"
                "out = Path(a.out_dir)\n"
                "out.mkdir(parents=True, exist_ok=True)\n"
                "parts = 2 if a.browser == 'chromium' else 1\n"
                "sheets = []\n"
                "for idx in range(1, parts + 1):\n"
                "    fn = f'contact_sheet_part{idx}.png'\n"
                "    (out / fn).write_bytes(b'\\x89PNG\\r\\n\\x1a\\nstub')\n"
                "    sheets.append({'file': fn})\n"
                "(out / 'results.json').write_text(json.dumps({\n"
                "    'browser': a.browser,\n"
                "    'passed': True,\n"
                "    'pageErrors': [],\n"
                "    'pageCrashes': 0,\n"
                "    'workerErrors': [],\n"
                "    'circuitBreakerTripped': False,\n"
                "    'samePageRefetches': 0,\n"
                "    'wasmFetches': 1,\n"
                "    'modelFetches': 1,\n"
                "    'conflicts': {\n"
                "        'skipped': False,\n"
                "        'passed': True,\n"
                "        'checks': {\n"
                "            'C1': {'passed': True},\n"
                "            'C2': {'passed': True},\n"
                "            'C3': {'passed': True},\n"
                "            'C5': {'passed': True},\n"
                "        },\n"
                "    },\n"
                "    'results': [],\n"
                "    'contactSheets': sheets,\n"
                "}), encoding='utf-8')\n",
                encoding="utf-8",
            )
            # Stub Android verify-android-real-bubble.sh: emits android_emu_sheet.png + clean summary JSON
            (repo / "scripts" / "verify-android-real-bubble.sh").write_text(
                "#!/usr/bin/env bash\n"
                "set -euo pipefail\n"
                "out=''\n"
                "while [[ $# -gt 0 ]]; do\n"
                "  if [[ \"$1\" == '--out-dir' ]]; then out=\"$2\"; shift 2; else shift; fi\n"
                "done\n"
                "mkdir -p \"$out\"\n"
                "printf '\\x89PNG\\r\\n\\x1a\\nstub' > \"$out/android_emu_sheet.png\"\n"
                "cat > \"$out/android_real_bubble_summary.json\" <<'JSON'\n"
                "{\"passed\":true,\"crashes\":0,\"fatalErrors\":0,\"anrs\":0,\"ooms\":0,\"circuitBreakerTripped\":false,\"modeA\":{\"passed\":true},\"modeB\":{\"passed\":true},\"cases\":[]}\n"
                "JSON\n",
                encoding="utf-8",
            )
            os.chmod(repo / "scripts" / "verify-android-real-bubble.sh", 0o755)
            _run(["git", "add", "."], cwd=repo)
            _run(["git", "commit", "-q", "-m", "chore: stub real bubble suite"], cwd=repo)
            sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            corpus_dir = root / "corpus"
            corpus_dir.mkdir()
            (corpus_dir / "manifest.json").write_text('{"cases": []}\n', encoding="utf-8")
            fake_server = root / "fake-server"
            fake_server.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
            os.chmod(fake_server, 0o755)
            out_dir = root / "rb-out"
            env = _git_env({
                "MA_GATE_RECEIPTS_DIR": str(receipts),
                "PYTHON_BIN": sys.executable,
            })

            expected_sheets = [
                "android/android_emu_sheet.png",
                "web-chromium/contact_sheet_part1.png",
                "web-chromium/contact_sheet_part2.png",
                "web-webkit/contact_sheet_part1.png",
            ]

            def write_audit(name: str, body: str) -> Path:
                p = root / name
                p.write_text(body, encoding="utf-8")
                return p

            valid_audit_body = "\n".join([
                "# 5A Real-Manga Bubble Visual Audit Report",
                "",
                "- Summary: 0 FAIL, 0 failed, 零 FAIL, 0 项未通过, 无未通过项, 0 处待审",
                "",
                "## Contact Sheets Inspected (100%)",
                "- `android/android_emu_sheet.png`: clean edges, zero clip, PASS",
                "- `web-chromium/contact_sheet_part1.png`: clean cutout, PASS",
                "- `web-chromium/contact_sheet_part2.png`: clean cutout, PASS",
                "- `web-webkit/contact_sheet_part1.png`: clean cutout, PASS",
                "",
                "## Dual-Stage AI Sign-Off",
                "- 一级视觉审查（Neon / Verify）：全部 4 张拼图逐张审阅通过，0 FAIL，已签字 PASS",
                "- 二级独立复核（主控 / Coordinator）：独立复核 Neon 全部拼图无异常，无未通过项，复核通过 APPROVED",
                "",
            ])
            valid_audit = write_audit("valid-audit.md", valid_audit_body)

            # 1a. Empty signing BEFORE any receipt / attestation key exists MUST be refused!
            r_empty = _run(
                [
                    "bash", "scripts/verify-real-bubble-suite.sh",
                    "--sign-visual-audit", str(valid_audit),
                    "--receipts-dir", str(receipts),
                ],
                cwd=repo,
                env=env,
                check=False,
            )
            self.assertNotEqual(r_empty.returncode, 0, "sign-visual-audit without prior PARTIAL receipt must fail")
            self.assertIn("--record-receipt first", r_empty.stderr)

            # 1b. Existing receipt containing only fast_ci (key exists, real_bubble_5a missing) MUST also be refused!
            gate_attestation.record_attested_receipt(
                repo, "fast_ci", "PASS", _valid_fast_ci_metrics(), commit=sha, receipts_dir=receipts
            )
            r_no_rb = _run(
                [
                    "bash", "scripts/verify-real-bubble-suite.sh",
                    "--sign-visual-audit", str(valid_audit),
                    "--receipts-dir", str(receipts),
                ],
                cwd=repo,
                env=env,
                check=False,
            )
            self.assertNotEqual(r_no_rb.returncode, 0, "sign-visual-audit without real_bubble_5a entry must fail")
            self.assertIn("No existing real_bubble_5a PARTIAL receipt", r_no_rb.stderr)

            # 2. Run verify-real-bubble-suite.sh --record-receipt -> emits PARTIAL receipt with all 4 contact sheets!
            r_run = _run(
                [
                    "bash", "scripts/verify-real-bubble-suite.sh",
                    "--browser", "both",
                    "--with-android",
                    "--require-corpus",
                    "--corpus-dir", str(corpus_dir),
                    "--server-bin", str(fake_server),
                    "--out-dir", str(out_dir),
                    "--record-receipt",
                    "--receipts-dir", str(receipts),
                ],
                cwd=repo,
                env=env,
                check=False,
            )
            self.assertEqual(r_run.returncode, 0, r_run.stdout + r_run.stderr)
            rfile = receipts / f"{sha}.json"
            self.assertTrue(rfile.is_file())
            rec_partial = json.loads(rfile.read_text(encoding="utf-8"))
            rb_entry = rec_partial["gates"]["real_bubble_5a"]
            self.assertEqual(rb_entry["status"], "PARTIAL")
            self.assertEqual(rb_entry["metrics"]["contact_sheets"], expected_sheets)
            self.assertEqual(rb_entry["metrics"]["contact_sheets_total"], 4)
            self.assertIs(rb_entry["metrics"]["visual_audit_signed"], False)
            self.assertEqual(rb_entry["metrics"]["visual_audit_stage"], "awaiting_visual_audit")

            # verify_receipts MUST reject PARTIAL and instruct --sign-visual-audit
            ok, _, _, failed, reasons, _ = gate_attestation.verify_receipts(receipts, sha, ["real_bubble_5a"], repo=repo)
            self.assertFalse(ok)
            self.assertEqual(failed, ["real_bubble_5a"])
            self.assertIn("--sign-visual-audit", reasons["real_bubble_5a"])

            # 3. Negative sign-visual-audit checks: missing sheet, substring trick, missing stage 1/2, combined line, forbidden FAIL/pending
            neg_reports: list[tuple[str, str, str]] = [
                (
                    "missing_one_sheet",
                    valid_audit_body.replace("- `web-webkit/contact_sheet_part1.png`: clean cutout, PASS\n", ""),
                    "web-webkit/contact_sheet_part1.png",
                ),
                (
                    "substring_sheet_trick",
                    valid_audit_body.replace("web-webkit/contact_sheet_part1.png", "web-webkit/contact_sheet_part10.png"),
                    "web-webkit/contact_sheet_part1.png",
                ),
                (
                    "missing_stage2",
                    "\n".join(ln for ln in valid_audit_body.splitlines() if "Coordinator" not in ln),
                    "Stage 2",
                ),
                (
                    "missing_stage1_even_when_stage2_mentions_neon",
                    "\n".join(ln for ln in valid_audit_body.splitlines() if "一级视觉审查" not in ln),
                    "Stage 1",
                ),
                (
                    "combined_single_line_signoff",
                    "\n".join([
                        "- `android/android_emu_sheet.png`",
                        "- `web-chromium/contact_sheet_part1.png`",
                        "- `web-chromium/contact_sheet_part2.png`",
                        "- `web-webkit/contact_sheet_part1.png`",
                        "- 一级 Neon 与 二级 Coordinator 联合签字 PASS",
                    ]),
                    "distinct lines",
                ),
                (
                    "contains_fail_word",
                    valid_audit_body + "\n- Extra note: minor FAIL observed\n",
                    "FAIL",
                ),
                (
                    "contains_zh_pending",
                    valid_audit_body + "\n- 备注：待审\n",
                    "待审",
                ),
                (
                    "contains_unchecked_box",
                    valid_audit_body + "\n- [ ] remaining manual check\n",
                    "unchecked",
                ),
                (
                    "negated_dual_signoff",
                    "\n".join([
                        "- `android/android_emu_sheet.png`",
                        "- `web-chromium/contact_sheet_part1.png`",
                        "- `web-chromium/contact_sheet_part2.png`",
                        "- `web-webkit/contact_sheet_part1.png`",
                        "- Stage 1 (Neon): NOT APPROVED",
                        "- Stage 2 (Coordinator): 尚未通过",
                    ]),
                    "NOT APPROVED",
                ),
            ]
            for label, body, expect_err in neg_reports:
                with self.subTest(case=label):
                    bad_rep = write_audit(f"bad-{label}.md", body)
                    res_bad = _run(
                        [
                            "bash", "scripts/verify-real-bubble-suite.sh",
                            "--sign-visual-audit", str(bad_rep),
                            "--out-dir", str(out_dir),
                            "--receipts-dir", str(receipts),
                        ],
                        cwd=repo,
                        env=env,
                        check=False,
                    )
                    self.assertNotEqual(res_bad.returncode, 0, f"expected reject for {label}")
                    self.assertIn(expect_err, res_bad.stderr, f"unexpected stderr for {label}: {res_bad.stderr}")
                    still = json.loads(rfile.read_text(encoding="utf-8"))
                    self.assertEqual(still["gates"]["real_bubble_5a"]["status"], "PARTIAL")

            # Missing physical sheet in --out-dir must also reject!
            empty_out = root / "empty-out"
            empty_out.mkdir()
            r_bad_dir = _run(
                [
                    "bash", "scripts/verify-real-bubble-suite.sh",
                    "--sign-visual-audit", str(valid_audit),
                    "--out-dir", str(empty_out),
                    "--receipts-dir", str(receipts),
                ],
                cwd=repo,
                env=env,
                check=False,
            )
            self.assertNotEqual(r_bad_dir.returncode, 0)
            self.assertIn("missing or empty", r_bad_dir.stderr)

            # Dirty worktree must reject sign-visual-audit!
            (repo / "dirty_untracked.txt").write_text("wip\n", encoding="utf-8")
            r_dirty = _run(
                [
                    "bash", "scripts/verify-real-bubble-suite.sh",
                    "--sign-visual-audit", str(valid_audit),
                    "--receipts-dir", str(receipts),
                ],
                cwd=repo,
                env=env,
                check=False,
            )
            self.assertNotEqual(r_dirty.returncode, 0)
            self.assertIn("dirty", r_dirty.stderr)
            (repo / "dirty_untracked.txt").unlink()

            # Tampered PARTIAL receipt HMAC MUST refuse sign-visual-audit!
            orig_partial_text = rfile.read_text(encoding="utf-8")
            tampered_partial = json.loads(orig_partial_text)
            orig_sig = tampered_partial["gates"]["real_bubble_5a"]["hmac_sha256"]
            tampered_partial["gates"]["real_bubble_5a"]["hmac_sha256"] = ("0" if orig_sig[0] != "0" else "1") + orig_sig[1:]
            rfile.write_text(json.dumps(tampered_partial), encoding="utf-8")
            r_bad_sig = _run(
                [
                    "bash", "scripts/verify-real-bubble-suite.sh",
                    "--sign-visual-audit", str(valid_audit),
                    "--receipts-dir", str(receipts),
                ],
                cwd=repo,
                env=env,
                check=False,
            )
            self.assertNotEqual(r_bad_sig.returncode, 0, "tampered PARTIAL receipt must refuse sign-visual-audit")
            self.assertIn("HMAC-SHA256", r_bad_sig.stderr)
            rfile.write_text(orig_partial_text, encoding="utf-8")

            # 4. Valid 100%-coverage dual-signed audit promotes PARTIAL -> PASS and passes verify_receipts!
            r_pass = _run(
                [
                    "bash", "scripts/verify-real-bubble-suite.sh",
                    "--sign-visual-audit", str(valid_audit),
                    "--out-dir", str(out_dir),
                    "--receipts-dir", str(receipts),
                ],
                cwd=repo,
                env=env,
                check=False,
            )
            self.assertEqual(r_pass.returncode, 0, r_pass.stdout + r_pass.stderr)
            rec_pass = json.loads(rfile.read_text(encoding="utf-8"))
            promoted = rec_pass["gates"]["real_bubble_5a"]
            self.assertEqual(promoted["status"], "PASS")
            self.assertIs(promoted["metrics"]["visual_audit_signed"], True)
            self.assertEqual(promoted["metrics"]["visual_audit_stage"], "signed")
            self.assertEqual(promoted["metrics"]["visual_audit_sheets_verified"], 4)
            self.assertEqual(
                promoted["metrics"]["visual_audit_report_sha256"],
                hashlib.sha256(valid_audit.read_bytes()).hexdigest(),
            )
            self.assertEqual(promoted["metrics"]["visual_audit_report_name"], "valid-audit.md")

            ok, passed, _, failed, reasons, _ = gate_attestation.verify_receipts(
                receipts, sha, ["real_bubble_5a"], repo=repo
            )
            self.assertTrue(ok, f"expected promoted PASS receipt to verify, got failed={failed} reasons={reasons}")
            self.assertEqual(passed, ["real_bubble_5a"])

            # 5. Tampering ANY promoted field breaks HMAC verification!
            tampered = json.loads(rfile.read_text(encoding="utf-8"))
            tampered["gates"]["real_bubble_5a"]["metrics"]["visual_audit_report_name"] = "forged.md"
            rfile.write_text(json.dumps(tampered), encoding="utf-8")
            ok_tamper, _, _, failed_t, reasons_t, _ = gate_attestation.verify_receipts(
                receipts, sha, ["real_bubble_5a"], repo=repo
            )
            self.assertFalse(ok_tamper)
            self.assertEqual(failed_t, ["real_bubble_5a"])
            self.assertIn("hmac_sha256", reasons_t["real_bubble_5a"])


class PrePushHookE2ETests(unittest.TestCase):
    def _setup_clone_with_hook(self, root: Path) -> tuple[Path, Path, Path, Path]:
        bare = root / "remote.git"
        _run(["git", "init", "-q", "--bare", str(bare)], cwd=root)

        clone = root / "clone"
        _run(["git", "clone", "-q", str(bare), str(clone)], cwd=root)
        _run(["git", "checkout", "-q", "-b", "main"], cwd=clone)

        # Copy the real scripts into the temporary repo so pre-push resolves them cleanly via REPO_ROOT.
        (clone / "scripts" / "git-hooks").mkdir(parents=True)
        (clone / "scripts" / "lib").mkdir(parents=True)
        shutil.copy2(PRIVACY_SCANNER, clone / "scripts" / "privacy-history-scan.py")
        shutil.copy2(GATES_TOOL, clone / "scripts" / "compute-required-gates.py")
        shutil.copy2(ATTEST_TOOL, clone / "scripts" / "lib" / "gate_attestation.py")
        shutil.copy2(PRE_PUSH_HOOK, clone / "scripts" / "git-hooks" / "pre-push")
        os.chmod(clone / "scripts" / "git-hooks" / "pre-push", 0o755)
        _run(["git", "config", "core.hooksPath", "scripts/git-hooks"], cwd=clone)

        (clone / "README.md").write_text("# Demo Repo\n", encoding="utf-8")
        _run(["git", "add", "."], cwd=clone)
        _run(["git", "commit", "-q", "-m", "chore: bootstrap repo with guards"], cwd=clone)
        _run(["git", "tag", "v9.9.8"], cwd=clone)

        receipts = root / "receipts"
        denylist = root / "empty-denylist.txt"
        denylist.write_text("# test empty denylist\n", encoding="utf-8")

        init_sha = _run(["git", "rev-parse", "HEAD"], cwd=clone).stdout.strip()
        env = _git_env({
            "MA_GATE_RECEIPTS_DIR": str(receipts),
            "MA_PRIVACY_DENYLIST_FILE": str(denylist),
        })
        tag_env = dict(env, MA_PREPUSH_GITHUB_RUNS_JSON=_mock_github_runs_json(init_sha))

        # Attest required Schema v2 receipts (fast_ci + local_real_upgrade_canary) for baseline tag v9.9.8
        gate_attestation.record_attested_receipt(
            clone, "fast_ci", "PASS", _valid_fast_ci_metrics(), commit=init_sha, runner="scripts/verify-fast-ci.sh", evidence="bootstrap", receipts_dir=receipts
        )
        gate_attestation.record_attested_receipt(
            clone, "local_real_upgrade_canary", "PASS", _valid_canary_metrics(), commit=init_sha, runner="verify-local-upgrade-canary", evidence="bootstrap", receipts_dir=receipts
        )
        # Push main FIRST, then push tag v9.9.8 separately (compatible with W1-D pre-push Layer 2)
        _run(["git", "push", "-q", "-u", "origin", "main"], cwd=clone, env=env)
        _run(["git", "push", "-q", "origin", "v9.9.8"], cwd=clone, env=tag_env)
        return bare, clone, receipts, denylist

    def test_pre_push_layer1_hard_blocks_secrets_even_with_waiver_and_layer2_enforces_tags(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-prepush-e2e-") as td:
            root = Path(td)
            _, clone, receipts, denylist = self._setup_clone_with_hook(root)
            base_env = _git_env({
                "MA_GATE_RECEIPTS_DIR": str(receipts),
                "MA_PRIVACY_DENYLIST_FILE": str(denylist),
            })

            # 1. Layer 1: branch push with secret MUST fail even if waiver env vars are set!
            _run(["git", "checkout", "-q", "-b", "feat/leak-branch"], cwd=clone)
            fake_hf = "hf_" + "Q1w2E3r4T5y6U7i8O9p0A1s2"
            (clone / "leak.txt").write_text(f"secret={fake_hf}\n", encoding="utf-8")
            _run(["git", "add", "leak.txt"], cwd=clone)
            _run(["git", "commit", "-q", "-m", "feat: oops secret"], cwd=clone)
            # Even after deleting the file in a follow-up commit, history still contains it!
            _run(["git", "rm", "-q", "leak.txt"], cwd=clone)
            _run(["git", "commit", "-q", "-m", "chore: delete oops file"], cwd=clone)

            waiver_env = dict(
                base_env,
                MA_GATE_WAIVER_APPROVED_BY_USER="1",
                MA_GATE_WAIVER_REASON="Attempt to bypass layer 1 must never succeed",
            )
            leak_push = _run(["git", "push", "origin", "feat/leak-branch"], cwd=clone, env=waiver_env, check=False)
            self.assertNotEqual(leak_push.returncode, 0, "Layer 1 MUST hard-block secret pushes even with waiver!")
            self.assertIn("LAYER 1", leak_push.stderr)
            self.assertFalse((receipts / "waiver-audit.jsonl").exists())

            # 2. Clean dev branch touching Go code pushes cleanly without Layer 2 receipts
            _run(["git", "checkout", "-q", "main"], cwd=clone)
            _run(["git", "checkout", "-q", "-b", "feat/clean-work"], cwd=clone)
            (clone / "internal" / "natsort").mkdir(parents=True, exist_ok=True)
            (clone / "internal" / "natsort" / "cmp.go").write_text("package natsort\n", encoding="utf-8")
            _run(["git", "add", "internal/natsort/cmp.go"], cwd=clone)
            _run(["git", "commit", "-q", "-m", "feat: clean natsort"], cwd=clone)

            branch_push = _run(["git", "push", "origin", "feat/clean-work"], cwd=clone, env=base_env, check=False)
            self.assertEqual(branch_push.returncode, 0, branch_push.stderr)

            # Fast-forward main and push main FIRST before tagging v9.9.9
            _run(["git", "checkout", "-q", "main"], cwd=clone)
            _run(["git", "merge", "-q", "--ff-only", "feat/clean-work"], cwd=clone)
            _run(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)

            # 3. Formal release tag v9.9.9 without receipts -> HARD BLOCKED by Layer 2
            _run(["git", "tag", "v9.9.9"], cwd=clone)
            tag_sha = _run(["git", "rev-parse", "v9.9.9^{commit}"], cwd=clone).stdout.strip()
            tag9_env = dict(base_env, MA_PREPUSH_GITHUB_RUNS_JSON=_mock_github_runs_json(tag_sha))
            blocked_tag = _run(["git", "push", "origin", "v9.9.9"], cwd=clone, env=tag9_env, check=False)
            self.assertNotEqual(blocked_tag.returncode, 0, "Missing receipts MUST block formal v9.9.9 tag push!")
            self.assertIn("LAYER 2", blocked_tag.stderr)
            self.assertIn("go_race", blocked_tag.stderr)

            # 3b. Too-short waiver reason (< 8 chars) & multi-line newline padding bypass MUST STILL BE BLOCKED!
            for bad_reason in ("   too   ", "\n\n\n\n\n\n\n\nx", " \t\n  ok  \n\t "):
                short_waiver_env = dict(
                    tag9_env,
                    MA_GATE_WAIVER_APPROVED_BY_USER="1",
                    MA_GATE_WAIVER_REASON=bad_reason,
                )
                blocked_short = _run(["git", "push", "origin", "v9.9.9"], cwd=clone, env=short_waiver_env, check=False)
                self.assertNotEqual(blocked_short.returncode, 0, f"waiver reason {bad_reason!r} must be blocked")

            # 4. Attest required Schema v2 receipts (fast_ci + go_race + gcp_arm64_heavy[go-fuzz,soak,docker] + canary) -> v9.9.9 PASSES!
            gate_attestation.record_attested_receipt(
                clone, "fast_ci", "PASS", _valid_fast_ci_metrics(), commit=tag_sha, runner="scripts/verify-fast-ci.sh", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone, "go_race", "PASS", _valid_go_race_metrics(packages_passed=1), commit=tag_sha, runner="scripts/go-test-race.sh", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "a" * 64,
                    "skipped_stages": ["cpp-fuzz", "apk"],
                },
                commit=tag_sha,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            gate_attestation.record_attested_receipt(
                clone, "local_real_upgrade_canary", "PASS", _valid_canary_metrics(), commit=tag_sha, runner="verify-local-upgrade-canary", receipts_dir=receipts
            )
            ok_tag = _run(["git", "push", "origin", "v9.9.9"], cwd=clone, env=tag9_env, check=False)
            self.assertEqual(ok_tag.returncode, 0, ok_tag.stderr)
            self.assertIn("LAYER 2", ok_tag.stderr)

            # 5. New commit on main -> push main FIRST, then formal tag v9.9.10 with valid 2A human waiver -> ALLOWED + audit logged!
            (clone / "internal" / "database").mkdir(parents=True, exist_ok=True)
            (clone / "internal" / "database" / "patch.go").write_text("package database\n", encoding="utf-8")
            _run(["git", "add", "internal/database/patch.go"], cwd=clone)
            _run(["git", "commit", "-q", "-m", "fix: hotfix db"], cwd=clone)
            _run(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)
            _run(["git", "tag", "v9.9.10"], cwd=clone)
            tag10_sha = _run(["git", "rev-parse", "v9.9.10^{commit}"], cwd=clone).stdout.strip()

            approved_env = dict(
                base_env,
                MA_PREPUSH_GITHUB_RUNS_JSON=_mock_github_runs_json(tag10_sha),
                MA_GATE_WAIVER_APPROVED_BY_USER="1",
                MA_GATE_WAIVER_REASON="Emergency\n  hotfix\texplicitly approved by maintainer",
            )
            waived_push = _run(["git", "push", "origin", "v9.9.10"], cwd=clone, env=approved_env, check=False)
            self.assertEqual(waived_push.returncode, 0, waived_push.stderr)
            self.assertIn("2A HUMAN-APPROVED GATE WAIVER ACTIVE", waived_push.stderr)

            audit_path = receipts / "waiver-audit.jsonl"
            self.assertTrue(audit_path.is_file())
            self.assertEqual(stat.S_IMODE(audit_path.stat().st_mode), 0o600)
            lines = [line for line in audit_path.read_text(encoding="utf-8").splitlines() if line.strip()]
            self.assertEqual(len(lines), 1)
            entry = json.loads(lines[0])
            self.assertTrue(entry["timestamp_cst"].endswith("+08:00"), entry["timestamp_cst"])
            self.assertEqual(entry["tag"], "v9.9.10")
            self.assertEqual(entry["commit_sha"], tag10_sha)
            self.assertEqual(
                entry["skipped_gates"],
                ["fast_ci", "go_race", "gcp_arm64_heavy", "local_real_upgrade_canary"],
            )
            self.assertEqual(entry["reason"], "Emergency hotfix explicitly approved by maintainer")

    def test_pre_push_lock_2_3_enforces_changelog_draft_and_blocks_real_bubble_partial_until_signed(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-prepush-o2c-o4-") as td:
            root = Path(td)
            _, clone, receipts, denylist = self._setup_clone_with_hook(root)
            base_env = _git_env({
                "MA_GATE_RECEIPTS_DIR": str(receipts),
                "MA_PRIVACY_DENYLIST_FILE": str(denylist),
            })

            # Create a sibling MangaAlpha-docs repo with a passing check_drift.py
            docs_repo = root / "MangaAlpha-docs"
            drift_py = docs_repo / "tools" / "docs-capture" / "check_drift.py"
            drift_py.parent.mkdir(parents=True, exist_ok=True)
            drift_py.write_text("import sys\nsys.exit(0)\n", encoding="utf-8")

            # Commit a bubble host file so real_bubble_5a (+ web_e2e_dual, android_kvm_smoke) is required!
            (clone / "web" / "reader" / "host").mkdir(parents=True, exist_ok=True)
            (clone / "web" / "reader" / "host" / "BubbleGuardDemo.ts").write_text("export const ok = 1;\n", encoding="utf-8")
            _run(["git", "add", "."], cwd=clone)
            _run(["git", "commit", "-q", "-m", "feat: touch bubble host"], cwd=clone)
            _run(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)

            _run(["git", "tag", "v9.9.9"], cwd=clone)
            _run(["git", "tag", "v9.9.9-rc.1"], cwd=clone)
            tag_sha = _run(["git", "rev-parse", "v9.9.9^{commit}"], cwd=clone).stdout.strip()

            # Attest all required gates EXCEPT promote real_bubble_5a (leave it PARTIAL first)
            gate_attestation.record_attested_receipt(
                clone, "fast_ci", "PASS", _valid_fast_ci_metrics(), commit=tag_sha, runner="scripts/verify-fast-ci.sh", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone,
                "web_e2e_dual",
                "PASS",
                {"browsers": ["chromium", "webkit"], "suites_passed": 10, "suites_failed": 0},
                commit=tag_sha,
                runner="scripts/verify-web-e2e-dual.sh",
                receipts_dir=receipts,
            )
            for slot, api, flav in (("api23:eink", 23, "eink"), ("api34:eink", 34, "eink"), ("api34:standard", 34, "standard")):
                gate_attestation.merge_android_kvm_slot(
                    clone, slot, passed=True, slot_metrics={"sdk_int": api, "flavor": flav}, commit=tag_sha, receipts_dir=receipts
                )
            gate_attestation.record_attested_receipt(
                clone,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "b" * 64,
                    "skipped_stages": ["go-fuzz", "cpp-fuzz", "soak", "docker"],
                },
                commit=tag_sha,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            gate_attestation.record_attested_receipt(
                clone, "local_real_upgrade_canary", "PASS", _valid_canary_metrics(), commit=tag_sha, runner="verify-local-upgrade-canary", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone,
                "real_bubble_5a",
                "PARTIAL",
                _valid_real_bubble_partial_metrics(),
                commit=tag_sha,
                runner="scripts/verify-real-bubble-suite.sh",
                receipts_dir=receipts,
            )

            tag_env = dict(
                base_env,
                MA_PREPUSH_GITHUB_RUNS_JSON=_mock_github_runs_json(tag_sha),
                DOCS_REPO_DIR=str(docs_repo),
            )
            waiver_env = dict(
                tag_env,
                MA_GATE_WAIVER_APPROVED_BY_USER="1",
                MA_GATE_WAIVER_REASON="Lock 2.3 must remain strictly non-waivable",
            )

            # O2c-1: Missing docs/changelog/v9.9.9.md -> BLOCKED by Lock 2.3 even with waiver!
            r_miss_cl = _run(["git", "push", "origin", "v9.9.9"], cwd=clone, env=waiver_env, check=False)
            self.assertNotEqual(r_miss_cl.returncode, 0, "Lock 2.3 must block missing changelog/vX.Y.Z.md")
            self.assertIn("LOCK 2.3", r_miss_cl.stderr)
            self.assertIn("docs/changelog/v9.9.9.md", r_miss_cl.stderr)
            self.assertFalse((receipts / "waiver-audit.jsonl").exists())

            # O2c-2: Blank / whitespace-only docs/changelog/v9.9.9.md -> BLOCKED by Lock 2.3 even with waiver!
            cl_file = docs_repo / "docs" / "changelog" / "v9.9.9.md"
            cl_file.parent.mkdir(parents=True, exist_ok=True)
            cl_file.write_text("   \n\t\n", encoding="utf-8")
            r_blank_cl = _run(["git", "push", "origin", "v9.9.9"], cwd=clone, env=waiver_env, check=False)
            self.assertNotEqual(r_blank_cl.returncode, 0, "Lock 2.3 must block blank changelog/vX.Y.Z.md")
            self.assertIn("LOCK 2.3", r_blank_cl.stderr)
            self.assertFalse((receipts / "waiver-audit.jsonl").exists())

            # O2c-3: Prerelease tag v9.9.9-rc.1 is NOT blocked for missing formal changelog/v9.9.9-rc.1.md
            r_rc = _run(["git", "push", "origin", "v9.9.9-rc.1"], cwd=clone, env=tag_env, check=False)
            self.assertEqual(r_rc.returncode, 0, r_rc.stderr)

            # O2c-4: Populate non-empty changelog/v9.9.9.md -> passes Lock 2.3, then O4 blocks PARTIAL real_bubble_5a!
            cl_file.write_text("# v9.9.9\n\n- Ready draft.\n", encoding="utf-8")
            r_partial_block = _run(["git", "push", "origin", "v9.9.9"], cwd=clone, env=tag_env, check=False)
            self.assertNotEqual(r_partial_block.returncode, 0, "PARTIAL real_bubble_5a receipt must block tag push")
            self.assertNotIn("LOCK 2.3", r_partial_block.stderr)
            self.assertIn("real_bubble_5a", r_partial_block.stderr)
            self.assertIn("--sign-visual-audit", r_partial_block.stderr)

            # O4: Sign visual audit report -> promotes real_bubble_5a to PASS -> tag push succeeds!
            audit_md = root / "visual-audit-v999.md"
            audit_md.write_text(
                "\n".join([
                    "# Real-Bubble Visual Audit",
                    "- `android/android_emu_sheet.png`: PASS",
                    "- `web-chromium/contact_sheet_part1.png`: PASS",
                    "- `web-webkit/contact_sheet_part1.png`: PASS",
                    "- Stage 1 (Neon/Verify): SIGNED PASS",
                    "- Stage 2 (Coordinator): APPROVED PASS",
                ]) + "\n",
                encoding="utf-8",
            )
            gate_attestation.sign_real_bubble_visual_audit(
                clone, audit_md, commit=tag_sha, receipts_dir=receipts
            )
            r_ok = _run(["git", "push", "origin", "v9.9.9"], cwd=clone, env=tag_env, check=False)
            self.assertEqual(r_ok.returncode, 0, r_ok.stderr)
            self.assertIn("[PRE-PUSH PASS][LAYER 2]", r_ok.stderr)

    def test_pre_push_lock23_requires_repo_release_notes_when_dir_present(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-prepush-relnotes-") as td:
            root = Path(td)
            _, clone, receipts, denylist = self._setup_clone_with_hook(root)
            base_env = os.environ.copy()
            base_env.update({
                "MA_GATE_RECEIPTS_DIR": str(receipts),
                "MA_PRIVACY_DENYLIST_FILE": str(denylist),
                "DOCS_REPO_DIR": str(root / "no-docs-repo"),
            })

            # Create docs/release-notes/ with only an older release note, missing v9.9.9.md
            rn_dir = clone / "docs" / "release-notes"
            rn_dir.mkdir(parents=True, exist_ok=True)
            (rn_dir / "v9.9.8.md").write_text("# v9.9.8\n", encoding="utf-8")
            _run(["git", "add", "docs/release-notes/v9.9.8.md"], cwd=clone)
            _run(["git", "commit", "-q", "-m", "docs: add older release notes"], cwd=clone)
            _run(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)
            _run(["git", "tag", "v9.9.9"], cwd=clone)
            sha1 = _run(["git", "rev-parse", "v9.9.9^{commit}"], cwd=clone).stdout.strip()
            gate_attestation.record_attested_receipt(
                clone, "fast_ci", "PASS", _valid_fast_ci_metrics(), commit=sha1, runner="scripts/verify-fast-ci.sh", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone, "go_race", "PASS", {"full_suite": True, "packages_passed": 2}, commit=sha1, runner="scripts/go-test-race.sh", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone, "local_real_upgrade_canary", "PASS", _valid_canary_metrics(), commit=sha1, runner="verify-local-upgrade-canary", receipts_dir=receipts
            )
            waiver_env = dict(
                base_env,
                MA_PREPUSH_GITHUB_RUNS_JSON=_mock_github_runs_json(sha1),
                MA_GATE_WAIVER_APPROVED_BY_USER="1",
                MA_GATE_WAIVER_REASON="Lock 2.3 release-notes check must remain non-waivable",
            )
            r_missing = _run(["git", "push", "origin", "v9.9.9"], cwd=clone, env=waiver_env, check=False)
            self.assertNotEqual(r_missing.returncode, 0, "Lock 2.3 must block missing docs/release-notes/v9.9.9.md")
            self.assertIn("LOCK 2.3", r_missing.stderr)
            self.assertIn("docs/release-notes/v9.9.9.md", r_missing.stderr)

            # Whitespace-only docs/release-notes/v9.9.9.md -> STILL BLOCKED
            (rn_dir / "v9.9.9.md").write_text("  \n\t\n", encoding="utf-8")
            _run(["git", "add", "docs/release-notes/v9.9.9.md"], cwd=clone)
            _run(["git", "commit", "-q", "-m", "docs: blank release notes"], cwd=clone)
            _run(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)
            _run(["git", "tag", "-f", "v9.9.9"], cwd=clone)
            sha2 = _run(["git", "rev-parse", "v9.9.9^{commit}"], cwd=clone).stdout.strip()
            r_blank = _run(
                ["git", "push", "origin", "v9.9.9"],
                cwd=clone,
                env=dict(waiver_env, MA_PREPUSH_GITHUB_RUNS_JSON=_mock_github_runs_json(sha2)),
                check=False,
            )
            self.assertNotEqual(r_blank.returncode, 0, "Lock 2.3 must block blank docs/release-notes/v9.9.9.md")
            self.assertIn("LOCK 2.3", r_blank.stderr)

            # Non-empty docs/release-notes/v9.9.9.md -> PASSES Lock 2.3 & pushes cleanly
            (rn_dir / "v9.9.9.md").write_text("# MangaAlpha v9.9.9\n\n- Ready.\n", encoding="utf-8")
            _run(["git", "add", "docs/release-notes/v9.9.9.md"], cwd=clone)
            _run(["git", "commit", "-q", "-m", "docs: add v9.9.9 release notes"], cwd=clone)
            _run(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)
            _run(["git", "tag", "-f", "v9.9.9"], cwd=clone)
            sha3 = _run(["git", "rev-parse", "v9.9.9^{commit}"], cwd=clone).stdout.strip()
            gate_attestation.record_attested_receipt(
                clone, "fast_ci", "PASS", _valid_fast_ci_metrics(), commit=sha3, runner="scripts/verify-fast-ci.sh", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone, "go_race", "PASS", {"full_suite": True, "packages_passed": 2}, commit=sha3, runner="scripts/go-test-race.sh", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone, "local_real_upgrade_canary", "PASS", _valid_canary_metrics(), commit=sha3, runner="verify-local-upgrade-canary", receipts_dir=receipts
            )
            r_ok = _run(
                ["git", "push", "origin", "v9.9.9"],
                cwd=clone,
                env=dict(base_env, MA_PREPUSH_GITHUB_RUNS_JSON=_mock_github_runs_json(sha3)),
                check=False,
            )
            self.assertEqual(r_ok.returncode, 0, r_ok.stderr)
            self.assertIn("[PRE-PUSH PASS][LAYER 2]", r_ok.stderr)

    def test_pre_push_lock_2_3_forbids_codename_on_non_major_release_notes_and_allows_major_zero_zero(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-prepush-lock23-codename-") as td:
            root = Path(td)
            bare, clone, receipts, denylist = self._setup_clone_with_hook(root)
            base_env = _git_env({
                "MA_GATE_RECEIPTS_DIR": str(receipts),
                "MA_PRIVACY_DENYLIST_FILE": str(denylist),
                "DOCS_REPO_DIR": str(root / "no-docs-repo"),
            })

            bi_dir = clone / "internal" / "buildinfo"
            bi_dir.mkdir(parents=True, exist_ok=True)
            rn_dir = clone / "docs" / "release-notes"
            rn_dir.mkdir(parents=True, exist_ok=True)

            # 1) Minor tag v9.9.9 carrying codename in release-notes first 15 lines -> BLOCKED (NON-WAIVABLE)
            (bi_dir / "buildinfo.go").write_text(
                'package buildinfo\nvar Version = "v9.9.9"\nconst (\n\tCodename = "星辰"\n\tCodenameEN = "Starlight"\n)\n',
                encoding="utf-8",
            )
            (rn_dir / "v9.9.9.md").write_text(
                "# MangaAlpha v9.9.9（代号：星辰 / Starlight）\n\n`v9.9.9` 发布说明。\n",
                encoding="utf-8",
            )
            _run(["git", "add", "internal/buildinfo/buildinfo.go", "docs/release-notes/v9.9.9.md"], cwd=clone)
            _run(["git", "commit", "-q", "-m", "docs: minor release notes with forbidden codename"], cwd=clone)
            _run(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)
            _run(["git", "tag", "v9.9.9"], cwd=clone)
            sha1 = _run(["git", "rev-parse", "v9.9.9^{commit}"], cwd=clone).stdout.strip()
            gate_attestation.record_attested_receipt(
                clone, "fast_ci", "PASS", _valid_fast_ci_metrics(), commit=sha1, runner="scripts/verify-fast-ci.sh", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone, "go_race", "PASS", {"full_suite": True, "packages_passed": 2}, commit=sha1, runner="scripts/go-test-race.sh", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone, "local_real_upgrade_canary", "PASS", _valid_canary_metrics(), commit=sha1, runner="verify-local-upgrade-canary", receipts_dir=receipts
            )
            waiver_env = dict(
                base_env,
                MA_PREPUSH_GITHUB_RUNS_JSON=_mock_github_runs_json(sha1),
                MA_GATE_WAIVER_APPROVED_BY_USER="1",
                MA_GATE_WAIVER_REASON="Lock 2.3 codename check must remain non-waivable",
            )
            r_blocked = _run(["git", "push", "origin", "v9.9.9"], cwd=clone, env=waiver_env, check=False)
            self.assertNotEqual(r_blocked.returncode, 0, "Lock 2.3 must block codename on non-major release notes")
            self.assertIn("LOCK 2.3", r_blocked.stderr)
            self.assertIn("vX.0.0", r_blocked.stderr)

            # 2) Clean minor tag v9.9.9 (no codename) -> PASSES
            (rn_dir / "v9.9.9.md").write_text("# MangaAlpha v9.9.9\n\n`v9.9.9` 常规更新说明。\n", encoding="utf-8")
            _run(["git", "add", "docs/release-notes/v9.9.9.md"], cwd=clone)
            _run(["git", "commit", "-q", "-m", "docs: clean minor release notes"], cwd=clone)
            _run(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)
            _run(["git", "tag", "-f", "v9.9.9"], cwd=clone)
            sha2 = _run(["git", "rev-parse", "v9.9.9^{commit}"], cwd=clone).stdout.strip()
            gate_attestation.record_attested_receipt(
                clone, "fast_ci", "PASS", _valid_fast_ci_metrics(), commit=sha2, runner="scripts/verify-fast-ci.sh", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone, "go_race", "PASS", {"full_suite": True, "packages_passed": 2}, commit=sha2, runner="scripts/go-test-race.sh", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone, "local_real_upgrade_canary", "PASS", _valid_canary_metrics(), commit=sha2, runner="verify-local-upgrade-canary", receipts_dir=receipts
            )
            r_minor_ok = _run(
                ["git", "push", "origin", "v9.9.9"],
                cwd=clone,
                env=dict(base_env, MA_PREPUSH_GITHUB_RUNS_JSON=_mock_github_runs_json(sha2)),
                check=False,
            )
            self.assertEqual(r_minor_ok.returncode, 0, r_minor_ok.stderr)

            # 3) First major tag v5.0.0 WITH codename -> ALLOWED
            (bi_dir / "buildinfo.go").write_text(
                'package buildinfo\nvar Version = "v5.0.0"\nconst (\n\tCodename = "星辰"\n\tCodenameEN = "Starlight"\n)\n',
                encoding="utf-8",
            )
            (rn_dir / "v5.0.0.md").write_text(
                "# MangaAlpha v5.0.0（代号：星辰 / Starlight）\n\n`v5.0.0` 大版本首发。\n",
                encoding="utf-8",
            )
            _run(["git", "add", "internal/buildinfo/buildinfo.go", "docs/release-notes/v5.0.0.md"], cwd=clone)
            _run(["git", "commit", "-q", "-m", "docs: major v5.0.0 release notes with codename"], cwd=clone)
            _run(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)
            _run(["git", "tag", "v5.0.0"], cwd=clone)
            sha3 = _run(["git", "rev-parse", "v5.0.0^{commit}"], cwd=clone).stdout.strip()
            gate_attestation.record_attested_receipt(
                clone, "fast_ci", "PASS", _valid_fast_ci_metrics(), commit=sha3, runner="scripts/verify-fast-ci.sh", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone, "go_race", "PASS", {"full_suite": True, "packages_passed": 2}, commit=sha3, runner="scripts/go-test-race.sh", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone, "local_real_upgrade_canary", "PASS", _valid_canary_metrics(), commit=sha3, runner="verify-local-upgrade-canary", receipts_dir=receipts
            )
            r_major_ok = _run(
                ["git", "push", "origin", "v5.0.0"],
                cwd=clone,
                env=dict(base_env, MA_PREPUSH_GITHUB_RUNS_JSON=_mock_github_runs_json(sha3)),
                check=False,
            )
            self.assertEqual(r_major_ok.returncode, 0, r_major_ok.stderr)
            self.assertIn("[PRE-PUSH PASS][LAYER 2]", r_major_ok.stderr)

    def test_pre_push_lock_0_blocks_vtag_overwrite_and_delete_with_explicit_break_glass(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-prepush-lock0-") as td:
            root = Path(td)
            bare, clone, receipts, denylist = self._setup_clone_with_hook(root)
            base_env = _git_env({
                "MA_GATE_RECEIPTS_DIR": str(receipts),
                "MA_PRIVACY_DENYLIST_FILE": str(denylist),
            })

            # Advance main by one commit and push main.
            (clone / "README.md").write_text("# Demo Repo v2\n", encoding="utf-8")
            _run(["git", "add", "README.md"], cwd=clone)
            _run(["git", "commit", "-q", "-m", "docs: advance main"], cwd=clone)
            _run(["git", "push", "-q", "origin", "main"], cwd=clone, env=base_env)
            new_sha = _run(["git", "rev-parse", "HEAD"], cwd=clone).stdout.strip()
            tag_env = dict(base_env, MA_PREPUSH_GITHUB_RUNS_JSON=_mock_github_runs_json(new_sha))

            # 1. Brand-new v* tag (v9.9.9) passes Lock 0 and enters Layer 2 (blocked by missing receipts, NOT Lock 0).
            _run(["git", "tag", "v9.9.9"], cwd=clone)
            r_new = _run(["git", "push", "origin", "v9.9.9"], cwd=clone, env=tag_env, check=False)
            self.assertNotEqual(r_new.returncode, 0)
            self.assertNotIn("LOCK 0", r_new.stderr)
            self.assertIn("[LAYER 2]", r_new.stderr)

            # 2. Overwriting existing remote v9.9.8 MUST be blocked by Lock 0 even with MA_GATE_WAIVER_*!
            _run(["git", "tag", "-f", "v9.9.8", new_sha], cwd=clone)
            waiver_only_env = dict(
                tag_env,
                MA_GATE_WAIVER_APPROVED_BY_USER="1",
                MA_GATE_WAIVER_REASON="MA_GATE_WAIVER must NEVER unlock Lock 0",
            )
            r_ow_blocked = _run(["git", "push", "-f", "origin", "v9.9.8"], cwd=clone, env=waiver_only_env, check=False)
            self.assertNotEqual(r_ow_blocked.returncode, 0, "Lock 0 must block force-overwriting remote v9.9.8")
            self.assertIn("[LOCK 0]", r_ow_blocked.stderr)
            self.assertIn("overwrite", r_ow_blocked.stderr)

            # 2b. Partial Lock 0 break-glass (missing reason, whitespace reason, or missing =1) MUST stay blocked!
            for partial in (
                {"MA_ALLOW_TAG_REWRITE_APPROVED_BY_USER": "1"},
                {"MA_ALLOW_TAG_REWRITE_APPROVED_BY_USER": "1", "MA_ALLOW_TAG_REWRITE_REASON": "   \n\t  "},
                {"MA_ALLOW_TAG_REWRITE_REASON": "missing approval flag"},
            ):
                r_part = _run(
                    ["git", "push", "-f", "origin", "v9.9.8"],
                    cwd=clone,
                    env=dict(tag_env, **partial),
                    check=False,
                )
                self.assertNotEqual(r_part.returncode, 0, f"partial break-glass {partial} must remain blocked")
                self.assertIn("[LOCK 0]", r_part.stderr)

            # 2c. Stale local cache (remote_oid = 000... on stdin) MUST still be caught via ls-remote!
            stale_proc = subprocess.run(
                [str(clone / "scripts" / "git-hooks" / "pre-push"), "origin", str(bare)],
                input=f"refs/tags/v9.9.8 {new_sha} refs/tags/v9.9.8 {'0' * 40}\n",
                cwd=str(clone),
                env=tag_env,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
                check=False,
            )
            self.assertNotEqual(stale_proc.returncode, 0, "Lock 0 ls-remote fallback must catch stale-cache overwrite")
            self.assertIn("[LOCK 0]", stale_proc.stderr)
            self.assertIn("overwrite", stale_proc.stderr)

            # 3. Deleting existing remote v9.9.8 MUST be blocked by Lock 0 even with MA_GATE_WAIVER_*!
            r_del_blocked = _run(
                ["git", "push", "origin", ":refs/tags/v9.9.8"],
                cwd=clone,
                env=waiver_only_env,
                check=False,
            )
            self.assertNotEqual(r_del_blocked.returncode, 0, "Lock 0 must block deleting remote v9.9.8")
            self.assertIn("[LOCK 0]", r_del_blocked.stderr)
            self.assertIn("delete", r_del_blocked.stderr)
            self.assertIn("v9.9.8", _run(["git", "tag", "-l"], cwd=bare).stdout.splitlines())

            # 4. Dual Lock 0 break-glass unlocks overwrite (still runs Layer 2!) and delete cleanly!
            lock0_unlock = {
                "MA_ALLOW_TAG_REWRITE_APPROVED_BY_USER": "1",
                "MA_ALLOW_TAG_REWRITE_REASON": "Maintainer explicitly approved test tag rewrite",
            }
            # 4a. Overwrite unlocked at Lock 0 still requires Layer 2 receipts (or 2A waiver).
            r_ow_layer2 = _run(
                ["git", "push", "-f", "origin", "v9.9.8"],
                cwd=clone,
                env=dict(tag_env, **lock0_unlock),
                check=False,
            )
            self.assertNotEqual(r_ow_layer2.returncode, 0)
            self.assertIn("LOCK 0 TAG REWRITE BREAK-GLASS ACTIVE", r_ow_layer2.stderr)
            self.assertIn("[LAYER 2]", r_ow_layer2.stderr)

            # With receipts attested on new_sha, unlocked overwrite succeeds.
            gate_attestation.record_attested_receipt(
                clone, "fast_ci", "PASS", _valid_fast_ci_metrics(), commit=new_sha, runner="scripts/verify-fast-ci.sh", receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                clone, "local_real_upgrade_canary", "PASS", _valid_canary_metrics(), commit=new_sha, runner="verify-local-upgrade-canary", receipts_dir=receipts
            )
            r_ow_ok = _run(
                ["git", "push", "-f", "origin", "v9.9.8"],
                cwd=clone,
                env=dict(tag_env, **lock0_unlock),
                check=False,
            )
            self.assertEqual(r_ow_ok.returncode, 0, r_ow_ok.stderr)
            self.assertIn("LOCK 0 TAG REWRITE BREAK-GLASS ACTIVE", r_ow_ok.stderr)

            # 4b. Delete unlocked at Lock 0 succeeds without triggering Layer 2.
            r_del_ok = _run(
                ["git", "push", "origin", ":refs/tags/v9.9.8"],
                cwd=clone,
                env=dict(base_env, **lock0_unlock),
                check=False,
            )
            self.assertEqual(r_del_ok.returncode, 0, r_del_ok.stderr)
            self.assertIn("LOCK 0 TAG REWRITE BREAK-GLASS ACTIVE", r_del_ok.stderr)
            self.assertNotIn("v9.9.8", _run(["git", "tag", "-l"], cwd=bare).stdout.splitlines())

            # 5. Non-v* branch & non-v* tag push/overwrite/delete are unaffected by Lock 0.
            _run(["git", "checkout", "-q", "-b", "feat/temp"], cwd=clone)
            _run(["git", "push", "-q", "origin", "feat/temp"], cwd=clone, env=base_env)
            r_del_branch = _run(["git", "push", "origin", ":refs/heads/feat/temp"], cwd=clone, env=base_env, check=False)
            self.assertEqual(r_del_branch.returncode, 0, r_del_branch.stderr)

            _run(["git", "tag", "demo-tag"], cwd=clone)
            _run(["git", "push", "-q", "origin", "demo-tag"], cwd=clone, env=base_env)
            r_del_nonv = _run(["git", "push", "origin", ":refs/tags/demo-tag"], cwd=clone, env=base_env, check=False)
            self.assertEqual(r_del_nonv.returncode, 0, r_del_nonv.stderr)

    def test_pre_push_verifies_decisions_ledger_when_present(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-prepush-dec-") as td:
            root = Path(td)
            _, clone, receipts, denylist = self._setup_clone_with_hook(root)
            base_env = _git_env({
                "MA_GATE_RECEIPTS_DIR": str(receipts),
                "MA_PRIVACY_DENYLIST_FILE": str(denylist),
            })

            # Install verify-decisions.py and a valid docs/DECISIONS.md + Go source into clone.
            shutil.copy2(SCRIPTS_DIR / "verify-decisions.py", clone / "scripts" / "verify-decisions.py")
            (clone / "docs").mkdir(exist_ok=True)
            (clone / "pkg").mkdir(exist_ok=True)
            (clone / "docs" / "INVARIANTS.md").write_text("# Inv\n[DECISIONS.md](DECISIONS.md)\n", encoding="utf-8")
            (clone / "pkg" / "cfg.go").write_text("package pkg\nconst limitA = 42\n", encoding="utf-8")
            ud = "\n".join(f"- **UD-{i:02d}** 规则 {i}。" for i in range(1, 9))
            at = "\n".join(
                f"- **AT-{i:02d}** 阈值 {i}：`pkg/cfg.go: limitA = 42`"
                for i in range(1, 11)
            )
            (clone / "docs" / "DECISIONS.md").write_text(
                f"# Decisions\n\n## 一、 用户主权决策区（UD-01 ~ UD-08）\n\n{ud}\n\n"
                f"## 二、 AI 工程折中透明区（AT-01 ~ AT-10）\n\n{at}\n",
                encoding="utf-8",
            )
            _run(["git", "add", "."], cwd=clone)
            _run(["git", "commit", "-q", "-m", "docs: add valid decisions ledger"], cwd=clone)

            r_pass = _run(["git", "push", "origin", "main"], cwd=clone, env=base_env, check=False)
            self.assertEqual(r_pass.returncode, 0, r_pass.stderr)

            # Introduce constant drift -> branch push MUST be blocked by pre-push decisions check!
            (clone / "pkg" / "cfg.go").write_text("package pkg\nconst limitA = 99\n", encoding="utf-8")
            _run(["git", "add", "pkg/cfg.go"], cwd=clone)
            _run(["git", "commit", "-q", "-m", "feat: drift limitA"], cwd=clone)

            r_drift = _run(["git", "push", "origin", "main"], cwd=clone, env=base_env, check=False)
            self.assertNotEqual(r_drift.returncode, 0, "pre-push must block drifted docs/DECISIONS.md")
            self.assertIn("[PRE-PUSH BLOCKED][DECISIONS]", r_drift.stderr)
            self.assertIn("limitA", r_drift.stderr)

            # Restore valid constant, then delete docs/DECISIONS.md while verify-decisions.py remains -> MUST fail-closed!
            (clone / "pkg" / "cfg.go").write_text("package pkg\nconst limitA = 42\n", encoding="utf-8")
            (clone / "docs" / "DECISIONS.md").unlink()
            _run(["git", "add", "-A"], cwd=clone)
            _run(["git", "commit", "-q", "-m", "chore: accidentally delete DECISIONS.md"], cwd=clone)
            r_missing_doc = _run(["git", "push", "origin", "main"], cwd=clone, env=base_env, check=False)
            self.assertNotEqual(r_missing_doc.returncode, 0, "pre-push must fail-closed when docs/DECISIONS.md is deleted")
            self.assertIn("[PRE-PUSH BLOCKED][DECISIONS]", r_missing_doc.stderr)

            # Restore docs/DECISIONS.md, then delete scripts/verify-decisions.py -> MUST also fail-closed!
            (clone / "docs" / "DECISIONS.md").write_text(
                f"# Decisions\n\n## 一、 用户主权决策区（UD-01 ~ UD-08）\n\n{ud}\n\n"
                f"## 二、 AI 工程折中透明区（AT-01 ~ AT-10）\n\n{at}\n",
                encoding="utf-8",
            )
            (clone / "scripts" / "verify-decisions.py").unlink()
            _run(["git", "add", "-A"], cwd=clone)
            _run(["git", "commit", "-q", "-m", "chore: accidentally delete verify-decisions.py"], cwd=clone)
            r_missing_verifier = _run(["git", "push", "origin", "main"], cwd=clone, env=base_env, check=False)
            self.assertNotEqual(r_missing_verifier.returncode, 0, "pre-push must fail-closed when verify-decisions.py is deleted")
            self.assertIn("[PRE-PUSH BLOCKED][DECISIONS]", r_missing_verifier.stderr)


class TestArchV32FiveStageRoutingAutoBaseAndInheritanceTests(unittest.TestCase):
    def _run_gates(
        self,
        repo: Path,
        receipts_dir: Path,
        extra_args: list[str],
        *,
        env_extra: dict[str, str] | None = None,
    ) -> subprocess.CompletedProcess[str]:
        return _run(
            [
                sys.executable,
                str(GATES_TOOL),
                "--repo",
                str(repo),
                "--receipts-dir",
                str(receipts_dir),
                *extra_args,
            ],
            cwd=repo,
            env=_git_env(env_extra),
            check=False,
        )

    def test_five_stage_gcp_routing_include_exclude_and_include_release_gates_flag(self) -> None:
        # 1. Exact include/exclude matrix for compute_required_gcp_stages
        cases: list[tuple[list[str], list[str]]] = [
            # Excluded markdown, tests, buildinfo, static UI, perfbench, nested compose
            (["README.md", "docs/GUIDE.md", "docker/DOCKERHUB_README.md", "internal/extmeta/AGENTS.md"], []),
            (["internal/buildinfo/buildinfo.go", "internal/httpserver/static/ui/src/app.js"], []),
            (["internal/testutil/helper.go", "internal/testsqlplan/analyzer.go", "internal/perfbench/bench.go"], []),
            (["internal/database/store_test.go", "internal/bangumi/index_test.go"], []),
            (["internal/localfs/scan_test.go", "internal/localfs/sub/deep_test.go"], []),
            (["internal/importedcover/cover_test.go", "internal/netguard/ssrf_test.go"], []),
            (["android/src/test/RootTest.kt", "android/app/src/test/UnitTest.kt", "android/app/src/androidTest/InstrTest.kt"], []),
            (["android/app/src/testStandard/java/FooTest.kt", "android/app/src/testEink/java/BarTest.kt"], []),
            (["web/reader/root.test.ts", "web/reader/host/bubble.test.cjs", "web/reader/tests/a.ts", "web/reader/host/tests/b.ts"], []),
            (["web/reader/bubble.e2e.py", "web/reader/sub/swipe.e2e.py", "web/reader/e2e_harness.py"], []),
            (["docs/examples/docker-compose.yml"], []),
            # 6 Go fuzz packages' *_test.go trigger ONLY their own go-fuzz:<pkg> (excluded from soak/docker & sibling fuzzers)
            (["internal/archive/fuzz_test.go"], ["go-fuzz:archive"]),
            (["internal/cjk/cjk_unicode_test.go"], ["go-fuzz:cjk"]),
            (["internal/extmeta/fuzz_test.go"], ["go-fuzz:extmeta"]),
            (["internal/kobo/fuzz_test.go"], ["go-fuzz:kobo"]),
            (["internal/einkimg/fuzz_test.go"], ["go-fuzz:kobo"]),
            (["internal/einkimg/pipeline.go"], ["go-fuzz:kobo", "soak", "resource-matrix", "docker"]),
            (["internal/natsort/fuzz_test.go"], ["go-fuzz:natsort"]),
            (["internal/cd2watch/proto_fuzz_test.go"], ["go-fuzz:cd2watch"]),
            # 3 non-fuzz dep packages' prod .go trigger only their dependent go-fuzz:* + soak + docker
            (["internal/localfs/scan.go"], ["go-fuzz:archive", "go-fuzz:kobo", "go-fuzz:cd2watch", "soak", "docker"]),
            (["internal/importedcover/cover.go"], ["go-fuzz:archive", "soak", "docker"]),
            (["internal/netguard/ssrf.go"], ["go-fuzz:extmeta", "soak", "docker"]),
            (["internal/cryptwrap/decorator.go"], ["go-fuzz:archive", "go-fuzz:kobo", "soak", "resource-matrix", "docker"]),
            (["internal/cryptwrap/cryptwrap_test.go"], []),
            (["internal/gdrive/client.go"], ["go-fuzz:archive", "go-fuzz:kobo", "soak", "resource-matrix", "docker"]),
            (["internal/gdrive/gdrive_test.go"], []),
            (["internal/remotemount/manager.go"], ["go-fuzz:archive", "go-fuzz:kobo", "soak", "resource-matrix", "docker"]),
            (["internal/remotemount/remotemount_test.go"], []),
            # cpp-fuzz vs jni/tests calibration: fuzz_*.cpp -> cpp-fuzz only; host_*/test_*/*_test.cpp -> []
            (["android/app/src/main/jni/bubble_detector_core.cpp"], ["cpp-fuzz", "apk"]),
            (["android/app/src/main/jni/bubble_core.cpp"], ["cpp-fuzz", "apk"]),
            (["android/app/src/main/jni/tests/fuzz_bubble_detector.cpp"], ["cpp-fuzz"]),
            (["android/app/src/main/jni/tests/fuzz_spatial_color_filter.cpp"], ["cpp-fuzz"]),
            (["android/app/src/main/jni/tests/host_bubble_detector_test.cpp"], []),
            (["android/app/src/main/jni/tests/host_filter_golden_test.cpp"], []),
            (["custom/jni/tests/test_unit.cpp"], []),
            # soak / resource-matrix routing
            (["cmd/perfseed/main.go"], ["soak", "resource-matrix"]),
            (["scripts/heavy-verify/soak_and_chaos.py"], ["soak"]),
            (["scripts/heavy-verify/resource_matrix_runner.py"], ["resource-matrix"]),
            # Direct fuzz dependencies + resource-matrix:
            # - internal/bangumi/** -> go-fuzz:extmeta (+ soak + resource-matrix + docker), excluding *_test.go
            (["internal/bangumi/magazine.go"], ["go-fuzz:extmeta", "soak", "resource-matrix", "docker"]),
            (["internal/bangumi/magazine_test.go"], []),
            # - internal/httpserver/{kobo*,server,auth*}.go, internal/database/**, internal/cache/**, internal/id/** -> go-fuzz:kobo
            (["internal/httpserver/kobo.go"], ["go-fuzz:kobo", "soak", "docker"]),
            (["internal/httpserver/kobo_sync.go"], ["go-fuzz:kobo", "soak", "docker"]),
            (["internal/httpserver/server.go"], ["go-fuzz:kobo", "soak", "docker"]),
            (["internal/httpserver/auth_middleware.go"], ["go-fuzz:kobo", "soak", "resource-matrix", "docker"]),
            (["internal/httpserver/kobo_test.go", "internal/httpserver/auth_test.go"], []),
            (["internal/httpserver/static/ui/src/00-core.js"], []),
            (["internal/database/kobo.go"], ["go-fuzz:kobo", "soak", "resource-matrix", "docker"]),
            (["internal/database/store.go"], ["go-fuzz:kobo", "soak", "resource-matrix", "docker"]),
            (["internal/database/models.go"], ["go-fuzz:archive", "go-fuzz:kobo", "soak", "resource-matrix", "docker"]),
            (["internal/cache/cache.go"], ["go-fuzz:kobo", "soak", "resource-matrix", "docker"]),
            (["internal/cache/cache_test.go"], []),
            (["internal/id/tsid.go"], ["go-fuzz:kobo", "soak", "docker"]),
            (["internal/id/tsid_test.go"], []),
            # soak + resource-matrix + docker vs soak + docker only
            (["cmd/server/main.go"], ["soak", "resource-matrix", "docker"]),
            (["internal/scanner/manager.go"], ["soak", "docker"]),
            # docker-only
            (["Dockerfile"], ["docker"]),
            (["Dockerfile.arm64"], ["docker"]),
            ([".dockerignore"], ["docker"]),
            (["./.dockerignore"], ["docker"]),
            (["docker-compose.yml"], ["docker"]),
            (["./docker-compose.prod.yml"], ["docker"]),
            (["docker/entrypoint.sh"], ["docker"]),
            (["scripts/build-bubble-wasm.sh"], ["docker"]),
            (["tests/contracts/eink_offload/schema_manifest.json"], ["docker"]),
            (["tests/contracts/eink_offload/offload_fallback_headers.golden.json"], ["docker"]),
            # docker + apk
            (["scripts/heavy-verify/arm64_prod_and_apk.sh"], ["docker", "apk"]),
            (["scripts/build-reader.sh"], ["docker", "apk"]),
            # apk-only
            (["android/app/src/main/Main.kt"], ["apk"]),
            (["mobile/bridge.go"], ["apk"]),
            (["mobile/bridge_test.go"], []),
            (["web/reader/host/App.ts"], ["apk"]),
            (["models/micro.mabm"], ["apk"]),
            (["scripts/lib/android_harness/smoke_runner.py"], ["apk"]),
            (["scripts/verify-android-emu-smoke.sh"], ["apk"]),
            # go.mod / go.sum -> all 6 go-fuzz:* + soak + resource-matrix + docker + apk (not cpp-fuzz)
            (["go.mod"], [*gate_attestation.GCP_GO_FUZZ_SUBSTAGES, "soak", "resource-matrix", "docker", "apk"]),
            (["go.sum"], [*gate_attestation.GCP_GO_FUZZ_SUBSTAGES, "soak", "resource-matrix", "docker", "apk"]),
            # run-all.sh -> all 11 stages
            (["scripts/heavy-verify/run-all.sh"], list(gate_attestation.GCP_STAGE_ORDER)),
        ]
        for files, expected_stages in cases:
            with self.subTest(files=files):
                got_stages, reasons = gate_attestation.compute_required_gcp_stages(files)
                self.assertEqual(got_stages, expected_stages, f"files={files} reasons={reasons}")

        for stage in ("go-fuzz:kobo", "soak", "resource-matrix", "docker"):
            self.assertIn(
                "internal/einkimg/**",
                gate_attestation.GCP_STAGE_PATH_RULES[stage]["include"],
                f"stage {stage} include list must explicitly contain internal/einkimg/**",
            )
        go_fuzz_runner_src = (SCRIPTS_DIR / "heavy-verify" / "go_fuzz_runner.sh").read_text(encoding="utf-8")
        self.assertIn("./internal/einkimg:FuzzEinkOffloadPipeline", go_fuzz_runner_src)
        for stage in ("go-fuzz:archive", "go-fuzz:kobo", "resource-matrix"):
            self.assertIn(
                "internal/remotemount/**",
                gate_attestation.GCP_STAGE_PATH_RULES[stage]["include"],
                f"stage {stage} include list must explicitly contain internal/remotemount/**",
            )
            self.assertIn(
                "internal/remotemount/**/*_test.go",
                gate_attestation.GCP_STAGE_PATH_RULES[stage]["exclude"],
                f"stage {stage} exclude list must explicitly contain internal/remotemount/**/*_test.go",
            )
        self.assertTrue(
            any(pat.match("internal/remotemount/manager.go") for pat in gate_attestation.COMPILED_GATE_RULES["go_race"]),
            "internal/remotemount/manager.go must trigger go_race",
        )
        self.assertIn("./internal/remotemount:FuzzRemoteMountCursorAndManifest", go_fuzz_runner_src)

        # 2. --include-release-gates (pre-tag) and prerelease tag behavior via CLI
        with tempfile.TemporaryDirectory(prefix="ma-v32-stages-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            receipts = root / "receipts"
            base = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            (repo / "cmd" / "perfseed").mkdir(parents=True)
            (repo / "cmd" / "perfseed" / "main.go").write_text("package main\n", encoding="utf-8")
            _run(["git", "add", "."], cwd=repo)
            _run(["git", "commit", "-q", "-m", "feat: perfseed"], cwd=repo)
            c1 = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            # Without --tag and without --include-release-gates -> no gcp_arm64_heavy, no canary
            r_dev = json.loads(self._run_gates(repo, receipts, ["--base", base, "--head", c1, "--json"]).stdout)
            self.assertEqual(r_dev["required_gates"], ["fast_ci", "go_race"])
            self.assertEqual(r_dev["required_gcp_stages"], [])
            self.assertEqual(r_dev["recommended_gcp_skip_flags"], [])

            # Prerelease tag without --include-release-gates -> no gcp_arm64_heavy
            r_rc = json.loads(
                self._run_gates(repo, receipts, ["--base", base, "--head", c1, "--tag", "v4.7.0-rc.1", "--json"]).stdout
            )
            self.assertNotIn("gcp_arm64_heavy", r_rc["required_gates"])
            self.assertEqual(r_rc["required_gcp_stages"], [])

            # --include-release-gates without --tag -> enables gcp_arm64_heavy + canary with soak + resource-matrix!
            r_pre = json.loads(
                self._run_gates(
                    repo, receipts, ["--base", base, "--head", c1, "--include-release-gates", "--json"]
                ).stdout
            )
            self.assertEqual(
                r_pre["required_gates"],
                ["fast_ci", "go_race", "gcp_arm64_heavy", "local_real_upgrade_canary"],
            )
            self.assertEqual(r_pre["required_gcp_stages"], ["soak", "resource-matrix"])
            self.assertEqual(
                r_pre["recommended_gcp_skip_flags"],
                ["--skip-go-fuzz", "--skip-cpp-fuzz", "--skip-docker", "--skip-apk"],
            )
            self.assertEqual(
                r_pre["gate_commands"]["gcp_arm64_heavy"],
                "run-release-heavy-verify.sh --skip-go-fuzz --skip-cpp-fuzz --skip-docker --skip-apk",
            )

            # Touch run-all.sh -> all 10 stages required -> recommended_gcp_skip_flags=[], cmd uses --auto
            (repo / "scripts" / "heavy-verify").mkdir(parents=True)
            (repo / "scripts" / "heavy-verify" / "run-all.sh").write_text("#!/bin/sh\n", encoding="utf-8")
            _run(["git", "add", "."], cwd=repo)
            _run(["git", "commit", "-q", "-m", "chore: heavy verify runner"], cwd=repo)
            c2 = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            r_all10 = json.loads(
                self._run_gates(repo, receipts, ["--base", c1, "--head", c2, "--tag", "v4.8.0", "--json"]).stdout
            )
            self.assertEqual(r_all10["required_gcp_stages"], list(gate_attestation.GCP_STAGE_ORDER))
            self.assertEqual(r_all10["recommended_gcp_skip_flags"], [])
            self.assertEqual(r_all10["gate_commands"]["gcp_arm64_heavy"], "run-release-heavy-verify.sh --auto")

    def test_resolve_prev_published_release_tag_four_priority_levels_and_cli_auto_base(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-v32-autobase-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            receipts = root / "receipts"

            # Priority 2: 0 historical formal tags -> fast-returns "" without gh or env vars!
            no_gh_bin = root / "no-gh-bin"
            no_gh_bin.mkdir()
            for tool in ("git", "python3"):
                found = shutil.which(tool)
                if found:
                    os.symlink(found, no_gh_bin / tool)
            r_zero = self._run_gates(
                repo,
                receipts,
                ["--auto-base", "--tag", "v4.6.0", "--json"],
                env_extra={"PATH": str(no_gh_bin)},
            )
            self.assertEqual(r_zero.returncode, 0, r_zero.stderr)
            self.assertEqual(json.loads(r_zero.stdout)["resolved_base"], "")

            # Create v4.5.9, v4.6.0, and abandoned v4.7.0 locally
            _run(["git", "tag", "v4.5.9"], cwd=repo)
            (repo / "a.txt").write_text("4.6.0\n", encoding="utf-8")
            _run(["git", "add", "a.txt"], cwd=repo)
            _run(["git", "commit", "-q", "-m", "release v4.6.0"], cwd=repo)
            _run(["git", "tag", "v4.6.0"], cwd=repo)

            (repo / "internal" / "database").mkdir(parents=True)
            (repo / "internal" / "database" / "x.go").write_text("package database\n", encoding="utf-8")
            _run(["git", "add", "."], cwd=repo)
            _run(["git", "commit", "-q", "-m", "abandoned v4.7.0"], cwd=repo)
            _run(["git", "tag", "v4.7.0"], cwd=repo)

            (repo / "docs").mkdir(parents=True)
            (repo / "docs" / "notes.md").write_text("# v4.7.1\n", encoding="utf-8")
            _run(["git", "add", "."], cwd=repo)
            _run(["git", "commit", "-q", "-m", "docs v4.7.1"], cwd=repo)
            head_sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            # CLI mutual exclusion: --auto-base + --base -> exit 2
            r_mutex = self._run_gates(repo, receipts, ["--auto-base", "--base", "v4.6.0", "--json"])
            self.assertEqual(r_mutex.returncode, 2)
            self.assertIn("mutually exclusive", r_mutex.stderr)

            # Priority 1 (JSON env): skips draft v4.7.0, prerelease v4.6.1, non-formal v04.6.9; selects v4.6.0 even out-of-order!
            releases_payload = [
                {"tag_name": "v4.7.0", "draft": True, "prerelease": False},
                {"tag_name": "v4.6.9", "draft": False, "prerelease": True},
                {"tag_name": "v4.7.0-rc.1", "draft": False, "prerelease": False},
                {"tag_name": "v04.6.5", "draft": False, "prerelease": False},
                {"tag_name": "v4.5.9", "draft": False, "prerelease": False},
                {"tag_name": "v4.6.0", "draft": False, "prerelease": False},
                {"tag_name": "v4.7.1", "draft": False, "prerelease": False},
            ]
            # With --tag v4.7.1 -> picks v4.6.0 (and sees internal/database/x.go changed since v4.6.0!)
            r_p1 = self._run_gates(
                repo,
                receipts,
                ["--auto-base", "--head", head_sha, "--tag", "v4.7.1", "--json"],
                env_extra={"MA_PREPUSH_GITHUB_RELEASES_JSON": json.dumps(releases_payload)},
            )
            self.assertEqual(r_p1.returncode, 0, r_p1.stderr)
            d_p1 = json.loads(r_p1.stdout)
            self.assertEqual(d_p1["resolved_base"], "v4.6.0")
            self.assertIn("internal/database/x.go", d_p1["changed_files"])
            self.assertEqual(d_p1["required_gcp_stages"], ["go-fuzz:kobo", "soak", "resource-matrix", "docker"])

            # Without --tag (pre-tag check via MA_GITHUB_RELEASES_FILE) -> picks highest published (v4.6.0 if v4.7.1 not published)
            rel_file = root / "releases.json"
            rel_file.write_text(
                json.dumps([
                    {"tag_name": "v4.7.0", "draft": True, "prerelease": False},
                    {"tag_name": "v4.6.0", "draft": False, "prerelease": False},
                ]),
                encoding="utf-8",
            )
            r_p1_file = self._run_gates(
                repo,
                receipts,
                ["--auto-base", "--head", head_sha, "--include-release-gates", "--json"],
                env_extra={"MA_GITHUB_RELEASES_FILE": str(rel_file)},
            )
            self.assertEqual(r_p1_file.returncode, 0, r_p1_file.stderr)
            self.assertEqual(json.loads(r_p1_file.stdout)["resolved_base"], "v4.6.0")

            # Priority 1 empty [] -> resolved_base == ""
            r_empty = self._run_gates(
                repo,
                receipts,
                ["--auto-base", "--tag", "v4.7.1", "--json"],
                env_extra={"MA_GITHUB_RELEASES_JSON": "[]"},
            )
            self.assertEqual(r_empty.returncode, 0, r_empty.stderr)
            self.assertEqual(json.loads(r_empty.stdout)["resolved_base"], "")

            # Priority 1 fail-closed: invalid JSON, non-list JSON, missing file, and missing local tag -> exit 2!
            for label, bad_env, expect_err in (
                ("bad_json", {"MA_PREPUSH_GITHUB_RELEASES_JSON": "{broken"}, "Invalid JSON"),
                ("non_list", {"MA_GITHUB_RELEASES_JSON": '{"message":"bad creds"}'}, "JSON array"),
                ("missing_file", {"MA_PREPUSH_GITHUB_RELEASES_FILE": str(root / "nope.json")}, "does not exist"),
                (
                    "missing_local_tag",
                    {"MA_PREPUSH_GITHUB_RELEASES_JSON": json.dumps([{"tag_name": "v4.6.5", "draft": False, "prerelease": False}])},
                    "git fetch --tags origin",
                ),
            ):
                with self.subTest(case=label):
                    r_bad = self._run_gates(repo, receipts, ["--auto-base", "--tag", "v4.7.1", "--json"], env_extra=bad_env)
                    self.assertEqual(r_bad.returncode, 2, f"expected exit 2 for {label}, got {r_bad.returncode}")
                    self.assertIn(expect_err, r_bad.stderr)

            # Priority 3: MA_PREPUSH_GITHUB_RUNS_JSON -> falls back to local semver tag v4.7.0
            r_p3 = self._run_gates(
                repo,
                receipts,
                ["--auto-base", "--tag", "v4.7.1", "--json"],
                env_extra={"MA_PREPUSH_GITHUB_RUNS_JSON": _mock_github_runs_json(head_sha)},
            )
            self.assertEqual(r_p3.returncode, 0, r_p3.stderr)
            self.assertEqual(json.loads(r_p3.stdout)["resolved_base"], "v4.7.0")

            # Priority 3 via allow_git_tag_fallback=True
            self.assertEqual(
                gate_attestation.resolve_prev_published_release_tag(repo, "v4.7.1", allow_git_tag_fallback=True),
                "v4.7.0",
            )

            # Priority 4: No env vars + historical local tags exist -> calls `gh api` fail-closed!
            r_p4_nogh = self._run_gates(
                repo,
                receipts,
                ["--auto-base", "--tag", "v4.7.1", "--json"],
                env_extra={"PATH": str(no_gh_bin)},
            )
            self.assertEqual(r_p4_nogh.returncode, 2)
            self.assertIn("gh", r_p4_nogh.stderr.lower())

            # Fake `gh` returning published v4.6.0 & draft v4.7.0 -> selects v4.6.0!
            gh_bin = root / "fake-gh-bin"
            gh_bin.mkdir()
            for tool in ("git", "python3"):
                found = shutil.which(tool)
                if found:
                    os.symlink(found, gh_bin / tool)
            fake_gh = gh_bin / "gh"
            fake_gh.write_text(
                "#!/usr/bin/env python3\n"
                "import json, sys\n"
                "assert sys.argv[1] == 'api' and 'releases?per_page=100' in sys.argv[2], sys.argv\n"
                "print(json.dumps([\n"
                "  {'tag_name': 'v4.7.0', 'draft': True, 'prerelease': False},\n"
                "  {'tag_name': 'v4.6.0', 'draft': False, 'prerelease': False},\n"
                "]))\n",
                encoding="utf-8",
            )
            os.chmod(fake_gh, 0o755)
            r_p4_ok = self._run_gates(
                repo,
                receipts,
                ["--auto-base", "--tag", "v4.7.1", "--json"],
                env_extra={"PATH": str(gh_bin)},
            )
            self.assertEqual(r_p4_ok.returncode, 0, r_p4_ok.stderr)
            self.assertEqual(json.loads(r_p4_ok.stdout)["resolved_base"], "v4.6.0")

            # P1-1: Without --tag, exclude published tags coinciding with --head or descendants of --head.
            _run(["git", "tag", "v4.7.1", head_sha], cwd=repo)
            sha_460 = _run(["git", "rev-parse", "v4.6.0^{commit}"], cwd=repo).stdout.strip()
            sha_459 = _run(["git", "rev-parse", "v4.5.9^{commit}"], cwd=repo).stdout.strip()
            published_all = json.dumps([
                {"tag_name": "v4.7.1", "draft": False, "prerelease": False},
                {"tag_name": "v4.7.0", "draft": True, "prerelease": False},
                {"tag_name": "v4.6.0", "draft": False, "prerelease": False},
                {"tag_name": "v4.5.9", "draft": False, "prerelease": False},
            ])
            # HEAD == v4.7.1 (published) with no --tag -> skips v4.7.1 and backtracks to v4.6.0!
            r_head_eq = self._run_gates(
                repo,
                receipts,
                ["--auto-base", "--head", "HEAD", "--include-release-gates", "--json"],
                env_extra={"MA_PREPUSH_GITHUB_RELEASES_JSON": published_all},
            )
            self.assertEqual(r_head_eq.returncode, 0, r_head_eq.stderr)
            d_head_eq = json.loads(r_head_eq.stdout)
            self.assertEqual(d_head_eq["resolved_base"], "v4.6.0")
            self.assertIn("internal/database/x.go", d_head_eq["changed_files"])

            # --head <v4.6.0 SHA> with no --tag -> skips descendant v4.7.1 and coinciding v4.6.0 -> selects v4.5.9!
            r_old_head = self._run_gates(
                repo,
                receipts,
                ["--auto-base", "--head", sha_460, "--include-release-gates", "--json"],
                env_extra={"MA_PREPUSH_GITHUB_RELEASES_JSON": published_all},
            )
            self.assertEqual(r_old_head.returncode, 0, r_old_head.stderr)
            self.assertEqual(json.loads(r_old_head.stdout)["resolved_base"], "v4.5.9")

            # --head <v4.5.9 SHA> with no --tag -> all published tags are >= head -> returns ""!
            r_oldest = self._run_gates(
                repo,
                receipts,
                ["--auto-base", "--head", sha_459, "--json"],
                env_extra={"MA_PREPUSH_GITHUB_RELEASES_JSON": published_all},
            )
            self.assertEqual(r_oldest.returncode, 0, r_oldest.stderr)
            self.assertEqual(json.loads(r_oldest.stdout)["resolved_base"], "")

            # Fail-closed preserved when a higher published tag is missing locally even with target_tag == ""!
            r_missing_higher = self._run_gates(
                repo,
                receipts,
                ["--auto-base", "--head", head_sha, "--json"],
                env_extra={
                    "MA_PREPUSH_GITHUB_RELEASES_JSON": json.dumps([
                        {"tag_name": "v4.7.2", "draft": False, "prerelease": False},
                        {"tag_name": "v4.6.0", "draft": False, "prerelease": False},
                    ])
                },
            )
            self.assertEqual(r_missing_higher.returncode, 2)
            self.assertIn("git fetch --tags origin", r_missing_higher.stderr)

            # Priority 2/3 local fallback also excludes head & descendants of head when target_tag == ""
            self.assertEqual(
                gate_attestation.resolve_prev_published_release_tag(
                    repo, "", head=head_sha, allow_git_tag_fallback=True
                ),
                "v4.7.0",
            )
            self.assertEqual(
                gate_attestation.resolve_prev_published_release_tag(
                    repo, "", head=sha_460, allow_git_tag_fallback=True
                ),
                "v4.5.9",
            )
            self.assertEqual(
                gate_attestation.resolve_prev_published_release_tag(
                    repo, "", head=sha_459, allow_git_tag_fallback=True
                ),
                "",
            )

    def test_ancestor_receipt_inheritance_eight_positive_and_negative_cases(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-v32-inherit-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            receipts = root / "receipts"
            base_sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            def commit_files(files: dict[str, str], msg: str) -> str:
                for rel, body in files.items():
                    p = repo / rel
                    p.parent.mkdir(parents=True, exist_ok=True)
                    p.write_text(body, encoding="utf-8")
                    _run(["git", "add", rel], cwd=repo)
                _run(["git", "commit", "-q", "-m", msg], cwd=repo)
                return _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            def attest_all_heavy_on_head(sha: str, *, gcp_skipped: list[str] | None = None) -> None:
                gate_attestation.record_attested_receipt(
                    repo, "fast_ci", "PASS", _valid_fast_ci_metrics(), commit=sha, receipts_dir=receipts
                )
                gate_attestation.record_attested_receipt(
                    repo, "local_real_upgrade_canary", "PASS", _valid_canary_metrics(), commit=sha, receipts_dir=receipts
                )
                gate_attestation.record_attested_receipt(
                    repo, "go_race", "PASS", _valid_go_race_metrics(packages_passed=1), commit=sha, receipts_dir=receipts
                )
                gate_attestation.record_attested_receipt(
                    repo,
                    "cpp_fuzz_60s",
                    "PASS",
                    {"fuzz_targets_passed": 2, "min_fuzz_seconds": 60, "crashes": 0},
                    commit=sha,
                    receipts_dir=receipts,
                )
                gate_attestation.record_attested_receipt(
                    repo,
                    "web_e2e_dual",
                    "PASS",
                    {"browsers": ["chromium", "webkit"], "suites_passed": 10, "suites_failed": 0},
                    commit=sha,
                    receipts_dir=receipts,
                )
                gate_attestation.record_attested_receipt(
                    repo,
                    "real_bubble_5a",
                    "PASS",
                    _valid_real_bubble_pass_metrics(),
                    commit=sha,
                    receipts_dir=receipts,
                )
                for slot, api, flav in (("api23:eink", 23, "eink"), ("api34:eink", 34, "eink"), ("api34:standard", 34, "standard")):
                    gate_attestation.merge_android_kvm_slot(
                        repo, slot, passed=True, slot_metrics={"sdk_int": api, "flavor": flav}, commit=sha, receipts_dir=receipts
                    )
                gate_attestation.record_attested_receipt(
                    repo,
                    "gcp_arm64_heavy",
                    "PASS",
                    {
                        "remote_exit_code": 0,
                        "cleanup_verified": True,
                        "summary_sha256": "a" * 64,
                        "fuzz_seconds": 180,
                        "passed_stages": [
                            s for s in gate_attestation.GCP_STAGE_ORDER if s not in set(gcp_skipped or [])
                        ],
                        "failed_stages": [],
                    },
                    commit=sha,
                    receipts_dir=receipts,
                )

            # Seed commit anc0 touching all domains and attesting all 8 gates
            anc0 = commit_files(
                {
                    "internal/database/store.go": "package database\n",
                    "android/app/src/main/jni/bubble_detector_core.cpp": "// v1\n",
                    "web/reader/host/BubbleHost.ts": "export const a = 1;\n",
                    "android/app/src/main/App.kt": "class App\n",
                },
                "feat: touch all domains",
            )
            attest_all_heavy_on_head(anc0, gcp_skipped=[])

            # Case 1 (Positive) + Case 2 (Negative NON_INHERITABLE_GATES):
            # Docs-only commit on top of anc0 inherits all 6 heavy gates, NEVER fast_ci / local_real_upgrade_canary!
            c_docs = commit_files({"docs/release-notes/v4.7.1.md": "# v4.7.1\n"}, "docs: release notes")
            res_c1 = self._run_gates(
                repo, receipts, ["--base", base_sha, "--head", c_docs, "--tag", "v4.7.1", "--verify-receipts", "--json"]
            )
            self.assertEqual(res_c1.returncode, 1)
            d_c1 = json.loads(res_c1.stdout)
            self.assertEqual(d_c1["missing_gates"], ["fast_ci", "local_real_upgrade_canary"])
            self.assertEqual(d_c1["failed_gates"], [])
            self.assertEqual(d_c1["missing_gcp_stages"], [])
            for g in ("go_race", "cpp_fuzz_60s", "web_e2e_dual", "real_bubble_5a", "android_kvm_smoke"):
                self.assertEqual(d_c1["inherited_gates"][g], anc0)
            self.assertEqual(
                d_c1["inherited_gates"]["gcp_arm64_heavy"],
                {
                    "go-fuzz:kobo": anc0,
                    "cpp-fuzz": anc0,
                    "soak": anc0,
                    "resource-matrix": anc0,
                    "docker": anc0,
                    "apk": anc0,
                },
            )

            # Attest ONLY fast_ci + canary on c_docs -> full PASS!
            gate_attestation.record_attested_receipt(
                repo, "fast_ci", "PASS", _valid_fast_ci_metrics(), commit=c_docs, receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                repo, "local_real_upgrade_canary", "PASS", _valid_canary_metrics(), commit=c_docs, receipts_dir=receipts
            )
            res_c1_ok = self._run_gates(
                repo, receipts, ["--base", base_sha, "--head", c_docs, "--tag", "v4.7.1", "--verify-receipts", "--json"]
            )
            self.assertEqual(res_c1_ok.returncode, 0, res_c1_ok.stdout + res_c1_ok.stderr)
            self.assertTrue(json.loads(res_c1_ok.stdout)["verified"])

            # Case 3 (Negative): Touching Go code invalidates go_race + soak/resource-matrix/docker, while untouched android/bubble/cpp inherit!
            c_go_edit = commit_files({"internal/database/store.go": "package database // edit\n"}, "fix: db")
            vr_c3 = gate_attestation.verify_receipts_with_details(
                receipts,
                c_go_edit,
                ["go_race", "cpp_fuzz_60s", "web_e2e_dual", "real_bubble_5a", "android_kvm_smoke", "gcp_arm64_heavy"],
                repo=repo,
                changed_files=[
                    "internal/database/store.go",
                    "android/app/src/main/jni/bubble_detector_core.cpp",
                    "web/reader/host/BubbleHost.ts",
                    "android/app/src/main/App.kt",
                ],
                base_ref=base_sha,
            )
            self.assertFalse(vr_c3["verified"])
            self.assertEqual(vr_c3["missing_gates"], ["go_race", "gcp_arm64_heavy"])
            self.assertEqual(vr_c3["missing_gcp_stages"], ["go-fuzz:kobo", "soak", "resource-matrix", "docker"])
            self.assertEqual(vr_c3["inherited_gates"]["android_kvm_smoke"], anc0)
            self.assertEqual(vr_c3["inherited_gates"]["real_bubble_5a"], anc0)
            self.assertEqual(vr_c3["inherited_gates"]["gcp_arm64_heavy"], {"cpp-fuzz": anc0, "apk": anc0})

            # Case 4 (Negative): Runner script changes invalidate inheritance via GATE_RUNNER_EXTRA_RULES!
            runner_cases = [
                ("scripts/go-test-race.sh", "go_race"),
                ("scripts/heavy-verify/run-all.sh", "cpp_fuzz_60s"),
                ("scripts/verify-web-e2e-dual.sh", "web_e2e_dual"),
                ("scripts/build-reader.sh", "web_e2e_dual"),
                ("scripts/lib/real_bubble_ratchet.py", "real_bubble_5a"),
                ("scripts/lib/android_harness/real_bubble_runner.py", "real_bubble_5a"),
                ("scripts/build-reader.sh", "real_bubble_5a"),
                ("scripts/verify-android-kvm-matrix.sh", "android_kvm_smoke"),
                ("scripts/verify-android-emu-smoke.sh", "android_kvm_smoke"),
                ("scripts/lib/android_harness/smoke_runner.py", "android_kvm_smoke"),
            ]
            for runner_rel, invalidated_gate in runner_cases:
                with self.subTest(runner=runner_rel, gate=invalidated_gate):
                    _run(["git", "checkout", "-q", anc0], cwd=repo)
                    c_run = commit_files({runner_rel: "# edited runner\n"}, f"chore: edit {runner_rel}")
                    vr = gate_attestation.verify_receipts_with_details(
                        receipts, c_run, [invalidated_gate], repo=repo, base_ref=base_sha
                    )
                    self.assertFalse(vr["verified"], f"editing {runner_rel} must invalidate {invalidated_gate}")
                    self.assertEqual(vr["missing_gates"], [invalidated_gate])

            # Case 5 (Negative — Anti-Masking Guard on <head_sha>):
            # Head has FAIL / PARTIAL / tampered HMAC / bad base metrics -> MUST FAIL and never inherit anc0!
            _run(["git", "checkout", "-q", anc0], cwd=repo)
            c_mask = commit_files({"docs/mask.md": "mask test\n"}, "docs: mask check")
            gate_attestation.record_attested_receipt(
                repo, "go_race", "FAIL", _valid_go_race_metrics(packages_passed=1, packages_failed=1), commit=c_mask, receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                repo, "real_bubble_5a", "PARTIAL", _valid_real_bubble_partial_metrics(), commit=c_mask, receipts_dir=receipts
            )
            _write_raw_signed_gate(
                repo,
                receipts,
                c_mask,
                "gcp_arm64_heavy",
                "PASS",
                {"remote_exit_code": 1, "cleanup_verified": True, "summary_sha256": "a" * 64, "skipped_stages": []},
            )
            vr_mask = gate_attestation.verify_receipts_with_details(
                receipts,
                c_mask,
                ["go_race", "real_bubble_5a", "gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/database/store.go"],
                base_ref=base_sha,
            )
            self.assertFalse(vr_mask["verified"])
            self.assertEqual(vr_mask["failed_gates"], ["go_race", "real_bubble_5a", "gcp_arm64_heavy"])
            self.assertEqual(vr_mask["inherited_gates"], {})
            self.assertEqual(vr_mask["missing_gcp_stages"], ["go-fuzz:kobo", "soak", "resource-matrix", "docker"])

            # Tampered HMAC on head go_race also triggers Anti-Masking Guard
            mask_rfile = receipts / f"{c_mask}.json"
            raw_mask = json.loads(mask_rfile.read_text(encoding="utf-8"))
            raw_mask["gates"]["go_race"]["status"] = "PASS"  # breaks HMAC
            mask_rfile.write_text(json.dumps(raw_mask), encoding="utf-8")
            vr_tamper_head = gate_attestation.verify_receipts_with_details(
                receipts, c_mask, ["go_race"], repo=repo, base_ref=base_sha
            )
            self.assertFalse(vr_tamper_head["verified"])
            self.assertEqual(vr_tamper_head["failed_gates"], ["go_race"])
            self.assertIn("hmac_sha256", vr_tamper_head["invalid_reasons"]["go_race"])

            # Case 6 (Negative — Invalid Ancestor): PARTIAL / tampered / legacy v1 ancestor is never inherited!
            _run(["git", "checkout", "-q", base_sha], cwd=repo)
            bad_anc = commit_files({"web/reader/host/BubbleTwo.ts": "export const b = 2;\n"}, "feat: bubble two")
            gate_attestation.record_attested_receipt(
                repo, "real_bubble_5a", "PARTIAL", _valid_real_bubble_partial_metrics(), commit=bad_anc, receipts_dir=receipts
            )
            gate_attestation.record_attested_receipt(
                repo, "web_e2e_dual", "PASS", {"browsers": ["chromium", "webkit"], "suites_passed": 10, "suites_failed": 0},
                commit=bad_anc, receipts_dir=receipts,
            )
            # Tamper web_e2e_dual HMAC on ancestor
            bad_anc_file = receipts / f"{bad_anc}.json"
            bad_anc_data = json.loads(bad_anc_file.read_text(encoding="utf-8"))
            sig = bad_anc_data["gates"]["web_e2e_dual"]["hmac_sha256"]
            bad_anc_data["gates"]["web_e2e_dual"]["hmac_sha256"] = ("0" if sig[0] != "0" else "1") + sig[1:]
            bad_anc_file.write_text(json.dumps(bad_anc_data), encoding="utf-8")

            c_after_bad = commit_files({"docs/after_bad.md": "ok\n"}, "docs: after bad anc")
            vr_bad_anc = gate_attestation.verify_receipts_with_details(
                receipts, c_after_bad, ["real_bubble_5a", "web_e2e_dual"], repo=repo, base_ref=base_sha
            )
            self.assertFalse(vr_bad_anc["verified"])
            self.assertEqual(vr_bad_anc["missing_gates"], ["real_bubble_5a", "web_e2e_dual"])
            self.assertEqual(vr_bad_anc["inherited_gates"], {})

            # Case 7 (Positive & Negative — gcp_arm64_heavy per-stage compositional inheritance):
            _run(["git", "checkout", "-q", base_sha], cwd=repo)
            c_apk_anc = commit_files({"android/app/src/main/Comp.kt": "class Comp\n"}, "feat: android comp")
            gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "1" * 64,
                    "skipped_stages": ["go-fuzz", "cpp-fuzz", "soak", "docker"],
                },
                commit=c_apk_anc,
                receipts_dir=receipts,
            )
            c_db_anc = commit_files({"internal/database/comp.go": "package database\n"}, "feat: db comp")
            gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "2" * 64,
                    "fuzz_seconds": 180,
                    "passed_stages": ["go-fuzz:kobo", "soak", "resource-matrix", "docker"],
                    "failed_stages": [],
                },
                commit=c_db_anc,
                receipts_dir=receipts,
            )
            c_comp_docs = commit_files({"docs/comp.md": "ok\n"}, "docs: comp")
            vr_comp = gate_attestation.verify_receipts_with_details(
                receipts,
                c_comp_docs,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["android/app/src/main/Comp.kt", "internal/database/comp.go", "docs/comp.md"],
                base_ref=base_sha,
            )
            self.assertTrue(vr_comp["verified"], vr_comp)
            self.assertEqual(vr_comp["missing_gcp_stages"], [])
            self.assertEqual(
                vr_comp["inherited_gates"]["gcp_arm64_heavy"],
                {
                    "go-fuzz:kobo": c_db_anc,
                    "soak": c_db_anc,
                    "resource-matrix": c_db_anc,
                    "docker": c_db_anc,
                    "apk": c_apk_anc,
                },
            )

            # Now edit Android again -> apk invalidated while go-fuzz:kobo+soak+resource-matrix+docker remain inherited from c_db_anc!
            c_comp_apk2 = commit_files({"android/app/src/main/Comp.kt": "class Comp2\n"}, "fix: android comp2")
            r_partial_gcp = self._run_gates(
                repo,
                receipts,
                ["--base", base_sha, "--head", c_comp_apk2, "--tag", "v4.7.1", "--verify-receipts", "--json"],
            )
            self.assertEqual(r_partial_gcp.returncode, 1)
            d_partial = json.loads(r_partial_gcp.stdout)
            self.assertEqual(d_partial["missing_gcp_stages"], ["apk"])
            self.assertEqual(
                d_partial["inherited_gates"]["gcp_arm64_heavy"],
                {"go-fuzz:kobo": c_db_anc, "soak": c_db_anc, "resource-matrix": c_db_anc, "docker": c_db_anc},
            )
            self.assertEqual(
                d_partial["gate_commands"]["gcp_arm64_heavy"],
                "run-release-heavy-verify.sh --skip-go-fuzz --skip-cpp-fuzz --skip-soak --skip-resource-matrix --skip-docker",
            )
            # Run ONLY apk on c_comp_apk2 -> combines head(apk) + c_db_anc(go-fuzz:kobo, soak, resource-matrix, docker) -> PASS!
            gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "3" * 64,
                    "skipped_stages": ["go-fuzz", "cpp-fuzz", "soak", "resource-matrix", "docker"],
                },
                commit=c_comp_apk2,
                receipts_dir=receipts,
            )
            vr_combined = gate_attestation.verify_receipts_with_details(
                receipts,
                c_comp_apk2,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["android/app/src/main/Comp.kt", "internal/database/comp.go"],
                base_ref=base_sha,
            )
            self.assertTrue(vr_combined["verified"], vr_combined)
            self.assertEqual(vr_combined["missing_gcp_stages"], [])
            self.assertEqual(
                vr_combined["inherited_gates"]["gcp_arm64_heavy"],
                {"go-fuzz:kobo": c_db_anc, "soak": c_db_anc, "resource-matrix": c_db_anc, "docker": c_db_anc},
            )

            # Case 8 (Boundary — 20-commit cap without base_ref vs 50-commit cap with base_ref, including base itself):
            _run(["git", "checkout", "-q", base_sha], cwd=repo)
            b_chain = commit_files({"internal/natsort/chain.go": "package natsort\n"}, "feat: chain base")
            gate_attestation.record_attested_receipt(
                repo, "go_race", "PASS", _valid_go_race_metrics(packages_passed=1), commit=b_chain, receipts_dir=receipts
            )
            cur = b_chain
            for idx in range(25):
                cur = commit_files({"docs/chain.md": f"step {idx}\n"}, f"docs: step {idx}")
            # Depth 25: NOT inherited without base_ref (cap 20), INHERITED with base_ref=b_chain (cap 50, base included)!
            vr_no_base = gate_attestation.verify_receipts_with_details(
                receipts, cur, ["go_race"], repo=repo, base_ref=""
            )
            self.assertFalse(vr_no_base["verified"], "depth 25 must exceed 20-commit cap when base_ref is empty")
            vr_with_base = gate_attestation.verify_receipts_with_details(
                receipts, cur, ["go_race"], repo=repo, base_ref=b_chain
            )
            self.assertTrue(vr_with_base["verified"], vr_with_base)
            self.assertEqual(vr_with_base["inherited_gates"]["go_race"], b_chain)

            # Push 27 more docs commits -> depth 52 > 50 cap -> NOT inherited even with base_ref=b_chain!
            for idx in range(25, 52):
                cur = commit_files({"docs/chain.md": f"step {idx}\n"}, f"docs: step {idx}")
            vr_over_50 = gate_attestation.verify_receipts_with_details(
                receipts, cur, ["go_race"], repo=repo, base_ref=b_chain
            )
            self.assertFalse(vr_over_50["verified"], "depth 52 must exceed 50-commit cap even with base_ref")
            self.assertEqual(vr_over_50["missing_gates"], ["go_race"])

            # Case 9 (Nit-1): base_ref resolving to head_sha must return [] ancestors (never cross base_ref!)
            self.assertEqual(gate_attestation._enumerate_candidate_ancestors(repo, c_docs, base_ref=c_docs), [])
            vr_same_base = gate_attestation.verify_receipts_with_details(
                receipts, c_docs, ["go_race"], repo=repo, base_ref=c_docs
            )
            self.assertFalse(vr_same_base["verified"])
            self.assertEqual(vr_same_base["missing_gates"], ["go_race"])
            self.assertEqual(vr_same_base["inherited_gates"], {})

            # Case 10 (P1-4 — Head top-level envelope guard):
            # <head> has schema_version=1 or tampered tree_oid and does NOT contain go_race/gcp_arm64_heavy ->
            # MUST mark all required gates as failed and refuse ancestor inheritance!
            _run(["git", "checkout", "-q", anc0], cwd=repo)
            c_v1_head = commit_files({"docs/v1_head.md": "v1\n"}, "docs: v1 head receipt")
            (receipts / f"{c_v1_head}.json").write_text(
                json.dumps({
                    "schema_version": 1,
                    "commit_sha": c_v1_head,
                    "tree_oid": gate_attestation.resolve_commit_tree_oid(repo, c_v1_head),
                    "gates": {},
                }),
                encoding="utf-8",
            )
            vr_v1_head = gate_attestation.verify_receipts_with_details(
                receipts,
                c_v1_head,
                ["go_race", "gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/database/store.go"],
                base_ref=base_sha,
            )
            self.assertFalse(vr_v1_head["verified"])
            self.assertEqual(vr_v1_head["failed_gates"], ["go_race", "gcp_arm64_heavy"])
            self.assertEqual(vr_v1_head["missing_gates"], [])
            self.assertEqual(vr_v1_head["inherited_gates"], {})
            self.assertIn("schema_version", vr_v1_head["invalid_reasons"]["go_race"])
            self.assertEqual(vr_v1_head["missing_gcp_stages"], ["go-fuzz:kobo", "soak", "resource-matrix", "docker"])

            _run(["git", "checkout", "-q", anc0], cwd=repo)
            c_bad_tree_head = commit_files({"docs/bad_tree.md": "bad tree\n"}, "docs: bad tree head receipt")
            real_tree = gate_attestation.resolve_commit_tree_oid(repo, c_bad_tree_head)
            wrong_tree = ("0" if real_tree[0] != "0" else "1") + real_tree[1:]
            (receipts / f"{c_bad_tree_head}.json").write_text(
                json.dumps({
                    "schema_version": 2,
                    "commit_sha": c_bad_tree_head,
                    "tree_oid": wrong_tree,
                    "gates": {},
                }),
                encoding="utf-8",
            )
            vr_bad_tree = gate_attestation.verify_receipts_with_details(
                receipts,
                c_bad_tree_head,
                ["go_race"],
                repo=repo,
                base_ref=base_sha,
            )
            self.assertFalse(vr_bad_tree["verified"])
            self.assertEqual(vr_bad_tree["failed_gates"], ["go_race"])
            self.assertEqual(vr_bad_tree["inherited_gates"], {})
            self.assertIn("tree_oid", vr_bad_tree["invalid_reasons"]["go_race"])

            # Case 11 (P1-3 — Ancestor Anti-Masking Guard):
            # A1(PASS) -> A2(FAIL / PARTIAL / tampered / corrupted / schema_v1 / bad tree_oid / bad metrics) -> A3(docs)
            # MUST break at A2 and refuse falling back to A1!
            def _make_chain_a1_a2_a3(label: str) -> tuple[str, str, str]:
                _run(["git", "checkout", "-q", anc0], cwd=repo)
                a2 = commit_files({"docs/chain_mask.md": f"{label}-a2\n"}, f"docs: {label} a2")
                a3 = commit_files({"docs/chain_mask.md": f"{label}-a3\n"}, f"docs: {label} a3")
                return anc0, a2, a3

            # 11a: A2 has explicit FAIL for go_race & gcp_arm64_heavy -> A3 must NOT inherit from A1 (anc0)
            _, a2_fail, a3_fail = _make_chain_a1_a2_a3("fail")
            _run(["git", "checkout", "-q", a2_fail], cwd=repo)
            gate_attestation.record_attested_receipt(
                repo, "go_race", "FAIL", _valid_go_race_metrics(packages_passed=1, packages_failed=1),
                commit=a2_fail, receipts_dir=receipts,
            )
            gate_attestation.record_attested_receipt(
                repo, "gcp_arm64_heavy", "FAIL",
                {"remote_exit_code": 1, "cleanup_verified": True, "summary_sha256": "b" * 64, "skipped_stages": []},
                commit=a2_fail, receipts_dir=receipts,
            )
            vr_11a = gate_attestation.verify_receipts_with_details(
                receipts,
                a3_fail,
                ["go_race", "gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/database/store.go"],
                base_ref=base_sha,
            )
            self.assertFalse(vr_11a["verified"])
            self.assertEqual(vr_11a["missing_gates"], ["go_race", "gcp_arm64_heavy"])
            self.assertEqual(vr_11a["inherited_gates"], {})
            self.assertEqual(vr_11a["missing_gcp_stages"], ["go-fuzz:kobo", "soak", "resource-matrix", "docker"])

            # 11b: A2 has PARTIAL real_bubble_5a -> A3 must NOT inherit real_bubble_5a from A1 (anc0),
            # while unrelated absent gate go_race on valid A2 receipt MAY still inherit from A1!
            _, a2_partial, a3_partial = _make_chain_a1_a2_a3("partial")
            _run(["git", "checkout", "-q", a2_partial], cwd=repo)
            gate_attestation.record_attested_receipt(
                repo, "real_bubble_5a", "PARTIAL", _valid_real_bubble_partial_metrics(),
                commit=a2_partial, receipts_dir=receipts,
            )
            vr_11b = gate_attestation.verify_receipts_with_details(
                receipts,
                a3_partial,
                ["real_bubble_5a", "go_race"],
                repo=repo,
                base_ref=base_sha,
            )
            self.assertFalse(vr_11b["verified"])
            self.assertEqual(vr_11b["missing_gates"], ["real_bubble_5a"])
            self.assertEqual(vr_11b["passed_gates"], ["go_race"])
            self.assertEqual(vr_11b["inherited_gates"], {"go_race": anc0})

            # 11c: A2 has tampered HMAC on go_race -> A3 must NOT inherit from A1 (anc0)
            _, a2_tamper, a3_tamper = _make_chain_a1_a2_a3("tamper")
            _run(["git", "checkout", "-q", a2_tamper], cwd=repo)
            gate_attestation.record_attested_receipt(
                repo, "go_race", "PASS", _valid_go_race_metrics(packages_passed=1),
                commit=a2_tamper, receipts_dir=receipts,
            )
            t_path = receipts / f"{a2_tamper}.json"
            t_data = json.loads(t_path.read_text(encoding="utf-8"))
            t_sig = t_data["gates"]["go_race"]["hmac_sha256"]
            t_data["gates"]["go_race"]["hmac_sha256"] = ("0" if t_sig[0] != "0" else "1") + t_sig[1:]
            t_path.write_text(json.dumps(t_data), encoding="utf-8")
            vr_11c = gate_attestation.verify_receipts_with_details(
                receipts, a3_tamper, ["go_race"], repo=repo, base_ref=base_sha
            )
            self.assertFalse(vr_11c["verified"])
            self.assertEqual(vr_11c["missing_gates"], ["go_race"])
            self.assertEqual(vr_11c["inherited_gates"], {})

            # 11d: A2 has corrupted receipt JSON -> blocks ALL gates (go_race & gcp_arm64_heavy) from falling back to A1
            _, a2_corrupt, a3_corrupt = _make_chain_a1_a2_a3("corrupt")
            (receipts / f"{a2_corrupt}.json").write_text("{not-valid-json", encoding="utf-8")
            vr_11d = gate_attestation.verify_receipts_with_details(
                receipts,
                a3_corrupt,
                ["go_race", "gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/database/store.go"],
                base_ref=base_sha,
            )
            self.assertFalse(vr_11d["verified"])
            self.assertEqual(vr_11d["missing_gates"], ["go_race", "gcp_arm64_heavy"])
            self.assertEqual(vr_11d["inherited_gates"], {})

            # 11e: A2 has schema_version=1 or mismatched tree_oid -> blocks fallback to A1
            _, a2_v1, a3_v1 = _make_chain_a1_a2_a3("anc_v1")
            (receipts / f"{a2_v1}.json").write_text(
                json.dumps({
                    "schema_version": 1,
                    "commit_sha": a2_v1,
                    "tree_oid": gate_attestation.resolve_commit_tree_oid(repo, a2_v1),
                    "gates": {},
                }),
                encoding="utf-8",
            )
            vr_11e = gate_attestation.verify_receipts_with_details(
                receipts, a3_v1, ["go_race"], repo=repo, base_ref=base_sha
            )
            self.assertFalse(vr_11e["verified"])
            self.assertEqual(vr_11e["missing_gates"], ["go_race"])

            # 11f: A2 has valid PASS HMAC for go_race but invalid metrics (packages_passed=0) -> blocks fallback to A1
            _, a2_badm, a3_badm = _make_chain_a1_a2_a3("anc_badm")
            _run(["git", "checkout", "-q", a2_badm], cwd=repo)
            gate_attestation.record_attested_receipt(
                repo, "go_race", "PASS", _valid_go_race_metrics(packages_passed=0),
                commit=a2_badm, receipts_dir=receipts,
            )
            vr_11f = gate_attestation.verify_receipts_with_details(
                receipts, a3_badm, ["go_race"], repo=repo, base_ref=base_sha
            )
            self.assertFalse(vr_11f["verified"])
            self.assertEqual(vr_11f["missing_gates"], ["go_race"])
            self.assertEqual(vr_11f["inherited_gates"], {})


class TestArchV33TenStagePartialAndRunnersTests(unittest.TestCase):
    def _run_gates(
        self,
        repo: Path,
        receipts_dir: Path,
        extra_args: list[str],
        *,
        env_extra: dict[str, str] | None = None,
    ) -> subprocess.CompletedProcess[str]:
        return _run(
            [
                sys.executable,
                str(GATES_TOOL),
                "--repo",
                str(repo),
                "--receipts-dir",
                str(receipts_dir),
                *extra_args,
            ],
            cwd=repo,
            env=_git_env(env_extra),
            check=False,
        )

    def test_ten_stage_fine_grained_routing_test_isolation_and_runner_decoupling(self) -> None:
        cases: list[tuple[list[str], list[str], list[str]]] = [
            # Exact *_test.go isolation across fuzz packages
            (
                ["internal/cjk/cjk_unicode_test.go", "internal/cd2watch/proto_fuzz_test.go"],
                ["go-fuzz:cd2watch", "go-fuzz:cjk"],
                ["--go-fuzz-packages", "cd2watch,cjk", "--skip-cpp-fuzz", "--skip-soak", "--skip-resource-matrix", "--skip-docker", "--skip-apk"],
            ),
            (
                ["internal/archive/fuzz_test.go"],
                ["go-fuzz:archive"],
                ["--go-fuzz-packages", "archive", "--skip-cpp-fuzz", "--skip-soak", "--skip-resource-matrix", "--skip-docker", "--skip-apk"],
            ),
            (
                ["internal/natsort/fuzz_test.go"],
                ["go-fuzz:natsort"],
                ["--go-fuzz-packages", "natsort", "--skip-cpp-fuzz", "--skip-soak", "--skip-resource-matrix", "--skip-docker", "--skip-apk"],
            ),
            # Production code in internal/archive triggers go-fuzz:archive + go-fuzz:kobo + soak + resource-matrix + docker
            (
                ["internal/archive/zip.go"],
                ["go-fuzz:archive", "go-fuzz:kobo", "soak", "resource-matrix", "docker"],
                ["--go-fuzz-packages", "archive,kobo", "--skip-cpp-fuzz", "--skip-apk"],
            ),
            # Production code in internal/cjk triggers 5 go-fuzz:* (NOT natsort) + soak + resource-matrix + docker
            (
                ["internal/cjk/cjk.go"],
                [
                    "go-fuzz:archive",
                    "go-fuzz:extmeta",
                    "go-fuzz:kobo",
                    "go-fuzz:cd2watch",
                    "go-fuzz:cjk",
                    "soak",
                    "resource-matrix",
                    "docker",
                ],
                ["--go-fuzz-packages", "archive,extmeta,kobo,cd2watch,cjk", "--skip-cpp-fuzz", "--skip-apk"],
            ),
            # Runner script decoupling: each decoupled runner triggers ONLY its own stage(s)!
            (
                ["scripts/heavy-verify/go_fuzz_runner.sh"],
                list(gate_attestation.GCP_GO_FUZZ_SUBSTAGES),
                ["--skip-cpp-fuzz", "--skip-soak", "--skip-resource-matrix", "--skip-docker", "--skip-apk"],
            ),
            (
                ["scripts/heavy-verify/cpp_fuzz_runner.sh"],
                ["cpp-fuzz"],
                ["--skip-go-fuzz", "--skip-soak", "--skip-resource-matrix", "--skip-docker", "--skip-apk"],
            ),
            (
                ["scripts/heavy-verify/soak_and_chaos.py"],
                ["soak"],
                ["--skip-go-fuzz", "--skip-cpp-fuzz", "--skip-resource-matrix", "--skip-docker", "--skip-apk"],
            ),
            (
                ["scripts/heavy-verify/resource_matrix_runner.py"],
                ["resource-matrix"],
                ["--skip-go-fuzz", "--skip-cpp-fuzz", "--skip-soak", "--skip-docker", "--skip-apk"],
            ),
            (
                ["scripts/heavy-verify/arm64_prod_and_apk.sh"],
                ["docker", "apk"],
                ["--skip-go-fuzz", "--skip-cpp-fuzz", "--skip-soak", "--skip-resource-matrix"],
            ),
            (
                ["scripts/heavy-verify/run-all.sh"],
                list(gate_attestation.GCP_STAGE_ORDER),
                [],
            ),
        ]
        for files, expected_stages, expected_flags in cases:
            with self.subTest(files=files):
                got_stages, reasons = gate_attestation.compute_required_gcp_stages(files)
                self.assertEqual(got_stages, expected_stages, f"files={files} reasons={reasons}")
                self.assertEqual(gate_attestation.recommended_gcp_skip_flags(got_stages), expected_flags)

        # Editing cpp_fuzz_runner.sh must also invalidate cpp_fuzz_60s ancestor inheritance!
        with tempfile.TemporaryDirectory(prefix="ma-v33-cpp-runner-inv-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            receipts = root / "receipts"
            base = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            (repo / "android" / "app" / "src" / "main" / "jni").mkdir(parents=True)
            (repo / "android" / "app" / "src" / "main" / "jni" / "core.cpp").write_text("// ok\n", encoding="utf-8")
            _run(["git", "add", "."], cwd=repo)
            _run(["git", "commit", "-q", "-m", "feat: jni"], cwd=repo)
            c1 = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            gate_attestation.record_attested_receipt(
                repo,
                "cpp_fuzz_60s",
                "PASS",
                {"fuzz_targets_passed": 2, "min_fuzz_seconds": 60, "crashes": 0},
                commit=c1,
                receipts_dir=receipts,
            )
            (repo / "scripts" / "heavy-verify").mkdir(parents=True)
            (repo / "scripts" / "heavy-verify" / "cpp_fuzz_runner.sh").write_text("#!/bin/sh\n", encoding="utf-8")
            _run(["git", "add", "."], cwd=repo)
            _run(["git", "commit", "-q", "-m", "chore: edit cpp_fuzz_runner"], cwd=repo)
            c2 = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            vr = gate_attestation.verify_receipts_with_details(
                receipts, c2, ["cpp_fuzz_60s"], repo=repo, base_ref=base
            )
            self.assertFalse(vr["verified"])
            self.assertEqual(vr["missing_gates"], ["cpp_fuzz_60s"])

    def test_legacy_go_fuzz_receipt_backward_compatibility(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-v33-legacy-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            receipts = root / "receipts"
            sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            # 1. Legacy v3.2 PASS receipt on disk (NO passed_stages / failed_stages, skipped=["cpp-fuzz", "apk"])
            #    must infer ALL 6 go-fuzz:* + soak + docker as passed (without schema error and WITHOUT falsely
            #    granting the newer v3.4 "resource-matrix" stage)!
            _write_raw_signed_gate(
                repo,
                receipts,
                sha,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "1" * 64,
                    "skipped_stages": ["cpp-fuzz", "apk"],
                },
            )
            # Non-resource-matrix files (natsort + scanner) pass cleanly on legacy v3.2 receipt.
            vr_ok = gate_attestation.verify_receipts_with_details(
                receipts,
                sha,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/natsort/sort.go", "internal/scanner/manager.go"],
            )
            self.assertTrue(vr_ok["verified"], vr_ok)
            self.assertEqual(vr_ok["missing_gcp_stages"], [])
            self.assertEqual(vr_ok["failed_gcp_stages"], [])
            self.assertEqual(
                vr_ok["covered_gcp_stages"],
                [
                    "go-fuzz:archive",
                    "go-fuzz:extmeta",
                    "go-fuzz:natsort",
                    "go-fuzz:kobo",
                    "go-fuzz:cd2watch",
                    "soak",
                    "docker",
                ],
            )
            # Resource-matrix files report ONLY "resource-matrix" missing (never falsely covered by v3.2 receipt).
            vr_need_rm = gate_attestation.verify_receipts_with_details(
                receipts,
                sha,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/archive/zip.go", "internal/cjk/cjk.go"],
            )
            self.assertFalse(vr_need_rm["verified"])
            self.assertEqual(vr_need_rm["missing_gcp_stages"], ["resource-matrix"])
            self.assertEqual(
                vr_need_rm["covered_gcp_stages"],
                [
                    "go-fuzz:archive",
                    "go-fuzz:extmeta",
                    "go-fuzz:kobo",
                    "go-fuzz:cd2watch",
                    "go-fuzz:cjk",
                    "soak",
                    "docker",
                ],
            )

            # 2. Legacy v3.2 PASS receipt skipping "go-fuzz" must expand to all 6 go-fuzz:* skipped!
            _write_raw_signed_gate(
                repo,
                receipts,
                sha,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "2" * 64,
                    "skipped_stages": ["go-fuzz", "cpp-fuzz", "apk"],
                },
            )
            vr_skip = gate_attestation.verify_receipts_with_details(
                receipts,
                sha,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/cjk/cjk_unicode_test.go"],
            )
            self.assertFalse(vr_skip["verified"])
            self.assertEqual(vr_skip["failed_gates"], ["gcp_arm64_heavy"])
            self.assertEqual(vr_skip["missing_gcp_stages"], ["go-fuzz:cjk"])

            # 3. Same-commit accumulation on top of legacy v3.2 PASS receipt preserves inferred soak+docker!
            _, merged_payload = gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "3" * 64,
                    "passed_stages": ["go-fuzz:cjk"],
                    "failed_stages": [],
                },
                commit=sha,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            m_entry = merged_payload["gates"]["gcp_arm64_heavy"]
            self.assertEqual(m_entry["status"], "PASS")
            self.assertEqual(m_entry["metrics"]["passed_stages"], ["go-fuzz:cjk", "soak", "docker"])
            self.assertEqual(m_entry["metrics"]["failed_stages"], [])

            # 4. Legacy "go-fuzz" shorthand inside passed_stages expands to all 6 go-fuzz:*
            passed_set, failed_set, _, errs = gate_attestation._extract_gcp_heavy_stage_sets(
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "4" * 64,
                    "passed_stages": ["go-fuzz"],
                    "failed_stages": [],
                },
                status="PASS",
            )
            self.assertEqual(errs, [])
            self.assertEqual(passed_set, set(gate_attestation.GCP_GO_FUZZ_SUBSTAGES))
            self.assertEqual(failed_set, set())

    def test_1a_partial_receipt_same_commit_accumulation_cross_commit_inheritance_and_anti_masking(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-v33-1a-partial-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            receipts = root / "receipts"
            base_sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            def commit_files(files: dict[str, str], msg: str) -> str:
                for rel, body in files.items():
                    p = repo / rel
                    p.parent.mkdir(parents=True, exist_ok=True)
                    p.write_text(body, encoding="utf-8")
                    _run(["git", "add", rel], cwd=repo)
                _run(["git", "commit", "-q", "-m", msg], cwd=repo)
                return _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            # Commit C1 touches archive + natsort + kobo
            c1 = commit_files(
                {
                    "internal/archive/zip.go": "package archive\n",
                    "internal/natsort/fuzz_test.go": "package natsort\n",
                    "internal/kobo/sync.go": "package kobo\n",
                },
                "feat: touch archive, natsort test, kobo",
            )
            # Required stages on base..C1: go-fuzz:archive, go-fuzz:natsort, go-fuzz:kobo, soak, docker

            # A. Invalid PARTIAL / PASS recording preconditions MUST be rejected with AttestationError!
            invalid_cases: list[tuple[str, dict[str, object]]] = [
                # cleanup_verified != True MUST ALWAYS be rejected for both PARTIAL and PASS!
                (
                    "PARTIAL",
                    {
                        "remote_exit_code": 1,
                        "cleanup_verified": False,
                        "summary_sha256": "a" * 64,
                        "passed_stages": ["go-fuzz:archive"],
                        "failed_stages": ["go-fuzz:kobo"],
                    },
                ),
                (
                    "PASS",
                    {
                        "remote_exit_code": 0,
                        "cleanup_verified": False,
                        "summary_sha256": "a" * 64,
                        "passed_stages": ["go-fuzz:archive"],
                        "failed_stages": [],
                    },
                ),
                # PARTIAL with empty passed_stages
                (
                    "PARTIAL",
                    {
                        "remote_exit_code": 1,
                        "cleanup_verified": True,
                        "summary_sha256": "a" * 64,
                        "passed_stages": [],
                        "failed_stages": ["go-fuzz:kobo"],
                    },
                ),
                # Overlapping passed_stages & failed_stages
                (
                    "PARTIAL",
                    {
                        "remote_exit_code": 1,
                        "cleanup_verified": True,
                        "summary_sha256": "a" * 64,
                        "passed_stages": ["go-fuzz:archive", "go-fuzz:kobo"],
                        "failed_stages": ["go-fuzz:kobo"],
                    },
                ),
                # Missing summary_sha256 or bad remote_exit_code
                (
                    "PARTIAL",
                    {
                        "remote_exit_code": 1,
                        "cleanup_verified": True,
                        "summary_sha256": "",
                        "passed_stages": ["go-fuzz:archive"],
                        "failed_stages": ["go-fuzz:kobo"],
                    },
                ),
                (
                    "PARTIAL",
                    {
                        "remote_exit_code": True,
                        "cleanup_verified": True,
                        "summary_sha256": "a" * 64,
                        "passed_stages": ["go-fuzz:archive"],
                        "failed_stages": ["go-fuzz:kobo"],
                    },
                ),
                # Unknown stage name
                (
                    "PARTIAL",
                    {
                        "remote_exit_code": 1,
                        "cleanup_verified": True,
                        "summary_sha256": "a" * 64,
                        "passed_stages": ["go-fuzz:nonexistent"],
                        "failed_stages": [],
                    },
                ),
                # PASS with non-empty failed_stages or non-zero exit code
                (
                    "PASS",
                    {
                        "remote_exit_code": 0,
                        "cleanup_verified": True,
                        "summary_sha256": "a" * 64,
                        "passed_stages": ["go-fuzz:archive"],
                        "failed_stages": ["go-fuzz:kobo"],
                    },
                ),
                (
                    "PASS",
                    {
                        "remote_exit_code": 1,
                        "cleanup_verified": True,
                        "summary_sha256": "a" * 64,
                        "passed_stages": ["go-fuzz:archive"],
                        "failed_stages": [],
                    },
                ),
            ]
            for st, bad_m in invalid_cases:
                with self.subTest(status=st, bad_m=bad_m):
                    with self.assertRaises(gate_attestation.AttestationError):
                        gate_attestation.record_attested_receipt(
                            repo, "gcp_arm64_heavy", st, bad_m, commit=c1, receipts_dir=receipts
                        )

            # B. Mint valid PARTIAL on C1 (go-fuzz:archive & go-fuzz:natsort PASS; go-fuzz:kobo & soak FAIL)
            _, p_c1 = gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PARTIAL",
                {
                    "remote_exit_code": 1,
                    "cleanup_verified": True,
                    "summary_sha256": "a" * 64,
                    "passed_stages": ["go-fuzz:natsort", "go-fuzz:archive"],
                    "failed_stages": ["go-fuzz:kobo", "soak"],
                },
                commit=c1,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            c1_entry = p_c1["gates"]["gcp_arm64_heavy"]
            self.assertEqual(c1_entry["status"], "PARTIAL")
            self.assertEqual(c1_entry["metrics"]["passed_stages"], ["go-fuzz:archive", "go-fuzz:natsort"])
            self.assertEqual(c1_entry["metrics"]["failed_stages"], ["go-fuzz:kobo", "soak"])
            self.assertEqual(len(c1_entry["metrics"]["skipped_stages"]), 7)

            # Unrecovered PARTIAL on head MUST FAIL compute-required-gates --verify-receipts --json
            res_c1_partial = self._run_gates(
                repo, receipts, ["--base", base_sha, "--head", c1, "--tag", "v4.8.0", "--verify-receipts", "--json"]
            )
            self.assertEqual(res_c1_partial.returncode, 1)
            d_c1_p = json.loads(res_c1_partial.stdout)
            self.assertFalse(d_c1_p["verified"])
            self.assertIn("gcp_arm64_heavy", d_c1_p["failed_gates"])
            self.assertEqual(
                d_c1_p["required_gcp_stages"],
                ["go-fuzz:archive", "go-fuzz:natsort", "go-fuzz:kobo", "soak", "resource-matrix", "docker"],
            )
            self.assertEqual(d_c1_p["covered_gcp_stages"], ["go-fuzz:archive", "go-fuzz:natsort"])
            self.assertEqual(d_c1_p["failed_gcp_stages"], ["go-fuzz:kobo", "soak"])
            self.assertEqual(d_c1_p["missing_gcp_stages"], ["go-fuzz:kobo", "soak", "resource-matrix", "docker"])
            self.assertEqual(d_c1_p["inherited_gcp_stages"], {})
            self.assertEqual(
                d_c1_p["gate_commands"]["gcp_arm64_heavy"],
                "run-release-heavy-verify.sh --go-fuzz-packages kobo --skip-cpp-fuzz --skip-apk",
            )

            # C. Same-commit accumulation step 1: passing ONLY go-fuzz:kobo leaves soak in failed_stages -> STILL PARTIAL!
            _, p_c1_step2 = gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "b" * 64,
                    "passed_stages": ["go-fuzz:kobo"],
                    "failed_stages": [],
                },
                commit=c1,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            e2 = p_c1_step2["gates"]["gcp_arm64_heavy"]
            self.assertEqual(e2["status"], "PARTIAL")
            self.assertEqual(e2["metrics"]["passed_stages"], ["go-fuzz:archive", "go-fuzz:natsort", "go-fuzz:kobo"])
            self.assertEqual(e2["metrics"]["failed_stages"], ["soak"])

            # Same-commit accumulation step 2: passing soak + resource-matrix + docker clears failed_stages -> upgrades to PASS!
            _, p_c1_step3 = gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "c" * 64,
                    "passed_stages": ["soak", "resource-matrix", "docker"],
                    "failed_stages": [],
                },
                commit=c1,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            e3 = p_c1_step3["gates"]["gcp_arm64_heavy"]
            self.assertEqual(e3["status"], "PASS")
            self.assertEqual(
                e3["metrics"]["passed_stages"],
                ["go-fuzz:archive", "go-fuzz:natsort", "go-fuzz:kobo", "soak", "resource-matrix", "docker"],
            )
            self.assertEqual(e3["metrics"]["failed_stages"], [])
            vr_c1_ok = gate_attestation.verify_receipts_with_details(
                receipts,
                c1,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/archive/zip.go", "internal/natsort/fuzz_test.go", "internal/kobo/sync.go"],
                base_ref=base_sha,
            )
            self.assertTrue(vr_c1_ok["verified"], vr_c1_ok)
            self.assertEqual(vr_c1_ok["missing_gcp_stages"], [])
            self.assertEqual(vr_c1_ok["failed_gcp_stages"], [])

            # Same-commit regression: if a newly failed stage was previously passed, it is removed from passed_stages!
            _, p_c1_reg = gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PARTIAL",
                {
                    "remote_exit_code": 1,
                    "cleanup_verified": True,
                    "summary_sha256": "d" * 64,
                    "passed_stages": ["go-fuzz:archive"],
                    "failed_stages": ["go-fuzz:kobo"],
                },
                commit=c1,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            e_reg = p_c1_reg["gates"]["gcp_arm64_heavy"]
            self.assertEqual(e_reg["status"], "PARTIAL")
            self.assertNotIn("go-fuzz:kobo", e_reg["metrics"]["passed_stages"])
            self.assertEqual(e_reg["metrics"]["failed_stages"], ["go-fuzz:kobo"])

            # D. Cross-commit inheritance from PARTIAL ancestor (C1_p -> C2 fixes internal/kobo/sync.go):
            _run(["git", "checkout", "-q", base_sha], cwd=repo)
            c_part_anc = commit_files(
                {
                    "internal/archive/zip.go": "package archive // v2\n",
                    "internal/natsort/fuzz_test.go": "package natsort // v2\n",
                    "internal/kobo/sync.go": "package kobo // v2\n",
                },
                "feat: partial anc",
            )
            gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PARTIAL",
                {
                    "remote_exit_code": 1,
                    "cleanup_verified": True,
                    "summary_sha256": "e" * 64,
                    "passed_stages": ["go-fuzz:archive", "go-fuzz:natsort", "resource-matrix"],
                    "failed_stages": ["go-fuzz:kobo"],
                },
                commit=c_part_anc,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            c_kobo_fix = commit_files(
                {"internal/kobo/sync.go": "package kobo // v3 fixed\n"},
                "fix: kobo sync",
            )
            res_c2 = self._run_gates(
                repo,
                receipts,
                ["--base", base_sha, "--head", c_kobo_fix, "--tag", "v4.8.0", "--verify-receipts", "--json"],
            )
            self.assertEqual(res_c2.returncode, 1)
            d_c2 = json.loads(res_c2.stdout)
            self.assertEqual(
                d_c2["inherited_gcp_stages"],
                {"go-fuzz:archive": c_part_anc, "go-fuzz:natsort": c_part_anc, "resource-matrix": c_part_anc},
            )
            self.assertEqual(d_c2["covered_gcp_stages"], ["go-fuzz:archive", "go-fuzz:natsort", "resource-matrix"])
            self.assertEqual(d_c2["missing_gcp_stages"], ["go-fuzz:kobo", "soak", "docker"])
            self.assertEqual(d_c2["failed_gcp_stages"], [])

            # Run ONLY go-fuzz:kobo + soak + docker on c_kobo_fix -> combines with inherited archive+natsort+resource-matrix -> PASS!
            gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "f" * 64,
                    "passed_stages": ["go-fuzz:kobo", "soak", "docker"],
                    "failed_stages": [],
                },
                commit=c_kobo_fix,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            vr_c2_ok = gate_attestation.verify_receipts_with_details(
                receipts,
                c_kobo_fix,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/archive/zip.go", "internal/natsort/fuzz_test.go", "internal/kobo/sync.go"],
                base_ref=base_sha,
            )
            self.assertTrue(vr_c2_ok["verified"], vr_c2_ok)
            self.assertEqual(
                vr_c2_ok["inherited_gcp_stages"],
                {"go-fuzz:archive": c_part_anc, "go-fuzz:natsort": c_part_anc, "resource-matrix": c_part_anc},
            )
            self.assertEqual(vr_c2_ok["missing_gcp_stages"], [])

            # E. ANTI-MASKING: failing go-fuzz:kobo on <anc> MUST block inheriting go-fuzz:kobo: PASS
            #    from <grandparent> even when <head> only edits README.md!
            _run(["git", "checkout", "-q", base_sha], cwd=repo)
            gp = commit_files({"internal/kobo/sync.go": "package kobo // gp\n"}, "feat: gp kobo")
            gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "1" * 64,
                    "passed_stages": ["go-fuzz:kobo", "soak", "docker"],
                    "failed_stages": [],
                },
                commit=gp,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            anc = commit_files({"docs/anc.md": "anc note\n"}, "docs: anc")
            gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PARTIAL",
                {
                    "remote_exit_code": 1,
                    "cleanup_verified": True,
                    "summary_sha256": "2" * 64,
                    "passed_stages": ["go-fuzz:archive"],
                    "failed_stages": ["go-fuzz:kobo"],
                },
                commit=anc,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            head_readme = commit_files({"README.md": "# Edited README only\n"}, "docs: readme only")
            vr_am = gate_attestation.verify_receipts_with_details(
                receipts,
                head_readme,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/kobo/sync.go", "docs/anc.md", "README.md"],
                base_ref=base_sha,
            )
            self.assertFalse(vr_am["verified"], "anti-masking must block grandparent go-fuzz:kobo PASS!")
            self.assertEqual(vr_am["missing_gates"], ["gcp_arm64_heavy"])
            self.assertIn("go-fuzz:kobo", vr_am["missing_gcp_stages"])
            self.assertNotIn("go-fuzz:kobo", vr_am["inherited_gcp_stages"])
            # Untouched skipped stages (soak, docker) that did NOT fail on anc can still legally inherit from gp
            self.assertEqual(vr_am["inherited_gcp_stages"], {"soak": gp, "docker": gp})

            # Anti-masking with cleanup_verified=False on ancestor MUST break walk for ALL stages!
            _write_raw_signed_gate(
                repo,
                receipts,
                anc,
                "gcp_arm64_heavy",
                "PARTIAL",
                {
                    "remote_exit_code": 1,
                    "cleanup_verified": False,
                    "summary_sha256": "3" * 64,
                    "passed_stages": ["go-fuzz:archive"],
                    "failed_stages": ["go-fuzz:kobo"],
                },
            )
            vr_unclean = gate_attestation.verify_receipts_with_details(
                receipts,
                head_readme,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/kobo/sync.go", "docs/anc.md", "README.md"],
                base_ref=base_sha,
            )
            self.assertFalse(vr_unclean["verified"])
            self.assertEqual(vr_unclean["inherited_gcp_stages"], {})
            self.assertEqual(vr_unclean["missing_gcp_stages"], ["go-fuzz:kobo", "soak", "docker"])

    def test_heavy_verify_runners_syntax_cli_validation_and_fail_fast_json(self) -> None:
        hv_dir = SCRIPTS_DIR / "heavy-verify"
        run_all = hv_dir / "run-all.sh"
        go_runner = hv_dir / "go_fuzz_runner.sh"
        cpp_runner = hv_dir / "cpp_fuzz_runner.sh"

        # 1. bash -n syntax check + executable bit + --help on all 3 scripts
        for script in (run_all, go_runner, cpp_runner):
            with self.subTest(script=script.name):
                self.assertTrue(script.is_file(), f"missing {script}")
                self.assertTrue(os.access(script, os.X_OK), f"{script} must be executable")
                syn = _run(["bash", "-n", str(script)], cwd=REPO_ROOT, check=False)
                self.assertEqual(syn.returncode, 0, syn.stderr)
                hlp = _run(["bash", str(script), "--help"], cwd=REPO_ROOT, check=False)
                self.assertEqual(hlp.returncode, 0, hlp.stderr)

        # 2. Invalid --packages / --go-fuzz-packages exit 2
        for bad_args in (
            [str(go_runner), "--packages", "bogus"],
            [str(go_runner), "--packages", ""],
            [str(go_runner), "--packages", "archive,"],
            [str(go_runner), "--packages", "archive,,kobo"],
            [str(run_all), "--go-fuzz-packages", "bogus"],
            [str(run_all), "--go-fuzz-packages", ""],
            [str(run_all), "--go-fuzz-packages", "archive,"],
            [str(run_all), "--go-fuzz-packages", "archive", "--skip-go-fuzz"],
            [str(run_all), "--go-fuzz-packages", "archive", "--only-cpp-fuzz"],
        ):
            with self.subTest(bad_args=bad_args):
                res = _run(["bash", *bad_args], cwd=REPO_ROOT, check=False)
                self.assertEqual(res.returncode, 2, f"expected exit 2 for {bad_args}, got {res.returncode}: {res.stderr}")

        # 3. Synthetic offline smoke: run-all.sh with --fail-fast when clang++ is absent
        #    MUST still write heavy-verify.json with passedStages/failedStages/skippedStages/abortedByFailFast!
        with tempfile.TemporaryDirectory(prefix="ma-v33-hv-smoke-") as td:
            root = Path(td)
            no_clang_bin = root / "bin"
            no_clang_bin.mkdir()
            for tool in ("bash", "sh", "env", "python3", "git", "mktemp", "mkdir", "rm", "cp", "cat", "date", "tr", "tee", "dirname", "ls", "find", "wc"):
                found = shutil.which(tool)
                if found:
                    os.symlink(found, no_clang_bin / tool)

            out_ff = root / "out-failfast"
            env_noclang = _git_env({"PATH": str(no_clang_bin)})
            res_ff = _run(
                [
                    "bash",
                    str(run_all),
                    "--out-dir",
                    str(out_ff),
                    "--skip-go-fuzz",
                    "--no-receipt",
                    "--fail-fast",
                ],
                cwd=REPO_ROOT,
                env=env_noclang,
                check=False,
            )
            self.assertEqual(res_ff.returncode, 1, res_ff.stdout + res_ff.stderr)
            hv_json = out_ff / "heavy-verify.json"
            self.assertTrue(hv_json.is_file(), "heavy-verify.json must be written even after --fail-fast")
            summary = json.loads(hv_json.read_text(encoding="utf-8"))
            self.assertFalse(summary["passed"])
            self.assertTrue(summary["abortedByFailFast"])
            self.assertEqual(summary["passedStages"], [])
            self.assertEqual(summary["failedStages"], ["cpp-fuzz"])
            self.assertEqual(
                summary["skippedStages"],
                [*gate_attestation.GCP_GO_FUZZ_SUBSTAGES, "soak", "resource-matrix", "docker", "apk"],
            )
            # Confirm soak/resource-matrix/docker/apk recorded skipped due to --fail-fast
            stage_map = {st["stage"]: st for st in summary["stages"]}
            for later in ("soak", "resource-matrix", "docker", "apk"):
                self.assertEqual(stage_map[later]["status"], "SKIPPED")
                self.assertIn("--fail-fast", stage_map[later]["detail"])

            # 4. All-skipped smoke exits 0 and populates all 11 canonical stages in skippedStages
            out_skip = root / "out-allskip"
            res_skip = _run(
                [
                    "bash",
                    str(run_all),
                    "--out-dir",
                    str(out_skip),
                    "--skip-fuzz",
                    "--skip-soak",
                    "--skip-resource-matrix",
                    "--skip-docker",
                    "--skip-apk",
                    "--no-receipt",
                ],
                cwd=REPO_ROOT,
                env=env_noclang,
                check=False,
            )
            self.assertEqual(res_skip.returncode, 0, res_skip.stdout + res_skip.stderr)
            s_skip = json.loads((out_skip / "heavy-verify.json").read_text(encoding="utf-8"))
            self.assertTrue(s_skip["passed"])
            self.assertFalse(s_skip["abortedByFailFast"])
            self.assertEqual(s_skip["passedStages"], [])
            self.assertEqual(s_skip["failedStages"], [])
            self.assertEqual(s_skip["skippedStages"], list(gate_attestation.GCP_STAGE_ORDER))

            # 5. Synthetic go_fuzz_runner.sh --packages + --fail-fast + CoordinateFuzzing shutdown-race guard smoke
            fake_go_bin = root / "fake-go-bin"
            fake_go_bin.mkdir()
            for tool in ("bash", "sh", "env", "python3", "git", "mktemp", "mkdir", "rm", "cp", "cat", "date", "tr", "tee", "dirname", "ls", "rmdir"):
                found = shutil.which(tool)
                if found:
                    os.symlink(found, fake_go_bin / tool)
            fake_go = fake_go_bin / "go"
            fake_go.write_text(
                "#!/usr/bin/env bash\n"
                "case \"$*\" in\n"
                "  *FuzzLessProperties*)\n"
                "    echo 'fuzz: elapsed: 2s, execs: 100'\n"
                "    echo '--- FAIL: FuzzLessProperties (2.01s)'\n"
                "    echo '    context deadline exceeded'\n"
                "    echo 'FAIL'\n"
                "    exit 1\n"
                "    ;;\n"
                "  *FuzzKoboSyncTokenAndRoutes*)\n"
                "    echo 'panic: synthetic kobo crash'\n"
                "    exit 1\n"
                "    ;;\n"
                "  *)\n"
                "    echo 'PASS'\n"
                "    exit 0\n"
                "    ;;\n"
                "esac\n",
                encoding="utf-8",
            )
            os.chmod(fake_go, 0o755)
            out_gofuzz = root / "out-gofuzz"
            tsv_gofuzz = root / "go-fuzz.tsv"
            res_gf = _run(
                [
                    "bash",
                    str(go_runner),
                    "--repo-root",
                    str(REPO_ROOT),
                    "--out-dir",
                    str(out_gofuzz),
                    "--results-tsv",
                    str(tsv_gofuzz),
                    "--packages",
                    "natsort,kobo,cjk",
                    "--fuzz-seconds",
                    "2",
                    "--fail-fast",
                ],
                cwd=REPO_ROOT,
                env=_git_env({"PATH": str(fake_go_bin)}),
                check=False,
            )
            self.assertEqual(res_gf.returncode, 1, res_gf.stdout + res_gf.stderr)
            rows = {}
            for ln in tsv_gofuzz.read_text(encoding="utf-8").splitlines():
                st_name, st_val, _dur, st_det = ln.split("\t", 3)
                rows[st_name] = (st_val, st_det)
            # natsort passed (shutdown-race guard tolerated bare context deadline exceeded after >=2s)
            self.assertEqual(rows["go-fuzz:natsort"][0], "PASS")
            # kobo failed on real panic
            self.assertEqual(rows["go-fuzz:kobo"][0], "FAIL")
            # cjk was selected but skipped due to --fail-fast
            self.assertEqual(rows["go-fuzz:cjk"][0], "SKIPPED")
            self.assertIn("--fail-fast", rows["go-fuzz:cjk"][1])
            # unselected packages skipped by --packages
            for unsel in ("go-fuzz:archive", "go-fuzz:extmeta", "go-fuzz:cd2watch"):
                self.assertEqual(rows[unsel][0], "SKIPPED")
                self.assertIn("--packages", rows[unsel][1])

            # 6. End-to-end run-all.sh -> go_fuzz_runner.sh --fail-fast produces 1A heavy-verify.json
            out_runall_gf = root / "out-runall-gofuzz"
            res_ra_gf = _run(
                [
                    "bash",
                    str(run_all),
                    "--out-dir",
                    str(out_runall_gf),
                    "--go-fuzz-packages",
                    "natsort,kobo,cjk",
                    "--fuzz-seconds",
                    "2",
                    "--skip-cpp-fuzz",
                    "--skip-soak",
                    "--skip-resource-matrix",
                    "--skip-docker",
                    "--skip-apk",
                    "--fail-fast",
                    "--no-receipt",
                ],
                cwd=REPO_ROOT,
                env=_git_env({"PATH": str(fake_go_bin)}),
                check=False,
            )
            self.assertEqual(res_ra_gf.returncode, 1, res_ra_gf.stdout + res_ra_gf.stderr)
            s_ra_gf = json.loads((out_runall_gf / "heavy-verify.json").read_text(encoding="utf-8"))
            self.assertFalse(s_ra_gf["passed"])
            self.assertTrue(s_ra_gf["abortedByFailFast"])
            self.assertEqual(s_ra_gf["passedStages"], ["go-fuzz:natsort"])
            self.assertEqual(s_ra_gf["failedStages"], ["go-fuzz:kobo"])
            self.assertEqual(
                s_ra_gf["skippedStages"],
                [
                    "go-fuzz:archive",
                    "go-fuzz:extmeta",
                    "go-fuzz:cd2watch",
                    "go-fuzz:cjk",
                    "cpp-fuzz",
                    "soak",
                    "resource-matrix",
                    "docker",
                    "apk",
                ],
            )

    def test_wp34_head_non_required_fail_fuzz_seconds_guard_and_interrupted_runners(self) -> None:
        # 1. HEAD PARTIAL with a failed non-required stage MUST block verify_receipts consistently!
        with tempfile.TemporaryDirectory(prefix="ma-wp34-checks-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            receipts = root / "receipts"
            (repo / "internal" / "cjk").mkdir(parents=True)
            (repo / "internal" / "cjk" / "cjk_unicode_test.go").write_text("package cjk\n", encoding="utf-8")
            _run(["git", "add", "."], cwd=repo)
            _run(["git", "commit", "-q", "-m", "test: cjk fuzz test"], cwd=repo)
            head_sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PARTIAL",
                {
                    "remote_exit_code": 1,
                    "cleanup_verified": True,
                    "summary_sha256": "a" * 64,
                    "fuzz_seconds": 180,
                    "passed_stages": ["go-fuzz:cjk"],
                    "failed_stages": ["docker"],
                },
                commit=head_sha,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            vr_nonreq = gate_attestation.verify_receipts_with_details(
                receipts,
                head_sha,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/cjk/cjk_unicode_test.go"],
            )
            self.assertFalse(vr_nonreq["verified"], "failed non-required stage on HEAD must block verify_receipts")
            self.assertEqual(vr_nonreq["failed_gates"], ["gcp_arm64_heavy"])
            self.assertEqual(vr_nonreq["failed_gcp_stages"], ["docker"])
            self.assertIn("head_failed_stages", vr_nonreq["invalid_reasons"]["gcp_arm64_heavy"])
            self.assertIn("docker", vr_nonreq["invalid_reasons"]["gcp_arm64_heavy"])

            # 2. fuzz_seconds >= 60 enforcement when fuzz stages passed (and legacy omission compatibility)
            bad_fuzz_metrics = {
                "remote_exit_code": 0,
                "cleanup_verified": True,
                "summary_sha256": "b" * 64,
                "fuzz_seconds": 3,
                "passed_stages": ["go-fuzz:cjk"],
                "failed_stages": [],
            }
            val_errs = gate_attestation.validate_gate_metrics(
                "gcp_arm64_heavy",
                bad_fuzz_metrics,
                status="PASS",
                changed_files=["internal/cjk/cjk_unicode_test.go"],
            )
            self.assertTrue(any("fuzz_seconds" in e for e in val_errs), val_errs)
            with self.assertRaises(gate_attestation.AttestationError):
                gate_attestation.record_attested_receipt(
                    repo,
                    "gcp_arm64_heavy",
                    "PASS",
                    bad_fuzz_metrics,
                    commit=head_sha,
                    runner="run-release-heavy-verify.sh",
                    receipts_dir=receipts,
                )
            # Raw-signed tampered receipt with fuzz_seconds=3 MUST also fail verify_receipts!
            _write_raw_signed_gate(repo, receipts, head_sha, "gcp_arm64_heavy", "PASS", bad_fuzz_metrics)
            vr_bad_fsec = gate_attestation.verify_receipts_with_details(
                receipts,
                head_sha,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/cjk/cjk_unicode_test.go"],
            )
            self.assertFalse(vr_bad_fsec["verified"])
            self.assertEqual(vr_bad_fsec["failed_gates"], ["gcp_arm64_heavy"])
            self.assertIn("fuzz_seconds", vr_bad_fsec["invalid_reasons"]["gcp_arm64_heavy"])

            # fuzz_seconds=180 PASSES!
            good_fuzz_metrics = dict(bad_fuzz_metrics, fuzz_seconds=180)
            self.assertEqual(
                gate_attestation.validate_gate_metrics(
                    "gcp_arm64_heavy",
                    good_fuzz_metrics,
                    status="PASS",
                    changed_files=["internal/cjk/cjk_unicode_test.go"],
                ),
                [],
            )
            gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PASS",
                good_fuzz_metrics,
                commit=head_sha,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            vr_good_fsec = gate_attestation.verify_receipts_with_details(
                receipts,
                head_sha,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/cjk/cjk_unicode_test.go"],
            )
            self.assertTrue(vr_good_fsec["verified"], vr_good_fsec)

            # Same-commit follow-up non-fuzz stage (docker, fuzz_seconds=3) preserves prior fuzz_seconds=180!
            _, merged_nonfuzz = gate_attestation.record_attested_receipt(
                repo,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "c" * 64,
                    "fuzz_seconds": 3,
                    "passed_stages": ["docker"],
                    "failed_stages": [],
                },
                commit=head_sha,
                runner="run-release-heavy-verify.sh",
                receipts_dir=receipts,
            )
            self.assertEqual(merged_nonfuzz["gates"]["gcp_arm64_heavy"]["metrics"]["fuzz_seconds"], 180)
            vr_merged = gate_attestation.verify_receipts_with_details(
                receipts,
                head_sha,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/cjk/cjk_unicode_test.go", "Dockerfile"],
            )
            self.assertTrue(vr_merged["verified"], vr_merged)

            # Omitting fuzz_seconds (legacy receipt) STILL passes!
            legacy_no_fsec = {
                "remote_exit_code": 0,
                "cleanup_verified": True,
                "summary_sha256": "d" * 64,
                "passed_stages": ["go-fuzz:cjk"],
                "failed_stages": [],
            }
            self.assertEqual(
                gate_attestation.validate_gate_metrics(
                    "gcp_arm64_heavy",
                    legacy_no_fsec,
                    status="PASS",
                    changed_files=["internal/cjk/cjk_unicode_test.go"],
                ),
                [],
            )

        # 3. Interrupted go_fuzz_runner.sh / cpp_fuzz_runner.sh (OOM/SIGKILL/set-e abort without TSV row)
        #    MUST populate non-empty failedStages in heavy-verify.json!
        with tempfile.TemporaryDirectory(prefix="ma-wp34-interrupted-") as td:
            root = Path(td)
            fake_repo = _init_temp_repo(root)
            hv = fake_repo / "scripts" / "heavy-verify"
            hv.mkdir(parents=True)
            shutil.copy2(SCRIPTS_DIR / "heavy-verify" / "run-all.sh", hv / "run-all.sh")
            os.chmod(hv / "run-all.sh", 0o755)

            # Stub go_fuzz_runner.sh that writes PASS for natsort, then exits 137 (OOM) before writing kobo/cjk
            stub_go = hv / "go_fuzz_runner.sh"
            stub_go.write_text(
                "#!/usr/bin/env bash\n"
                "tsv=''\n"
                "while [[ $# -gt 0 ]]; do\n"
                "  case \"$1\" in\n"
                "    --results-tsv) tsv=\"$2\"; shift 2 ;;\n"
                "    *) shift ;;\n"
                "  esac\n"
                "done\n"
                "printf 'go-fuzz:natsort\\tPASS\\t1\\tok\\n' >> \"$tsv\"\n"
                "exit 137\n",
                encoding="utf-8",
            )
            os.chmod(stub_go, 0o755)

            # Stub cpp_fuzz_runner.sh that exits 137 without writing any TSV row
            stub_cpp = hv / "cpp_fuzz_runner.sh"
            stub_cpp.write_text("#!/usr/bin/env bash\nexit 137\n", encoding="utf-8")
            os.chmod(stub_cpp, 0o755)

            # 3a: Interrupted go_fuzz_runner.sh with --fail-fast -> kobo FAIL, cjk SKIPPED
            out_go_ff = root / "out-go-ff"
            r_go_ff = _run(
                [
                    "bash", str(hv / "run-all.sh"),
                    "--out-dir", str(out_go_ff),
                    "--go-fuzz-packages", "natsort,kobo,cjk",
                    "--skip-cpp-fuzz", "--skip-soak", "--skip-resource-matrix", "--skip-docker", "--skip-apk",
                    "--fail-fast", "--no-receipt",
                ],
                cwd=fake_repo,
                check=False,
            )
            self.assertEqual(r_go_ff.returncode, 1, r_go_ff.stdout + r_go_ff.stderr)
            s_go_ff = json.loads((out_go_ff / "heavy-verify.json").read_text(encoding="utf-8"))
            self.assertFalse(s_go_ff["passed"])
            self.assertEqual(s_go_ff["passedStages"], ["go-fuzz:natsort"])
            self.assertEqual(s_go_ff["failedStages"], ["go-fuzz:kobo"])
            self.assertIn("go-fuzz:cjk", s_go_ff["skippedStages"])

            # 3b: Interrupted go_fuzz_runner.sh with --no-fail-fast -> BOTH kobo & cjk FAIL
            out_go_noff = root / "out-go-noff"
            r_go_noff = _run(
                [
                    "bash", str(hv / "run-all.sh"),
                    "--out-dir", str(out_go_noff),
                    "--go-fuzz-packages", "natsort,kobo,cjk",
                    "--skip-cpp-fuzz", "--skip-soak", "--skip-resource-matrix", "--skip-docker", "--skip-apk",
                    "--no-fail-fast", "--no-receipt",
                ],
                cwd=fake_repo,
                check=False,
            )
            self.assertEqual(r_go_noff.returncode, 1, r_go_noff.stdout + r_go_noff.stderr)
            s_go_noff = json.loads((out_go_noff / "heavy-verify.json").read_text(encoding="utf-8"))
            self.assertFalse(s_go_noff["passed"])
            self.assertEqual(s_go_noff["passedStages"], ["go-fuzz:natsort"])
            self.assertEqual(s_go_noff["failedStages"], ["go-fuzz:kobo", "go-fuzz:cjk"])

            # 3c: Interrupted cpp_fuzz_runner.sh -> cpp-fuzz FAIL with runner rc detail
            out_cpp_int = root / "out-cpp-int"
            r_cpp_int = _run(
                [
                    "bash", str(hv / "run-all.sh"),
                    "--out-dir", str(out_cpp_int),
                    "--skip-go-fuzz", "--skip-soak", "--skip-resource-matrix", "--skip-docker", "--skip-apk",
                    "--fail-fast", "--no-receipt",
                ],
                cwd=fake_repo,
                check=False,
            )
            self.assertEqual(r_cpp_int.returncode, 1, r_cpp_int.stdout + r_cpp_int.stderr)
            s_cpp_int = json.loads((out_cpp_int / "heavy-verify.json").read_text(encoding="utf-8"))
            self.assertFalse(s_cpp_int["passed"])
            self.assertEqual(s_cpp_int["failedStages"], ["cpp-fuzz"])
            cpp_row = next(st for st in s_cpp_int["stages"] if st["stage"] == "cpp-fuzz")
            self.assertIn("rc=137", cpp_row["detail"])

    def test_wp2_matrix_eleven_stage_routing_legacy_10stage_compat_canary_multitrack_and_race_lock(self) -> None:
        # 1. Verify exact 11-stage GCP_STAGE_ORDER positioning
        self.assertEqual(len(gate_attestation.GCP_STAGE_ORDER), 11)
        soak_idx = gate_attestation.GCP_STAGE_ORDER.index("soak")
        rm_idx = gate_attestation.GCP_STAGE_ORDER.index("resource-matrix")
        docker_idx = gate_attestation.GCP_STAGE_ORDER.index("docker")
        self.assertEqual(rm_idx, soak_idx + 1)
        self.assertEqual(docker_idx, rm_idx + 1)

        # 2. Verify resource-matrix positive triggers vs zero-trigger exclusions
        rm_positive = [
            "cmd/server/main.go",
            "cmd/perfseed/main.go",
            "internal/app/app.go",
            "internal/database/store.go",
            "internal/bangumi/archive_index.go",
            "internal/extmeta/index.go",
            "internal/cache/cache.go",
            "internal/archive/zip.go",
            "internal/thumbnail/service.go",
            "internal/cjk/cjk.go",
            "internal/httpserver/low_bandwidth.go",
            "internal/httpserver/auth_middleware.go",
            "internal/httpserver/maintenance_gate.go",
            "go.mod",
            "go.sum",
            "scripts/heavy-verify/resource_matrix_runner.py",
            "scripts/heavy-verify/run-all.sh",
        ]
        for rel in rm_positive:
            stages, _ = gate_attestation.compute_required_gcp_stages([rel])
            self.assertIn("resource-matrix", stages, f"{rel} must trigger resource-matrix (got {stages})")

        rm_negative = [
            "docs/GUIDE.md",
            "README.md",
            "internal/httpserver/static/ui/src/00-core.js",
            "internal/httpserver/static/ui/app.css",
            "android/app/src/main/App.kt",
            "web/reader/host/BubbleHost.ts",
            "internal/kobo/service.go",
            "internal/httpserver/kobo.go",
            "internal/scanner/manager.go",
            "internal/database/store_test.go",
            "internal/buildinfo/buildinfo.go",
            "internal/testutil/helper.go",
            "internal/testsqlplan/analyzer.go",
            "internal/perfbench/bench.go",
        ]
        for rel in rm_negative:
            stages, _ = gate_attestation.compute_required_gcp_stages([rel])
            self.assertNotIn("resource-matrix", stages, f"{rel} must NOT trigger resource-matrix (got {stages})")

        # 3. Historical 10-stage ancestor receipt compatibility (no schema error; inherits old 10 stages, leaves resource-matrix uncovered)
        with tempfile.TemporaryDirectory(prefix="ma-wp2-legacy10-") as td:
            root = Path(td)
            repo = _init_temp_repo(root)
            receipts = root / "receipts"
            base_sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            (repo / "internal" / "database").mkdir(parents=True)
            (repo / "internal" / "database" / "store.go").write_text("package database\n", encoding="utf-8")
            (repo / "android" / "app" / "src" / "main").mkdir(parents=True)
            (repo / "android" / "app" / "src" / "main" / "App.kt").write_text("class App\n", encoding="utf-8")
            _run(["git", "add", "."], cwd=repo)
            _run(["git", "commit", "-q", "-m", "feat: db + android"], cwd=repo)
            anc10 = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            # Write a pre-WP2 10-stage explicit receipt (missing "resource-matrix" in passed/failed/skipped)
            _write_raw_signed_gate(
                repo,
                receipts,
                anc10,
                "gcp_arm64_heavy",
                "PASS",
                {
                    "remote_exit_code": 0,
                    "cleanup_verified": True,
                    "summary_sha256": "e" * 64,
                    "fuzz_seconds": 180,
                    "passed_stages": ["go-fuzz:kobo", "soak", "docker", "apk"],
                    "failed_stages": [],
                    "skipped_stages": [
                        "go-fuzz:archive", "go-fuzz:extmeta", "go-fuzz:natsort",
                        "go-fuzz:cd2watch", "go-fuzz:cjk", "cpp-fuzz",
                    ],
                },
            )
            (repo / "docs").mkdir(parents=True)
            (repo / "docs" / "note.md").write_text("# doc\n", encoding="utf-8")
            _run(["git", "add", "."], cwd=repo)
            _run(["git", "commit", "-q", "-m", "docs: follow-up"], cwd=repo)
            head_sha = _run(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            # When changed_files require resource-matrix -> inherits old 4 stages cleanly, ONLY resource-matrix missing!
            vr_rm = gate_attestation.verify_receipts_with_details(
                receipts,
                head_sha,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["internal/database/store.go", "android/app/src/main/App.kt", "docs/note.md"],
                base_ref=base_sha,
            )
            self.assertFalse(vr_rm["verified"])
            self.assertEqual(vr_rm["failed_gates"], [])
            self.assertEqual(vr_rm["missing_gates"], ["gcp_arm64_heavy"])
            self.assertEqual(vr_rm["missing_gcp_stages"], ["resource-matrix"])
            self.assertEqual(
                vr_rm["inherited_gcp_stages"],
                {"go-fuzz:kobo": anc10, "soak": anc10, "docker": anc10, "apk": anc10},
            )

            # When changed_files do NOT require resource-matrix (only android) -> PASSES via 10-stage ancestor!
            vr_apk = gate_attestation.verify_receipts_with_details(
                receipts,
                head_sha,
                ["gcp_arm64_heavy"],
                repo=repo,
                changed_files=["android/app/src/main/App.kt", "docs/note.md"],
                base_ref=base_sha,
            )
            self.assertTrue(vr_apk["verified"], vr_apk)
            self.assertEqual(vr_apk["inherited_gcp_stages"], {"apk": anc10})

            # 4. local_real_upgrade_canary multi-track metrics validation (backward compatible with legacy receipts)
            # 4a. Legacy canary receipt omitting tracks_* fields STILL passes
            self.assertEqual(
                gate_attestation.validate_gate_metrics("local_real_upgrade_canary", _valid_canary_metrics()),
                [],
            )
            # 4b. Full dual-track live receipt passes
            dual_ok = _valid_canary_metrics(
                live_25600_upgraded=True,
                tracks_executed=["adjacent", "cross_era_v470"],
                historical_backup_tracks_passed=True,
                tracks_detail={
                    "adjacent": {"passed": True, "upgrade_ms": 1200},
                    "cross_era_v470": {"passed": True, "upgrade_ms": 4800},
                },
            )
            self.assertEqual(
                gate_attestation.validate_gate_metrics("local_real_upgrade_canary", dual_ok),
                [],
            )
            # 4c. Single-track non-live dev mode passes with ["adjacent"]
            single_dev = _valid_canary_metrics(
                live_25600_upgraded=False,
                single_track_mode=True,
                tracks_executed=["adjacent"],
                historical_backup_tracks_passed=True,
            )
            self.assertEqual(
                gate_attestation.validate_gate_metrics("local_real_upgrade_canary", single_dev),
                [],
            )
            # 4d. Reject invalid multi-track combinations
            for bad_mt in (
                {"tracks_executed": ["adjacent", "cross_era_v470"], "historical_backup_tracks_passed": False},
                {"tracks_executed": ["adjacent", "cross_era_v470"]},
                {"historical_backup_tracks_passed": True},
                {"tracks_executed": ["adjacent"], "historical_backup_tracks_passed": True},
                {"tracks_executed": ["cross_era_v470"], "historical_backup_tracks_passed": True},
                # Cannot bypass dual-track with single_track_mode=True when live_25600_upgraded=True!
                {
                    "live_25600_upgraded": True,
                    "single_track_mode": True,
                    "tracks_executed": ["adjacent"],
                    "historical_backup_tracks_passed": True,
                },
                {
                    "tracks_executed": ["adjacent", "cross_era_v470"],
                    "historical_backup_tracks_passed": True,
                    "tracks_detail": "not-a-dict",
                },
                {
                    "tracks_executed": ["adjacent", "cross_era_v470"],
                    "historical_backup_tracks_passed": True,
                    "tracks_detail": {"adjacent": {"passed": False}},
                },
                # tracks_detail entry missing "passed" key must be rejected!
                {
                    "tracks_executed": ["adjacent", "cross_era_v470"],
                    "historical_backup_tracks_passed": True,
                    "tracks_detail": {
                        "adjacent": {"upgrade_ms": 1200},
                        "cross_era_v470": {"passed": True},
                    },
                },
                # tracks_detail alone without tracks_executed / historical_backup_tracks_passed must be rejected!
                {
                    "tracks_detail": {
                        "adjacent": {"passed": True},
                        "cross_era_v470": {"passed": True},
                    },
                },
            ):
                errs = gate_attestation.validate_gate_metrics(
                    "local_real_upgrade_canary", _valid_canary_metrics(**bad_mt)
                )
                self.assertTrue(errs, f"expected multi-track rejection for {bad_mt}")

        # 5. scripts/go-test-race.sh ma-heavy-lock auto-wrap & anti-recursion guard
        with tempfile.TemporaryDirectory(prefix="ma-wp2-racelock-") as td:
            root = Path(td)
            stub_bin = root / "bin"
            stub_bin.mkdir()
            for tool in ("bash", "sh", "env", "git", "date", "tr", "dirname"):
                found = shutil.which(tool)
                if found:
                    os.symlink(found, stub_bin / tool)

            lock_log = root / "lock-invocations.txt"
            go_log = root / "go-invocations.txt"

            # Stub ma-heavy-lock that records invocation (including whether MA_HEAVY_LOCK_HELD was leaked)
            # and deliberately does NOT set MA_HEAVY_LOCK_HELD=1 to prove internal anti-recursion works!
            stub_lock = stub_bin / "ma-heavy-lock"
            stub_lock.write_text(
                "#!/usr/bin/env bash\n"
                f"printf 'HELD=%s ARGS=%s\\n' \"${{MA_HEAVY_LOCK_HELD:-unset}}\" \"$*\" >> {str(lock_log)!r}\n"
                "while [[ $# -gt 0 ]]; do\n"
                "  if [[ \"$1\" == \"--\" ]]; then shift; break; fi\n"
                "  shift\n"
                "done\n"
                "exec \"$@\"\n",
                encoding="utf-8",
            )
            os.chmod(stub_lock, 0o755)

            stub_go = stub_bin / "go"
            stub_go.write_text(
                "#!/usr/bin/env bash\n"
                f"printf '%s\\n' \"$*\" >> {str(go_log)!r}\n"
                "if [[ \"$1\" == \"list\" ]]; then\n"
                "  echo 'example.test/pkg/a'\n"
                "  exit 0\n"
                "fi\n"
                "exit 0\n",
                encoding="utf-8",
            )
            os.chmod(stub_go, 0o755)

            race_script = SCRIPTS_DIR / "go-test-race.sh"

            # 5a. When ma-heavy-lock is on PATH and MA_HEAVY_LOCK_HELD is unset -> wraps ONCE without recursion!
            res_wrap = _run(
                ["bash", str(race_script), "--no-receipt", "./example"],
                cwd=REPO_ROOT,
                env=_git_env({"PATH": str(stub_bin)}),
                check=False,
            )
            self.assertEqual(res_wrap.returncode, 0, res_wrap.stdout + res_wrap.stderr)
            lock_lines = lock_log.read_text(encoding="utf-8").splitlines()
            self.assertEqual(len(lock_lines), 1, f"expected exactly 1 lock invocation, got {lock_lines}")
            self.assertIn("HELD=unset", lock_lines[0])
            self.assertIn("--label go-test-race --", lock_lines[0])

            # 5b. When MA_HEAVY_LOCK_HELD=1 -> skips lock completely!
            lock_log.unlink()
            res_held = _run(
                ["bash", str(race_script), "--no-receipt", "./example"],
                cwd=REPO_ROOT,
                env=_git_env({"PATH": str(stub_bin), "MA_HEAVY_LOCK_HELD": "1"}),
                check=False,
            )
            self.assertEqual(res_held.returncode, 0, res_held.stdout + res_held.stderr)
            self.assertFalse(lock_log.exists(), "lock must not be invoked when MA_HEAVY_LOCK_HELD=1")

            # 5c. Without ma-heavy-lock on PATH (CI environment) -> runs directly with exit 0!
            stub_lock.unlink()
            res_ci = _run(
                ["bash", str(race_script), "--no-receipt", "./example"],
                cwd=REPO_ROOT,
                env=_git_env({"PATH": str(stub_bin)}),
                check=False,
            )
            self.assertEqual(res_ci.returncode, 0, res_ci.stdout + res_ci.stderr)


if __name__ == "__main__":
    unittest.main()
