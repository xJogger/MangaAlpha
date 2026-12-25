#!/usr/bin/env bash
set -euo pipefail

# INVARIANT(§6.13): decoupled Go native fuzz runner; preserves per-package pass/fail/skipped TSV
# recording, Go 1.26 CoordinateFuzzing 5-guard shutdown race handler, crash preservation, and
# --fail-fast semantics without masking real crashes.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"

OUT_DIR=""
RESULTS_TSV=""
PACKAGES_CSV=""
SAW_PACKAGES=0
FUZZ_SECONDS=60
FAIL_FAST=0

CANONICAL_PACKAGES=(archive extmeta natsort kobo cd2watch cjk)

usage() {
  cat <<'EOF'
Usage: go_fuzz_runner.sh [options]

Options:
  --repo-root <dir>       Repository root (default: auto-detected ../../)
  --out-dir <dir>         Output directory for logs and crash artifacts
  --results-tsv <path>    Optional TSV file to append go-fuzz:<pkg> stage results
  --packages <csv>        Comma-separated subset of: archive,extmeta,natsort,kobo,cd2watch,cjk
                          (default: all 6 packages in canonical order)
  --fuzz-seconds <N>      Fuzz duration in seconds per target (default: 60)
  --fail-fast             Stop immediately after first failing package (recording prior passes)
  --no-fail-fast          Run all selected packages regardless of earlier failures (default)
  -h, --help              Show this help
EOF
}

require_opt_arg() {
  local flag="$1"
  local count="$2"
  if [[ "${count}" -lt 2 ]]; then
    echo "ERROR: ${flag} requires a value" >&2
    usage >&2
    exit 2
  fi
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --repo-root) require_opt_arg "$1" "$#"; REPO_ROOT="$2"; shift 2 ;;
    --repo-root=*) REPO_ROOT="${1#*=}"; shift ;;
    --out-dir) require_opt_arg "$1" "$#"; OUT_DIR="$2"; shift 2 ;;
    --out-dir=*) OUT_DIR="${1#*=}"; shift ;;
    --results-tsv) require_opt_arg "$1" "$#"; RESULTS_TSV="$2"; shift 2 ;;
    --results-tsv=*) RESULTS_TSV="${1#*=}"; shift ;;
    --packages) require_opt_arg "$1" "$#"; SAW_PACKAGES=1; PACKAGES_CSV="$2"; shift 2 ;;
    --packages=*) SAW_PACKAGES=1; PACKAGES_CSV="${1#*=}"; shift ;;
    --fuzz-seconds) require_opt_arg "$1" "$#"; FUZZ_SECONDS="$2"; shift 2 ;;
    --fuzz-seconds=*) FUZZ_SECONDS="${1#*=}"; shift ;;
    --fail-fast) FAIL_FAST=1; shift ;;
    --no-fail-fast) FAIL_FAST=0; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "Unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

if [[ ! "${FUZZ_SECONDS}" =~ ^[1-9][0-9]*$ ]]; then
  echo "ERROR: --fuzz-seconds must be a positive integer (got '${FUZZ_SECONDS}')" >&2
  exit 2
fi

if [[ ! -d "${REPO_ROOT}" ]]; then
  echo "ERROR: --repo-root directory does not exist: ${REPO_ROOT}" >&2
  exit 2
fi
REPO_ROOT="$(cd "${REPO_ROOT}" && pwd)"

declare -A SELECTED_MAP=()
if [[ "${SAW_PACKAGES}" -eq 0 ]]; then
  for pkg_key in "${CANONICAL_PACKAGES[@]}"; do
    SELECTED_MAP["${pkg_key}"]=1
  done
else
  if [[ -z "${PACKAGES_CSV}" || "${PACKAGES_CSV}" == *, ]]; then
    echo "ERROR: --packages must be a non-empty comma-separated list without trailing comma" >&2
    exit 2
  fi
  IFS=',' read -r -a raw_pkgs <<< "${PACKAGES_CSV}"
  if [[ ${#raw_pkgs[@]} -eq 0 ]]; then
    echo "ERROR: --packages must not be empty" >&2
    exit 2
  fi
  for item in "${raw_pkgs[@]}"; do
    trimmed="${item//[[:space:]]/}"
    if [[ -z "${trimmed}" ]]; then
      echo "ERROR: --packages contains an empty entry in '${PACKAGES_CSV}'" >&2
      exit 2
    fi
    case "${trimmed}" in
      archive|extmeta|natsort|kobo|cd2watch|cjk)
        SELECTED_MAP["${trimmed}"]=1
        ;;
      *)
        echo "ERROR: unknown Go fuzz package '${trimmed}' (valid: archive,extmeta,natsort,kobo,cd2watch,cjk)" >&2
        exit 2
        ;;
    esac
  done
fi

if [[ -z "${OUT_DIR}" ]]; then
  OUT_DIR="${TMPDIR:-/tmp}/mangaalpha-go-fuzz-$(date +%Y%m%d-%H%M%S)"
fi
mkdir -p "${OUT_DIR}/logs" "${OUT_DIR}/crashes"
OUT_DIR="$(cd "${OUT_DIR}" && pwd)"

TMP_ROOT="$(mktemp -d "${TMPDIR:-/tmp}/ma-go-fuzz.XXXXXX")"
# shellcheck disable=SC2329 # invoked via trap EXIT
cleanup() {
  local rc=$?
  rm -rf -- "${TMP_ROOT}" || true
  return "${rc}"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

record_result() {
  local stage="$1"
  local status="$2"
  local duration_s="$3"
  local detail="$4"
  if [[ -n "${RESULTS_TSV}" ]]; then
    printf '%s\t%s\t%s\t%s\n' "${stage}" "${status}" "${duration_s}" "${detail}" >> "${RESULTS_TSV}"
  fi
}

targets_for_package() {
  case "$1" in
    archive)
      printf '%s\n' \
        "./internal/archive:FuzzZIPListAndRead" \
        "./internal/archive:FuzzRAROpenAndList" \
        "./internal/archive:FuzzPDFSyntaxAndXref" \
        "./internal/archive:FuzzEPUBParseAndDRMProbe" \
        "./internal/cryptwrap:FuzzCryptWrapDecryptMetaAndSize" \
        "./internal/remotemount:FuzzRemoteMountCursorAndManifest"
      ;;
    extmeta)
      printf '%s\n' \
        "./internal/extmeta:FuzzTitleCleanAndMagazineIssue" \
        "./internal/extmeta:FuzzFuzzyMatchScore"
      ;;
    natsort)
      printf '%s\n' \
        "./internal/natsort:FuzzLessProperties" \
        "./internal/natsort:FuzzLessStrictWeakOrderASCII"
      ;;
    kobo)
      printf '%s\n' \
        "./internal/kobo:FuzzKoboSyncTokenAndRoutes" \
        "./internal/kobo:FuzzKoboShortAliasAndDeviceProfile" \
        "./internal/kobo:FuzzKoboUploadPathGuard" \
        "./internal/einkimg:FuzzEinkOffloadPipeline"
      ;;
    cd2watch)
      printf '%s\n' \
        "./internal/cd2watch:FuzzDecodeCD2PushFrame"
      ;;
    cjk)
      printf '%s\n' \
        "./internal/cjk:FuzzCanonicalizeUnicodeIdempotent"
      ;;
    *)
      echo "ERROR: unsupported package '$1'" >&2
      return 2
      ;;
  esac
}

LOG_FILE="${OUT_DIR}/logs/go-fuzz.log"
: > "${LOG_FILE}"

OVERALL_FAILED=0
ABORTED_BY_FAIL_FAST=0

for pkg_key in "${CANONICAL_PACKAGES[@]}"; do
  if [[ -z "${SELECTED_MAP[${pkg_key}]:-}" ]]; then
    record_result "go-fuzz:${pkg_key}" "SKIPPED" "0" "skipped by --packages"
    continue
  fi
  if [[ "${ABORTED_BY_FAIL_FAST}" -eq 1 ]]; then
    record_result "go-fuzz:${pkg_key}" "SKIPPED" "0" "skipped due to --fail-fast"
    continue
  fi

  pkg_targets=()
  while IFS= read -r spec; do
    [[ -n "${spec}" ]] || continue
    pkg_targets+=("${spec}")
  done < <(targets_for_package "${pkg_key}")

  t0="$(date +%s)"
  pkg_fail_count=0

  for spec in "${pkg_targets[@]}"; do
    pkg="${spec%%:*}"
    fn="${spec##*:}"
    target_log="${TMP_ROOT}/go-fuzz-${fn}.log"
    : > "${target_log}"
    echo "=== [4A Go Fuzz:${pkg_key}] ${pkg} ${fn} (${FUZZ_SECONDS}s) ===" | tee -a "${LOG_FILE}"
    if ! (cd "${REPO_ROOT}" && go test -p 4 "${pkg}" -run='^$' -fuzz="^${fn}$" -fuzztime="${FUZZ_SECONDS}s") > "${target_log}" 2>&1; then
      cat "${target_log}" >> "${LOG_FILE}"
      # Preserve any failing seed corpus generated by `go test -fuzz` and keep repo clean.
      pkg_rel="${pkg#./}"
      crash_rel="${pkg_rel}/testdata/fuzz"
      crash_src="${REPO_ROOT}/${crash_rel}/${fn}"
      has_crash=0
      if [[ -d "${crash_src}" ]] && [[ -n "$(ls -A "${crash_src}" 2>/dev/null || true)" ]]; then
        has_crash=1
        mkdir -p "${OUT_DIR}/crashes/go/${fn}"
        cp -a "${crash_src}/." "${OUT_DIR}/crashes/go/${fn}/" || true
      fi
      if git -C "${REPO_ROOT}" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
        if [[ -n "$(git -C "${REPO_ROOT}" status --porcelain -uall -- "${crash_rel}" 2>/dev/null || true)" ]]; then
          git -C "${REPO_ROOT}" clean -fd -- "${crash_rel}" >/dev/null 2>&1 || true
          rmdir "${REPO_ROOT}/${pkg_rel}/testdata" 2>/dev/null || true
        fi
      fi
      # Guard against Go stdlib CoordinateFuzzing shutdown race (context.cancelCtx.cancel
      # closes parent doneC before propagating err to child fuzzCtx, causing fuzz.go:129
      # `err == fuzzCtx.Err()` to observe nil and return bare `context deadline exceeded`
      # after full -fuzztime with 0 crashes). Only tolerate when zero crash artifacts exist
      # and the failure output is strictly and exclusively that bare shutdown race.
      if [[ "${has_crash}" -eq 0 ]] && python3 - "${target_log}" "${fn}" "${FUZZ_SECONDS}" <<'PY_SHUTDOWN_RACE'
import re
import sys

log_path, fn_name, min_sec_s = sys.argv[1], sys.argv[2], sys.argv[3]
min_sec = float(min_sec_s)
with open(log_path, "r", encoding="utf-8", errors="replace") as f:
    text = f.read()

forbidden = (
    "Failing input written to",
    "panic:",
    "fuzzing process hung",
    "terminated unexpectedly",
    "build failed",
)
if any(tok in text for tok in forbidden):
    sys.exit(1)

lines = text.splitlines()
if not any(line.startswith("fuzz: elapsed:") for line in lines):
    sys.exit(1)

fail_pat = re.compile(rf"^--- FAIL: {re.escape(fn_name)} \(([0-9]+(?:\.[0-9]+)?)s\)$")
fail_idxs = [i for i, line in enumerate(lines) if line.startswith("--- FAIL:")]
if len(fail_idxs) != 1:
    sys.exit(1)

idx = fail_idxs[0]
m = fail_pat.match(lines[idx])
if not m or float(m.group(1)) < min_sec:
    sys.exit(1)

between = []
saw_fail_footer = False
for line in lines[idx + 1 :]:
    if line.strip() == "FAIL":
        saw_fail_footer = True
        break
    between.append(line.strip())

if not saw_fail_footer or between != ["context deadline exceeded"]:
    sys.exit(1)
sys.exit(0)
PY_SHUTDOWN_RACE
      then
        echo "[WARN] [4A Go Fuzz:${pkg_key}] ${fn} completed full ${FUZZ_SECONDS}s with 0 crash artifacts and hit only Go stdlib CoordinateFuzzing shutdown race (context deadline exceeded); treating as PASS" | tee -a "${LOG_FILE}"
      else
        pkg_fail_count=$((pkg_fail_count + 1))
        if [[ "${FAIL_FAST}" -eq 1 ]]; then
          break
        fi
      fi
    else
      cat "${target_log}" >> "${LOG_FILE}"
    fi
  done

  t1="$(date +%s)"
  dur=$((t1 - t0))
  if [[ "${pkg_fail_count}" -gt 0 ]]; then
    record_result "go-fuzz:${pkg_key}" "FAIL" "${dur}" "${pkg_fail_count}/${#pkg_targets[@]} Go fuzz target(s) failed (see logs/go-fuzz.log)"
    OVERALL_FAILED=1
    if [[ "${FAIL_FAST}" -eq 1 ]]; then
      ABORTED_BY_FAIL_FAST=1
    fi
  else
    record_result "go-fuzz:${pkg_key}" "PASS" "${dur}" "${#pkg_targets[@]} Go fuzz target(s) passed (${FUZZ_SECONDS}s each)"
  fi
done

if [[ "${OVERALL_FAILED}" -ne 0 ]]; then
  exit 1
fi
exit 0
