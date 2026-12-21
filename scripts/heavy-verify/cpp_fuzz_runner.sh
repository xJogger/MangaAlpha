#!/usr/bin/env bash
set -euo pipefail

# INVARIANT(§6.13): decoupled C++17 ASan+UBSan libFuzzer runner; preserves LLVM compat-libs,
# crash artifact capture, --fail-fast semantics, and --meta-out export for run-all.sh local
# cpp_fuzz_60s attestation.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"

OUT_DIR=""
RESULTS_TSV=""
FUZZ_SECONDS=60
FAIL_FAST=0
META_OUT=""

usage() {
  cat <<'EOF'
Usage: cpp_fuzz_runner.sh [options]

Options:
  --repo-root <dir>       Repository root (default: auto-detected ../../)
  --out-dir <dir>         Output directory for logs and crash artifacts
  --results-tsv <path>    Optional TSV file to append cpp-fuzz stage result
  --fuzz-seconds <N>      Fuzz duration in seconds per target (default: 60)
  --fail-fast             Stop immediately after first failing C++17 fuzz target
  --no-fail-fast          Run all C++17 fuzz targets regardless of earlier failures (default)
  --meta-out <path>       Optional shell-sourceable metadata file for run-all.sh attestation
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
    --fuzz-seconds) require_opt_arg "$1" "$#"; FUZZ_SECONDS="$2"; shift 2 ;;
    --fuzz-seconds=*) FUZZ_SECONDS="${1#*=}"; shift ;;
    --fail-fast) FAIL_FAST=1; shift ;;
    --no-fail-fast) FAIL_FAST=0; shift ;;
    --meta-out) require_opt_arg "$1" "$#"; META_OUT="$2"; shift 2 ;;
    --meta-out=*) META_OUT="${1#*=}"; shift ;;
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

if [[ -z "${OUT_DIR}" ]]; then
  OUT_DIR="${TMPDIR:-/tmp}/mangaalpha-cpp-fuzz-$(date +%Y%m%d-%H%M%S)"
fi
mkdir -p "${OUT_DIR}/logs" "${OUT_DIR}/crashes"
OUT_DIR="$(cd "${OUT_DIR}" && pwd)"

TMP_ROOT="$(mktemp -d "${TMPDIR:-/tmp}/ma-cpp-fuzz.XXXXXX")"
TMP_FUZZ="${TMP_ROOT}/fuzz"
mkdir -p "${TMP_FUZZ}"

cleanup() {
  local rc=$?
  rm -rf -- "${TMP_ROOT}" || true
  return "${rc}"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

CPP_FUZZ_TARGETS_PASSED=0
CPP_FUZZ_CRASHES=0
CPP_FUZZ_TARGET_NAMES=()

write_meta_out() {
  if [[ -z "${META_OUT}" ]]; then
    return 0
  fi
  mkdir -p "$(dirname "${META_OUT}")"
  {
    printf 'CPP_FUZZ_TARGETS_PASSED=%d\n' "${CPP_FUZZ_TARGETS_PASSED}"
    printf 'CPP_FUZZ_CRASHES=%d\n' "${CPP_FUZZ_CRASHES}"
    printf 'CPP_FUZZ_TARGET_NAMES=('
    local first=1
    local tname
    for tname in ${CPP_FUZZ_TARGET_NAMES[@]+"${CPP_FUZZ_TARGET_NAMES[@]}"}; do
      if [[ "${first}" -eq 1 ]]; then
        first=0
      else
        printf ' '
      fi
      printf '%q' "${tname}"
    done
    printf ')\n'
  } > "${META_OUT}"
}

record_result() {
  local stage="$1"
  local status="$2"
  local duration_s="$3"
  local detail="$4"
  if [[ -n "${RESULTS_TSV}" ]]; then
    printf '%s\t%s\t%s\t%s\n' "${stage}" "${status}" "${duration_s}" "${detail}" >> "${RESULTS_TSV}"
  fi
}

t0="$(date +%s)"
LOG_FILE="${OUT_DIR}/logs/cpp-fuzz.log"
: > "${LOG_FILE}"

# Auto-mount optional local LLVM/libtinfo.so.5 compat libraries (idempotent prepend; silent no-op if absent).
if [[ -n "${HOME:-}" ]]; then
  for compat_dir in \
    "${HOME}/.local/opt/llvm-18.1.8/compat-libs/usr/lib/x86_64-linux-gnu" \
    "${HOME}/.local/opt/llvm-18.1.8/compat-libs/lib/x86_64-linux-gnu" \
    "${HOME}/.local/opt/llvm-18.1.8/compat-libs/usr/lib/aarch64-linux-gnu" \
    "${HOME}/.local/opt/llvm-18.1.8/compat-libs/lib/aarch64-linux-gnu"; do
    if [[ -d "${compat_dir}" ]]; then
      case ":${LD_LIBRARY_PATH:-}:" in
        *":${compat_dir}:"*) ;;
        *)
          export LD_LIBRARY_PATH="${compat_dir}${LD_LIBRARY_PATH:+:${LD_LIBRARY_PATH}}"
          ;;
      esac
    fi
  done
fi

if ! command -v clang++ >/dev/null 2>&1; then
  t1="$(date +%s)"
  dur=$((t1 - t0))
  record_result "cpp-fuzz" "FAIL" "${dur}" "clang++ with libFuzzer not found in PATH"
  write_meta_out
  exit 1
fi

JNI_DIR="${REPO_ROOT}/android/app/src/main/jni"
FAIL_COUNT=0
ASAN_OPTS="detect_leaks=0:halt_on_error=1"
UBSAN_OPTS="print_stacktrace=1:halt_on_error=1"

run_one_cpp_fuzzer() {
  local name="$1"
  shift
  local bin="${TMP_FUZZ}/${name}"
  local corpus="${TMP_FUZZ}/corpus-${name}"
  local crash_dir="${TMP_FUZZ}/crash-${name}"
  mkdir -p "${corpus}" "${crash_dir}"
  local target_failed=0
  echo "=== [4A C++17 libFuzzer] Building ${name} ===" | tee -a "${LOG_FILE}"
  if ! clang++ -std=c++17 -O1 -g -fsanitize=fuzzer,address,undefined \
    -I"${JNI_DIR}" "$@" -o "${bin}" -lm >> "${LOG_FILE}" 2>&1; then
    FAIL_COUNT=$((FAIL_COUNT + 1))
    return 1
  fi
  echo "=== [4A C++17 libFuzzer] Running ${name} (${FUZZ_SECONDS}s) ===" | tee -a "${LOG_FILE}"
  if ! ASAN_OPTIONS="${ASAN_OPTS}" UBSAN_OPTIONS="${UBSAN_OPTS}" \
    "${bin}" "${corpus}" \
    -max_total_time="${FUZZ_SECONDS}" \
    -artifact_prefix="${crash_dir}/" >> "${LOG_FILE}" 2>&1; then
    FAIL_COUNT=$((FAIL_COUNT + 1))
    target_failed=1
  fi
  if [[ -n "$(ls -A "${crash_dir}" 2>/dev/null || true)" ]]; then
    mkdir -p "${OUT_DIR}/crashes/cpp/${name}"
    cp -a "${crash_dir}/." "${OUT_DIR}/crashes/cpp/${name}/" || true
    FAIL_COUNT=$((FAIL_COUNT + 1))
    target_failed=1
    CPP_FUZZ_CRASHES=$((CPP_FUZZ_CRASHES + $(find "${crash_dir}" -maxdepth 1 -type f | wc -l)))
  fi
  if [[ "${target_failed}" -eq 0 ]]; then
    CPP_FUZZ_TARGETS_PASSED=$((CPP_FUZZ_TARGETS_PASSED + 1))
    CPP_FUZZ_TARGET_NAMES+=("${name}")
    return 0
  fi
  return 1
}

if ! run_one_cpp_fuzzer "fuzz_bubble_detector" \
  "${JNI_DIR}/bubble_micro_unet_core.cpp" \
  "${JNI_DIR}/bubble_detector_core.cpp" \
  "${JNI_DIR}/tests/fuzz_bubble_detector.cpp"; then
  if [[ "${FAIL_FAST}" -eq 0 ]]; then
    run_one_cpp_fuzzer "fuzz_spatial_color_filter" \
      "${JNI_DIR}/spatial_filter_core.cpp" \
      "${JNI_DIR}/color_lut_core.cpp" \
      "${JNI_DIR}/tests/fuzz_spatial_color_filter.cpp" || true
  fi
else
  run_one_cpp_fuzzer "fuzz_spatial_color_filter" \
    "${JNI_DIR}/spatial_filter_core.cpp" \
    "${JNI_DIR}/color_lut_core.cpp" \
    "${JNI_DIR}/tests/fuzz_spatial_color_filter.cpp" || true
fi

t1="$(date +%s)"
dur=$((t1 - t0))
write_meta_out

if [[ "${FAIL_COUNT}" -gt 0 ]]; then
  record_result "cpp-fuzz" "FAIL" "${dur}" "C++17 libFuzzer reported ${FAIL_COUNT} failure(s) (see logs/cpp-fuzz.log)"
  exit 1
fi

record_result "cpp-fuzz" "PASS" "${dur}" "2 C++17 ASan+UBSan libFuzzer targets passed (${FUZZ_SECONDS}s each)"
exit 0
