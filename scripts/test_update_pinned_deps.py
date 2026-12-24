"""Offline unit tests for scripts/update-pinned-deps.py."""

from __future__ import annotations

import hashlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import importlib.util
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import threading
import unittest

REPO_ROOT = Path(__file__).resolve().parent.parent
SCRIPT_PATH = REPO_ROOT / "scripts" / "update-pinned-deps.py"


def _load_module():
    spec = importlib.util.spec_from_file_location("update_pinned_deps", SCRIPT_PATH)
    assert spec is not None and spec.loader is not None
    mod = importlib.util.module_from_spec(spec)
    sys.modules[spec.name] = mod
    spec.loader.exec_module(mod)
    return mod


UPD = _load_module()

SHA_OLD_A = "1" * 40
SHA_NEW_A = "2" * 40
SHA_OLD_B = "3" * 40
SHA_NEW_B = "4" * 40
SHA_TAG_OBJ = "5" * 40
DIGEST_OLD_NODE = "sha256:" + ("a" * 64)
DIGEST_OLD_ALPINE = "sha256:" + ("b" * 64)


def _write_fixture_repo(root: Path, *, workflow_yaml: str, dockerfile: str, extra_workflow: str = "") -> None:
    wf_dir = root / ".github" / "workflows"
    wf_dir.mkdir(parents=True, exist_ok=True)
    (wf_dir / "ci.yml").write_text(workflow_yaml, encoding="utf-8")
    if extra_workflow:
        (wf_dir / "release.yml").write_text(extra_workflow, encoding="utf-8")
    (root / "Dockerfile").write_text(dockerfile, encoding="utf-8")


class TestUpdatePinnedDepsOffline(unittest.TestCase):
    def test_parse_and_offline_check_passes_valid_fixture(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            _write_fixture_repo(
                root,
                workflow_yaml=(
                    "name: CI\n"
                    "permissions:\n"
                    "  contents: read\n"
                    "jobs:\n"
                    "  test:\n"
                    "    steps:\n"
                    f"      - uses: actions/checkout@{SHA_OLD_A} # v5\n"
                    f"      - uses: gradle/actions/setup-gradle@{SHA_OLD_B} # v4\n"
                    "      - uses: ./.github/workflows/local.yml\n"
                ),
                dockerfile=(
                    f"FROM --platform=$BUILDPLATFORM node:24.24.0-bookworm-slim@{DIGEST_OLD_NODE} AS builder\n"
                    "FROM builder AS stage2\n"
                    f"FROM alpine:3.22@{DIGEST_OLD_ALPINE}\n"
                ),
            )
            report = UPD.run_audit(root, apply=False, offline=True)
            self.assertTrue(report["ok"], report)
            self.assertEqual(report["invalid_count"], 0)
            self.assertEqual(len(report["action_pins"]), 2)
            self.assertEqual(report["action_pins"][1]["repo"], "gradle/actions")
            self.assertEqual(len(report["docker_pins"]), 2)

    def test_offline_check_detects_invalid_pins_interpolation_and_cross_workflow_drift(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            _write_fixture_repo(
                root,
                workflow_yaml=(
                    "jobs:\n"
                    "  a:\n"
                    "    steps:\n"
                    "      - uses: actions/checkout@v5\n"
                    f"      - uses: actions/setup-go@{SHA_OLD_A}\n"
                    f"      - uses: actions/cache@{SHA_OLD_A} # v4\n"
                ),
                extra_workflow=(
                    "jobs:\n"
                    "  b:\n"
                    "    steps:\n"
                    f"      - uses: actions/cache@{SHA_NEW_A} # v4\n"
                ),
                dockerfile=(
                    "FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-alpine AS build\n"
                    "FROM alpine:3.22\n"
                ),
            )
            report = UPD.run_audit(root, apply=False, offline=True)
            self.assertFalse(report["ok"])
            self.assertEqual(report["invalid_count"], 4)
            self.assertEqual(len(report["consistency_errors"]), 1)
            self.assertIn("inconsistent SHA for actions/cache", report["consistency_errors"][0])
            text = UPD.format_text_report(report)
            self.assertIn("[INVALID]", text)
            self.assertIn("[DRIFT]", text)

    def test_online_check_and_apply_with_local_mock_github_and_docker_registry(self) -> None:
        node_index_bytes = json.dumps(
            {
                "mediaType": "application/vnd.oci.image.index.v1+json",
                "manifests": [
                    {"platform": {"os": "linux", "architecture": "amd64"}},
                    {"platform": {"os": "linux", "architecture": "arm64"}},
                ],
            }
        ).encode("utf-8")
        alpine_index_bytes = json.dumps(
            {
                "mediaType": "application/vnd.docker.distribution.manifest.list.v2+json",
                "manifests": [
                    {"platform": {"os": "linux", "architecture": "amd64"}},
                    {"platform": {"os": "linux", "architecture": "arm64"}},
                ],
            }
        ).encode("utf-8")
        digest_new_node = f"sha256:{hashlib.sha256(node_index_bytes).hexdigest()}"
        digest_new_alpine = f"sha256:{hashlib.sha256(alpine_index_bytes).hexdigest()}"
        expected_bearer = "mock-registry-bearer-token"
        seen_paths = []

        class MockHandler(BaseHTTPRequestHandler):
            def log_message(self, fmt: str, *args) -> None:  # noqa: A002
                return

            def do_GET(self) -> None:  # noqa: N802
                seen_paths.append(self.path)
                # GitHub lightweight tag
                if self.path == "/repos/actions/checkout/git/ref/tags/v5":
                    payload = {"object": {"type": "commit", "sha": SHA_NEW_A}}
                    self._send_json(200, payload)
                    return
                # GitHub annotated tag -> dereference to commit
                if self.path == "/repos/gradle/actions/git/ref/tags/v4":
                    payload = {
                        "object": {
                            "type": "tag",
                            "sha": SHA_TAG_OBJ,
                            "url": f"http://127.0.0.1:{self.server.server_port}/repos/gradle/actions/git/tags/{SHA_TAG_OBJ}",
                        }
                    }
                    self._send_json(200, payload)
                    return
                if self.path == f"/repos/gradle/actions/git/tags/{SHA_TAG_OBJ}":
                    payload = {"object": {"type": "commit", "sha": SHA_NEW_B}}
                    self._send_json(200, payload)
                    return
                # Docker Registry v2 Bearer token endpoint
                if self.path.startswith("/token?"):
                    self._send_json(200, {"token": expected_bearer})
                    return
                # Docker Registry v2 manifests with Bearer challenge
                if self.path in (
                    "/v2/library/node/manifests/24.24.0-bookworm-slim",
                    "/v2/library/alpine/manifests/3.22",
                ):
                    if self.headers.get("Authorization") != f"Bearer {expected_bearer}":
                        self.send_response(401)
                        self.send_header(
                            "WWW-Authenticate",
                            f'Bearer realm="http://127.0.0.1:{self.server.server_port}/token",service="registry.test",scope="repository:library/node:pull"',
                        )
                        self.end_headers()
                        return
                    body = node_index_bytes if "node" in self.path else alpine_index_bytes
                    digest = digest_new_node if "node" in self.path else digest_new_alpine
                    self.send_response(200)
                    self.send_header("Content-Type", "application/vnd.oci.image.index.v1+json")
                    self.send_header("Docker-Content-Digest", digest)
                    self.send_header("Content-Length", str(len(body)))
                    self.end_headers()
                    self.wfile.write(body)
                    return
                self._send_json(404, {"error": "not found"})

            def _send_json(self, status: int, obj: object) -> None:
                data = json.dumps(obj).encode("utf-8")
                self.send_response(status)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

        server = ThreadingHTTPServer(("127.0.0.1", 0), MockHandler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        base_url = f"http://127.0.0.1:{server.server_port}"

        try:
            with tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                _write_fixture_repo(
                    root,
                    workflow_yaml=(
                        "name: CI\n"
                        "jobs:\n"
                        "  build:\n"
                        "    steps:\n"
                        f"      - uses: actions/checkout@{SHA_OLD_A} # v5\n"
                        f"      - uses: gradle/actions/setup-gradle@{SHA_OLD_B} # v4\n"
                        "      - name: Untouched step\n"
                        "        run: echo hello\n"
                    ),
                    dockerfile=(
                        "# syntax=docker/dockerfile:1.7\n"
                        f"FROM --platform=$BUILDPLATFORM node:24.24.0-bookworm-slim@{DIGEST_OLD_NODE} AS reader-build\n"
                        f"FROM alpine:3.22@{DIGEST_OLD_ALPINE}\n"
                        "ENV FK115_DATA_DIR=/data\n"
                    ),
                )

                # 1. --check detects drift and exits 1 without modifying files
                check_proc = subprocess.run(
                    [
                        sys.executable,
                        str(SCRIPT_PATH),
                        "--check",
                        "--repo-root",
                        str(root),
                        "--github-api-url",
                        base_url,
                        "--registry-url",
                        base_url,
                        "--json",
                    ],
                    capture_output=True,
                    text=True,
                    check=False,
                )
                self.assertEqual(check_proc.returncode, 1, check_proc.stderr)
                check_report = json.loads(check_proc.stdout)
                self.assertFalse(check_report["ok"])
                self.assertEqual(check_report["outdated_action_count"], 2)
                self.assertEqual(check_report["outdated_docker_count"], 2)
                self.assertIn(SHA_OLD_A, (root / ".github/workflows/ci.yml").read_text(encoding="utf-8"))

                # 2. --apply updates workflow & Dockerfile in-place and exits 0
                apply_proc = subprocess.run(
                    [
                        sys.executable,
                        str(SCRIPT_PATH),
                        "--apply",
                        "--repo-root",
                        str(root),
                        "--github-api-url",
                        base_url,
                        "--registry-url",
                        base_url,
                        "--json",
                    ],
                    capture_output=True,
                    text=True,
                    check=False,
                )
                self.assertEqual(apply_proc.returncode, 0, apply_proc.stderr)
                apply_report = json.loads(apply_proc.stdout)
                self.assertTrue(apply_report["ok"])
                self.assertEqual(apply_report["updated_files"], 2)
                self.assertEqual(apply_report["updated_pins"], 4)

                updated_ci = (root / ".github/workflows/ci.yml").read_text(encoding="utf-8")
                self.assertIn(f"actions/checkout@{SHA_NEW_A} # v5", updated_ci)
                self.assertIn(f"gradle/actions/setup-gradle@{SHA_NEW_B} # v4", updated_ci)
                self.assertIn("run: echo hello", updated_ci)

                updated_df = (root / "Dockerfile").read_text(encoding="utf-8")
                self.assertIn(f"node:24.24.0-bookworm-slim@{digest_new_node} AS reader-build", updated_df)
                self.assertIn(f"alpine:3.22@{digest_new_alpine}", updated_df)
                self.assertIn("ENV FK115_DATA_DIR=/data", updated_df)

                # 3. Subsequent --check reports 0 drift and exits 0
                recheck_proc = subprocess.run(
                    [
                        sys.executable,
                        str(SCRIPT_PATH),
                        "--check",
                        "--repo-root",
                        str(root),
                        "--github-api-url",
                        base_url,
                        "--registry-url",
                        base_url,
                    ],
                    capture_output=True,
                    text=True,
                    check=False,
                )
                self.assertEqual(recheck_proc.returncode, 0, recheck_proc.stdout + recheck_proc.stderr)
                self.assertIn("outdated_actions=0 outdated_docker=0", recheck_proc.stdout)
                self.assertTrue(any(p.startswith("/token?") for p in seen_paths))
        finally:
            server.shutdown()
            server.server_close()

    def test_registry_rejects_single_arch_manifest_and_digest_mismatch(self) -> None:
        single_arch_bytes = json.dumps(
            {
                "mediaType": "application/vnd.oci.image.index.v1+json",
                "manifests": [{"platform": {"os": "linux", "architecture": "amd64"}}],
            }
        ).encode("utf-8")
        multi_arch_bytes = json.dumps(
            {
                "mediaType": "application/vnd.oci.image.index.v1+json",
                "manifests": [
                    {"platform": {"os": "linux", "architecture": "amd64"}},
                    {"platform": {"os": "linux", "architecture": "arm64"}},
                ],
            }
        ).encode("utf-8")

        class BadRegistryHandler(BaseHTTPRequestHandler):
            def log_message(self, fmt: str, *args) -> None:  # noqa: A002
                return

            def do_GET(self) -> None:  # noqa: N802
                if "single" in self.path:
                    digest = f"sha256:{hashlib.sha256(single_arch_bytes).hexdigest()}"
                    self.send_response(200)
                    self.send_header("Docker-Content-Digest", digest)
                    self.end_headers()
                    self.wfile.write(single_arch_bytes)
                    return
                self.send_response(200)
                self.send_header("Docker-Content-Digest", "sha256:" + ("0" * 64))
                self.end_headers()
                self.wfile.write(multi_arch_bytes)

        server = ThreadingHTTPServer(("127.0.0.1", 0), BadRegistryHandler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        base_url = f"http://127.0.0.1:{server.server_port}"
        try:
            with self.assertRaisesRegex(RuntimeError, "missing required platforms: linux/arm64"):
                UPD.resolve_docker_multiarch_digest("single", "1.0", registry_override=base_url)
            with self.assertRaisesRegex(RuntimeError, "digest mismatch"):
                UPD.resolve_docker_multiarch_digest("mismatch", "1.0", registry_override=base_url)
        finally:
            server.shutdown()
            server.server_close()

    def test_real_repository_offline_check_passes(self) -> None:
        proc = subprocess.run(
            [sys.executable, str(SCRIPT_PATH), "--check", "--offline", "--json"],
            cwd=REPO_ROOT,
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        report = json.loads(proc.stdout)
        self.assertTrue(report["ok"])
        self.assertEqual(report["invalid_count"], 0)
        self.assertEqual(report["consistency_errors"], [])
        self.assertGreaterEqual(len(report["action_pins"]), 40)
        self.assertEqual(len(report["docker_pins"]), 3)

    def test_apply_with_offline_flag_rejected(self) -> None:
        proc = subprocess.run(
            [sys.executable, str(SCRIPT_PATH), "--apply", "--offline"],
            cwd=REPO_ROOT,
            capture_output=True,
            text=True,
            check=False,
        )
        self.assertEqual(proc.returncode, 2)
        self.assertIn("cannot be combined", proc.stderr)


if __name__ == "__main__":
    unittest.main()
