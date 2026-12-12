#!/usr/bin/env python3
"""
MangaAlpha v4.4.0 — Managed Kaggle GPU T4 x2 Training Pipeline
with Ephemeral 37-Byte Private HF Credential Dataset (Auto-Destroyed in `finally`).

Zero hardcoded local paths or tokens! Pass paths via CLI flags or environment variables:
  --kaggle-token-file / KAGGLE_TOKEN_FILE  (file containing Kaggle API Bearer token)
  --hf-token-file     / HF_TOKEN_FILE      (file containing classic hf_... read token)
  --train-script                           (path to kaggle_train_bubble_micro_unet.py)
  --out-dir                                (output directory for pulled artifacts)

Security guarantees:
  1. Never prints token contents to stdout, stderr, logs, or metadata.
  2. Uploads a private 37-byte dataset `<user>/ma-ephemeral-hf-auth` (`isPrivate=true`).
  3. Pushes a private `NvidiaTeslaT4` (GPU T4 x2) script kernel `<user>/ma-bubble-micro-unet-v1`.
  4. In `finally` (whether training succeeds, fails, or is interrupted), ALWAYS calls
     `POST /api/v1/dataset/{owner}/{slug}/delete` and verifies the ephemeral dataset is gone.
"""

from __future__ import annotations

import argparse
import json
import os
import signal
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path
from typing import Any, Dict, List, Optional, Tuple


API_BASE = "https://www.kaggle.com"
EPHEMERAL_DS_SLUG = "ma-ephemeral-hf-auth"
KERNEL_SLUG = "mangaalpha-bubblemicrounet-v1"
EXPECTED_ARTIFACTS = (
    "bubble_micro_unet_v1.mabm",
    "manga-bubble-mask-golden.json",
    "train_metrics.json",
    "val_cutout_gallery.png",
)


class KaggleRestClient:
    def __init__(self, bearer_token: str):
        self._token = bearer_token.strip()
        if not self._token:
            raise ValueError("Empty Kaggle bearer token")

    def _headers(self, content_type: Optional[str] = "application/json") -> Dict[str, str]:
        h = {
            "Authorization": f"Bearer {self._token}",
            "User-Agent": "MangaAlpha-KagglePipeline/1.0",
        }
        if content_type:
            h["Content-Type"] = content_type
        return h

    def request_json(
        self,
        method: str,
        path: str,
        payload: Optional[Dict[str, Any]] = None,
        params: Optional[Dict[str, Any]] = None,
        timeout: int = 60,
    ) -> Tuple[int, Any]:
        url = API_BASE + path
        if params:
            url += "?" + urllib.parse.urlencode({k: v for k, v in params.items() if v is not None})
        data = json.dumps(payload).encode("utf-8") if payload is not None else None
        ct = "application/json" if payload is not None else None
        req = urllib.request.Request(url, data=data, headers=self._headers(ct), method=method)
        try:
            with urllib.request.urlopen(req, timeout=timeout) as resp:
                raw = resp.read().decode("utf-8", errors="replace")
                try:
                    return resp.status, json.loads(raw) if raw.strip() else {}
                except json.JSONDecodeError:
                    return resp.status, raw
        except urllib.error.HTTPError as e:
            raw = e.read().decode("utf-8", errors="replace")
            try:
                return e.code, json.loads(raw) if raw.strip() else {}
            except json.JSONDecodeError:
                return e.code, raw

    def whoami(self) -> str:
        st, body = self.request_json("GET", "/api/v1/hello")
        if st != 200 or not isinstance(body, dict) or not body.get("userName"):
            raise RuntimeError(f"Kaggle /api/v1/hello failed: HTTP {st} {body}")
        return str(body["userName"])

    def gpu_quota(self) -> Dict[str, Any]:
        st, body = self.request_json("GET", "/api/v1/kernels/quota")
        if st != 200 or not isinstance(body, dict):
            return {"status": st}
        return body.get("gpuQuota", {})

    def dataset_status(self, owner: str, slug: str) -> Tuple[int, Any]:
        return self.request_json("GET", f"/api/v1/datasets/status/{owner}/{slug}")

    def delete_dataset(self, owner: str, slug: str) -> Tuple[int, Any]:
        return self.request_json("POST", f"/api/v1/dataset/{owner}/{slug}/delete", payload={})

    def create_ephemeral_hf_dataset(self, owner: str, slug: str, hf_token_bytes: bytes) -> None:
        # Clean up any stale leftover from a previous crashed run first
        st, _ = self.dataset_status(owner, slug)
        if st == 200:
            print(f"[CLEAN] Removing stale ephemeral dataset {owner}/{slug}...", flush=True)
            self.delete_dataset(owner, slug)
            time.sleep(4)

        # 1. Start GCS blob upload
        st, blob = self.request_json(
            "POST",
            "/api/v1/blobs/upload",
            payload={
                "type": "DATASET",
                "name": "hf_token.txt",
                "contentType": "text/plain",
                "contentLength": len(hf_token_bytes),
                "lastModifiedEpochSeconds": int(time.time()),
            },
        )
        if st != 200 or not isinstance(blob, dict) or not blob.get("createUrl") or not blob.get("token"):
            raise RuntimeError(f"Kaggle blobs/upload failed: HTTP {st} {blob}")

        # 2. PUT the 37-byte token payload directly to signed GCS URL
        put_req = urllib.request.Request(
            blob["createUrl"],
            data=hf_token_bytes,
            headers={"Content-Type": "text/plain", "Content-Length": str(len(hf_token_bytes))},
            method="PUT",
        )
        with urllib.request.urlopen(put_req, timeout=60) as put_resp:
            if put_resp.status not in (200, 201):
                raise RuntimeError(f"Blob PUT failed: HTTP {put_resp.status}")

        # 3. Create private dataset referencing the uploaded blob token
        st, created = self.request_json(
            "POST",
            "/api/v1/datasets/create/new",
            payload={
                "ownerSlug": owner,
                "slug": slug,
                "title": "MangaAlpha Ephemeral HF Auth",
                "licenseName": "other",
                "isPrivate": True,
                "files": [{"token": blob["token"]}],
            },
        )
        if st != 200 or (isinstance(created, dict) and created.get("error")):
            raise RuntimeError(f"Kaggle datasets/create/new failed: HTTP {st} {created}")
        print(f"[AUTH-DS] Created private ephemeral dataset {owner}/{slug} ({len(hf_token_bytes)} B).", flush=True)

        # 4. Wait until Kaggle marks dataset ready
        for _ in range(45):
            st, ds_st = self.dataset_status(owner, slug)
            if isinstance(ds_st, dict):
                status_str = str(ds_st.get("status") or ds_st.get("statusNullable") or "").strip().lower()
            else:
                status_str = str(ds_st).strip().strip('"').lower()
            if st == 200 and status_str == "ready":
                print(f"[AUTH-DS] Dataset {owner}/{slug} is ready.", flush=True)
                return
            if status_str == "error":
                raise RuntimeError(f"Ephemeral dataset entered error state: {ds_st}")
            time.sleep(2)
        raise TimeoutError(f"Timed out waiting for ephemeral dataset {owner}/{slug} to become ready")

    def delete_kernel(self, owner: str, kernel_slug: str) -> Tuple[int, Any]:
        url = "https://api.kaggle.com/v1/kernels.KernelsApiService/DeleteKernel"
        data = json.dumps({"userName": owner, "kernelSlug": kernel_slug}).encode("utf-8")
        req = urllib.request.Request(url, data=data, headers=self._headers("application/json"), method="POST")
        try:
            with urllib.request.urlopen(req, timeout=60) as resp:
                raw = resp.read().decode("utf-8", errors="replace")
                return resp.status, json.loads(raw) if raw.strip() else {}
        except urllib.error.HTTPError as e:
            return e.code, e.read().decode("utf-8", errors="replace")

    def push_kernel(self, owner: str, kernel_slug: str, dataset_ref: str, code_text: str) -> Dict[str, Any]:
        payload = {
            "slug": f"{owner}/{kernel_slug}",
            "newTitle": "MangaAlpha BubbleMicroUNet v1",
            "text": code_text,
            "language": "python",
            "kernelType": "script",
            "isPrivate": True,
            "enableGpu": True,
            "enableTpu": False,
            "enableInternet": True,
            "machineShape": "NvidiaTeslaT4",
            "datasetDataSources": [dataset_ref],
            "competitionDataSources": [],
            "kernelDataSources": [],
            "modelDataSources": [],
            "categoryIds": [],
            "kernelExecutionType": "SAVE_AND_RUN_ALL",
        }
        last_err = None
        for attempt in range(1, 5):
            st, body = self.request_json("POST", "/api/v1/kernels/push", payload=payload, timeout=120)
            if st == 200 and not (isinstance(body, dict) and body.get("error")):
                return body if isinstance(body, dict) else {"raw": body}
            last_err = f"HTTP {st} {body}"
            print(f"[KERNEL] push attempt {attempt}/4 failed ({last_err}), retrying...", flush=True)
            time.sleep(5 * attempt)
        raise RuntimeError(f"Kaggle kernels/push failed: {last_err}")

    def kernel_status(self, owner: str, kernel_slug: str) -> Dict[str, Any]:
        st, body = self.request_json(
            "GET",
            "/api/v1/kernels/status",
            params={"userName": owner, "kernelSlug": kernel_slug},
        )
        if st != 200 or not isinstance(body, dict):
            raise RuntimeError(f"Kaggle kernels/status failed: HTTP {st} {body}")
        return body

    def list_kernel_output(self, owner: str, kernel_slug: str) -> Dict[str, Any]:
        st, body = self.request_json(
            "GET",
            "/api/v1/kernels/output",
            params={"userName": owner, "kernelSlug": kernel_slug, "pageSize": 100},
        )
        if st != 200 or not isinstance(body, dict):
            raise RuntimeError(f"Kaggle kernels/output failed: HTTP {st} {body}")
        return body


def download_signed_url(url: str, dest: Path) -> int:
    dest.parent.mkdir(parents=True, exist_ok=True)
    for attempt in range(1, 6):
        req = urllib.request.Request(url, headers={"User-Agent": "MangaAlpha-KagglePipeline/1.0"})
        try:
            with urllib.request.urlopen(req, timeout=180) as resp:
                data = resp.read()
            dest.write_bytes(data)
            return len(data)
        except Exception as exc:
            if attempt == 5:
                raise RuntimeError(f"Failed downloading {dest.name}: {exc}") from exc
            time.sleep(min(2 ** attempt, 20))
    return 0


def run_pipeline(args: argparse.Namespace) -> int:
    kaggle_tok = Path(args.kaggle_token_file).read_text(encoding="utf-8").strip()
    hf_tok_bytes = Path(args.hf_token_file).read_text(encoding="utf-8").strip().encode("utf-8")
    train_code = Path(args.train_script).read_text(encoding="utf-8")
    out_dir = Path(args.out_dir)
    out_dir.mkdir(parents=True, exist_ok=True)

    client = KaggleRestClient(kaggle_tok)
    owner = client.whoami()
    quota = client.gpu_quota()
    print(f"[KAGGLE] Authenticated as '{owner}' | GPU quota: {json.dumps(quota)}", flush=True)

    def _sigterm_handler(signum: int, _frame: Any) -> None:
        raise KeyboardInterrupt(f"Received signal {signum}")

    signal.signal(signal.SIGTERM, _sigterm_handler)

    ephemeral_slug = args.ephemeral_dataset_slug
    if args.unique_ephemeral_suffix:
        ephemeral_slug = f"{ephemeral_slug}-{int(time.time()) % 100000:05d}"
    ds_ref = f"{owner}/{ephemeral_slug}"
    dataset_created = False
    try:
        client.create_ephemeral_hf_dataset(owner, ephemeral_slug, hf_tok_bytes)
        dataset_created = True
        # Give Kaggle's backend 10s to finish propagating the fresh dataset index before attaching
        time.sleep(10)

        def push_once() -> str:
            push_resp = client.push_kernel(owner, args.kernel_slug, ds_ref, train_code)
            slug_out = args.kernel_slug
            ref_str = str(push_resp.get("ref") or "")
            url_str = str(push_resp.get("url") or "")
            if "/" in ref_str:
                slug_out = ref_str.rstrip("/").split("/")[-1]
            elif "/code/" in url_str:
                slug_out = url_str.rstrip("/").split("/")[-1]
            print(
                f"[KERNEL] Pushed {owner}/{slug_out}: version={push_resp.get('versionNumber')} url={url_str}",
                flush=True,
            )
            return slug_out

        actual_kernel_slug = push_once()
        # Wait briefly so status reflects the newly pushed version
        time.sleep(10)
        t_start = time.time()
        queued_since = time.time()
        requeued_times = 0
        last_status = ""
        final_state = ""
        while True:
            st_obj = client.kernel_status(owner, actual_kernel_slug)
            raw_status = str(st_obj.get("status") or st_obj.get("statusNullable") or "").upper()
            # Normalize e.g. "KernelWorkerStatus.RUNNING" -> "RUNNING"
            norm_status = raw_status.split(".")[-1]
            failure_msg = st_obj.get("failureMessage") or st_obj.get("failureMessageNullable") or ""
            elapsed = int(time.time() - t_start)
            if norm_status != last_status or elapsed % 120 < args.poll_interval:
                print(f"[POLL +{elapsed:4d}s] status={norm_status} failure={failure_msg!r}", flush=True)
                last_status = norm_status

            if norm_status == "QUEUED":
                if args.queue_retry_sec > 0 and time.time() - queued_since >= args.queue_retry_sec and requeued_times < 2:
                    requeued_times += 1
                    print(
                        f"[KERNEL] Still QUEUED after {int(time.time() - queued_since)}s; "
                        f"deleting stalled kernel and re-pushing (attempt {requeued_times}/2)...",
                        flush=True,
                    )
                    dst_k, dbody_k = client.delete_kernel(owner, actual_kernel_slug)
                    print(f"[KERNEL] delete stalled kernel: HTTP {dst_k} {dbody_k}", flush=True)
                    time.sleep(5)
                    actual_kernel_slug = push_once()
                    queued_since = time.time()
                    last_status = ""
                    time.sleep(10)
                    continue
            else:
                queued_since = time.time()

            if norm_status == "COMPLETE":
                final_state = norm_status
                break
            if norm_status in ("ERROR", "CANCEL_ACKNOWLEDGED", "CANCEL_REQUESTED"):
                final_state = norm_status
                print(f"[ERROR] Kernel terminated with status={norm_status}: {failure_msg}", flush=True)
                break
            if elapsed > args.max_wait_sec:
                raise TimeoutError(f"Kernel did not complete within {args.max_wait_sec}s (last={norm_status})")
            time.sleep(args.poll_interval)

        # Pull output files & kernel execution log even on error (for debugging)
        out_resp = client.list_kernel_output(owner, actual_kernel_slug)
        log_text = out_resp.get("log") or ""
        if log_text:
            (out_dir / "kaggle_kernel.log").write_text(log_text, encoding="utf-8")
            print(f"[OUTPUT] Saved kaggle_kernel.log ({len(log_text):,} chars)", flush=True)

        pulled: Dict[str, int] = {}
        for item in out_resp.get("files") or []:
            fname = item.get("fileName") or item.get("file_name") or ""
            furl = item.get("url") or ""
            if not fname or not furl:
                continue
            safe_rel = Path(fname)
            if safe_rel.is_absolute() or ".." in safe_rel.parts:
                raise ValueError(f"Unsafe kernel output path: {fname}")
            sz = download_signed_url(furl, out_dir / safe_rel)
            pulled[fname] = sz
            print(f"[OUTPUT] Pulled {fname} ({sz:,} B)", flush=True)

        if final_state != "COMPLETE":
            return 2

        missing = [f for f in EXPECTED_ARTIFACTS if f not in pulled]
        if missing:
            print(f"[ERROR] Missing expected artifacts: {missing}", flush=True)
            return 3
        mabm_sz = (out_dir / "bubble_micro_unet_v1.mabm").stat().st_size
        if mabm_sz != 215772:
            print(f"[ERROR] Unexpected .mabm size: {mabm_sz} != 215772", flush=True)
            return 4

        print(f"[SUCCESS] All 4 artifacts pulled and verified in {out_dir}", flush=True)
        return 0
    finally:
        if dataset_created:
            print(f"[CLEANUP] Destroying ephemeral private dataset {ds_ref}...", flush=True)
            destroyed = False
            for attempt in range(1, 5):
                dst, dbody = client.delete_dataset(owner, ephemeral_slug)
                print(f"[CLEANUP] delete_dataset attempt {attempt}: HTTP {dst} {dbody}", flush=True)
                time.sleep(2)
                chk_st, _ = client.dataset_status(owner, ephemeral_slug)
                if chk_st in (403, 404):
                    print(f"[CLEANUP] Verified {ds_ref} is permanently destroyed (HTTP {chk_st}).", flush=True)
                    destroyed = True
                    break
                time.sleep(3)
            if not destroyed:
                print(f"[CLEANUP-WARN] Dataset {ds_ref} still visible after delete attempts; overwriting with blank placeholder...", flush=True)
                try:
                    blank = b"revoked\n"
                    st_b, blob = client.request_json(
                        "POST",
                        "/api/v1/blobs/upload",
                        payload={
                            "type": "DATASET",
                            "name": "hf_token.txt",
                            "contentType": "text/plain",
                            "contentLength": len(blank),
                            "lastModifiedEpochSeconds": int(time.time()),
                        },
                    )
                    if st_b == 200 and isinstance(blob, dict) and blob.get("createUrl") and blob.get("token"):
                        put_req = urllib.request.Request(
                            blob["createUrl"],
                            data=blank,
                            headers={"Content-Type": "text/plain", "Content-Length": str(len(blank))},
                            method="PUT",
                        )
                        urllib.request.urlopen(put_req, timeout=30).read()
                        v_st, v_body = client.request_json(
                            "POST",
                            f"/api/v1/datasets/create/version/{owner}/{ephemeral_slug}",
                            payload={
                                "versionNotes": "wipe ephemeral placeholder",
                                "files": [{"token": blob["token"]}],
                                "deleteOldVersions": True,
                            },
                        )
                        print(f"[CLEANUP-FALLBACK] Wiped version: HTTP {v_st} {v_body}", flush=True)
                except Exception as wipe_exc:
                    print(f"[CLEANUP-ERR] Fallback wipe failed: {wipe_exc}", flush=True)


def main() -> int:
    parser = argparse.ArgumentParser(description="Run MangaAlpha BubbleMicroUNet training on Kaggle GPU T4 x2")
    parser.add_argument("--kaggle-token-file", default=os.environ.get("KAGGLE_TOKEN_FILE", ""), required=not os.environ.get("KAGGLE_TOKEN_FILE"))
    parser.add_argument("--hf-token-file", default=os.environ.get("HF_TOKEN_FILE", ""), required=not os.environ.get("HF_TOKEN_FILE"))
    parser.add_argument("--train-script", required=True)
    parser.add_argument("--out-dir", required=True)
    parser.add_argument("--ephemeral-dataset-slug", default=EPHEMERAL_DS_SLUG)
    parser.add_argument("--unique-ephemeral-suffix", action="store_true", default=True)
    parser.add_argument("--kernel-slug", default=KERNEL_SLUG)
    parser.add_argument("--poll-interval", type=int, default=20)
    parser.add_argument("--queue-retry-sec", type=int, default=0)
    parser.add_argument("--max-wait-sec", type=int, default=14400)
    parser.add_argument("--always-cleanup", action="store_true", default=True)
    args = parser.parse_args()
    return run_pipeline(args)


if __name__ == "__main__":
    sys.exit(main())
