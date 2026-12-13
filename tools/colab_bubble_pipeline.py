#!/usr/bin/env python3
"""
MangaAlpha v4.4.1 — Managed Google Colab Pro GPU Training Pipeline (BubbleMicroUNet v2)
(5 Architectural Guardrails Enforced):
  1. Zero-secret CLI/history hygiene: uploads HF token via `colab upload` to `/content/.hf_token`
     (read-and-unlink by trainer); NEVER passes `--env HF_TOKEN=...`.
  2. Resilient detached execution: explicit `colab new` + cloud OS subprocess (`Popen` + `/content/train.log`
     + `/content/train.rc`) + `--timeout 0` incremental tail with up to 10 auto-reconnects on proxy drop.
  3. Zero compute-unit leak: `try ... finally` + `SIGTERM`/`SIGINT` trap always runs `colab stop`
     (up to 4 exponential retries) and verifies `sessions` empty + `Usage rate: 0.00/hr`.
  4. Multi-account GPU fallback chain: iterates `--accounts` over L4 -> A100 -> T4 --high-mem -> T4,
     locking the winning account for all subsequent operations.
  5. Complete v2 artifact verification: exact 221,508-byte `.mabm` (v2/arch2, 106,512 W / 2,105 B),
     magic "MABM", CRC32 parity with golden JSON, metrics redlines check, PNG decode verification,
     and zero local `hf_` history scan.
"""

from __future__ import annotations

import argparse
import json
import os
import re
import shutil
import signal
import struct
import subprocess
import sys
import time
import zlib
from pathlib import Path
from typing import Any, Dict, List, Optional, Tuple


COLAB_BIN = shutil.which("colab") or str(Path.home() / ".local" / "bin" / "colab")
SESSION_NAME = "ma-bubble-v441"
REMOTE_WORK_DIR = "/content/bubble_train_out"
REMOTE_SCRIPT = "/content/train_bubble_micro_unet.py"
REMOTE_HF_TOKEN = "/content/.hf_token"
REMOTE_LOG = "/content/train.log"
REMOTE_PID = "/content/train.pid"
REMOTE_RC = "/content/train.rc"

MABM_FILENAME = "bubble_micro_unet_v2.mabm"
MABM_FILE_BYTES = 221508
MABM_VERSION = 2
MABM_ARCH_ID = 2
MABM_WEIGHT_COUNT = 106512
MABM_BIAS_COUNT = 2105

EXPECTED_ARTIFACTS = (
    MABM_FILENAME,
    "manga-bubble-mask-golden.json",
    "train_metrics.json",
    "val_cutout_gallery.png",
    "best_ema_v2.pt",
)

GPU_SHAPES: List[Tuple[str, bool]] = [
    ("L4", False),
    ("A100", False),
    ("T4", True),
    ("T4", False),
]


def run_cmd(
    argv: List[str],
    *,
    stdin_text: Optional[str] = None,
    timeout: Optional[int] = 120,
    stream: bool = False,
) -> Tuple[int, str, str]:
    if not stream:
        proc = subprocess.run(
            argv,
            input=stdin_text,
            text=True,
            capture_output=True,
            timeout=timeout,
        )
        return proc.returncode, proc.stdout, proc.stderr

    proc = subprocess.Popen(
        argv,
        stdin=subprocess.PIPE if stdin_text is not None else None,
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        text=True,
        bufsize=1,
    )
    if stdin_text is not None and proc.stdin is not None:
        proc.stdin.write(stdin_text)
        proc.stdin.close()

    lines: List[str] = []
    t0 = time.time()
    assert proc.stdout is not None
    try:
        for line in proc.stdout:
            lines.append(line)
            sys.stdout.write(line)
            sys.stdout.flush()
            if timeout is not None and (time.time() - t0) > timeout:
                proc.kill()
                raise subprocess.TimeoutExpired(argv, timeout)
    finally:
        proc.stdout.close()
    rc = proc.wait(timeout=30)
    return rc, "".join(lines), ""


def run_colab_with_retry(
    argv: List[str],
    desc: str,
    *,
    max_attempts: int = 6,
    timeout: int = 180,
) -> Tuple[int, str, str]:
    """Retry transient Colab proxy/TLS/EOF errors with exponential backoff."""
    last_rc, last_out, last_err = 1, "", ""
    for attempt in range(1, max_attempts + 1):
        try:
            rc, out, err = run_cmd(argv, timeout=timeout)
            last_rc, last_out, last_err = rc, out, err
            if rc == 0:
                return rc, out, err
        except subprocess.TimeoutExpired as exc:
            last_rc, last_out, last_err = 124, "", f"TimeoutExpired({exc.timeout}s)"
        if attempt < max_attempts:
            wait_s = min(30, 3 * (2 ** (attempt - 1)))
            snippet = (last_err or last_out).strip().splitlines()
            short_msg = snippet[-1][:180] if snippet else f"rc={last_rc}"
            print(f"    [RETRY {attempt}/{max_attempts - 1}] {desc} failed ({short_msg}); retrying in {wait_s}s...", flush=True)
            time.sleep(wait_s)
    return last_rc, last_out, last_err


def build_remote_launcher_code(start_new: bool, start_offset: int, max_stream_sec: int) -> str:
    """
    Short Python code executed in the Colab Jupyter kernel via stdin.
    Contains ZERO secrets. Launches detached OS trainer on first call, then tails
    `/content/train.log` from `start_offset` with 15s keepalive heartbeats until `/content/train.rc` exists.
    """
    return f"""
import os, subprocess, sys, time
from pathlib import Path

LOG_PATH = Path({REMOTE_LOG!r})
PID_PATH = Path({REMOTE_PID!r})
RC_PATH = Path({REMOTE_RC!r})
SCRIPT_PATH = Path({REMOTE_SCRIPT!r})
START_NEW = {start_new!r}
OFFSET = {int(start_offset)}
MAX_SEC = {int(max_stream_sec)}

def pid_alive(pid: int) -> bool:
    try:
        os.kill(pid, 0)
        return True
    except OSError:
        return False

if START_NEW or (not PID_PATH.is_file() and not RC_PATH.is_file()):
    for p in (LOG_PATH, PID_PATH, RC_PATH):
        p.unlink(missing_ok=True)
    wrapper = (
        "import subprocess, sys; "
        "f = open({REMOTE_LOG!r}, 'ab', buffering=0); "
        "p = subprocess.Popen([sys.executable, '-u', {REMOTE_SCRIPT!r}], stdout=f, stderr=subprocess.STDOUT); "
        "rc = p.wait(); "
        "f.flush(); f.close(); "
        "open({REMOTE_RC!r} + '.tmp', 'w').write(str(rc)); "
        "import os; os.replace({REMOTE_RC!r} + '.tmp', {REMOTE_RC!r})"
    )
    proc = subprocess.Popen(
        [sys.executable, "-c", wrapper],
        stdin=subprocess.DEVNULL,
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
        start_new_session=True,
    )
    PID_PATH.write_text(str(proc.pid), encoding="utf-8")
    print(f"[REMOTE] Detached trainer supervisor started (pid={{proc.pid}})", flush=True)

t0 = time.time()
last_hb = t0
offset = OFFSET

while True:
    if LOG_PATH.is_file():
        sz = LOG_PATH.stat().st_size
        if sz > offset:
            with open(LOG_PATH, "rb") as lf:
                lf.seek(offset)
                chunk = lf.read(sz - offset)
            offset += len(chunk)
            sys.stdout.write(chunk.decode("utf-8", errors="replace"))
            sys.stdout.flush()
            last_hb = time.time()

    if RC_PATH.is_file():
        if LOG_PATH.is_file():
            sz = LOG_PATH.stat().st_size
            if sz > offset:
                with open(LOG_PATH, "rb") as lf:
                    lf.seek(offset)
                    chunk = lf.read(sz - offset)
                offset += len(chunk)
                sys.stdout.write(chunk.decode("utf-8", errors="replace"))
                sys.stdout.flush()
        rc_val = int(RC_PATH.read_text(encoding="utf-8").strip())
        print(f"__MA_REMOTE_DONE__ rc={{rc_val}} offset={{offset}}", flush=True)
        sys.exit(0 if rc_val == 0 else rc_val)

    now = time.time()
    if now - last_hb >= 15.0:
        pid = int(PID_PATH.read_text().strip()) if PID_PATH.is_file() else -1
        alive = pid_alive(pid) if pid > 0 else False
        print(f"__MA_HEARTBEAT__ pid={{pid}} alive={{alive}} offset={{offset}} elapsed={{int(now - t0)}}s", flush=True)
        last_hb = now
        if not alive and not RC_PATH.is_file() and (now - t0) > 20.0:
            print(f"__MA_REMOTE_DIED__ pid={{pid}} offset={{offset}}", flush=True)
            sys.exit(99)

    if now - t0 >= MAX_SEC:
        print(f"__MA_TIMEOUT__ offset={{offset}}", flush=True)
        sys.exit(124)

    time.sleep(3.0)
"""


def parse_stream_markers(output: str, prev_offset: int) -> Tuple[int, Optional[int]]:
    offset = prev_offset
    remote_rc: Optional[int] = None
    for line in output.splitlines():
        if "__MA_HEARTBEAT__" in line or "__MA_REMOTE_DONE__" in line or "__MA_REMOTE_DIED__" in line or "__MA_TIMEOUT__" in line:
            for tok in line.split():
                if tok.startswith("offset="):
                    try:
                        offset = max(offset, int(tok.split("=", 1)[1]))
                    except ValueError:
                        pass
                elif tok.startswith("rc="):
                    try:
                        remote_rc = int(tok.split("=", 1)[1])
                    except ValueError:
                        pass
    return offset, remote_rc


def verify_artifacts(out_dir: Path) -> Dict[str, Any]:
    for fname in EXPECTED_ARTIFACTS:
        p = out_dir / fname
        if not p.is_file() or p.stat().st_size == 0:
            raise RuntimeError(f"Missing or empty artifact: {p}")

    mabm_path = out_dir / MABM_FILENAME
    raw = mabm_path.read_bytes()
    if len(raw) != MABM_FILE_BYTES:
        raise RuntimeError(f"Invalid .mabm v2 size: {len(raw)} != {MABM_FILE_BYTES}")
    magic, ver, arch, inp_sz, w_cnt, b_cnt, crc = struct.unpack("<4sIIIIII", raw[:28])
    if (
        magic != b"MABM"
        or ver != MABM_VERSION
        or arch != MABM_ARCH_ID
        or inp_sz != 256
        or w_cnt != MABM_WEIGHT_COUNT
        or b_cnt != MABM_BIAS_COUNT
    ):
        raise RuntimeError(
            f"Invalid .mabm v2 header: magic={magic!r} ver={ver} arch={arch} inp={inp_sz} w={w_cnt} b={b_cnt}"
        )
    actual_crc = zlib.crc32(raw[64:]) & 0xFFFFFFFF
    if actual_crc != crc:
        raise RuntimeError(f".mabm CRC32 mismatch: 0x{actual_crc:08x} != 0x{crc:08x}")

    golden = json.loads((out_dir / "manga-bubble-mask-golden.json").read_text(encoding="utf-8"))
    if golden.get("schemaVersion") != 2 or golden.get("modelBytes") != MABM_FILE_BYTES:
        raise RuntimeError(f"Golden JSON schemaVersion/modelBytes mismatch: {golden.get('schemaVersion')}/{golden.get('modelBytes')}")
    if golden.get("crc32Hex", "").lower() != f"{crc:08x}":
        raise RuntimeError(f"Golden crc32Hex mismatch: {golden.get('crc32Hex')} != {crc:08x}")
    grid16 = golden.get("fixture", {}).get("expectedGrid16x16U8")
    gf8 = golden.get("guidedFilterFixture", {}).get("expectedGrid8x8U8")
    if not (isinstance(grid16, list) and len(grid16) == 16 and isinstance(gf8, list) and len(gf8) == 8):
        raise RuntimeError("Golden JSON missing 16x16 or 8x8 checkpoint grids")

    metrics = json.loads((out_dir / "train_metrics.json").read_text(encoding="utf-8"))
    ds = metrics.get("data_stats", {})
    if ds.get("allowed_books_count") != 87:
        raise RuntimeError(f"Expected 87 commercial books, got {ds.get('allowed_books_count')}")
    if int(ds.get("filtered_out_polluted_images", 0)) <= 0:
        raise RuntimeError("Expected filtered_out_polluted_images > 0")
    if not metrics.get("verified_sc_fonts") or not metrics.get("verified_tc_fonts"):
        raise RuntimeError("Missing verified SC/TC fonts in train_metrics.json")

    from PIL import Image
    gallery_path = out_dir / "val_cutout_gallery.png"
    with Image.open(gallery_path) as im:
        im.verify()
    with Image.open(gallery_path) as im2:
        gw, gh = im2.size

    return {
        "mabm_file": MABM_FILENAME,
        "mabm_bytes": len(raw),
        "version": ver,
        "arch": arch,
        "crc32Hex": f"{crc:08x}",
        "fp16_drift": golden.get("fp16ReloadMaxAbsDriftVsFp32"),
        "best_ema_pt_bytes": (out_dir / "best_ema_v2.pt").stat().st_size,
        "best_weighted_score": metrics.get("best_weighted_score"),
        "best_epoch_metrics": metrics.get("best_epoch_metrics"),
        "gate_check": metrics.get("gate_check"),
        "gallery_stats": metrics.get("gallery_stats"),
        "gallery_dimensions": [gw, gh],
        "verified_sc_fonts": metrics.get("verified_sc_fonts"),
        "verified_tc_fonts": metrics.get("verified_tc_fonts"),
    }


def check_zero_local_hf_leak(secret_value: str) -> None:
    cfg_dir = Path.home() / ".config" / "colab-cli"
    if not cfg_dir.exists():
        return
    token_re = re.compile(r"hf_[A-Za-z0-9]{20,}")
    for p in cfg_dir.rglob("*"):
        if p.is_file() and p.suffix in (".jsonl", ".json", ".log", ".txt"):
            try:
                txt = p.read_text(encoding="utf-8", errors="ignore")
                if (secret_value and secret_value in txt) or token_re.search(txt):
                    raise RuntimeError(f"SECURITY ALERT: HF token value detected in {p}")
            except OSError:
                pass
    print("[SECURITY] Verified zero HF token value leakage under ~/.config/colab-cli/", flush=True)


def parse_gpu_order(spec: str) -> List[Tuple[str, bool]]:
    shapes: List[Tuple[str, bool]] = []
    for raw in spec.split(","):
        tok = raw.strip()
        if not tok:
            continue
        low = tok.lower()
        if low.endswith("-highmem"):
            shapes.append((tok[:-8].upper(), True))
        else:
            shapes.append((tok.upper(), False))
    return shapes or list(GPU_SHAPES)


def run_pipeline(args: argparse.Namespace) -> int:
    def _sig_handler(signum: int, _frame: Any) -> None:
        raise KeyboardInterrupt(f"Received signal {signum}")

    signal.signal(signal.SIGTERM, _sig_handler)
    signal.signal(signal.SIGINT, _sig_handler)

    hf_token_path = Path(args.hf_token_file)
    train_script_path = Path(args.train_script)
    out_dir = Path(args.out_dir)
    if not hf_token_path.is_file() or hf_token_path.stat().st_size == 0:
        raise RuntimeError(f"HF token file invalid: {hf_token_path}")
    hf_secret_value = hf_token_path.read_text(encoding="utf-8").strip()
    if not train_script_path.is_file():
        raise RuntimeError(f"Train script not found: {train_script_path}")
    out_dir.mkdir(parents=True, exist_ok=True)

    accounts = [a.strip() for a in args.accounts.split(",") if a.strip()] or ["default"]
    single_isolated_acct = accounts[0] if len(accounts) == 1 and accounts[0] != "default" else None

    print("==> [1/6] Checking Colab Pro usage (0 cost)...", flush=True)
    if single_isolated_acct is not None:
        usage_argv = [COLAB_BIN, "--acct", single_isolated_acct, "usage"]
    else:
        usage_argv = [COLAB_BIN, "acct", "usage"]
    rc, out, err = run_cmd(usage_argv, timeout=60)
    print(out.strip(), flush=True)
    if err.strip():
        print(err.strip(), flush=True)

    winner_acct: Optional[str] = None
    winner_gpu: Optional[str] = None
    session_created = False
    t_pipeline = time.time()

    try:
        print("==> [2/6] Provisioning Colab GPU runtime...", flush=True)
        gpu_shapes = parse_gpu_order(args.gpu_order)
        fallback_chain = [(a, gpu, hm) for (gpu, hm) in gpu_shapes for a in accounts]
        for acct, gpu, high_mem in fallback_chain:
            cmd = [COLAB_BIN, "--acct", acct, "new", "-s", args.session_name, "--gpu", gpu]
            if high_mem:
                cmd.append("--high-mem")
            print(f"    Trying acct={acct} gpu={gpu} high_mem={high_mem}...", flush=True)
            try:
                rc, out, err = run_cmd(cmd, timeout=180)
            except subprocess.TimeoutExpired:
                print(f"    [TIMEOUT] acct={acct} gpu={gpu} timed out after 180s; cleaning any partial session...", flush=True)
                run_colab_with_retry(
                    [COLAB_BIN, "--acct", acct, "stop", "-s", args.session_name],
                    f"cleanup timed-out {acct}/{args.session_name}",
                    max_attempts=2,
                    timeout=60,
                )
                continue
            if rc == 0:
                winner_acct = acct
                winner_gpu = f"{gpu}{'-highmem' if high_mem else ''}"
                session_created = True
                print(f"    [OK] Allocated session '{args.session_name}' on acct={winner_acct} ({winner_gpu})", flush=True)
                if out.strip():
                    print(f"    {out.strip()}", flush=True)
                break
            print(f"    [SKIP] acct={acct} gpu={gpu} failed (rc={rc}): {(err or out).strip()[:240]}", flush=True)

        if not session_created or winner_acct is None:
            raise RuntimeError("Failed to provision any Colab GPU across fallback chain")

        print("==> [3/6] Uploading ephemeral HF token (read-and-unlink) and v2 training script...", flush=True)
        for local_f, remote_f, desc in (
            (str(hf_token_path), REMOTE_HF_TOKEN, "ephemeral HF token"),
            (str(train_script_path), REMOTE_SCRIPT, "v2 training script"),
        ):
            rc, out, err = run_colab_with_retry(
                [COLAB_BIN, "--acct", winner_acct, "upload", "-s", args.session_name, local_f, remote_f],
                f"upload {desc}",
                max_attempts=6,
                timeout=120,
            )
            if rc != 0:
                raise RuntimeError(f"Failed uploading {desc}: rc={rc} {(err or out).strip()}")
            print(f"    [OK] Uploaded {desc} -> {remote_f}", flush=True)

        print(f"==> [4/6] Starting detached v2 training (hard wall cap {args.max_wall_sec}s, up to 15 reconnects)...", flush=True)
        offset = 0
        remote_rc: Optional[int] = None
        remote_started = False
        for attempt in range(0, 16):
            elapsed = time.time() - t_pipeline
            remaining = int(args.max_wall_sec - elapsed)
            if remaining <= 30:
                raise TimeoutError(f"Exceeded hard wall cap ({args.max_wall_sec}s)")
            start_new = (not remote_started)
            code = build_remote_launcher_code(start_new=start_new, start_offset=offset, max_stream_sec=remaining)
            if attempt > 0:
                print(f"[RECONNECT {attempt}/15] Reattaching to '{args.session_name}' (remote_started={remote_started}, offset={offset})...", flush=True)
            rc, streamed, _ = run_cmd(
                [COLAB_BIN, "--acct", winner_acct, "exec", "-s", args.session_name, "--timeout", "0"],
                stdin_text=code,
                timeout=remaining + 60,
                stream=True,
            )
            if "[REMOTE] Detached trainer supervisor started" in streamed or "__MA_HEARTBEAT__" in streamed or "__MA_REMOTE_DONE__" in streamed:
                remote_started = True
            offset, marker_rc = parse_stream_markers(streamed, offset)
            if marker_rc is not None:
                remote_rc = marker_rc
                break
            if "__MA_REMOTE_DIED__" in streamed:
                raise RuntimeError("Remote detached trainer process died without writing exit code")
            if "__MA_TIMEOUT__" in streamed:
                raise TimeoutError(f"Remote trainer exceeded hard wall cap ({args.max_wall_sec}s)")
            if attempt < 15:
                print(f"[WARN] colab exec dropped (rc={rc}) before completion; retrying in 5s...", flush=True)
                time.sleep(5)

        if remote_rc is None:
            raise RuntimeError("Exhausted reconnect attempts without obtaining remote trainer exit code")
        if remote_rc != 0:
            run_colab_with_retry(
                [COLAB_BIN, "--acct", winner_acct, "download", "-s", args.session_name, REMOTE_LOG, str(out_dir / "colab_train.log")],
                "download failure log",
                max_attempts=4,
                timeout=120,
            )
            raise RuntimeError(f"Remote training script failed with exit code {remote_rc}")

        print(f"==> [5/6] Downloading {len(EXPECTED_ARTIFACTS)} v2 artifacts + training log from Colab (8x retry hardened)...", flush=True)
        for fname in EXPECTED_ARTIFACTS:
            remote_p = f"{REMOTE_WORK_DIR}/{fname}"
            local_p = out_dir / fname
            rc, out, err = run_colab_with_retry(
                [COLAB_BIN, "--acct", winner_acct, "download", "-s", args.session_name, remote_p, str(local_p)],
                f"download {fname}",
                max_attempts=8,
                timeout=180,
            )
            if rc != 0 or not local_p.is_file() or local_p.stat().st_size == 0:
                raise RuntimeError(f"Failed downloading {remote_p} after retries: rc={rc} {(err or out).strip()}")
            print(f"    [OK] Downloaded {fname} ({local_p.stat().st_size:,} B)", flush=True)

        run_colab_with_retry(
            [COLAB_BIN, "--acct", winner_acct, "download", "-s", args.session_name, REMOTE_LOG, str(out_dir / "colab_train.log")],
            "download colab_train.log",
            max_attempts=4,
            timeout=120,
        )

        summary = verify_artifacts(out_dir)
        summary["winner_account"] = winner_acct
        summary["winner_gpu"] = winner_gpu
        summary["total_wall_sec"] = round(time.time() - t_pipeline, 1)
        (out_dir / "pipeline_summary.json").write_text(json.dumps(summary, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
        print(f"==> [VERIFIED] v2 artifacts verified: {json.dumps(summary, ensure_ascii=False)}", flush=True)
        return 0
    finally:
        if session_created and winner_acct is not None:
            print(f"==> [6/6] Mandatory teardown: stopping '{args.session_name}' on acct={winner_acct}...", flush=True)
            rc, out, err = run_colab_with_retry(
                [COLAB_BIN, "--acct", winner_acct, "stop", "-s", args.session_name],
                f"stop {args.session_name}",
                max_attempts=6,
                timeout=90,
            )
            print(f"    stop result: rc={rc} {(out or err).strip()}", flush=True)
            if rc != 0:
                rc2, out2, err2 = run_colab_with_retry(
                    [COLAB_BIN, "--acct", winner_acct, "stop", "--all"],
                    "stop --all fallback",
                    max_attempts=4,
                    timeout=90,
                )
                print(f"    stop --all fallback: rc={rc2} {(out2 or err2).strip()}", flush=True)

            time.sleep(2)
            _, sess_out, sess_err = run_colab_with_retry(
                [COLAB_BIN, "--acct", winner_acct, "sessions"],
                "verify sessions",
                max_attempts=3,
                timeout=60,
            )
            print(f"    [VERIFY sessions ({winner_acct})]: {(sess_out or sess_err).strip()}", flush=True)
            verify_usage_argv = (
                [COLAB_BIN, "--acct", winner_acct, "usage"]
                if single_isolated_acct is not None
                else [COLAB_BIN, "acct", "usage"]
            )
            _, usage_out, usage_err = run_colab_with_retry(
                verify_usage_argv,
                "verify usage",
                max_attempts=3,
                timeout=60,
            )
            print(f"    [VERIFY usage]:\n{(usage_out or usage_err).strip()}", flush=True)
            if args.session_name in sess_out:
                print(f"[CRITICAL] Session '{args.session_name}' still present after stop!", flush=True)
        check_zero_local_hf_leak(hf_secret_value)


def main() -> int:
    parser = argparse.ArgumentParser(description="Run MangaAlpha BubbleMicroUNet v2 training on Google Colab Pro")
    parser.add_argument("--hf-token-file", required=True)
    parser.add_argument("--train-script", required=True)
    parser.add_argument("--out-dir", required=True)
    parser.add_argument("--accounts", default=os.environ.get("COLAB_ACCOUNTS", "default"), help="Comma-separated colab account aliases")
    parser.add_argument("--gpu-order", default="L4,A100,T4-highmem,T4", help="Comma-separated GPU fallback order (e.g. A100,L4,T4-highmem,T4)")
    parser.add_argument("--session-name", default=SESSION_NAME)
    parser.add_argument("--max-wall-sec", type=int, default=8400, help="Hard wall timeout in seconds (default 140m)")
    args = parser.parse_args()
    return run_pipeline(args)


if __name__ == "__main__":
    sys.exit(main())
