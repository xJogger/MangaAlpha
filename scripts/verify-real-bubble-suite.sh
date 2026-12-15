#!/usr/bin/env bash
set -euo pipefail

# Unified Real-Manga Bubble Visual & Gesture Conflict Verification Suite (WP6).
# Orchestrates Web (Chromium / WebKit) visual inspection + C1-C6 conflict matrix
# and optional Android KVM emulator real-bubble verification.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

CORPUS_DIR="${REAL_BUBBLE_CORPUS_DIR:-${HOME}/.local/share/fake-komga-115/real-bubble-corpus}"
REQUIRE_CORPUS=0
WEB_ONLY=0
WITH_ANDROID=0
APK_PATH=""
SERVER_BIN=""
BROWSER="chromium"
OUT_DIR=""
MAX_CASES=""
SKIP_CONFLICTS=0
COMMIT_SHA=""
if [[ -z "${PYTHON_BIN:-}" ]]; then
  if command -v playwright-python >/dev/null 2>&1; then
    PYTHON_BIN="$(command -v playwright-python)"
  else
    PYTHON_BIN="python3"
  fi
fi

usage() {
  cat <<'EOF'
Usage: verify-real-bubble-suite.sh [options]

Options:
  --corpus-dir DIR              Real-bubble corpus directory (default: $REAL_BUBBLE_CORPUS_DIR or ~/.local/share/fake-komga-115/real-bubble-corpus)
  --require-corpus              Fail (exit 1) if corpus manifest.json is missing (default: print [SKIP] and exit 0)
  --web-only                    Run only the Web Playwright suite (default when --with-android is not set)
  --with-android                Also invoke scripts/verify-android-real-bubble.sh (optional ANDROID_EMU_WRAPPER launcher)
  --apk PATH                    APK path forwarded to scripts/verify-android-real-bubble.sh
  --server-bin PATH             Prebuilt Go server binary (auto-built via CGO_ENABLED=0 go build if omitted)
  --browser chromium|webkit|both  Web browser engine(s) to verify (default: chromium)
  --out-dir DIR                 Report output directory (default: /tmp/real-bubble-report-YYYYMMDD_HHMMSS)
  --max-cases N                 Optional positive-case limit forwarded to real_bubble_visual.e2e.py
  --skip-conflicts              Skip C1-C6 gesture/menu conflict checks on Web
  --commit-sha SHA              Optional git short commit SHA stamped on sheets & summaries (default: $MA_GIT_COMMIT_SHA or git rev-parse --short HEAD)
  -h, --help                    Show this help message
EOF
}

need_arg() {
  if [[ $# -lt 2 || -z "${2}" ]]; then
    echo "ERROR: option $1 requires a value" >&2
    usage >&2
    exit 2
  fi
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --corpus-dir)
      need_arg "$@"
      CORPUS_DIR="$2"
      shift 2
      ;;
    --require-corpus)
      REQUIRE_CORPUS=1
      shift
      ;;
    --web-only)
      WEB_ONLY=1
      shift
      ;;
    --with-android)
      WITH_ANDROID=1
      shift
      ;;
    --apk)
      need_arg "$@"
      APK_PATH="$2"
      shift 2
      ;;
    --server-bin)
      need_arg "$@"
      SERVER_BIN="$2"
      shift 2
      ;;
    --browser)
      need_arg "$@"
      BROWSER="$2"
      shift 2
      ;;
    --out-dir)
      need_arg "$@"
      OUT_DIR="$2"
      shift 2
      ;;
    --max-cases)
      need_arg "$@"
      MAX_CASES="$2"
      shift 2
      ;;
    --skip-conflicts)
      SKIP_CONFLICTS=1
      shift
      ;;
    --commit-sha)
      need_arg "$@"
      COMMIT_SHA="$2"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "ERROR: unknown argument: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

case "${BROWSER}" in
  chromium|webkit|both) ;;
  *)
    echo "ERROR: invalid --browser '${BROWSER}' (expected chromium, webkit, or both)" >&2
    exit 2
    ;;
esac

if [[ "${WEB_ONLY}" -eq 1 && "${WITH_ANDROID}" -eq 1 ]]; then
  echo "ERROR: --web-only cannot be combined with --with-android" >&2
  exit 2
fi

if [[ -z "${COMMIT_SHA}" ]]; then
  COMMIT_SHA="${MA_GIT_COMMIT_SHA:-}"
fi
if [[ -z "${COMMIT_SHA}" ]]; then
  COMMIT_SHA="$(git -C "${REPO_ROOT}" rev-parse --short HEAD 2>/dev/null || true)"
fi
if [[ -z "${COMMIT_SHA}" ]]; then
  COMMIT_SHA="unknown"
fi
export MA_GIT_COMMIT_SHA="${COMMIT_SHA}"

MANIFEST_PATH="${CORPUS_DIR}/manifest.json"
if [[ ! -f "${MANIFEST_PATH}" ]]; then
  if [[ "${REQUIRE_CORPUS}" -eq 1 ]]; then
    echo "[ERROR] real-bubble-corpus manifest not found at ${MANIFEST_PATH}" >&2
    exit 1
  fi
  echo "[SKIP] real-bubble-corpus not found at ${MANIFEST_PATH} (pass --require-corpus to fail instead)"
  exit 0
fi

WASM_ASSET="${REPO_ROOT}/internal/httpserver/static/reader_dist/models/bubble_core.wasm"
if [[ ! -f "${WASM_ASSET}" ]]; then
  echo "[ERROR] missing built reader WASM asset: ${WASM_ASSET}" >&2
  echo "        Run ./scripts/build-reader.sh first before invoking this suite." >&2
  exit 1
fi

if [[ -z "${OUT_DIR}" ]]; then
  OUT_DIR="/tmp/real-bubble-report-$(date +%Y%m%d_%H%M%S)"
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
  TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/real-bubble-suite.XXXXXX")"
  SERVER_BIN="${TMP_DIR}/mangaalpha"
  echo "==> Building pure-Go server binary (${SERVER_BIN})..."
  (
    cd "${REPO_ROOT}"
    CGO_ENABLED=0 go build -o "${SERVER_BIN}" ./cmd/server
  )
fi

if [[ "${BROWSER}" == "both" ]]; then
  BROWSERS=("chromium" "webkit")
else
  BROWSERS=("${BROWSER}")
fi

USE_SUBDIRS=0
if [[ "${#BROWSERS[@]}" -gt 1 || "${WITH_ANDROID}" -eq 1 ]]; then
  USE_SUBDIRS=1
fi

declare -a STAGE_NAMES=()
declare -a STAGE_RCS=()
declare -a STAGE_DIRS=()
OVERALL_RC=0

for br in "${BROWSERS[@]}"; do
  stage_out="${OUT_DIR}"
  if [[ "${USE_SUBDIRS}" -eq 1 ]]; then
    stage_out="${OUT_DIR}/web-${br}"
  fi
  mkdir -p "${stage_out}"

  cmd=(
    "${PYTHON_BIN}"
    "${REPO_ROOT}/web/reader/real_bubble_visual.e2e.py"
    "--server-bin" "${SERVER_BIN}"
    "--corpus-dir" "${CORPUS_DIR}"
    "--out-dir" "${stage_out}"
    "--browser" "${br}"
    "--commit-sha" "${COMMIT_SHA}"
  )
  if [[ "${REQUIRE_CORPUS}" -eq 1 ]]; then
    cmd+=("--require-corpus")
  fi
  if [[ -n "${MAX_CASES}" ]]; then
    cmd+=("--max-cases" "${MAX_CASES}")
  fi
  if [[ "${SKIP_CONFLICTS}" -eq 1 ]]; then
    cmd+=("--skip-conflicts")
  fi

  echo "==> Running Web real-bubble visual suite (browser=${br}, out=${stage_out})..."
  set +e
  PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1 FK115_E2E_BROWSER="${br}" "${cmd[@]}"
  rc=$?
  set -e

  STAGE_NAMES+=("web:${br}")
  STAGE_RCS+=("${rc}")
  STAGE_DIRS+=("${stage_out}")
  if [[ "${rc}" -ne 0 ]]; then
    OVERALL_RC=1
  fi
done

if [[ "${WITH_ANDROID}" -eq 1 && "${WEB_ONLY}" -eq 0 ]]; then
  ANDROID_SCRIPT="${REPO_ROOT}/scripts/verify-android-real-bubble.sh"
  android_out="${OUT_DIR}/android"
  mkdir -p "${android_out}"

  if [[ ! -f "${ANDROID_SCRIPT}" ]]; then
    echo "[ERROR] Android verification script not found: ${ANDROID_SCRIPT}" >&2
    STAGE_NAMES+=("android:kvm")
    STAGE_RCS+=("1")
    STAGE_DIRS+=("${android_out}")
    OVERALL_RC=1
  else
    android_cmd=(
      "bash" "${ANDROID_SCRIPT}"
      "--corpus-dir" "${CORPUS_DIR}"
      "--out-dir" "${android_out}"
      "--commit-sha" "${COMMIT_SHA}"
    )
    if [[ -n "${SERVER_BIN}" ]]; then
      android_cmd+=("--server-bin" "${SERVER_BIN}")
    fi
    if [[ "${REQUIRE_CORPUS}" -eq 1 ]]; then
      android_cmd+=("--require-corpus")
    fi
    if [[ -n "${APK_PATH}" ]]; then
      android_cmd+=("--apk" "${APK_PATH}")
    fi

    echo "==> Running KVM Android real-bubble suite (out=${android_out}, commit=${COMMIT_SHA})..."
    set +e
    if [[ -z "${ANDROID_SERIAL:-}" && -n "${ANDROID_EMU_WRAPPER:-}" ]]; then
      if command -v "${ANDROID_EMU_WRAPPER}" >/dev/null 2>&1 || [[ -x "${ANDROID_EMU_WRAPPER}" ]]; then
        echo "==> Launching ephemeral KVM Android emulator via ANDROID_EMU_WRAPPER (--api 34 --memory 4352 --cores 4)..."
        MA_GIT_COMMIT_SHA="${COMMIT_SHA}" "${ANDROID_EMU_WRAPPER}" run --api 34 --memory 4352 --cores 4 -- env "MA_GIT_COMMIT_SHA=${COMMIT_SHA}" "${android_cmd[@]}"
        rc=$?
      else
        echo "[ERROR] ANDROID_EMU_WRAPPER is not executable or not in PATH: ${ANDROID_EMU_WRAPPER}" >&2
        rc=1
      fi
    else
      MA_GIT_COMMIT_SHA="${COMMIT_SHA}" "${android_cmd[@]}"
      rc=$?
    fi
    set -e

    STAGE_NAMES+=("android:kvm")
    STAGE_RCS+=("${rc}")
    STAGE_DIRS+=("${android_out}")
    if [[ "${rc}" -ne 0 ]]; then
      OVERALL_RC=1
    fi
  fi
fi

echo ""
echo "================ Real-Bubble Suite Summary ================"
echo "Commit SHA : ${COMMIT_SHA}"
echo "Corpus dir : ${CORPUS_DIR}"
echo "Output dir : ${OUT_DIR}"
for i in "${!STAGE_NAMES[@]}"; do
  st="PASS"
  if [[ "${STAGE_RCS[$i]}" -ne 0 ]]; then
    st="FAIL"
  fi
  printf '  - %-14s : %s (exit=%s) -> %s\n' "${STAGE_NAMES[$i]}" "${st}" "${STAGE_RCS[$i]}" "${STAGE_DIRS[$i]}"
done

echo ""
echo "Generated artifacts:"
find "${OUT_DIR}" -maxdepth 2 -type f \( -name 'contact_sheet_part*.png' -o -name 'android_emu_sheet.png' -o -name 'results.json' -o -name 'REAL_BUBBLE_SUMMARY.md' -o -name '*.json' -o -name '*.md' \) | sort | sed 's/^/  /' || true
echo "==========================================================="

exit "${OVERALL_RC}"
