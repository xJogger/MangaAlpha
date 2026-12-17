#!/usr/bin/env bash
# Authoritative dual-browser Web Playwright E2E gate runner (WP3).
# Auto-discovers all 6 standard Playwright suites under web/reader/*.e2e.py
# (excluding real_bubble_visual.e2e.py), runs chromium + webkit (12/12 total),
# and attests a Schema v2 HMAC `web_e2e_dual: PASS` receipt on a clean worktree.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

RECORD_RECEIPT=0
NO_RECEIPT=0
SERVER_BIN=""
SKIP_BUILD_READER=0
BROWSERS_CSV="chromium,webkit"
RECEIPTS_DIR_ARG=""

if [[ "${MA_RECORD_GATE_RECEIPT:-}" == "1" ]]; then
  RECORD_RECEIPT=1
elif [[ "${MA_RECORD_GATE_RECEIPT:-}" == "0" ]]; then
  NO_RECEIPT=1
fi

usage() {
  cat <<'EOF'
Usage: verify-web-e2e-dual.sh [options]

Options:
  --record-receipt         Require clean worktree & full chromium+webkit 12/12 run, then attest web_e2e_dual PASS
  --no-receipt             Skip recording gate receipt
  --browsers <csv>         Comma-separated browsers (default: chromium,webkit; --record-receipt requires both)
  --server-bin <path>      Prebuilt Go server binary (skips build-reader.sh and go build)
  --skip-build-reader      Skip scripts/build-reader.sh when reader_dist is already freshly built
  --receipts-dir <dir>     Override gate receipts directory (default: $MA_GATE_RECEIPTS_DIR)
  -h, --help               Show this help message

Environment:
  PLAYWRIGHT_PYTHON        Optional Python interpreter with playwright installed
                           (falls back to playwright-python in PATH, $HOME/.local/bin/playwright-python, then python3)
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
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
    --browsers)
      if [[ $# -lt 2 || -z "${2}" ]]; then
        echo "[ERROR] --browsers requires a value" >&2
        exit 2
      fi
      BROWSERS_CSV="$2"
      shift 2
      ;;
    --server-bin)
      if [[ $# -lt 2 || -z "${2}" ]]; then
        echo "[ERROR] --server-bin requires a value" >&2
        exit 2
      fi
      SERVER_BIN="$2"
      shift 2
      ;;
    --skip-build-reader)
      SKIP_BUILD_READER=1
      shift
      ;;
    --receipts-dir)
      if [[ $# -lt 2 || -z "${2}" ]]; then
        echo "[ERROR] --receipts-dir requires a value" >&2
        exit 2
      fi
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

resolve_playwright_python() {
  if [[ -n "${PLAYWRIGHT_PYTHON:-}" ]]; then
    printf '%s\n' "${PLAYWRIGHT_PYTHON}"
    return 0
  fi
  if command -v playwright-python >/dev/null 2>&1; then
    command -v playwright-python
    return 0
  fi
  if [[ -n "${HOME:-}" && -x "${HOME}/.local/bin/playwright-python" ]]; then
    printf '%s\n' "${HOME}/.local/bin/playwright-python"
    return 0
  fi
  printf '%s\n' "python3"
}

PLAYWRIGHT_PY="$(resolve_playwright_python)"

IFS=',' read -r -a RAW_BROWSERS <<< "${BROWSERS_CSV}"
BROWSERS=()
for b in "${RAW_BROWSERS[@]}"; do
  b_trimmed="${b//[[:space:]]/}"
  [[ -n "${b_trimmed}" ]] || continue
  case "${b_trimmed}" in
    chromium|webkit|firefox)
      BROWSERS+=("${b_trimmed}")
      ;;
    *)
      echo "[ERROR] Unsupported browser '${b_trimmed}' (expected chromium, webkit, or firefox)" >&2
      exit 2
      ;;
  esac
done

if [[ ${#BROWSERS[@]} -eq 0 ]]; then
  echo "[ERROR] No browsers specified" >&2
  exit 2
fi

# Auto-discover standard Playwright E2E suites under web/reader/*.e2e.py
# (excluding real_bubble_visual.e2e.py which belongs to the 5A real-corpus gate).
SUITES=()
SUITE_BASENAMES=()
while IFS= read -r suite_path; do
  [[ -n "${suite_path}" ]] || continue
  base="$(basename "${suite_path}")"
  if [[ "${base}" == "real_bubble_visual.e2e.py" ]]; then
    continue
  fi
  SUITES+=("${suite_path}")
  SUITE_BASENAMES+=("${base}")
done < <(find "${REPO_ROOT}/web/reader" -maxdepth 1 -type f -name '*.e2e.py' | LC_ALL=C sort)

if [[ ${#SUITES[@]} -eq 0 ]]; then
  echo "[ERROR] No web/reader/*.e2e.py suites discovered under ${REPO_ROOT}/web/reader" >&2
  exit 1
fi

is_full_dual_browsers() {
  local sorted
  sorted="$(printf '%s\n' "${BROWSERS[@]}" | LC_ALL=C sort -u | tr '\n' ',' | sed 's/,$//')"
  [[ "${sorted}" == "chromium,webkit" && "${#BROWSERS[@]}" -eq 2 ]]
}

# INVARIANT(§6.13): sample HEAD before E2E suites start to prevent TOCTOU commit drift.
START_HEAD_SHA="$(git -C "${REPO_ROOT}" rev-parse --verify HEAD^{commit} 2>/dev/null | tr '[:upper:]' '[:lower:]' || true)"

if [[ "${RECORD_RECEIPT}" -eq 1 ]]; then
  if [[ ! "${START_HEAD_SHA}" =~ ^[0-9a-f]{40}$ ]]; then
    echo "[ERROR] Refusing --record-receipt for web_e2e_dual: unable to resolve git HEAD commit SHA." >&2
    exit 1
  fi
  if ! is_full_dual_browsers; then
    echo "[ERROR] Refusing --record-receipt for web_e2e_dual: browsers must be exactly chromium,webkit (got '${BROWSERS_CSV}')" >&2
    exit 1
  fi
  if [[ "${#SUITES[@]}" -ne 6 ]]; then
    echo "[ERROR] Refusing --record-receipt for web_e2e_dual: expected 6 web/reader/*.e2e.py suites, discovered ${#SUITES[@]} (${SUITE_BASENAMES[*]})" >&2
    exit 1
  fi
  if ! wt_status="$(git -C "${REPO_ROOT}" status --porcelain --untracked-files=normal 2>/dev/null)" || [[ -n "${wt_status}" ]]; then
    echo "[ERROR] Refusing --record-receipt for web_e2e_dual: git working tree is dirty or contains untracked files." >&2
    exit 1
  fi
fi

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
  if [[ "${SKIP_BUILD_READER}" -eq 0 ]]; then
    echo "=== [web_e2e_dual] Building built-in reader bundle ==="
    bash "${REPO_ROOT}/scripts/build-reader.sh"
  fi
  TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/ma-web-e2e-dual.XXXXXX")"
  SERVER_BIN="${TMP_DIR}/mangaalpha"
  echo "=== [web_e2e_dual] Building pure-Go server binary (${SERVER_BIN}) ==="
  (
    cd "${REPO_ROOT}"
    CGO_ENABLED=0 go build -o "${SERVER_BIN}" ./cmd/server
  )
fi

echo "=== [web_e2e_dual] Python=${PLAYWRIGHT_PY} | Browsers=${BROWSERS[*]} | Suites=${#SUITES[@]} (${SUITE_BASENAMES[*]}) ==="

total_start="$(date +%s)"
suites_passed=0
suites_failed=0
failed_runs=()

for browser in "${BROWSERS[@]}"; do
  for suite in "${SUITES[@]}"; do
    base="$(basename "${suite}")"
    t0="$(date +%s)"
    echo "=== [web_e2e_dual] START browser=${browser} suite=${base} ==="
    rc=0
    set +e
    PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1 FK115_E2E_BROWSER="${browser}" \
      "${PLAYWRIGHT_PY}" "${suite}" "${SERVER_BIN}"
    rc=$?
    set -e
    dur=$(( $(date +%s) - t0 ))
    if [[ "${rc}" -eq 0 ]]; then
      echo "=== [web_e2e_dual] PASS  browser=${browser} suite=${base} (${dur}s) ==="
      suites_passed=$((suites_passed + 1))
    else
      echo "=== [web_e2e_dual] FAIL  browser=${browser} suite=${base} (rc=${rc}, ${dur}s) ===" >&2
      suites_failed=$((suites_failed + 1))
      failed_runs+=("${browser}:${base}(rc=${rc})")
    fi
  done
done

total_elapsed=$(( $(date +%s) - total_start ))
echo "=== [web_e2e_dual] Summary: ${suites_passed} passed, ${suites_failed} failed (${total_elapsed}s) ==="
if [[ "${suites_failed}" -gt 0 ]]; then
  printf 'Failed suites: %s\n' "${failed_runs[*]}" >&2
  exit 1
fi

if [[ "${NO_RECEIPT}" -eq 1 ]]; then
  echo "[INFO] --no-receipt active; skipped attesting web_e2e_dual receipt."
  exit 0
fi

if is_full_dual_browsers && [[ "${suites_passed}" -eq 12 && "${suites_failed}" -eq 0 ]]; then
  wt_clean=0
  if wt_status="$(git -C "${REPO_ROOT}" status --porcelain --untracked-files=normal 2>/dev/null)" && [[ -z "${wt_status}" ]]; then
    wt_clean=1
  fi

  if [[ "${RECORD_RECEIPT}" -eq 1 && "${wt_clean}" -ne 1 ]]; then
    echo "[ERROR] Refusing to attest web_e2e_dual receipt: working tree became dirty during run." >&2
    exit 1
  fi

  if [[ "${wt_clean}" -eq 1 ]]; then
    END_HEAD_SHA="$(git -C "${REPO_ROOT}" rev-parse --verify HEAD^{commit} 2>/dev/null | tr '[:upper:]' '[:lower:]' || true)"
    if [[ -z "${START_HEAD_SHA}" || "${END_HEAD_SHA}" != "${START_HEAD_SHA}" ]]; then
      echo "[ERROR] Refusing to attest web_e2e_dual receipt: git HEAD drifted during run (start=${START_HEAD_SHA:-<unknown>}, end=${END_HEAD_SHA:-<unknown>})." >&2
      exit 1
    fi
    metrics_json="$(PYTHONDONTWRITEBYTECODE=1 python3 - "${suites_passed}" "${suites_failed}" "${total_elapsed}" "${SUITE_BASENAMES[@]}" <<'PY'
import json
import sys

print(json.dumps({
    "browsers": ["chromium", "webkit"],
    "suites": sorted(sys.argv[4:]),
    "suites_passed": int(sys.argv[1]),
    "suites_failed": int(sys.argv[2]),
    "duration_seconds": int(sys.argv[3]),
}, sort_keys=True))
PY
)"
    attest_args=(
      record
      --repo "${REPO_ROOT}"
      --gate web_e2e_dual
      --status PASS
      --commit "${START_HEAD_SHA}"
      --runner "scripts/verify-web-e2e-dual.sh"
      --evidence "scripts/verify-web-e2e-dual.sh (chromium+webkit, ${suites_passed}/12 passed, 0 failed, ${total_elapsed}s)"
      --metrics-json "${metrics_json}"
    )
    if [[ -n "${RECEIPTS_DIR_ARG}" ]]; then
      attest_args+=(--receipts-dir "${RECEIPTS_DIR_ARG}")
    fi
    if [[ "${RECORD_RECEIPT}" -eq 1 ]]; then
      PYTHONDONTWRITEBYTECODE=1 python3 "${REPO_ROOT}/scripts/lib/gate_attestation.py" "${attest_args[@]}"
    else
      PYTHONDONTWRITEBYTECODE=1 python3 "${REPO_ROOT}/scripts/lib/gate_attestation.py" "${attest_args[@]}" \
        || echo "[WARN] Failed to auto-attest web_e2e_dual receipt (non-fatal)." >&2
    fi
  else
    echo "[INFO] Working tree has uncommitted or untracked changes; skipped auto-attesting web_e2e_dual receipt."
  fi
fi
