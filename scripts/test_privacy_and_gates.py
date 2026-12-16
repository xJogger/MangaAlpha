"""Unit & real-Git E2E tests for WP4 (privacy-history-scan, compute-required-gates, pre-push)."""

from __future__ import annotations

import json
import os
from pathlib import Path
import shutil
import stat
import subprocess
import sys
import tempfile
import unittest


REPO_ROOT = Path(__file__).resolve().parents[1]
SCRIPTS_DIR = REPO_ROOT / "scripts"
PRIVACY_SCANNER = SCRIPTS_DIR / "privacy-history-scan.py"
GATES_TOOL = SCRIPTS_DIR / "compute-required-gates.py"
PRE_PUSH_HOOK = SCRIPTS_DIR / "git-hooks" / "pre-push"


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


class ComputeRequiredGatesTests(unittest.TestCase):
    def _run_gates(self, repo: Path, receipts_dir: Path, extra_args: list[str], check: bool = True) -> subprocess.CompletedProcess[str]:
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
            check=check,
        )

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

            # 1. Docs-only change
            c_docs = commit_files(["docs/GUIDE.md"], "docs: update guide")
            r_docs_patch = json.loads(
                self._run_gates(repo, receipts, ["--base", base, "--head", c_docs, "--tag", "v4.5.2", "--json"]).stdout
            )
            self.assertEqual(r_docs_patch["required_gates"], ["fast_ci"])

            # Same docs-only change on v4.6.0 MUST require gcp_arm64_heavy!
            r_docs_minor = json.loads(
                self._run_gates(repo, receipts, ["--base", base, "--head", c_docs, "--tag", "v4.6.0", "--json"]).stdout
            )
            self.assertEqual(r_docs_minor["required_gates"], ["fast_ci", "gcp_arm64_heavy"])

            # 2. Pure Go non-high-risk package (internal/natsort)
            c_go = commit_files(["internal/natsort/sort.go"], "fix: natsort")
            r_go = json.loads(
                self._run_gates(repo, receipts, ["--base", c_docs, "--head", c_go, "--tag", "v4.5.2", "--json"]).stdout
            )
            self.assertEqual(r_go["required_gates"], ["fast_ci", "go_race"])

            # 3. High-risk patch directory (internal/database) -> triggers gcp_arm64_heavy on v4.5.2!
            c_db = commit_files(["internal/database/store.go"], "fix: db tx")
            r_db = json.loads(
                self._run_gates(repo, receipts, ["--base", c_go, "--head", c_db, "--tag", "v4.5.2", "--json"]).stdout
            )
            self.assertEqual(r_db["required_gates"], ["fast_ci", "go_race", "gcp_arm64_heavy"])

            # 4. Bubble JNI + WASM + host changes -> cpp_fuzz_60s, web_e2e_dual, real_bubble_5a, android_kvm_smoke, gcp_arm64_heavy
            c_bubble = commit_files(
                [
                    "android/app/src/main/jni/bubble_detector_core.cpp",
                    "web/reader/host/NaturalBubbleStickerEngine.ts",
                    "web/reader/public/models/bubble_core.wasm",
                ],
                "feat: bubble core tweak",
            )
            r_bubble = json.loads(
                self._run_gates(repo, receipts, ["--base", c_db, "--head", c_bubble, "--tag", "v4.5.2", "--json"]).stdout
            )
            self.assertEqual(
                r_bubble["required_gates"],
                ["fast_ci", "cpp_fuzz_60s", "web_e2e_dual", "real_bubble_5a", "android_kvm_smoke", "gcp_arm64_heavy"],
            )

            # 5. Android reader overlay / NativeReaderActivity touches real_bubble_5a + android_kvm_smoke
            c_android_overlay = commit_files(
                ["android/app/src/main/java/io/github/xjogger/fakekomga115/NativeReaderActivity.kt"],
                "fix: reader overlay gesture",
            )
            r_overlay = json.loads(
                self._run_gates(repo, receipts, ["--base", c_bubble, "--head", c_android_overlay, "--tag", "v4.5.2", "--json"]).stdout
            )
            self.assertEqual(r_overlay["required_gates"], ["fast_ci", "real_bubble_5a", "android_kvm_smoke"])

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

            # Record fast_ci=PASS, go_race=FAIL -> still fails
            self._run_gates(repo, receipts, ["--record-receipt", "fast_ci", "--commit", sha1[:10], "--status", "PASS", "--evidence", "ok"])
            self._run_gates(repo, receipts, ["--record-receipt", "go_race", "--commit", "HEAD", "--status", "FAIL", "--evidence", "race"])
            fail_bad = self._run_gates(
                repo, receipts, ["--base", base, "--head", sha1, "--verify-receipts", "--json"], check=False
            )
            self.assertEqual(fail_bad.returncode, 1)
            self.assertEqual(json.loads(fail_bad.stdout)["failed_gates"], ["go_race"])

            # Update go_race=PASS -> verifies cleanly & file mode is 0600
            self._run_gates(repo, receipts, ["--record-receipt", "go_race", "--commit", sha1, "--status", "PASS", "--evidence", "all green"])
            ok_res = self._run_gates(
                repo, receipts, ["--base", base, "--head", sha1, "--verify-receipts", "--json"], check=False
            )
            self.assertEqual(ok_res.returncode, 0, ok_res.stderr)
            rfile = receipts / f"{sha1}.json"
            self.assertTrue(rfile.is_file())
            self.assertEqual(stat.S_IMODE(rfile.stat().st_mode), 0o600)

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


class PrePushHookE2ETests(unittest.TestCase):
    def _setup_clone_with_hook(self, root: Path) -> tuple[Path, Path, Path, Path]:
        bare = root / "remote.git"
        _run(["git", "init", "-q", "--bare", str(bare)], cwd=root)

        clone = root / "clone"
        _run(["git", "clone", "-q", str(bare), str(clone)], cwd=root)
        _run(["git", "checkout", "-q", "-b", "main"], cwd=clone)

        # Copy the real scripts into the temporary repo so pre-push resolves them cleanly via REPO_ROOT.
        (clone / "scripts" / "git-hooks").mkdir(parents=True)
        shutil.copy2(PRIVACY_SCANNER, clone / "scripts" / "privacy-history-scan.py")
        shutil.copy2(GATES_TOOL, clone / "scripts" / "compute-required-gates.py")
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

        env = _git_env({
            "MA_GATE_RECEIPTS_DIR": str(receipts),
            "MA_PRIVACY_DENYLIST_FILE": str(denylist),
        })
        # Push initial clean main + baseline tag v9.9.8 (record fast_ci first for v9.9.8)
        init_sha = _run(["git", "rev-parse", "HEAD"], cwd=clone).stdout.strip()
        _run(
            [
                sys.executable,
                str(clone / "scripts" / "compute-required-gates.py"),
                "--repo",
                str(clone),
                "--receipts-dir",
                str(receipts),
                "--record-receipt",
                "fast_ci",
                "--commit",
                init_sha,
                "--status",
                "PASS",
                "--evidence",
                "bootstrap",
            ],
            cwd=clone,
            env=env,
        )
        _run(["git", "push", "-q", "-u", "origin", "main", "v9.9.8"], cwd=clone, env=env)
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

            # 2. Clean dev branch touching Go + bubble code pushes cleanly without Layer 2 receipts
            _run(["git", "checkout", "-q", "main"], cwd=clone)
            _run(["git", "checkout", "-q", "-b", "feat/clean-work"], cwd=clone)
            (clone / "internal" / "natsort").mkdir(parents=True, exist_ok=True)
            (clone / "internal" / "natsort" / "cmp.go").write_text("package natsort\n", encoding="utf-8")
            _run(["git", "add", "internal/natsort/cmp.go"], cwd=clone)
            _run(["git", "commit", "-q", "-m", "feat: clean natsort"], cwd=clone)

            branch_push = _run(["git", "push", "origin", "feat/clean-work"], cwd=clone, env=base_env, check=False)
            self.assertEqual(branch_push.returncode, 0, branch_push.stderr)

            # 3. Formal release tag v9.9.9 without receipts -> HARD BLOCKED by Layer 2
            _run(["git", "tag", "v9.9.9"], cwd=clone)
            tag_sha = _run(["git", "rev-parse", "v9.9.9^{commit}"], cwd=clone).stdout.strip()
            blocked_tag = _run(["git", "push", "origin", "v9.9.9"], cwd=clone, env=base_env, check=False)
            self.assertNotEqual(blocked_tag.returncode, 0, "Missing receipts MUST block formal v9.9.9 tag push!")
            self.assertIn("LAYER 2", blocked_tag.stderr)
            self.assertIn("go_race", blocked_tag.stderr)

            # 3b. Too-short waiver reason (< 8 chars) MUST STILL BE BLOCKED!
            short_waiver_env = dict(
                base_env,
                MA_GATE_WAIVER_APPROVED_BY_USER="1",
                MA_GATE_WAIVER_REASON="   too   ",
            )
            blocked_short = _run(["git", "push", "origin", "v9.9.9"], cwd=clone, env=short_waiver_env, check=False)
            self.assertNotEqual(blocked_short.returncode, 0)

            # 4. Record required receipts (fast_ci + go_race) for exact SHA -> v9.9.9 push PASSES!
            for gate in ("fast_ci", "go_race"):
                _run(
                    [
                        sys.executable,
                        str(clone / "scripts" / "compute-required-gates.py"),
                        "--repo",
                        str(clone),
                        "--receipts-dir",
                        str(receipts),
                        "--record-receipt",
                        gate,
                        "--commit",
                        tag_sha,
                        "--status",
                        "PASS",
                        "--evidence",
                        f"verified {gate}",
                    ],
                    cwd=clone,
                    env=base_env,
                )
            ok_tag = _run(["git", "push", "origin", "v9.9.9"], cwd=clone, env=base_env, check=False)
            self.assertEqual(ok_tag.returncode, 0, ok_tag.stderr)
            self.assertIn("LAYER 2", ok_tag.stderr)

            # 5. New commit + formal tag v9.9.10 without receipts + valid 2A human waiver -> ALLOWED + audit logged!
            (clone / "internal" / "database").mkdir(parents=True, exist_ok=True)
            (clone / "internal" / "database" / "patch.go").write_text("package database\n", encoding="utf-8")
            _run(["git", "add", "internal/database/patch.go"], cwd=clone)
            _run(["git", "commit", "-q", "-m", "fix: hotfix db"], cwd=clone)
            _run(["git", "tag", "v9.9.10"], cwd=clone)
            tag10_sha = _run(["git", "rev-parse", "v9.9.10^{commit}"], cwd=clone).stdout.strip()

            approved_env = dict(
                base_env,
                MA_GATE_WAIVER_APPROVED_BY_USER="1",
                MA_GATE_WAIVER_REASON="Emergency hotfix explicitly approved by maintainer",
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
            self.assertEqual(entry["skipped_gates"], ["fast_ci", "go_race", "gcp_arm64_heavy"])
            self.assertEqual(entry["reason"], "Emergency hotfix explicitly approved by maintainer")


if __name__ == "__main__":
    unittest.main()
