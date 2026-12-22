#!/usr/bin/env python3
"""Offline unit tests for scripts/ci/sanitize-ubuntu-apt.sh and CI workflows."""

from __future__ import annotations

import fnmatch
import os
from pathlib import Path
import re
import stat
import subprocess
import tempfile
import unittest


REPO_ROOT = Path(__file__).resolve().parents[2]
SCRIPT_PATH = REPO_ROOT / "scripts" / "ci" / "sanitize-ubuntu-apt.sh"
TEST_WORKFLOW = REPO_ROOT / ".github" / "workflows" / "test.yml"
EXTENDED_WORKFLOW = REPO_ROOT / ".github" / "workflows" / "extended-verify.yml"
PERF_WORKFLOW = REPO_ROOT / ".github" / "workflows" / "perf-bench.yml"

_STRIPPED_BASH_ENV_VARS = ("BASH_ENV", "ENV", "SSH_CLIENT", "SSH_CONNECTION", "SSH2_CLIENT")


def _clean_bash_env(
    extra: dict[str, str] | None = None,
    *,
    unset: tuple[str, ...] = (),
) -> dict[str, str]:
    env = os.environ.copy()
    for var in _STRIPPED_BASH_ENV_VARS:
        env.pop(var, None)
    for var in unset:
        env.pop(var, None)
    if extra:
        env.update(extra)
    return env


def _run_bash_c(
    command: str,
    *,
    args: tuple[str, ...] = (),
    env: dict[str, str] | None = None,
) -> subprocess.CompletedProcess[str]:
    run_env = _clean_bash_env() if env is None else env
    argv = ["bash", "--noprofile", "--norc", "-euo", "pipefail", "-c", command]
    if args:
        argv.extend(["--", *args])
    return subprocess.run(
        argv,
        capture_output=True,
        text=True,
        env=run_env,
        check=False,
    )


def _run_sanitize_script(
    *script_args: str,
    env: dict[str, str] | None = None,
) -> subprocess.CompletedProcess[str]:
    return _run_bash_c(
        'bash --noprofile --norc "$@"',
        args=(str(SCRIPT_PATH), *script_args),
        env=env,
    )


def _strip_yaml_quotes(value: str) -> str:
    value = value.strip()
    if len(value) >= 2 and value[0] == value[-1] and value[0] in ("'", '"'):
        return value[1:-1]
    return value


def _extract_top_level_section(text: str, key: str) -> str:
    lines = text.splitlines()
    start_idx = None
    header_re = re.compile(rf"^{re.escape(key)}:\s*(?:#.*)?$")
    top_key_re = re.compile(r"^[A-Za-z0-9_-]+:")
    for idx, line in enumerate(lines):
        if header_re.match(line):
            start_idx = idx + 1
            break
    if start_idx is None:
        raise AssertionError(f"missing top-level YAML key '{key}:'")
    collected: list[str] = []
    for line in lines[start_idx:]:
        if line and not line[0].isspace() and top_key_re.match(line):
            break
        collected.append(line)
    return "\n".join(collected)


def _validate_basic_yaml_syntax(path: Path, text: str) -> None:
    lines = text.splitlines()
    in_block_indent: int | None = None
    top_level_keys: set[str] = set()
    job_keys: set[str] = set()
    in_jobs = False

    for lineno, line in enumerate(lines, start=1):
        if in_block_indent is not None:
            stripped = line.lstrip(" ")
            indent = len(line) - len(stripped)
            if stripped == "" or indent > in_block_indent:
                continue
            in_block_indent = None

        if "\t" in line[: len(line) - len(line.lstrip())]:
            raise AssertionError(f"{path}:{lineno}: tab character used for YAML indentation")

        stripped = line.strip()
        if not stripped or stripped.startswith("#"):
            continue

        indent = len(line) - len(line.lstrip(" "))
        if indent == 0:
            top_m = re.match(r"^([A-Za-z0-9_-]+):", stripped)
            if not top_m:
                raise AssertionError(f"{path}:{lineno}: invalid top-level YAML line: {line!r}")
            top_key = top_m.group(1)
            if top_key in top_level_keys:
                raise AssertionError(f"{path}:{lineno}: duplicate top-level YAML key {top_key!r}")
            top_level_keys.add(top_key)
            in_jobs = top_key == "jobs"
        elif in_jobs and indent == 2 and not stripped.startswith("-"):
            job_m = re.match(r"^([A-Za-z0-9_-]+):\s*(?:#.*)?$", stripped)
            if job_m:
                job_id = job_m.group(1)
                if job_id in job_keys:
                    raise AssertionError(f"{path}:{lineno}: duplicate job key {job_id!r}")
                job_keys.add(job_id)

        if re.search(r":\s*[|>][+-]?\s*(?:#.*)?$", stripped):
            in_block_indent = indent
            continue

        # Check non-block lines for basic key/sequence structure and balanced quotes.
        if not (
            stripped.startswith("- ")
            or stripped == "-"
            or ":" in stripped
        ):
            raise AssertionError(f"{path}:{lineno}: unexpected YAML line outside block scalar: {line!r}")

        in_single = False
        in_double = False
        escaped = False
        for ch in stripped:
            if escaped:
                escaped = False
                continue
            if ch == "\\" and in_double:
                escaped = True
                continue
            if ch == "'" and not in_double:
                in_single = not in_single
            elif ch == '"' and not in_single:
                in_double = not in_double
            elif ch == "#" and not in_single and not in_double:
                break
        if in_single or in_double:
            raise AssertionError(f"{path}:{lineno}: unbalanced quote in YAML line: {line!r}")

    for required in ("name", "on", "permissions", "jobs"):
        if required not in top_level_keys:
            raise AssertionError(f"{path}: missing required top-level key {required}:")


def _parse_on_push_trigger(text: str) -> tuple[bool, list[str], list[str], list[str]]:
    """Parse on.push -> (has_push, branches, tags, tags_ignore)."""
    on_section = _extract_top_level_section(text, "on")
    lines = on_section.splitlines()

    push_idx = None
    push_indent = 0
    for idx, line in enumerate(lines):
        stripped = line.strip()
        if not stripped or stripped.startswith("#"):
            continue
        indent = len(line) - len(line.lstrip(" "))
        if re.match(r"^push:\s*(?:#.*)?$", stripped):
            push_idx = idx
            push_indent = indent
            break

    if push_idx is None:
        return (False, [], [], [])

    branches: list[str] = []
    tags: list[str] = []
    tags_ignore: list[str] = []
    active_list: list[str] | None = None
    active_indent = -1

    for line in lines[push_idx + 1 :]:
        stripped = line.strip()
        if not stripped or stripped.startswith("#"):
            continue
        indent = len(line) - len(line.lstrip(" "))
        if indent <= push_indent:
            break

        if active_list is not None and indent > active_indent and stripped.startswith("- "):
            active_list.append(_strip_yaml_quotes(stripped[2:].split("#", 1)[0]))
            continue

        active_list = None
        for key_name, bucket in (
            ("branches", branches),
            ("tags", tags),
            ("tags-ignore", tags_ignore),
        ):
            m = re.match(rf"^{re.escape(key_name)}:\s*(.*)$", stripped)
            if m:
                rest = m.group(1).split("#", 1)[0].strip()
                if rest.startswith("[") and rest.endswith("]"):
                    for item in rest[1:-1].split(","):
                        item = _strip_yaml_quotes(item)
                        if item:
                            bucket.append(item)
                else:
                    active_list = bucket
                    active_indent = indent
                break

    return (True, branches, tags, tags_ignore)


def _extract_job_step_runs(text: str) -> dict[str, list[tuple[str, str]]]:
    """Return {job_id: [(step_name, run_script), ...]} from a GitHub workflow."""
    jobs_section = _extract_top_level_section(text, "jobs")
    lines = jobs_section.splitlines()

    jobs: dict[str, list[tuple[str, str]]] = {}
    current_job: str | None = None
    in_steps = False
    steps_indent = -1
    current_step_name = "<unnamed>"

    idx = 0
    while idx < len(lines):
        line = lines[idx]
        stripped = line.strip()
        indent = len(line) - len(line.lstrip(" "))

        if not stripped or stripped.startswith("#"):
            idx += 1
            continue

        # Top-level job key under jobs: (2-space indent)
        if indent == 2 and stripped.endswith(":") and not stripped.startswith("-"):
            current_job = stripped[:-1].strip()
            jobs[current_job] = []
            in_steps = False
            idx += 1
            continue

        if current_job is None:
            idx += 1
            continue

        if indent == 4 and re.match(r"^steps:\s*(?:#.*)?$", stripped):
            in_steps = True
            steps_indent = indent
            idx += 1
            continue

        if in_steps and indent <= steps_indent:
            in_steps = False
            idx += 1
            continue

        if not in_steps:
            idx += 1
            continue

        if stripped.startswith("- "):
            current_step_name = "<unnamed>"
            after_dash = stripped[2:].strip()
            if after_dash.startswith("name:"):
                current_step_name = _strip_yaml_quotes(after_dash[len("name:") :])
            elif after_dash.startswith("run:"):
                run_val = after_dash[len("run:") :].strip()
                if run_val in ("|", "|-", "|+", ">", ">-", ">+"):
                    block_indent = indent + 2
                    block_lines: list[str] = []
                    idx += 1
                    while idx < len(lines):
                        bline = lines[idx]
                        if bline.strip() == "":
                            block_lines.append("")
                            idx += 1
                            continue
                        bindent = len(bline) - len(bline.lstrip(" "))
                        if bindent <= block_indent:
                            break
                        block_lines.append(bline[bindent if bindent < block_indent + 2 else block_indent + 2 :])
                        idx += 1
                    jobs[current_job].append((current_step_name, "\n".join(block_lines)))
                    continue
                jobs[current_job].append((current_step_name, run_val))
            idx += 1
            continue

        if stripped.startswith("name:"):
            current_step_name = _strip_yaml_quotes(stripped[len("name:") :])
            idx += 1
            continue

        if stripped.startswith("run:"):
            run_val = stripped[len("run:") :].strip()
            if run_val in ("|", "|-", "|+", ">", ">-", ">+"):
                run_indent = indent
                block_lines = []
                idx += 1
                min_content_indent: int | None = None
                raw_block: list[str] = []
                while idx < len(lines):
                    bline = lines[idx]
                    if bline.strip() == "":
                        raw_block.append("")
                        idx += 1
                        continue
                    bindent = len(bline) - len(bline.lstrip(" "))
                    if bindent <= run_indent:
                        break
                    if min_content_indent is None or bindent < min_content_indent:
                        min_content_indent = bindent
                    raw_block.append(bline)
                    idx += 1
                dedent = min_content_indent or 0
                for bline in raw_block:
                    block_lines.append(bline[dedent:] if bline else "")
                jobs[current_job].append((current_step_name, "\n".join(block_lines)))
                continue
            jobs[current_job].append((current_step_name, run_val))
            idx += 1
            continue

        idx += 1

    return jobs


def _populate_mock_sources_dir(root: Path) -> dict[str, str]:
    files = {
        "ubuntu.sources": (
            "Types: deb\n"
            "URIs: http://azure.archive.ubuntu.com/ubuntu/\n"
            "Suites: noble noble-updates noble-backports\n"
            "Components: main restricted universe multiverse\n"
            "Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg\n\n"
            "Types: deb\n"
            "URIs: http://security.ubuntu.com/ubuntu/\n"
            "Suites: noble-security\n"
            "Components: main restricted universe multiverse\n"
            "Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg\n"
        ),
        "ubuntu-esm.sources": (
            "Types: deb\n"
            "URIs: https://esm.ubuntu.com/apps/ubuntu https://archive.canonical.com/ubuntu\n"
            "Suites: noble-apps-security\n"
            "Components: main\n"
        ),
        "ubuntu-ports.list": (
            "# Official Ubuntu ports archive\n"
            "deb http://ports.ubuntu.com/ubuntu-ports/ noble main universe\n"
        ),
        "microsoft-prod.list": (
            "deb [arch=amd64,arm64,armhf signed-by=/usr/share/keyrings/microsoft-prod.gpg] "
            "https://packages.microsoft.com/ubuntu/24.04/prod noble main\n"
        ),
        "azure-cli.sources": (
            "Types: deb\n"
            "URIs:\n"
            "  https://packages.microsoft.com/repos/azure-cli/\n"
            "Suites: noble\n"
            "Components: main\n"
        ),
        "github-cli.list": (
            "deb [arch=amd64 signed-by=/usr/share/keyrings/githubcli-archive-keyring.gpg] "
            "https://cli.github.com/packages stable main\n"
        ),
        "google-chrome.list": (
            "deb [arch=amd64] https://dl.google.com/linux/chrome/deb/ stable main\n"
        ),
        "yarn.list": (
            "deb https://dl.yarnpkg.com/debian/ stable main\n"
        ),
        "adoptium.list": (
            "deb https://packages.adoptium.net/artifactory/deb noble main\n"
        ),
        "nodesource.sources": (
            "Types: deb\n"
            "URIs: https://deb.nodesource.com/node_22.x\n"
            "Suites: nodistro\n"
            "Components: main\n"
        ),
        "postgresql.list": (
            "deb https://apt.postgresql.org/pub/repos/apt noble-pgdg main\n"
        ),
        "ondrej-ubuntu-php-noble.list": (
            "deb https://ppa.launchpadcontent.net/ondrej/php/ubuntu noble main\n"
        ),
        "spoof-ubuntu.list": (
            "deb https://evil-ubuntu.com/ubuntu noble main\n"
        ),
        "spoof-suffix.list": (
            "deb https://ubuntu.com.evil.example/ubuntu noble main\n"
        ),
        "commented-microsoft.list": (
            "# deb https://packages.microsoft.com/ubuntu/24.04/prod noble main\n"
        ),
        "microsoft-prod.list.save": (
            "deb https://packages.microsoft.com/ubuntu/24.04/prod noble main\n"
        ),
        "ubuntu.sources.save": (
            "Types: deb\nURIs: http://archive.ubuntu.com/ubuntu/\n"
        ),
    }
    for name, content in files.items():
        (root / name).write_text(content, encoding="utf-8")
    return files


class TestSanitizeUbuntuApt(unittest.TestCase):
    def test_script_exists_and_is_executable(self) -> None:
        self.assertTrue(SCRIPT_PATH.is_file(), f"missing script: {SCRIPT_PATH}")
        mode = SCRIPT_PATH.stat().st_mode
        self.assertTrue(mode & stat.S_IXUSR, "sanitize-ubuntu-apt.sh must be executable (chmod 0755)")

    def test_removes_third_party_sources_and_keeps_official_ubuntu_canonical(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-apt-sanitize-") as tmp:
            sources_dir = Path(tmp)
            original = _populate_mock_sources_dir(sources_dir)

            res = _run_sanitize_script("--sources-dir", str(sources_dir))
            self.assertEqual(res.returncode, 0, f"stderr:\n{res.stderr}\nstdout:\n{res.stdout}")

            expected_kept = {"ubuntu.sources", "ubuntu-esm.sources", "ubuntu-ports.list"}
            expected_removed = set(original.keys()) - expected_kept

            remaining = {p.name for p in sources_dir.iterdir()}
            self.assertEqual(remaining, expected_kept, f"unexpected remaining files: {remaining}")

            for removed_name in expected_removed:
                self.assertFalse((sources_dir / removed_name).exists(), f"{removed_name} should be removed")

            for kept_name in expected_kept:
                self.assertEqual(
                    (sources_dir / kept_name).read_text(encoding="utf-8"),
                    original[kept_name],
                    f"{kept_name} content must remain intact",
                )

    def test_keeps_official_mirror_file_ubuntu_sources(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-apt-mirror-ok-") as tmp:
            tmp_path = Path(tmp)
            sources_dir = tmp_path / "sources.list.d"
            sources_dir.mkdir()
            mirrors_dir = tmp_path / "mirrors"
            mirrors_dir.mkdir()

            # Official mirror list using mirror+file:/tmp/.../ubuntu.list (single slash)
            # and mirror+file:///... (triple slash) with priority hints and comments.
            ubuntu_mirror = mirrors_dir / "ubuntu.list"
            ubuntu_mirror.write_text(
                "# GitHub Actions ubuntu-24.04 official mirror list\n"
                "http://azure.archive.ubuntu.com/ubuntu/\tpriority:1\n"
                "https://security.ubuntu.com/ubuntu/\tpriority:2\n"
                "http://archive.ubuntu.com/ubuntu/\n",
                encoding="utf-8",
            )
            security_mirror = mirrors_dir / "ubuntu-security.list"
            security_mirror.write_text(
                "http://security.ubuntu.com/ubuntu/\n",
                encoding="utf-8",
            )

            ubuntu_sources = (
                "Types: deb\n"
                f"URIs: mirror+file:{ubuntu_mirror}\n"
                "Suites: noble noble-updates noble-backports\n"
                "Components: main restricted universe multiverse\n"
                "Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg\n\n"
                "Types: deb\n"
                f"URIs: mirror+file://{security_mirror}\n"
                "Suites: noble-security\n"
                "Components: main restricted universe multiverse\n"
                "Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg\n"
            )
            (sources_dir / "ubuntu.sources").write_text(ubuntu_sources, encoding="utf-8")
            (sources_dir / "microsoft-prod.list").write_text(
                "deb https://packages.microsoft.com/ubuntu/24.04/prod noble main\n",
                encoding="utf-8",
            )

            # Also verify --mirror-root resolution for canonical /etc/apt/mirrors/ubuntu.list paths.
            fake_root = tmp_path / "fake-root"
            rooted_mirror = fake_root / "etc" / "apt" / "mirrors" / "ubuntu.list"
            rooted_mirror.parent.mkdir(parents=True)
            rooted_mirror.write_text(
                "http://azure.archive.ubuntu.com/ubuntu/\n"
                "http://security.ubuntu.com/ubuntu/\n",
                encoding="utf-8",
            )
            rooted_sources_dir = tmp_path / "rooted-sources.list.d"
            rooted_sources_dir.mkdir()
            rooted_ubuntu = (
                "Types: deb\n"
                "URIs: mirror+file:///etc/apt/mirrors/ubuntu.list\n"
                "Suites: noble\n"
                "Components: main\n"
            )
            (rooted_sources_dir / "ubuntu.sources").write_text(rooted_ubuntu, encoding="utf-8")

            res = _run_sanitize_script("--sources-dir", str(sources_dir))
            self.assertEqual(res.returncode, 0, f"stderr:\n{res.stderr}\nstdout:\n{res.stdout}")
            self.assertTrue((sources_dir / "ubuntu.sources").exists(), "official mirror+file ubuntu.sources must be kept")
            self.assertEqual((sources_dir / "ubuntu.sources").read_text(encoding="utf-8"), ubuntu_sources)
            self.assertFalse((sources_dir / "microsoft-prod.list").exists())
            self.assertIn("KEEP   ubuntu.sources", res.stdout)

            res_rooted = _run_sanitize_script(
                "--sources-dir",
                str(rooted_sources_dir),
                "--mirror-root",
                str(fake_root),
            )
            self.assertEqual(res_rooted.returncode, 0, f"stderr:\n{res_rooted.stderr}\nstdout:\n{res_rooted.stdout}")
            self.assertTrue(
                (rooted_sources_dir / "ubuntu.sources").exists(),
                "official mirror+file:///etc/apt/mirrors/ubuntu.list via --mirror-root must be kept",
            )

    def test_removes_unofficial_missing_or_empty_mirror_file_sources(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-apt-mirror-bad-") as tmp:
            tmp_path = Path(tmp)
            sources_dir = tmp_path / "sources.list.d"
            sources_dir.mkdir()
            mirrors_dir = tmp_path / "mirrors"
            mirrors_dir.mkdir()

            mixed_mirror = mirrors_dir / "mixed.list"
            mixed_mirror.write_text(
                "http://azure.archive.ubuntu.com/ubuntu/\n"
                "https://packages.microsoft.com/ubuntu/24.04/prod\n",
                encoding="utf-8",
            )
            empty_mirror = mirrors_dir / "empty.list"
            empty_mirror.write_text("# only comments\n\n", encoding="utf-8")
            missing_mirror = mirrors_dir / "does-not-exist.list"

            (sources_dir / "mixed-mirror.sources").write_text(
                f"Types: deb\nURIs: mirror+file:{mixed_mirror}\nSuites: noble\nComponents: main\n",
                encoding="utf-8",
            )
            (sources_dir / "missing-mirror.sources").write_text(
                f"Types: deb\nURIs: mirror+file://{missing_mirror}\nSuites: noble\nComponents: main\n",
                encoding="utf-8",
            )
            (sources_dir / "empty-mirror.list").write_text(
                f"deb mirror+file:{empty_mirror} noble main\n",
                encoding="utf-8",
            )
            (sources_dir / "bad-host-mirror.sources").write_text(
                "Types: deb\nURIs: mirror+file://evil.example/ubuntu.list\nSuites: noble\nComponents: main\n",
                encoding="utf-8",
            )

            res = _run_sanitize_script("--sources-dir", str(sources_dir))
            self.assertEqual(res.returncode, 0, f"stderr:\n{res.stderr}\nstdout:\n{res.stdout}")
            for name in (
                "mixed-mirror.sources",
                "missing-mirror.sources",
                "empty-mirror.list",
                "bad-host-mirror.sources",
            ):
                self.assertFalse((sources_dir / name).exists(), f"{name} must be removed")
            self.assertIn("packages.microsoft.com", res.stdout)

    def test_dry_run_deletes_zero_files(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-apt-dryrun-") as tmp:
            sources_dir = Path(tmp)
            original = _populate_mock_sources_dir(sources_dir)

            res = _run_sanitize_script("--sources-dir", str(sources_dir), "--dry-run")
            self.assertEqual(res.returncode, 0, f"stderr:\n{res.stderr}\nstdout:\n{res.stdout}")
            self.assertIn("DRY-REMOVE microsoft-prod.list", res.stdout)
            self.assertIn("would_remove=", res.stdout)

            remaining = {p.name for p in sources_dir.iterdir()}
            self.assertEqual(remaining, set(original.keys()), "--dry-run must not delete any files")

    def test_keep_regex_allows_whitelisting_specific_source(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-apt-keep-") as tmp:
            sources_dir = Path(tmp)
            _populate_mock_sources_dir(sources_dir)

            env = _clean_bash_env({"MA_APT_KEEP_REGEX": r"^yarn\.list$"})
            res = _run_sanitize_script("--sources-dir", str(sources_dir), env=env)
            self.assertEqual(res.returncode, 0, f"stderr:\n{res.stderr}\nstdout:\n{res.stdout}")
            self.assertTrue((sources_dir / "yarn.list").exists(), "yarn.list must be kept by MA_APT_KEEP_REGEX")
            self.assertTrue((sources_dir / "ubuntu.sources").exists())
            self.assertFalse((sources_dir / "microsoft-prod.list").exists())

    def test_apt_retry_retries_flaky_command_and_succeeds_on_third_attempt(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-apt-retry-") as tmp:
            tmp_path = Path(tmp)
            counter_file = tmp_path / "attempts.txt"
            flaky_cmd = tmp_path / "flaky.sh"
            flaky_cmd.write_text(
                "#!/usr/bin/env bash\n"
                "set -euo pipefail\n"
                f'count_file="{counter_file}"\n'
                'n=0\n'
                'if [[ -f "${count_file}" ]]; then n="$(cat "${count_file}")"; fi\n'
                'n=$((n + 1))\n'
                'printf "%s" "${n}" > "${count_file}"\n'
                'if [[ "${n}" -lt "${PASS_ON:-3}" ]]; then exit 42; fi\n'
                'echo "ok-on-${n}"\n',
                encoding="utf-8",
            )
            flaky_cmd.chmod(0o755)

            env = _clean_bash_env({"MA_APT_RETRY_SLEEP": "0", "PASS_ON": "3"})
            res = _run_bash_c(
                f'source "{SCRIPT_PATH}" && apt_retry "{flaky_cmd}"',
                env=env,
            )
            self.assertEqual(res.returncode, 0, f"stderr:\n{res.stderr}\nstdout:\n{res.stdout}")
            self.assertIn("ok-on-3", res.stdout)
            self.assertEqual(counter_file.read_text(encoding="utf-8"), "3")

            # Exhausting all 3 attempts returns the underlying exit code.
            counter_file.unlink()
            env["PASS_ON"] = "99"
            res_fail = _run_bash_c(
                f'source "{SCRIPT_PATH}" && apt_retry "{flaky_cmd}"',
                env=env,
            )
            self.assertEqual(res_fail.returncode, 42)
            self.assertEqual(counter_file.read_text(encoding="utf-8"), "3")

    def test_apt_retry_default_backoff_and_apt_get_flag_injection(self) -> None:
        with tempfile.TemporaryDirectory(prefix="ma-apt-inject-") as tmp:
            tmp_path = Path(tmp)
            fake_bin = tmp_path / "bin"
            fake_bin.mkdir()
            sleep_log = tmp_path / "sleep.log"
            argv_log = tmp_path / "argv.log"
            count_file = tmp_path / "count.txt"

            (fake_bin / "sleep").write_text(
                f'#!/usr/bin/env bash\nprintf "%s\\n" "$1" >> "{sleep_log}"\n',
                encoding="utf-8",
            )
            (fake_bin / "sleep").chmod(0o755)

            (fake_bin / "apt-get").write_text(
                "#!/usr/bin/env bash\n"
                f'printf "%s\\n" "$*" >> "{argv_log}"\n'
                f'n=0; [[ -f "{count_file}" ]] && n="$(cat "{count_file}")"\n'
                'n=$((n + 1))\n'
                f'printf "%s" "$n" > "{count_file}"\n'
                'if [[ "$n" -lt 3 ]]; then exit 100; fi\n'
                'exit 0\n',
                encoding="utf-8",
            )
            (fake_bin / "apt-get").chmod(0o755)

            (fake_bin / "sudo").write_text(
                '#!/usr/bin/env bash\nexec "$@"\n',
                encoding="utf-8",
            )
            (fake_bin / "sudo").chmod(0o755)

            env = _clean_bash_env(
                {"PATH": f"{fake_bin}:{os.environ.get('PATH', '')}"},
                unset=("MA_APT_RETRY_SLEEP",),
            )

            res = _run_bash_c(
                f'source "{SCRIPT_PATH}" && apt_retry sudo apt-get update',
                env=env,
            )
            self.assertEqual(res.returncode, 0, f"stderr:\n{res.stderr}\nstdout:\n{res.stdout}")
            self.assertEqual(sleep_log.read_text(encoding="utf-8").splitlines(), ["3", "8"])
            calls = argv_log.read_text(encoding="utf-8").splitlines()
            self.assertEqual(len(calls), 3)
            for call in calls:
                self.assertEqual(call, "-o Acquire::Retries=3 -o Acquire::http::Timeout=30 update")

            # Verify --run-update cleans sources and runs apt_retry apt-get update.
            sources_dir = tmp_path / "sources.list.d"
            sources_dir.mkdir()
            _populate_mock_sources_dir(sources_dir)
            argv_log.unlink()
            count_file.write_text("2", encoding="utf-8")
            env["MA_APT_RETRY_SLEEP"] = "0"
            res_upd = _run_sanitize_script(
                "--sources-dir",
                str(sources_dir),
                "--run-update",
                env=env,
            )
            self.assertEqual(res_upd.returncode, 0, f"stderr:\n{res_upd.stderr}\nstdout:\n{res_upd.stdout}")
            self.assertFalse((sources_dir / "microsoft-prod.list").exists())
            self.assertTrue((sources_dir / "ubuntu.sources").exists())
            self.assertEqual(
                argv_log.read_text(encoding="utf-8").splitlines(),
                ["-o Acquire::Retries=3 -o Acquire::http::Timeout=30 update"],
            )

            # Verify non-apt-get commands are NOT injected with Acquire:: options,
            # and sourcing produces zero output.
            res_non_apt = _run_bash_c(
                f'source "{SCRIPT_PATH}" && apt_retry printf "%s\\n" "plain-cmd"',
                env=env,
            )
            self.assertEqual(res_non_apt.returncode, 0, res_non_apt.stderr)
            self.assertEqual(res_non_apt.stdout, "plain-cmd\n")
            self.assertEqual(res_non_apt.stderr, "")

            # Verify existing Acquire::Retries / Timeout options are not duplicated.
            argv_log.unlink()
            count_file.write_text("2", encoding="utf-8")
            res_dedup = _run_bash_c(
                f'source "{SCRIPT_PATH}" && apt_retry apt-get -o Acquire::Retries=5 -o Acquire::http::Timeout=15 update',
                env=env,
            )
            self.assertEqual(res_dedup.returncode, 0, res_dedup.stderr)
            self.assertEqual(
                argv_log.read_text(encoding="utf-8").splitlines(),
                ["-o Acquire::Retries=5 -o Acquire::http::Timeout=15 update"],
            )

    def test_ci_workflows_have_valid_yaml_no_schedule_preserve_v_tags_and_sanitize_before_apt(self) -> None:
        workflow_expectations = [
            (TEST_WORKFLOW, False),
            (EXTENDED_WORKFLOW, True),
            (PERF_WORKFLOW, True),
        ]

        for wf_path, requires_explicit_tags in workflow_expectations:
            with self.subTest(workflow=wf_path.name):
                content = wf_path.read_text(encoding="utf-8")
                _validate_basic_yaml_syntax(wf_path, content)

                # 1. Zero schedule / cron triggers.
                for lineno, raw_line in enumerate(content.splitlines(), start=1):
                    trimmed = raw_line.strip()
                    if not trimmed or trimmed.startswith("#"):
                        continue
                    lower = trimmed.lower()
                    self.assertFalse(
                        lower.startswith("schedule:")
                        or lower.startswith("cron:")
                        or lower.startswith("- cron:"),
                        f"{wf_path}:{lineno}: forbidden schedule/cron trigger: {trimmed}",
                    )

                # 2. Preserve v* tag triggers (either unfiltered push: or explicit tags matching v*).
                has_push, branches, tags, tags_ignore = _parse_on_push_trigger(content)
                self.assertTrue(has_push, f"{wf_path}: must trigger on push")
                for ignored in tags_ignore:
                    self.assertFalse(
                        fnmatch.fnmatch("v4.5.0", ignored),
                        f"{wf_path}: tags-ignore {ignored!r} must not exclude v* release tags",
                    )
                if requires_explicit_tags or branches or tags:
                    self.assertTrue(
                        any(t.startswith("v*") and fnmatch.fnmatch("v4.5.0", t) for t in tags),
                        f"{wf_path}: on.push.tags must include a v* pattern (got tags={tags!r}, branches={branches!r})",
                    )

                # 3. Every step running `apt-get update` or `playwright install --with-deps`
                #    must execute scripts/ci/sanitize-ubuntu-apt.sh beforehand.
                jobs = _extract_job_step_runs(content)
                checked_targets = 0
                for job_id, steps in jobs.items():
                    sanitized_in_prior_step = False
                    for step_name, run_script in steps:
                        lines = run_script.splitlines()
                        sanitized_before_target = sanitized_in_prior_step
                        for line in lines:
                            stripped = line.strip()
                            if not stripped or stripped.startswith("#"):
                                continue
                            if "scripts/ci/sanitize-ubuntu-apt.sh" in stripped:
                                sanitized_before_target = True
                            if (
                                re.search(r"\bapt-get\b[^\n#]*\bupdate\b", stripped)
                                or re.search(r"\bplaywright\s+install\b[^\n#]*--with-deps\b", stripped)
                            ):
                                checked_targets += 1
                                self.assertTrue(
                                    sanitized_before_target,
                                    f"{wf_path.name} job '{job_id}' step '{step_name}' invokes "
                                    f"'{stripped}' without prior scripts/ci/sanitize-ubuntu-apt.sh",
                                )
                                self.assertTrue(
                                    "apt_retry" in run_script or "Acquire::Retries=" in run_script,
                                    f"{wf_path.name} job '{job_id}' step '{step_name}' must use "
                                    f"apt_retry or Acquire::Retries= for apt/playwright resilience",
                                )
                        if "scripts/ci/sanitize-ubuntu-apt.sh" in run_script:
                            sanitized_in_prior_step = True

                self.assertGreaterEqual(
                    checked_targets,
                    1,
                    f"{wf_path.name}: expected at least one apt-get update or playwright install --with-deps step",
                )


if __name__ == "__main__":
    unittest.main()
