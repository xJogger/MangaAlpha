#!/usr/bin/env python3
# INVARIANT(§6.13)
"""CH-04: Verify BESTBEFORE compatibility markers declare concrete retirement triggers.

Zero-time-bomb contract:
  - NEVER fails based on calendar dates or whether the current app version has reached/passed
    the target version in a marker.
  - ONLY verifies that every compatibility marker in source comments clearly specifies a
    concrete version/milestone or concrete retirement condition, rejecting bare markers,
    missing colons, empty descriptions, and vague placeholders (TODO, TBD, soon, later, etc.).

Supports dual repository formats across multi-language comments:
  - Format A: BESTBEFORE(<version-or-milestone>): <concrete retirement reason (>= 6 non-ws chars)>
  - Format B: BESTBEFORE: <concrete version or concrete retirement trigger (>= 6 non-ws chars)>

Ignores non-comment string literals, documentation (*.md), and build/vendor directories.
"""

from __future__ import annotations

import argparse
from dataclasses import dataclass
import io
import json
import os
from pathlib import Path
import re
import sys
import tokenize
from typing import Any


TOOL_NAME = "verify-bestbefore"
SCHEMA_VERSION = 1

C_FAMILY_EXTS = {
    ".go",
    ".js",
    ".cjs",
    ".mjs",
    ".ts",
    ".tsx",
    ".kt",
    ".java",
    ".c",
    ".cc",
    ".cpp",
    ".h",
    ".hpp",
}
PY_EXTS = {".py"}
SH_EXTS = {".sh"}
LUA_EXTS = {".lua"}
ALL_CODE_EXTS = C_FAMILY_EXTS | PY_EXTS | SH_EXTS | LUA_EXTS

EXCLUDED_DIRS = {
    ".git",
    "node_modules",
    "vendor",
    "dist",
    "build",
    ".gradle",
    "__pycache__",
    "reader_dist",
}

MIN_REASON_NON_WS = 6

PLACEHOLDER_WORDS = {
    "todo",
    "tbd",
    "tba",
    "fixme",
    "xxx",
    "soon",
    "later",
    "someday",
    "eventually",
    "unknown",
    "none",
    "na",
    "placeholder",
    "temp",
    "tmp",
    "wip",
    "pending",
}

RE_SEMVER_TARGET = re.compile(r"^v\d+\.\d+(?:\.\d+)?(?:-[0-9A-Za-z._-]+)?$")
RE_CONCRETE_VERSION_IN_TEXT = re.compile(r"\bv\d+\.\d+(?:\.\d+)?(?:-[0-9A-Za-z._-]+)?\b")
RE_MILESTONE_TARGET = re.compile(r"^[A-Za-z][A-Za-z0-9._-]{2,}$")
RE_START_MARKER = re.compile(r"^BESTBEFORE\b(.*)$")
RE_INLINE_MARKER = re.compile(r"(?:^|[\s(\[;,—–-])BESTBEFORE(?=\s*[:(])(.*)$")
RE_PAREN_HEADER = re.compile(r"^\(([^)]*)\)(.*)$")
RE_WORD_TOKENS = re.compile(r"[A-Za-z0-9\u4e00-\u9fff]+")


@dataclass(frozen=True)
class CommentLine:
    line: int
    text: str


@dataclass(frozen=True)
class ParsedMarker:
    rel_path: str
    line: int
    fmt: str  # "paren" | "colon" | "invalid"
    target: str
    condition: str
    error_code: str = ""
    error_message: str = ""


# ---------------------------------------------------------------------------
# Multi-language Comment Extractors (skipping string literals)
# ---------------------------------------------------------------------------

def _split_comment_lines(raw_text: str, start_line: int) -> list[CommentLine]:
    out: list[CommentLine] = []
    for offset, part in enumerate(raw_text.splitlines() or [""]):
        cleaned = part.strip()
        if cleaned.startswith("*"):
            cleaned = cleaned.lstrip("*").strip()
        out.append(CommentLine(line=start_line + offset, text=cleaned))
    return out


JS_FAMILY_EXTS = {".js", ".cjs", ".mjs", ".ts", ".tsx"}
JS_CONTROL_COND_KEYWORDS = {"if", "while", "for", "with"}
JS_REGEX_PREV_KEYWORDS = {
    "return",
    "case",
    "throw",
    "in",
    "of",
    "typeof",
    "void",
    "delete",
    "new",
    "yield",
    "await",
    "else",
    "do",
    "instanceof",
}
JS_REGEX_PREV_SINGLE_CHARS = set("[,;:?=!+-*/%<>&|^~")


def _try_scan_js_regex(src: str, start: int) -> int:
    """If src[start] == '/' begins a single-line JS regex literal, return end index, else -1."""
    n = len(src)
    i = start + 1
    in_class = False
    while i < n:
        c = src[i]
        if c in ("\n", "\r"):
            return -1
        if c == "\\":
            if i + 1 >= n or src[i + 1] in ("\n", "\r"):
                return -1
            i += 2
            continue
        if c == "[":
            in_class = True
            i += 1
            continue
        if c == "]" and in_class:
            in_class = False
            i += 1
            continue
        if c == "/" and not in_class:
            i += 1
            while i < n and src[i].isalpha():
                i += 1
            return i
        i += 1
    return -1


def extract_c_family_comments(src: str, ext: str) -> list[CommentLine]:
    """Extract // and /* ... */ comments while skipping strings, chars, regexes, and raw/template strings."""
    comments: list[CommentLine] = []
    n = len(src)
    i = 0
    line = 1
    is_js = ext in JS_FAMILY_EXTS
    supports_backtick = ext == ".go" or is_js
    supports_triple_quote = ext in {".kt", ".java"}
    brace_depth = 0
    template_stack: list[int] = []
    regex_allowed = True
    prev_was_dot = False
    pending_control_paren = False
    pending_for_keyword = False
    paren_stack: list[bool] = []

    def scan_js_template(pos: int, cur_line: int) -> tuple[int, int, bool]:
        p = pos
        ln = cur_line
        while p < n:
            c = src[p]
            if c == "\\":
                if p + 1 < n and src[p + 1] == "\n":
                    ln += 1
                p += 2
                continue
            if c == "`":
                return p + 1, ln, False
            if c == "$" and p + 1 < n and src[p + 1] == "{":
                return p + 2, ln, True
            if c == "\n":
                ln += 1
            p += 1
        return p, ln, False

    while i < n:
        ch = src[i]
        if ch == "\n":
            line += 1
            i += 1
            continue
        if ch in " \t\r\f\v":
            i += 1
            continue

        # Line comment //
        if ch == "/" and i + 1 < n and src[i + 1] == "/":
            nl = src.find("\n", i + 2)
            end = n if nl == -1 else nl
            text = src[i + 2 : end].strip()
            comments.append(CommentLine(line=line, text=text))
            i = end
            continue

        # Block comment /* ... */
        if ch == "/" and i + 1 < n and src[i + 1] == "*":
            start_line = line
            end = src.find("*/", i + 2)
            if end == -1:
                raw = src[i + 2 :]
                comments.extend(_split_comment_lines(raw, start_line))
                break
            raw = src[i + 2 : end]
            comments.extend(_split_comment_lines(raw, start_line))
            line += raw.count("\n")
            i = end + 2
            continue

        # JS/TS regex literal /.../flags (prevents /`/ or /['"]/ from desyncing string scanning)
        if is_js and ch == "/" and regex_allowed:
            end_re = _try_scan_js_regex(src, i)
            if end_re != -1:
                i = end_re
                regex_allowed = False
                prev_was_dot = False
                pending_control_paren = False
                pending_for_keyword = False
                continue

        # Kotlin / Java text block """..."""
        if supports_triple_quote and ch == '"' and src.startswith('"""', i):
            end = src.find('"""', i + 3)
            if end == -1:
                line += src.count("\n", i + 3)
                break
            line += src.count("\n", i + 3, end)
            i = end + 3
            continue

        # Go raw string or JS/TS template literal `...`
        if supports_backtick and ch == "`":
            if is_js:
                i, line, hit_expr = scan_js_template(i + 1, line)
                if hit_expr:
                    template_stack.append(brace_depth)
                    brace_depth += 1
                    regex_allowed = True
                else:
                    regex_allowed = False
                prev_was_dot = False
                pending_control_paren = False
                pending_for_keyword = False
                continue
            end = src.find("`", i + 1)
            if end == -1:
                line += src.count("\n", i + 1)
                break
            line += src.count("\n", i + 1, end)
            i = end + 1
            continue

        # Double or single quoted string/char literal
        if ch == '"' or ch == "'":
            quote = ch
            i += 1
            while i < n:
                c = src[i]
                if c == "\\":
                    if i + 1 < n and src[i + 1] == "\n":
                        line += 1
                    i += 2
                    continue
                if c == quote:
                    i += 1
                    break
                if c == "\n":
                    # Do not let an unclosed quote (e.g. JSX apostrophe) swallow subsequent comments.
                    break
                i += 1
            if is_js:
                regex_allowed = False
                prev_was_dot = False
                pending_control_paren = False
                pending_for_keyword = False
            continue

        if is_js and ch == "{":
            brace_depth += 1
            regex_allowed = True
            prev_was_dot = False
            pending_control_paren = False
            pending_for_keyword = False
            i += 1
            continue

        if is_js and ch == "}":
            brace_depth = max(0, brace_depth - 1)
            i += 1
            if template_stack and brace_depth == template_stack[-1]:
                template_stack.pop()
                i, line, hit_expr = scan_js_template(i, line)
                if hit_expr:
                    template_stack.append(brace_depth)
                    brace_depth += 1
                    regex_allowed = True
                else:
                    regex_allowed = False
            else:
                regex_allowed = True
            prev_was_dot = False
            pending_control_paren = False
            pending_for_keyword = False
            continue

        if ch.isalpha() or ch in "_$":
            j = i + 1
            while j < n and (src[j].isalnum() or src[j] in "_$"):
                j += 1
            if is_js:
                word = src[i:j]
                if not prev_was_dot and word in JS_CONTROL_COND_KEYWORDS:
                    pending_control_paren = True
                    pending_for_keyword = word == "for"
                    regex_allowed = False
                elif not prev_was_dot and pending_for_keyword and word == "await":
                    pending_control_paren = True
                    pending_for_keyword = False
                    regex_allowed = False
                else:
                    pending_control_paren = False
                    pending_for_keyword = False
                    regex_allowed = (not prev_was_dot) and (word in JS_REGEX_PREV_KEYWORDS)
                prev_was_dot = False
            i = j
            continue

        if is_js and ch.isdigit():
            j = i + 1
            while j < n and (src[j].isalnum() or src[j] in "._$"):
                j += 1
            regex_allowed = False
            prev_was_dot = False
            pending_control_paren = False
            pending_for_keyword = False
            i = j
            continue

        if is_js and i + 1 < n and src[i : i + 2] in ("++", "--"):
            regex_allowed = False
            prev_was_dot = False
            pending_control_paren = False
            pending_for_keyword = False
            i += 2
            continue

        if is_js and i + 1 < n and src[i : i + 2] == "?.":
            regex_allowed = False
            prev_was_dot = True
            pending_control_paren = False
            pending_for_keyword = False
            i += 2
            continue

        if is_js:
            if ch == "(":
                paren_stack.append(pending_control_paren)
                regex_allowed = True
                prev_was_dot = False
            elif ch == ")":
                regex_allowed = paren_stack.pop() if paren_stack else False
                prev_was_dot = False
            elif ch == "]":
                regex_allowed = False
                prev_was_dot = False
            elif ch == ".":
                regex_allowed = False
                prev_was_dot = True
            elif ch in JS_REGEX_PREV_SINGLE_CHARS:
                regex_allowed = True
                prev_was_dot = False
            else:
                regex_allowed = False
                prev_was_dot = False
            pending_control_paren = False
            pending_for_keyword = False
        i += 1

    return comments


def extract_python_comments(src: str) -> list[CommentLine]:
    """Use stdlib tokenize to extract only true Python # comments (ignoring strings/docstrings)."""
    comments: list[CommentLine] = []
    try:
        reader = io.StringIO(src).readline
        for tok in tokenize.generate_tokens(reader):
            if tok.type == tokenize.COMMENT:
                text = tok.string[1:].strip()
                comments.append(CommentLine(line=tok.start[0], text=text))
        return comments
    except (tokenize.TokenError, IndentationError):
        return _extract_hash_comments_fallback(src)


def _extract_hash_comments_fallback(src: str) -> list[CommentLine]:
    comments: list[CommentLine] = []
    n = len(src)
    i = 0
    line = 1
    while i < n:
        ch = src[i]
        if ch == "\n":
            line += 1
            i += 1
            continue
        if ch in ("'", '"'):
            quote = ch
            triple = src.startswith(quote * 3, i)
            delim = quote * 3 if triple else quote
            i += len(delim)
            while i < n:
                if src[i] == "\\":
                    if i + 1 < n and src[i + 1] == "\n":
                        line += 1
                    i += 2
                    continue
                if src.startswith(delim, i):
                    i += len(delim)
                    break
                if src[i] == "\n":
                    line += 1
                    if not triple:
                        i += 1
                        break
                i += 1
            continue
        if ch == "#":
            nl = src.find("\n", i + 1)
            end = n if nl == -1 else nl
            comments.append(CommentLine(line=line, text=src[i + 1 : end].strip()))
            i = end
            continue
        i += 1
    return comments


def extract_shell_comments(src: str) -> list[CommentLine]:
    """Extract shell # comments while respecting '...' and \"...\" strings and ${#var}."""
    comments: list[CommentLine] = []
    n = len(src)
    i = 0
    line = 1
    prev_ch = "\n"

    while i < n:
        ch = src[i]
        if ch == "\n":
            line += 1
            prev_ch = "\n"
            i += 1
            continue
        if ch == "\\":
            if i + 1 < n and src[i + 1] == "\n":
                line += 1
                prev_ch = "\n"
            else:
                prev_ch = "x"
            i += 2
            continue
        if ch == "'":
            end = src.find("'", i + 1)
            if end == -1:
                line += src.count("\n", i + 1)
                break
            line += src.count("\n", i + 1, end)
            i = end + 1
            prev_ch = "'"
            continue
        if ch == '"':
            i += 1
            while i < n:
                c = src[i]
                if c == "\\":
                    if i + 1 < n and src[i + 1] == "\n":
                        line += 1
                    i += 2
                    continue
                if c == '"':
                    i += 1
                    break
                if c == "\n":
                    line += 1
                i += 1
            prev_ch = '"'
            continue
        if ch == "#" and prev_ch in ("\n", " ", "\t", ";", "&", "|", "("):
            nl = src.find("\n", i + 1)
            end = n if nl == -1 else nl
            comments.append(CommentLine(line=line, text=src[i + 1 : end].strip()))
            i = end
            prev_ch = "#"
            continue

        prev_ch = ch
        i += 1

    return comments


def _match_lua_long_bracket(src: str, pos: int) -> tuple[int, int]:
    """If src[pos:] starts `[=[`, return (equals_count, after_open_pos), else (-1, -1)."""
    if pos >= len(src) or src[pos] != "[":
        return -1, -1
    j = pos + 1
    while j < len(src) and src[j] == "=":
        j += 1
    if j < len(src) and src[j] == "[":
        return j - (pos + 1), j + 1
    return -1, -1


def extract_lua_comments(src: str) -> list[CommentLine]:
    """Extract Lua -- and --[[ ... ]] / --[=[ ... ]=] comments while skipping strings."""
    comments: list[CommentLine] = []
    n = len(src)
    i = 0
    line = 1

    while i < n:
        ch = src[i]
        if ch == "\n":
            line += 1
            i += 1
            continue

        # Lua comment `--`
        if ch == "-" and i + 1 < n and src[i + 1] == "-":
            eq_count, after_open = _match_lua_long_bracket(src, i + 2)
            if eq_count >= 0:
                start_line = line
                close_seq = "]" + ("=" * eq_count) + "]"
                end = src.find(close_seq, after_open)
                if end == -1:
                    raw = src[after_open:]
                    comments.extend(_split_comment_lines(raw, start_line))
                    break
                raw = src[after_open:end]
                comments.extend(_split_comment_lines(raw, start_line))
                line += raw.count("\n")
                i = end + len(close_seq)
                continue

            nl = src.find("\n", i + 2)
            end = n if nl == -1 else nl
            comments.append(CommentLine(line=line, text=src[i + 2 : end].strip()))
            i = end
            continue

        # Lua long string `[=[ ... ]=]`
        if ch == "[":
            eq_count, after_open = _match_lua_long_bracket(src, i)
            if eq_count >= 0:
                close_seq = "]" + ("=" * eq_count) + "]"
                end = src.find(close_seq, after_open)
                if end == -1:
                    line += src.count("\n", after_open)
                    break
                line += src.count("\n", after_open, end)
                i = end + len(close_seq)
                continue

        # Lua quoted string
        if ch in ("'", '"'):
            quote = ch
            i += 1
            while i < n:
                c = src[i]
                if c == "\\":
                    if i + 1 < n and src[i + 1] == "\n":
                        line += 1
                    i += 2
                    continue
                if c == quote:
                    i += 1
                    break
                if c == "\n":
                    line += 1
                    i += 1
                    break
                i += 1
            continue

        i += 1

    return comments


def extract_comments(src: str, ext: str) -> list[CommentLine]:
    if ext in PY_EXTS:
        return extract_python_comments(src)
    if ext in SH_EXTS:
        return extract_shell_comments(src)
    if ext in LUA_EXTS:
        return extract_lua_comments(src)
    return extract_c_family_comments(src, ext)


# ---------------------------------------------------------------------------
# Marker Validation Logic (Dual Formats, Zero Time-Bomb)
# ---------------------------------------------------------------------------

def _non_ws_len(text: str) -> int:
    return len("".join(text.split()))


def _is_placeholder_text(text: str) -> bool:
    stripped = text.strip()
    if not stripped:
        return True
    words = [w.lower() for w in RE_WORD_TOKENS.findall(stripped)]
    if not words:
        return True
    if all(w in PLACEHOLDER_WORDS for w in words):
        return True
    # Reject descriptions that begin with TODO/TBD/FIXME unless they also include a concrete version or >= 6 non-placeholder chars
    if words[0] in {"todo", "tbd", "tba", "fixme"} and not RE_CONCRETE_VERSION_IN_TEXT.search(stripped):
        non_placeholder_chars = sum(len(w) for w in words if w not in PLACEHOLDER_WORDS)
        if non_placeholder_chars < MIN_REASON_NON_WS:
            return True
    return False


def _validate_marker_tail(rel_path: str, line: int, tail: str) -> ParsedMarker:
    tail_stripped = tail.strip()

    # Format A: parenthesized target + colon + concrete reason
    if tail_stripped.startswith("("):
        m_paren = RE_PAREN_HEADER.match(tail_stripped)
        if not m_paren:
            return ParsedMarker(
                rel_path=rel_path,
                line=line,
                fmt="invalid",
                target="",
                condition=tail_stripped,
                error_code="BESTBEFORE_MALFORMED_PARENS",
                error_message="unclosed '(' after BESTBEFORE marker",
            )
        target = m_paren.group(1).strip()
        after_paren = m_paren.group(2).strip()

        if not target:
            return ParsedMarker(
                rel_path=rel_path,
                line=line,
                fmt="invalid",
                target="",
                condition=tail_stripped,
                error_code="BESTBEFORE_EMPTY_TARGET",
                error_message="empty target inside BESTBEFORE(...); specify a concrete version (e.g. v4.11.0) or milestone",
            )

        if target.lower() in PLACEHOLDER_WORDS or not (
            RE_SEMVER_TARGET.match(target) or RE_MILESTONE_TARGET.match(target)
        ):
            return ParsedMarker(
                rel_path=rel_path,
                line=line,
                fmt="invalid",
                target=target,
                condition=tail_stripped,
                error_code="BESTBEFORE_INVALID_TARGET",
                error_message=(
                    f"invalid BESTBEFORE target {target!r}; expected version like v4.11 / v5.0.0 "
                    "or a concrete milestone name (not a placeholder or bare digits)"
                ),
            )

        if not (after_paren.startswith(":") or after_paren.startswith("：")):
            return ParsedMarker(
                rel_path=rel_path,
                line=line,
                fmt="invalid",
                target=target,
                condition=after_paren,
                error_code="BESTBEFORE_MISSING_COLON",
                error_message=f"missing ':' and retirement condition after BESTBEFORE({target})",
            )

        reason = after_paren[1:].strip().rstrip(").").strip() if after_paren.endswith(").") else after_paren[1:].strip()
        if not reason:
            return ParsedMarker(
                rel_path=rel_path,
                line=line,
                fmt="invalid",
                target=target,
                condition="",
                error_code="BESTBEFORE_EMPTY_REASON",
                error_message=f"empty retirement condition after BESTBEFORE({target}):",
            )
        if _is_placeholder_text(reason):
            return ParsedMarker(
                rel_path=rel_path,
                line=line,
                fmt="invalid",
                target=target,
                condition=reason,
                error_code="BESTBEFORE_PLACEHOLDER_REASON",
                error_message=f"placeholder text {reason!r} is not a concrete retirement trigger after BESTBEFORE({target}):",
            )
        if _non_ws_len(reason) < MIN_REASON_NON_WS:
            return ParsedMarker(
                rel_path=rel_path,
                line=line,
                fmt="invalid",
                target=target,
                condition=reason,
                error_code="BESTBEFORE_REASON_TOO_SHORT",
                error_message=(
                    f"retirement condition {reason!r} after BESTBEFORE({target}): "
                    f"must contain at least {MIN_REASON_NON_WS} non-whitespace characters"
                ),
            )
        return ParsedMarker(
            rel_path=rel_path,
            line=line,
            fmt="paren",
            target=target,
            condition=reason,
        )

    # Format B: colon-prefixed version or concrete retirement trigger
    if tail_stripped.startswith(":") or tail_stripped.startswith("："):
        raw_cond = tail_stripped[1:].strip()
        cleaned_cond = raw_cond.rstrip(").;").strip()
        if not cleaned_cond:
            return ParsedMarker(
                rel_path=rel_path,
                line=line,
                fmt="invalid",
                target="",
                condition="",
                error_code="BESTBEFORE_EMPTY_REASON",
                error_message="empty retirement trigger after BESTBEFORE:",
            )
        if _is_placeholder_text(cleaned_cond):
            return ParsedMarker(
                rel_path=rel_path,
                line=line,
                fmt="invalid",
                target="",
                condition=cleaned_cond,
                error_code="BESTBEFORE_PLACEHOLDER_REASON",
                error_message=f"placeholder text {cleaned_cond!r} is not a concrete retirement trigger after BESTBEFORE:",
            )

        ver_match = RE_CONCRETE_VERSION_IN_TEXT.search(cleaned_cond)
        has_concrete_version = ver_match is not None
        if not has_concrete_version and _non_ws_len(cleaned_cond) < MIN_REASON_NON_WS:
            return ParsedMarker(
                rel_path=rel_path,
                line=line,
                fmt="invalid",
                target="",
                condition=cleaned_cond,
                error_code="BESTBEFORE_REASON_TOO_SHORT",
                error_message=(
                    f"retirement trigger {cleaned_cond!r} after BESTBEFORE: "
                    f"must specify a concrete version (e.g. v4.11) or >= {MIN_REASON_NON_WS} non-whitespace chars"
                ),
            )

        target = ver_match.group(0) if ver_match else ""
        return ParsedMarker(
            rel_path=rel_path,
            line=line,
            fmt="colon",
            target=target,
            condition=cleaned_cond,
        )

    # Bare marker or missing colon
    return ParsedMarker(
        rel_path=rel_path,
        line=line,
        fmt="invalid",
        target="",
        condition=tail_stripped,
        error_code="BESTBEFORE_MISSING_TRIGGER",
        error_message=(
            "bare BESTBEFORE marker without ':' or '(version): <trigger>'; "
            "use `BESTBEFORE(vX.Y.Z): <retirement trigger>` or `BESTBEFORE: <version or trigger>`"
        ),
    )


def scan_file_for_markers(rel_path: str, ext: str, src: str) -> list[ParsedMarker]:
    if "BESTBEFORE" not in src:
        return []
    comments = extract_comments(src, ext)
    markers: list[ParsedMarker] = []

    for cline in comments:
        if "BESTBEFORE" not in cline.text:
            continue
        m_start = RE_START_MARKER.match(cline.text)
        if m_start:
            markers.append(_validate_marker_tail(rel_path, cline.line, m_start.group(1)))
            continue
        m_inline = RE_INLINE_MARKER.search(cline.text)
        if m_inline:
            markers.append(_validate_marker_tail(rel_path, cline.line, m_inline.group(1)))

    return markers


def scan_repository(repo_root: Path) -> tuple[list[ParsedMarker], int]:
    all_markers: list[ParsedMarker] = []
    scanned_files = 0

    for dirpath, dirnames, filenames in os.walk(repo_root):
        dirnames[:] = sorted(d for d in dirnames if d not in EXCLUDED_DIRS)
        for fn in sorted(filenames):
            ext = Path(fn).suffix.lower()
            if ext not in ALL_CODE_EXTS:
                continue
            abs_p = Path(dirpath) / fn
            rel_p = abs_p.relative_to(repo_root).as_posix()
            try:
                src = abs_p.read_text(encoding="utf-8", errors="replace")
            except OSError:
                continue
            scanned_files += 1
            all_markers.extend(scan_file_for_markers(rel_p, ext, src))

    all_markers.sort(key=lambda m: (m.rel_path, m.line))
    return all_markers, scanned_files


def build_report(markers: list[ParsedMarker], scanned_files: int) -> dict[str, Any]:
    findings: list[dict[str, Any]] = []
    notes: list[dict[str, Any]] = []
    valid_records: list[dict[str, Any]] = []

    hint_template = (
        "请为该兼容桩明确写清退役目标版本或具体移除条件（绝非日期定时炸弹），采用两种规范格式之一："
        "`BESTBEFORE(vX.Y.Z): <具体退役条件>` 或 `BESTBEFORE: <具体版本或具体退役条件>`（禁止 TODO/TBD/soon 等空占位词）。"
    )

    for m in markers:
        if m.error_code:
            findings.append(
                {
                    "code": m.error_code,
                    "message": f"{m.rel_path}:{m.line}: {m.error_message}",
                    "file": m.rel_path,
                    "line": m.line,
                    "severity": "error",
                    "fixable": True,
                    "hint": hint_template,
                }
            )
        else:
            rec = {
                "file": m.rel_path,
                "line": m.line,
                "format": m.fmt,
                "target": m.target,
                "condition": m.condition,
            }
            valid_records.append(rec)
            notes.append(
                {
                    "code": "BESTBEFORE_MARKER",
                    "message": f"{m.rel_path}:{m.line}: BESTBEFORE ({m.target or 'condition'})",
                    "detail": m.condition,
                }
            )

    status = "failed" if findings else "passed"
    fixable_count = sum(1 for f in findings if bool(f.get("fixable")))
    non_fixable_count = len(findings) - fixable_count
    ok = status != "failed"
    stop_condition_met = ok and fixable_count == 0

    return {
        "schema_version": SCHEMA_VERSION,
        "tool": TOOL_NAME,
        "status": status,
        "ok": ok,
        "stop_condition_met": stop_condition_met,
        "summary": {
            "total_findings": len(findings),
            "fixable": fixable_count,
            "non_fixable": non_fixable_count,
            "notes": len(notes),
        },
        "findings": findings,
        "notes": notes,
        "metadata": {
            "scanned_files": scanned_files,
            "valid_marker_count": len(valid_records),
            "invalid_marker_count": len(findings),
            "expiry_enforced": False,
            "markers": valid_records,
        },
    }


def render_text(report: dict[str, Any]) -> str:
    meta = report["metadata"]
    summary = report["summary"]
    lines = [
        (
            f"[{TOOL_NAME}] status={report['status']} scanned_files={meta['scanned_files']} "
            f"valid_markers={meta['valid_marker_count']} findings={summary['total_findings']} "
            f"notes={summary['notes']} (zero-time-bomb mode)"
        )
    ]
    for f in report["findings"]:
        lines.append(f"FAIL [{f['code']}] {f['file']}:{f['line']} — {f['message']}")
        lines.append(f"  处方: {f['hint']}")
    for n in report["notes"]:
        lines.append(f"NOTE [{n['code']}] {n['message']} — {n['detail']}")
    return "\n".join(lines)


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    default_repo = Path(__file__).resolve().parent.parent
    parser = argparse.ArgumentParser(
        description="Verify BESTBEFORE compatibility comments specify concrete retirement triggers (never fails on date/version expiry)."
    )
    parser.add_argument("--repo", type=Path, default=default_repo, help="Repository root directory")
    parser.add_argument("--json", action="store_true", help="Emit CH-12 three-state Gate JSON")
    return parser.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
    repo_root = args.repo.resolve()
    markers, scanned_files = scan_repository(repo_root)
    report = build_report(markers, scanned_files)
    print(json.dumps(report, indent=2, ensure_ascii=False) if args.json else render_text(report))
    return 0 if report["ok"] else 1


if __name__ == "__main__":
    sys.exit(main())
