#!/usr/bin/env python3
# INVARIANT(§6.13)
"""CH-01: Cognitive Complexity unidirectional ratchet gate with remediation prescriptions.

Pure Python 3.10+ standard-library static gate scanning:
  - Go production source: cmd/**/*.go, internal/**/*.go, mobile/**/*.go (excluding *_test.go, vendor/, generated files)
  - JS/TS production source:
      internal/httpserver/static/ui/src/**/*.{js,mjs,cjs,ts}
      web/reader/host/**/*.{js,mjs,cjs,ts,tsx}
    (excluding *.test.*, *.spec.*, *.d.ts, node_modules/, dist/)

Supports:
  - Deterministic lexical stripping (strings, raw strings, template literals, regexes, comments)
  - SonarSource-style Cognitive Complexity scoring
  - Unidirectional shrink-only ratchet (scripts/complexity_ratchet.json)
  - Actionable remediation prescriptions (early-return, table-driven dispatch, narrow enum)
  - Unified CH-12 three-state Gate JSON (--json)
"""

from __future__ import annotations

import argparse
from dataclasses import dataclass
import json
import os
from pathlib import Path
import re
import sys
from typing import Any


TOOL_NAME = "verify-complexity-ratchet"
SCHEMA_VERSION = 1
DEFAULT_THRESHOLD = 25
DEFAULT_RATCHET_REL = "scripts/complexity_ratchet.json"

GO_SCAN_ROOTS = ("cmd", "internal", "mobile")
JS_SCAN_ROOTS = (
    "internal/httpserver/static/ui/src",
    "web/reader/host",
)
JS_EXTS = {".js", ".mjs", ".cjs", ".ts", ".tsx"}

EXCLUDED_DIRS = {".git", "vendor", "node_modules", "dist", "build", "__pycache__"}
GENERATED_GO_SUFFIXES = ("_generated.go", "_gen.go", ".pb.go")
GENERATED_GO_PREFIXES = ("zz_generated",)
RE_CODE_GENERATED = re.compile(r"//\s*Code generated\b.*\bDO NOT EDIT\.")


@dataclass(frozen=True)
class Token:
    kind: str  # IDENT, OP, PUNCT, STRING, NUMBER, REGEX
    text: str
    line: int


@dataclass
class ComplexityMetrics:
    score: int = 0
    max_nesting: int = 0
    branch_count: int = 0
    else_if_count: int = 0
    switch_count: int = 0
    case_count: int = 0
    bool_logic_ops: int = 0
    nested_closures: int = 0
    ternary_count: int = 0
    recursion: bool = False


@dataclass(frozen=True)
class FunctionScore:
    rel_path: str
    func_key: str
    func_name: str
    line: int
    language: str
    metrics: ComplexityMetrics

    @property
    def ratchet_key(self) -> str:
        return f"{self.rel_path}::{self.func_key}"


# ---------------------------------------------------------------------------
# Go Lexer, Function Extractor & Cognitive Complexity Calculator
# ---------------------------------------------------------------------------

GO_MULTI_OPS = (
    "...",
    "<<=",
    ">>=",
    "&^=",
    "&&",
    "||",
    "<-",
    ":=",
    "==",
    "!=",
    "<=",
    ">=",
    "<<",
    ">>",
    "&^",
    "+=",
    "-=",
    "*=",
    "/=",
    "%=",
    "&=",
    "|=",
    "^=",
    "++",
    "--",
)

GO_BOOL_RESET_KEYWORDS = {
    "if",
    "else",
    "for",
    "switch",
    "select",
    "case",
    "default",
    "return",
    "go",
    "defer",
    "range",
    "var",
    "const",
    "type",
    "func",
    "break",
    "continue",
    "goto",
    "fallthrough",
}

GO_BOOL_RESET_TOKENS = {
    ";",
    "{",
    "}",
    ",",
    ":",
    "=",
    ":=",
    "+=",
    "-=",
    "*=",
    "/=",
    "%=",
    "&=",
    "|=",
    "^=",
    "<<=",
    ">>=",
    "&^=",
    "<-",
}


def tokenize_go(src: str) -> list[Token]:
    tokens: list[Token] = []
    n = len(src)
    i = 0
    line = 1

    while i < n:
        ch = src[i]
        if ch == "\n":
            line += 1
            i += 1
            continue
        if ch in " \t\r\f\v":
            i += 1
            continue

        # Line comment
        if ch == "/" and i + 1 < n and src[i + 1] == "/":
            nl = src.find("\n", i + 2)
            if nl == -1:
                break
            i = nl
            continue

        # Block comment
        if ch == "/" and i + 1 < n and src[i + 1] == "*":
            end = src.find("*/", i + 2)
            if end == -1:
                line += src.count("\n", i + 2)
                break
            line += src.count("\n", i + 2, end)
            i = end + 2
            continue

        # Raw string literal
        if ch == "`":
            start_line = line
            end = src.find("`", i + 1)
            if end == -1:
                line += src.count("\n", i + 1)
                tokens.append(Token("STRING", '""', start_line))
                break
            line += src.count("\n", i + 1, end)
            tokens.append(Token("STRING", '""', start_line))
            i = end + 1
            continue

        # Interpreted string or rune literal
        if ch == '"' or ch == "'":
            start_line = line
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
            tokens.append(Token("STRING", '""', start_line))
            continue

        # Identifier
        if ch.isalpha() or ch == "_":
            j = i + 1
            while j < n and (src[j].isalnum() or src[j] == "_"):
                j += 1
            tokens.append(Token("IDENT", src[i:j], line))
            i = j
            continue

        # Number
        if ch.isdigit():
            j = i + 1
            while j < n and (src[j].isalnum() or src[j] in "._"):
                j += 1
            tokens.append(Token("NUMBER", src[i:j], line))
            i = j
            continue

        # Multi-character operators
        matched_op = None
        for op in GO_MULTI_OPS:
            if src.startswith(op, i):
                matched_op = op
                break
        if matched_op is not None:
            tokens.append(Token("OP", matched_op, line))
            i += len(matched_op)
            continue

        if ch in "{}()[];,:.":
            tokens.append(Token("PUNCT", ch, line))
        else:
            tokens.append(Token("OP", ch, line))
        i += 1

    return tokens


def _find_matching(tokens: list[Token], start_idx: int, open_tok: str, close_tok: str) -> int:
    depth = 0
    n = len(tokens)
    match_template_open = open_tok == "{"
    for i in range(start_idx, n):
        t = tokens[i].text
        if t == open_tok or (match_template_open and t == "${"):
            depth += 1
        elif t == close_tok:
            depth -= 1
            if depth == 0:
                return i
    return -1


def _parse_go_receiver(recv_tokens: list[Token]) -> tuple[str, str]:
    """Return (normalized_receiver_type, receiver_var_name)."""
    if not recv_tokens:
        return "", ""
    # Drop generic type parameters inside receiver e.g. (s *Store[T, U])
    base: list[Token] = []
    bracket_depth = 0
    for tok in recv_tokens:
        if tok.text == "[":
            bracket_depth += 1
            continue
        if tok.text == "]":
            bracket_depth = max(0, bracket_depth - 1)
            continue
        if bracket_depth == 0:
            base.append(tok)

    if not base:
        return "", ""

    recv_var = ""
    type_tokens = base
    if len(base) >= 2 and base[0].kind == "IDENT" and (base[1].text == "*" or base[1].kind == "IDENT"):
        recv_var = base[0].text
        type_tokens = base[1:]

    type_str = "".join(t.text for t in type_tokens)
    return type_str, recv_var


def _skip_go_return_signature(tokens: list[Token], idx: int) -> int:
    """Given idx right after Go parameter list ')', return index of body '{' or -1 if bodyless."""
    n = len(tokens)
    top_decl_keywords = {"func", "type", "var", "const", "import", "package"}
    i = idx
    while i < n:
        tok = tokens[i]
        if tok.text == "{":
            # Check if preceded by struct/interface
            if i > idx and tokens[i - 1].text in ("struct", "interface"):
                end_b = _find_matching(tokens, i, "{", "}")
                if end_b == -1:
                    return -1
                i = end_b + 1
                continue
            return i
        if tok.text == "(":
            end_p = _find_matching(tokens, i, "(", ")")
            if end_p == -1:
                return -1
            i = end_p + 1
            continue
        if tok.text == "[":
            end_br = _find_matching(tokens, i, "[", "]")
            if end_br == -1:
                return -1
            i = end_br + 1
            continue
        if tok.kind == "IDENT" and tok.text == "func":
            # Return type is a function type e.g. func(int) error
            if i + 1 < n and tokens[i + 1].text == "(":
                end_p = _find_matching(tokens, i + 1, "(", ")")
                if end_p == -1:
                    return -1
                i = end_p + 1
                continue
            return -1
        if tok.kind == "IDENT" and tok.text in top_decl_keywords:
            # Hit next top-level declaration before body '{'
            return -1
        if tok.text == ";":
            return -1
        i += 1
    return -1


GO_HEADER_CONT_TOKENS = {
    "{",
    ".",
    "[",
    "(",
    ",",
    "&&",
    "||",
    "==",
    "!=",
    "<",
    "<=",
    ">",
    ">=",
    "+",
    "-",
    "*",
    "/",
    "%",
    "&",
    "|",
    "^",
    "&^",
    "<<",
    ">>",
    "<-",
    ":",
}

GO_STMT_START_KEYWORDS = {
    "if",
    "for",
    "switch",
    "select",
    "return",
    "var",
    "const",
    "type",
    "go",
    "defer",
    "break",
    "continue",
    "goto",
    "fallthrough",
    "case",
    "default",
}

GO_ASI_TRIGGER_TOKENS = {")", "]", "}", "++", "--", "break", "continue", "fallthrough", "return"}


def _triggers_go_asi(tok: Token) -> bool:
    if tok.kind in ("IDENT", "NUMBER", "STRING"):
        return True
    return tok.text in GO_ASI_TRIGGER_TOKENS


def _is_go_header_non_body_brace(body_tokens: list[Token], brace_idx: int) -> bool:
    """Return True if '{' at brace_idx inside a Go if/for/switch header is a type body or composite literal, not the control-flow body."""
    n = len(body_tokens)
    if (
        brace_idx > 0
        and body_tokens[brace_idx - 1].kind == "IDENT"
        and body_tokens[brace_idx - 1].text in ("struct", "interface")
    ):
        return True
    close_idx = _find_matching(body_tokens, brace_idx, "{", "}")
    if close_idx == -1 or close_idx + 1 >= n:
        return False
    close_line = body_tokens[close_idx].line
    nxt = body_tokens[close_idx + 1]
    if nxt.line != close_line:
        return False
    if nxt.text in GO_HEADER_CONT_TOKENS:
        return True
    if nxt.text == ";":
        # Distinguish `if x := T{...}; cond {` / `for x := T{...}; cond; post {` from `if cond { body }; nextStmt`.
        pd = 0
        bd = 0
        semi_count = 1
        k = close_idx + 2
        while k < n:
            tk = body_tokens[k]
            prev_tk = body_tokens[k - 1]
            if pd == 0 and bd == 0 and k > close_idx + 2 and tk.line > prev_tk.line and _triggers_go_asi(prev_tk):
                return False
            t = tk.text
            if t == "(":
                pd += 1
            elif t == ")":
                if pd == 0:
                    return False
                pd -= 1
            elif t == "[":
                bd += 1
            elif t == "]":
                if bd == 0:
                    return False
                bd -= 1
            elif pd == 0 and bd == 0:
                if t == "}":
                    return False
                if t == ";":
                    semi_count += 1
                    if semi_count > 2:
                        return False
                elif t == ":=":
                    return False
                elif t == "=" and semi_count < 2:
                    return False
                elif tk.kind == "IDENT" and t in GO_STMT_START_KEYWORDS:
                    return False
                elif t == "{":
                    if _is_go_header_non_body_brace(body_tokens, k):
                        sub_close = _find_matching(body_tokens, k, "{", "}")
                        if sub_close == -1:
                            return False
                        k = sub_close + 1
                        continue
                    return True
            k += 1
    return False


def _compute_go_body_complexity(
    body_tokens: list[Token],
    func_name: str,
    recv_var: str,
) -> ComplexityMetrics:
    metrics = ComplexityMetrics()
    n = len(body_tokens)

    # Brace stack entries: (nesting_increment,)
    brace_stack: list[int] = []
    nesting = 0
    paren_depth = 0
    bracket_depth = 0

    # Pending control block awaiting its '{' at matching (paren_depth, bracket_depth, brace_depth):
    # kind is "header" (if/else if/for/switch: skip composite literals & struct/interface types)
    # or "body_only" (else/select/closure: next matching '{' is unconditionally the block body).
    pending_nest_targets: list[tuple[int, int, int, int, str]] = []

    # Boolean operator stack indexed by paren depth
    bool_op_stack: list[str | None] = [None]

    i = 0
    while i < n:
        tok = body_tokens[i]
        text = tok.text
        kind = tok.kind

        if kind == "PUNCT":
            if text == "(":
                paren_depth += 1
                bool_op_stack.append(None)
            elif text == ")":
                paren_depth = max(0, paren_depth - 1)
                if len(bool_op_stack) > 1:
                    bool_op_stack.pop()
            elif text == "[":
                bracket_depth += 1
                bool_op_stack[-1] = None
            elif text == "]":
                bracket_depth = max(0, bracket_depth - 1)
            elif text == "{":
                inc = 0
                cur_brace_depth = len(brace_stack)
                if (
                    pending_nest_targets
                    and pending_nest_targets[-1][0] == paren_depth
                    and pending_nest_targets[-1][1] == bracket_depth
                    and pending_nest_targets[-1][2] == cur_brace_depth
                ):
                    _, _, _, target_inc, target_kind = pending_nest_targets[-1]
                    if target_kind == "body_only" or not _is_go_header_non_body_brace(body_tokens, i):
                        pending_nest_targets.pop()
                        inc = target_inc
                brace_stack.append(inc)
                nesting += inc
                if nesting > metrics.max_nesting:
                    metrics.max_nesting = nesting
                bool_op_stack[-1] = None
            elif text == "}":
                if brace_stack:
                    inc = brace_stack.pop()
                    nesting = max(0, nesting - inc)
                bool_op_stack[-1] = None
            elif text in (";", ",", ":"):
                bool_op_stack[-1] = None
            i += 1
            continue

        if kind == "OP":
            if text in ("&&", "||"):
                if bool_op_stack[-1] != text:
                    metrics.score += 1
                    metrics.bool_logic_ops += 1
                    bool_op_stack[-1] = text
            elif text in GO_BOOL_RESET_TOKENS:
                bool_op_stack[-1] = None
            i += 1
            continue

        if kind == "IDENT":
            if text in GO_BOOL_RESET_KEYWORDS:
                bool_op_stack[-1] = None

            if text == "else":
                if i + 1 < n and body_tokens[i + 1].kind == "IDENT" and body_tokens[i + 1].text == "if":
                    # Hybrid increment: +1 (no nesting penalty), body increases nesting by +1
                    metrics.score += 1
                    metrics.branch_count += 1
                    metrics.else_if_count += 1
                    pending_nest_targets.append((paren_depth, bracket_depth, len(brace_stack), 1, "header"))
                    i += 2
                    continue
                metrics.score += 1
                metrics.branch_count += 1
                pending_nest_targets.append((paren_depth, bracket_depth, len(brace_stack), 1, "body_only"))
                i += 1
                continue

            if text == "if":
                metrics.score += 1 + nesting
                metrics.branch_count += 1
                pending_nest_targets.append((paren_depth, bracket_depth, len(brace_stack), 1, "header"))
                i += 1
                continue

            if text == "for":
                metrics.score += 1 + nesting
                metrics.branch_count += 1
                pending_nest_targets.append((paren_depth, bracket_depth, len(brace_stack), 1, "header"))
                i += 1
                continue

            if text in ("switch", "select"):
                metrics.score += 1 + nesting
                metrics.switch_count += 1
                target_kind = "body_only" if text == "select" else "header"
                pending_nest_targets.append((paren_depth, bracket_depth, len(brace_stack), 1, target_kind))
                i += 1
                continue

            if text == "case":
                metrics.case_count += 1
                i += 1
                continue

            if text == "goto":
                metrics.score += 1
                i += 1
                continue

            if text in ("break", "continue"):
                if (
                    i + 1 < n
                    and body_tokens[i + 1].kind == "IDENT"
                    and body_tokens[i + 1].line == tok.line
                ):
                    metrics.score += 1
                i += 1
                continue

            if text == "func":
                # Nested closure literal `func(...) ... {` raises nesting without structural +1.
                # Distinguish from function types like `var f func(int) error` or `[]func(){...}`.
                prev_text = body_tokens[i - 1].text if i > 0 else ""
                if prev_text not in ("]", "chan") and i + 1 < n and body_tokens[i + 1].text == "(":
                    end_p = _find_matching(body_tokens, i + 1, "(", ")")
                    if end_p != -1:
                        body_open = _find_go_closure_brace(body_tokens, end_p + 1)
                        if body_open != -1:
                            metrics.nested_closures += 1
                            pending_nest_targets.append((paren_depth, bracket_depth, len(brace_stack), 1, "body_only"))
                            # Jump directly to closure body '{' so signature tokens aren't misparsed
                            i = body_open
                            continue
                i += 1
                continue

            # Direct recursion check
            if func_name and func_name not in ("init", "_") and text == func_name and not metrics.recursion:
                next_idx = i + 1
                # Skip optional generic instantiation foo[T](...)
                if next_idx < n and body_tokens[next_idx].text == "[":
                    end_br = _find_matching(body_tokens, next_idx, "[", "]")
                    if end_br != -1:
                        next_idx = end_br + 1
                if next_idx < n and body_tokens[next_idx].text == "(":
                    prev_is_dot = i > 0 and body_tokens[i - 1].text == "."
                    if not prev_is_dot and not recv_var:
                        metrics.recursion = True
                        metrics.score += 1
                    elif (
                        prev_is_dot
                        and recv_var
                        and i >= 2
                        and body_tokens[i - 2].kind == "IDENT"
                        and body_tokens[i - 2].text == recv_var
                    ):
                        metrics.recursion = True
                        metrics.score += 1

        i += 1

    return metrics


def _find_go_closure_brace(tokens: list[Token], idx: int) -> int:
    """After `func(...)`, return index of closure body '{' if this is a closure literal, else -1."""
    n = len(tokens)
    i = idx
    while i < n:
        tok = tokens[i]
        t = tok.text
        if t == "{":
            if i > idx and tokens[i - 1].text in ("struct", "interface"):
                end_b = _find_matching(tokens, i, "{", "}")
                if end_b == -1:
                    return -1
                i = end_b + 1
                continue
            return i
        if t == "(":
            end_p = _find_matching(tokens, i, "(", ")")
            if end_p == -1:
                return -1
            i = end_p + 1
            continue
        if t == "[":
            end_br = _find_matching(tokens, i, "[", "]")
            if end_br == -1:
                return -1
            i = end_br + 1
            continue
        if t in (";", ",", ")", "]", "}", "=", ":="):
            return -1
        if tok.kind == "IDENT" and t in (
            "if",
            "for",
            "switch",
            "select",
            "return",
            "case",
            "default",
            "var",
            "const",
            "type",
            "defer",
            "go",
            "break",
            "continue",
            "goto",
        ):
            return -1
        i += 1
    return -1


def analyze_go_file(rel_path: str, src: str) -> list[FunctionScore]:
    tokens = tokenize_go(src)
    n = len(tokens)
    results: list[FunctionScore] = []
    seen_keys: dict[str, int] = {}

    brace_depth = 0
    i = 0
    while i < n:
        tok = tokens[i]
        if tok.text == "{":
            brace_depth += 1
            i += 1
            continue
        if tok.text == "}":
            brace_depth = max(0, brace_depth - 1)
            i += 1
            continue

        if brace_depth == 0 and tok.kind == "IDENT" and tok.text == "func":
            start_line = tok.line
            j = i + 1
            recv_type = ""
            recv_var = ""
            if j < n and tokens[j].text == "(":
                end_recv = _find_matching(tokens, j, "(", ")")
                if end_recv == -1:
                    i += 1
                    continue
                recv_type, recv_var = _parse_go_receiver(tokens[j + 1 : end_recv])
                j = end_recv + 1

            if j >= n or tokens[j].kind != "IDENT":
                i += 1
                continue
            func_name = tokens[j].text
            j += 1

            # Optional generic type parameters on function name: func Foo[T any](...)
            if j < n and tokens[j].text == "[":
                end_gen = _find_matching(tokens, j, "[", "]")
                if end_gen == -1:
                    i += 1
                    continue
                j = end_gen + 1

            if j >= n or tokens[j].text != "(":
                i += 1
                continue
            end_params = _find_matching(tokens, j, "(", ")")
            if end_params == -1:
                i += 1
                continue

            body_open = _skip_go_return_signature(tokens, end_params + 1)
            if body_open == -1:
                i = end_params + 1
                continue

            body_close = _find_matching(tokens, body_open, "{", "}")
            if body_close == -1:
                break

            base_key = f"({recv_type}).{func_name}" if recv_type else func_name
            count = seen_keys.get(base_key, 0) + 1
            seen_keys[base_key] = count
            func_key = base_key if count == 1 else f"{base_key}#{count}"

            metrics = _compute_go_body_complexity(
                tokens[body_open + 1 : body_close],
                func_name=func_name,
                recv_var=recv_var,
            )
            results.append(
                FunctionScore(
                    rel_path=rel_path,
                    func_key=func_key,
                    func_name=func_name,
                    line=start_line,
                    language="go",
                    metrics=metrics,
                )
            )
            i = body_close + 1
            continue

        i += 1

    return results


# ---------------------------------------------------------------------------
# JS / TS / TSX Lexer, Function Extractor & Cognitive Complexity Calculator
# ---------------------------------------------------------------------------

JS_MULTI_OPS = (
    ">>>=",
    "===",
    "!==",
    ">>>",
    "<<=",
    ">>=",
    "**=",
    "&&=",
    "||=",
    "??=",
    "...",
    "&&",
    "||",
    "??",
    "?.",
    "=>",
    "==",
    "!=",
    "<=",
    ">=",
    "<<",
    ">>",
    "**",
    "++",
    "--",
    "+=",
    "-=",
    "*=",
    "/=",
    "%=",
    "&=",
    "|=",
    "^=",
)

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

JS_CONTROL_KEYWORDS = {
    "if",
    "else",
    "for",
    "while",
    "do",
    "switch",
    "case",
    "default",
    "try",
    "catch",
    "finally",
    "return",
    "throw",
    "break",
    "continue",
    "const",
    "let",
    "var",
    "function",
    "class",
    "import",
    "export",
    "new",
    "delete",
    "typeof",
    "void",
    "in",
    "of",
    "yield",
    "await",
}

JS_STMT_START_KEYWORDS = {
    "if",
    "for",
    "while",
    "do",
    "switch",
    "try",
    "return",
    "throw",
    "break",
    "continue",
    "const",
    "let",
    "var",
    "function",
    "class",
}

JS_BOOL_RESET_TOKENS = {
    ";",
    "{",
    "}",
    ",",
    ":",
    "=",
    "+=",
    "-=",
    "*=",
    "/=",
    "%=",
    "&&=",
    "||=",
    "??=",
    "=>",
    "?",
    "${",
}

JS_CLASS_MODIFIERS = {
    "public",
    "private",
    "protected",
    "static",
    "readonly",
    "override",
    "declare",
    "abstract",
    "async",
    "get",
    "set",
}

JS_REACT_HOC_WRAPPERS = {"memo", "forwardRef"}


def _try_scan_js_regex(src: str, start: int) -> int:
    """If src[start] == '/' begins a valid single-line regex literal, return end index, else -1."""
    n = len(src)
    i = start + 1
    in_class = False
    while i < n:
        c = src[i]
        if c == "\n" or c == "\r":
            return -1
        if c == "\\":
            if i + 1 >= n or src[i + 1] in "\n\r":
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


def tokenize_js(src: str) -> list[Token]:
    tokens: list[Token] = []
    n = len(src)
    i = 0
    line = 1
    brace_depth = 0
    template_stack: list[int] = []
    regex_allowed = True
    prev_was_dot = False
    pending_control_paren = False
    pending_for_keyword = False
    paren_stack: list[bool] = []

    def scan_template_chunk(pos: int, cur_line: int) -> tuple[int, int, bool]:
        """Scan template literal characters until closing '`' or '${'. Returns (new_pos, new_line, hit_expr)."""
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

        # Line comment
        if ch == "/" and i + 1 < n and src[i + 1] == "/":
            nl = src.find("\n", i + 2)
            if nl == -1:
                break
            i = nl
            continue

        # Block comment
        if ch == "/" and i + 1 < n and src[i + 1] == "*":
            end = src.find("*/", i + 2)
            if end == -1:
                line += src.count("\n", i + 2)
                break
            line += src.count("\n", i + 2, end)
            i = end + 2
            continue

        # Template literal start
        if ch == "`":
            start_line = line
            i, line, hit_expr = scan_template_chunk(i + 1, line)
            tokens.append(Token("STRING", '""', start_line))
            if hit_expr:
                template_stack.append(brace_depth)
                brace_depth += 1
                tokens.append(Token("PUNCT", "${", line))
                regex_allowed = True
            else:
                regex_allowed = False
            prev_was_dot = False
            pending_control_paren = False
            pending_for_keyword = False
            continue

        # Quoted strings (single-line in JS/TS; stop on unescaped newline to stay immune to JSX text apostrophes)
        if ch == '"' or ch == "'":
            start_line = line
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
                    # Unclosed string on newline (e.g. JSX text apostrophe); do not swallow code.
                    break
                i += 1
            tokens.append(Token("STRING", '""', start_line))
            regex_allowed = False
            prev_was_dot = False
            pending_control_paren = False
            pending_for_keyword = False
            continue

        # Regex literal
        if ch == "/" and regex_allowed:
            end_re = _try_scan_js_regex(src, i)
            if end_re != -1:
                tokens.append(Token("REGEX", "//", line))
                i = end_re
                regex_allowed = False
                prev_was_dot = False
                pending_control_paren = False
                pending_for_keyword = False
                continue

        # Identifier (including $ and #private)
        if ch.isalpha() or ch in "_$":
            j = i + 1
            while j < n and (src[j].isalnum() or src[j] in "_$"):
                j += 1
            word = src[i:j]
            tokens.append(Token("IDENT", word, line))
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

        # Number
        if ch.isdigit():
            j = i + 1
            while j < n and (src[j].isalnum() or src[j] in "._"):
                j += 1
            tokens.append(Token("NUMBER", src[i:j], line))
            regex_allowed = False
            prev_was_dot = False
            pending_control_paren = False
            pending_for_keyword = False
            i = j
            continue

        # Multi-character operators
        matched_op = None
        for op in JS_MULTI_OPS:
            if src.startswith(op, i):
                matched_op = op
                break
        if matched_op is not None:
            tokens.append(Token("OP", matched_op, line))
            if matched_op == "?.":
                regex_allowed = False
                prev_was_dot = True
            elif matched_op in ("++", "--"):
                regex_allowed = False
                prev_was_dot = False
            else:
                regex_allowed = True
                prev_was_dot = False
            pending_control_paren = False
            pending_for_keyword = False
            i += len(matched_op)
            continue

        # Braces with template expression tracking
        if ch == "{":
            brace_depth += 1
            tokens.append(Token("PUNCT", "{", line))
            regex_allowed = True
            prev_was_dot = False
            pending_control_paren = False
            pending_for_keyword = False
            i += 1
            continue
        if ch == "}":
            brace_depth = max(0, brace_depth - 1)
            tokens.append(Token("PUNCT", "}", line))
            i += 1
            if template_stack and brace_depth == template_stack[-1]:
                template_stack.pop()
                chunk_line = line
                i, line, hit_expr = scan_template_chunk(i, line)
                tokens.append(Token("STRING", '""', chunk_line))
                if hit_expr:
                    template_stack.append(brace_depth)
                    brace_depth += 1
                    tokens.append(Token("PUNCT", "${", line))
                    regex_allowed = True
                else:
                    regex_allowed = False
            else:
                regex_allowed = True
            prev_was_dot = False
            pending_control_paren = False
            pending_for_keyword = False
            continue

        if ch in "()[];,:.?":
            tokens.append(Token("PUNCT", ch, line))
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
            else:
                regex_allowed = True
                prev_was_dot = False
        else:
            tokens.append(Token("OP", ch, line))
            regex_allowed = ch in "=!+-*/%<>&|^~"
            prev_was_dot = False
        pending_control_paren = False
        pending_for_keyword = False
        i += 1

    return tokens


def _find_matching_angle(tokens: list[Token], start_idx: int) -> int:
    """Match TypeScript generic `<...>` starting at start_idx, returning closing '>' index or -1."""
    if start_idx >= len(tokens) or tokens[start_idx].text != "<":
        return -1
    depth = 0
    paren = 0
    brace = 0
    bracket = 0
    n = len(tokens)
    for i in range(start_idx, n):
        t = tokens[i].text
        if t == "(":
            paren += 1
        elif t == ")":
            paren -= 1
            if paren < 0:
                return -1
        elif t == "{" or t == "${":
            brace += 1
        elif t == "}":
            brace -= 1
            if brace < 0:
                return -1
        elif t == "[":
            bracket += 1
        elif t == "]":
            bracket -= 1
            if bracket < 0:
                return -1
        elif t == ";" and brace == 0:
            return -1
        elif paren == 0 and brace == 0 and bracket == 0:
            if t == "<":
                depth += 1
            elif t == ">":
                depth -= 1
                if depth == 0:
                    return i
            elif t == ">>":
                depth -= 2
                if depth <= 0:
                    return i
            elif t == ">>>":
                depth -= 3
                if depth <= 0:
                    return i
    return -1


def _skip_ts_type_until(tokens: list[Token], idx: int, stop_tokens: set[str]) -> int:
    """Skip a TypeScript type annotation starting after ':' until a token in stop_tokens at top level."""
    n = len(tokens)
    i = idx
    expect_term = True
    while i < n:
        tok = tokens[i]
        t = tok.text

        if not expect_term and t in stop_tokens:
            return i

        if t == "(":
            end_p = _find_matching(tokens, i, "(", ")")
            if end_p == -1:
                return -1
            i = end_p + 1
            expect_term = False
            continue
        if t == "[":
            end_br = _find_matching(tokens, i, "[", "]")
            if end_br == -1:
                return -1
            i = end_br + 1
            expect_term = False
            continue
        if t == "{":
            if not expect_term and "{" in stop_tokens:
                return i
            end_b = _find_matching(tokens, i, "{", "}")
            if end_b == -1:
                return -1
            i = end_b + 1
            expect_term = False
            continue
        if t == "<":
            end_a = _find_matching_angle(tokens, i)
            if end_a == -1:
                return -1
            i = end_a + 1
            expect_term = False
            continue

        if t in ("|", "&", "=>", "?", ":", "."):
            if t == "=>" and "=>" in stop_tokens and not expect_term:
                return i
            expect_term = True
            i += 1
            continue

        if tok.kind == "IDENT" and t in ("extends", "is", "asserts", "keyof", "typeof", "readonly", "infer", "unique"):
            expect_term = True
            i += 1
            continue

        if t == ";":
            return i if ";" in stop_tokens else -1

        expect_term = False
        i += 1

    return -1


def _find_js_function_body(tokens: list[Token], after_params_idx: int) -> int:
    """Given index right after parameter list ')', return body '{' index or -1."""
    n = len(tokens)
    if after_params_idx >= n:
        return -1
    t = tokens[after_params_idx].text
    if t == "{":
        return after_params_idx
    if t == ":":
        res = _skip_ts_type_until(tokens, after_params_idx + 1, {"{", ";"})
        if res != -1 and tokens[res].text == "{":
            return res
    return -1


def _find_js_arrow_body(tokens: list[Token], start_idx: int) -> tuple[int, int]:
    """Check if tokens[start_idx:] starts an arrow function with block body `{ ... }`.

    Returns (body_open_idx, body_close_idx) or (-1, -1).
    """
    n = len(tokens)
    i = start_idx
    if i < n and tokens[i].kind == "IDENT" and tokens[i].text == "async":
        i += 1
    if i < n and tokens[i].text == "<":
        end_a = _find_matching_angle(tokens, i)
        if end_a == -1:
            return -1, -1
        i = end_a + 1

    if i < n and tokens[i].text == "(":
        end_p = _find_matching(tokens, i, "(", ")")
        if end_p == -1:
            return -1, -1
        j = end_p + 1
        if j < n and tokens[j].text == ":":
            j = _skip_ts_type_until(tokens, j + 1, {"=>", ";"})
            if j == -1:
                return -1, -1
        if j < n and tokens[j].text == "=>" and j + 1 < n and tokens[j + 1].text == "{":
            body_open = j + 1
            body_close = _find_matching(tokens, body_open, "{", "}")
            if body_close != -1:
                return body_open, body_close
        return -1, -1

    if i < n and tokens[i].kind == "IDENT" and tokens[i].text not in JS_CONTROL_KEYWORDS:
        if i + 1 < n and tokens[i + 1].text == "=>" and i + 2 < n and tokens[i + 2].text == "{":
            body_open = i + 2
            body_close = _find_matching(tokens, body_open, "{", "}")
            if body_close != -1:
                return body_open, body_close

    return -1, -1


def _find_js_func_expr_body(tokens: list[Token], start_idx: int) -> tuple[int, int]:
    """Check if tokens[start_idx:] starts `[async] function [*] [name] [<T>] (...) [: Ret] { ... }`."""
    n = len(tokens)
    i = start_idx
    if i < n and tokens[i].kind == "IDENT" and tokens[i].text == "async":
        i += 1
    if i >= n or tokens[i].kind != "IDENT" or tokens[i].text != "function":
        return -1, -1
    i += 1
    if i < n and tokens[i].text == "*":
        i += 1
    if i < n and tokens[i].kind == "IDENT":
        i += 1
    if i < n and tokens[i].text == "<":
        end_a = _find_matching_angle(tokens, i)
        if end_a == -1:
            return -1, -1
        i = end_a + 1
    if i >= n or tokens[i].text != "(":
        return -1, -1
    end_p = _find_matching(tokens, i, "(", ")")
    if end_p == -1:
        return -1, -1
    body_open = _find_js_function_body(tokens, end_p + 1)
    if body_open == -1:
        return -1, -1
    body_close = _find_matching(tokens, body_open, "{", "}")
    if body_close == -1:
        return -1, -1
    return body_open, body_close


def _is_js_ternary_question(tokens: list[Token], idx: int) -> bool:
    """Distinguish ternary `?` from TypeScript optional parameter/property `?:`, `?,`, `?)`, `?=`."""
    if idx + 1 >= len(tokens):
        return False
    nxt = tokens[idx + 1].text
    if nxt in (":", ",", ")", "=", ";", "}"):
        return False
    return True


def _compute_js_body_complexity(
    body_tokens: list[Token],
    func_name: str,
    is_method: bool,
) -> ComplexityMetrics:
    metrics = ComplexityMetrics()
    n = len(body_tokens)

    # Brace stack entries: (nest_inc, is_do_block)
    brace_stack: list[tuple[int, bool]] = []
    # Single-statement braceless control blocks: [paren_depth, brace_depth, seen_stmt_token]
    single_stmt_stack: list[list[Any]] = []
    # Ternary nesting stack: (paren_depth, brace_depth)
    ternary_stack: list[tuple[int, int]] = []

    nesting = 0
    paren_depth = 0
    brace_depth = 0
    last_closed_was_do = False

    # Pending braced control block: (paren_depth, nest_inc, is_do_block)
    pending_brace: list[tuple[int, int, bool]] = []
    # Pending header-based control keyword awaiting end of `(...)`: (paren_depth_before, kw_kind)
    pending_header: list[tuple[int, str]] = []

    bool_op_stack: list[str | None] = [None]

    def current_nesting() -> int:
        return nesting + len(single_stmt_stack) + len(ternary_stack)

    def pop_single_stmts_on_boundary(cur_line: int, prev_line: int, is_semicolon: bool, tok_text: str) -> None:
        while single_stmt_stack:
            p_d, b_d, seen = single_stmt_stack[-1]
            if p_d != paren_depth or b_d != brace_depth:
                break
            if not seen:
                break
            if is_semicolon:
                single_stmt_stack.pop()
                continue
            if cur_line > prev_line and tok_text in JS_STMT_START_KEYWORDS:
                single_stmt_stack.pop()
                continue
            break

    def mark_single_stmt_seen() -> None:
        for frame in single_stmt_stack:
            if frame[0] == paren_depth and frame[1] == brace_depth:
                frame[2] = True

    i = 0
    while i < n:
        tok = body_tokens[i]
        text = tok.text
        kind = tok.kind
        prev_line = body_tokens[i - 1].line if i > 0 else tok.line

        if single_stmt_stack and text not in (";", "}", ")"):
            pop_single_stmts_on_boundary(tok.line, prev_line, False, text)

        if text != "while":
            last_closed_was_do = False

        if kind == "PUNCT":
            if text == "(":
                mark_single_stmt_seen()
                paren_depth += 1
                bool_op_stack.append(None)
                i += 1
                continue
            if text == ")":
                paren_depth = max(0, paren_depth - 1)
                if len(bool_op_stack) > 1:
                    bool_op_stack.pop()
                if pending_header and pending_header[-1][0] == paren_depth:
                    _, kw_kind = pending_header.pop()
                    if kw_kind in ("if", "for", "while", "catch"):
                        if i + 1 < n and body_tokens[i + 1].text == "{":
                            pending_brace.append((paren_depth, 1, False))
                        elif kw_kind != "catch":
                            single_stmt_stack.append([paren_depth, brace_depth, False])
                    elif kw_kind == "switch":
                        if i + 1 < n and body_tokens[i + 1].text == "{":
                            pending_brace.append((paren_depth, 1, False))
                i += 1
                continue
            if text == "{" or text == "${":
                inc = 0
                is_do = False
                if text == "{" and pending_brace and pending_brace[-1][0] == paren_depth:
                    _, inc, is_do = pending_brace.pop()
                brace_depth += 1
                brace_stack.append((inc, is_do))
                nesting += inc
                if current_nesting() > metrics.max_nesting:
                    metrics.max_nesting = current_nesting()
                bool_op_stack[-1] = None
                i += 1
                continue
            if text == "}":
                # Pop any single_stmt_stack frames belonging to inner brace_depth
                while single_stmt_stack and single_stmt_stack[-1][1] >= brace_depth:
                    single_stmt_stack.pop()
                while ternary_stack and ternary_stack[-1][1] >= brace_depth:
                    ternary_stack.pop()
                brace_depth = max(0, brace_depth - 1)
                if brace_stack:
                    inc, is_do = brace_stack.pop()
                    nesting = max(0, nesting - inc)
                    last_closed_was_do = is_do
                bool_op_stack[-1] = None
                # Closing a block also terminates enclosing single-stmt if/else/for/while
                pop_single_stmts_on_boundary(tok.line, prev_line, True, text)
                i += 1
                continue
            if text == ";":
                bool_op_stack[-1] = None
                pop_single_stmts_on_boundary(tok.line, prev_line, True, text)
                while ternary_stack and ternary_stack[-1][0] >= paren_depth and ternary_stack[-1][1] >= brace_depth:
                    ternary_stack.pop()
                i += 1
                continue
            if text == "?":
                mark_single_stmt_seen()
                if _is_js_ternary_question(body_tokens, i):
                    eff = current_nesting()
                    metrics.score += 1 + eff
                    metrics.ternary_count += 1
                    ternary_stack.append((paren_depth, brace_depth))
                    if current_nesting() > metrics.max_nesting:
                        metrics.max_nesting = current_nesting()
                bool_op_stack[-1] = None
                i += 1
                continue
            if text == ":":
                if ternary_stack and ternary_stack[-1] == (paren_depth, brace_depth):
                    ternary_stack.pop()
                bool_op_stack[-1] = None
                i += 1
                continue
            if text == ",":
                bool_op_stack[-1] = None
                i += 1
                continue

            mark_single_stmt_seen()
            i += 1
            continue

        if kind == "OP":
            mark_single_stmt_seen()
            if text in ("&&", "||"):
                if bool_op_stack[-1] != text:
                    metrics.score += 1
                    metrics.bool_logic_ops += 1
                    bool_op_stack[-1] = text
            elif text == "=>":
                bool_op_stack[-1] = None
                if i + 1 < n and body_tokens[i + 1].text == "{":
                    metrics.nested_closures += 1
                    pending_brace.append((paren_depth, 1, False))
            elif text in JS_BOOL_RESET_TOKENS:
                bool_op_stack[-1] = None
            i += 1
            continue

        if kind == "IDENT":
            prev_tok = body_tokens[i - 1] if i > 0 else None
            nxt_tok = body_tokens[i + 1] if i + 1 < n else None
            is_member_access = prev_tok is not None and prev_tok.text in (".", "?.")
            in_ternary_branch = bool(ternary_stack and ternary_stack[-1] == (paren_depth, brace_depth))
            is_object_key = (
                nxt_tok is not None
                and nxt_tok.text == ":"
                and not in_ternary_branch
                and text not in ("default", "case")
            )
            if is_member_access or is_object_key:
                mark_single_stmt_seen()
                if (
                    is_member_access
                    and func_name
                    and text == func_name
                    and not metrics.recursion
                    and is_method
                    and prev_tok is not None
                    and prev_tok.text == "."
                    and i >= 2
                    and body_tokens[i - 2].text == "this"
                    and nxt_tok is not None
                    and nxt_tok.text == "("
                ):
                    metrics.recursion = True
                    metrics.score += 1
                i += 1
                continue

            if text in JS_CONTROL_KEYWORDS:
                bool_op_stack[-1] = None

            if text == "else":
                # Terminate preceding single-stmt `if` before attaching `else`
                if single_stmt_stack and single_stmt_stack[-1][0] == paren_depth and single_stmt_stack[-1][1] == brace_depth:
                    single_stmt_stack.pop()
                if i + 1 < n and body_tokens[i + 1].kind == "IDENT" and body_tokens[i + 1].text == "if":
                    metrics.score += 1
                    metrics.branch_count += 1
                    metrics.else_if_count += 1
                    if i + 2 < n and body_tokens[i + 2].text == "(":
                        pending_header.append((paren_depth, "if"))
                    i += 2
                    continue
                metrics.score += 1
                metrics.branch_count += 1
                if i + 1 < n and body_tokens[i + 1].text == "{":
                    pending_brace.append((paren_depth, 1, False))
                else:
                    single_stmt_stack.append([paren_depth, brace_depth, False])
                i += 1
                continue

            mark_single_stmt_seen()

            if text == "if":
                eff = current_nesting()
                metrics.score += 1 + eff
                metrics.branch_count += 1
                if i + 1 < n and body_tokens[i + 1].text == "(":
                    pending_header.append((paren_depth, "if"))
                i += 1
                continue

            if text == "for":
                eff = current_nesting()
                metrics.score += 1 + eff
                metrics.branch_count += 1
                # Handle `for await (`
                j = i + 1
                if j < n and body_tokens[j].kind == "IDENT" and body_tokens[j].text == "await":
                    j += 1
                if j < n and body_tokens[j].text == "(":
                    pending_header.append((paren_depth, "for"))
                    i = j
                    continue
                i += 1
                continue

            if text == "while":
                if last_closed_was_do:
                    last_closed_was_do = False
                    i += 1
                    continue
                eff = current_nesting()
                metrics.score += 1 + eff
                metrics.branch_count += 1
                if i + 1 < n and body_tokens[i + 1].text == "(":
                    pending_header.append((paren_depth, "while"))
                i += 1
                continue

            if text == "do":
                eff = current_nesting()
                metrics.score += 1 + eff
                metrics.branch_count += 1
                if i + 1 < n and body_tokens[i + 1].text == "{":
                    pending_brace.append((paren_depth, 1, True))
                i += 1
                continue

            if text == "switch":
                eff = current_nesting()
                metrics.score += 1 + eff
                metrics.switch_count += 1
                if i + 1 < n and body_tokens[i + 1].text == "(":
                    pending_header.append((paren_depth, "switch"))
                i += 1
                continue

            if text == "case":
                metrics.case_count += 1
                i += 1
                continue

            if text == "catch":
                eff = current_nesting()
                metrics.score += 1 + eff
                metrics.branch_count += 1
                if i + 1 < n and body_tokens[i + 1].text == "(":
                    pending_header.append((paren_depth, "catch"))
                elif i + 1 < n and body_tokens[i + 1].text == "{":
                    pending_brace.append((paren_depth, 1, False))
                i += 1
                continue

            if text in ("break", "continue"):
                if (
                    i + 1 < n
                    and body_tokens[i + 1].kind == "IDENT"
                    and body_tokens[i + 1].line == tok.line
                ):
                    metrics.score += 1
                i += 1
                continue

            if text == "function":
                # Nested function declaration / expression inside body raises nesting by +1
                j = i + 1
                if j < n and body_tokens[j].text == "*":
                    j += 1
                if j < n and body_tokens[j].kind == "IDENT":
                    j += 1
                if j < n and body_tokens[j].text == "<":
                    end_a = _find_matching_angle(body_tokens, j)
                    if end_a != -1:
                        j = end_a + 1
                if j < n and body_tokens[j].text == "(":
                    end_p = _find_matching(body_tokens, j, "(", ")")
                    if end_p != -1:
                        body_open = _find_js_function_body(body_tokens, end_p + 1)
                        if body_open != -1:
                            metrics.nested_closures += 1
                            pending_brace.append((paren_depth, 1, False))
                            i = body_open
                            continue
                i += 1
                continue

            # Direct recursion check
            if func_name and text == func_name and not metrics.recursion:
                if i + 1 < n and body_tokens[i + 1].text == "(":
                    prev_is_dot = i > 0 and body_tokens[i - 1].text == "."
                    if not prev_is_dot and not is_method:
                        metrics.recursion = True
                        metrics.score += 1
                    elif (
                        prev_is_dot
                        and is_method
                        and i >= 2
                        and body_tokens[i - 2].text == "this"
                    ):
                        metrics.recursion = True
                        metrics.score += 1

        else:
            mark_single_stmt_seen()

        i += 1

    return metrics


def _extract_js_class_methods(
    rel_path: str,
    tokens: list[Token],
    class_name: str,
    body_open: int,
    body_close: int,
    seen_keys: dict[str, int],
    results: list[FunctionScore],
) -> None:
    i = body_open + 1
    while i < body_close:
        tok = tokens[i]
        if tok.text in (";", ","):
            i += 1
            continue
        if tok.text == "{":
            end_b = _find_matching(tokens, i, "{", "}")
            i = (end_b + 1) if end_b != -1 else body_close
            continue

        start_line = tok.line
        j = i
        while j < body_close and (
            (tokens[j].kind == "IDENT" and tokens[j].text in JS_CLASS_MODIFIERS)
            or tokens[j].text in ("*", "#")
        ):
            j += 1

        if j >= body_close or tokens[j].kind != "IDENT":
            i += 1
            continue

        member_name = tokens[j].text
        if member_name in JS_CONTROL_KEYWORDS and member_name != "constructor":
            i = j + 1
            continue
        k = j + 1

        # Generic method: foo<T>(...)
        if k < body_close and tokens[k].text == "<":
            end_a = _find_matching_angle(tokens, k)
            if end_a != -1:
                k = end_a + 1

        # Method declaration: foo(...) [: Ret] { ... }
        if k < body_close and tokens[k].text == "(":
            end_p = _find_matching(tokens, k, "(", ")")
            if end_p != -1 and end_p < body_close:
                m_open = _find_js_function_body(tokens, end_p + 1)
                if m_open != -1 and m_open < body_close:
                    m_close = _find_matching(tokens, m_open, "{", "}")
                    if m_close != -1 and m_close < body_close:
                        _record_js_func(
                            rel_path,
                            f"{class_name}.{member_name}",
                            member_name,
                            start_line,
                            tokens[m_open + 1 : m_close],
                            is_method=True,
                            seen_keys=seen_keys,
                            results=results,
                        )
                        i = m_close + 1
                        continue
            i = (end_p + 1) if end_p != -1 else (k + 1)
            continue

        # Class arrow/function field: foo [: Type] = (...) => { ... }
        if k < body_close and tokens[k].text == "?":
            k += 1
        if k < body_close and tokens[k].text == ":":
            k = _skip_ts_type_until(tokens, k + 1, {"=", ";"})
            if k == -1 or k >= body_close:
                i = j + 1
                continue
        if k < body_close and tokens[k].text == "=":
            rhs = k + 1
            f_open, f_close = _find_js_arrow_body(tokens, rhs)
            if f_open == -1:
                f_open, f_close = _find_js_func_expr_body(tokens, rhs)
            if f_open != -1 and f_close < body_close:
                _record_js_func(
                    rel_path,
                    f"{class_name}.{member_name}",
                    member_name,
                    start_line,
                    tokens[f_open + 1 : f_close],
                    is_method=True,
                    seen_keys=seen_keys,
                    results=results,
                )
                i = f_close + 1
                continue

        i = j + 1


def _extract_js_object_methods(
    rel_path: str,
    tokens: list[Token],
    obj_name: str,
    obj_open: int,
    obj_close: int,
    seen_keys: dict[str, int],
    results: list[FunctionScore],
) -> None:
    i = obj_open + 1
    while i < obj_close:
        tok = tokens[i]
        if tok.text in (",", ";"):
            i += 1
            continue
        if tok.text == "{":
            end_b = _find_matching(tokens, i, "{", "}")
            i = (end_b + 1) if end_b != -1 else obj_close
            continue
        if tok.text == "[":
            end_br = _find_matching(tokens, i, "[", "]")
            i = (end_br + 1) if end_br != -1 else obj_close
            continue

        start_line = tok.line
        j = i
        if j < obj_close and tokens[j].kind == "IDENT" and tokens[j].text in ("async", "get", "set"):
            j += 1
        if j < obj_close and tokens[j].text == "*":
            j += 1
        if j >= obj_close or tokens[j].kind != "IDENT":
            i += 1
            continue

        prop_name = tokens[j].text
        k = j + 1

        # Shorthand method: prop(...) { ... }
        if k < obj_close and tokens[k].text == "(":
            end_p = _find_matching(tokens, k, "(", ")")
            if end_p != -1 and end_p < obj_close:
                m_open = _find_js_function_body(tokens, end_p + 1)
                if m_open != -1 and m_open < obj_close:
                    m_close = _find_matching(tokens, m_open, "{", "}")
                    if m_close != -1 and m_close < obj_close:
                        _record_js_func(
                            rel_path,
                            f"{obj_name}.{prop_name}",
                            prop_name,
                            start_line,
                            tokens[m_open + 1 : m_close],
                            is_method=True,
                            seen_keys=seen_keys,
                            results=results,
                        )
                        i = m_close + 1
                        continue

        # Property value: prop: (...) => { ... } or prop: function(...) { ... }
        if k < obj_close and tokens[k].text == ":":
            rhs = k + 1
            f_open, f_close = _find_js_arrow_body(tokens, rhs)
            if f_open == -1:
                f_open, f_close = _find_js_func_expr_body(tokens, rhs)
            if f_open != -1 and f_close < obj_close:
                _record_js_func(
                    rel_path,
                    f"{obj_name}.{prop_name}",
                    prop_name,
                    start_line,
                    tokens[f_open + 1 : f_close],
                    is_method=True,
                    seen_keys=seen_keys,
                    results=results,
                )
                i = f_close + 1
                continue
            # Skip nested object/array/paren value at this property
            if rhs < obj_close and tokens[rhs].text == "{":
                end_b = _find_matching(tokens, rhs, "{", "}")
                i = (end_b + 1) if end_b != -1 else obj_close
                continue
            if rhs < obj_close and tokens[rhs].text == "[":
                end_br = _find_matching(tokens, rhs, "[", "]")
                i = (end_br + 1) if end_br != -1 else obj_close
                continue

        i = j + 1


def _record_js_func(
    rel_path: str,
    base_key: str,
    func_name: str,
    start_line: int,
    body_tokens: list[Token],
    is_method: bool,
    seen_keys: dict[str, int],
    results: list[FunctionScore],
) -> None:
    count = seen_keys.get(base_key, 0) + 1
    seen_keys[base_key] = count
    func_key = base_key if count == 1 else f"{base_key}#{count}"
    metrics = _compute_js_body_complexity(body_tokens, func_name=func_name, is_method=is_method)
    results.append(
        FunctionScore(
            rel_path=rel_path,
            func_key=func_key,
            func_name=func_name,
            line=start_line,
            language="js_ts",
            metrics=metrics,
        )
    )


def _try_unwrap_hoc_func(tokens: list[Token], rhs_idx: int, limit: int) -> tuple[int, int]:
    """Handle `memo((...) => { ... })`, `React.memo(...)`, `forwardRef(...)`."""
    i = rhs_idx
    if i >= limit or tokens[i].kind != "IDENT":
        return -1, -1
    if tokens[i].text == "React" and i + 2 < limit and tokens[i + 1].text == ".":
        i += 2
    if i >= limit or tokens[i].text not in JS_REACT_HOC_WRAPPERS:
        return -1, -1
    i += 1
    if i < limit and tokens[i].text == "<":
        end_a = _find_matching_angle(tokens, i)
        if end_a == -1:
            return -1, -1
        i = end_a + 1
    if i >= limit or tokens[i].text != "(":
        return -1, -1
    end_p = _find_matching(tokens, i, "(", ")")
    if end_p == -1 or end_p >= limit:
        return -1, -1
    f_open, f_close = _find_js_arrow_body(tokens, i + 1)
    if f_open == -1:
        f_open, f_close = _find_js_func_expr_body(tokens, i + 1)
    if f_open != -1 and f_close < end_p:
        return f_open, f_close
    return -1, -1


def _scan_js_scope(
    rel_path: str,
    tokens: list[Token],
    start: int,
    end: int,
    seen_keys: dict[str, int],
    results: list[FunctionScore],
    allow_iife_unwrap: bool,
) -> None:
    i = start
    while i < end:
        tok = tokens[i]

        # Skip TypeScript `interface Foo { ... }` and `type Foo = ...`
        if tok.kind == "IDENT" and tok.text == "interface" and i + 1 < end and tokens[i + 1].kind == "IDENT":
            j = i + 2
            while j < end and tokens[j].text != "{":
                j += 1
            if j < end:
                end_b = _find_matching(tokens, j, "{", "}")
                i = (end_b + 1) if end_b != -1 else end
                continue

        # Top-level IIFE unwrap: `(function (...) { ... })(...)` or `(() => { ... })()`
        if allow_iife_unwrap and tok.text == "(":
            end_p = _find_matching(tokens, i, "(", ")")
            if end_p != -1 and end_p < end:
                f_open, f_close = _find_js_func_expr_body(tokens, i + 1)
                if f_open == -1:
                    f_open, f_close = _find_js_arrow_body(tokens, i + 1)
                if f_open != -1 and f_close < end_p:
                    # Confirmed IIFE if followed by `(` call (or `(` inside outer parens)
                    after_p = end_p + 1
                    is_invoked = (after_p < end and tokens[after_p].text == "(") or (
                        f_close + 1 < end_p and tokens[f_close + 1].text == "("
                    )
                    if is_invoked:
                        _scan_js_scope(
                            rel_path,
                            tokens,
                            f_open + 1,
                            f_close,
                            seen_keys,
                            results,
                            allow_iife_unwrap=False,
                        )
                        i = end_p + 1
                        continue

        # Class declaration: `[export] [default] [abstract] class Name ... { ... }`
        if tok.kind == "IDENT" and tok.text == "class":
            j = i + 1
            if j < end and tokens[j].kind == "IDENT":
                class_name = tokens[j].text
                j += 1
                while j < end and tokens[j].text != "{":
                    if tokens[j].text == "<":
                        end_a = _find_matching_angle(tokens, j)
                        if end_a != -1:
                            j = end_a + 1
                            continue
                    j += 1
                if j < end and tokens[j].text == "{":
                    c_close = _find_matching(tokens, j, "{", "}")
                    if c_close != -1 and c_close < end:
                        _extract_js_class_methods(
                            rel_path, tokens, class_name, j, c_close, seen_keys, results
                        )
                        i = c_close + 1
                        continue

        # Named function declaration: `[async] function [*] Name [<T>] (...) [: Ret] { ... }`
        if tok.kind == "IDENT" and tok.text == "function":
            start_line = tok.line
            j = i + 1
            if j < end and tokens[j].text == "*":
                j += 1
            if j < end and tokens[j].kind == "IDENT":
                func_name = tokens[j].text
                j += 1
                if j < end and tokens[j].text == "<":
                    end_a = _find_matching_angle(tokens, j)
                    if end_a != -1:
                        j = end_a + 1
                if j < end and tokens[j].text == "(":
                    end_p = _find_matching(tokens, j, "(", ")")
                    if end_p != -1 and end_p < end:
                        b_open = _find_js_function_body(tokens, end_p + 1)
                        if b_open != -1 and b_open < end:
                            b_close = _find_matching(tokens, b_open, "{", "}")
                            if b_close != -1 and b_close < end:
                                _record_js_func(
                                    rel_path,
                                    func_name,
                                    func_name,
                                    start_line,
                                    tokens[b_open + 1 : b_close],
                                    is_method=False,
                                    seen_keys=seen_keys,
                                    results=results,
                                )
                                i = b_close + 1
                                continue

        # Variable assignment: `const|let|var Name [: Type] = <arrow|func|HOC|object>`
        if tok.kind == "IDENT" and tok.text in ("const", "let", "var"):
            start_line = tok.line
            j = i + 1
            if j < end and tokens[j].kind == "IDENT":
                var_name = tokens[j].text
                k = j + 1
                if k < end and tokens[k].text == ":":
                    k = _skip_ts_type_until(tokens, k + 1, {"=", ";"})
                    if k == -1 or k >= end:
                        i = j + 1
                        continue
                if k < end and tokens[k].text == "=":
                    rhs = k + 1
                    f_open, f_close = _find_js_arrow_body(tokens, rhs)
                    if f_open == -1:
                        f_open, f_close = _find_js_func_expr_body(tokens, rhs)
                    if f_open == -1:
                        f_open, f_close = _try_unwrap_hoc_func(tokens, rhs, end)
                    if f_open != -1 and f_close < end:
                        _record_js_func(
                            rel_path,
                            var_name,
                            var_name,
                            start_line,
                            tokens[f_open + 1 : f_close],
                            is_method=False,
                            seen_keys=seen_keys,
                            results=results,
                        )
                        i = f_close + 1
                        continue
                    if rhs < end and tokens[rhs].text == "{":
                        o_close = _find_matching(tokens, rhs, "{", "}")
                        if o_close != -1 and o_close < end:
                            _extract_js_object_methods(
                                rel_path, tokens, var_name, rhs, o_close, seen_keys, results
                            )
                            i = o_close + 1
                            continue

        # Dotted property assignment at module scope: `MA.core.foo = (...) => { ... }`
        if tok.kind == "IDENT" and tok.text not in JS_CONTROL_KEYWORDS:
            start_line = tok.line
            j = i
            parts = [tokens[j].text]
            while j + 2 < end and tokens[j + 1].text == "." and tokens[j + 2].kind == "IDENT":
                parts.append(tokens[j + 2].text)
                j += 2
            if len(parts) >= 2 and j + 1 < end and tokens[j + 1].text == "=":
                rhs = j + 2
                f_open, f_close = _find_js_arrow_body(tokens, rhs)
                if f_open == -1:
                    f_open, f_close = _find_js_func_expr_body(tokens, rhs)
                if f_open != -1 and f_close < end:
                    dotted_key = ".".join(parts)
                    _record_js_func(
                        rel_path,
                        dotted_key,
                        parts[-1],
                        start_line,
                        tokens[f_open + 1 : f_close],
                        is_method=True,
                        seen_keys=seen_keys,
                        results=results,
                    )
                    i = f_close + 1
                    continue

        # Skip unrelated brace blocks at top level (e.g. standalone `if (...) { ... }`)
        if tok.text == "{" or tok.text == "${":
            end_b = _find_matching(tokens, i, "{", "}")
            i = (end_b + 1) if end_b != -1 else end
            continue

        i += 1


def analyze_js_file(rel_path: str, src: str) -> list[FunctionScore]:
    tokens = tokenize_js(src)
    results: list[FunctionScore] = []
    seen_keys: dict[str, int] = {}
    _scan_js_scope(
        rel_path=rel_path,
        tokens=tokens,
        start=0,
        end=len(tokens),
        seen_keys=seen_keys,
        results=results,
        allow_iife_unwrap=True,
    )
    return results


# ---------------------------------------------------------------------------
# Repository Walking & File Filtering
# ---------------------------------------------------------------------------

def _is_generated_go_file(path: Path, src: str) -> bool:
    name = path.name
    if any(name.endswith(sfx) for sfx in GENERATED_GO_SUFFIXES):
        return True
    if any(name.startswith(pfx) for pfx in GENERATED_GO_PREFIXES):
        return True
    head = "\n".join(src.splitlines()[:8])
    return bool(RE_CODE_GENERATED.search(head))


def _is_excluded_js_file(path: Path) -> bool:
    name = path.name.lower()
    if ".test." in name or ".spec." in name or name.endswith(".d.ts"):
        return True
    return path.suffix.lower() not in JS_EXTS


def discover_source_files(repo_root: Path) -> tuple[list[tuple[str, Path, str]], int]:
    """Return ([(rel_posix, abs_path, lang), ...], total_files)."""
    files: list[tuple[str, Path, str]] = []

    for sub in GO_SCAN_ROOTS:
        base = repo_root / sub
        if not base.is_dir():
            continue
        for dirpath, dirnames, filenames in os.walk(base):
            dirnames[:] = sorted(d for d in dirnames if d not in EXCLUDED_DIRS)
            for fn in sorted(filenames):
                if not fn.endswith(".go") or fn.endswith("_test.go"):
                    continue
                abs_p = Path(dirpath) / fn
                rel_p = abs_p.relative_to(repo_root).as_posix()
                files.append((rel_p, abs_p, "go"))

    for sub in JS_SCAN_ROOTS:
        base = repo_root / sub
        if not base.is_dir():
            continue
        for dirpath, dirnames, filenames in os.walk(base):
            dirnames[:] = sorted(d for d in dirnames if d not in EXCLUDED_DIRS)
            for fn in sorted(filenames):
                abs_p = Path(dirpath) / fn
                if _is_excluded_js_file(abs_p):
                    continue
                rel_p = abs_p.relative_to(repo_root).as_posix()
                files.append((rel_p, abs_p, "js_ts"))

    files.sort(key=lambda item: item[0])
    return files, len(files)


def scan_repository(repo_root: Path) -> tuple[list[FunctionScore], int]:
    file_entries, _ = discover_source_files(repo_root)
    all_scores: list[FunctionScore] = []
    scanned_count = 0

    for rel_p, abs_p, lang in file_entries:
        try:
            src = abs_p.read_text(encoding="utf-8", errors="replace")
        except OSError:
            continue
        if lang == "go":
            if _is_generated_go_file(abs_p, src):
                continue
            scanned_count += 1
            all_scores.extend(analyze_go_file(rel_p, src))
        else:
            scanned_count += 1
            all_scores.extend(analyze_js_file(rel_p, src))

    all_scores.sort(key=lambda f: (f.rel_path, f.line, f.func_key))
    return all_scores, scanned_count


# ---------------------------------------------------------------------------
# Remediation Prescriptions (CH-01)
# ---------------------------------------------------------------------------

def build_remediation_prescription(fn: FunctionScore, limit: int, is_regression: bool) -> str:
    m = fn.metrics
    priorities: list[str] = []

    if m.max_nesting >= 3:
        priorities.append(f"深层嵌套(max_nesting={m.max_nesting})优先使用卫语句早退")
    if m.else_if_count >= 2 or m.switch_count >= 1 or m.case_count >= 4:
        priorities.append(
            f"多分支分发(else_if={m.else_if_count}, switch={m.switch_count}, cases={m.case_count})优先改为表驱动映射"
        )
    if m.bool_logic_ops >= 3 or m.ternary_count >= 2:
        priorities.append(
            f"布尔/条件组合(logic_ops={m.bool_logic_ops}, ternary={m.ternary_count})优先收敛为窄枚举状态机"
        )
    if m.nested_closures >= 2:
        priorities.append(f"嵌套闭包过多(closures={m.nested_closures})优先提炼具名辅助函数")

    focus_prefix = f"诊断焦点：{'；'.join(priorities)}。" if priorities else ""
    action_kind = "存量函数复杂度回退" if is_regression else "新增/超标函数超过上限"

    return (
        f"{action_kind}（{fn.func_key} 当前={m.score} > 允许上限={limit}）。{focus_prefix}"
        " 整改处方："
        "(1) 卫语句早退（early-return / guard clauses）：翻转深层嵌套 if 并尽早 return，削平缩进；"
        "(2) 表驱动分发（table-driven dispatch / strategy map）：将冗长 if/else if 或大型 switch 拆为静态映射表与独立小函数；"
        "(3) 窄枚举替代多布尔组合（narrow enum / typed state machine）：将耦合布尔开关收敛为显式状态枚举并拆出内聚子函数。"
    )


# ---------------------------------------------------------------------------
# Ratchet IO & Gate Evaluation (CH-12 Three-State JSON)
# ---------------------------------------------------------------------------

def load_ratchet(ratchet_path: Path) -> dict[str, Any]:
    raw = json.loads(ratchet_path.read_text(encoding="utf-8"))
    if not isinstance(raw, dict):
        raise ValueError("ratchet file root must be a JSON object")
    entries = raw.get("entries")
    if not isinstance(entries, dict):
        raise ValueError("ratchet file must contain an 'entries' object")
    normalized: dict[str, int] = {}
    for k, v in entries.items():
        if not isinstance(k, str) or not isinstance(v, int) or isinstance(v, bool):
            raise ValueError(f"invalid ratchet entry {k!r}: {v!r}")
        normalized[k] = v
    threshold = raw.get("threshold", DEFAULT_THRESHOLD)
    if not isinstance(threshold, int) or isinstance(threshold, bool) or threshold < 1:
        raise ValueError(f"invalid threshold: {threshold!r}")
    return {
        "schema_version": int(raw.get("schema_version", SCHEMA_VERSION)),
        "threshold": threshold,
        "entries": normalized,
    }


def write_ratchet(ratchet_path: Path, threshold: int, entries: dict[str, int]) -> None:
    payload = {
        "schema_version": SCHEMA_VERSION,
        "threshold": threshold,
        "entries": {k: entries[k] for k in sorted(entries)},
    }
    ratchet_path.parent.mkdir(parents=True, exist_ok=True)
    ratchet_path.write_text(
        json.dumps(payload, indent=2, ensure_ascii=False) + "\n",
        encoding="utf-8",
    )


def build_gate_report(
    findings: list[dict[str, Any]],
    notes: list[dict[str, Any]],
    metadata: dict[str, Any],
) -> dict[str, Any]:
    has_error = any(f.get("severity") == "error" for f in findings)
    if has_error:
        status = "failed"
    elif findings:
        status = "partial"
    else:
        status = "passed"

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
        "metadata": metadata,
    }


def evaluate_ratchet(
    scores: list[FunctionScore],
    ratchet_entries: dict[str, int],
    threshold: int,
    scanned_files: int,
    tighten: bool = False,
    ratchet_path: Path | None = None,
) -> dict[str, Any]:
    findings: list[dict[str, Any]] = []
    notes: list[dict[str, Any]] = []

    by_key: dict[str, FunctionScore] = {fn.ratchet_key: fn for fn in scores}
    updated_entries: dict[str, int] = dict(ratchet_entries)
    tightened_lowered = 0
    tightened_removed = 0

    for fn in scores:
        key = fn.ratchet_key
        score = fn.metrics.score
        if key in ratchet_entries:
            baseline = ratchet_entries[key]
            if score > baseline:
                hint = build_remediation_prescription(fn, limit=baseline, is_regression=True)
                findings.append(
                    {
                        "code": "COMPLEXITY_REGRESSION",
                        "message": (
                            f"{fn.rel_path}:{fn.line} {fn.func_key}: cognitive complexity "
                            f"{score} exceeds ratchet ceiling {baseline} (threshold={threshold}). "
                            f"Use early-return guard clauses, table-driven dispatch, or narrow enums."
                        ),
                        "file": fn.rel_path,
                        "line": fn.line,
                        "severity": "error",
                        "fixable": True,
                        "hint": hint,
                    }
                )
            elif score < baseline:
                if score <= threshold:
                    detail = f"score dropped {baseline} -> {score} (<= threshold {threshold}); entry can be removed via --tighten"
                    if tighten:
                        updated_entries.pop(key, None)
                        tightened_removed += 1
                else:
                    detail = f"score dropped {baseline} -> {score}; ceiling can be lowered via --tighten"
                    if tighten:
                        updated_entries[key] = score
                        tightened_lowered += 1
                notes.append(
                    {
                        "code": "RATCHET_CAN_TIGHTEN",
                        "message": f"{key}: cognitive complexity improved ({baseline} -> {score})",
                        "detail": detail,
                    }
                )
        else:
            if score > threshold:
                hint = build_remediation_prescription(fn, limit=threshold, is_regression=False)
                findings.append(
                    {
                        "code": "COMPLEXITY_EXCEEDED",
                        "message": (
                            f"{fn.rel_path}:{fn.line} {fn.func_key}: cognitive complexity "
                            f"{score} exceeds threshold {threshold}. "
                            f"Use early-return guard clauses, table-driven dispatch, or narrow enums."
                        ),
                        "file": fn.rel_path,
                        "line": fn.line,
                        "severity": "error",
                        "fixable": True,
                        "hint": hint,
                    }
                )

    for key in sorted(ratchet_entries):
        if key not in by_key:
            notes.append(
                {
                    "code": "RATCHET_CAN_TIGHTEN",
                    "message": f"{key}: function removed or renamed (stale baseline={ratchet_entries[key]})",
                    "detail": "stale entry can be removed via --tighten",
                }
            )
            if tighten:
                updated_entries.pop(key, None)
                tightened_removed += 1

    ratchet_written = False
    if tighten and ratchet_path is not None and updated_entries != ratchet_entries:
        # Unidirectional shrink guarantee: never raise any existing ceiling or add new keys.
        for k, v in updated_entries.items():
            assert k in ratchet_entries and v <= ratchet_entries[k]
        write_ratchet(ratchet_path, threshold, updated_entries)
        ratchet_written = True

    over_threshold_count = sum(1 for fn in scores if fn.metrics.score > threshold)
    metadata: dict[str, Any] = {
        "threshold": threshold,
        "scanned_files": scanned_files,
        "scanned_functions": len(scores),
        "ratchet_entries_before": len(ratchet_entries),
        "ratchet_entries_after": len(updated_entries) if ratchet_written else len(ratchet_entries),
        "over_threshold_functions": over_threshold_count,
        "tightened": ratchet_written,
        "tightened_lowered": tightened_lowered,
        "tightened_removed": tightened_removed,
    }
    return build_gate_report(findings=findings, notes=notes, metadata=metadata)


def render_text(report: dict[str, Any]) -> str:
    meta = report["metadata"]
    summary = report["summary"]
    lines = [
        (
            f"[{TOOL_NAME}] status={report['status']} scanned_files={meta.get('scanned_files', 0)} "
            f"scanned_functions={meta.get('scanned_functions', 0)} threshold={meta.get('threshold', DEFAULT_THRESHOLD)} "
            f"ratchet_entries={meta.get('ratchet_entries_after', 0)} "
            f"findings={summary['total_findings']} notes={summary['notes']}"
        )
    ]
    for f in report["findings"]:
        lines.append(f"FAIL [{f['code']}] {f['file']}:{f['line']} — {f['message']}")
        lines.append(f"  处方: {f['hint']}")
    if report["notes"]:
        lines.append(f"Notes ({len(report['notes'])} ratchet tighten candidates):")
        for n in report["notes"][:20]:
            lines.append(f"  - [{n['code']}] {n['message']} ({n['detail']})")
        if len(report["notes"]) > 20:
            lines.append(f"  ... and {len(report['notes']) - 20} more")
    return "\n".join(lines)


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    default_repo = Path(__file__).resolve().parent.parent
    parser = argparse.ArgumentParser(
        description="Verify unidirectional cognitive complexity ratchet for Go and JS/TS production code."
    )
    parser.add_argument("--repo", type=Path, default=default_repo, help="Repository root directory")
    parser.add_argument(
        "--ratchet",
        type=Path,
        default=None,
        help="Path to complexity_ratchet.json (default: <repo>/scripts/complexity_ratchet.json)",
    )
    parser.add_argument(
        "--threshold",
        type=int,
        default=None,
        help=f"Maximum cognitive complexity for new/unlisted functions (default: ratchet JSON or {DEFAULT_THRESHOLD})",
    )
    parser.add_argument(
        "--tighten",
        action="store_true",
        help="Unidirectionally shrink ratchet ceilings for improved/removed functions (never raises or adds entries)",
    )
    parser.add_argument(
        "--write-baseline",
        action="store_true",
        help="Initialize or overwrite complexity_ratchet.json from current repository scores",
    )
    parser.add_argument("--json", action="store_true", help="Emit CH-12 three-state Gate JSON")
    return parser.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
    repo_root = args.repo.resolve()
    ratchet_path = args.ratchet.resolve() if args.ratchet is not None else (repo_root / DEFAULT_RATCHET_REL)

    scores, scanned_files = scan_repository(repo_root)

    if args.write_baseline:
        threshold = args.threshold if args.threshold is not None else DEFAULT_THRESHOLD
        entries = {fn.ratchet_key: fn.metrics.score for fn in scores if fn.metrics.score > threshold}
        write_ratchet(ratchet_path, threshold, entries)
        report = build_gate_report(
            findings=[],
            notes=[
                {
                    "code": "BASELINE_WRITTEN",
                    "message": f"wrote {len(entries)} ratchet entries (threshold={threshold})",
                    "detail": ratchet_path.relative_to(repo_root).as_posix()
                    if ratchet_path.is_relative_to(repo_root)
                    else ratchet_path.name,
                }
            ],
            metadata={
                "threshold": threshold,
                "scanned_files": scanned_files,
                "scanned_functions": len(scores),
                "ratchet_entries_before": 0,
                "ratchet_entries_after": len(entries),
                "over_threshold_functions": len(entries),
                "baseline_written": True,
            },
        )
        print(json.dumps(report, indent=2, ensure_ascii=False) if args.json else render_text(report))
        return 0

    if not ratchet_path.is_file():
        report = build_gate_report(
            findings=[
                {
                    "code": "RATCHET_MISSING",
                    "message": f"complexity ratchet file not found: {ratchet_path.name}",
                    "file": DEFAULT_RATCHET_REL,
                    "line": 1,
                    "severity": "error",
                    "fixable": True,
                    "hint": "Run with --write-baseline to initialize scripts/complexity_ratchet.json.",
                }
            ],
            notes=[],
            metadata={"scanned_files": scanned_files, "scanned_functions": len(scores)},
        )
        print(json.dumps(report, indent=2, ensure_ascii=False) if args.json else render_text(report))
        return 1

    try:
        ratchet_data = load_ratchet(ratchet_path)
    except (OSError, ValueError, json.JSONDecodeError) as exc:
        report = build_gate_report(
            findings=[
                {
                    "code": "RATCHET_INVALID",
                    "message": f"failed to parse complexity ratchet: {exc}",
                    "file": DEFAULT_RATCHET_REL,
                    "line": 1,
                    "severity": "error",
                    "fixable": True,
                    "hint": "Fix malformed JSON in scripts/complexity_ratchet.json or regenerate with --write-baseline.",
                }
            ],
            notes=[],
            metadata={"scanned_files": scanned_files, "scanned_functions": len(scores)},
        )
        print(json.dumps(report, indent=2, ensure_ascii=False) if args.json else render_text(report))
        return 1

    threshold = args.threshold if args.threshold is not None else ratchet_data["threshold"]
    report = evaluate_ratchet(
        scores=scores,
        ratchet_entries=ratchet_data["entries"],
        threshold=threshold,
        scanned_files=scanned_files,
        tighten=args.tighten,
        ratchet_path=ratchet_path,
    )
    print(json.dumps(report, indent=2, ensure_ascii=False) if args.json else render_text(report))
    return 0 if report["ok"] else 1


if __name__ == "__main__":
    sys.exit(main())
