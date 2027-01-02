#!/usr/bin/env python3
# INVARIANT(§6.13)
"""Unidirectional file-size ratchet gate (CH-12 three-state Gate JSON).

Pure Python 3.10+ standard-library static gate enforcing:
  - New / unlisted production source files MUST be <= 1,500 lines.
  - New / unlisted test files MUST be <= 2,000 lines.
  - Existing oversized files listed in scripts/file_size_ratchet.json are
    monotonically shrink-only (never allowed to grow beyond recorded ceiling).
  - Running with `--tighten` lowers ceilings for shrunk files and PHYSICALLY
    DELETES keys once a file drops to <= threshold or is removed.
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


TOOL_NAME = "verify-file-size-ratchet"
SCHEMA_VERSION = 1
DEFAULT_PROD_THRESHOLD = 1500
DEFAULT_TEST_THRESHOLD = 2000
DEFAULT_RATCHET_REL = "scripts/file_size_ratchet.json"

EXCLUDED_DIRS = {
    ".git",
    "vendor",
    "node_modules",
    "dist",
    "build",
    "__pycache__",
    "reader_dist",
    ".gradle",
}
GENERATED_GO_SUFFIXES = ("_generated.go", "_gen.go", ".pb.go")
GENERATED_GO_PREFIXES = ("zz_generated",)
GENERATED_EXACT_RELS = {
    "internal/httpserver/static/ui/app.js",
}
RE_CODE_GENERATED = re.compile(r"//\s*Code generated\b.*\bDO NOT EDIT\.")


@dataclass(frozen=True)
class FileLineStat:
    rel_path: str
    category: str  # "prod" | "test"
    lines: int


def _is_generated_go_header(path: Path) -> bool:
    try:
        with path.open("rb") as fh:
            head = fh.read(512).decode("utf-8", errors="ignore")
    except OSError:
        return False
    return bool(RE_CODE_GENERATED.search(head))


def classify_file(rel_path: str, abs_path: Path) -> str | None:
    """Return 'prod', 'test', or None (ignored) for a repository-relative POSIX path."""
    if rel_path in GENERATED_EXACT_RELS:
        return None
    parts = Path(rel_path).parts
    if any(part in EXCLUDED_DIRS for part in parts):
        return None

    name = abs_path.name
    ext = abs_path.suffix.lower()

    # Go production & test files
    if rel_path.startswith(("cmd/", "internal/", "mobile/")) and ext == ".go":
        if name.endswith("_test.go"):
            return "test"
        if name.endswith(GENERATED_GO_SUFFIXES) or name.startswith(GENERATED_GO_PREFIXES):
            return None
        if _is_generated_go_header(abs_path):
            return None
        return "prod"

    # Embedded web bookshelf JS/CSS under internal/
    if rel_path.startswith("internal/") and ext in (".js", ".css"):
        return "prod"

    # Web reader host TypeScript/TSX
    if rel_path.startswith("web/reader/host/") and ext in (".ts", ".tsx"):
        if name.endswith((".test.ts", ".test.tsx", ".spec.ts", ".spec.tsx", ".d.ts")):
            return None
        return "prod"

    # Android JNI C++ host tests
    if rel_path.startswith("android/app/src/main/jni/tests/") and ext in (".cpp", ".h"):
        return "test"

    # Android unit & instrumented tests
    if rel_path.startswith(("android/app/src/test/", "android/app/src/androidTest/")) and ext in (".kt", ".java"):
        return "test"

    # Android production Kotlin/Java/C++/H (excluding vendored single-header stb_*.h)
    if rel_path.startswith(
        ("android/app/src/main/", "android/app/src/standard/", "android/app/src/eink/")
    ) and ext in (".kt", ".java", ".cpp", ".h"):
        if name.startswith("stb_") and ext == ".h":
            return None
        return "prod"

    # Scripts test suites & shared test helpers
    if rel_path.startswith("scripts/helpers/") and ext in (".cjs", ".js", ".mjs", ".py"):
        return "test"
    if rel_path.startswith("scripts/") and (
        name.endswith(".test.cjs") or (name.startswith("test_") and ext == ".py")
    ):
        return "test"

    return None


def count_lines(path: Path) -> int:
    try:
        return len(path.read_bytes().splitlines())
    except OSError:
        return 0


def scan_repository(repo_root: Path) -> tuple[list[FileLineStat], dict[str, int]]:
    stats: list[FileLineStat] = []
    counts = {"prod": 0, "test": 0}
    scan_roots = ("cmd", "internal", "mobile", "web", "android", "scripts")
    for sub in scan_roots:
        base = repo_root / sub
        if not base.is_dir():
            continue
        for dirpath, dirnames, filenames in os.walk(base):
            dirnames[:] = sorted(d for d in dirnames if d not in EXCLUDED_DIRS)
            dp = Path(dirpath)
            for fname in sorted(filenames):
                abs_p = dp / fname
                rel = abs_p.relative_to(repo_root).as_posix()
                cat = classify_file(rel, abs_p)
                if cat is None:
                    continue
                counts[cat] += 1
                stats.append(FileLineStat(rel_path=rel, category=cat, lines=count_lines(abs_p)))
    stats.sort(key=lambda s: s.rel_path)
    return stats, counts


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


def _threshold_for(category: str, prod_threshold: int, test_threshold: int) -> int:
    return prod_threshold if category == "prod" else test_threshold


def _remediation_hint(rel_path: str, category: str, threshold: int, *, is_ratcheted: bool) -> str:
    if category == "test":
        if is_ratcheted:
            return (
                f"严禁继续往超标老测试文件 `{rel_path}` 末尾追贴新测试；"
                f"请按功能子域新建独立小测试文件（`*_test.go` / `*.test.cjs` / `test_*.py`，单文件 <= {threshold} 行）。"
            )
        return (
            f"新建测试文件超限（上限 {threshold} 行）；"
            "请按功能子域拆分为多个聚焦单测文件，避免膨胀为巨无霸单测。"
        )
    if is_ratcheted:
        return (
            f"严禁继续往存量超标生产文件 `{rel_path}` 追加新业务；"
            f"请按单一业务语义 / 页面 / 组件职责拆出独立子模块（单文件 <= {threshold} 行，严禁序号拼盘大杂烩）。"
        )
    return (
        f"新建生产源文件超限（上限 {threshold} 行）；"
        "请按单一业务语义 / 页面 / 组件职责拆分为独立模块（严禁按序号拼凑无关业务大杂烩）。"
    )


def load_ratchet(ratchet_path: Path) -> dict[str, Any]:
    data = json.loads(ratchet_path.read_text(encoding="utf-8"))
    if not isinstance(data, dict):
        raise ValueError("ratchet root must be a JSON object")
    prod_t = int(data.get("prod_threshold", DEFAULT_PROD_THRESHOLD))
    test_t = int(data.get("test_threshold", DEFAULT_TEST_THRESHOLD))
    raw_entries = data.get("entries")
    if not isinstance(raw_entries, dict):
        raise ValueError("ratchet 'entries' must be a JSON object")
    entries: dict[str, dict[str, Any]] = {}
    for rel, spec in raw_entries.items():
        if not isinstance(rel, str) or not rel.strip():
            raise ValueError(f"invalid ratchet entry key: {rel!r}")
        if isinstance(spec, int):
            entries[rel] = {"category": "prod", "max_lines": int(spec)}
        elif isinstance(spec, dict) and isinstance(spec.get("max_lines"), int):
            cat = str(spec.get("category") or "prod")
            if cat not in ("prod", "test"):
                raise ValueError(f"invalid category for {rel}: {cat!r}")
            entries[rel] = {"category": cat, "max_lines": int(spec["max_lines"])}
        else:
            raise ValueError(f"invalid ratchet entry spec for {rel}: {spec!r}")
    return {
        "schema_version": int(data.get("schema_version", SCHEMA_VERSION)),
        "prod_threshold": prod_t,
        "test_threshold": test_t,
        "entries": entries,
    }


def write_ratchet(
    ratchet_path: Path,
    prod_threshold: int,
    test_threshold: int,
    entries: dict[str, dict[str, Any]],
) -> None:
    ratchet_path.parent.mkdir(parents=True, exist_ok=True)
    ordered = {k: entries[k] for k in sorted(entries.keys())}
    payload = {
        "schema_version": SCHEMA_VERSION,
        "prod_threshold": prod_threshold,
        "test_threshold": test_threshold,
        "entries": ordered,
    }
    ratchet_path.write_text(json.dumps(payload, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")


def _entries_from_stats(
    stats: list[FileLineStat],
    prod_threshold: int,
    test_threshold: int,
) -> dict[str, dict[str, Any]]:
    out: dict[str, dict[str, Any]] = {}
    for st in stats:
        limit = _threshold_for(st.category, prod_threshold, test_threshold)
        if st.lines > limit:
            out[st.rel_path] = {"category": st.category, "max_lines": st.lines}
    return out


def evaluate_ratchet(
    *,
    stats: list[FileLineStat],
    ratchet_entries: dict[str, dict[str, Any]],
    prod_threshold: int,
    test_threshold: int,
    scanned_counts: dict[str, int],
    tighten: bool,
    ratchet_path: Path,
) -> dict[str, Any]:
    findings: list[dict[str, Any]] = []
    notes: list[dict[str, Any]] = []
    updated_entries: dict[str, dict[str, Any]] = {k: dict(v) for k, v in ratchet_entries.items()}
    stat_by_rel = {s.rel_path: s for s in stats}
    tightened_count = 0
    removed_count = 0

    for st in stats:
        limit = _threshold_for(st.category, prod_threshold, test_threshold)
        entry = ratchet_entries.get(st.rel_path)
        if entry is None:
            if st.lines > limit:
                findings.append({
                    "code": "NEW_FILE_OVER_LIMIT",
                    "severity": "error",
                    "fixable": True,
                    "file": st.rel_path,
                    "line": 1,
                    "category": st.category,
                    "lines": st.lines,
                    "limit": limit,
                    "message": (
                        f"{st.category} file `{st.rel_path}` has {st.lines} lines, "
                        f"exceeding new-file cap {limit}"
                    ),
                    "hint": _remediation_hint(st.rel_path, st.category, limit, is_ratcheted=False),
                })
            continue

        ceiling = int(entry["max_lines"])
        if st.lines > ceiling:
            findings.append({
                "code": "RATCHET_EXCEEDED",
                "severity": "error",
                "fixable": True,
                "file": st.rel_path,
                "line": 1,
                "category": st.category,
                "lines": st.lines,
                "limit": ceiling,
                "threshold": limit,
                "message": (
                    f"{st.category} file `{st.rel_path}` grew to {st.lines} lines, "
                    f"exceeding unidirectional ratchet ceiling {ceiling} (target <= {limit})"
                ),
                "hint": _remediation_hint(st.rel_path, st.category, limit, is_ratcheted=True),
            })
        elif st.lines <= limit:
            if tighten:
                updated_entries.pop(st.rel_path, None)
                removed_count += 1
                notes.append({
                    "code": "RATCHET_REMOVED",
                    "message": f"removed `{st.rel_path}` from ratchet ({ceiling} -> {st.lines} <= {limit})",
                    "detail": st.rel_path,
                })
            else:
                notes.append({
                    "code": "RATCHET_REMOVAL_CANDIDATE",
                    "message": f"`{st.rel_path}` dropped to {st.lines} <= {limit}; run --tighten to delete key",
                    "detail": f"{ceiling} -> {st.lines}",
                })
        elif st.lines < ceiling:
            if tighten:
                updated_entries[st.rel_path] = {"category": st.category, "max_lines": st.lines}
                tightened_count += 1
                notes.append({
                    "code": "RATCHET_TIGHTENED",
                    "message": f"tightened `{st.rel_path}` ceiling {ceiling} -> {st.lines}",
                    "detail": st.rel_path,
                })
            else:
                notes.append({
                    "code": "RATCHET_TIGHTEN_CANDIDATE",
                    "message": f"`{st.rel_path}` shrunk {ceiling} -> {st.lines}; run --tighten to lock lower ceiling",
                    "detail": f"{ceiling} -> {st.lines}",
                })

    # Clean up deleted / no-longer-scanned files from ratchet
    for rel in sorted(ratchet_entries.keys()):
        if rel not in stat_by_rel:
            if tighten:
                updated_entries.pop(rel, None)
                removed_count += 1
                notes.append({
                    "code": "RATCHET_REMOVED_DELETED",
                    "message": f"removed deleted file `{rel}` from ratchet",
                    "detail": rel,
                })
            else:
                notes.append({
                    "code": "RATCHET_REMOVAL_CANDIDATE",
                    "message": f"ratcheted file `{rel}` no longer exists; run --tighten to delete stale key",
                    "detail": rel,
                })

    ratchet_written = False
    if tighten and (tightened_count > 0 or removed_count > 0):
        write_ratchet(ratchet_path, prod_threshold, test_threshold, updated_entries)
        ratchet_written = True

    return build_gate_report(
        findings=findings,
        notes=notes,
        metadata={
            "prod_threshold": prod_threshold,
            "test_threshold": test_threshold,
            "scanned_prod_files": scanned_counts["prod"],
            "scanned_test_files": scanned_counts["test"],
            "scanned_total_files": scanned_counts["prod"] + scanned_counts["test"],
            "ratchet_entries_before": len(ratchet_entries),
            "ratchet_entries_after": len(updated_entries) if tighten else len(ratchet_entries),
            "tightened_count": tightened_count,
            "removed_count": removed_count,
            "ratchet_written": ratchet_written,
        },
    )


def render_text(report: dict[str, Any]) -> str:
    meta = report.get("metadata", {})
    summary = report["summary"]
    lines = [
        (
            f"[{TOOL_NAME}] status={report['status']} "
            f"scanned={meta.get('scanned_total_files', 0)} "
            f"(prod={meta.get('scanned_prod_files', 0)}/{meta.get('prod_threshold', DEFAULT_PROD_THRESHOLD)}L, "
            f"test={meta.get('scanned_test_files', 0)}/{meta.get('test_threshold', DEFAULT_TEST_THRESHOLD)}L) "
            f"ratchet_entries={meta.get('ratchet_entries_after', 0)} "
            f"findings={summary['total_findings']} notes={summary['notes']}"
        )
    ]
    for f in report["findings"]:
        lines.append(f"FAIL [{f['code']}] {f['file']} ({f.get('lines')}/{f.get('limit')}L) — {f['message']}")
        lines.append(f"  处方: {f['hint']}")
    if report["notes"]:
        lines.append(f"Notes ({len(report['notes'])}):")
        for n in report["notes"][:20]:
            lines.append(f"  - [{n['code']}] {n['message']}")
        if len(report["notes"]) > 20:
            lines.append(f"  ... and {len(report['notes']) - 20} more")
    return "\n".join(lines)


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    default_repo = Path(__file__).resolve().parent.parent
    parser = argparse.ArgumentParser(
        description="Verify unidirectional file-size ratchet for production (<=1500L) and test (<=2000L) files."
    )
    parser.add_argument("--repo", type=Path, default=default_repo, help="Repository root directory")
    parser.add_argument(
        "--ratchet",
        type=Path,
        default=None,
        help="Path to file_size_ratchet.json (default: <repo>/scripts/file_size_ratchet.json)",
    )
    parser.add_argument(
        "--prod-threshold",
        type=int,
        default=None,
        help=f"Maximum lines for new/unlisted production files (default: ratchet JSON or {DEFAULT_PROD_THRESHOLD})",
    )
    parser.add_argument(
        "--test-threshold",
        type=int,
        default=None,
        help=f"Maximum lines for new/unlisted test files (default: ratchet JSON or {DEFAULT_TEST_THRESHOLD})",
    )
    parser.add_argument(
        "--tighten",
        action="store_true",
        help="Unidirectionally lower ceilings and physically delete keys <= threshold or deleted",
    )
    parser.add_argument(
        "--init-if-missing",
        action="store_true",
        help="Initialize file_size_ratchet.json if absent (never raises existing ceilings)",
    )
    parser.add_argument(
        "--write-baseline",
        action="store_true",
        help="Explicitly initialize/overwrite file_size_ratchet.json from current repository line counts",
    )
    parser.add_argument("--json", action="store_true", help="Emit CH-12 three-state Gate JSON")
    return parser.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
    repo_root = args.repo.resolve()
    ratchet_path = args.ratchet.resolve() if args.ratchet is not None else (repo_root / DEFAULT_RATCHET_REL)

    stats, scanned_counts = scan_repository(repo_root)

    if args.write_baseline or (args.init_if_missing and not ratchet_path.is_file()):
        prod_t = args.prod_threshold if args.prod_threshold is not None else DEFAULT_PROD_THRESHOLD
        test_t = args.test_threshold if args.test_threshold is not None else DEFAULT_TEST_THRESHOLD
        entries = _entries_from_stats(stats, prod_t, test_t)
        write_ratchet(ratchet_path, prod_t, test_t, entries)
        report = build_gate_report(
            findings=[],
            notes=[
                {
                    "code": "BASELINE_WRITTEN",
                    "message": f"wrote {len(entries)} ratchet entries (prod>{prod_t}L, test>{test_t}L)",
                    "detail": ratchet_path.relative_to(repo_root).as_posix()
                    if ratchet_path.is_relative_to(repo_root)
                    else ratchet_path.name,
                }
            ],
            metadata={
                "prod_threshold": prod_t,
                "test_threshold": test_t,
                "scanned_prod_files": scanned_counts["prod"],
                "scanned_test_files": scanned_counts["test"],
                "scanned_total_files": scanned_counts["prod"] + scanned_counts["test"],
                "ratchet_entries_before": 0,
                "ratchet_entries_after": len(entries),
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
                    "severity": "error",
                    "fixable": True,
                    "file": DEFAULT_RATCHET_REL,
                    "line": 1,
                    "message": f"file size ratchet not found: {ratchet_path.name}",
                    "hint": "Run with --init-if-missing or --write-baseline to initialize scripts/file_size_ratchet.json.",
                }
            ],
            notes=[],
            metadata={
                "scanned_prod_files": scanned_counts["prod"],
                "scanned_test_files": scanned_counts["test"],
                "scanned_total_files": scanned_counts["prod"] + scanned_counts["test"],
            },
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
                    "severity": "error",
                    "fixable": True,
                    "file": DEFAULT_RATCHET_REL,
                    "line": 1,
                    "message": f"failed to parse file size ratchet: {exc}",
                    "hint": "Fix malformed JSON in scripts/file_size_ratchet.json or regenerate with --write-baseline.",
                }
            ],
            notes=[],
            metadata={
                "scanned_prod_files": scanned_counts["prod"],
                "scanned_test_files": scanned_counts["test"],
                "scanned_total_files": scanned_counts["prod"] + scanned_counts["test"],
            },
        )
        print(json.dumps(report, indent=2, ensure_ascii=False) if args.json else render_text(report))
        return 1

    prod_t = args.prod_threshold if args.prod_threshold is not None else ratchet_data["prod_threshold"]
    test_t = args.test_threshold if args.test_threshold is not None else ratchet_data["test_threshold"]
    report = evaluate_ratchet(
        stats=stats,
        ratchet_entries=ratchet_data["entries"],
        prod_threshold=prod_t,
        test_threshold=test_t,
        scanned_counts=scanned_counts,
        tighten=args.tighten,
        ratchet_path=ratchet_path,
    )
    print(json.dumps(report, indent=2, ensure_ascii=False) if args.json else render_text(report))
    return 0 if report["ok"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
