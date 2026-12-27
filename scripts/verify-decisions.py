#!/usr/bin/env python3
# INVARIANT(§6.13)
"""Verify docs/DECISIONS.md dual-column structure, UTF-8 byte budget, and source constant parity.

Pure Python standard-library verifier with zero external dependencies.
Checks:
  1. docs/DECISIONS.md exists and obeys split UTF-8 byte budgets:
     - Upper UD-* section <= 4,000 UTF-8 bytes (inlined into AI context; kept lean)
     - Each lower AT-* entry <= 1,200 UTF-8 bytes (machine-verified constant table)
     - Full file <= 24,000 UTF-8 bytes
  2. Legacy docs/AI_ARCHITECTURAL_TRADEOFFS.md is removed and docs/INVARIANTS.md links to DECISIONS.md.
  3. Upper column declares UD-01..UD-08 (>= 8) and lower column declares AT-01..AT-10 (>= 10).
  4. Every AT-* entry binds >= 1 `rel/path: ConstName = Value` constant or declares `(无代码常量)`.
  5. Every bound constant exists in its source file at top-level scope and matches the documented value.
"""

from __future__ import annotations

import argparse
import ast
from dataclasses import dataclass
import json
import math
from pathlib import Path
import re
import sys
from typing import Any


MAX_UD_SECTION_BYTES = 4000
MAX_AT_ENTRY_BYTES = 1200
MAX_DECISIONS_BYTES = 24000
MIN_UD_COUNT = 8
MIN_AT_COUNT = 10
MAX_SHIFT_BITS = 62
MAX_NUMERIC_ABS_VAL = 10**18

RE_UPPER_HEADING = re.compile(r"^##\s+.*(?:用户主权决策区|UD-0?1)", re.IGNORECASE)
RE_LOWER_HEADING = re.compile(r"^##\s+.*(?:AI\s*工程折中|AT-0?1)", re.IGNORECASE)
RE_ANY_H2 = re.compile(r"^##\s+")
RE_UD_ENTRY = re.compile(r"^\s*(?:[-*]\s+|###\s+)(?:\*\*)?(UD-(\d+))(?:\*\*)?\b")
RE_AT_ENTRY = re.compile(r"^\s*(?:[-*]\s+|###\s+)(?:\*\*)?(AT-(\d+))(?:\*\*)?\b")
RE_NO_CODE_CONST = re.compile(r"[(（]\s*无代码常量\s*[)）]")
RE_BINDING = re.compile(
    r"`(?P<path>[A-Za-z0-9_./-]+\.[A-Za-z0-9_]+)\s*:\s*"
    r"(?P<name>[A-Za-z_][A-Za-z0-9_]*)\s*=\s*(?P<value>[^`\n]+?)`"
)
RE_SHORTHAND_DURATION = re.compile(
    r"^(?P<sign>[+-]?)\s*(?P<num>\d+(?:_\d+)*(?:\.\d+)?)\s*(?P<unit>ns|us|µs|ms|s|m|h)$"
)

GO_DURATION_UNITS_NS: dict[str, int] = {
    "Nanosecond": 1,
    "Microsecond": 1_000,
    "Millisecond": 1_000_000,
    "Second": 1_000_000_000,
    "Minute": 60 * 1_000_000_000,
    "Hour": 3600 * 1_000_000_000,
}

SHORTHAND_DURATION_UNITS_NS: dict[str, int] = {
    "ns": 1,
    "us": 1_000,
    "µs": 1_000,
    "ms": 1_000_000,
    "s": 1_000_000_000,
    "m": 60 * 1_000_000_000,
    "h": 3600 * 1_000_000_000,
}


@dataclass(frozen=True)
class ConstantBinding:
    at_id: str
    rel_path: str
    name: str
    value: str
    line_no: int


def _safe_eval_numeric_node(node: ast.AST) -> int | float:
    if isinstance(node, ast.Expression):
        return _safe_eval_numeric_node(node.body)
    if isinstance(node, ast.Constant):
        if isinstance(node.value, bool) or not isinstance(node.value, (int, float)):
            raise ValueError("not a numeric literal")
        if abs(node.value) > MAX_NUMERIC_ABS_VAL:
            raise ValueError("numeric overflow")
        return node.value
    if isinstance(node, ast.UnaryOp):
        operand = _safe_eval_numeric_node(node.operand)
        if isinstance(node.op, ast.UAdd):
            return +operand
        if isinstance(node.op, ast.USub):
            return -operand
        raise ValueError("unsupported unary op")
    if isinstance(node, ast.BinOp):
        left = _safe_eval_numeric_node(node.left)
        right = _safe_eval_numeric_node(node.right)
        if isinstance(node.op, ast.Add):
            res: int | float = left + right
        elif isinstance(node.op, ast.Sub):
            res = left - right
        elif isinstance(node.op, ast.Mult):
            res = left * right
        elif isinstance(node.op, ast.Div):
            if right == 0:
                raise ValueError("division by zero")
            res = left / right
        elif isinstance(node.op, ast.FloorDiv):
            if right == 0:
                raise ValueError("division by zero")
            res = left // right
        elif isinstance(node.op, ast.LShift):
            if not (isinstance(left, int) and isinstance(right, int)):
                raise ValueError("shift requires int operands")
            if right < 0 or right > MAX_SHIFT_BITS:
                raise ValueError("shift count out of bounds")
            res = left << right
        elif isinstance(node.op, ast.RShift):
            if not (isinstance(left, int) and isinstance(right, int)):
                raise ValueError("shift requires int operands")
            if right < 0 or right > MAX_SHIFT_BITS:
                raise ValueError("shift count out of bounds")
            res = left >> right
        else:
            raise ValueError("unsupported binary op")
        if abs(res) > MAX_NUMERIC_ABS_VAL:
            raise ValueError("numeric overflow")
        return res
    raise ValueError("unsupported AST node")


def safe_eval_numeric(expr: str) -> int | float | None:
    text = expr.strip()
    if not text:
        return None
    try:
        tree = ast.parse(text, mode="eval")
        return _safe_eval_numeric_node(tree)
    except (SyntaxError, ValueError, TypeError, OverflowError):
        return None


def safe_eval_go_duration_ns(expr: str) -> int | float | None:
    text = expr.strip()
    if not text:
        return None

    m = RE_SHORTHAND_DURATION.match(text)
    if m:
        num = float(m.group("num").replace("_", ""))
        if m.group("sign") == "-":
            num = -num
        unit_ns = SHORTHAND_DURATION_UNITS_NS[m.group("unit")]
        val = num * unit_ns
        if abs(val) > MAX_NUMERIC_ABS_VAL:
            return None
        return int(val) if val.is_integer() else val

    if "time." not in text:
        return None

    replaced = text
    matched_any = False
    for unit, ns in GO_DURATION_UNITS_NS.items():
        token = f"time.{unit}"
        if token in replaced:
            matched_any = True
            replaced = re.sub(rf"\btime\.{unit}\b", str(ns), replaced)
    if not matched_any:
        return None
    return safe_eval_numeric(replaced)


def safe_eval_string(expr: str) -> str | None:
    text = expr.strip()
    if len(text) < 2:
        return None
    if text[0] == text[-1] and text[0] in ('"', "'"):
        try:
            val = ast.literal_eval(text)
        except (SyntaxError, ValueError):
            return None
        return val if isinstance(val, str) else None
    if text[0] == "`" and text[-1] == "`" and "`" not in text[1:-1]:
        return text[1:-1]
    return None


def _strip_inline_comment(expr: str) -> str:
    in_str: str | None = None
    escaped = False
    i = 0
    n = len(expr)
    while i < n:
        ch = expr[i]
        if in_str is not None:
            if in_str == "`":
                if ch == "`":
                    in_str = None
            else:
                if escaped:
                    escaped = False
                elif ch == "\\":
                    escaped = True
                elif ch == in_str:
                    in_str = None
            i += 1
            continue
        if ch in ('"', "'", "`"):
            in_str = ch
            i += 1
            continue
        if ch == "/" and i + 1 < n and expr[i + 1] == "/":
            return expr[:i].strip()
        if ch == "/" and i + 1 < n and expr[i + 1] == "*":
            end = expr.find("*/", i + 2)
            if end < 0:
                return expr[:i].strip()
            expr = expr[:i] + " " + expr[end + 2 :]
            n = len(expr)
            continue
        i += 1
    return expr.strip()


def values_equal(doc_val: str, src_val: str) -> bool:
    d = _strip_inline_comment(doc_val)
    s = _strip_inline_comment(src_val)
    if not d or not s:
        return False

    d_dur = safe_eval_go_duration_ns(d)
    s_dur = safe_eval_go_duration_ns(s)
    if d_dur is not None or s_dur is not None:
        if d_dur is None or s_dur is None:
            return False
        if isinstance(d_dur, int) and isinstance(s_dur, int):
            return d_dur == s_dur
        return math.isclose(float(d_dur), float(s_dur), rel_tol=1e-12, abs_tol=1e-12)

    d_num = safe_eval_numeric(d)
    s_num = safe_eval_numeric(s)
    if d_num is not None or s_num is not None:
        if d_num is None or s_num is None:
            return False
        if isinstance(d_num, int) and isinstance(s_num, int):
            return d_num == s_num
        return math.isclose(float(d_num), float(s_num), rel_tol=1e-12, abs_tol=1e-12)

    d_str = safe_eval_string(d)
    s_str = safe_eval_string(s)
    if d_str is not None or s_str is not None:
        if d_str is None or s_str is None:
            return False
        return d_str == s_str

    return re.sub(r"\s+", "", d) == re.sub(r"\s+", "", s)


def _tokenize_go(src: str) -> list[tuple[str, str, int, int]]:
    """Tokenize Go source while stripping line/block comments and preserving source offsets."""
    src = src.replace("\r\n", "\n")
    tokens: list[tuple[str, str, int, int]] = []
    i = 0
    n = len(src)
    while i < n:
        ch = src[i]
        if ch in (" ", "\t", "\r"):
            i += 1
            continue
        if ch == "\n":
            tokens.append(("NL", "\n", i, i + 1))
            i += 1
            continue
        if ch == "/" and i + 1 < n and src[i + 1] == "/":
            i += 2
            while i < n and src[i] != "\n":
                i += 1
            continue
        if ch == "/" and i + 1 < n and src[i + 1] == "*":
            start = i
            i += 2
            has_nl = False
            while i + 1 < n and not (src[i] == "*" and src[i + 1] == "/"):
                if src[i] == "\n":
                    has_nl = True
                i += 1
            i = i + 2 if i + 1 < n else n
            if has_nl:
                tokens.append(("NL", "\n", start, i))
            continue
        if ch == '"':
            start = i
            i += 1
            while i < n:
                if src[i] == "\\":
                    i += 2
                    continue
                if src[i] == '"':
                    i += 1
                    break
                if src[i] == "\n":
                    break
                i += 1
            tokens.append(("STR", src[start:i], start, i))
            continue
        if ch == "`":
            start = i
            end = src.find("`", i + 1)
            i = end + 1 if end >= 0 else n
            tokens.append(("STR", src[start:i], start, i))
            continue
        if ch == "'":
            start = i
            i += 1
            while i < n:
                if src[i] == "\\":
                    i += 2
                    continue
                if src[i] == "'":
                    i += 1
                    break
                if src[i] == "\n":
                    break
                i += 1
            tokens.append(("RUNE", src[start:i], start, i))
            continue
        if ch.isalpha() or ch == "_":
            start = i
            i += 1
            while i < n and (src[i].isalnum() or src[i] == "_"):
                i += 1
            tokens.append(("IDENT", src[start:i], start, i))
            continue
        if ch in ("(", ")", "{", "}", "[", "]", "=", ";", ","):
            tokens.append(("PUNCT", ch, i, i + 1))
            i += 1
            continue
        tokens.append(("OTHER", ch, i, i + 1))
        i += 1
    return tokens


def _extract_go_spec_bindings(
    spec: list[tuple[str, str, int, int]],
    src: str,
) -> list[tuple[str, str]]:
    """Extract (name, rhs_expr) pairs from a single Go const/var ValueSpec token list."""
    if not spec:
        return []
    eq_idx = -1
    p_depth = 0
    b_depth = 0
    k_depth = 0
    for idx, (kind, val, _, _) in enumerate(spec):
        if kind == "PUNCT":
            if val == "(":
                p_depth += 1
            elif val == ")":
                p_depth = max(0, p_depth - 1)
            elif val == "{":
                b_depth += 1
            elif val == "}":
                b_depth = max(0, b_depth - 1)
            elif val == "[":
                k_depth += 1
            elif val == "]":
                k_depth = max(0, k_depth - 1)
            elif val == "=" and p_depth == 0 and b_depth == 0 and k_depth == 0:
                eq_idx = idx
                break
    if eq_idx <= 0 or eq_idx + 1 >= len(spec):
        return []

    lhs = spec[:eq_idx]
    rhs = spec[eq_idx + 1 :]

    # Extract identifier names on LHS (stopping before optional type expression).
    names: list[str] = []
    if lhs[0][0] != "IDENT":
        return []
    names.append(lhs[0][1])
    pos = 1
    while pos + 1 < len(lhs) and lhs[pos][0] == "PUNCT" and lhs[pos][1] == "," and lhs[pos + 1][0] == "IDENT":
        names.append(lhs[pos + 1][1])
        pos += 2

    # Split RHS by top-level commas to align with multi-name ValueSpecs.
    rhs_groups: list[list[tuple[str, str, int, int]]] = []
    cur: list[tuple[str, str, int, int]] = []
    p_depth = b_depth = k_depth = 0
    for tok in rhs:
        kind, val, _, _ = tok
        if kind == "PUNCT":
            if val == "(":
                p_depth += 1
            elif val == ")":
                p_depth = max(0, p_depth - 1)
            elif val == "{":
                b_depth += 1
            elif val == "}":
                b_depth = max(0, b_depth - 1)
            elif val == "[":
                k_depth += 1
            elif val == "]":
                k_depth = max(0, k_depth - 1)
            elif val == "," and p_depth == 0 and b_depth == 0 and k_depth == 0:
                rhs_groups.append(cur)
                cur = []
                continue
        cur.append(tok)
    if cur:
        rhs_groups.append(cur)

    if len(names) != len(rhs_groups):
        return []

    out: list[tuple[str, str]] = []
    for name, grp in zip(names, rhs_groups):
        if name == "_" or not grp:
            continue
        expr = _strip_inline_comment(src[grp[0][2] : grp[-1][3]])
        if expr:
            out.append((name, expr))
    return out


def parse_go_top_level_decls(src: str) -> dict[str, list[str]]:
    """Return mapping of top-level Go const/var names to their declared RHS expressions."""
    src_norm = src.replace("\r\n", "\n")
    tokens = _tokenize_go(src_norm)
    decls: dict[str, list[str]] = {}
    brace_depth = 0
    idx = 0
    tlen = len(tokens)
    while idx < tlen:
        kind, val, _, _ = tokens[idx]
        if kind == "PUNCT" and val == "{":
            brace_depth += 1
            idx += 1
            continue
        if kind == "PUNCT" and val == "}":
            brace_depth = max(0, brace_depth - 1)
            idx += 1
            continue
        if brace_depth == 0 and kind == "IDENT" and val in ("const", "var"):
            idx += 1
            while idx < tlen and tokens[idx][0] == "NL":
                idx += 1
            if idx < tlen and tokens[idx][0] == "PUNCT" and tokens[idx][1] == "(":
                idx += 1
                p_depth = 1
                b_depth = 0
                cur_spec: list[tuple[str, str, int, int]] = []
                while idx < tlen and p_depth > 0:
                    tk, tv, ts, te = tokens[idx]
                    if tk == "PUNCT" and tv == "(":
                        p_depth += 1
                        cur_spec.append((tk, tv, ts, te))
                    elif tk == "PUNCT" and tv == ")":
                        p_depth -= 1
                        if p_depth == 0:
                            for name, expr in _extract_go_spec_bindings(cur_spec, src_norm):
                                decls.setdefault(name, []).append(expr)
                            cur_spec = []
                            idx += 1
                            break
                        cur_spec.append((tk, tv, ts, te))
                    elif tk == "PUNCT" and tv == "{":
                        b_depth += 1
                        cur_spec.append((tk, tv, ts, te))
                    elif tk == "PUNCT" and tv == "}":
                        b_depth = max(0, b_depth - 1)
                        cur_spec.append((tk, tv, ts, te))
                    elif p_depth == 1 and b_depth == 0 and (tk == "NL" or (tk == "PUNCT" and tv == ";")):
                        if cur_spec:
                            for name, expr in _extract_go_spec_bindings(cur_spec, src_norm):
                                decls.setdefault(name, []).append(expr)
                            cur_spec = []
                    else:
                        if tk != "NL":
                            cur_spec.append((tk, tv, ts, te))
                    idx += 1
                continue

            # Single-line const/var declaration.
            p_depth = 0
            b_depth = 0
            cur_spec = []
            while idx < tlen:
                tk, tv, ts, te = tokens[idx]
                if tk == "PUNCT" and tv == "(":
                    p_depth += 1
                    cur_spec.append((tk, tv, ts, te))
                elif tk == "PUNCT" and tv == ")":
                    p_depth = max(0, p_depth - 1)
                    cur_spec.append((tk, tv, ts, te))
                elif tk == "PUNCT" and tv == "{":
                    b_depth += 1
                    cur_spec.append((tk, tv, ts, te))
                elif tk == "PUNCT" and tv == "}":
                    b_depth = max(0, b_depth - 1)
                    cur_spec.append((tk, tv, ts, te))
                elif p_depth == 0 and b_depth == 0 and (tk == "NL" or (tk == "PUNCT" and tv == ";")):
                    idx += 1
                    break
                else:
                    if tk != "NL":
                        cur_spec.append((tk, tv, ts, te))
                idx += 1
            for name, expr in _extract_go_spec_bindings(cur_spec, src_norm):
                decls.setdefault(name, []).append(expr)
            continue
        idx += 1
    return decls


def find_generic_constant_values(src: str, name: str) -> list[str]:
    esc = re.escape(name)
    pat = re.compile(
        rf"^[ \t]*(?:(?:export|private|internal|public|protected|override|static|final|constexpr|const|let|var|val|local)[ \t]+)*"
        rf"{esc}(?:[ \t]*:[ \t]*[^=\n]+)?[ \t]*=[ \t]*(.+?)[ \t]*;?$",
        re.MULTILINE,
    )
    out: list[str] = []
    for m in pat.finditer(src.replace("\r\n", "\n")):
        raw = m.group(1).strip()
        if "#" in raw:
            raw = raw.split("#", 1)[0].strip()
        cleaned = _strip_inline_comment(raw).rstrip(";").strip()
        if cleaned:
            out.append(cleaned)
    return out


def verify_repo(repo_root: Path, decisions_rel: str = "docs/DECISIONS.md") -> dict[str, Any]:
    repo_resolved = repo_root.resolve()
    errors: list[str] = []
    decisions_path = repo_resolved / decisions_rel

    if not decisions_path.is_file():
        return {
            "ok": False,
            "ud": 0,
            "at": 0,
            "bindings": 0,
            "size_bytes": 0,
            "max_bytes": MAX_DECISIONS_BYTES,
            "ud_section_bytes": 0,
            "max_ud_section_bytes": MAX_UD_SECTION_BYTES,
            "max_at_entry_bytes": MAX_AT_ENTRY_BYTES,
            "errors": [f"missing decisions ledger: {decisions_rel}"],
        }

    raw_bytes = decisions_path.read_bytes()
    size_bytes = len(raw_bytes)
    if size_bytes > MAX_DECISIONS_BYTES:
        errors.append(
            f"{decisions_rel} size {size_bytes} bytes exceeds limit {MAX_DECISIONS_BYTES} bytes"
        )

    try:
        text = raw_bytes.decode("utf-8").replace("\r\n", "\n")
    except UnicodeDecodeError as exc:
        return {
            "ok": False,
            "ud": 0,
            "at": 0,
            "bindings": 0,
            "size_bytes": size_bytes,
            "max_bytes": MAX_DECISIONS_BYTES,
            "ud_section_bytes": 0,
            "max_ud_section_bytes": MAX_UD_SECTION_BYTES,
            "max_at_entry_bytes": MAX_AT_ENTRY_BYTES,
            "errors": [f"{decisions_rel} is not valid UTF-8: {exc}"],
        }

    legacy_path = repo_resolved / "docs" / "AI_ARCHITECTURAL_TRADEOFFS.md"
    if legacy_path.exists():
        errors.append("legacy docs/AI_ARCHITECTURAL_TRADEOFFS.md must be removed")

    invariants_path = repo_resolved / "docs" / "INVARIANTS.md"
    if not invariants_path.is_file():
        errors.append("missing docs/INVARIANTS.md")
    else:
        inv_text = invariants_path.read_text(encoding="utf-8", errors="replace")
        if "DECISIONS.md" not in inv_text:
            errors.append("docs/INVARIANTS.md must link to DECISIONS.md")
        if "AI_ARCHITECTURAL_TRADEOFFS.md" in inv_text:
            errors.append("docs/INVARIANTS.md still references legacy AI_ARCHITECTURAL_TRADEOFFS.md")

    lines = text.splitlines()
    upper_start: int | None = None
    lower_start: int | None = None
    for idx, line in enumerate(lines):
        if upper_start is None and RE_UPPER_HEADING.match(line):
            upper_start = idx
        elif lower_start is None and RE_LOWER_HEADING.match(line):
            lower_start = idx

    if upper_start is None:
        errors.append(f"{decisions_rel} missing upper UD section heading (## 一、 用户主权决策区...)")
    if lower_start is None:
        errors.append(f"{decisions_rel} missing lower AT section heading (## 二、 AI 工程折中透明区...)")
    if upper_start is not None and lower_start is not None and upper_start >= lower_start:
        errors.append(f"{decisions_rel} upper UD section must appear before lower AT section")

    ud_ids: list[str] = []
    at_entries: list[tuple[str, int, str]] = []
    ud_section_bytes = 0

    if upper_start is not None and lower_start is not None and upper_start < lower_start:
        ud_end = lower_start
        for idx in range(upper_start + 1, lower_start):
            if RE_ANY_H2.match(lines[idx]):
                ud_end = idx
                break
        ud_section_text = "\n".join(lines[upper_start:ud_end]).strip()
        ud_section_bytes = len(ud_section_text.encode("utf-8"))
        if ud_section_bytes > MAX_UD_SECTION_BYTES:
            errors.append(
                f"{decisions_rel} upper UD-* section size {ud_section_bytes} bytes "
                f"exceeds limit {MAX_UD_SECTION_BYTES} bytes"
            )
        for idx in range(upper_start + 1, ud_end):
            line = lines[idx]
            m_ud = RE_UD_ENTRY.match(line)
            if m_ud:
                ud_ids.append(m_ud.group(1))
            m_at = RE_AT_ENTRY.match(line)
            if m_at:
                errors.append(
                    f"{decisions_rel}:{idx + 1}: {m_at.group(1)} must be in lower AT section, not upper UD section"
                )

        cur_at_id: str | None = None
        cur_at_line = 0
        cur_at_chunks: list[str] = []
        for idx in range(lower_start + 1, len(lines)):
            line = lines[idx]
            if RE_ANY_H2.match(line):
                break
            m_ud = RE_UD_ENTRY.match(line)
            if m_ud:
                errors.append(
                    f"{decisions_rel}:{idx + 1}: {m_ud.group(1)} must be in upper UD section, not lower AT section"
                )
                continue
            m_at = RE_AT_ENTRY.match(line)
            if m_at:
                if cur_at_id is not None:
                    at_entries.append((cur_at_id, cur_at_line, "\n".join(cur_at_chunks)))
                cur_at_id = m_at.group(1)
                cur_at_line = idx + 1
                cur_at_chunks = [line]
            elif cur_at_id is not None and line.strip():
                cur_at_chunks.append(line)
        if cur_at_id is not None:
            at_entries.append((cur_at_id, cur_at_line, "\n".join(cur_at_chunks)))

    # Validate UD sequence.
    seen_ud: set[str] = set()
    for uid in ud_ids:
        if uid in seen_ud:
            errors.append(f"duplicate user decision entry: {uid}")
        seen_ud.add(uid)
    if len(seen_ud) < MIN_UD_COUNT:
        errors.append(f"expected at least {MIN_UD_COUNT} UD entries, found {len(seen_ud)}")
    for n in range(1, MIN_UD_COUNT + 1):
        expected_ud = f"UD-{n:02d}"
        if expected_ud not in seen_ud:
            errors.append(f"missing required user decision entry: {expected_ud}")

    # Validate AT sequence and extract bindings.
    seen_at: set[str] = set()
    bindings: list[ConstantBinding] = []
    for at_id, line_no, block in at_entries:
        if at_id in seen_at:
            errors.append(f"duplicate AI tradeoff entry: {at_id}")
        seen_at.add(at_id)
        entry_bytes = len(block.strip().encode("utf-8"))
        if entry_bytes > MAX_AT_ENTRY_BYTES:
            errors.append(
                f"{decisions_rel}:{line_no}: {at_id} size {entry_bytes} bytes "
                f"exceeds per-entry limit {MAX_AT_ENTRY_BYTES} bytes"
            )
        entry_bindings: list[ConstantBinding] = []
        for m in RE_BINDING.finditer(block):
            entry_bindings.append(
                ConstantBinding(
                    at_id=at_id,
                    rel_path=m.group("path").strip(),
                    name=m.group("name").strip(),
                    value=m.group("value").strip(),
                    line_no=line_no,
                )
            )
        if not entry_bindings and not RE_NO_CODE_CONST.search(block):
            errors.append(
                f"{decisions_rel}:{line_no}: {at_id} has no `path: Const = Value` binding and is not marked (无代码常量)"
            )
        bindings.extend(entry_bindings)

    if len(seen_at) < MIN_AT_COUNT:
        errors.append(f"expected at least {MIN_AT_COUNT} AT entries, found {len(seen_at)}")
    for n in range(1, MIN_AT_COUNT + 1):
        expected_at = f"AT-{n:02d}"
        if expected_at not in seen_at:
            errors.append(f"missing required AI tradeoff entry: {expected_at}")

    # Check source files and constant parity.
    go_cache: dict[Path, dict[str, list[str]]] = {}
    text_cache: dict[Path, str] = {}
    seen_binding_values: dict[tuple[str, str], str] = {}

    for b in bindings:
        norm_rel = b.rel_path.replace("\\", "/")
        parts = Path(norm_rel).parts
        if norm_rel.startswith("/") or ".." in parts:
            errors.append(f"{b.at_id}: forbidden path traversal in binding `{b.rel_path}`")
            continue
        target = (repo_resolved / norm_rel).resolve()
        try:
            target.relative_to(repo_resolved)
        except ValueError:
            errors.append(f"{b.at_id}: binding path escapes repo root: `{b.rel_path}`")
            continue
        if not target.is_file():
            errors.append(f"{b.at_id}: source file not found: `{b.rel_path}`")
            continue

        key = (norm_rel, b.name)
        if key in seen_binding_values and not values_equal(seen_binding_values[key], b.value):
            errors.append(
                f"{b.at_id}: conflicting bindings for `{norm_rel}: {b.name}` "
                f"({seen_binding_values[key]!r} vs {b.value!r})"
            )
        seen_binding_values[key] = b.value

        if target.suffix == ".go":
            if target not in go_cache:
                go_cache[target] = parse_go_top_level_decls(target.read_text(encoding="utf-8"))
            src_vals = go_cache[target].get(b.name, [])
        else:
            if target not in text_cache:
                text_cache[target] = target.read_text(encoding="utf-8")
            src_vals = find_generic_constant_values(text_cache[target], b.name)

        if not src_vals:
            errors.append(
                f"{b.at_id}: constant `{b.name}` not found as top-level declaration in `{norm_rel}`"
            )
            continue
        if len(src_vals) > 1:
            errors.append(
                f"{b.at_id}: ambiguous multiple declarations of `{b.name}` in `{norm_rel}`: {src_vals}"
            )
            continue
        if not values_equal(b.value, src_vals[0]):
            errors.append(
                f"{b.at_id}: constant drift in `{norm_rel}: {b.name}` "
                f"(DECISIONS.md has {b.value!r}, source has {src_vals[0]!r})"
            )

    return {
        "ok": len(errors) == 0,
        "ud": len(seen_ud),
        "at": len(seen_at),
        "bindings": len(bindings),
        "size_bytes": size_bytes,
        "max_bytes": MAX_DECISIONS_BYTES,
        "ud_section_bytes": ud_section_bytes,
        "max_ud_section_bytes": MAX_UD_SECTION_BYTES,
        "max_at_entry_bytes": MAX_AT_ENTRY_BYTES,
        "errors": errors,
    }


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        description="Verify docs/DECISIONS.md dual-column structure, size budget, and source constant bindings."
    )
    parser.add_argument(
        "--repo",
        default=str(Path(__file__).resolve().parents[1]),
        help="Repository root directory (default: parent of scripts/)",
    )
    parser.add_argument(
        "--decisions",
        default="docs/DECISIONS.md",
        help="Relative path to decisions ledger (default: docs/DECISIONS.md)",
    )
    parser.add_argument(
        "--json",
        action="store_true",
        help="Emit machine-readable JSON output",
    )
    args = parser.parse_args(argv)

    result = verify_repo(Path(args.repo), decisions_rel=args.decisions)
    if args.json:
        print(json.dumps(result, ensure_ascii=False, indent=2))
    elif result["ok"]:
        print(
            f"OK: ud={result['ud']} at={result['at']} "
            f"bindings={result['bindings']} ud_bytes={result['ud_section_bytes']}/{result['max_ud_section_bytes']}B "
            f"size={result['size_bytes']}/{result['max_bytes']}B"
        )
    else:
        for err in result["errors"]:
            print(f"ERROR: {err}", file=sys.stderr)
        print(
            f"FAILED: ud={result['ud']} at={result['at']} "
            f"bindings={result['bindings']} ud_bytes={result['ud_section_bytes']}/{result['max_ud_section_bytes']}B "
            f"size={result['size_bytes']}/{result['max_bytes']}B errors={len(result['errors'])}",
            file=sys.stderr,
        )
    return 0 if result["ok"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
