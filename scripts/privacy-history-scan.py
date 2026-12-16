#!/usr/bin/env python3
"""Dual-source Git history & working-tree privacy/secret scanner (WP4.1).

Scans Git commit ranges (every commit's patch added lines, including files added
and later deleted within the range, file paths, commit messages, and author /
committer metadata) or the tracked working tree against:

  1. Built-in public-repo-safe high-risk rules:
     - Private LAN IP:port endpoints & SSH targets (exempting documentation CIDRs,
       Android emulator gateway 10.0.2.2, standard doc examples, and synthetic
       textbook test-file fixtures).
     - Non-generic host absolute home paths (/home/<user>/, /Users/<user>/,
       Windows <Drive>:\\Users\\<user>\\) excluding standard placeholder users.
     - Cloud / VCS credential tokens and PEM private key headers (with optional
       line-level ``privacy-scan: allow-test-fixture`` exemption strictly
       restricted to test files).
  2. Optional local private denylist file (never committed to public repos):
     ``${MA_PRIVACY_DENYLIST_FILE:-$HOME/.local/share/fake-komga-115/private/privacy-denylist.txt}``
     UTF-8 text; ignores blank lines and ``#`` comments; ``re:<pattern>`` compiles
     as case-insensitive regex; other non-empty lines match case-insensitively as
     literal substrings.
"""

from __future__ import annotations

import argparse
from dataclasses import asdict, dataclass
import json
import os
from pathlib import Path
import re
import subprocess
import sys
from typing import Iterable


DEFAULT_DENYLIST_REL = os.path.join(".local", "share", "fake-komga-115", "private", "privacy-denylist.txt")
INLINE_TEST_FIXTURE_MARKER = "privacy-scan: allow-test-fixture"

EXEMPT_HOST_USERS: frozenset[str] = frozenset({
    "runner",
    "user",
    "ubuntu",
    "example",
    "alice",
    "bob",
    "test",
    "nobody",
    "fakekomga",
    "vscode",
    "codespace",
    "nonexistent",
    "demo",
    "username",
    "yourname",
})

DOC_EXAMPLE_PRIVATE_IPS: frozenset[str] = frozenset({
    "192.168.0.1",
    "192.168.1.1",
    "192.168.1.10",
    "192.168.1.100",
    "10.0.0.1",
    "172.16.0.1",
    "172.17.0.1",
})

DOC_EXAMPLE_PORTS: frozenset[int] = frozenset({80, 443, 3000, 8080, 8443, 25600})

TEST_FIXTURE_EXACT_IPS: frozenset[str] = frozenset({
    "10.20.30.40",
    "10.9.8.7",
    "10.1.2.3",
    "10.0.2.2",
})

BINARY_EXTENSIONS: frozenset[str] = frozenset({
    ".png", ".jpg", ".jpeg", ".gif", ".webp", ".ico", ".bmp", ".svgz",
    ".pdf", ".zip", ".cbz", ".cbr", ".rar", ".7z", ".gz", ".bz2", ".xz", ".tar",
    ".wasm", ".mabm", ".so", ".dll", ".dylib", ".exe", ".bin", ".o", ".a",
    ".apk", ".jar", ".aar", ".class", ".dex",
    ".ttf", ".otf", ".woff", ".woff2", ".eot",
    ".mp3", ".mp4", ".webm", ".ogg", ".wav", ".flac",
    ".db", ".sqlite", ".sqlite3",
})

# Built-in regexes (kept clean of any real credentials or private values).
RE_UNIX_HOME_PATH = re.compile(
    r"""(?<![A-Za-z0-9_.-])/(?:home|Users)/([A-Za-z0-9][A-Za-z0-9._-]*)(?=/|$|[\s"'`)\]}:,;])"""
)
RE_WIN_USER_PATH = re.compile(
    r"""(?<![A-Za-z0-9_])[A-Za-z]:[\\/]Users[\\/]([A-Za-z0-9][A-Za-z0-9._-]*)(?=[\\/]|$|[\s"'`)\]}:,;])""",
    re.IGNORECASE,
)

_PRIVATE_IPV4_CORE = (
    r"(?:192\.168\.\d{1,3}\.\d{1,3}"
    r"|10\.\d{1,3}\.\d{1,3}\.\d{1,3}"
    r"|172\.(?:1[6-9]|2\d|3[01])\.\d{1,3}\.\d{1,3})"
)
RE_PRIVATE_IP_PORT = re.compile(rf"(?<![\d.])({_PRIVATE_IPV4_CORE}):(\d{{2,5}})\b")
RE_SSH_CMD_PRIVATE_IP = re.compile(
    rf"\b(?:ssh|scp|sftp|rsync)\b[^\n]{{0,80}}\b(?:[A-Za-z0-9._-]+@)?({_PRIVATE_IPV4_CORE})\b",
    re.IGNORECASE,
)
RE_USER_AT_PRIVATE_IP = re.compile(
    rf"(?<![:/\w])([A-Za-z0-9._-]+@({_PRIVATE_IPV4_CORE}))(?:\b|:)"
)
RE_SSH_URL_PRIVATE_IP = re.compile(
    rf"\bssh://(?:[A-Za-z0-9._-]+@)?({_PRIVATE_IPV4_CORE})(?::\d{{1,5}})?\b",
    re.IGNORECASE,
)

CLOUD_SECRET_RULES: tuple[tuple[str, str, re.Pattern[str]], ...] = (
    ("cloud_secret", "github_pat_classic", re.compile(r"\bghp_[A-Za-z0-9]{20,}\b")),
    ("cloud_secret", "github_oauth_token", re.compile(r"\bgho_[A-Za-z0-9]{20,}\b")),
    ("cloud_secret", "github_fine_grained_pat", re.compile(r"\bgithub_pat_[A-Za-z0-9_]{20,}\b")),
    ("cloud_secret", "gitlab_pat", re.compile(r"\bglpat-[A-Za-z0-9_-]{20,}\b")),
    ("cloud_secret", "google_api_key", re.compile(r"\bAIza[0-9A-Za-z_-]{35}\b")),
    ("cloud_secret", "sk_api_key", re.compile(r"(?<![A-Za-z0-9_-])sk-[A-Za-z0-9]{20,}\b")),
    ("cloud_secret", "huggingface_token", re.compile(r"\bhf_[A-Za-z0-9]{20,}\b")),
    (
        "pem_private_key",
        "pem_private_key_header",
        re.compile(r"-----BEGIN (?:RSA |EC |OPENSSH |DSA )?PRIVATE KEY-----"),
    ),
)

RE_BUILTIN_PREFILTER = re.compile(
    r"(?:/(?:home|Users)/|Users[\\/]|(?:192\.168|10|172\.(?:1[6-9]|2\d|3[01]))\.\d|"
    r"ghp_|gho_|github_pat_|glpat-|AIza|sk-|hf_|PRIVATE KEY)",
    re.IGNORECASE,
)

RE_HUNK_HEADER = re.compile(r"^@@ -\d+(?:,\d+)? \+(\d+)(?:,\d+)? @@")
RE_COMBINED_HUNK_HEADER = re.compile(r"^(@{3,})\s+.*?\+(\d+)(?:,\d+)?\s+\1")
RE_DIFF_GIT_HEADER = re.compile(r"^diff --git a/(.+) b/(.+)$")


@dataclass(frozen=True)
class DenylistRule:
    category: str  # "denylist_literal" | "denylist_regex"
    name: str
    pattern: re.Pattern[str]


@dataclass(frozen=True)
class CompiledDenylist:
    rules: tuple[DenylistRule, ...]
    prefilter: re.Pattern[str] | None


@dataclass(frozen=True)
class Finding:
    commit: str
    location: str
    file: str
    line: int
    rule_category: str
    rule_name: str
    masked_match: str


def is_zero_oid(oid: str) -> bool:
    s = (oid or "").strip()
    return bool(s) and len(s) >= 40 and all(ch == "0" for ch in s)


def is_valid_ipv4(ip: str) -> bool:
    parts = ip.split(".")
    if len(parts) != 4:
        return False
    for part in parts:
        if not part.isdigit():
            return False
        val = int(part)
        if val < 0 or val > 255:
            return False
    return True


def is_test_file(rel_path: str) -> bool:
    if not rel_path:
        return False
    norm = rel_path.replace("\\", "/")
    base = norm.rsplit("/", 1)[-1]
    if base.startswith("test_") and base.endswith(".py"):
        return True
    if base.endswith(("_test.py", "_test.go", ".test.cjs", ".test.js", ".test.ts", ".test.tsx", ".spec.ts", ".spec.js")):
        return True
    if base.endswith(("Test.kt", "Test.java", "Tests.kt", "Tests.java")):
        return True
    parts = norm.split("/")
    if any(p in ("tests", "__tests__") for p in parts[:-1]) and base.startswith("test_"):
        return True
    return False


def is_strict_inline_fixture_file(rel_path: str) -> bool:
    """Allow ``privacy-scan: allow-test-fixture`` strictly inside test files only."""
    return is_test_file(rel_path)


def is_allowed_private_ip_port(ip: str, port: int, rel_path: str) -> bool:
    if ip == "10.0.2.2":
        return True
    if ip in DOC_EXAMPLE_PRIVATE_IPS and port in DOC_EXAMPLE_PORTS:
        return True
    if is_test_file(rel_path):
        if ip in TEST_FIXTURE_EXACT_IPS:
            return True
        if ip.startswith(("10.0.0.", "10.10.0.", "172.16.0.", "172.16.1.", "172.17.0.", "192.168.0.", "192.168.1.")):
            return True
    return False


def mask_match(raw: str) -> str:
    """Redact matched secret/private string keeping at most 2 head/tail chars."""
    text = raw.strip()
    n = len(text)
    if n <= 4:
        return "*" * max(4, n)
    if n <= 8:
        return f"{text[0]}{'*' * (n - 2)}{text[-1]}"
    stars = "*" * min(12, max(4, n - 4))
    return f"{text[:2]}{stars}{text[-2:]}"


def default_denylist_path() -> Path:
    env_path = (os.environ.get("MA_PRIVACY_DENYLIST_FILE") or "").strip()
    if env_path:
        return Path(os.path.expanduser(env_path))
    return Path.home() / DEFAULT_DENYLIST_REL


def load_denylist(path: Path | None, require_denylist: bool) -> tuple[CompiledDenylist, bool, str]:
    target = path if path is not None else default_denylist_path()
    if not target.is_file():
        if require_denylist:
            raise FileNotFoundError(f"Required privacy denylist file not found: {target}")
        return CompiledDenylist(rules=(), prefilter=None), False, str(target)

    rules: list[DenylistRule] = []
    combined_parts: list[str] = []
    content = target.read_text(encoding="utf-8")
    for idx, raw_line in enumerate(content.splitlines(), start=1):
        stripped = raw_line.strip()
        if not stripped or stripped.startswith("#"):
            continue
        if stripped.startswith("re:"):
            expr = stripped[3:].strip()
            if not expr:
                continue
            try:
                compiled = re.compile(expr, re.IGNORECASE)
            except re.error as exc:
                raise ValueError(f"Invalid regex in denylist line {idx}: {exc}") from exc
            rules.append(DenylistRule("denylist_regex", f"denylist:re:L{idx}", compiled))
            combined_parts.append(f"(?:{expr})")
        else:
            escaped = re.escape(stripped)
            compiled = re.compile(escaped, re.IGNORECASE)
            rules.append(DenylistRule("denylist_literal", f"denylist:lit:L{idx}", compiled))
            combined_parts.append(escaped)

    prefilter: re.Pattern[str] | None = None
    if combined_parts:
        try:
            prefilter = re.compile("|".join(combined_parts), re.IGNORECASE)
        except re.error:
            prefilter = None
    return CompiledDenylist(rules=tuple(rules), prefilter=prefilter), True, str(target)


def scan_text_line(
    text: str,
    *,
    commit: str,
    location: str,
    rel_path: str,
    line_no: int,
    denylist: CompiledDenylist,
) -> list[Finding]:
    findings: list[Finding] = []
    if not text:
        return findings

    # 1. External local denylist (NEVER bypassed by inline comments)
    if denylist.rules and (denylist.prefilter is None or denylist.prefilter.search(text)):
        for rule in denylist.rules:
            m = rule.pattern.search(text)
            if m:
                findings.append(
                    Finding(
                        commit=commit,
                        location=location,
                        file=rel_path,
                        line=line_no,
                        rule_category=rule.category,
                        rule_name=rule.name,
                        masked_match=mask_match(m.group(0)),
                    )
                )

    if not RE_BUILTIN_PREFILTER.search(text):
        return findings

    allow_fixture_inline = (
        INLINE_TEST_FIXTURE_MARKER in text and is_strict_inline_fixture_file(rel_path)
    )
    if allow_fixture_inline:
        return findings

    # 2. Built-in non-generic host absolute paths
    for pat, rname in (
        (RE_UNIX_HOME_PATH, "unix_home_abs_path"),
        (RE_WIN_USER_PATH, "windows_user_abs_path"),
    ):
        for m in pat.finditer(text):
            user = m.group(1)
            if user.lower() not in EXEMPT_HOST_USERS:
                findings.append(
                    Finding(
                        commit=commit,
                        location=location,
                        file=rel_path,
                        line=line_no,
                        rule_category="host_abs_path",
                        rule_name=rname,
                        masked_match=mask_match(m.group(0)),
                    )
                )

    # 3. Built-in private LAN IP:port endpoints
    for m in RE_PRIVATE_IP_PORT.finditer(text):
        ip = m.group(1)
        port = int(m.group(2))
        if not is_valid_ipv4(ip) or port < 1 or port > 65535:
            continue
        if is_allowed_private_ip_port(ip, port, rel_path):
            continue
        findings.append(
            Finding(
                commit=commit,
                location=location,
                file=rel_path,
                line=line_no,
                rule_category="private_lan_endpoint",
                rule_name="private_lan_ip_port",
                masked_match=mask_match(m.group(0)),
            )
        )

    # 4. Built-in SSH / remote-copy targets to private LAN IPs
    ssh_seen = False
    for pat, rname in (
        (RE_SSH_CMD_PRIVATE_IP, "ssh_command_private_ip"),
        (RE_SSH_URL_PRIVATE_IP, "ssh_url_private_ip"),
        (RE_USER_AT_PRIVATE_IP, "user_at_private_ip"),
    ):
        for m in pat.finditer(text):
            ip_group = m.group(2) if pat is RE_USER_AT_PRIVATE_IP else m.group(1)
            if not is_valid_ipv4(ip_group) or ip_group == "10.0.2.2":
                continue
            if not ssh_seen:
                findings.append(
                    Finding(
                        commit=commit,
                        location=location,
                        file=rel_path,
                        line=line_no,
                        rule_category="ssh_target",
                        rule_name=rname,
                        masked_match=mask_match(m.group(0)),
                    )
                )
                ssh_seen = True
                break

    # 5. Built-in cloud/VCS tokens & PEM private key headers
    for cat, rname, pat in CLOUD_SECRET_RULES:
        m = pat.search(text)
        if m:
            findings.append(
                Finding(
                    commit=commit,
                    location=location,
                    file=rel_path,
                    line=line_no,
                    rule_category=cat,
                    rule_name=rname,
                    masked_match=mask_match(m.group(0)),
                )
            )

    return findings


def run_git(
    repo: Path,
    args: list[str],
    *,
    input_bytes: bytes | None = None,
    check: bool = True,
) -> subprocess.CompletedProcess[bytes]:
    proc = subprocess.run(
        ["git", "-C", str(repo), *args],
        input=input_bytes,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
    )
    if check and proc.returncode != 0:
        err = proc.stderr.decode("utf-8", errors="replace").strip()
        raise RuntimeError(f"git {' '.join(args)} failed (rc={proc.returncode}): {err}")
    return proc


def resolve_commit_oid(repo: Path, ref: str) -> str:
    proc = run_git(repo, ["rev-parse", "--verify", f"{ref}^{{commit}}"])
    return proc.stdout.decode("utf-8", errors="replace").strip()


def resolve_range_commits(repo: Path, range_spec: str, remote_name: str = "") -> tuple[list[str], str | None]:
    """Resolve commit OIDs for ``--range`` plus optional annotated tag OID."""
    if ".." in range_spec:
        base_ref, head_ref = range_spec.split("..", 1)
        base_ref = base_ref.strip()
        head_ref = head_ref.strip()
        if head_ref.startswith("."):
            # Handle triple-dot A...B gracefully by stripping leading dot.
            head_ref = head_ref.lstrip(".")
    else:
        base_ref = ""
        head_ref = range_spec.strip()

    if not head_ref:
        raise ValueError(f"Invalid --range specification: {range_spec!r}")

    annotated_tag_oid: str | None = None
    raw_oid_proc = run_git(repo, ["rev-parse", "--verify", head_ref], check=False)
    if raw_oid_proc.returncode == 0:
        raw_oid = raw_oid_proc.stdout.decode("utf-8", errors="replace").strip()
        obj_type = run_git(repo, ["cat-file", "-t", raw_oid], check=False).stdout.decode("utf-8", errors="replace").strip()
        if obj_type == "tag":
            annotated_tag_oid = raw_oid

    head_sha = resolve_commit_oid(repo, head_ref)

    if base_ref and not is_zero_oid(base_ref):
        base_sha = resolve_commit_oid(repo, base_ref)
        if base_sha == head_sha:
            return [], annotated_tag_oid
        out = run_git(repo, ["rev-list", "--reverse", f"{base_sha}..{head_sha}"]).stdout.decode("utf-8", errors="replace")
        return [line.strip() for line in out.splitlines() if line.strip()], annotated_tag_oid

    # Zero OID or omitted base: scan new commits relative to remotes (or full history if no remotes).
    rev_args: list[str]
    if remote_name:
        remote_refs = run_git(repo, ["for-each-ref", "--format=%(refname)", f"refs/remotes/{remote_name}/"], check=False)
        if remote_refs.returncode == 0 and remote_refs.stdout.strip():
            rev_args = ["rev-list", "--reverse", head_sha, "--not", f"--remotes={remote_name}"]
        else:
            all_remotes = run_git(repo, ["for-each-ref", "--format=%(refname)", "refs/remotes/"], check=False)
            if all_remotes.returncode == 0 and all_remotes.stdout.strip():
                rev_args = ["rev-list", "--reverse", head_sha, "--not", "--remotes"]
            else:
                rev_args = ["rev-list", "--reverse", head_sha]
    else:
        all_remotes = run_git(repo, ["for-each-ref", "--format=%(refname)", "refs/remotes/"], check=False)
        if all_remotes.returncode == 0 and all_remotes.stdout.strip():
            rev_args = ["rev-list", "--reverse", head_sha, "--not", "--remotes"]
        else:
            rev_args = ["rev-list", "--reverse", head_sha]

    out = run_git(repo, rev_args).stdout.decode("utf-8", errors="replace")
    commits = [line.strip() for line in out.splitlines() if line.strip()]
    if not commits:
        commits = [head_sha]
    return commits, annotated_tag_oid


def scan_annotated_tag(
    repo: Path,
    tag_oid: str,
    denylist: CompiledDenylist,
) -> list[Finding]:
    findings: list[Finding] = []
    raw = run_git(repo, ["cat-file", "tag", tag_oid], check=False).stdout.decode("utf-8", errors="replace")
    for idx, line in enumerate(raw.splitlines(), start=1):
        findings.extend(
            scan_text_line(
                line,
                commit=tag_oid,
                location="tag_object",
                rel_path="<tag>",
                line_no=idx,
                denylist=denylist,
            )
        )
    return findings


def _unquote_git_path(path_str: str) -> str:
    s = path_str.strip()
    if len(s) >= 2 and s[0] == '"' and s[-1] == '"':
        s = s[1:-1]
    return s


def scan_commit_range(
    repo: Path,
    range_spec: str,
    denylist: CompiledDenylist,
    *,
    remote_name: str = "",
) -> tuple[list[Finding], int, int]:
    commits, annotated_tag_oid = resolve_range_commits(repo, range_spec, remote_name=remote_name)
    findings: list[Finding] = []
    if annotated_tag_oid:
        findings.extend(scan_annotated_tag(repo, annotated_tag_oid, denylist))

    if not commits:
        return findings, 0, 0

    sentinel = "\x1eMA_PRIVACY_COMMIT_HEADER\x1f"
    end_sentinel = "\x1eMA_PRIVACY_HEADER_END\x1e"
    fmt = f"{sentinel}%H\x1f%an\x1f%ae\x1f%cn\x1f%ce\x1f%B{end_sentinel}"

    stdin_payload = ("\n".join(commits) + "\n").encode("utf-8")
    proc = run_git(
        repo,
        [
            "log",
            "--stdin",
            "--no-walk=unsorted",
            "--root",
            "-p",
            "--cc",
            "--no-color",
            "--no-ext-diff",
            "--no-renames",
            "-U0",
            f"--format={fmt}",
        ],
        input_bytes=stdin_payload,
    )
    text = proc.stdout.decode("utf-8", errors="replace")

    files_seen: set[tuple[str, str]] = set()
    chunks = text.split(sentinel)
    for chunk in chunks[1:]:
        if end_sentinel not in chunk:
            continue
        header_raw, patch_raw = chunk.split(end_sentinel, 1)
        fields = header_raw.split("\x1f", 5)
        if len(fields) < 6:
            continue
        sha, an, ae, cn, ce, body = fields

        # Scan author & committer metadata
        for loc, val in (
            ("commit_author", f"{an} <{ae}>"),
            ("commit_committer", f"{cn} <{ce}>"),
        ):
            findings.extend(
                scan_text_line(
                    val,
                    commit=sha,
                    location=loc,
                    rel_path="<commit-meta>",
                    line_no=0,
                    denylist=denylist,
                )
            )

        # Scan commit message lines
        for msg_idx, msg_line in enumerate(body.splitlines(), start=1):
            findings.extend(
                scan_text_line(
                    msg_line,
                    commit=sha,
                    location="commit_message",
                    rel_path="<commit-message>",
                    line_no=msg_idx,
                    denylist=denylist,
                )
            )

        # Scan patch lines & file paths
        cur_file = ""
        new_line = 0
        in_hunk = False
        combined_prefix_len = 0
        for raw_line in patch_raw.splitlines():
            m_diff = RE_DIFF_GIT_HEADER.match(raw_line)
            if m_diff:
                in_hunk = False
                combined_prefix_len = 0
                new_line = 0
                path_a = _unquote_git_path(m_diff.group(1))
                path_b = _unquote_git_path(m_diff.group(2))
                cur_file = path_b
                files_seen.add((sha, cur_file))
                checked_paths = {path_b}
                if path_a != path_b:
                    checked_paths.add(path_a)
                for p in sorted(checked_paths):
                    findings.extend(
                        scan_text_line(
                            p,
                            commit=sha,
                            location="file_path",
                            rel_path=p,
                            line_no=0,
                            denylist=denylist,
                        )
                    )
                continue

            if raw_line.startswith("diff --cc ") or raw_line.startswith("diff --combined "):
                in_hunk = False
                combined_prefix_len = 0
                new_line = 0
                cur_file = _unquote_git_path(raw_line.split(" ", 2)[2])
                files_seen.add((sha, cur_file))
                findings.extend(
                    scan_text_line(
                        cur_file,
                        commit=sha,
                        location="file_path",
                        rel_path=cur_file,
                        line_no=0,
                        denylist=denylist,
                    )
                )
                continue

            if raw_line.startswith("+++ "):
                target = raw_line[4:].strip()
                if target != "/dev/null":
                    if target.startswith("b/"):
                        target = target[2:]
                    cur_file = _unquote_git_path(target)
                continue

            if raw_line.startswith("--- ") or raw_line.startswith("index ") or raw_line.startswith("new file") or raw_line.startswith("deleted file"):
                continue

            if raw_line.startswith("@@ "):
                m_hunk = RE_HUNK_HEADER.match(raw_line)
                if m_hunk:
                    new_line = int(m_hunk.group(1))
                    in_hunk = True
                    combined_prefix_len = 0
                continue

            if raw_line.startswith("@@@"):
                m_comb = RE_COMBINED_HUNK_HEADER.match(raw_line)
                if m_comb:
                    combined_prefix_len = len(m_comb.group(1)) - 1
                    new_line = int(m_comb.group(2))
                    in_hunk = True
                continue

            if not in_hunk:
                continue

            if combined_prefix_len > 0:
                prefix = raw_line[:combined_prefix_len]
                content = raw_line[combined_prefix_len:]
                if "+" in prefix:
                    findings.extend(
                        scan_text_line(
                            content,
                            commit=sha,
                            location="file_content",
                            rel_path=cur_file or "<unknown>",
                            line_no=new_line,
                            denylist=denylist,
                        )
                    )
                    new_line += 1
                elif "-" not in prefix:
                    new_line += 1
            else:
                if raw_line.startswith("+"):
                    findings.extend(
                        scan_text_line(
                            raw_line[1:],
                            commit=sha,
                            location="file_content",
                            rel_path=cur_file or "<unknown>",
                            line_no=new_line,
                            denylist=denylist,
                        )
                    )
                    new_line += 1
                elif raw_line.startswith(" "):
                    new_line += 1
                elif raw_line.startswith("-"):
                    continue

    return findings, len(commits), len(files_seen)


def is_probably_binary(path: Path, head_bytes: bytes) -> bool:
    if path.suffix.lower() in BINARY_EXTENSIONS:
        return True
    if b"\x00" in head_bytes:
        return True
    return False


def scan_working_tree(
    repo: Path,
    denylist: CompiledDenylist,
    *,
    include_untracked: bool = False,
) -> tuple[list[Finding], int]:
    args = ["ls-files", "-z"]
    if include_untracked:
        args.extend(["--cached", "--others", "--exclude-standard"])
    raw = run_git(repo, args).stdout
    rel_paths = sorted({
        entry.decode("utf-8", errors="replace")
        for entry in raw.split(b"\x00")
        if entry
    })

    findings: list[Finding] = []
    scanned = 0
    for rel in rel_paths:
        # Always check tracked file path itself
        findings.extend(
            scan_text_line(
                rel,
                commit="working-tree",
                location="file_path",
                rel_path=rel,
                line_no=0,
                denylist=denylist,
            )
        )
        full = repo / rel
        if not full.is_file() or full.is_symlink():
            continue
        if full.suffix.lower() in BINARY_EXTENSIONS:
            continue
        try:
            with full.open("rb") as fh:
                head = fh.read(8192)
                if is_probably_binary(full, head):
                    continue
                rest = fh.read()
        except OSError:
            continue

        scanned += 1
        data = (head + rest).decode("utf-8", errors="replace")
        # Fast file-level prefilter before line splitting when possible
        has_builtin = bool(RE_BUILTIN_PREFILTER.search(data))
        has_denylist = bool(denylist.rules) and (
            denylist.prefilter is None or bool(denylist.prefilter.search(data))
        )
        if not has_builtin and not has_denylist:
            continue
        for idx, line in enumerate(data.splitlines(), start=1):
            findings.extend(
                scan_text_line(
                    line,
                    commit="working-tree",
                    location="file_content",
                    rel_path=rel,
                    line_no=idx,
                    denylist=denylist,
                )
            )
    return findings, scanned


def build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(description="Dual-source Git history & working-tree privacy/secret scanner.")
    p.add_argument("--repo", default=".", help="Path to Git repository (default: current directory)")
    p.add_argument(
        "--range",
        dest="commit_range",
        default="",
        help="Git commit range <base>..<head> (supports zero OID or single <head> ref)",
    )
    p.add_argument(
        "--remote",
        default="",
        help="Optional remote name used when <base> is all zeros to exclude refs/remotes/<remote>/*",
    )
    p.add_argument(
        "--working-tree",
        action="store_true",
        help="Scan all git ls-files tracked text files in the working tree",
    )
    p.add_argument(
        "--include-untracked",
        action="store_true",
        help="When combined with --working-tree, also include non-ignored untracked files",
    )
    p.add_argument(
        "--denylist",
        default="",
        help="Path to local private denylist file (overrides MA_PRIVACY_DENYLIST_FILE)",
    )
    p.add_argument(
        "--require-denylist",
        action="store_true",
        help="Fail with exit code 2 if the denylist file does not exist",
    )
    p.add_argument("--json", action="store_true", help="Emit machine-readable JSON output")
    return p


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)

    if not args.commit_range and not args.working_tree:
        parser.error("Must specify at least one of --range <base>..<head> or --working-tree")

    repo = Path(args.repo).expanduser().resolve()
    denylist_override = Path(os.path.expanduser(args.denylist)) if args.denylist.strip() else None

    try:
        denylist, denylist_loaded, _ = load_denylist(
            denylist_override, require_denylist=args.require_denylist
        )
    except (FileNotFoundError, ValueError, OSError) as exc:
        print(f"[PRIVACY-SCAN ERROR] {exc}", file=sys.stderr)
        return 2

    all_findings: list[Finding] = []
    commits_scanned = 0
    files_scanned = 0
    modes: list[str] = []

    try:
        if args.commit_range:
            modes.append("range")
            f_range, c_count, f_count = scan_commit_range(
                repo,
                args.commit_range,
                denylist,
                remote_name=args.remote.strip(),
            )
            all_findings.extend(f_range)
            commits_scanned += c_count
            files_scanned += f_count

        if args.working_tree:
            modes.append("working-tree")
            f_wt, wt_count = scan_working_tree(
                repo,
                denylist,
                include_untracked=args.include_untracked,
            )
            all_findings.extend(f_wt)
            files_scanned += wt_count
    except (RuntimeError, ValueError) as exc:
        print(f"[PRIVACY-SCAN ERROR] {exc}", file=sys.stderr)
        return 2

    ok = len(all_findings) == 0
    if args.json:
        payload = {
            "ok": ok,
            "mode": "+".join(modes),
            "repo": str(repo),
            "denylist_loaded": denylist_loaded,
            "denylist_rule_count": len(denylist.rules),
            "commits_scanned": commits_scanned,
            "files_scanned": files_scanned,
            "findings": [asdict(f) for f in all_findings],
        }
        print(json.dumps(payload, ensure_ascii=False, indent=2))
    else:
        if not ok:
            print(
                f"[PRIVACY-SCAN FAIL] Found {len(all_findings)} privacy/secret violation(s) "
                f"(commits={commits_scanned}, files={files_scanned}, denylist_rules={len(denylist.rules)}):",
                file=sys.stderr,
            )
            for f in all_findings:
                short_commit = f.commit[:12] if f.commit != "working-tree" else "working-tree"
                print(
                    f"  - commit={short_commit} file={f.file} line={f.line} "
                    f"location={f.location} category={f.rule_category} "
                    f"rule={f.rule_name} match={f.masked_match}",
                    file=sys.stderr,
                )
        else:
            dl_note = f"denylist={len(denylist.rules)} rules" if denylist_loaded else "denylist=none (built-in only)"
            print(
                f"[PRIVACY-SCAN PASS] 0 violations (mode={'+'.join(modes)}, "
                f"commits={commits_scanned}, files={files_scanned}, {dl_note})"
            )

    return 0 if ok else 1


if __name__ == "__main__":
    raise SystemExit(main())
