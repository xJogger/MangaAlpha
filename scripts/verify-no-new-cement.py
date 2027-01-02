#!/usr/bin/env python3
# INVARIANT(§6.13)
"""CH-23: Unidirectional no-new-cement test ratchet for scripts/*.test.{cjs,js,mjs} and scripts/helpers/*.{cjs,js,mjs}.

Prevents introducing new brittle source-slicing / source-literal-regex ("cement") tests while
allowing legacy test files to shrink monotonically toward zero as they are migrated to runtime
module imports (`MA.*`) or HTTP black-box contract tests.

Tracked metrics (after stripping JS comments and non-template string literals):
  - extract_slice: occurrences of `extractSlice` identifier
  - read_file_sync: occurrences of `readFileSync`, `fs.promises.readFile`, `promises.readFile`
    (plus `readFile` when `fs/promises` / `node:fs/promises` is imported)

Supports:
  - --repo <dir>, --ratchet <path>, --tighten, --write-baseline, --json (CH-12 three-state Gate JSON)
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


TOOL_NAME = "verify-no-new-cement"
SCHEMA_VERSION = 1
DEFAULT_RATCHET_REL = "scripts/cement_ratchet.json"

TEST_SUFFIXES = (".test.cjs", ".test.js", ".test.mjs")
HELPER_SUFFIXES = (".cjs", ".js", ".mjs")
EXCLUDED_DIRS = {".git", "node_modules", "__pycache__", "dist", "build"}

RE_EXTRACT_SLICE = re.compile(r"\bextractSlice\b")
RE_READ_FILE_SYNC = re.compile(r"\breadFileSync\b|\b(?:fs\.)?promises\.readFile\b")
RE_FS_PROMISES_IMPORT = re.compile(r"""(?:require\s*\(\s*|from\s+)['"](?:node:)?fs/promises['"]""")
RE_READ_FILE_CALL = re.compile(r"\breadFile\s*\(")
RE_SNEAKY_FS_WRAPPER = re.compile(
    r"\b(?:fs\.)?openSync\s*\(|\b(?:fs\.)?readSync\s*\(|\b(?:fs\.)?createReadStream\s*\(|\b(?:fs\.)?promises\.open\s*\("
)
RE_REDACTED_SECRET_BACKDOOR = re.compile(r"<REDACTED_SECRET>")

REWRITE_HINT = (
    "禁止新增水泥测试（extractSlice 或 readFileSync / fs.promises.readFile 源码字面正则断言）。"
    "请改写为：(1) 直接导入运行期公开模块（如 `MA.*` / `window.__MA_INTERNAL__` / 导出的 ESM/CJS 函数）执行行为断言；"
    "或 (2) 编写针对服务端的 HTTP 黑盒契约测试。"
)
SNEAKY_WRAPPER_HINT = (
    "禁止使用 fs.openSync / fs.readSync / fs.createReadStream / fs.promises.open 换皮包装器规避水泥测试门禁。"
    "纯 UI 测试请走 MA.* 运行时；合法跨语言/CSS 静态架构门禁请光明正大登记在 invariants-gate.test.cjs 并使用原生 fs.readFileSync。"
)
REDACTED_BACKDOOR_HINT = (
    "禁止在测试断言中写入 '<REDACTED_SECRET>' 豁免/吞错后门（如放行 STALE_SEAL 印章失配），"
    "严防生产门禁被脱敏占位符静默绕过。"
)


@dataclass(frozen=True)
class CementFileScan:
    rel_path: str
    extract_slice: int
    read_file_sync: int
    first_extract_slice_line: int
    first_read_file_sync_line: int
    sneaky_wrapper_hits: int = 0
    first_sneaky_wrapper_line: int = 0
    redacted_backdoor_hits: int = 0
    first_redacted_backdoor_line: int = 0


# ---------------------------------------------------------------------------
# Comment & String Stripping (preserving exact line numbers)
# ---------------------------------------------------------------------------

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
    """If src[start] == '/' starts a single-line JS regex literal, return end index, else -1."""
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


def _strip_js(src: str, blank_strings: bool) -> str:
    """Strip JS comments (and optionally string/regex payloads) while preserving exact line numbers."""
    out: list[str] = []
    n = len(src)
    i = 0
    brace_depth = 0
    template_stack: list[int] = []
    regex_allowed = True
    prev_was_dot = False
    pending_control_paren = False
    pending_for_keyword = False
    paren_stack: list[bool] = []

    def scan_template_chunk(pos: int) -> tuple[int, bool]:
        p = pos
        while p < n:
            c = src[p]
            if c == "\\":
                if p + 1 < n:
                    if blank_strings:
                        out.append("\n" if src[p + 1] == "\n" else "  ")
                    else:
                        out.append(src[p : p + 2])
                    p += 2
                else:
                    out.append(" " if blank_strings else c)
                    p += 1
                continue
            if c == "`":
                out.append("`")
                return p + 1, False
            if c == "$" and p + 1 < n and src[p + 1] == "{":
                out.append("${")
                return p + 2, True
            if blank_strings:
                out.append("\n" if c == "\n" else " ")
            else:
                out.append(c)
            p += 1
        return p, False

    while i < n:
        ch = src[i]

        if ch in " \t\r\f\v\n":
            out.append(ch)
            i += 1
            continue

        # Line comment //
        if ch == "/" and i + 1 < n and src[i + 1] == "/":
            nl = src.find("\n", i + 2)
            stop = n if nl == -1 else nl
            out.append(" " * (stop - i))
            i = stop
            continue

        # Block comment /* ... */
        if ch == "/" and i + 1 < n and src[i + 1] == "*":
            end = src.find("*/", i + 2)
            stop = n if end == -1 else end + 2
            out.append("".join("\n" if c == "\n" else " " for c in src[i:stop]))
            i = stop
            continue

        # Regex literal /pattern/flags (prevents /`/ or /['"]/ from desyncing string scanning)
        if ch == "/" and regex_allowed:
            end_re = _try_scan_js_regex(src, i)
            if end_re != -1:
                if blank_strings:
                    out.append("/" + (" " * max(0, end_re - i - 2)) + ("/" if end_re - i >= 2 else ""))
                else:
                    out.append(src[i:end_re])
                i = end_re
                regex_allowed = False
                prev_was_dot = False
                pending_control_paren = False
                pending_for_keyword = False
                continue

        # Single / double quoted strings
        if ch == "'" or ch == '"':
            quote = ch
            out.append(quote)
            i += 1
            while i < n:
                c = src[i]
                if c == "\\":
                    if i + 1 < n:
                        if blank_strings:
                            out.append("\n" if src[i + 1] == "\n" else "  ")
                        else:
                            out.append(src[i : i + 2])
                        i += 2
                    else:
                        out.append(" " if blank_strings else c)
                        i += 1
                    continue
                if c == quote:
                    out.append(quote)
                    i += 1
                    break
                if c == "\n":
                    out.append("\n")
                    i += 1
                    break
                out.append(" " if blank_strings else c)
                i += 1
            regex_allowed = False
            prev_was_dot = False
            pending_control_paren = False
            pending_for_keyword = False
            continue

        # Template literal `...` (keeps `${ ... }` expressions as live code)
        if ch == "`":
            out.append("`")
            i, hit_expr = scan_template_chunk(i + 1)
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

        if ch == "{":
            brace_depth += 1
            out.append("{")
            regex_allowed = True
            prev_was_dot = False
            pending_control_paren = False
            pending_for_keyword = False
            i += 1
            continue

        if ch == "}":
            brace_depth = max(0, brace_depth - 1)
            out.append("}")
            i += 1
            if template_stack and brace_depth == template_stack[-1]:
                template_stack.pop()
                i, hit_expr = scan_template_chunk(i)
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
            word = src[i:j]
            out.append(word)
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

        if ch.isdigit():
            j = i + 1
            while j < n and (src[j].isalnum() or src[j] in "._$"):
                j += 1
            out.append(src[i:j])
            regex_allowed = False
            prev_was_dot = False
            pending_control_paren = False
            pending_for_keyword = False
            i = j
            continue

        if i + 1 < n and src[i : i + 2] in ("++", "--"):
            out.append(src[i : i + 2])
            regex_allowed = False
            prev_was_dot = False
            pending_control_paren = False
            pending_for_keyword = False
            i += 2
            continue

        if i + 1 < n and src[i : i + 2] == "?.":
            out.append("?.")
            regex_allowed = False
            prev_was_dot = True
            pending_control_paren = False
            pending_for_keyword = False
            i += 2
            continue

        out.append(ch)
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

    return "".join(out)


def strip_js_comments_and_strings(src: str) -> str:
    """Replace JS comments and quoted/regex/template literal payloads with spaces while preserving line numbers."""
    return _strip_js(src, blank_strings=True)


def _strip_comments_only(src: str) -> str:
    """Strip only JS comments so import specifiers remain inspectable."""
    return _strip_js(src, blank_strings=False)


def scan_test_file(rel_path: str, src: str) -> CementFileScan:
    no_comments = _strip_comments_only(src)
    imports_fs_promises = bool(RE_FS_PROMISES_IMPORT.search(no_comments))

    code_only = strip_js_comments_and_strings(src)
    es_hits = 0
    rf_hits = 0
    sneaky_hits = 0
    backdoor_hits = 0
    first_es_line = 0
    first_rf_line = 0
    first_sneaky_line = 0
    first_backdoor_line = 0

    for line_no, line in enumerate(no_comments.splitlines(), start=1):
        bd_matches = RE_REDACTED_SECRET_BACKDOOR.findall(line)
        if bd_matches:
            if first_backdoor_line == 0:
                first_backdoor_line = line_no
            backdoor_hits += len(bd_matches)

    for line_no, line in enumerate(code_only.splitlines(), start=1):
        es_matches = RE_EXTRACT_SLICE.findall(line)
        if es_matches:
            if first_es_line == 0:
                first_es_line = line_no
            es_hits += len(es_matches)

        rf_matches = RE_READ_FILE_SYNC.findall(line)
        if rf_matches:
            if first_rf_line == 0:
                first_rf_line = line_no
            rf_hits += len(rf_matches)

        sneaky_matches = RE_SNEAKY_FS_WRAPPER.findall(line)
        if sneaky_matches:
            if first_sneaky_line == 0:
                first_sneaky_line = line_no
            sneaky_hits += len(sneaky_matches)

        if imports_fs_promises:
            # Subtract any promises.readFile already counted above to avoid double-counting.
            raw_rf_calls = len(RE_READ_FILE_CALL.findall(line))
            already_promises_rf = len(re.findall(r"\b(?:fs\.)?promises\.readFile\s*\(", line))
            extra = max(0, raw_rf_calls - already_promises_rf)
            if extra:
                if first_rf_line == 0:
                    first_rf_line = line_no
                rf_hits += extra

    return CementFileScan(
        rel_path=rel_path,
        extract_slice=es_hits,
        read_file_sync=rf_hits,
        first_extract_slice_line=first_es_line,
        first_read_file_sync_line=first_rf_line,
        sneaky_wrapper_hits=sneaky_hits,
        first_sneaky_wrapper_line=first_sneaky_line,
        redacted_backdoor_hits=backdoor_hits,
        first_redacted_backdoor_line=first_backdoor_line,
    )


def discover_and_scan_tests(repo_root: Path) -> list[CementFileScan]:
    scripts_dir = repo_root / "scripts"
    if not scripts_dir.is_dir():
        return []

    helpers_dir = scripts_dir / "helpers"
    scans: list[CementFileScan] = []
    for dirpath, dirnames, filenames in os.walk(scripts_dir):
        dirnames[:] = sorted(d for d in dirnames if d not in EXCLUDED_DIRS)
        cur_dir = Path(dirpath)
        in_helpers = cur_dir == helpers_dir or helpers_dir in cur_dir.parents
        for fn in sorted(filenames):
            low = fn.lower()
            is_test = any(low.endswith(sfx) for sfx in TEST_SUFFIXES)
            is_helper = in_helpers and any(low.endswith(sfx) for sfx in HELPER_SUFFIXES)
            if not (is_test or is_helper):
                continue
            abs_p = cur_dir / fn
            rel_p = abs_p.relative_to(repo_root).as_posix()
            try:
                src = abs_p.read_text(encoding="utf-8", errors="replace")
            except OSError:
                continue
            scans.append(scan_test_file(rel_p, src))

    scans.sort(key=lambda s: s.rel_path)
    return scans


# ---------------------------------------------------------------------------
# Ratchet IO & Gate Evaluation
# ---------------------------------------------------------------------------

def compute_totals(files_map: dict[str, dict[str, int]]) -> dict[str, int]:
    return {
        "extract_slice": sum(v["extract_slice"] for v in files_map.values()),
        "read_file_sync": sum(v["read_file_sync"] for v in files_map.values()),
        "files": len(files_map),
    }


def load_ratchet(ratchet_path: Path) -> dict[str, dict[str, int]]:
    raw = json.loads(ratchet_path.read_text(encoding="utf-8"))
    if not isinstance(raw, dict):
        raise ValueError("cement ratchet root must be a JSON object")
    files_obj = raw.get("files")
    if not isinstance(files_obj, dict):
        raise ValueError("cement ratchet must contain a 'files' object")
    parsed: dict[str, dict[str, int]] = {}
    for rel_path, counts in files_obj.items():
        if not isinstance(rel_path, str) or not isinstance(counts, dict):
            raise ValueError(f"invalid entry for {rel_path!r}")
        es = counts.get("extract_slice", 0)
        rf = counts.get("read_file_sync", 0)
        if (
            not isinstance(es, int)
            or isinstance(es, bool)
            or es < 0
            or not isinstance(rf, int)
            or isinstance(rf, bool)
            or rf < 0
        ):
            raise ValueError(f"invalid counts for {rel_path!r}: {counts!r}")
        parsed[rel_path] = {"extract_slice": es, "read_file_sync": rf}
    return parsed


def write_ratchet(ratchet_path: Path, files_map: dict[str, dict[str, int]]) -> None:
    cleaned = {
        k: {
            "extract_slice": files_map[k]["extract_slice"],
            "read_file_sync": files_map[k]["read_file_sync"],
        }
        for k in sorted(files_map)
        if files_map[k]["extract_slice"] > 0 or files_map[k]["read_file_sync"] > 0
    }
    payload = {
        "schema_version": SCHEMA_VERSION,
        "files": cleaned,
        "totals": compute_totals(cleaned),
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
    status = "failed" if has_error else ("partial" if findings else "passed")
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


def evaluate_cement(
    scans: list[CementFileScan],
    ratchet_files: dict[str, dict[str, int]],
    tighten: bool = False,
    ratchet_path: Path | None = None,
) -> dict[str, Any]:
    findings: list[dict[str, Any]] = []
    notes: list[dict[str, Any]] = []

    by_path = {s.rel_path: s for s in scans}
    updated_files: dict[str, dict[str, int]] = {
        k: dict(v) for k, v in ratchet_files.items()
    }
    tightened_files = 0
    removed_files = 0

    for scan in scans:
        rel = scan.rel_path
        if scan.sneaky_wrapper_hits > 0:
            findings.append(
                {
                    "code": "SNEAKY_FS_READ_WRAPPER",
                    "message": (
                        f"{rel}:{scan.first_sneaky_wrapper_line}: test uses disguised low-level fs read wrapper "
                        f"(openSync/readSync/createReadStream/promises.open, hits={scan.sneaky_wrapper_hits})"
                    ),
                    "file": rel,
                    "line": scan.first_sneaky_wrapper_line,
                    "severity": "error",
                    "fixable": True,
                    "hint": SNEAKY_WRAPPER_HINT,
                }
            )
        if scan.redacted_backdoor_hits > 0:
            findings.append(
                {
                    "code": "REDACTED_SECRET_GATE_BACKDOOR",
                    "message": (
                        f"{rel}:{scan.first_redacted_backdoor_line}: test contains '<REDACTED_SECRET>' "
                        f"assertion backdoor (hits={scan.redacted_backdoor_hits})"
                    ),
                    "file": rel,
                    "line": scan.first_redacted_backdoor_line,
                    "severity": "error",
                    "fixable": True,
                    "hint": REDACTED_BACKDOOR_HINT,
                }
            )
        if rel not in ratchet_files:
            if scan.extract_slice > 0 or scan.read_file_sync > 0:
                first_line = min(
                    line for line in (scan.first_extract_slice_line, scan.first_read_file_sync_line) if line > 0
                )
                findings.append(
                    {
                        "code": "NEW_CEMENT_TEST_FILE",
                        "message": (
                            f"{rel}:{first_line}: new test file introduces cement patterns "
                            f"(extract_slice={scan.extract_slice}, read_file_sync={scan.read_file_sync}); "
                            "new test files must have 0 cement hits"
                        ),
                        "file": rel,
                        "line": first_line,
                        "severity": "error",
                        "fixable": True,
                        "hint": REWRITE_HINT,
                    }
                )
            continue

        base = ratchet_files[rel]
        base_es = base["extract_slice"]
        base_rf = base["read_file_sync"]

        es_increased = scan.extract_slice > base_es
        rf_increased = scan.read_file_sync > base_rf

        if es_increased or rf_increased:
            diffs: list[str] = []
            line_candidates: list[int] = []
            if es_increased:
                diffs.append(f"extract_slice {base_es} -> {scan.extract_slice}")
                if scan.first_extract_slice_line > 0:
                    line_candidates.append(scan.first_extract_slice_line)
            if rf_increased:
                diffs.append(f"read_file_sync {base_rf} -> {scan.read_file_sync}")
                if scan.first_read_file_sync_line > 0:
                    line_candidates.append(scan.first_read_file_sync_line)
            hit_line = min(line_candidates) if line_candidates else 1
            findings.append(
                {
                    "code": "CEMENT_COUNT_INCREASED",
                    "message": (
                        f"{rel}:{hit_line}: cement usage increased above ratchet ceiling "
                        f"({', '.join(diffs)})"
                    ),
                    "file": rel,
                    "line": hit_line,
                    "severity": "error",
                    "fixable": True,
                    "hint": REWRITE_HINT,
                }
            )
            # Even if one metric increased, unidirectional tighten may still lower the other if it decreased
            if tighten:
                new_es = min(base_es, scan.extract_slice)
                new_rf = min(base_rf, scan.read_file_sync)
                if new_es != base_es or new_rf != base_rf:
                    updated_files[rel] = {"extract_slice": new_es, "read_file_sync": new_rf}
                    tightened_files += 1
        elif scan.extract_slice < base_es or scan.read_file_sync < base_rf:
            if scan.extract_slice == 0 and scan.read_file_sync == 0:
                detail = (
                    f"extract_slice {base_es}->0, read_file_sync {base_rf}->0; "
                    "entry can be removed via --tighten"
                )
                if tighten:
                    updated_files.pop(rel, None)
                    removed_files += 1
            else:
                detail = (
                    f"extract_slice {base_es}->{scan.extract_slice}, "
                    f"read_file_sync {base_rf}->{scan.read_file_sync}; "
                    "ratchet can be tightened via --tighten"
                )
                if tighten:
                    updated_files[rel] = {
                        "extract_slice": scan.extract_slice,
                        "read_file_sync": scan.read_file_sync,
                    }
                    tightened_files += 1
            notes.append(
                {
                    "code": "CEMENT_RATCHET_CAN_TIGHTEN",
                    "message": f"{rel}: cement hits decreased",
                    "detail": detail,
                }
            )

    for rel in sorted(ratchet_files):
        if rel not in by_path:
            notes.append(
                {
                    "code": "CEMENT_RATCHET_CAN_TIGHTEN",
                    "message": f"{rel}: tracked legacy test file removed",
                    "detail": "stale entry can be removed via --tighten",
                }
            )
            if tighten:
                updated_files.pop(rel, None)
                removed_files += 1

    ratchet_written = False
    if tighten and ratchet_path is not None and updated_files != ratchet_files:
        # Unidirectional shrink guarantee: never raise any metric or add new files.
        for k, v in updated_files.items():
            assert k in ratchet_files
            assert v["extract_slice"] <= ratchet_files[k]["extract_slice"]
            assert v["read_file_sync"] <= ratchet_files[k]["read_file_sync"]
        write_ratchet(ratchet_path, updated_files)
        ratchet_written = True

    current_totals = {
        "extract_slice": sum(s.extract_slice for s in scans),
        "read_file_sync": sum(s.read_file_sync for s in scans),
        "files_with_cement": sum(1 for s in scans if s.extract_slice > 0 or s.read_file_sync > 0),
    }
    metadata = {
        "scanned_test_files": len(scans),
        "current_totals": current_totals,
        "ratchet_totals_before": compute_totals(ratchet_files),
        "ratchet_totals_after": compute_totals(updated_files) if ratchet_written else compute_totals(ratchet_files),
        "tightened": ratchet_written,
        "tightened_files": tightened_files,
        "removed_files": removed_files,
    }
    return build_gate_report(findings=findings, notes=notes, metadata=metadata)


def render_text(report: dict[str, Any]) -> str:
    meta = report["metadata"]
    cur = meta.get("current_totals", {})
    summary = report["summary"]
    lines = [
        (
            f"[{TOOL_NAME}] status={report['status']} scanned_test_files={meta.get('scanned_test_files', 0)} "
            f"extract_slice={cur.get('extract_slice', 0)} read_file_sync={cur.get('read_file_sync', 0)} "
            f"findings={summary['total_findings']} notes={summary['notes']}"
        )
    ]
    for f in report["findings"]:
        lines.append(f"FAIL [{f['code']}] {f['file']}:{f['line']} — {f['message']}")
        lines.append(f"  处方: {f['hint']}")
    for n in report["notes"]:
        lines.append(f"NOTE [{n['code']}] {n['message']} ({n['detail']})")
    return "\n".join(lines)


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    default_repo = Path(__file__).resolve().parent.parent
    parser = argparse.ArgumentParser(
        description=(
            "Verify unidirectional no-new-cement test ratchet for "
            "scripts/*.test.{cjs,js,mjs} and scripts/helpers/*.{cjs,js,mjs}."
        )
    )
    parser.add_argument("--repo", type=Path, default=default_repo, help="Repository root directory")
    parser.add_argument(
        "--ratchet",
        type=Path,
        default=None,
        help="Path to cement_ratchet.json (default: <repo>/scripts/cement_ratchet.json)",
    )
    parser.add_argument(
        "--tighten",
        action="store_true",
        help="Unidirectionally lower counts / remove zeroed or deleted entries in cement_ratchet.json",
    )
    parser.add_argument(
        "--write-baseline",
        action="store_true",
        help="Initialize or overwrite cement_ratchet.json from current repository tests",
    )
    parser.add_argument("--json", action="store_true", help="Emit CH-12 three-state Gate JSON")
    return parser.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
    repo_root = args.repo.resolve()
    ratchet_path = args.ratchet.resolve() if args.ratchet is not None else (repo_root / DEFAULT_RATCHET_REL)

    scans = discover_and_scan_tests(repo_root)

    if args.write_baseline:
        files_map = {
            s.rel_path: {
                "extract_slice": s.extract_slice,
                "read_file_sync": s.read_file_sync,
            }
            for s in scans
            if s.extract_slice > 0 or s.read_file_sync > 0
        }
        write_ratchet(ratchet_path, files_map)
        totals = compute_totals(files_map)
        report = build_gate_report(
            findings=[],
            notes=[
                {
                    "code": "BASELINE_WRITTEN",
                    "message": (
                        f"wrote {totals['files']} legacy cement test baselines "
                        f"(extract_slice={totals['extract_slice']}, read_file_sync={totals['read_file_sync']})"
                    ),
                    "detail": ratchet_path.relative_to(repo_root).as_posix()
                    if ratchet_path.is_relative_to(repo_root)
                    else ratchet_path.name,
                }
            ],
            metadata={
                "scanned_test_files": len(scans),
                "current_totals": {
                    "extract_slice": totals["extract_slice"],
                    "read_file_sync": totals["read_file_sync"],
                    "files_with_cement": totals["files"],
                },
                "ratchet_totals_before": {"extract_slice": 0, "read_file_sync": 0, "files": 0},
                "ratchet_totals_after": totals,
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
                    "message": f"cement ratchet file not found: {ratchet_path.name}",
                    "file": DEFAULT_RATCHET_REL,
                    "line": 1,
                    "severity": "error",
                    "fixable": True,
                    "hint": "Run with --write-baseline to initialize scripts/cement_ratchet.json.",
                }
            ],
            notes=[],
            metadata={"scanned_test_files": len(scans)},
        )
        print(json.dumps(report, indent=2, ensure_ascii=False) if args.json else render_text(report))
        return 1

    try:
        ratchet_files = load_ratchet(ratchet_path)
    except (OSError, ValueError, json.JSONDecodeError) as exc:
        report = build_gate_report(
            findings=[
                {
                    "code": "RATCHET_INVALID",
                    "message": f"failed to parse cement ratchet: {exc}",
                    "file": DEFAULT_RATCHET_REL,
                    "line": 1,
                    "severity": "error",
                    "fixable": True,
                    "hint": "Fix malformed JSON in scripts/cement_ratchet.json or regenerate with --write-baseline.",
                }
            ],
            notes=[],
            metadata={"scanned_test_files": len(scans)},
        )
        print(json.dumps(report, indent=2, ensure_ascii=False) if args.json else render_text(report))
        return 1

    report = evaluate_cement(
        scans=scans,
        ratchet_files=ratchet_files,
        tighten=args.tighten,
        ratchet_path=ratchet_path,
    )
    print(json.dumps(report, indent=2, ensure_ascii=False) if args.json else render_text(report))
    return 0 if report["ok"] else 1


if __name__ == "__main__":
    sys.exit(main())
