#!/usr/bin/env python3
"""Manage directory-sharded pass fingerprint seals under docs/invariants/seals/.

Each seal binds a non-test production file or directory to the deterministic
SHA-256 hash of its LF-normalized production file contents, proving that a
directory/file has been audited and has zero cross-layer hidden invariants
(and contains zero INVARIANT(§X.Y) comment anchors).

Subcommands:
  seal   <repo_rel_path> --reason "<explanation>" [--repo-root <dir>]
  unseal <repo_rel_path> [--repo-root <dir>]
  verify [--json] [--repo-root <dir>]
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import sys
from pathlib import Path
from typing import Any

SCHEMA_VERSION = 1
SEALS_REL_DIR = Path("docs") / "invariants" / "seals"

EXCLUDED_DIR_NAMES = frozenset(
    {
        "node_modules",
        "__pycache__",
        "testdata",
        "tests",
        "test",
        "__tests__",
        "androidTest",
        "updatertest",
        "reader_dist",
        "dist",
        "build",
    }
)

EXCLUDED_TEST_SUFFIXES_LOWER = (
    "_test.go",
    ".test.js",
    ".test.jsx",
    ".test.cjs",
    ".test.mjs",
    ".test.ts",
    ".test.tsx",
    ".spec.js",
    ".spec.jsx",
    ".spec.cjs",
    ".spec.mjs",
    ".spec.ts",
    ".spec.tsx",
    ".e2e.py",
    ".e2e.js",
    ".e2e.ts",
    "test.kt",
    "tests.kt",
    "test.java",
    "tests.java",
    "_test.cpp",
    "_test.cc",
    "_test.c",
    "_test.py",
    "_test.sh",
    ".pyc",
    ".pyo",
)


class SymlinkForbiddenError(ValueError):
    """Raised when a sealed target or walked entry is a symbolic link."""


class BoundaryEscapeError(ValueError):
    """Raised when a sealed target resolves outside the repository root."""

PERFUNCTORY_WORDS = frozenset(
    {
        "ok",
        "pass",
        "todo",
        "test",
        "none",
        "wip",
        "fixme",
        "n/a",
        "na",
        "skip",
        "ignore",
        "tbd",
        "placeholder",
        "lgtm",
        "good",
        "fine",
        "yes",
        "no",
        "temp",
        "tmp",
    }
)

RE_SHA256_HEX = re.compile(r"^[0-9a-f]{64}$")
RE_INVARIANT_ANCHOR = re.compile(r"INVARIANT\(§\d+\.\d+(?:,\s*§\d+\.\d+)*\)")
RE_REASON_SPLIT = re.compile(r"[\s\-_.:,;!?/\\|()\[\]{}'\"]+")

STALE_SEAL_GUIDANCE = (
    "生产代码已变更导致 pass 铅封崩断：若新引入跨层契约请执行 unseal 并挂 "
    "// INVARIANT(§X.Y) 入册；若确认仍为自解释无暗坑代码请重跑 seal 刷新铅封"
)


def default_repo_root() -> Path:
    return Path(__file__).resolve().parent.parent


def normalize_rel_path(raw: str) -> str:
    if not isinstance(raw, str):
        raise ValueError("target path must be a string")
    trimmed = raw.strip()
    if not trimmed:
        raise ValueError("target path must be a non-empty repo-relative path")
    if trimmed.startswith("/") or trimmed.startswith("\\") or re.match(r"^[A-Za-z]:", trimmed):
        raise ValueError(f"target path must be repo-relative, got {raw!r}")
    s = trimmed.replace("\\", "/")
    while s.startswith("./"):
        s = s[2:]
    s = s.rstrip("/")
    if not s or s == ".":
        raise ValueError("target path must be a non-empty repo-relative path")
    if s.startswith("/") or re.match(r"^[A-Za-z]:", s):
        raise ValueError(f"target path must be repo-relative, got {raw!r}")
    parts = [p for p in s.split("/") if p]
    if any(p in (".", "..") for p in parts):
        raise ValueError(f"target path must not contain '.' or '..': {raw!r}")
    return "/".join(parts)


def has_excluded_dir_segment(rel_posix: str) -> bool:
    if not rel_posix:
        return False
    parts = rel_posix.split("/")
    for i, seg in enumerate(parts):
        if seg.startswith("."):
            return True
        if seg in EXCLUDED_DIR_NAMES:
            return True
        if i > 0 and parts[i - 1] == "src" and (
            seg.startswith("test") or seg.startswith("androidTest")
        ):
            return True
        if i > 0 and parts[i - 1] == "scripts" and seg == "helpers":
            return True
    return False


def is_excluded_test_filename(basename: str) -> bool:
    if basename.startswith("."):
        return True
    lower = basename.lower()
    if lower == "conftest.py":
        return True
    if lower.startswith("test_") and lower.endswith(".py"):
        return True
    return lower.endswith(EXCLUDED_TEST_SUFFIXES_LOWER)


def is_prod_file_rel(rel_posix: str) -> bool:
    if not rel_posix:
        return False
    parts = rel_posix.split("/")
    basename = parts[-1]
    if is_excluded_test_filename(basename):
        return False
    if len(parts) > 1:
        parent = "/".join(parts[:-1])
        if has_excluded_dir_segment(parent):
            return False
    return True


def expected_shard_filename(target_rel: str, kind: str) -> str:
    if kind == "dir":
        slug = target_rel.replace("/", "__")
    elif kind == "file":
        parent = target_rel.rsplit("/", 1)[0] if "/" in target_rel else ""
        slug = parent.replace("/", "__") if parent else "_root"
    else:
        raise ValueError(f"invalid seal kind: {kind!r}")
    return f"{slug}.json"


def validate_reason(reason: Any) -> str | None:
    if not isinstance(reason, str):
        return "reason must be a string"
    trimmed = reason.strip()
    if len(trimmed) < 8:
        return f"reason must be at least 8 characters (got {len(trimmed)})"
    lower = trimmed.lower()
    if lower in PERFUNCTORY_WORDS:
        return f"reason must not be perfunctory placeholder {trimmed!r}"
    tokens = [tok for tok in RE_REASON_SPLIT.split(lower) if tok]
    if not tokens:
        return "reason must contain meaningful text"
    if all(tok in PERFUNCTORY_WORDS for tok in tokens):
        return f"reason must not consist solely of perfunctory words: {trimmed!r}"
    return None


def normalize_lf_bytes(raw: bytes) -> bytes:
    return raw.replace(b"\r\n", b"\n")


def validate_target_path_on_disk(repo_root: Path, target_rel: str) -> Path:
    real_root = Path(os.path.realpath(repo_root))
    cur = repo_root
    for part in target_rel.split("/"):
        cur = cur / part
        if os.path.islink(cur):
            rel_link = cur.relative_to(repo_root).as_posix()
            raise SymlinkForbiddenError(
                f"symlink is forbidden in sealed target path: {rel_link!r}"
            )
    abs_target = repo_root / Path(*target_rel.split("/"))
    if not abs_target.exists():
        raise FileNotFoundError(target_rel)
    real_target = Path(os.path.realpath(abs_target))
    try:
        real_target.relative_to(real_root)
    except ValueError as exc:
        raise BoundaryEscapeError(
            f"target {target_rel!r} resolves outside repository root"
        ) from exc
    return abs_target


def collect_prod_files_in_dir(repo_root: Path, dir_rel: str) -> list[str]:
    if has_excluded_dir_segment(dir_rel):
        return []
    real_root = Path(os.path.realpath(repo_root))
    abs_dir = validate_target_path_on_disk(repo_root, dir_rel)
    if not abs_dir.is_dir():
        return []
    out: list[str] = []

    def walk(cur_abs: Path, cur_rel: str) -> None:
        with os.scandir(cur_abs) as it:
            entries = sorted(it, key=lambda e: e.name.encode("utf-8"))
        for entry in entries:
            child_rel = f"{cur_rel}/{entry.name}" if cur_rel else entry.name
            child_abs = Path(entry.path)
            if entry.is_symlink() or os.path.islink(entry.path):
                raise SymlinkForbiddenError(
                    f"symlink is forbidden inside sealed directory {dir_rel!r}: {child_rel!r}"
                )
            if entry.is_dir(follow_symlinks=False):
                if has_excluded_dir_segment(child_rel):
                    continue
                walk(child_abs, child_rel)
            elif entry.is_file(follow_symlinks=False):
                real_child = Path(os.path.realpath(child_abs))
                try:
                    real_child.relative_to(real_root)
                except ValueError as exc:
                    raise BoundaryEscapeError(
                        f"file {child_rel!r} resolves outside repository root"
                    ) from exc
                if is_prod_file_rel(child_rel):
                    out.append(child_rel)

    walk(abs_dir, dir_rel)
    out.sort(key=lambda s: s.encode("utf-8"))
    return out


def compute_target_fingerprint(
    repo_root: Path, target_rel: str, kind: str
) -> tuple[str, int, list[str]]:
    abs_target = validate_target_path_on_disk(repo_root, target_rel)
    if kind == "file":
        if not abs_target.is_file():
            raise FileNotFoundError(target_rel)
        if not is_prod_file_rel(target_rel):
            raise ValueError(f"target {target_rel!r} is not a non-test production file")
        data = normalize_lf_bytes(abs_target.read_bytes())
        digest = hashlib.sha256(data).hexdigest()
        return digest, 1, [target_rel]
    if kind == "dir":
        if not abs_target.is_dir():
            raise FileNotFoundError(target_rel)
        if has_excluded_dir_segment(target_rel):
            raise ValueError(f"target directory {target_rel!r} is excluded")
        files = collect_prod_files_in_dir(repo_root, target_rel)
        if not files:
            raise ValueError(
                f"target directory {target_rel!r} contains zero non-test production files"
            )
        prefix = target_rel + "/"
        rel_pairs = sorted(
            ((rel_posix[len(prefix) :], rel_posix) for rel_posix in files),
            key=lambda pair: pair[0].encode("utf-8"),
        )
        h = hashlib.sha256()
        for rel_in_dir, rel_posix in rel_pairs:
            raw = (repo_root / Path(*rel_posix.split("/"))).read_bytes()
            norm = normalize_lf_bytes(raw)
            h.update(rel_in_dir.encode("utf-8"))
            h.update(b"\x00")
            h.update(norm)
            h.update(b"\x00")
        return h.hexdigest(), len(files), [pair[1] for pair in rel_pairs]
    raise ValueError(f"unsupported kind {kind!r}")


def find_invariant_anchors(repo_root: Path, prod_files: list[str]) -> list[str]:
    hits: list[str] = []
    for rel_posix in prod_files:
        raw = (repo_root / Path(*rel_posix.split("/"))).read_bytes()
        text = raw.decode("utf-8", errors="ignore")
        m = RE_INVARIANT_ANCHOR.search(text)
        if m:
            hits.append(f"{rel_posix}: {m.group(0)}")
    return hits


def targets_overlap(a: str, b: str) -> bool:
    if a == b:
        return False
    return a.startswith(b + "/") or b.startswith(a + "/")


def load_all_shards(repo_root: Path) -> list[tuple[str, Path, Any, str | None]]:
    seals_dir = repo_root / SEALS_REL_DIR
    if not seals_dir.exists():
        return []
    shards: list[tuple[str, Path, Any, str | None]] = []
    for entry in sorted(seals_dir.iterdir(), key=lambda p: p.name.encode("utf-8")):
        if not entry.is_file() or not entry.name.endswith(".json"):
            continue
        try:
            data = json.loads(entry.read_text(encoding="utf-8"))
            shards.append((entry.name, entry, data, None))
        except Exception as exc:  # noqa: BLE001
            shards.append((entry.name, entry, None, str(exc)))
    return shards


def verify_seals(repo_root: Path) -> dict[str, Any]:
    shards = load_all_shards(repo_root)
    errors: list[dict[str, str]] = []
    seen_targets: dict[str, str] = {}
    valid_seals: dict[str, dict[str, Any]] = {}

    def add_err(code: str, target: str, shard: str, message: str) -> None:
        errors.append(
            {
                "code": code,
                "target": target,
                "shard": shard,
                "message": message,
            }
        )

    all_entries: list[tuple[str, str, dict[str, Any]]] = []
    for shard_name, _, data, parse_err in shards:
        if parse_err is not None:
            add_err("INVALID_SCHEMA", "", shard_name, f"invalid JSON: {parse_err}")
            continue
        if not isinstance(data, dict):
            add_err("INVALID_SCHEMA", "", shard_name, "shard root must be a JSON object")
            continue
        if data.get("schema_version") != SCHEMA_VERSION:
            add_err(
                "INVALID_SCHEMA",
                "",
                shard_name,
                f"schema_version must be {SCHEMA_VERSION}, got {data.get('schema_version')!r}",
            )
            continue
        seals_obj = data.get("seals")
        if not isinstance(seals_obj, dict) or not seals_obj:
            add_err("INVALID_SCHEMA", "", shard_name, "seals must be a non-empty JSON object")
            continue

        for raw_target in sorted(seals_obj.keys(), key=lambda s: s.encode("utf-8")):
            entry = seals_obj[raw_target]
            try:
                norm_target = normalize_rel_path(raw_target)
            except ValueError as exc:
                add_err("INVALID_SCHEMA", str(raw_target), shard_name, str(exc))
                continue
            if norm_target != raw_target:
                add_err(
                    "INVALID_SCHEMA",
                    raw_target,
                    shard_name,
                    f"target key must be normalized POSIX path {norm_target!r}",
                )
                continue
            if not isinstance(entry, dict):
                add_err("INVALID_SCHEMA", norm_target, shard_name, "seal entry must be a JSON object")
                continue
            if norm_target in seen_targets:
                add_err(
                    "DUPLICATE_TARGET",
                    norm_target,
                    shard_name,
                    f"duplicate seal target already defined in {seen_targets[norm_target]}",
                )
                continue
            seen_targets[norm_target] = shard_name
            all_entries.append((shard_name, norm_target, entry))

    # Overlap check across all loaded targets.
    overlapped_targets: set[str] = set()
    sorted_targets = sorted(seen_targets.keys(), key=lambda s: s.encode("utf-8"))
    for i, t1 in enumerate(sorted_targets):
        for t2 in sorted_targets[i + 1 :]:
            if targets_overlap(t1, t2):
                overlapped_targets.add(t1)
                overlapped_targets.add(t2)
                add_err(
                    "OVERLAPPING_SEALS",
                    t2,
                    seen_targets[t2],
                    f"overlapping seal targets: {t1!r} ({seen_targets[t1]}) and {t2!r} ({seen_targets[t2]})",
                )

    for shard_name, target, entry in all_entries:
        entry_ok = target not in overlapped_targets
        kind = entry.get("kind")
        if kind not in ("dir", "file"):
            add_err("INVALID_SCHEMA", target, shard_name, f"kind must be 'dir' or 'file', got {kind!r}")
            continue

        expected_shard = expected_shard_filename(target, kind)
        if shard_name != expected_shard:
            entry_ok = False
            add_err(
                "SHARD_MISMATCH",
                target,
                shard_name,
                f"target {target!r} ({kind}) must live in shard {expected_shard!r}, found in {shard_name!r}",
            )

        reason = entry.get("reason")
        reason_err = validate_reason(reason)
        if reason_err is not None:
            entry_ok = False
            add_err("INVALID_REASON", target, shard_name, reason_err)

        recorded_sha = entry.get("prod_sha256")
        if not isinstance(recorded_sha, str) or not RE_SHA256_HEX.match(recorded_sha):
            add_err(
                "INVALID_SCHEMA",
                target,
                shard_name,
                f"prod_sha256 must be 64 lowercase hex characters, got {recorded_sha!r}",
            )
            continue

        recorded_count = entry.get("file_count")
        if (
            not isinstance(recorded_count, int)
            or isinstance(recorded_count, bool)
            or recorded_count <= 0
        ):
            add_err(
                "INVALID_SCHEMA",
                target,
                shard_name,
                f"file_count must be a positive integer, got {recorded_count!r}",
            )
            continue
        if kind == "file" and recorded_count != 1:
            add_err(
                "INVALID_SCHEMA",
                target,
                shard_name,
                f"file seal must have file_count == 1, got {recorded_count}",
            )
            continue

        try:
            abs_target = validate_target_path_on_disk(repo_root, target)
        except SymlinkForbiddenError as exc:
            add_err("SYMLINK_FORBIDDEN", target, shard_name, str(exc))
            continue
        except BoundaryEscapeError as exc:
            add_err("INVALID_TARGET", target, shard_name, str(exc))
            continue
        except FileNotFoundError:
            add_err("MISSING_TARGET", target, shard_name, f"sealed target {target!r} does not exist")
            continue
        if kind == "dir" and not abs_target.is_dir():
            add_err("KIND_MISMATCH", target, shard_name, f"sealed target {target!r} declared as dir but is not a directory")
            continue
        if kind == "file" and not abs_target.is_file():
            add_err("KIND_MISMATCH", target, shard_name, f"sealed target {target!r} declared as file but is not a regular file")
            continue

        try:
            actual_sha, actual_count, prod_files = compute_target_fingerprint(repo_root, target, kind)
        except SymlinkForbiddenError as exc:
            add_err("SYMLINK_FORBIDDEN", target, shard_name, str(exc))
            continue
        except BoundaryEscapeError as exc:
            add_err("INVALID_TARGET", target, shard_name, str(exc))
            continue
        except ValueError as exc:
            add_err("NON_PROD_TARGET", target, shard_name, str(exc))
            continue

        anchor_hits = find_invariant_anchors(repo_root, prod_files)
        if anchor_hits:
            entry_ok = False
            add_err(
                "MUTUAL_EXCLUSION",
                target,
                shard_name,
                f"pass 铅封与 INVARIANT(§X.Y) 互斥，请移除铅封或清除锚点: {', '.join(anchor_hits)}",
            )

        if actual_sha != recorded_sha or actual_count != recorded_count:
            entry_ok = False
            add_err(
                "STALE_SEAL",
                target,
                shard_name,
                f"{STALE_SEAL_GUIDANCE} (target={target}, recorded={recorded_sha[:12]}[{recorded_count}], actual={actual_sha[:12]}[{actual_count}])",
            )
            continue

        if entry_ok:
            valid_seals[target] = {
                "kind": kind,
                "file_count": actual_count,
                "prod_sha256": actual_sha,
                "reason": reason.strip() if isinstance(reason, str) else "",
                "shard": shard_name,
            }

    return {
        "ok": len(errors) == 0,
        "seals_dir": SEALS_REL_DIR.as_posix(),
        "shard_count": len(shards),
        "seal_count": len(all_entries),
        "seals": valid_seals,
        "errors": errors,
    }


def cmd_seal(args: argparse.Namespace) -> int:
    repo_root = Path(args.repo_root).resolve() if args.repo_root else default_repo_root()
    try:
        target = normalize_rel_path(args.target)
    except ValueError as exc:
        print(f"ERROR[INVALID_TARGET]: {exc}", file=sys.stderr)
        return 1

    reason_err = validate_reason(args.reason)
    if reason_err is not None:
        print(f"ERROR[INVALID_REASON]: {reason_err}", file=sys.stderr)
        return 1
    clean_reason = args.reason.strip()

    try:
        abs_target = validate_target_path_on_disk(repo_root, target)
    except SymlinkForbiddenError as exc:
        print(f"ERROR[SYMLINK_FORBIDDEN]: {exc}", file=sys.stderr)
        return 1
    except BoundaryEscapeError as exc:
        print(f"ERROR[INVALID_TARGET]: {exc}", file=sys.stderr)
        return 1
    except FileNotFoundError:
        print(f"ERROR[MISSING_TARGET]: target {target!r} does not exist", file=sys.stderr)
        return 1

    if abs_target.is_dir():
        kind = "dir"
    elif abs_target.is_file():
        kind = "file"
    else:
        print(f"ERROR[NON_PROD_TARGET]: target {target!r} is neither a regular file nor a directory", file=sys.stderr)
        return 1

    try:
        digest, file_count, prod_files = compute_target_fingerprint(repo_root, target, kind)
    except SymlinkForbiddenError as exc:
        print(f"ERROR[SYMLINK_FORBIDDEN]: {exc}", file=sys.stderr)
        return 1
    except BoundaryEscapeError as exc:
        print(f"ERROR[INVALID_TARGET]: {exc}", file=sys.stderr)
        return 1
    except ValueError as exc:
        print(f"ERROR[NON_PROD_TARGET]: {exc}", file=sys.stderr)
        return 1

    anchor_hits = find_invariant_anchors(repo_root, prod_files)
    if anchor_hits:
        print(
            f"ERROR[MUTUAL_EXCLUSION]: target {target!r} contains INVARIANT(§X.Y) anchor(s) and cannot be pass-sealed: {', '.join(anchor_hits)}",
            file=sys.stderr,
        )
        return 1

    # Check existing shards for ancestor/descendant overlap (updating the exact same target is allowed).
    shard_name = expected_shard_filename(target, kind)
    for existing_shard, _, data, parse_err in load_all_shards(repo_root):
        if parse_err is not None or not isinstance(data, dict):
            continue
        seals_obj = data.get("seals")
        if not isinstance(seals_obj, dict):
            continue
        for existing_target in seals_obj.keys():
            if existing_target == target and existing_shard != shard_name:
                print(
                    f"ERROR[DUPLICATE_TARGET]: {target!r} already exists in unexpected shard {existing_shard}",
                    file=sys.stderr,
                )
                return 1
            if targets_overlap(target, existing_target):
                print(
                    f"ERROR[OVERLAPPING_SEALS]: target {target!r} overlaps existing seal {existing_target!r} in {existing_shard}",
                    file=sys.stderr,
                )
                return 1

    seals_dir = repo_root / SEALS_REL_DIR
    seals_dir.mkdir(parents=True, exist_ok=True)
    shard_path = seals_dir / shard_name

    payload: dict[str, Any] = {"schema_version": SCHEMA_VERSION, "seals": {}}
    if shard_path.exists():
        loaded = json.loads(shard_path.read_text(encoding="utf-8"))
        if isinstance(loaded, dict) and isinstance(loaded.get("seals"), dict):
            payload["seals"] = dict(loaded["seals"])

    payload["seals"][target] = {
        "file_count": file_count,
        "kind": kind,
        "prod_sha256": digest,
        "reason": clean_reason,
    }
    shard_path.write_text(
        json.dumps(payload, indent=2, ensure_ascii=False, sort_keys=True) + "\n",
        encoding="utf-8",
    )
    print(
        f"SEALED {target} ({kind}, files={file_count}, sha256={digest[:12]}) -> {(SEALS_REL_DIR / shard_name).as_posix()}"
    )
    return 0


def cmd_unseal(args: argparse.Namespace) -> int:
    repo_root = Path(args.repo_root).resolve() if args.repo_root else default_repo_root()
    try:
        target = normalize_rel_path(args.target)
    except ValueError as exc:
        print(f"ERROR[INVALID_TARGET]: {exc}", file=sys.stderr)
        return 1

    found_any = False
    for shard_name, shard_path, data, parse_err in load_all_shards(repo_root):
        if parse_err is not None or not isinstance(data, dict):
            continue
        seals_obj = data.get("seals")
        if not isinstance(seals_obj, dict) or target not in seals_obj:
            continue
        found_any = True
        new_seals = {k: v for k, v in seals_obj.items() if k != target}
        if not new_seals:
            shard_path.unlink()
            print(f"UNSEALED {target} (removed empty shard {(SEALS_REL_DIR / shard_name).as_posix()})")
        else:
            payload = {"schema_version": SCHEMA_VERSION, "seals": new_seals}
            shard_path.write_text(
                json.dumps(payload, indent=2, ensure_ascii=False, sort_keys=True) + "\n",
                encoding="utf-8",
            )
            print(f"UNSEALED {target} (updated {(SEALS_REL_DIR / shard_name).as_posix()})")

    if not found_any:
        print(f"ERROR[NOT_FOUND]: no pass seal found for {target!r}", file=sys.stderr)
        return 1
    return 0


def cmd_verify(args: argparse.Namespace) -> int:
    repo_root = Path(args.repo_root).resolve() if args.repo_root else default_repo_root()
    result = verify_seals(repo_root)
    if args.json:
        print(json.dumps(result, indent=2, ensure_ascii=False, sort_keys=True))
    elif result["ok"]:
        print(
            f"OK: verified {result['seal_count']} pass seal(s) across {result['shard_count']} shard(s) in {result['seals_dir']}"
        )
    else:
        for err in result["errors"]:
            prefix = f"[{err['code']}]"
            loc = err["shard"]
            if err["target"]:
                loc = f"{loc} ({err['target']})"
            print(f"FAIL {prefix} {loc}: {err['message']}", file=sys.stderr)
    return 0 if result["ok"] else 1


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description="Manage directory-sharded pass fingerprint seals under docs/invariants/seals/."
    )
    sub = parser.add_subparsers(dest="command", required=True)

    p_seal = sub.add_parser("seal", help="Create or refresh a pass seal for a production file or directory")
    p_seal.add_argument("target", help="Repo-relative path to a production file or directory")
    p_seal.add_argument("--reason", required=True, help="Substantive reason (>= 8 chars) explaining why zero hidden invariants apply")
    p_seal.add_argument("--repo-root", default=None, help="Override repository root directory (for tests)")
    p_seal.set_defaults(func=cmd_seal)

    p_unseal = sub.add_parser("unseal", help="Remove a pass seal (and delete its shard JSON if empty)")
    p_unseal.add_argument("target", help="Repo-relative path of an existing pass seal")
    p_unseal.add_argument("--repo-root", default=None, help="Override repository root directory (for tests)")
    p_unseal.set_defaults(func=cmd_unseal)

    p_verify = sub.add_parser("verify", help="Verify all pass seals under docs/invariants/seals/*.json")
    p_verify.add_argument("--json", action="store_true", help="Output structured JSON report")
    p_verify.add_argument("--repo-root", default=None, help="Override repository root directory (for tests)")
    p_verify.set_defaults(func=cmd_verify)

    return parser


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    return int(args.func(args))


if __name__ == "__main__":
    sys.exit(main())
