#!/usr/bin/env bash
# Run Go -race tests package-by-package with live start/finish timestamps and
# per-package durations to eliminate silent-timeout false positives.
#
# Usage:
#   scripts/go-test-race.sh                         # all packages (internal/perfbench runs non-race)
#   scripts/go-test-race.sh ./internal/archive ...  # explicit package list
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
TIMEOUT="${GO_TEST_RACE_TIMEOUT:-15m}"
PERFBENCH_PKG="github.com/xJogger/fake-komga-115/internal/perfbench"

full_suite=0
run_perfbench=0
pkgs=()
if [[ $# -eq 0 ]]; then
  full_suite=1
  raw_pkgs="$(go list ./...)"
else
  raw_pkgs="$(go list "$@")"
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
    go test -count=1 -race -timeout "${TIMEOUT}" "${pkg}" || rc=$?
  else
    go test -count=1 -timeout "${TIMEOUT}" "${pkg}" || rc=$?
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

if [[ "${MA_RECORD_GATE_RECEIPT:-}" == "1" && "${full_suite}" -ne 1 ]]; then
  echo "[ERROR] Refusing to record go_race receipt: MA_RECORD_GATE_RECEIPT=1 requires a full-suite run (no package arguments)." >&2
  exit 1
fi

if [[ "${full_suite}" -eq 1 && -f "${REPO_ROOT}/scripts/compute-required-gates.py" ]] && command -v python3 >/dev/null 2>&1 && command -v git >/dev/null 2>&1; then
  head_sha="$(git -C "${REPO_ROOT}" rev-parse --verify HEAD 2>/dev/null || true)"
  if [[ -n "${head_sha}" ]]; then
    wt_clean=0
    if git_status_out="$(git -C "${REPO_ROOT}" status --porcelain --untracked-files=normal 2>/dev/null)" && [[ -z "${git_status_out}" ]]; then
      wt_clean=1
    fi
    if [[ "${MA_RECORD_GATE_RECEIPT:-}" == "0" ]]; then
      echo "[INFO] MA_RECORD_GATE_RECEIPT=0; skipped recording go_race receipt."
    elif [[ "${MA_RECORD_GATE_RECEIPT:-}" == "1" ]]; then
      if [[ "${wt_clean}" -ne 1 ]]; then
        echo "[ERROR] Refusing to record go_race receipt for HEAD (${head_sha}): working tree is dirty or contains untracked files. Commit or clean all changes first." >&2
        exit 1
      fi
      python3 "${REPO_ROOT}/scripts/compute-required-gates.py" \
        --repo "${REPO_ROOT}" \
        --record-receipt go_race \
        --commit "${head_sha}" \
        --status PASS \
        --evidence "scripts/go-test-race.sh (${passed} passed, 0 failed, ${total_elapsed}s)"
    elif [[ "${wt_clean}" -eq 1 ]]; then
      python3 "${REPO_ROOT}/scripts/compute-required-gates.py" \
        --repo "${REPO_ROOT}" \
        --record-receipt go_race \
        --commit "${head_sha}" \
        --status PASS \
        --evidence "scripts/go-test-race.sh (${passed} passed, 0 failed, ${total_elapsed}s)" \
        || echo "[WARN] Failed to record go_race gate receipt (non-fatal)." >&2
    else
      echo "[INFO] Working tree has uncommitted or untracked changes; skipped auto-recording go_race receipt (clean/commit changes first)."
    fi
  fi
fi
