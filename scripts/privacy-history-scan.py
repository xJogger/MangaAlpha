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
import sqlite3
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
    ".pdf", ".zip", ".cbz", ".cbr", ".rar", ".7z", ".gz", ".bz2", ".xz", ".zst", ".tar",
    ".wasm", ".mabm", ".so", ".dll", ".dylib", ".exe", ".bin", ".o", ".a",
    ".apk", ".jar", ".aar", ".class", ".dex",
    ".ttf", ".otf", ".woff", ".woff2", ".eot",
    ".mp3", ".mp4", ".webm", ".ogg", ".wav", ".flac",
})

MAX_BINARY_BLOB_SCAN_BYTES = 24 * 1024 * 1024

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
    rf"(?<![:/A-Za-z0-9._-])([A-Za-z0-9._-]{{1,64}}@({_PRIVATE_IPV4_CORE}))(?:\b|:)"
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
RE_INDEX_LINE = re.compile(r"^index\s+[0-9a-fA-F,]+\.\.([0-9a-fA-F]+)(?:\s+\d+)?$")
RE_NUL_RUNS = re.compile(b"\x00+")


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
        if pat is RE_USER_AT_PRIVATE_IP and "@" not in text:
            continue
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
        ["git", "-C", str(repo), "-c", "core.quotePath=false", *args],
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

    # Zero OID or omitted base: scan new commits relative to target remote (or full history).
    rev_args: list[str]
    if remote_name:
        is_direct_url = ("://" in remote_name) or ("/" in remote_name) or (":" in remote_name)
        remote_refs = (
            run_git(repo, ["for-each-ref", "--format=%(refname)", f"refs/remotes/{remote_name}/"], check=False)
            if not is_direct_url
            else None
        )
        if remote_refs is not None and remote_refs.returncode == 0 and remote_refs.stdout.strip():
            rev_args = ["rev-list", "--reverse", head_sha, "--not", f"--remotes={remote_name}"]
        else:
            # Target remote has zero known refs (brand-new public remote or direct URL push):
            # scan full history reachable from head_sha; NEVER exclude other remotes!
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


_GIT_SIMPLE_ESCAPES: dict[str, int] = {
    '"': ord('"'),
    "\\": ord("\\"),
    "t": ord("\t"),
    "n": ord("\n"),
    "r": ord("\r"),
    "a": ord("\a"),
    "b": ord("\b"),
    "f": ord("\f"),
    "v": ord("\v"),
}


def _unquote_git_path(path_str: str) -> str:
    s = path_str.strip("\r\n")
    stripped = s.strip()
    if len(stripped) >= 2 and stripped[0] == '"' and stripped[-1] == '"':
        inner = stripped[1:-1]
        buf = bytearray()
        i = 0
        n = len(inner)
        while i < n:
            ch = inner[i]
            if ch == "\\" and i + 1 < n:
                nxt = inner[i + 1]
                if nxt in _GIT_SIMPLE_ESCAPES:
                    buf.append(_GIT_SIMPLE_ESCAPES[nxt])
                    i += 2
                    continue
                if i + 3 < n and all("0" <= c <= "7" for c in inner[i + 1 : i + 4]):
                    buf.append(int(inner[i + 1 : i + 4], 8) & 0xFF)
                    i += 4
                    continue
                buf.extend(nxt.encode("utf-8", errors="replace"))
                i += 2
                continue
            buf.extend(ch.encode("utf-8", errors="replace"))
            i += 1
        return buf.decode("utf-8", errors="replace")
    return stripped


def _strip_diff_ab_prefix(path_str: str, prefix: str) -> str:
    unquoted = _unquote_git_path(path_str)
    if unquoted.startswith(prefix):
        return unquoted[len(prefix) :]
    return unquoted


def _consume_git_c_quoted_token(s: str, start: int) -> tuple[str, int] | None:
    if start >= len(s) or s[start] != '"':
        return None
    i = start + 1
    n = len(s)
    while i < n:
        if s[i] == "\\" and i + 1 < n:
            i += 2
            continue
        if s[i] == '"':
            return s[start : i + 1], i + 1
        i += 1
    return None


def _parse_diff_git_header(raw_line: str) -> tuple[str, str] | None:
    if not raw_line.startswith("diff --git "):
        return None
    rest = raw_line[len("diff --git ") :].rstrip("\r\n")
    if not rest:
        return None

    # Handle C-quoted paths (e.g. `"a/\344\270\255.txt" "b/\344\270\255.txt"` or mixed quoted/unquoted).
    if rest.startswith('"'):
        tok1 = _consume_git_c_quoted_token(rest, 0)
        if tok1 is None:
            return None
        raw_a, pos = tok1
        while pos < len(rest) and rest[pos] == " ":
            pos += 1
        if pos >= len(rest):
            return None
        if rest[pos] == '"':
            tok2 = _consume_git_c_quoted_token(rest, pos)
            if tok2 is None:
                return None
            raw_b = tok2[0]
        else:
            raw_b = rest[pos:]
        return _strip_diff_ab_prefix(raw_a, "a/"), _strip_diff_ab_prefix(raw_b, "b/")

    # Mixed: unquoted path A followed by quoted path B (`a/... "b/..."`)
    idx_qb = rest.find(' "b/')
    if idx_qb > 0 and rest.endswith('"'):
        raw_a = rest[:idx_qb]
        raw_b = rest[idx_qb + 1 :]
        return _strip_diff_ab_prefix(raw_a, "a/"), _strip_diff_ab_prefix(raw_b, "b/")

    # Under --no-renames, unquoted header is symmetrically `a/<path> b/<path>`.
    # Exact midpoint check safely handles paths containing `" b/"`!
    if rest.startswith("a/") and len(rest) >= 5:
        rem = len(rest) - 5
        if rem >= 2 and rem % 2 == 0:
            half = rem // 2
            if rest[2 + half : 2 + half + 3] == " b/":
                left = rest[2 : 2 + half]
                right = rest[2 + half + 3 :]
                if left == right:
                    return left, right

    m_diff = RE_DIFF_GIT_HEADER.match(raw_line)
    if m_diff:
        return _unquote_git_path(m_diff.group(1)), _unquote_git_path(m_diff.group(2))
    return None


def _extract_sqlite_text_lines(raw: bytes) -> list[str]:
    if not raw.startswith(b"SQLite format 3\x00"):
        return []
    conn: sqlite3.Connection | None = None
    out: list[str] = []
    try:
        conn = sqlite3.connect(":memory:")
        if not hasattr(conn, "deserialize"):
            return []
        conn.deserialize(raw)
        cur = conn.cursor()
        tables = [
            row[0]
            for row in cur.execute(
                "SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'"
            ).fetchall()
            if isinstance(row[0], str)
        ]
        for tbl in tables:
            quoted_tbl = '"' + tbl.replace('"', '""') + '"'
            try:
                for row in cur.execute(f"SELECT * FROM {quoted_tbl}"):
                    for val in row:
                        if isinstance(val, str) and val:
                            out.extend(val.splitlines())
                        elif isinstance(val, (bytes, bytearray)) and val:
                            decoded = RE_NUL_RUNS.sub(b"\n", bytes(val)).decode("utf-8", errors="replace")
                            out.extend(decoded.splitlines())
            except sqlite3.Error:
                continue
    except Exception:
        return []
    finally:
        if conn is not None:
            try:
                conn.close()
            except Exception:
                pass
    return out


def decode_bytes_for_scan(raw: bytes) -> list[str]:
    """Extract scannable text lines from UTF-8, UTF-16LE/BE, NUL-bearing, or SQLite blobs."""
    if not raw:
        return []
    if len(raw) > MAX_BINARY_BLOB_SCAN_BYTES:
        raw = raw[:MAX_BINARY_BLOB_SCAN_BYTES]

    if raw.startswith(b"\xff\xfe"):
        return raw[2:].decode("utf-16-le", errors="replace").splitlines()
    if raw.startswith(b"\xfe\xff"):
        return raw[2:].decode("utf-16-be", errors="replace").splitlines()

    if b"\x00" not in raw:
        return raw.decode("utf-8", errors="replace").splitlines()

    # Heuristic for BOM-less UTF-16LE / UTF-16BE
    sample = raw[:4096]
    pairs = len(sample) // 2
    if pairs >= 2:
        even_nuls = sum(1 for i in range(0, pairs * 2, 2) if sample[i] == 0)
        odd_nuls = sum(1 for i in range(1, pairs * 2, 2) if sample[i] == 0)
        if odd_nuls >= pairs * 0.35 and even_nuls <= pairs * 0.05:
            return raw.decode("utf-16-le", errors="replace").splitlines()
        if even_nuls >= pairs * 0.35 and odd_nuls <= pairs * 0.05:
            return raw.decode("utf-16-be", errors="replace").splitlines()

    # Generic NUL-bearing binary / SQLite .db: replace NUL runs with newlines so embedded UTF-8/ASCII survives.
    lines = RE_NUL_RUNS.sub(b"\n", raw).decode("utf-8", errors="replace").splitlines()
    if raw.startswith(b"SQLite format 3\x00"):
        lines.extend(_extract_sqlite_text_lines(raw))
    return lines


def _read_git_blob_capped(repo: Path, oid: str, max_bytes: int = MAX_BINARY_BLOB_SCAN_BYTES) -> bytes | None:
    if not oid or all(ch == "0" for ch in oid):
        return None
    proc = subprocess.Popen(
        ["git", "-C", str(repo), "-c", "core.quotePath=false", "cat-file", "blob", oid],
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
    )
    assert proc.stdout is not None
    chunks: list[bytes] = []
    remaining = max_bytes
    try:
        while remaining > 0:
            chunk = proc.stdout.read(min(65536, remaining))
            if not chunk:
                break
            chunks.append(chunk)
            remaining -= len(chunk)
    finally:
        proc.stdout.close()
        if proc.stderr is not None:
            proc.stderr.close()
        if proc.poll() is None:
            proc.terminate()
        try:
            proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait()
    if proc.returncode not in (0, None) and not chunks:
        return None
    return b"".join(chunks)


def _scan_decoded_lines(
    lines: list[str],
    *,
    commit: str,
    rel_path: str,
    denylist: CompiledDenylist,
) -> list[Finding]:
    if not lines:
        return []
    joined = "\n".join(lines)
    has_builtin = bool(RE_BUILTIN_PREFILTER.search(joined))
    has_denylist = bool(denylist.rules) and (
        denylist.prefilter is None or bool(denylist.prefilter.search(joined))
    )
    if not has_builtin and not has_denylist:
        return []
    out: list[Finding] = []
    for idx, line in enumerate(lines, start=1):
        out.extend(
            scan_text_line(
                line,
                commit=commit,
                location="file_content",
                rel_path=rel_path,
                line_no=idx,
                denylist=denylist,
            )
        )
    return out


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
        cur_new_oid = ""
        new_line = 0
        in_hunk = False
        combined_prefix_len = 0
        scanned_binary_blobs: set[tuple[str, str]] = set()
        for raw_line in patch_raw.splitlines():
            if raw_line.startswith("diff --git "):
                in_hunk = False
                combined_prefix_len = 0
                new_line = 0
                cur_file = ""
                cur_new_oid = ""
                parsed = _parse_diff_git_header(raw_line)
                if parsed is not None:
                    path_a, path_b = parsed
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
                cur_file = ""
                cur_new_oid = ""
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

            if not in_hunk and raw_line.startswith("+++ "):
                target = raw_line[4:].rstrip("\r\n").strip()
                if target != "/dev/null":
                    cur_file = _strip_diff_ab_prefix(target, "b/")
                continue

            if not in_hunk and raw_line.startswith("index "):
                m_idx = RE_INDEX_LINE.match(raw_line.strip())
                if m_idx:
                    cur_new_oid = m_idx.group(1)
                continue

            if not in_hunk and (
                (raw_line.startswith("Binary files ") and raw_line.endswith(" differ"))
                or raw_line == "GIT binary patch"
            ):
                if cur_file and Path(cur_file).suffix.lower() not in BINARY_EXTENSIONS:
                    blob_key = (cur_file, cur_new_oid)
                    if cur_new_oid and not all(ch == "0" for ch in cur_new_oid) and blob_key not in scanned_binary_blobs:
                        scanned_binary_blobs.add(blob_key)
                        blob_raw = _read_git_blob_capped(repo, cur_new_oid)
                        if blob_raw:
                            decoded_lines = decode_bytes_for_scan(blob_raw)
                            findings.extend(
                                _scan_decoded_lines(
                                    decoded_lines,
                                    commit=sha,
                                    rel_path=cur_file,
                                    denylist=denylist,
                                )
                            )
                continue

            if not in_hunk and (
                raw_line.startswith("--- ")
                or raw_line.startswith("new file")
                or raw_line.startswith("deleted file")
            ):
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
                raw_bytes = fh.read(MAX_BINARY_BLOB_SCAN_BYTES)
        except OSError:
            continue

        scanned += 1
        decoded_lines = decode_bytes_for_scan(raw_bytes)
        findings.extend(
            _scan_decoded_lines(
                decoded_lines,
                commit="working-tree",
                rel_path=rel,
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
