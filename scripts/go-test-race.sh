#!/usr/bin/env bash
# Run Go -race tests package-by-package with live start/finish timestamps and
# per-package durations to eliminate silent-timeout false positives.
#
# Usage:
#   scripts/go-test-race.sh                           # all packages (internal/perfbench runs non-race)
#   scripts/go-test-race.sh --record-receipt          # all packages + attest Schema v2 go_race receipt
#   scripts/go-test-race.sh ./internal/archive ...    # explicit package list (never attests go_race receipt)
set -euo pipefail

# Auto-serialize heavy Go -race runs via ma-heavy-lock (or custom MA_HEAVY_LOCK_BIN)
# when available on PATH; skipped when lock is already held (MA_HEAVY_LOCK_HELD=1),
# on --help, or on CI/Linux hosts without a heavy compute lock tool. Uses an internal
# re-entry guard so stub/external wrappers cannot trigger infinite recursion while
# preserving the lock tool's own MA_HEAVY_LOCK_HELD semantics.
LOCK_BIN="${MA_HEAVY_LOCK_BIN:-ma-heavy-lock}"
if [[ "${MA_HEAVY_LOCK_HELD:-0}" != "1" && "${_MA_GO_TEST_RACE_LOCK_WRAPPED:-0}" != "1" && "${1:-}" != "-h" && "${1:-}" != "--help" ]]; then
  _resolved_lock_bin=""
  if [[ "${LOCK_BIN}" == */* ]]; then
    if [[ -x "${LOCK_BIN}" ]]; then
      _resolved_lock_bin="${LOCK_BIN}"
    fi
  else
    _resolved_lock_bin="$(command -v "${LOCK_BIN}" 2>/dev/null || true)"
  fi
  if [[ -n "${_resolved_lock_bin}" ]]; then
    export _MA_GO_TEST_RACE_LOCK_WRAPPED=1
    exec "${_resolved_lock_bin}" --label "go-test-race" -- "$0" "$@"
  fi
fi

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
TIMEOUT="${GO_TEST_RACE_TIMEOUT:-15m}"
PERFBENCH_PKG="github.com/xJogger/fake-komga-115/internal/perfbench"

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
Usage: go-test-race.sh [options] [pkg ...]

Options:
  --record-receipt        Require full suite + clean worktree and attest Schema v2 go_race PASS receipt
  --no-receipt            Skip auto-recording go_race receipt
  --receipts-dir <dir>    Override gate receipts directory (default: $MA_GATE_RECEIPTS_DIR)
  -h, --help              Show this help message
EOF
}

pkg_args=()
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
    --)
      shift
      pkg_args+=("$@")
      break
      ;;
    *)
      pkg_args+=("$1")
      shift
      ;;
  esac
done

full_suite=0
run_perfbench=0
pkgs=()
if [[ ${#pkg_args[@]} -eq 0 ]]; then
  full_suite=1
else
  full_suite=0
fi

# INVARIANT(§6.13): sample HEAD before tests start to prevent TOCTOU commit drift.
START_HEAD_SHA=""
if command -v git >/dev/null 2>&1; then
  START_HEAD_SHA="$(git -C "${REPO_ROOT}" rev-parse --verify HEAD^{commit} 2>/dev/null | tr '[:upper:]' '[:lower:]' || true)"
fi

if [[ "${RECORD_RECEIPT}" -eq 1 && "${full_suite}" -ne 1 ]]; then
  echo "[ERROR] Refusing to record go_race receipt: --record-receipt / MA_RECORD_GATE_RECEIPT=1 requires a full-suite run (no package filter arguments)." >&2
  exit 1
fi

if [[ "${RECORD_RECEIPT}" -eq 1 && ! "${START_HEAD_SHA}" =~ ^[0-9a-f]{40}$ ]]; then
  echo "[ERROR] Refusing to record go_race receipt: unable to resolve git HEAD commit SHA." >&2
  exit 1
fi

if [[ "${RECORD_RECEIPT}" -eq 1 ]] && command -v git >/dev/null 2>&1; then
  if ! wt_pre="$(git -C "${REPO_ROOT}" status --porcelain --untracked-files=normal 2>/dev/null)" || [[ -n "${wt_pre}" ]]; then
    echo "[ERROR] Refusing to record go_race receipt: working tree is dirty or contains untracked files. Commit or clean all changes first." >&2
    exit 1
  fi
fi

if [[ "${full_suite}" -eq 1 ]]; then
  raw_pkgs="$(cd "${REPO_ROOT}" && go list ./...)"
else
  raw_pkgs="$(cd "${REPO_ROOT}" && go list "${pkg_args[@]}")"
fi

while IFS= read -r pkg; do
  [[ -n "${pkg}" ]] || continue
  if [[ "${pkg}" == "${PERFBENCH_PKG}" ]]; then
    run_perfbench=1
    continue
  fi
  pkgs+=("${pkg}")
done <<< "${raw_pkgs}"

if (( ${#pkgs[@]} + run_perfbench == 0 )); then
  echo "ERROR: no Go packages resolved to test." >&2
  exit 1
fi

total_start="$(date +%s)"
passed=0
failed_pkgs=()

run_one() {
  local mode="$1"
  local pkg="$2"
  local start_ts start_epoch end_ts end_epoch elapsed rc
  start_ts="$(date -u '+%H:%M:%SZ')"
  start_epoch="$(date +%s)"
  echo "[${start_ts}] START (${mode}) ${pkg}"
  rc=0
  if [[ "${mode}" == "race" ]]; then
    (cd "${REPO_ROOT}" && go test -count=1 -race -timeout "${TIMEOUT}" "${pkg}") || rc=$?
  else
    (cd "${REPO_ROOT}" && go test -count=1 -timeout "${TIMEOUT}" "${pkg}") || rc=$?
  fi
  end_ts="$(date -u '+%H:%M:%SZ')"
  end_epoch="$(date +%s)"
  elapsed=$((end_epoch - start_epoch))
  if [[ ${rc} -eq 0 ]]; then
    echo "[${end_ts}] PASS  (${mode}) ${pkg} (${elapsed}s)"
    passed=$((passed + 1))
  else
    echo "[${end_ts}] FAIL  (${mode}) ${pkg} (rc=${rc}, ${elapsed}s)" >&2
    failed_pkgs+=("${pkg}(${mode})")
  fi
}

if [[ ${#pkgs[@]} -gt 0 ]]; then
  for pkg in "${pkgs[@]}"; do
    run_one "race" "${pkg}"
  done
fi

if [[ ${run_perfbench} -eq 1 ]]; then
  run_one "non-race" "${PERFBENCH_PKG}"
fi

total_elapsed=$(( $(date +%s) - total_start ))
echo "=== Summary: ${passed} passed, ${#failed_pkgs[@]} failed (total ${total_elapsed}s) ==="
if [[ ${#failed_pkgs[@]} -gt 0 ]]; then
  printf 'Failed packages: %s\n' "${failed_pkgs[*]}" >&2
  exit 1
fi

if [[ "${full_suite}" -eq 1 && -f "${REPO_ROOT}/scripts/lib/gate_attestation.py" ]] && command -v python3 >/dev/null 2>&1 && command -v git >/dev/null 2>&1; then
  END_HEAD_SHA="$(git -C "${REPO_ROOT}" rev-parse --verify HEAD^{commit} 2>/dev/null | tr '[:upper:]' '[:lower:]' || true)"
  if [[ -n "${START_HEAD_SHA}" || -n "${END_HEAD_SHA}" || "${RECORD_RECEIPT}" -eq 1 ]]; then
    wt_clean=0
    if git_status_out="$(git -C "${REPO_ROOT}" status --porcelain --untracked-files=normal 2>/dev/null)" && [[ -z "${git_status_out}" ]]; then
      wt_clean=1
    fi

    if [[ "${NO_RECEIPT}" -eq 1 ]]; then
      echo "[INFO] --no-receipt / MA_RECORD_GATE_RECEIPT=0; skipped recording go_race receipt."
    elif [[ "${RECORD_RECEIPT}" -eq 1 || "${wt_clean}" -eq 1 ]]; then
      if [[ -z "${START_HEAD_SHA}" || "${END_HEAD_SHA}" != "${START_HEAD_SHA}" ]]; then
        echo "[ERROR] Refusing to record go_race receipt: git HEAD drifted during run (start=${START_HEAD_SHA:-<unknown>}, end=${END_HEAD_SHA:-<unknown>})." >&2
        exit 1
      fi
      if [[ "${RECORD_RECEIPT}" -eq 1 && "${wt_clean}" -ne 1 ]]; then
        echo "[ERROR] Refusing to record go_race receipt for HEAD (${START_HEAD_SHA}): working tree is dirty or contains untracked files. Commit or clean all changes first." >&2
        exit 1
      fi
      perfbench_bool="false"
      if [[ "${run_perfbench}" -eq 1 ]]; then
        perfbench_bool="true"
      fi
      metrics_json="$(PYTHONDONTWRITEBYTECODE=1 python3 - "${passed}" "${total_elapsed}" "${perfbench_bool}" <<'PY'
import json
import sys

print(json.dumps({
    "full_suite": True,
    "packages_passed": int(sys.argv[1]),
    "packages_failed": 0,
    "perfbench_included": sys.argv[3] == "true",
    "duration_seconds": int(sys.argv[2]),
}, sort_keys=True))
PY
)"
      attest_args=(
        record
        --repo "${REPO_ROOT}"
        --gate go_race
        --status PASS
        --commit "${START_HEAD_SHA}"
        --runner "scripts/go-test-race.sh"
        --evidence "scripts/go-test-race.sh (${passed} passed, 0 failed, ${total_elapsed}s)"
        --metrics-json "${metrics_json}"
      )
      if [[ -n "${RECEIPTS_DIR_ARG}" ]]; then
        attest_args+=(--receipts-dir "${RECEIPTS_DIR_ARG}")
      fi
      if [[ "${RECORD_RECEIPT}" -eq 1 ]]; then
        PYTHONDONTWRITEBYTECODE=1 python3 "${REPO_ROOT}/scripts/lib/gate_attestation.py" "${attest_args[@]}"
      else
        PYTHONDONTWRITEBYTECODE=1 python3 "${REPO_ROOT}/scripts/lib/gate_attestation.py" "${attest_args[@]}" \
          || echo "[WARN] Failed to record go_race gate receipt (non-fatal)." >&2
      fi
    else
      echo "[INFO] Working tree has uncommitted or untracked changes; skipped auto-recording go_race receipt (clean/commit changes first)."
    fi
  fi
fi
