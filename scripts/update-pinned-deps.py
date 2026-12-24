#!/usr/bin/env python3
"""On-demand supply-chain pin auditor & updater for GitHub Actions and Dockerfile.

Replaces automated Dependabot PR noise with explicit, verifiable, standard-library
commands:
  - `--check` (default): list every external GitHub Action SHA pin and Dockerfile
    base image `@sha256:` pin, validate format/consistency, and (unless `--offline`)
    check GitHub API & Docker Registry v2 for newer commits or multi-arch digests.
  - `--apply`: resolve latest 40-char commit SHAs (following annotated tags) and
    multi-arch (`linux/amd64` + `linux/arm64`) OCI image index digests, then update
    workflow YAML files and `Dockerfile` in-place while preserving formatting.
"""

from __future__ import annotations

import argparse
from dataclasses import asdict, dataclass
import hashlib
import json
import os
from pathlib import Path
import re
import sys
import urllib.error
import urllib.parse
import urllib.request
from typing import Callable, Dict, Iterable, List, Optional, Sequence, Tuple

HEX40_RE = re.compile(r"^[0-9a-f]{40}$")
SHA256_RE = re.compile(r"^sha256:[0-9a-f]{64}$")
USES_LINE_RE = re.compile(r"^(\s*(?:-\s*)?uses:\s*)([^\r\n]+?)(\r?\n?)$")
ACTION_PIN_RE = re.compile(
    r"^(?P<action>[A-Za-z0-9_.-]+/[A-Za-z0-9_./-]+)@(?P<ref>[^\s#]+)(?:\s+#\s*(?P<comment>\S+)(?P<rest>.*))?$"
)
FROM_LINE_RE = re.compile(r"^(\s*FROM\s+)([^\r\n]+?)(\r?\n?)$", re.IGNORECASE)
IMAGE_PIN_RE = re.compile(
    r"^(?P<image>[a-z0-9./_-]+):(?P<tag>[A-Za-z0-9._-]+)(?:@(?P<digest>sha256:[0-9a-fA-F]+))?$"
)
BEARER_PARAM_RE = re.compile(r'([a-zA-Z0-9_-]+)="([^"]*)"')

MULTIARCH_ACCEPT = ", ".join(
    [
        "application/vnd.oci.image.index.v1+json",
        "application/vnd.docker.distribution.manifest.list.v2+json",
        "application/vnd.oci.image.manifest.v1+json",
        "application/vnd.docker.distribution.manifest.v2+json",
    ]
)
REQUIRED_PLATFORMS = {("linux", "amd64"), ("linux", "arm64")}
DEFAULT_GITHUB_API_URL = "https://api.github.com"
DEFAULT_TIMEOUT_SECONDS = 20.0
USER_AGENT = "MangaAlpha-UpdatePinnedDeps/1.0"


@dataclass
class ActionPin:
    file: str
    line: int
    action: str
    repo: str
    current_ref: str
    tag_comment: str
    valid: bool
    error: str = ""
    latest_sha: str = ""

    @property
    def outdated(self) -> bool:
        return bool(self.valid and self.latest_sha and self.latest_sha != self.current_ref)


@dataclass
class DockerPin:
    file: str
    line: int
    image: str
    tag: str
    current_digest: str
    valid: bool
    error: str = ""
    latest_digest: str = ""

    @property
    def outdated(self) -> bool:
        return bool(self.valid and self.latest_digest and self.latest_digest != self.current_digest)


def action_to_repo(action: str) -> str:
    parts = action.split("/")
    if len(parts) < 2:
        return action
    return f"{parts[0]}/{parts[1]}"


def parse_workflow_actions(repo_root: Path) -> List[ActionPin]:
    workflows_dir = repo_root / ".github" / "workflows"
    if not workflows_dir.is_dir():
        return []
    files = sorted(
        p for p in workflows_dir.iterdir() if p.is_file() and p.suffix in {".yml", ".yaml"}
    )
    pins: List[ActionPin] = []
    for wf_path in files:
        rel = wf_path.relative_to(repo_root).as_posix()
        text = wf_path.read_text(encoding="utf-8")
        for idx, line in enumerate(text.splitlines(keepends=True), start=1):
            stripped = line.lstrip()
            if stripped.startswith("#"):
                continue
            m = USES_LINE_RE.match(line)
            if not m:
                continue
            raw_spec = m.group(2).strip()
            if raw_spec.startswith("./") or raw_spec.startswith('"./') or raw_spec.startswith("'./"):
                continue
            am = ACTION_PIN_RE.match(raw_spec)
            if not am:
                pins.append(
                    ActionPin(
                        file=rel,
                        line=idx,
                        action=raw_spec,
                        repo="",
                        current_ref="",
                        tag_comment="",
                        valid=False,
                        error=f"unparseable external uses spec: {raw_spec}",
                    )
                )
                continue
            action = am.group("action")
            ref = am.group("ref")
            comment = (am.group("comment") or "").strip()
            repo = action_to_repo(action)
            errors: List[str] = []
            if not HEX40_RE.match(ref):
                errors.append(f"ref '{ref}' is not a 40-char lowercase commit SHA")
            if not comment:
                errors.append("missing '# <version>' comment for on-demand refresh")
            pins.append(
                ActionPin(
                    file=rel,
                    line=idx,
                    action=action,
                    repo=repo,
                    current_ref=ref,
                    tag_comment=comment,
                    valid=len(errors) == 0,
                    error="; ".join(errors),
                )
            )
    return pins


def parse_dockerfile_images(repo_root: Path) -> List[DockerPin]:
    dockerfile = repo_root / "Dockerfile"
    if not dockerfile.is_file():
        return []
    rel = dockerfile.relative_to(repo_root).as_posix()
    text = dockerfile.read_text(encoding="utf-8")
    pins: List[DockerPin] = []
    defined_stages: set[str] = set()

    for idx, line in enumerate(text.splitlines(keepends=True), start=1):
        stripped = line.lstrip()
        if stripped.startswith("#"):
            continue
        m = FROM_LINE_RE.match(line)
        if not m:
            continue
        rest = m.group(2).split("#", 1)[0].strip()
        tokens = rest.split()
        image_token = ""
        stage_alias = ""
        i = 0
        while i < len(tokens):
            tok = tokens[i]
            if not image_token:
                if tok.startswith("--"):
                    i += 1
                    continue
                image_token = tok
            elif tok.upper() == "AS" and i + 1 < len(tokens):
                stage_alias = tokens[i + 1].lower()
                break
            i += 1

        if stage_alias:
            defined_stages.add(stage_alias)

        if not image_token:
            pins.append(
                DockerPin(
                    file=rel,
                    line=idx,
                    image="",
                    tag="",
                    current_digest="",
                    valid=False,
                    error="empty FROM instruction",
                )
            )
            continue

        if image_token.lower() in defined_stages and image_token.lower() != stage_alias:
            # Multi-stage reference to an earlier build stage.
            continue

        if "${" in rest:
            pins.append(
                DockerPin(
                    file=rel,
                    line=idx,
                    image=image_token,
                    tag="",
                    current_digest="",
                    valid=False,
                    error=f"forbidden variable interpolation in FROM line: {rest}",
                )
            )
            continue

        im = IMAGE_PIN_RE.match(image_token)
        if not im:
            pins.append(
                DockerPin(
                    file=rel,
                    line=idx,
                    image=image_token,
                    tag="",
                    current_digest="",
                    valid=False,
                    error=f"FROM image must pin <image>:<tag>@sha256:<64hex>, got '{image_token}'",
                )
            )
            continue

        image = im.group("image")
        tag = im.group("tag")
        digest = im.group("digest") or ""
        valid = bool(SHA256_RE.match(digest))
        err = "" if valid else f"missing or invalid lowercase @sha256:<64hex> digest on '{image}:{tag}'"
        pins.append(
            DockerPin(
                file=rel,
                line=idx,
                image=image,
                tag=tag,
                current_digest=digest,
                valid=valid,
                error=err,
            )
        )
    return pins


def check_action_consistency(pins: Sequence[ActionPin]) -> List[str]:
    seen: Dict[Tuple[str, str], Tuple[str, str, int]] = {}
    drifts: List[str] = []
    for pin in pins:
        if not pin.valid:
            continue
        key = (pin.repo, pin.tag_comment)
        prev = seen.get(key)
        if prev is None:
            seen[key] = (pin.current_ref, pin.file, pin.line)
        elif prev[0] != pin.current_ref:
            drifts.append(
                f"inconsistent SHA for {pin.repo} ({pin.tag_comment}): "
                f"{prev[1]}:{prev[2]} has {prev[0]}, {pin.file}:{pin.line} has {pin.current_ref}"
            )
    return drifts


def split_docker_image(image: str) -> Tuple[str, str]:
    parts = image.split("/")
    if len(parts) == 1:
        return "registry-1.docker.io", f"library/{image}"
    first = parts[0]
    if "." in first or ":" in first or first == "localhost":
        return first, "/".join(parts[1:])
    return "registry-1.docker.io", image


def _http_get_json(
    url: str,
    headers: Optional[Dict[str, str]] = None,
    timeout: float = DEFAULT_TIMEOUT_SECONDS,
) -> Tuple[int, Dict[str, str], bytes]:
    req_headers = {"User-Agent": USER_AGENT}
    if headers:
        req_headers.update(headers)
    req = urllib.request.Request(url, headers=req_headers, method="GET")
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            resp_headers = {k.lower(): v for k, v in resp.headers.items()}
            return resp.status, resp_headers, resp.read()
    except urllib.error.HTTPError as exc:
        resp_headers = {k.lower(): v for k, v in exc.headers.items()} if exc.headers else {}
        body = exc.read() if hasattr(exc, "read") else b""
        return exc.code, resp_headers, body


def resolve_github_tag_sha(
    repo: str,
    tag: str,
    *,
    api_base: str = DEFAULT_GITHUB_API_URL,
    token: str = "",
    timeout: float = DEFAULT_TIMEOUT_SECONDS,
) -> str:
    base = api_base.rstrip("/")
    headers = {
        "Accept": "application/vnd.github+json",
        "X-GitHub-Api-Version": "2022-11-28",
    }
    if token:
        headers["Authorization"] = f"Bearer {token}"

    encoded_tag = urllib.parse.quote(tag, safe="/")
    ref_url = f"{base}/repos/{repo}/git/ref/tags/{encoded_tag}"
    status, _, body = _http_get_json(ref_url, headers=headers, timeout=timeout)
    if status != 200:
        raise RuntimeError(f"GitHub API HTTP {status} resolving {repo}@{tag}")
    try:
        payload = json.loads(body.decode("utf-8"))
    except (UnicodeDecodeError, json.JSONDecodeError) as exc:
        raise RuntimeError(f"GitHub API invalid JSON for {repo}@{tag}: {exc}") from exc

    obj = payload.get("object") if isinstance(payload, dict) else None
    if not isinstance(obj, dict):
        raise RuntimeError(f"GitHub API missing object field for {repo}@{tag}")

    obj_type = str(obj.get("type") or "")
    obj_sha = str(obj.get("sha") or "")
    obj_url = str(obj.get("url") or "")

    hops = 0
    while obj_type == "tag":
        hops += 1
        if hops > 5:
            raise RuntimeError(f"GitHub API tag dereference loop for {repo}@{tag}")
        tag_url = obj_url if obj_url.startswith(("http://", "https://")) else f"{base}/repos/{repo}/git/tags/{obj_sha}"
        t_status, _, t_body = _http_get_json(tag_url, headers=headers, timeout=timeout)
        if t_status != 200:
            raise RuntimeError(f"GitHub API HTTP {t_status} dereferencing annotated tag {repo}@{tag}")
        try:
            tag_payload = json.loads(t_body.decode("utf-8"))
        except (UnicodeDecodeError, json.JSONDecodeError) as exc:
            raise RuntimeError(f"GitHub API invalid tag JSON for {repo}@{tag}: {exc}") from exc
        next_obj = tag_payload.get("object") if isinstance(tag_payload, dict) else None
        if not isinstance(next_obj, dict):
            raise RuntimeError(f"GitHub API missing dereferenced object for {repo}@{tag}")
        obj_type = str(next_obj.get("type") or "")
        obj_sha = str(next_obj.get("sha") or "")
        obj_url = str(next_obj.get("url") or "")

    if obj_type != "commit" or not HEX40_RE.match(obj_sha):
        raise RuntimeError(f"GitHub API resolved non-commit ref ({obj_type}:{obj_sha}) for {repo}@{tag}")
    return obj_sha


def _parse_bearer_challenge(header_val: str) -> Dict[str, str]:
    if not header_val.lower().startswith("bearer "):
        return {}
    return {k.lower(): v for k, v in BEARER_PARAM_RE.findall(header_val[7:])}


def _fetch_registry_bearer_token(
    challenge: Dict[str, str],
    *,
    timeout: float = DEFAULT_TIMEOUT_SECONDS,
) -> str:
    realm = challenge.get("realm", "")
    if not realm.startswith(("http://", "https://")):
        raise RuntimeError("Docker Registry Bearer challenge missing valid realm URL")
    query_params: List[Tuple[str, str]] = []
    if challenge.get("service"):
        query_params.append(("service", challenge["service"]))
    if challenge.get("scope"):
        query_params.append(("scope", challenge["scope"]))
    sep = "&" if "?" in realm else "?"
    token_url = f"{realm}{sep}{urllib.parse.urlencode(query_params)}" if query_params else realm
    status, _, body = _http_get_json(token_url, timeout=timeout)
    if status != 200:
        raise RuntimeError(f"Docker Registry token endpoint returned HTTP {status}")
    try:
        payload = json.loads(body.decode("utf-8"))
    except (UnicodeDecodeError, json.JSONDecodeError) as exc:
        raise RuntimeError(f"Docker Registry token endpoint returned invalid JSON: {exc}") from exc
    token = payload.get("token") or payload.get("access_token") or ""
    if not isinstance(token, str) or not token:
        raise RuntimeError("Docker Registry token endpoint omitted token")
    return token


def resolve_docker_multiarch_digest(
    image: str,
    tag: str,
    *,
    registry_override: str = "",
    timeout: float = DEFAULT_TIMEOUT_SECONDS,
) -> str:
    registry, repository = split_docker_image(image)
    if registry_override:
        base_url = registry_override.rstrip("/")
    else:
        base_url = f"https://{registry}"
    manifest_url = f"{base_url}/v2/{repository}/manifests/{urllib.parse.quote(tag, safe='')}"
    headers = {"Accept": MULTIARCH_ACCEPT}

    status, resp_headers, body = _http_get_json(manifest_url, headers=headers, timeout=timeout)
    if status == 401:
        challenge = _parse_bearer_challenge(resp_headers.get("www-authenticate", ""))
        if not challenge:
            raise RuntimeError(f"Docker Registry HTTP 401 without Bearer challenge for {image}:{tag}")
        bearer = _fetch_registry_bearer_token(challenge, timeout=timeout)
        headers["Authorization"] = f"Bearer {bearer}"
        status, resp_headers, body = _http_get_json(manifest_url, headers=headers, timeout=timeout)

    if status != 200:
        raise RuntimeError(f"Docker Registry HTTP {status} resolving {image}:{tag}")

    computed_digest = f"sha256:{hashlib.sha256(body).hexdigest()}"
    header_digest = resp_headers.get("docker-content-digest", "").strip()
    if header_digest:
        if not SHA256_RE.match(header_digest):
            raise RuntimeError(f"Docker Registry invalid Docker-Content-Digest '{header_digest}' for {image}:{tag}")
        if header_digest != computed_digest:
            raise RuntimeError(
                f"Docker Registry digest mismatch for {image}:{tag}: header={header_digest} computed={computed_digest}"
            )
        digest = header_digest
    else:
        digest = computed_digest

    try:
        manifest = json.loads(body.decode("utf-8"))
    except (UnicodeDecodeError, json.JSONDecodeError) as exc:
        raise RuntimeError(f"Docker Registry invalid manifest JSON for {image}:{tag}: {exc}") from exc

    manifests = manifest.get("manifests") if isinstance(manifest, dict) else None
    if not isinstance(manifests, list) or not manifests:
        raise RuntimeError(f"Docker Registry response for {image}:{tag} is not a multi-arch OCI/Docker index")

    platforms = set()
    for entry in manifests:
        if not isinstance(entry, dict):
            continue
        plat = entry.get("platform")
        if isinstance(plat, dict):
            os_name = str(plat.get("os") or "")
            arch = str(plat.get("architecture") or "")
            if os_name and arch:
                platforms.add((os_name, arch))

    missing = REQUIRED_PLATFORMS - platforms
    if missing:
        missing_str = ", ".join(f"{o}/{a}" for o, a in sorted(missing))
        raise RuntimeError(f"Docker Registry index for {image}:{tag} is missing required platforms: {missing_str}")

    return digest


def apply_updates(
    repo_root: Path,
    action_pins: Sequence[ActionPin],
    docker_pins: Sequence[DockerPin],
) -> Tuple[int, int]:
    action_updates_by_file: Dict[str, Dict[int, ActionPin]] = {}
    for pin in action_pins:
        if pin.outdated:
            action_updates_by_file.setdefault(pin.file, {})[pin.line] = pin

    docker_updates_by_file: Dict[str, Dict[int, DockerPin]] = {}
    for pin in docker_pins:
        if pin.outdated:
            docker_updates_by_file.setdefault(pin.file, {})[pin.line] = pin

    updated_files = 0
    updated_pins = 0

    for rel_path, line_map in sorted(action_updates_by_file.items()):
        full_path = repo_root / rel_path
        lines = full_path.read_text(encoding="utf-8").splitlines(keepends=True)
        changed = False
        for line_no, pin in line_map.items():
            idx = line_no - 1
            old_line = lines[idx]
            new_line = old_line.replace(f"@{pin.current_ref}", f"@{pin.latest_sha}", 1)
            if new_line != old_line:
                lines[idx] = new_line
                changed = True
                updated_pins += 1
        if changed:
            full_path.write_text("".join(lines), encoding="utf-8")
            updated_files += 1

    for rel_path, line_map in sorted(docker_updates_by_file.items()):
        full_path = repo_root / rel_path
        lines = full_path.read_text(encoding="utf-8").splitlines(keepends=True)
        changed = False
        for line_no, pin in line_map.items():
            idx = line_no - 1
            old_line = lines[idx]
            new_line = old_line.replace(f"@{pin.current_digest}", f"@{pin.latest_digest}", 1)
            if new_line != old_line:
                lines[idx] = new_line
                changed = True
                updated_pins += 1
        if changed:
            full_path.write_text("".join(lines), encoding="utf-8")
            updated_files += 1

    return updated_files, updated_pins


def run_audit(
    repo_root: Path,
    *,
    apply: bool = False,
    offline: bool = False,
    action_resolver: Optional[Callable[[str, str], str]] = None,
    docker_resolver: Optional[Callable[[str, str], str]] = None,
) -> Dict[str, object]:
    action_pins = parse_workflow_actions(repo_root)
    docker_pins = parse_dockerfile_images(repo_root)
    consistency_errors = check_action_consistency(action_pins)
    resolution_errors: List[str] = []

    if not offline:
        if action_resolver is None:
            raise ValueError("action_resolver is required when offline=False")
        if docker_resolver is None:
            raise ValueError("docker_resolver is required when offline=False")

        action_cache: Dict[Tuple[str, str], str] = {}
        for pin in action_pins:
            if not pin.valid:
                continue
            key = (pin.repo, pin.tag_comment)
            if key not in action_cache:
                try:
                    action_cache[key] = action_resolver(pin.repo, pin.tag_comment)
                except Exception as exc:  # noqa: BLE001
                    resolution_errors.append(f"{pin.file}:{pin.line} ({pin.repo}@{pin.tag_comment}): {exc}")
                    action_cache[key] = ""
            pin.latest_sha = action_cache[key]

        docker_cache: Dict[Tuple[str, str], str] = {}
        for pin in docker_pins:
            if not pin.valid:
                continue
            key = (pin.image, pin.tag)
            if key not in docker_cache:
                try:
                    docker_cache[key] = docker_resolver(pin.image, pin.tag)
                except Exception as exc:  # noqa: BLE001
                    resolution_errors.append(f"{pin.file}:{pin.line} ({pin.image}:{pin.tag}): {exc}")
                    docker_cache[key] = ""
            pin.latest_digest = docker_cache[key]

    invalid_pins = [p for p in action_pins if not p.valid] + [p for p in docker_pins if not p.valid]
    outdated_actions = [p for p in action_pins if p.outdated]
    outdated_docker = [p for p in docker_pins if p.outdated]

    updated_files = 0
    updated_pins = 0
    if apply and not invalid_pins and not consistency_errors and not resolution_errors:
        updated_files, updated_pins = apply_updates(repo_root, action_pins, docker_pins)

    ok = (
        len(invalid_pins) == 0
        and len(consistency_errors) == 0
        and len(resolution_errors) == 0
        and (apply or (len(outdated_actions) == 0 and len(outdated_docker) == 0))
    )

    return {
        "ok": ok,
        "mode": "apply" if apply else "check",
        "offline": offline,
        "action_pins": [asdict(p) | {"outdated": p.outdated} for p in action_pins],
        "docker_pins": [asdict(p) | {"outdated": p.outdated} for p in docker_pins],
        "invalid_count": len(invalid_pins),
        "consistency_errors": consistency_errors,
        "resolution_errors": resolution_errors,
        "outdated_action_count": len(outdated_actions),
        "outdated_docker_count": len(outdated_docker),
        "updated_files": updated_files,
        "updated_pins": updated_pins,
    }


def format_text_report(report: Dict[str, object]) -> str:
    lines: List[str] = []
    mode = str(report["mode"])
    offline_tag = " (offline)" if report["offline"] else ""
    lines.append(f"=== Pinned Dependency Audit [{mode}{offline_tag}] ===")

    action_pins = report["action_pins"]
    docker_pins = report["docker_pins"]
    assert isinstance(action_pins, list) and isinstance(docker_pins, list)

    lines.append(f"GitHub Actions external uses ({len(action_pins)}):")
    for p in action_pins:
        if not p["valid"]:
            lines.append(f"  [INVALID]  {p['file']}:{p['line']} {p['action']} -> {p['error']}")
        elif p["outdated"]:
            lines.append(
                f"  [OUTDATED] {p['file']}:{p['line']} {p['action']}@{p['current_ref']} # {p['tag_comment']} "
                f"-> {p['latest_sha']}"
            )
        else:
            lines.append(
                f"  [OK]       {p['file']}:{p['line']} {p['action']}@{p['current_ref']} # {p['tag_comment']}"
            )

    lines.append(f"Dockerfile FROM images ({len(docker_pins)}):")
    for p in docker_pins:
        if not p["valid"]:
            lines.append(f"  [INVALID]  {p['file']}:{p['line']} {p['image']} -> {p['error']}")
        elif p["outdated"]:
            lines.append(
                f"  [OUTDATED] {p['file']}:{p['line']} {p['image']}:{p['tag']}@{p['current_digest']} "
                f"-> {p['latest_digest']}"
            )
        else:
            lines.append(
                f"  [OK]       {p['file']}:{p['line']} {p['image']}:{p['tag']}@{p['current_digest']}"
            )

    consistency_errors = report["consistency_errors"]
    resolution_errors = report["resolution_errors"]
    assert isinstance(consistency_errors, list) and isinstance(resolution_errors, list)
    if consistency_errors:
        lines.append("Cross-workflow SHA consistency errors:")
        for err in consistency_errors:
            lines.append(f"  [DRIFT]    {err}")
    if resolution_errors:
        lines.append("Upstream resolution errors:")
        for err in resolution_errors:
            lines.append(f"  [ERROR]    {err}")

    if mode == "apply":
        lines.append(
            f"Summary: updated {report['updated_pins']} pin(s) across {report['updated_files']} file(s); "
            f"invalid={report['invalid_count']} consistency_errors={len(consistency_errors)} "
            f"resolution_errors={len(resolution_errors)}"
        )
    else:
        lines.append(
            f"Summary: actions={len(action_pins)} docker={len(docker_pins)} "
            f"invalid={report['invalid_count']} outdated_actions={report['outdated_action_count']} "
            f"outdated_docker={report['outdated_docker_count']} "
            f"consistency_errors={len(consistency_errors)} resolution_errors={len(resolution_errors)}"
        )
    return "\n".join(lines)


def build_arg_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description="Audit and refresh pinned GitHub Action 40-char SHAs and Dockerfile @sha256 digests."
    )
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument(
        "--check",
        action="store_true",
        help="Read-only mode (default): audit pins and report drift.",
    )
    mode.add_argument(
        "--apply",
        action="store_true",
        help="Resolve latest commit SHAs and multi-arch OCI digests and update files in-place.",
    )
    parser.add_argument(
        "--offline",
        action="store_true",
        help="Skip all network calls and run format/pinning/consistency checks only.",
    )
    parser.add_argument(
        "--repo-root",
        type=Path,
        default=Path(__file__).resolve().parent.parent,
        help="Path to repository root (default: auto-detected from script location).",
    )
    parser.add_argument(
        "--github-api-url",
        default=os.environ.get("GITHUB_API_URL", DEFAULT_GITHUB_API_URL),
        help="GitHub REST API base URL (default: https://api.github.com).",
    )
    parser.add_argument(
        "--registry-url",
        default="",
        help="Optional Docker Registry v2 base URL override (primarily for tests/mirrors).",
    )
    parser.add_argument(
        "--timeout",
        type=float,
        default=DEFAULT_TIMEOUT_SECONDS,
        help=f"HTTP request timeout in seconds (default: {DEFAULT_TIMEOUT_SECONDS}).",
    )
    parser.add_argument(
        "--json",
        action="store_true",
        help="Emit machine-readable JSON report.",
    )
    return parser


def main(argv: Optional[Sequence[str]] = None) -> int:
    parser = build_arg_parser()
    args = parser.parse_args(argv)
    if args.apply and args.offline:
        print("ERROR: --apply cannot be combined with --offline", file=sys.stderr)
        return 2

    github_token = os.environ.get("GITHUB_TOKEN", "")
    action_resolver = None
    docker_resolver = None
    if not args.offline:
        action_resolver = lambda repo, tag: resolve_github_tag_sha(
            repo,
            tag,
            api_base=args.github_api_url,
            token=github_token,
            timeout=args.timeout,
        )
        docker_resolver = lambda image, tag: resolve_docker_multiarch_digest(
            image,
            tag,
            registry_override=args.registry_url,
            timeout=args.timeout,
        )

    report = run_audit(
        args.repo_root.resolve(),
        apply=bool(args.apply),
        offline=bool(args.offline),
        action_resolver=action_resolver,
        docker_resolver=docker_resolver,
    )
    if args.json:
        print(json.dumps(report, indent=2, sort_keys=True))
    else:
        print(format_text_report(report))
    return 0 if report["ok"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
