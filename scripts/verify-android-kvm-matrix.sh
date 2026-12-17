#!/usr/bin/env bash
# Authoritative Android KVM Matrix smoke gate runner (WP3).
# Orchestrates scripts/verify-android-emu-smoke.sh across the 3 formal slots:
#   - api23:eink
#   - api34:eink
#   - api34:standard
# Optionally wraps each slot with ANDROID_EMU_WRAPPER and accumulates attested
# per-slot results into the Schema v2 `android_kvm_smoke` receipt via
# `scripts/lib/gate_attestation.py merge-android-slot`.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

SLOT="all"
APK_SINGLE=""
APK_STANDARD=""
APK_EINK=""
APK_DIR=""
SERVER_BIN=""
OUT_DIR=""
SERIAL="${ANDROID_SERIAL:-}"
EMU_WRAPPER="${ANDROID_EMU_WRAPPER:-}"
RECORD_RECEIPT=0
NO_RECEIPT=0
RECEIPTS_DIR_ARG=""

if [[ "${MA_RECORD_GATE_RECEIPT:-}" == "1" ]]; then
  RECORD_RECEIPT=1
elif [[ "${MA_RECORD_GATE_RECEIPT:-}" == "0" ]]; then
  NO_RECEIPT=1
fi

usage() {
  cat <<'EOF'
Usage: verify-android-kvm-matrix.sh [options]

Options:
  --slot <slot>            Slot to run: api34:standard | api34:eink | api23:eink | all (default: all)
  --apk <path>             APK path when running a single slot
  --apk-standard <path>    APK path for standard flavor (api34:standard)
  --apk-eink <path>        APK path for eink flavor (api23:eink, api34:eink)
  --apk-dir <dir>          Directory containing mangaalpha-arm64.apk and/or mangaalpha-eink.apk
  --server-bin <path>      Prebuilt Go server binary (auto-built once with CGO_ENABLED=0 if omitted)
  --out-dir <dir>          Output directory for per-slot screenshots, logs, and summaries
  --serial <serial>        Existing ADB serial (single-slot runs; overrides ANDROID_EMU_WRAPPER)
  --emu-wrapper <path>     Override ANDROID_EMU_WRAPPER launcher executable
  --record-receipt         Require clean worktree and accumulate attested Schema v2 slot receipt
  --no-receipt             Skip recording gate receipt
  --receipts-dir <dir>     Override gate receipts directory (default: $MA_GATE_RECEIPTS_DIR)
  -h, --help               Show this help message

Environment:
  ANDROID_EMU_WRAPPER      Ephemeral KVM emulator launcher (`<wrapper> run --api <N> --memory <MB> --cores <C> -- <cmd>`)
  MA_KVM_MEMORY_API23      RAM MiB for API 23 emulator (default: 2048)
  MA_KVM_MEMORY_API34      RAM MiB for API 34 emulator (default: 4352)
  MA_KVM_CORES             vCPU count for KVM emulator (default: 4)
EOF
}

need_arg() {
  if [[ $# -lt 2 || -z "${2}" ]]; then
    echo "[ERROR] option $1 requires a value" >&2
    usage >&2
    exit 2
  fi
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --slot)
      need_arg "$@"
      SLOT="$2"
      shift 2
      ;;
    --apk)
      need_arg "$@"
      APK_SINGLE="$2"
      shift 2
      ;;
    --apk-standard)
      need_arg "$@"
      APK_STANDARD="$2"
      shift 2
      ;;
    --apk-eink)
      need_arg "$@"
      APK_EINK="$2"
      shift 2
      ;;
    --apk-dir)
      need_arg "$@"
      APK_DIR="$2"
      shift 2
      ;;
    --server-bin)
      need_arg "$@"
      SERVER_BIN="$2"
      shift 2
      ;;
    --out-dir)
      need_arg "$@"
      OUT_DIR="$2"
      shift 2
      ;;
    --serial)
      need_arg "$@"
      SERIAL="$2"
      shift 2
      ;;
    --emu-wrapper)
      need_arg "$@"
      EMU_WRAPPER="$2"
      shift 2
      ;;
    --record-receipt)
      RECORD_RECEIPT=1
      NO_RECEIPT=0
      shift
      ;;
    --no-receipt)
      NO_RECEIPT=1
      RECORD_RECEIPT=0
      shift
      ;;
    --receipts-dir)
      need_arg "$@"
      RECEIPTS_DIR_ARG="$2"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "[ERROR] Unknown argument: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

case "${SLOT}" in
  all)
    SLOTS=("api23:eink" "api34:eink" "api34:standard")
    ;;
  api23:eink|api34:eink|api34:standard)
    SLOTS=("${SLOT}")
    ;;
  *)
    echo "[ERROR] Invalid --slot '${SLOT}' (expected api34:standard, api34:eink, api23:eink, or all)" >&2
    exit 2
    ;;
esac

if [[ -n "${APK_SINGLE}" && "${#SLOTS[@]}" -gt 1 ]]; then
  echo "[ERROR] --apk can only be used with a single --slot; use --apk-standard/--apk-eink/--apk-dir for --slot all" >&2
  exit 2
fi

# INVARIANT(§6.13): sample HEAD before any slot runs to prevent TOCTOU commit drift.
START_HEAD_SHA="$(git -C "${REPO_ROOT}" rev-parse --verify HEAD^{commit} 2>/dev/null | tr '[:upper:]' '[:lower:]' || true)"
if [[ "${RECORD_RECEIPT}" -eq 1 && ! "${START_HEAD_SHA}" =~ ^[0-9a-f]{40}$ ]]; then
  echo "[ERROR] Refusing --record-receipt for android_kvm_smoke: unable to resolve git HEAD commit SHA." >&2
  exit 1
fi

if [[ "${RECORD_RECEIPT}" -eq 1 ]]; then
  if ! wt_status="$(git -C "${REPO_ROOT}" status --porcelain --untracked-files=normal 2>/dev/null)" || [[ -n "${wt_status}" ]]; then
    echo "[ERROR] Refusing --record-receipt for android_kvm_smoke: git working tree is dirty or contains untracked files." >&2
    exit 1
  fi
fi

resolve_apk_for_flavor() {
  local flavor="$1"
  if [[ -n "${APK_SINGLE}" ]]; then
    printf '%s\n' "${APK_SINGLE}"
    return 0
  fi
  if [[ "${flavor}" == "standard" && -n "${APK_STANDARD}" ]]; then
    printf '%s\n' "${APK_STANDARD}"
    return 0
  fi
  if [[ "${flavor}" == "eink" && -n "${APK_EINK}" ]]; then
    printf '%s\n' "${APK_EINK}"
    return 0
  fi

  local candidates=()
  if [[ -n "${APK_DIR}" ]]; then
    if [[ "${flavor}" == "standard" ]]; then
      candidates+=(
        "${APK_DIR}/mangaalpha-arm64.apk"
        "${APK_DIR}/app-standard-release.apk"
        "${APK_DIR}/app-standard-debug.apk"
      )
    else
      candidates+=(
        "${APK_DIR}/mangaalpha-eink.apk"
        "${APK_DIR}/app-eink-release.apk"
        "${APK_DIR}/app-eink-debug.apk"
      )
    fi
  fi

  if [[ "${flavor}" == "standard" ]]; then
    candidates+=(
      "${REPO_ROOT}/android/app/build/outputs/apk/standard/release/mangaalpha-arm64.apk"
      "${REPO_ROOT}/android/app/build/outputs/apk/standard/release/app-standard-release.apk"
      "${REPO_ROOT}/android/app/build/outputs/apk/standard/debug/app-standard-debug.apk"
    )
  else
    candidates+=(
      "${REPO_ROOT}/android/app/build/outputs/apk/eink/release/mangaalpha-eink.apk"
      "${REPO_ROOT}/android/app/build/outputs/apk/eink/release/app-eink-release.apk"
      "${REPO_ROOT}/android/app/build/outputs/apk/eink/debug/app-eink-debug.apk"
    )
  fi

  local c
  for c in "${candidates[@]}"; do
    if [[ -f "${c}" ]]; then
      printf '%s\n' "${c}"
      return 0
    fi
  done
  return 1
}

if [[ -z "${OUT_DIR}" ]]; then
  OUT_DIR="${TMPDIR:-/tmp}/android-kvm-matrix-$(date +%Y%m%d_%H%M%S)"
fi
mkdir -p "${OUT_DIR}"
OUT_DIR="$(cd "${OUT_DIR}" && pwd)"

TMP_DIR=""
cleanup() {
  local rc=$?
  if [[ -n "${TMP_DIR}" && -d "${TMP_DIR}" ]]; then
    rm -rf -- "${TMP_DIR}" || true
  fi
  return "${rc}"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

if [[ -n "${SERVER_BIN}" ]]; then
  if [[ ! -x "${SERVER_BIN}" ]]; then
    echo "[ERROR] --server-bin is not executable or not found: ${SERVER_BIN}" >&2
    exit 1
  fi
  SERVER_BIN="$(cd "$(dirname "${SERVER_BIN}")" && pwd)/$(basename "${SERVER_BIN}")"
else
  TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/ma-android-kvm.XXXXXX")"
  SERVER_BIN="${TMP_DIR}/mangaalpha"
  echo "=== [android_kvm_smoke] Building pure-Go server binary (${SERVER_BIN}) ==="
  (
    cd "${REPO_ROOT}"
    CGO_ENABLED=0 go build -o "${SERVER_BIN}" ./cmd/server
  )
fi

OVERALL_RC=0
SLOT_CORES="${MA_KVM_CORES:-4}"

for slot in "${SLOTS[@]}"; do
  api_tag="${slot%%:*}"
  flavor="${slot##*:}"
  api_level="${api_tag#api}"
  if [[ "${api_level}" == "23" ]]; then
    slot_mem="${MA_KVM_MEMORY_API23:-2048}"
  else
    slot_mem="${MA_KVM_MEMORY_API34:-4352}"
  fi

  if ! apk_path="$(resolve_apk_for_flavor "${flavor}")"; then
    echo "[ERROR] Could not locate ${flavor} APK for slot ${slot} (pass --apk-${flavor} or --apk-dir)" >&2
    exit 1
  fi
  if [[ ! -f "${apk_path}" ]]; then
    echo "[ERROR] APK file not found for slot ${slot}: ${apk_path}" >&2
    exit 1
  fi

  slot_out="${OUT_DIR}/${api_tag}-${flavor}"
  mkdir -p "${slot_out}"
  rm -f "${slot_out}/smoke-summary.json"

  smoke_cmd=(
    bash "${REPO_ROOT}/scripts/verify-android-emu-smoke.sh"
    --flavor "${flavor}"
    --apk "${apk_path}"
    --out-dir "${slot_out}"
    --server-bin "${SERVER_BIN}"
  )
  if [[ -n "${SERIAL}" && "${#SLOTS[@]}" -eq 1 ]]; then
    smoke_cmd+=(--serial "${SERIAL}")
  fi

  echo "=== [android_kvm_smoke] START slot=${slot} (api=${api_level}, flavor=${flavor}, apk=$(basename "${apk_path}")) ==="
  t0="$(date +%s)"
  slot_rc=0
  set +e
  if [[ -z "${SERIAL}" && -n "${EMU_WRAPPER}" ]]; then
    if command -v "${EMU_WRAPPER}" >/dev/null 2>&1 || [[ -x "${EMU_WRAPPER}" ]]; then
      echo "=== [android_kvm_smoke] Launching via ANDROID_EMU_WRAPPER (--api ${api_level} --memory ${slot_mem} --cores ${SLOT_CORES}) ==="
      "${EMU_WRAPPER}" run --api "${api_level}" --memory "${slot_mem}" --cores "${SLOT_CORES}" -- "${smoke_cmd[@]}"
      slot_rc=$?
    else
      echo "[ERROR] ANDROID_EMU_WRAPPER is not executable or not in PATH: ${EMU_WRAPPER}" >&2
      slot_rc=1
    fi
  else
    "${smoke_cmd[@]}"
    slot_rc=$?
  fi
  set -e
  dur=$(( $(date +%s) - t0 ))

  # INVARIANT(§6.13): verify smoke-summary.json exists with exact integer device.sdkInt == api_level and matching flavor.
  slot_metrics_json=""
  if [[ "${slot_rc}" -eq 0 ]]; then
    verify_rc=0
    slot_metrics_json="$(PYTHONDONTWRITEBYTECODE=1 python3 - \
      "${slot_out}/smoke-summary.json" "${api_level}" "${flavor}" "${dur}" "${slot_rc}" <<'PY'
import json
from pathlib import Path
import sys

summary_path = Path(sys.argv[1])
expected_api = int(sys.argv[2])
expected_flavor = sys.argv[3]
dur = int(sys.argv[4])
rc = int(sys.argv[5])

if not summary_path.is_file():
    print(f"[ERROR] Missing smoke-summary.json for slot api{expected_api}:{expected_flavor} at {summary_path}", file=sys.stderr)
    raise SystemExit(1)

try:
    data = json.loads(summary_path.read_text(encoding="utf-8"))
except Exception as exc:
    print(f"[ERROR] Unreadable smoke-summary.json for slot api{expected_api}:{expected_flavor}: {exc}", file=sys.stderr)
    raise SystemExit(1)

if not isinstance(data, dict):
    print(f"[ERROR] smoke-summary.json root must be a JSON object ({summary_path})", file=sys.stderr)
    raise SystemExit(1)

dev = data.get("device")
if not isinstance(dev, dict):
    print(f"[ERROR] smoke-summary.json missing 'device' object ({summary_path})", file=sys.stderr)
    raise SystemExit(1)

sdk_int = dev.get("sdkInt")
if not (isinstance(sdk_int, int) and not isinstance(sdk_int, bool)) or sdk_int != expected_api:
    print(
        f"[ERROR] Android KVM device.sdkInt mismatch for slot api{expected_api}:{expected_flavor}: "
        f"expected exact int {expected_api}, got {sdk_int!r}",
        file=sys.stderr,
    )
    raise SystemExit(1)

actual_flavor = data.get("flavor")
if actual_flavor != expected_flavor:
    print(
        f"[ERROR] Android KVM flavor mismatch for slot api{expected_api}:{expected_flavor}: "
        f"expected {expected_flavor!r}, got {actual_flavor!r}",
        file=sys.stderr,
    )
    raise SystemExit(1)

smoke_status = data.get("status")
if smoke_status != "passed":
    print(
        f"[ERROR] Android KVM smoke-summary.json status is {smoke_status!r} (expected 'passed')",
        file=sys.stderr,
    )
    raise SystemExit(1)

out = {
    "api_level": expected_api,
    "flavor": actual_flavor,
    "sdk_int": sdk_int,
    "smoke_status": smoke_status,
    "duration_seconds": dur,
    "exit_code": rc,
}
if data.get("coldStartTotalTimeMs") is not None:
    out["cold_start_ms"] = data["coldStartTotalTimeMs"]
print(json.dumps(out, sort_keys=True))
PY
)" || verify_rc=$?

    if [[ "${verify_rc}" -eq 0 && -n "${slot_metrics_json}" ]]; then
      echo "=== [android_kvm_smoke] PASS  slot=${slot} (${dur}s) ==="
      slot_passed="true"
    else
      echo "=== [android_kvm_smoke] FAIL  slot=${slot} (smoke-summary.json verification failed, ${dur}s) ===" >&2
      slot_passed="false"
      OVERALL_RC=1
    fi
  else
    echo "=== [android_kvm_smoke] FAIL  slot=${slot} (rc=${slot_rc}, ${dur}s) ===" >&2
    slot_passed="false"
    OVERALL_RC=1
  fi

  if [[ "${NO_RECEIPT}" -eq 0 ]]; then
    if [[ "${slot_passed}" != "true" ]]; then
      echo "[ERROR] Refusing to attest android_kvm_smoke slot ${slot}: slot verification failed." >&2
      continue
    fi

    wt_clean=0
    if wt_status="$(git -C "${REPO_ROOT}" status --porcelain --untracked-files=normal 2>/dev/null)" && [[ -z "${wt_status}" ]]; then
      wt_clean=1
    fi

    if [[ "${RECORD_RECEIPT}" -eq 1 && "${wt_clean}" -ne 1 ]]; then
      echo "[ERROR] Refusing to attest android_kvm_smoke slot ${slot}: working tree is dirty." >&2
      OVERALL_RC=1
    elif [[ "${wt_clean}" -eq 1 ]]; then
      END_HEAD_SHA="$(git -C "${REPO_ROOT}" rev-parse --verify HEAD^{commit} 2>/dev/null | tr '[:upper:]' '[:lower:]' || true)"
      if [[ -z "${START_HEAD_SHA}" || "${END_HEAD_SHA}" != "${START_HEAD_SHA}" ]]; then
        echo "[ERROR] Refusing to attest android_kvm_smoke slot ${slot}: git HEAD drifted during run (start=${START_HEAD_SHA:-<unknown>}, end=${END_HEAD_SHA:-<unknown>})." >&2
        exit 1
      fi
      attest_args=(
        merge-android-slot
        --repo "${REPO_ROOT}"
        --slot "${slot}"
        --passed "${slot_passed}"
        --commit "${START_HEAD_SHA}"
        --runner "scripts/verify-android-kvm-matrix.sh"
        --evidence "scripts/verify-android-kvm-matrix.sh (slot=${slot}, rc=${slot_rc}, ${dur}s)"
        --slot-metrics-json "${slot_metrics_json}"
      )
      if [[ -n "${RECEIPTS_DIR_ARG}" ]]; then
        attest_args+=(--receipts-dir "${RECEIPTS_DIR_ARG}")
      fi
      if [[ "${RECORD_RECEIPT}" -eq 1 ]]; then
        PYTHONDONTWRITEBYTECODE=1 python3 "${REPO_ROOT}/scripts/lib/gate_attestation.py" "${attest_args[@]}"
      else
        PYTHONDONTWRITEBYTECODE=1 python3 "${REPO_ROOT}/scripts/lib/gate_attestation.py" "${attest_args[@]}" \
          || echo "[WARN] Failed to auto-attest android_kvm_smoke slot ${slot} (non-fatal)." >&2
      fi
    else
      echo "[INFO] Working tree dirty; skipped auto-attesting android_kvm_smoke slot ${slot}."
    fi
  fi
done

exit "${OVERALL_RC}"
