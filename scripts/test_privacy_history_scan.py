"""Unit & real-Git history tests for scripts/privacy-history-scan.py."""

from __future__ import annotations

import importlib.util
import json
from pathlib import Path
import sqlite3
import sys
import tempfile
import time
import unittest


REPO_ROOT = Path(__file__).resolve().parents[1]
LIB_DIR = REPO_ROOT / "scripts" / "lib"
HELPERS_DIR = REPO_ROOT / "scripts" / "helpers"
for _p in (LIB_DIR, HELPERS_DIR):
    if str(_p) not in sys.path:
        sys.path.insert(0, str(_p))

from gate_test_fixtures import (  # noqa: E402
    PRIVACY_SCANNER,
    git_env,
    init_temp_repo,
    run_cmd,
)


class PrivacyHistoryScannerTests(unittest.TestCase):
    def test_detects_deleted_file_secret_in_commit_history_and_masks_output(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-priv-hist-") as td:
            root = Path(td)
            repo = init_temp_repo(root)
            base_sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            fake_token = "ghp_" + "Z9y8X7w6V5u4T3s2R1q0P9o8N7"
            fake_home = "/home/" + "syntheticperson88/private/notes.txt"
            leak_file = repo / "ephemeral_leak.txt"
            leak_file.write_text(f"token={fake_token}\npath={fake_home}\n", encoding="utf-8")
            run_cmd(["git", "add", "ephemeral_leak.txt"], cwd=repo)
            leak_commit = run_cmd(["git", "commit", "-q", "-m", "feat: add temp file"], cwd=repo)
            self.assertEqual(leak_commit.returncode, 0)
            leak_sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            # Delete the leaked file in a subsequent commit so `git diff base..head` is empty!
            run_cmd(["git", "rm", "-q", "ephemeral_leak.txt"], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "chore: remove temp file"], cwd=repo)
            head_sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            self.assertEqual(run_cmd(["git", "diff", "--name-only", f"{base_sha}..{head_sha}"], cwd=repo).stdout.strip(), "")

            res = run_cmd(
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
            repo = init_temp_repo(root)

            # Missing denylist without --require-denylist -> PASS (0)
            ok_missing = run_cmd(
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
            fail_missing = run_cmd(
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
            run_cmd(["git", "add", "config.md"], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "docs: add sample"], cwd=repo)

            res = run_cmd(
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
            repo = init_temp_repo(root)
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
            run_cmd(["git", "add", "guide.md", "test_fixture_allowed.py"], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "docs: add safe examples"], cwd=repo)

            clean_res = run_cmd(
                [sys.executable, str(PRIVACY_SCANNER), "--repo", str(repo), "--working-tree", "--denylist", absent_deny],
                cwd=repo,
                check=False,
            )
            self.assertEqual(clean_res.returncode, 0, clean_res.stderr)

            # 2. Inline marker MUST NOT work in non-test files!
            base = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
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
            run_cmd(["git", "add", "prod.py"], cwd=repo)
            run_cmd(
                ["git", "commit", "-q", "-m", "chore: debug on /home/" + "secretdev99/app"],
                cwd=repo,
                env=git_env({"GIT_AUTHOR_EMAIL": "dev@" + fake_meta_ip}),
            )
            head = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            dirty_res = run_cmd(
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
            repo = init_temp_repo(root)
            # Force quotePath=true in repo config to prove scanner overrides via -c core.quotePath=false
            run_cmd(["git", "config", "core.quotePath", "true"], cwd=repo)
            denylist = root / "cjk-denylist.txt"
            denylist.write_text("星云秘密代号\n", encoding="utf-8")

            # Seed a test file and a binary Chinese file that will be deleted/updated in the next commit
            (repo / "test_seed.py").write_text("# seed\n", encoding="utf-8")
            (repo / "中文目录").mkdir()
            (repo / "中文目录" / "二进制.dat").write_bytes(b"\x00\x01\x02\x03")
            run_cmd(["git", "add", "."], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "chore: seed"], cwd=repo)
            base_sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            # Single commit: delete test_seed.py, add Chinese path matching denylist, add "dir b/" path,
            # and add prod file with inline test-fixture marker (must NOT inherit test_seed.py identity!).
            run_cmd(["git", "rm", "-q", "test_seed.py"], cwd=repo)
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
            run_cmd(["git", "add", "-A"], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "feat: mixed cjk and space paths"], cwd=repo)
            head_sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            res = run_cmd(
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
            repo = init_temp_repo(root)
            absent_deny = str(root / "absent.txt")
            base_sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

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

            run_cmd(["git", "add", "."], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "feat: add binary-disguised secrets"], cwd=repo)
            mid_sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()

            # 1. Working-tree scan MUST catch all 4 files!
            wt_res = run_cmd(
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
            run_cmd(["git", "rm", "-q", "nul_payload.dat", "utf16_le.txt", "attr_secret.custom", "leaked_state.db"], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "chore: delete binary files"], cwd=repo)
            head_sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            self.assertNotEqual(mid_sha, head_sha)

            hist_res = run_cmd(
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
            run_cmd(["git", "init", "-q", "--bare", str(private_bare)], cwd=root)
            run_cmd(["git", "init", "-q", "--bare", str(public_bare)], cwd=root)

            repo = init_temp_repo(root)
            run_cmd(["git", "remote", "add", "private", str(private_bare)], cwd=repo)
            run_cmd(["git", "remote", "add", "public", str(public_bare)], cwd=repo)

            # Commit secret then delete it, and push to `private` so refs/remotes/private/main covers it!
            fake_tok = "ghp_" + "P1r2I3v4A5t6E7r8E9m0O1t2"
            (repo / "old_secret.txt").write_text(f"TOKEN={fake_tok}\n", encoding="utf-8")
            run_cmd(["git", "add", "old_secret.txt"], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "feat: add private secret"], cwd=repo)
            run_cmd(["git", "rm", "-q", "old_secret.txt"], cwd=repo)
            run_cmd(["git", "commit", "-q", "-m", "chore: remove secret"], cwd=repo)
            run_cmd(["git", "push", "-q", "private", "main"], cwd=repo)

            head_sha = run_cmd(["git", "rev-parse", "HEAD"], cwd=repo).stdout.strip()
            zero_oid = "0" * 40
            absent_deny = str(root / "absent.txt")

            # First push to brand-new `public` remote (0 refs in refs/remotes/public/) MUST scan full history!
            res_pub = run_cmd(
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
            res_url = run_cmd(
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


if __name__ == "__main__":
    unittest.main()
