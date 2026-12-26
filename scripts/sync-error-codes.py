#!/usr/bin/env python3
"""Single-source-of-truth validator and deterministic renderer for MangaAlpha error codes.

Source of truth: tests/contracts/error_codes/error_codes.json
Rendered output: docs/ERRORCODES.md

Usage:
  python3 scripts/sync-error-codes.py --check
  python3 scripts/sync-error-codes.py --write
"""

from __future__ import annotations

import argparse
import json
import os
from pathlib import Path
import re
import sys
import tempfile
from typing import Any


SCHEMA_VERSION = "1.0"
MANDATORY_LOCALES = ("zh-CN", "en")
RE_ERROR_CODE = re.compile(r"^[A-Z][A-Z0-9_]{1,63}$")
RE_LOCALE_KEY = re.compile(r"^[a-z]{2,3}(?:-[A-Za-z0-9]{2,8})*$")

ALLOWED_TOP_KEYS = frozenset({"schemaVersion", "requiredLocales", "active", "retired"})
ALLOWED_ACTIVE_KEYS = frozenset({"code", "layer", "httpOrScope", "description", "messages"})
ALLOWED_RETIRED_KEYS = frozenset({"code", "retiredSince", "replacement", "reason"})

GENERATED_BANNER = (
    "<!-- GENERATED FROM tests/contracts/error_codes/error_codes.json "
    "BY scripts/sync-error-codes.py --write. DO NOT EDIT DIRECTLY. -->"
)


def _reject_duplicate_keys_pairs_hook(pairs: list[tuple[str, Any]]) -> dict[str, Any]:
    obj: dict[str, Any] = {}
    for key, value in pairs:
        if key in obj:
            raise ValueError(f"duplicate JSON object key: {key!r}")
        obj[key] = value
    return obj


def load_json_strict(path: Path) -> Any:
    raw = path.read_text(encoding="utf-8")
    if not raw.endswith("\n"):
        raise ValueError(f"{path} must end with a trailing newline")
    return json.loads(raw, object_pairs_hook=_reject_duplicate_keys_pairs_hook)


def _check_table_cell_str(value: Any, label: str, *, allow_empty: bool = False) -> list[str]:
    if not isinstance(value, str):
        return [f"{label} must be a string"]
    if not allow_empty and not value.strip():
        return [f"{label} must be a non-empty string"]
    if "\n" in value or "\r" in value:
        return [f"{label} must not contain newline characters"]
    if "|" in value:
        return [f"{label} must not contain pipe '|' characters"]
    return []


def validate_registry(data: Any) -> list[str]:
    errors: list[str] = []
    if not isinstance(data, dict):
        return ["root JSON value must be an object"]

    extra_top = sorted(set(data.keys()) - ALLOWED_TOP_KEYS)
    missing_top = sorted(ALLOWED_TOP_KEYS - set(data.keys()))
    if extra_top:
        errors.append(f"unexpected top-level keys: {extra_top}")
    if missing_top:
        errors.append(f"missing required top-level keys: {missing_top}")

    if data.get("schemaVersion") != SCHEMA_VERSION:
        errors.append(f"schemaVersion must be {SCHEMA_VERSION!r}, got {data.get('schemaVersion')!r}")

    req_locales = data.get("requiredLocales")
    required_locale_list: list[str] = []
    if not isinstance(req_locales, list) or not req_locales:
        errors.append("requiredLocales must be a non-empty list of locale codes")
    else:
        seen_loc: set[str] = set()
        for loc in req_locales:
            if not isinstance(loc, str) or not RE_LOCALE_KEY.match(loc):
                errors.append(f"invalid locale key in requiredLocales: {loc!r}")
                continue
            if loc in seen_loc:
                errors.append(f"duplicate locale in requiredLocales: {loc!r}")
                continue
            seen_loc.add(loc)
            required_locale_list.append(loc)
        for must_loc in MANDATORY_LOCALES:
            if must_loc not in seen_loc:
                errors.append(f"requiredLocales must include {must_loc!r}")

    active = data.get("active")
    retired = data.get("retired")
    if not isinstance(active, list) or len(active) == 0:
        errors.append("active must be a non-empty array")
        active = []
    if not isinstance(retired, list):
        errors.append("retired must be an array")
        retired = []

    active_codes: set[str] = set()
    prev_active_code: str | None = None
    for idx, entry in enumerate(active):
        prefix = f"active[{idx}]"
        if not isinstance(entry, dict):
            errors.append(f"{prefix} must be an object")
            continue
        extra_keys = sorted(set(entry.keys()) - ALLOWED_ACTIVE_KEYS)
        missing_keys = sorted(ALLOWED_ACTIVE_KEYS - set(entry.keys()))
        if extra_keys:
            errors.append(f"{prefix} has unexpected keys {extra_keys} (use decoupled 'messages' map, never flat uiZh/uiEn)")
        if missing_keys:
            errors.append(f"{prefix} missing required keys {missing_keys}")

        code = entry.get("code")
        if not isinstance(code, str) or not RE_ERROR_CODE.match(code):
            errors.append(f"{prefix}.code invalid format: {code!r} (must match ^[A-Z][A-Z0-9_]{{1,63}}$)")
        else:
            if code in active_codes:
                errors.append(f"{prefix}: duplicate active error code {code}")
            active_codes.add(code)
            if prev_active_code is not None and code < prev_active_code:
                errors.append(f"{prefix}: active codes must be sorted ascending ({code!r} after {prev_active_code!r})")
            prev_active_code = code

        errors.extend(_check_table_cell_str(entry.get("layer"), f"{prefix}.layer"))
        errors.extend(_check_table_cell_str(entry.get("httpOrScope"), f"{prefix}.httpOrScope"))
        errors.extend(_check_table_cell_str(entry.get("description"), f"{prefix}.description"))

        messages = entry.get("messages")
        if not isinstance(messages, dict) or not messages:
            errors.append(f"{prefix}.messages must be a non-empty locale->message object")
        else:
            for loc_key, msg_val in messages.items():
                if not isinstance(loc_key, str) or not RE_LOCALE_KEY.match(loc_key):
                    errors.append(f"{prefix}.messages has invalid locale key {loc_key!r}")
                if not isinstance(msg_val, str) or not msg_val.strip():
                    errors.append(f"{prefix}.messages[{loc_key!r}] must be a non-empty string")
                elif "\n" in msg_val or "\r" in msg_val:
                    errors.append(f"{prefix}.messages[{loc_key!r}] must not contain newlines")
            for req_loc in set(required_locale_list) | set(MANDATORY_LOCALES):
                val = messages.get(req_loc)
                if not isinstance(val, str) or not val.strip():
                    errors.append(f"{prefix}.messages missing non-empty required locale {req_loc!r}")

    retired_codes: set[str] = set()
    prev_retired_code: str | None = None
    for idx, entry in enumerate(retired):
        prefix = f"retired[{idx}]"
        if not isinstance(entry, dict):
            errors.append(f"{prefix} must be an object")
            continue
        extra_keys = sorted(set(entry.keys()) - ALLOWED_RETIRED_KEYS)
        missing_keys = sorted(ALLOWED_RETIRED_KEYS - set(entry.keys()))
        if extra_keys:
            errors.append(f"{prefix} has unexpected keys {extra_keys}")
        if missing_keys:
            errors.append(f"{prefix} missing required keys {missing_keys}")

        code = entry.get("code")
        if not isinstance(code, str) or not RE_ERROR_CODE.match(code):
            errors.append(f"{prefix}.code invalid format: {code!r}")
        else:
            if code in retired_codes:
                errors.append(f"{prefix}: duplicate retired tombstone {code}")
            retired_codes.add(code)
            if prev_retired_code is not None and code < prev_retired_code:
                errors.append(f"{prefix}: retired codes must be sorted ascending ({code!r} after {prev_retired_code!r})")
            prev_retired_code = code

        errors.extend(_check_table_cell_str(entry.get("retiredSince"), f"{prefix}.retiredSince"))
        errors.extend(_check_table_cell_str(entry.get("replacement"), f"{prefix}.replacement", allow_empty=True))
        errors.extend(_check_table_cell_str(entry.get("reason"), f"{prefix}.reason"))

    for reused in sorted(active_codes & retired_codes):
        errors.append(f"tombstone reuse violation: {reused} appears in both active and retired")

    return errors


def _format_replacement(replacement: str) -> str:
    clean = replacement.strip()
    if not clean or clean == "-":
        return "-"
    if RE_ERROR_CODE.match(clean):
        return f"`{clean}`"
    return clean


def render_error_codes_markdown(data: dict[str, Any]) -> str:
    lines: list[str] = [
        GENERATED_BANNER,
        "# Machine Error Codes Registry",
        "",
        "This document is the canonical registry of MangaAlpha machine-readable error codes across HTTP API responses (`error` / `code` JSON fields) and structured diagnostics (`diagnostics.Event.Code`).",
        "",
        "## Governance & Tombstone Rules",
        "",
        "1. **Single Source of Truth**: Edit `tests/contracts/error_codes/error_codes.json` and run `python3 scripts/sync-error-codes.py --write` to regenerate this document.",
        "2. **Format**: Every machine error code MUST be uppercase ASCII snake-case matching `^[A-Z][A-Z0-9_]{1,63}$`.",
        "3. **Uniqueness**: Each code may appear only once across the entire registry.",
        "4. **Tombstone Immutability (Never Reuse)**: When an error code is deprecated or removed from production source, move its row from **Active Error Codes** to **Retired Error Codes (Tombstones)** with the retirement reason and replacement code. Retired codes are permanently reserved and MUST NEVER be reused.",
        "5. **Automated Gate**: `internal/diagnostics/errorcodes_gate_test.go` (`TestErrorCodesRegistryGate`) enforces bidirectional alignment between production source code under `internal/` and `cmd/`, `tests/contracts/error_codes/error_codes.json`, and this rendered document.",
        "",
        "## Active Error Codes",
        "",
        "| Code | Layer | HTTP / Scope | Description |",
        "| --- | --- | --- | --- |",
    ]
    for entry in data["active"]:
        lines.append(
            f"| `{entry['code']}` | `{entry['layer']}` | {entry['httpOrScope']} | {entry['description']} |"
        )

    lines.extend([
        "",
        "## Retired Error Codes (Tombstones)",
        "",
        "Retired error codes are permanently sealed here and must never be re-introduced into active code.",
        "",
        "| Code | Retired Since | Replacement | Reason |",
        "| --- | --- | --- | --- |",
    ])
    for entry in data["retired"]:
        lines.append(
            f"| `{entry['code']}` | {entry['retiredSince']} | {_format_replacement(entry['replacement'])} | {entry['reason']} |"
        )

    return "\n".join(lines) + "\n"


def atomic_write_utf8(path: Path, content: str) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    fd, tmp_name = tempfile.mkstemp(prefix=".errorcodes.", suffix=".tmp", dir=str(path.parent))
    try:
        with os.fdopen(fd, "w", encoding="utf-8", newline="\n") as fh:
            fh.write(content)
            fh.flush()
            os.fsync(fh.fileno())
        os.replace(tmp_name, path)
    except Exception:
        try:
            os.unlink(tmp_name)
        except OSError:
            pass
        raise


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        description="Validate tests/contracts/error_codes/error_codes.json and sync docs/ERRORCODES.md."
    )
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--check", action="store_true", help="Verify JSON schema and byte-for-byte docs/ERRORCODES.md parity")
    mode.add_argument("--write", action="store_true", help="Validate JSON and deterministically regenerate docs/ERRORCODES.md")
    parser.add_argument(
        "--repo",
        default=str(Path(__file__).resolve().parents[1]),
        help="Repository root directory (default: parent of scripts/)",
    )
    parser.add_argument(
        "--source",
        default=None,
        help="Path to error_codes.json (default: <repo>/tests/contracts/error_codes/error_codes.json)",
    )
    parser.add_argument(
        "--output",
        default=None,
        help="Path to rendered ERRORCODES.md (default: <repo>/docs/ERRORCODES.md)",
    )
    args = parser.parse_args(argv)

    repo_root = Path(args.repo).resolve()
    src_path = Path(args.source).resolve() if args.source else repo_root / "tests" / "contracts" / "error_codes" / "error_codes.json"
    out_path = Path(args.output).resolve() if args.output else repo_root / "docs" / "ERRORCODES.md"

    if not src_path.is_file():
        print(f"ERROR: missing error codes source file: {src_path}", file=sys.stderr)
        return 1

    try:
        data = load_json_strict(src_path)
    except Exception as exc:
        print(f"ERROR: failed to parse {src_path}: {exc}", file=sys.stderr)
        return 1

    errors = validate_registry(data)
    if errors:
        for err in errors:
            print(f"ERROR: {err}", file=sys.stderr)
        return 1

    rendered = render_error_codes_markdown(data)
    if args.write:
        atomic_write_utf8(out_path, rendered)
        print(
            f"WROTE {out_path} (active={len(data['active'])}, retired={len(data['retired'])}, "
            f"locales={','.join(data['requiredLocales'])})"
        )
        return 0

    if not out_path.is_file():
        print(f"ERROR: missing rendered markdown file: {out_path} (run --write)", file=sys.stderr)
        return 1

    actual = out_path.read_text(encoding="utf-8")
    if actual != rendered:
        print(
            f"ERROR: {out_path} drifted from {src_path}. Run: python3 scripts/sync-error-codes.py --write",
            file=sys.stderr,
        )
        return 1

    print(
        f"OK: {src_path.name} and {out_path.name} are in sync "
        f"(active={len(data['active'])}, retired={len(data['retired'])}, locales={','.join(data['requiredLocales'])})"
    )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
