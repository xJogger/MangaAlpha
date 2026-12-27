#!/usr/bin/env bash
# Authoritative fast_ci gate runner (WP3).
# Runs privacy working-tree scan, decisions ledger parity, UI bundle/syntax/tsc check,
# Node invariant/unit tests, Python gate/harness unit tests, dual-OS `go vet`,
# pure-Go mobile export build, `golangci-lint`, `govulncheck`, and optional sibling
# docs drift check, then attests a Schema v2 HMAC `fast_ci: PASS` receipt on a clean worktree.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

NO_RECEIPT=0
RECEIPTS_DIR_ARG=""

if [[ "${MA_RECORD_GATE_RECEIPT:-}" == "0" ]]; then
  NO_RECEIPT=1
elif [[ "${MA_RECORD_GATE_RECEIPT:-}" == "1" ]]; then
  NO_RECEIPT=0
fi

usage() {
  cat <<'EOF'
Usage: verify-fast-ci.sh [options]

Options:
  --record-receipt        Require clean worktree and attest Schema v2 fast_ci PASS receipt (default)
  --no-receipt            Run all fast_ci checks without writing a gate receipt (for dirty dev runs)
  --receipts-dir <dir>    Override gate receipts directory (default: $MA_GATE_RECEIPTS_DIR)
  -h, --help              Show this help message
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --record-receipt)
      NO_RECEIPT=0
      shift
      ;;
    --no-receipt)
      NO_RECEIPT=1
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

TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/ma-fast-ci.XXXXXX")"
cleanup() {
  local rc=$?
  rm -rf -- "${TMP_DIR}" || true
  return "${rc}"
}
trap cleanup EXIT

# INVARIANT(§6.13): sample HEAD before any check starts to prevent TOCTOU commit drift.
START_HEAD_SHA="$(git -C "${REPO_ROOT}" rev-parse --verify 'HEAD^{commit}' 2>/dev/null | tr '[:upper:]' '[:lower:]' || true)"
if [[ "${NO_RECEIPT}" -eq 0 && ! "${START_HEAD_SHA}" =~ ^[0-9a-f]{40}$ ]]; then
  echo "[ERROR] Refusing to run fast_ci with receipt attestation: unable to resolve git HEAD commit SHA." >&2
  exit 1
fi

resolve_go_tool() {
  local name="$1"
  if command -v "${name}" >/dev/null 2>&1; then
    command -v "${name}"
    return 0
  fi
  if [[ -n "${HOME:-}" && -x "${HOME}/.local/bin/${name}" ]]; then
    printf '%s\n' "${HOME}/.local/bin/${name}"
    return 0
  fi
  local gobin gopath
  gobin="$(go env GOBIN 2>/dev/null || true)"
  if [[ -n "${gobin}" && -x "${gobin}/${name}" ]]; then
    printf '%s\n' "${gobin}/${name}"
    return 0
  fi
  gopath="$(go env GOPATH 2>/dev/null || true)"
  if [[ -n "${gopath}" && -x "${gopath}/bin/${name}" ]]; then
    printf '%s\n' "${gopath}/bin/${name}"
    return 0
  fi
  return 1
}

IS_REAL_REPO=0
if [[ -f "${REPO_ROOT}/.golangci.yml" ]]; then
  IS_REAL_REPO=1
fi

total_start="$(date +%s)"

echo "=== [fast_ci 1/12] Working-tree privacy & secret scan ==="
privacy_json="${TMP_DIR}/privacy.json"
privacy_rc=0
set +e
PYTHONDONTWRITEBYTECODE=1 python3 "${REPO_ROOT}/scripts/privacy-history-scan.py" \
  --repo "${REPO_ROOT}" --working-tree --json > "${privacy_json}"
privacy_rc=$?
set -e

privacy_violations="$(PYTHONDONTWRITEBYTECODE=1 python3 - "${privacy_json}" "${privacy_rc}" <<'PY'
import json
import sys
from pathlib import Path

p = Path(sys.argv[1])
rc = int(sys.argv[2])
try:
    data = json.loads(p.read_text(encoding="utf-8"))
except Exception:
    print(1 if rc != 0 else -1)
    raise SystemExit(0)

findings = data.get("findings") or []
if findings:
    for item in findings[:20]:
        print(
            f"[PRIVACY VIOLATION] {item.get('file')}:{item.get('line')} "
            f"[{item.get('rule_category')}/{item.get('rule_name')}] {item.get('masked_match')}",
            file=sys.stderr,
        )
print(len(findings))
PY
)"

if [[ "${privacy_rc}" -ne 0 || "${privacy_violations}" -ne 0 ]]; then
  echo "[FAIL] privacy-history-scan.py --working-tree failed (rc=${privacy_rc}, violations=${privacy_violations})" >&2
  exit 1
fi
echo "[PASS] privacy-history-scan.py --working-tree (0 violations)"

echo "=== [fast_ci 2/12] Decisions ledger, error codes & quality ratchets ==="
decisions_checked=false
decisions_rc=0
if [[ -f "${REPO_ROOT}/scripts/verify-decisions.py" ]]; then
  decisions_checked=true
  (
    cd "${REPO_ROOT}" \
      && PYTHONDONTWRITEBYTECODE=1 python3 "${REPO_ROOT}/scripts/verify-decisions.py"
  ) || decisions_rc=$?
  if [[ "${decisions_rc}" -ne 0 ]]; then
    echo "[FAIL] scripts/verify-decisions.py failed (rc=${decisions_rc})" >&2
    exit "${decisions_rc}"
  fi
  echo "[PASS] scripts/verify-decisions.py"
elif [[ -f "${REPO_ROOT}/docs/DECISIONS.md" ]]; then
  echo "[FAIL] docs/DECISIONS.md exists but scripts/verify-decisions.py is missing" >&2
  exit 1
else
  echo "[INFO] scripts/verify-decisions.py not present in fixture repo; skipping."
fi

error_codes_checked=false
error_codes_rc=0
if [[ -f "${REPO_ROOT}/scripts/sync-error-codes.py" ]]; then
  error_codes_checked=true
  (
    cd "${REPO_ROOT}" \
      && PYTHONDONTWRITEBYTECODE=1 python3 "${REPO_ROOT}/scripts/sync-error-codes.py" --check
  ) || error_codes_rc=$?
  if [[ "${error_codes_rc}" -ne 0 ]]; then
    echo "[FAIL] scripts/sync-error-codes.py --check failed (rc=${error_codes_rc})" >&2
    exit "${error_codes_rc}"
  fi
  echo "[PASS] scripts/sync-error-codes.py --check"
elif [[ -f "${REPO_ROOT}/tests/contracts/error_codes/error_codes.json" ]]; then
  echo "[FAIL] tests/contracts/error_codes/error_codes.json exists but scripts/sync-error-codes.py is missing" >&2
  exit 1
else
  echo "[INFO] scripts/sync-error-codes.py not present in fixture repo; skipping."
fi

complexity_ratchet_checked=false
complexity_ratchet_rc=0
if [[ -f "${REPO_ROOT}/scripts/verify-complexity-ratchet.py" && -f "${REPO_ROOT}/scripts/complexity_ratchet.json" ]]; then
  complexity_ratchet_checked=true
  (
    cd "${REPO_ROOT}" \
      && PYTHONDONTWRITEBYTECODE=1 python3 "${REPO_ROOT}/scripts/verify-complexity-ratchet.py" --repo "${REPO_ROOT}"
  ) || complexity_ratchet_rc=$?
  if [[ "${complexity_ratchet_rc}" -ne 0 ]]; then
    echo "[FAIL] scripts/verify-complexity-ratchet.py failed (rc=${complexity_ratchet_rc})" >&2
    exit "${complexity_ratchet_rc}"
  fi
  echo "[PASS] scripts/verify-complexity-ratchet.py"
else
  echo "[INFO] scripts/verify-complexity-ratchet.py or baseline not present in fixture repo; skipping."
fi

bestbefore_checked=false
bestbefore_rc=0
if [[ -f "${REPO_ROOT}/scripts/verify-bestbefore.py" ]]; then
  bestbefore_checked=true
  (
    cd "${REPO_ROOT}" \
      && PYTHONDONTWRITEBYTECODE=1 python3 "${REPO_ROOT}/scripts/verify-bestbefore.py" --repo "${REPO_ROOT}"
  ) || bestbefore_rc=$?
  if [[ "${bestbefore_rc}" -ne 0 ]]; then
    echo "[FAIL] scripts/verify-bestbefore.py failed (rc=${bestbefore_rc})" >&2
    exit "${bestbefore_rc}"
  fi
  echo "[PASS] scripts/verify-bestbefore.py"
else
  echo "[INFO] scripts/verify-bestbefore.py not present in fixture repo; skipping."
fi

no_new_cement_checked=false
no_new_cement_rc=0
if [[ -f "${REPO_ROOT}/scripts/verify-no-new-cement.py" && -f "${REPO_ROOT}/scripts/cement_ratchet.json" ]]; then
  no_new_cement_checked=true
  (
    cd "${REPO_ROOT}" \
      && PYTHONDONTWRITEBYTECODE=1 python3 "${REPO_ROOT}/scripts/verify-no-new-cement.py" --repo "${REPO_ROOT}"
  ) || no_new_cement_rc=$?
  if [[ "${no_new_cement_rc}" -ne 0 ]]; then
    echo "[FAIL] scripts/verify-no-new-cement.py failed (rc=${no_new_cement_rc})" >&2
    exit "${no_new_cement_rc}"
  fi
  echo "[PASS] scripts/verify-no-new-cement.py"
else
  echo "[INFO] scripts/verify-no-new-cement.py or baseline not present in fixture repo; skipping."
fi

file_size_ratchet_checked=false
file_size_ratchet_rc=0
if [[ -f "${REPO_ROOT}/scripts/verify-file-size-ratchet.py" && -f "${REPO_ROOT}/scripts/file_size_ratchet.json" ]]; then
  file_size_ratchet_checked=true
  (
    cd "${REPO_ROOT}" \
      && PYTHONDONTWRITEBYTECODE=1 python3 "${REPO_ROOT}/scripts/verify-file-size-ratchet.py" --repo "${REPO_ROOT}"
  ) || file_size_ratchet_rc=$?
  if [[ "${file_size_ratchet_rc}" -ne 0 ]]; then
    echo "[FAIL] scripts/verify-file-size-ratchet.py failed (rc=${file_size_ratchet_rc})" >&2
    exit "${file_size_ratchet_rc}"
  fi
  echo "[PASS] scripts/verify-file-size-ratchet.py"
else
  echo "[INFO] scripts/verify-file-size-ratchet.py or baseline not present in fixture repo; skipping."
fi

# INVARIANT(§6.13): chain multi-statement subshells with explicit `&&` because `|| rc=$?` suppresses `set -e`.
echo "=== [fast_ci 3/12] UI bundle & reader-return syntax check ==="
ui_bundle_args=(--check)
if [[ "${IS_REAL_REPO}" -eq 1 && "${NO_RECEIPT}" -eq 0 ]]; then
  ui_bundle_args=(--check --require-tsc)
fi
ui_bundle_log="${TMP_DIR}/ui-bundle.log"
ui_bundle_rc=0
(
  cd "${REPO_ROOT}" \
    && node scripts/ui-bundle.cjs "${ui_bundle_args[@]}" > "${ui_bundle_log}" \
    && { [[ ! -f "android/app/src/main/assets/reader-return.js" ]] || node --check android/app/src/main/assets/reader-return.js; }
) || ui_bundle_rc=$?
if [[ -s "${ui_bundle_log}" ]]; then
  cat "${ui_bundle_log}"
fi
if [[ "${ui_bundle_rc}" -ne 0 ]]; then
  echo "[FAIL] UI bundle / syntax check failed (rc=${ui_bundle_rc})" >&2
  exit "${ui_bundle_rc}"
fi
ui_tsc_checked=false
if [[ "${IS_REAL_REPO}" -eq 1 && "${NO_RECEIPT}" -eq 0 ]] || grep -q 'OK \[tsc\]:' "${ui_bundle_log}" 2>/dev/null; then
  ui_tsc_checked=true
fi
reader_cache_dir="${FK115_READER_CACHE_DIR:-${REPO_ROOT}/.cache/suwayomi-webui}"
if [[ -f "${REPO_ROOT}/web/reader/apply-host.py" && -d "${reader_cache_dir}" ]]; then
  shopt -s nullglob
  reader_cache_tars=("${reader_cache_dir}"/Suwayomi-WebUI-*.tar.gz)
  shopt -u nullglob
  if [[ -f "${reader_cache_dir}/package.json" || ${#reader_cache_tars[@]} -gt 0 ]]; then
    reader_anchors_rc=0
    (
      cd "${REPO_ROOT}" \
        && PYTHONDONTWRITEBYTECODE=1 python3 web/reader/apply-host.py --verify-anchors-only web/reader/host "${reader_cache_dir}"
    ) || reader_anchors_rc=$?
    if [[ "${reader_anchors_rc}" -ne 0 ]]; then
      echo "[FAIL] web/reader/apply-host.py --verify-anchors-only failed (rc=${reader_anchors_rc})" >&2
      exit "${reader_anchors_rc}"
    fi
  fi
fi
echo "[PASS] UI bundle & syntax check (${ui_bundle_args[*]}, ui_tsc_checked=${ui_tsc_checked})"

echo "=== [fast_ci 4/12] Node test suites (scripts/*.test.cjs) ==="
node_tests_rc=0
(
  cd "${REPO_ROOT}" \
    && shopt -s nullglob \
    && cjs_tests=(scripts/*.test.cjs) \
    && shopt -u nullglob \
    && { [[ ${#cjs_tests[@]} -eq 0 ]] || node --experimental-strip-types --test "${cjs_tests[@]}"; }
) || node_tests_rc=$?
if [[ "${node_tests_rc}" -ne 0 ]]; then
  echo "[FAIL] Node test suites failed (rc=${node_tests_rc})" >&2
  exit "${node_tests_rc}"
fi
echo "[PASS] Node test suites"

echo "=== [fast_ci 5/12] Python unit tests (scripts/, scripts/ci/, scripts/heavy-verify/) ==="
py_tests_rc=0
(
  cd "${REPO_ROOT}" \
    && PYTHONDONTWRITEBYTECODE=1 \
      PYTHONPATH="${REPO_ROOT}/scripts/lib${PYTHONPATH:+:${PYTHONPATH}}" \
      python3 -m unittest discover -s scripts -p 'test_*.py' \
    && { [[ ! -d scripts/ci ]] || PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s scripts/ci -p 'test_*.py'; } \
    && { [[ ! -d scripts/heavy-verify ]] || PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s scripts/heavy-verify -p 'test_*.py'; }
) || py_tests_rc=$?
if [[ "${py_tests_rc}" -ne 0 ]]; then
  echo "[FAIL] Python unit tests failed (rc=${py_tests_rc})" >&2
  exit "${py_tests_rc}"
fi
echo "[PASS] Python unit tests"

echo "=== [fast_ci 6/12] Cross-language differential parity (scripts/verify-cross-lang-parity.py) ==="
cross_lang_parity_checked=false
cross_lang_parity_rc=0
if [[ -f "${REPO_ROOT}/scripts/verify-cross-lang-parity.py" ]]; then
  cross_lang_parity_checked=true
  (
    cd "${REPO_ROOT}" \
      && PYTHONDONTWRITEBYTECODE=1 python3 "${REPO_ROOT}/scripts/verify-cross-lang-parity.py" --repo "${REPO_ROOT}"
  ) || cross_lang_parity_rc=$?
  if [[ "${cross_lang_parity_rc}" -ne 0 ]]; then
    echo "[FAIL] scripts/verify-cross-lang-parity.py failed (rc=${cross_lang_parity_rc})" >&2
    exit "${cross_lang_parity_rc}"
  fi
  echo "[PASS] scripts/verify-cross-lang-parity.py"
else
  echo "[INFO] scripts/verify-cross-lang-parity.py not present in fixture repo; skipping."
fi

echo "=== [fast_ci 7/12] go vet ./... ==="
go_vet_rc=0
(
  cd "${REPO_ROOT}" \
    && go vet ./...
) || go_vet_rc=$?
if [[ "${go_vet_rc}" -ne 0 ]]; then
  echo "[FAIL] go vet ./... failed (rc=${go_vet_rc})" >&2
  exit "${go_vet_rc}"
fi
echo "[PASS] go vet ./..."

echo "=== [fast_ci 8/12] GOOS=windows GOARCH=amd64 go vet ./... ==="
go_vet_windows_rc=0
(
  cd "${REPO_ROOT}" \
    && GOOS=windows GOARCH=amd64 go vet ./...
) || go_vet_windows_rc=$?
if [[ "${go_vet_windows_rc}" -ne 0 ]]; then
  echo "[FAIL] GOOS=windows GOARCH=amd64 go vet ./... failed (rc=${go_vet_windows_rc})" >&2
  exit "${go_vet_windows_rc}"
fi
echo "[PASS] GOOS=windows GOARCH=amd64 go vet ./..."

echo "=== [fast_ci 9/12] Pure-Go mobile export build (CGO_ENABLED=0 go build ./mobile/...) ==="
mobile_build_checked=false
mobile_build_rc=0
if [[ -d "${REPO_ROOT}/mobile" ]]; then
  mobile_build_checked=true
  (
    cd "${REPO_ROOT}" \
      && CGO_ENABLED=0 go build ./mobile/...
  ) || mobile_build_rc=$?
  if [[ "${mobile_build_rc}" -ne 0 ]]; then
    echo "[FAIL] CGO_ENABLED=0 go build ./mobile/... failed (rc=${mobile_build_rc})" >&2
    exit "${mobile_build_rc}"
  fi
  echo "[PASS] CGO_ENABLED=0 go build ./mobile/..."
else
  echo "[INFO] mobile/ directory not present in fixture repo; skipping."
fi

echo "=== [fast_ci 10/12] golangci-lint run --timeout=5m ==="
golangci_lint_checked=false
golangci_lint_rc=0
if [[ "${IS_REAL_REPO}" -eq 0 ]]; then
  echo "[INFO] .golangci.yml not present in fixture repo; skipping golangci-lint."
elif GOLANGCI_LINT_BIN="$(resolve_go_tool golangci-lint)"; then
  golangci_lint_checked=true
  (
    cd "${REPO_ROOT}" \
      && "${GOLANGCI_LINT_BIN}" run --timeout=5m
  ) || golangci_lint_rc=$?
  if [[ "${golangci_lint_rc}" -ne 0 ]]; then
    echo "[FAIL] golangci-lint run --timeout=5m failed (rc=${golangci_lint_rc})" >&2
    exit "${golangci_lint_rc}"
  fi
  echo "[PASS] golangci-lint run --timeout=5m"
elif [[ "${NO_RECEIPT}" -eq 0 ]]; then
  echo "[FAIL] golangci-lint not found on PATH/~/.local/bin/GOPATH (required for authoritative fast_ci receipt attestation)." >&2
  exit 1
else
  echo "[WARN] golangci-lint not found on PATH/~/.local/bin/GOPATH; skipping (--no-receipt mode)."
fi

echo "=== [fast_ci 11/12] govulncheck ./... ==="
govulncheck_checked=false
govulncheck_rc=0
if [[ "${IS_REAL_REPO}" -eq 0 ]]; then
  echo "[INFO] .golangci.yml not present in fixture repo; skipping govulncheck."
elif [[ "${MA_FAST_CI_OFFLINE:-0}" == "1" ]]; then
  echo "[INFO] MA_FAST_CI_OFFLINE=1 set; skipping govulncheck."
elif GOVULNCHECK_BIN="$(resolve_go_tool govulncheck)"; then
  govulncheck_checked=true
  (
    cd "${REPO_ROOT}" \
      && "${GOVULNCHECK_BIN}" ./...
  ) || govulncheck_rc=$?
  if [[ "${govulncheck_rc}" -ne 0 ]]; then
    echo "[FAIL] govulncheck ./... failed (rc=${govulncheck_rc})" >&2
    exit "${govulncheck_rc}"
  fi
  echo "[PASS] govulncheck ./..."
elif [[ "${NO_RECEIPT}" -eq 0 ]]; then
  echo "[FAIL] govulncheck not found on PATH/~/.local/bin/GOPATH (required for authoritative fast_ci receipt attestation; set MA_FAST_CI_OFFLINE=1 for offline runs)." >&2
  exit 1
else
  echo "[WARN] govulncheck not found on PATH/~/.local/bin/GOPATH; skipping (--no-receipt mode)."
fi

echo "=== [fast_ci 12/12] Optional sibling docs drift check ==="
DOCS_REPO="${DOCS_REPO_DIR:-${MA_DOCS_REPO:-$(cd "${REPO_ROOT}/.." && pwd)/MangaAlpha-docs}}"
docs_drift_checked=false
docs_drift_rc=0
if [[ -f "${DOCS_REPO}/tools/docs-capture/check_drift.py" ]]; then
  docs_drift_checked=true
  echo "Detected sibling docs drift checker: ${DOCS_REPO}/tools/docs-capture/check_drift.py"
  (
    cd "${REPO_ROOT}" \
      && PYTHONDONTWRITEBYTECODE=1 python3 "${DOCS_REPO}/tools/docs-capture/check_drift.py" \
        --source-repo "${REPO_ROOT}"
  ) || docs_drift_rc=$?
  if [[ "${docs_drift_rc}" -ne 0 ]]; then
    echo "[FAIL] Docs drift check failed (rc=${docs_drift_rc})" >&2
    exit "${docs_drift_rc}"
  fi
  echo "[PASS] Docs drift check"
else
  echo "[INFO] Sibling docs drift checker not found at ${DOCS_REPO}/tools/docs-capture/check_drift.py; skipping."
fi

total_elapsed=$(( $(date +%s) - total_start ))
echo "=== [fast_ci] ALL CHECKS PASSED (${total_elapsed}s) ==="

if [[ "${NO_RECEIPT}" -eq 1 ]]; then
  echo "[INFO] --no-receipt active; skipped attesting fast_ci receipt."
  exit 0
fi

wt_status=""
if ! wt_status="$(git -C "${REPO_ROOT}" status --porcelain --untracked-files=normal 2>/dev/null)" || [[ -n "${wt_status}" ]]; then
  echo "[ERROR] Refusing to attest fast_ci receipt: git working tree is dirty or contains untracked files." >&2
  echo "        Commit/clean all changes, or pass --no-receipt for local dirty-worktree dev runs." >&2
  exit 1
fi

END_HEAD_SHA="$(git -C "${REPO_ROOT}" rev-parse --verify 'HEAD^{commit}' 2>/dev/null | tr '[:upper:]' '[:lower:]' || true)"
if [[ -z "${START_HEAD_SHA}" || "${END_HEAD_SHA}" != "${START_HEAD_SHA}" ]]; then
  echo "[ERROR] Refusing to attest fast_ci receipt: git HEAD drifted during run (start=${START_HEAD_SHA:-<unknown>}, end=${END_HEAD_SHA:-<unknown>})." >&2
  exit 1
fi

metrics_json="$(PYTHONDONTWRITEBYTECODE=1 python3 - \
  "${privacy_rc}" "${privacy_violations}" "${decisions_checked}" "${decisions_rc}" \
  "${error_codes_checked}" "${error_codes_rc}" \
  "${complexity_ratchet_checked}" "${complexity_ratchet_rc}" \
  "${bestbefore_checked}" "${bestbefore_rc}" \
  "${no_new_cement_checked}" "${no_new_cement_rc}" \
  "${file_size_ratchet_checked}" "${file_size_ratchet_rc}" \
  "${ui_bundle_rc}" "${ui_tsc_checked}" "${node_tests_rc}" "${py_tests_rc}" \
  "${cross_lang_parity_checked}" "${cross_lang_parity_rc}" \
  "${go_vet_rc}" "${go_vet_windows_rc}" \
  "${mobile_build_checked}" "${mobile_build_rc}" \
  "${golangci_lint_checked}" "${golangci_lint_rc}" \
  "${govulncheck_checked}" "${govulncheck_rc}" \
  "${docs_drift_checked}" "${docs_drift_rc}" "${total_elapsed}" <<'PY'
import json
import sys

print(json.dumps({
    "privacy_rc": int(sys.argv[1]),
    "privacy_violations": int(sys.argv[2]),
    "decisions_checked": sys.argv[3] == "true",
    "decisions_rc": int(sys.argv[4]),
    "error_codes_checked": sys.argv[5] == "true",
    "error_codes_rc": int(sys.argv[6]),
    "complexity_ratchet_checked": sys.argv[7] == "true",
    "complexity_ratchet_rc": int(sys.argv[8]),
    "bestbefore_checked": sys.argv[9] == "true",
    "bestbefore_rc": int(sys.argv[10]),
    "no_new_cement_checked": sys.argv[11] == "true",
    "no_new_cement_rc": int(sys.argv[12]),
    "file_size_ratchet_checked": sys.argv[13] == "true",
    "file_size_ratchet_rc": int(sys.argv[14]),
    "ui_bundle_rc": int(sys.argv[15]),
    "ui_tsc_checked": sys.argv[16] == "true",
    "node_tests_rc": int(sys.argv[17]),
    "py_tests_rc": int(sys.argv[18]),
    "cross_lang_parity_checked": sys.argv[19] == "true",
    "cross_lang_parity_rc": int(sys.argv[20]),
    "go_vet_rc": int(sys.argv[21]),
    "go_vet_windows_rc": int(sys.argv[22]),
    "mobile_build_checked": sys.argv[23] == "true",
    "mobile_build_rc": int(sys.argv[24]),
    "golangci_lint_checked": sys.argv[25] == "true",
    "golangci_lint_rc": int(sys.argv[26]),
    "govulncheck_checked": sys.argv[27] == "true",
    "govulncheck_rc": int(sys.argv[28]),
    "docs_drift_checked": sys.argv[29] == "true",
    "docs_drift_rc": int(sys.argv[30]),
    "duration_seconds": int(sys.argv[31]),
}, sort_keys=True))
PY
)"

attest_args=(
  record
  --repo "${REPO_ROOT}"
  --gate fast_ci
  --status PASS
  --commit "${START_HEAD_SHA}"
  --runner "scripts/verify-fast-ci.sh"
  --evidence "scripts/verify-fast-ci.sh (0 privacy violations, docs_drift_checked=${docs_drift_checked}, ${total_elapsed}s)"
  --metrics-json "${metrics_json}"
)
if [[ -n "${RECEIPTS_DIR_ARG}" ]]; then
  attest_args+=(--receipts-dir "${RECEIPTS_DIR_ARG}")
fi

PYTHONDONTWRITEBYTECODE=1 python3 "${REPO_ROOT}/scripts/lib/gate_attestation.py" "${attest_args[@]}"
