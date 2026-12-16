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
RATCHET_BASELINE=""
NO_RATCHET=0
TIGHTEN_RATCHET=0
INIT_RATCHET_BASELINE=0
RECORD_RECEIPT=0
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
  --ratchet-baseline [PATH]     Enable ratchet baseline evaluation (default: <corpus-dir>/known_limitations.json when present)
  --no-ratchet                  Disable ratchet baseline evaluation even if known_limitations.json exists
  --tighten-ratchet             One-way delete newly-PASS entries from known_limitations.json
  --init-ratchet-baseline       Initialize known_limitations.json from current run (refuses if any zero-tolerance violation exists)
  --record-receipt              Record real_bubble_5a PASS receipt via scripts/compute-required-gates.py when verdict passes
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
    --ratchet-baseline)
      if [[ $# -ge 2 && "$2" != -* ]]; then
        RATCHET_BASELINE="$2"
        shift 2
      else
        RATCHET_BASELINE="__AUTO__"
        shift 1
      fi
      ;;
    --no-ratchet)
      NO_RATCHET=1
      shift
      ;;
    --tighten-ratchet)
      TIGHTEN_RATCHET=1
      shift
      ;;
    --init-ratchet-baseline)
      INIT_RATCHET_BASELINE=1
      shift
      ;;
    --record-receipt)
      RECORD_RECEIPT=1
      shift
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

if [[ "${NO_RATCHET}" -eq 1 && ( "${TIGHTEN_RATCHET}" -eq 1 || "${INIT_RATCHET_BASELINE}" -eq 1 ) ]]; then
  echo "ERROR: --no-ratchet cannot be combined with --tighten-ratchet or --init-ratchet-baseline" >&2
  exit 2
fi

RATCHET_ACTIVE=0
if [[ "${NO_RATCHET}" -eq 0 ]]; then
  if [[ "${RATCHET_BASELINE}" == "__AUTO__" ]]; then
    RATCHET_BASELINE="${CORPUS_DIR}/known_limitations.json"
    RATCHET_ACTIVE=1
  elif [[ -n "${RATCHET_BASELINE}" ]]; then
    RATCHET_ACTIVE=1
  elif [[ "${TIGHTEN_RATCHET}" -eq 1 || "${INIT_RATCHET_BASELINE}" -eq 1 || -f "${CORPUS_DIR}/known_limitations.json" ]]; then
    RATCHET_BASELINE="${CORPUS_DIR}/known_limitations.json"
    RATCHET_ACTIVE=1
  fi
fi

if [[ -z "${COMMIT_SHA}" ]]; then
  COMMIT_SHA="${MA_GIT_COMMIT_SHA:-}"
fi
if [[ "${NO_RATCHET}" -eq 1 && ( "${TIGHTEN_RATCHET}" -eq 1 || "${INIT_RATCHET_BASELINE}" -eq 1 ) ]]; then
  echo "ERROR: --no-ratchet cannot be combined with --tighten-ratchet or --init-ratchet-baseline" >&2
  exit 2
fi

RATCHET_ACTIVE=0
if [[ "${NO_RATCHET}" -eq 0 ]]; then
  if [[ "${RATCHET_BASELINE}" == "__AUTO__" ]]; then
    RATCHET_BASELINE="${CORPUS_DIR}/known_limitations.json"
    RATCHET_ACTIVE=1
  elif [[ -n "${RATCHET_BASELINE}" ]]; then
    RATCHET_ACTIVE=1
  elif [[ "${TIGHTEN_RATCHET}" -eq 1 || "${INIT_RATCHET_BASELINE}" -eq 1 || -f "${CORPUS_DIR}/known_limitations.json" ]]; then
    RATCHET_BASELINE="${CORPUS_DIR}/known_limitations.json"
    RATCHET_ACTIVE=1
  fi
fi

if [[ -z "${COMMIT_SHA}" ]]; then
  COMMIT_SHA="$(git -C "${REPO_ROOT}" rev-parse --short HEAD 2>/dev/null || true)"
fi
if [[ "${NO_RATCHET}" -eq 1 && ( "${TIGHTEN_RATCHET}" -eq 1 || "${INIT_RATCHET_BASELINE}" -eq 1 ) ]]; then
  echo "ERROR: --no-ratchet cannot be combined with --tighten-ratchet or --init-ratchet-baseline" >&2
  exit 2
fi

RATCHET_ACTIVE=0
if [[ "${NO_RATCHET}" -eq 0 ]]; then
  if [[ "${RATCHET_BASELINE}" == "__AUTO__" ]]; then
    RATCHET_BASELINE="${CORPUS_DIR}/known_limitations.json"
    RATCHET_ACTIVE=1
  elif [[ -n "${RATCHET_BASELINE}" ]]; then
    RATCHET_ACTIVE=1
  elif [[ "${TIGHTEN_RATCHET}" -eq 1 || "${INIT_RATCHET_BASELINE}" -eq 1 || -f "${CORPUS_DIR}/known_limitations.json" ]]; then
    RATCHET_BASELINE="${CORPUS_DIR}/known_limitations.json"
    RATCHET_ACTIVE=1
  fi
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
  if [[ "${RATCHET_ACTIVE}" -eq 1 && "${INIT_RATCHET_BASELINE}" -eq 0 && -f "${RATCHET_BASELINE}" ]]; then
    cmd+=("--ratchet-baseline" "${RATCHET_BASELINE}")
  else
    cmd+=("--no-ratchet")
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
    if [[ "${RATCHET_ACTIVE}" -eq 1 && "${INIT_RATCHET_BASELINE}" -eq 0 && -f "${RATCHET_BASELINE}" ]]; then
      android_cmd+=("--ratchet-baseline" "${RATCHET_BASELINE}")
    else
      android_cmd+=("--no-ratchet")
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

FINAL_VERDICT="VERDICT: PASS"
if [[ "${OVERALL_RC}" -ne 0 ]]; then
  FINAL_VERDICT="VERDICT: FAIL"
fi

if [[ "${RATCHET_ACTIVE}" -eq 1 ]]; then
  ratchet_cmd=(
    "${PYTHON_BIN}" -m real_bubble_ratchet
    --baseline "${RATCHET_BASELINE}"
    --commit "${COMMIT_SHA}"
    --out-json "${OUT_DIR}/ratchet_summary.json"
  )
  if [[ "${TIGHTEN_RATCHET}" -eq 1 ]]; then
    ratchet_cmd+=("--tighten-ratchet")
  fi
  if [[ "${INIT_RATCHET_BASELINE}" -eq 1 ]]; then
    ratchet_cmd+=("--init-ratchet-baseline")
  fi

  for i in "${!STAGE_NAMES[@]}"; do
    sname="${STAGE_NAMES[$i]}"
    sdir="${STAGE_DIRS[$i]}"
    src="${STAGE_RCS[$i]}"
    if [[ "${sname}" == web:* ]]; then
      if [[ -f "${sdir}/results.json" ]]; then
        ratchet_cmd+=("--web-report" "${sdir}/results.json")
      elif [[ "${src}" -ne 0 ]]; then
        ratchet_cmd+=("--missing-stage" "${sname}")
      fi
    elif [[ "${sname}" == android:* ]]; then
      if [[ -f "${sdir}/android_real_bubble_summary.json" ]]; then
        ratchet_cmd+=("--android-report" "${sdir}/android_real_bubble_summary.json")
      elif [[ "${src}" -ne 0 ]]; then
        ratchet_cmd+=("--missing-stage" "${sname}")
      fi
    fi
  done

  echo ""
  echo "================ Ratchet Baseline Evaluation ================"
  set +e
  PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="${REPO_ROOT}/scripts/lib${PYTHONPATH:+:${PYTHONPATH}}" "${ratchet_cmd[@]}"
  ratchet_rc=$?
  set -e
  OVERALL_RC="${ratchet_rc}"
  if [[ -f "${OUT_DIR}/ratchet_summary.json" ]]; then
    FINAL_VERDICT="$("${PYTHON_BIN}" -c 'import json,sys; print(json.load(open(sys.argv[1], encoding="utf-8")).get("verdict","VERDICT: FAIL"))' "${OUT_DIR}/ratchet_summary.json" 2>/dev/null || echo "VERDICT: FAIL")"
  fi
fi

echo ""
echo "================ Real-Bubble Suite Summary ================"
echo "Commit SHA : ${COMMIT_SHA}"
echo "Corpus dir : ${CORPUS_DIR}"
echo "Output dir : ${OUT_DIR}"
if [[ "${RATCHET_ACTIVE}" -eq 1 ]]; then
  echo "Ratchet    : ${RATCHET_BASELINE}"
fi
echo "Verdict    : ${FINAL_VERDICT}"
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

if [[ "${OVERALL_RC}" -eq 0 && -f "${REPO_ROOT}/scripts/compute-required-gates.py" ]]; then
  FULL_COMMIT_SHA="$(git -C "${REPO_ROOT}" rev-parse --verify HEAD 2>/dev/null || true)"
  if [[ -n "${FULL_COMMIT_SHA}" ]]; then
    if [[ "${RECORD_RECEIPT}" -eq 1 ]]; then
      python3 "${REPO_ROOT}/scripts/compute-required-gates.py" \
        --repo "${REPO_ROOT}" \
        --record-receipt real_bubble_5a \
        --commit "${FULL_COMMIT_SHA}" \
        --status PASS \
        --evidence "verify-real-bubble-suite.sh (${FINAL_VERDICT}, browser=${BROWSER}, with_android=${WITH_ANDROID})"
    else
      echo "Record 5A gate receipt:"
      echo "  python3 scripts/compute-required-gates.py --record-receipt real_bubble_5a --commit ${FULL_COMMIT_SHA} --status PASS --evidence \"verify-real-bubble-suite.sh (${FINAL_VERDICT})\""
    fi
  fi
fi

exit "${OVERALL_RC}"
