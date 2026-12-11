#!/usr/bin/env bash
# Run Go -race tests package-by-package with live start/finish timestamps and
# per-package durations to eliminate silent-timeout false positives.
#
# Usage:
#   scripts/go-test-race.sh                         # all packages (internal/perfbench runs non-race)
#   scripts/go-test-race.sh ./internal/archive ...  # explicit package list
set -euo pipefail

TIMEOUT="${GO_TEST_RACE_TIMEOUT:-15m}"
PERFBENCH_PKG="github.com/xJogger/fake-komga-115/internal/perfbench"

run_perfbench=0
pkgs=()
if [[ $# -eq 0 ]]; then
  run_perfbench=1
  while IFS= read -r pkg; do
    [[ -n "${pkg}" ]] || continue
    if [[ "${pkg}" == "${PERFBENCH_PKG}" ]]; then
      continue
    fi
    pkgs+=("${pkg}")
  done < <(go list ./...)
else
  while IFS= read -r pkg; do
    [[ -n "${pkg}" ]] || continue
    if [[ "${pkg}" == "${PERFBENCH_PKG}" ]]; then
      run_perfbench=1
      continue
    fi
    pkgs+=("${pkg}")
  done < <(go list "$@")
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

for pkg in "${pkgs[@]}"; do
  run_one "race" "${pkg}"
done

if [[ ${run_perfbench} -eq 1 ]]; then
  run_one "non-race" "${PERFBENCH_PKG}"
fi

total_elapsed=$(( $(date +%s) - total_start ))
echo "=== Summary: ${passed} passed, ${#failed_pkgs[@]} failed (total ${total_elapsed}s) ==="
if [[ ${#failed_pkgs[@]} -gt 0 ]]; then
  printf 'Failed packages: %s\n' "${failed_pkgs[*]}" >&2
  exit 1
fi
