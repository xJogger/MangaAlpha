#!/usr/bin/env bash
set -euo pipefail

# Unified Heavy Verification Entrypoint (4A Go/C++17 Fuzz + 4B dm-delay Soak/Chaos + Resource Matrix + 4C ARM64 Docker/Redroid APK).
# Produces:
#   - <out-dir>/HEAVY_VERIFY_REPORT.md
#   - <out-dir>/heavy-verify.json
#   - <out-dir>/crashes/ (if any Go or C++ fuzz crash reproducer is discovered)

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"

OUT_DIR=""
FUZZ_SECONDS=60
SCALE="c1"
SOAK_SECONDS=300
CHAOS_STORM_SECONDS=6
USE_DM_DELAY=1
DM_READ_DELAY_MS=10
DM_WRITE_DELAY_MS=14
IMAGE_SIZE_GB=30
APK_DIR=""
SKIP_FUZZ=0
SKIP_GO_FUZZ=0
SKIP_CPP_FUZZ=0
ONLY_CPP_FUZZ=0
SAW_SKIP_FUZZ=0
SAW_SKIP_GO_FUZZ=0
SAW_SKIP_CPP_FUZZ=0
GO_FUZZ_PACKAGES=""
SAW_GO_FUZZ_PACKAGES=0
FAIL_FAST=0
SKIP_SOAK=0
SKIP_RESOURCE_MATRIX=0
SKIP_DOCKER=0
SKIP_APK=0
RECORD_RECEIPT=0
NO_RECEIPT=0
RECEIPTS_DIR_ARG=""

GO_FUZZ_CANONICAL_PACKAGES=(archive extmeta natsort kobo cd2watch cjk)

if [[ "${MA_RECORD_GATE_RECEIPT:-}" == "1" ]]; then
  RECORD_RECEIPT=1
elif [[ "${MA_RECORD_GATE_RECEIPT:-}" == "0" ]]; then
  NO_RECEIPT=1
fi

usage() {
  cat <<'EOF'
Usage: run-all.sh [options]

Options:
  --out-dir <dir>              Output directory for reports and crash artifacts
  --fuzz-seconds <N>           Fuzz duration in seconds per target (default: 60)
  --scale c1|medium|smoke      perfseed synthetic fixture scale (default: c1)
  --soak-seconds <N>           Mixed-workload soak duration in seconds (default: 300)
  --chaos-storm-seconds <N>    Pre-SIGKILL write storm duration in seconds (default: 6)
  --use-dm-delay               Use Linux dm-delay slow-HDD block device (default, needs root)
  --no-dm-delay                Run soak/chaos directly on work directory (non-root mode)
  --dm-read-delay-ms <N>       dm-delay read latency in ms (default: 10)
  --dm-write-delay-ms <N>      dm-delay write latency in ms (default: 14)
  --image-size-gb <N>          Sparse ext4 backing image size in GiB (default: 30)
  --apk-dir <dir>              Directory containing mangaalpha-arm64.apk and/or mangaalpha-eink.apk
  --skip-fuzz                  Skip Stage 1 (both Go + C++17 fuzzing)
  --skip-go-fuzz               Skip Stage 1 Go native fuzzing only (still runs C++17 libFuzzer)
  --go-fuzz-packages <csv>     Run only a subset of Go fuzz packages:
                               archive,extmeta,natsort,kobo,cd2watch,cjk
  --skip-cpp-fuzz              Skip Stage 1 C++17 libFuzzer only (still runs Go native fuzzing)
  --only-cpp-fuzz              Run only Stage 1 C++17 libFuzzer (shorthand for --skip-go-fuzz --skip-soak --skip-resource-matrix --skip-docker --skip-apk)
  --skip-soak                  Skip Stage 2 (dm-delay soak + SIGKILL chaos audit)
  --skip-resource-matrix       Skip Stage 2b (4-profile cgroup/cpuset/VMA resource matrix)
  --skip-docker                Skip Stage 3 Part 1 (Docker production image E2E)
  --skip-apk                   Skip Stage 3 Part 2 (Redroid ARM64 Release APK smoke)
  --fail-fast                  Abort remaining stages on first failure (still writes heavy-verify.json)
  --no-fail-fast               Run all selected stages even after an earlier failure (default)
  --record-receipt             Require clean worktree and attest Schema v2 cpp_fuzz_60s receipt when C++ fuzz passes
  --no-receipt                 Skip recording gate receipt
  --receipts-dir <dir>         Override gate receipts directory (default: $MA_GATE_RECEIPTS_DIR)
  -h, --help                   Show this help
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
    --out-dir) require_opt_arg "$1" "$#"; OUT_DIR="$2"; shift 2 ;;
    --fuzz-seconds) require_opt_arg "$1" "$#"; FUZZ_SECONDS="$2"; shift 2 ;;
    --scale) require_opt_arg "$1" "$#"; SCALE="$2"; shift 2 ;;
    --soak-seconds) require_opt_arg "$1" "$#"; SOAK_SECONDS="$2"; shift 2 ;;
    --chaos-storm-seconds) require_opt_arg "$1" "$#"; CHAOS_STORM_SECONDS="$2"; shift 2 ;;
    --use-dm-delay) USE_DM_DELAY=1; shift ;;
    --no-dm-delay) USE_DM_DELAY=0; shift ;;
    --dm-read-delay-ms) require_opt_arg "$1" "$#"; DM_READ_DELAY_MS="$2"; shift 2 ;;
    --dm-write-delay-ms) require_opt_arg "$1" "$#"; DM_WRITE_DELAY_MS="$2"; shift 2 ;;
    --image-size-gb) require_opt_arg "$1" "$#"; IMAGE_SIZE_GB="$2"; shift 2 ;;
    --apk-dir) require_opt_arg "$1" "$#"; APK_DIR="$2"; shift 2 ;;
    --skip-fuzz) SAW_SKIP_FUZZ=1; SKIP_FUZZ=1; SKIP_GO_FUZZ=1; SKIP_CPP_FUZZ=1; shift ;;
    --skip-go-fuzz) SAW_SKIP_GO_FUZZ=1; SKIP_GO_FUZZ=1; shift ;;
    --go-fuzz-packages) require_opt_arg "$1" "$#"; SAW_GO_FUZZ_PACKAGES=1; GO_FUZZ_PACKAGES="$2"; shift 2 ;;
    --go-fuzz-packages=*) SAW_GO_FUZZ_PACKAGES=1; GO_FUZZ_PACKAGES="${1#*=}"; shift ;;
    --skip-cpp-fuzz) SAW_SKIP_CPP_FUZZ=1; SKIP_CPP_FUZZ=1; shift ;;
    --only-cpp-fuzz)
      ONLY_CPP_FUZZ=1
      SKIP_FUZZ=0
      SKIP_GO_FUZZ=1
      SKIP_CPP_FUZZ=0
      SKIP_SOAK=1
      SKIP_RESOURCE_MATRIX=1
      SKIP_DOCKER=1
      SKIP_APK=1
      shift
      ;;
    --skip-soak) SKIP_SOAK=1; shift ;;
    --skip-resource-matrix) SKIP_RESOURCE_MATRIX=1; shift ;;
    --skip-docker) SKIP_DOCKER=1; shift ;;
    --skip-apk) SKIP_APK=1; shift ;;
    --fail-fast) FAIL_FAST=1; shift ;;
    --no-fail-fast) FAIL_FAST=0; shift ;;
    --record-receipt) RECORD_RECEIPT=1; NO_RECEIPT=0; shift ;;
    --no-receipt) NO_RECEIPT=1; RECORD_RECEIPT=0; shift ;;
    --receipts-dir)
      if [[ $# -lt 2 || -z "${2}" ]]; then
        echo "ERROR: --receipts-dir requires a value" >&2
        exit 2
      fi
      RECEIPTS_DIR_ARG="$2"; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "Unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

if [[ "${ONLY_CPP_FUZZ}" -eq 1 && ( "${SAW_SKIP_FUZZ}" -eq 1 || "${SAW_SKIP_CPP_FUZZ}" -eq 1 ) ]]; then
  echo "ERROR: --only-cpp-fuzz cannot be combined with --skip-fuzz or --skip-cpp-fuzz" >&2
  usage >&2
  exit 2
fi

if [[ "${SAW_GO_FUZZ_PACKAGES}" -eq 1 ]]; then
  if [[ -z "${GO_FUZZ_PACKAGES}" || "${GO_FUZZ_PACKAGES}" == *, ]]; then
    echo "ERROR: --go-fuzz-packages must be a non-empty comma-separated list without trailing comma" >&2
    usage >&2
    exit 2
  fi
  if [[ "${SAW_SKIP_FUZZ}" -eq 1 || "${SAW_SKIP_GO_FUZZ}" -eq 1 || "${ONLY_CPP_FUZZ}" -eq 1 ]]; then
    echo "ERROR: --go-fuzz-packages cannot be combined with --skip-fuzz, --skip-go-fuzz, or --only-cpp-fuzz" >&2
    usage >&2
    exit 2
  fi
  IFS=',' read -r -a _validate_pkgs <<< "${GO_FUZZ_PACKAGES}"
  for _p in "${_validate_pkgs[@]}"; do
    _trimmed="${_p//[[:space:]]/}"
    if [[ -z "${_trimmed}" ]]; then
      echo "ERROR: --go-fuzz-packages contains an empty entry in '${GO_FUZZ_PACKAGES}'" >&2
      exit 2
    fi
    case "${_trimmed}" in
      archive|extmeta|natsort|kobo|cd2watch|cjk) ;;
      *)
        echo "ERROR: unknown package '${_trimmed}' in --go-fuzz-packages (valid: archive,extmeta,natsort,kobo,cd2watch,cjk)" >&2
        exit 2
        ;;
    esac
  done
fi

# INVARIANT(§6.13): sample HEAD before heavy stages start to prevent TOCTOU commit drift.
START_HEAD_SHA=""
if command -v git >/dev/null 2>&1; then
  START_HEAD_SHA="$(git -C "${REPO_ROOT}" rev-parse --verify HEAD^{commit} 2>/dev/null | tr '[:upper:]' '[:lower:]' || true)"
fi

if [[ "${RECORD_RECEIPT}" -eq 1 ]]; then
  if [[ ! "${START_HEAD_SHA}" =~ ^[0-9a-f]{40}$ ]]; then
    echo "[ERROR] Refusing --record-receipt for cpp_fuzz_60s: unable to resolve git HEAD commit SHA." >&2
    exit 1
  fi
  if [[ "${SKIP_CPP_FUZZ}" -eq 0 && "${FUZZ_SECONDS}" -lt 60 ]]; then
    echo "[ERROR] Refusing --record-receipt for cpp_fuzz_60s: --fuzz-seconds must be >= 60 (got ${FUZZ_SECONDS})" >&2
    exit 1
  fi
  if command -v git >/dev/null 2>&1; then
    if ! wt_pre="$(git -C "${REPO_ROOT}" status --porcelain --untracked-files=normal 2>/dev/null)" || [[ -n "${wt_pre}" ]]; then
      echo "[ERROR] Refusing --record-receipt: git working tree is dirty or contains untracked files." >&2
      exit 1
    fi
  fi
fi

if [[ -z "${OUT_DIR}" ]]; then
  OUT_DIR="${TMPDIR:-/tmp}/mangaalpha-heavy-verify-$(date +%Y%m%d-%H%M%S)"
fi
mkdir -p "${OUT_DIR}/logs" "${OUT_DIR}/crashes"
OUT_DIR="$(cd "${OUT_DIR}" && pwd)"

TMP_ROOT="$(mktemp -d "${TMPDIR:-/tmp}/ma-heavy-all.XXXXXX")"
TMP_BINS="${TMP_ROOT}/bin"
mkdir -p "${TMP_BINS}"

cleanup() {
  local rc=$?
  rm -rf -- "${TMP_ROOT}" || true
  return "${rc}"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

RESULTS_TSV="${TMP_ROOT}/stage-results.tsv"
: > "${RESULTS_TSV}"
OVERALL_FAILED=0
ABORTED_BY_FAIL_FAST=0
CPP_FUZZ_TARGETS_PASSED=0
CPP_FUZZ_CRASHES=0
CPP_FUZZ_TARGET_NAMES=()

record_stage() {
  local name="$1"
  local status="$2"
  local duration_s="$3"
  local detail="$4"
  printf '%s\t%s\t%s\t%s\n' "${name}" "${status}" "${duration_s}" "${detail}" >> "${RESULTS_TSV}"
  if [[ "${status}" == "FAIL" ]]; then
    OVERALL_FAILED=1
    if [[ "${FAIL_FAST}" -eq 1 ]]; then
      ABORTED_BY_FAIL_FAST=1
    fi
  fi
}

stage_result_status() {
  local target="$1"
  local found=""
  local s st d det
  if [[ -f "${RESULTS_TSV}" ]]; then
    while IFS=$'\t' read -r s st d det || [[ -n "${s}" ]]; do
      if [[ "${s}" == "${target}" ]]; then
        found="${st}"
      fi
    done < "${RESULTS_TSV}"
  fi
  printf '%s' "${found}"
}

# ---------------------------------------------------------------------------
# Stage 1a: 4A Go Native Fuzz (6 independent package sub-stages)
# ---------------------------------------------------------------------------
if [[ "${SKIP_FUZZ}" -eq 1 || "${SKIP_GO_FUZZ}" -eq 1 ]]; then
  go_skip_reason="skipped by --skip-go-fuzz"
  if [[ "${SKIP_FUZZ}" -eq 1 ]]; then
    go_skip_reason="skipped by --skip-fuzz"
  elif [[ "${ONLY_CPP_FUZZ}" -eq 1 ]]; then
    go_skip_reason="skipped by --only-cpp-fuzz"
  fi
  for pkg_key in "${GO_FUZZ_CANONICAL_PACKAGES[@]}"; do
    record_stage "go-fuzz:${pkg_key}" "SKIPPED" "0" "${go_skip_reason}"
  done
else
  declare -A selected_go_map=()
  selected_go_pkgs=()
  if [[ -n "${GO_FUZZ_PACKAGES}" ]]; then
    IFS=',' read -r -a _req_go_pkgs <<< "${GO_FUZZ_PACKAGES}"
    for _rp in "${_req_go_pkgs[@]}"; do
      _rp_trim="${_rp//[[:space:]]/}"
      if [[ -n "${_rp_trim}" ]]; then
        selected_go_map["${_rp_trim}"]=1
      fi
    done
    for pkg_key in "${GO_FUZZ_CANONICAL_PACKAGES[@]}"; do
      if [[ -n "${selected_go_map[${pkg_key}]:-}" ]]; then
        selected_go_pkgs+=("${pkg_key}")
      fi
    done
  else
    for pkg_key in "${GO_FUZZ_CANONICAL_PACKAGES[@]}"; do
      selected_go_map["${pkg_key}"]=1
      selected_go_pkgs+=("${pkg_key}")
    done
  fi

  go_fuzz_args=(
    --repo-root "${REPO_ROOT}"
    --out-dir "${OUT_DIR}"
    --results-tsv "${RESULTS_TSV}"
    --fuzz-seconds "${FUZZ_SECONDS}"
  )
  if [[ -n "${GO_FUZZ_PACKAGES}" ]]; then
    go_fuzz_args+=(--packages "${GO_FUZZ_PACKAGES}")
  fi
  if [[ "${FAIL_FAST}" -eq 1 ]]; then
    go_fuzz_args+=(--fail-fast)
  else
    go_fuzz_args+=(--no-fail-fast)
  fi
  go_t0="$(date +%s)"
  go_fuzz_rc=0
  if [[ -f "${SCRIPT_DIR}/go_fuzz_runner.sh" ]]; then
    bash "${SCRIPT_DIR}/go_fuzz_runner.sh" "${go_fuzz_args[@]}" || go_fuzz_rc=$?
  else
    echo "ERROR: missing decoupled runner ${SCRIPT_DIR}/go_fuzz_runner.sh" >&2
    go_fuzz_rc=127
    for pkg_key in "${selected_go_pkgs[@]}"; do
      record_stage "go-fuzz:${pkg_key}" "FAIL" "0" "missing go_fuzz_runner.sh"
    done
  fi
  go_t1="$(date +%s)"
  go_dur="$((go_t1 - go_t0))"
  if [[ "${go_fuzz_rc}" -ne 0 ]]; then
    has_selected_fail=0
    for pkg_key in "${selected_go_pkgs[@]}"; do
      if [[ "$(stage_result_status "go-fuzz:${pkg_key}")" == "FAIL" ]]; then
        has_selected_fail=1
        break
      fi
    done
    if [[ "${has_selected_fail}" -eq 0 ]]; then
      marked_interrupted_fail=0
      for pkg_key in "${selected_go_pkgs[@]}"; do
        cur_st="$(stage_result_status "go-fuzz:${pkg_key}")"
        if [[ "${cur_st}" == "PASS" || "${cur_st}" == "FAIL" ]]; then
          continue
        fi
        if [[ "${marked_interrupted_fail}" -eq 0 ]]; then
          record_stage "go-fuzz:${pkg_key}" "FAIL" "${go_dur}" "runner exited rc=${go_fuzz_rc} before completing package"
          marked_interrupted_fail=1
        elif [[ "${FAIL_FAST}" -eq 1 ]]; then
          record_stage "go-fuzz:${pkg_key}" "SKIPPED" "0" "skipped due to --fail-fast"
        else
          record_stage "go-fuzz:${pkg_key}" "FAIL" "0" "runner exited rc=${go_fuzz_rc} before completing package"
        fi
      done
      if [[ "${marked_interrupted_fail}" -eq 0 && ${#selected_go_pkgs[@]} -gt 0 ]]; then
        last_pkg="${selected_go_pkgs[$((${#selected_go_pkgs[@]} - 1))]}"
        record_stage "go-fuzz:${last_pkg}" "FAIL" "${go_dur}" "runner exited rc=${go_fuzz_rc} after package completion"
      fi
    else
      for pkg_key in "${selected_go_pkgs[@]}"; do
        cur_st="$(stage_result_status "go-fuzz:${pkg_key}")"
        if [[ -z "${cur_st}" ]]; then
          if [[ "${FAIL_FAST}" -eq 1 ]]; then
            record_stage "go-fuzz:${pkg_key}" "SKIPPED" "0" "skipped due to --fail-fast"
          else
            record_stage "go-fuzz:${pkg_key}" "FAIL" "0" "runner exited rc=${go_fuzz_rc} before completing package"
          fi
        fi
      done
    fi
    for pkg_key in "${GO_FUZZ_CANONICAL_PACKAGES[@]}"; do
      if [[ -z "${selected_go_map[${pkg_key}]:-}" && -z "$(stage_result_status "go-fuzz:${pkg_key}")" ]]; then
        record_stage "go-fuzz:${pkg_key}" "SKIPPED" "0" "skipped by --packages"
      fi
    done
    OVERALL_FAILED=1
    if [[ "${FAIL_FAST}" -eq 1 ]]; then
      ABORTED_BY_FAIL_FAST=1
    fi
  fi
fi

# ---------------------------------------------------------------------------
# Stage 1b: 4A C++17 libFuzzer + ASan + UBSan
# ---------------------------------------------------------------------------
if [[ "${ABORTED_BY_FAIL_FAST}" -eq 1 ]]; then
  record_stage "cpp-fuzz" "SKIPPED" "0" "skipped due to --fail-fast"
elif [[ "${SKIP_FUZZ}" -eq 1 || "${SKIP_CPP_FUZZ}" -eq 1 ]]; then
  cpp_skip_reason="skipped by --skip-cpp-fuzz"
  if [[ "${SKIP_FUZZ}" -eq 1 ]]; then
    cpp_skip_reason="skipped by --skip-fuzz"
  fi
  record_stage "cpp-fuzz" "SKIPPED" "0" "${cpp_skip_reason}"
else
  cpp_meta="${TMP_ROOT}/cpp-fuzz.meta"
  cpp_fuzz_args=(
    --repo-root "${REPO_ROOT}"
    --out-dir "${OUT_DIR}"
    --results-tsv "${RESULTS_TSV}"
    --fuzz-seconds "${FUZZ_SECONDS}"
    --meta-out "${cpp_meta}"
  )
  if [[ "${FAIL_FAST}" -eq 1 ]]; then
    cpp_fuzz_args+=(--fail-fast)
  else
    cpp_fuzz_args+=(--no-fail-fast)
  fi
  cpp_t0="$(date +%s)"
  cpp_fuzz_rc=0
  if [[ -f "${SCRIPT_DIR}/cpp_fuzz_runner.sh" ]]; then
    bash "${SCRIPT_DIR}/cpp_fuzz_runner.sh" "${cpp_fuzz_args[@]}" || cpp_fuzz_rc=$?
  else
    echo "ERROR: missing decoupled runner ${SCRIPT_DIR}/cpp_fuzz_runner.sh" >&2
    cpp_fuzz_rc=127
    record_stage "cpp-fuzz" "FAIL" "0" "missing cpp_fuzz_runner.sh"
  fi
  cpp_t1="$(date +%s)"
  cpp_dur="$((cpp_t1 - cpp_t0))"
  if [[ -f "${cpp_meta}" ]]; then
    # shellcheck disable=SC1090
    source "${cpp_meta}"
  fi
  if [[ "${cpp_fuzz_rc}" -ne 0 ]]; then
    if [[ "$(stage_result_status "cpp-fuzz")" != "FAIL" ]]; then
      record_stage "cpp-fuzz" "FAIL" "${cpp_dur}" "runner exited rc=${cpp_fuzz_rc} without stage result"
    fi
    OVERALL_FAILED=1
    if [[ "${FAIL_FAST}" -eq 1 ]]; then
      ABORTED_BY_FAIL_FAST=1
    fi
  fi
fi

# ---------------------------------------------------------------------------
# Stage 2: 4B dm-delay Soak & SIGKILL Crash-Recovery Audit
# ---------------------------------------------------------------------------
if [[ "${ABORTED_BY_FAIL_FAST}" -eq 1 ]]; then
  record_stage "soak" "SKIPPED" "0" "skipped due to --fail-fast"
elif [[ "${SKIP_SOAK}" -eq 0 ]]; then
  t0="$(date +%s)"
  soak_out="${OUT_DIR}/soak"
  mkdir -p "${soak_out}"
  echo "=== [4B Soak & Chaos] Building mangaalpha & perfseed binaries ==="
  if (cd "${REPO_ROOT}" && CGO_ENABLED=0 go build -o "${TMP_BINS}/mangaalpha" ./cmd/server && CGO_ENABLED=0 go build -o "${TMP_BINS}/perfseed" ./cmd/perfseed) > "${OUT_DIR}/logs/soak-build.log" 2>&1; then
    dm_args=("--use-dm-delay" "--dm-read-delay-ms" "${DM_READ_DELAY_MS}" "--dm-write-delay-ms" "${DM_WRITE_DELAY_MS}" "--image-size-gb" "${IMAGE_SIZE_GB}")
    if [[ "${USE_DM_DELAY}" -eq 0 ]]; then
      dm_args=("--no-dm-delay")
    fi
    soak_cmd=(env PYTHONDONTWRITEBYTECODE=1 python3 "${SCRIPT_DIR}/soak_and_chaos.py")
    soak_used_sudo=0
    if [[ "${USE_DM_DELAY}" -eq 1 && "${EUID}" -ne 0 ]] && command -v sudo >/dev/null 2>&1 && sudo -n true >/dev/null 2>&1; then
      soak_path="${PATH}"
      case ":${soak_path}:" in
        *:/usr/sbin:*) ;;
        *) soak_path="${soak_path}:/usr/sbin" ;;
      esac
      case ":${soak_path}:" in
        *:/sbin:*) ;;
        *) soak_path="${soak_path}:/sbin" ;;
      esac
      echo "=== [4B Soak & Chaos] Elevating via passwordless sudo for dm-delay ==="
      soak_cmd=(sudo -n -E env "PATH=${soak_path}" PYTHONDONTWRITEBYTECODE=1 python3 "${SCRIPT_DIR}/soak_and_chaos.py")
      soak_used_sudo=1
    fi
    echo "=== [4B Soak & Chaos] Running soak_and_chaos.py (scale=${SCALE}, soak=${SOAK_SECONDS}s) ==="
    soak_rc=0
    "${soak_cmd[@]}" \
      --mangaalpha-bin "${TMP_BINS}/mangaalpha" \
      --perfseed-bin "${TMP_BINS}/perfseed" \
      --scale "${SCALE}" \
      --soak-seconds "${SOAK_SECONDS}" \
      --chaos-storm-seconds "${CHAOS_STORM_SECONDS}" \
      "${dm_args[@]}" \
      --out-dir "${soak_out}" > "${OUT_DIR}/logs/soak-chaos.log" 2>&1 || soak_rc=$?
    if [[ "${soak_used_sudo}" -eq 1 ]]; then
      sudo -n chown -R "$(id -u):$(id -g)" "${soak_out}" 2>/dev/null || true
    fi
    t1="$(date +%s)"
    if [[ "${soak_rc}" -eq 0 ]]; then
      record_stage "soak" "PASS" "$((t1 - t0))" "scale=${SCALE}, soak=${SOAK_SECONDS}s, zero rollup drift & clean SIGKILL recovery"
    else
      record_stage "soak" "FAIL" "$((t1 - t0))" "soak_and_chaos.py failed (see logs/soak-chaos.log & soak/soak-chaos-report.md)"
    fi
  else
    t1="$(date +%s)"
    record_stage "soak" "FAIL" "$((t1 - t0))" "failed to build mangaalpha/perfseed binaries (see logs/soak-build.log)"
  fi
else
  soak_skip_reason="skipped by --skip-soak"
  if [[ "${ONLY_CPP_FUZZ}" -eq 1 ]]; then
    soak_skip_reason="skipped by --only-cpp-fuzz"
  fi
  record_stage "soak" "SKIPPED" "0" "${soak_skip_reason}"
fi

# ---------------------------------------------------------------------------
# Stage 2b: 4-Profile Kernel-Isolated Resource Matrix (cgroup/cpuset/VMA)
# ---------------------------------------------------------------------------
if [[ "${ABORTED_BY_FAIL_FAST}" -eq 1 ]]; then
  record_stage "resource-matrix" "SKIPPED" "0" "skipped due to --fail-fast"
elif [[ "${SKIP_RESOURCE_MATRIX}" -eq 0 ]]; then
  t0="$(date +%s)"
  matrix_out="${OUT_DIR}/resource-matrix"
  mkdir -p "${matrix_out}"
  matrix_bins_ok=1
  if [[ ! -x "${TMP_BINS}/mangaalpha" || ! -x "${TMP_BINS}/perfseed" ]]; then
    echo "=== [Resource Matrix] Building mangaalpha & perfseed binaries ==="
    if ! (cd "${REPO_ROOT}" && CGO_ENABLED=0 go build -o "${TMP_BINS}/mangaalpha" ./cmd/server && CGO_ENABLED=0 go build -o "${TMP_BINS}/perfseed" ./cmd/perfseed) > "${OUT_DIR}/logs/resource-matrix-build.log" 2>&1; then
      matrix_bins_ok=0
    fi
  fi
  if [[ "${matrix_bins_ok}" -eq 1 ]]; then
    echo "=== [Resource Matrix] Running resource_matrix_runner.py (scale=${SCALE}) ==="
    matrix_rc=0
    PYTHONDONTWRITEBYTECODE=1 python3 "${SCRIPT_DIR}/resource_matrix_runner.py" \
      --mangaalpha-bin "${TMP_BINS}/mangaalpha" \
      --perfseed-bin "${TMP_BINS}/perfseed" \
      --scale "${SCALE}" \
      --out-dir "${matrix_out}" > "${OUT_DIR}/logs/resource-matrix.log" 2>&1 || matrix_rc=$?
    t1="$(date +%s)"
    if [[ "${matrix_rc}" -eq 0 ]]; then
      record_stage "resource-matrix" "PASS" "$((t1 - t0))" "scale=${SCALE}, 4-profile cgroup/cpuset/VMA matrix passed (see resource-matrix/resource-matrix.json)"
    else
      record_stage "resource-matrix" "FAIL" "$((t1 - t0))" "resource_matrix_runner.py failed (see logs/resource-matrix.log & resource-matrix/resource-matrix.json)"
    fi
  else
    t1="$(date +%s)"
    record_stage "resource-matrix" "FAIL" "$((t1 - t0))" "failed to build mangaalpha/perfseed binaries (see logs/resource-matrix-build.log)"
  fi
else
  matrix_skip_reason="skipped by --skip-resource-matrix"
  if [[ "${ONLY_CPP_FUZZ}" -eq 1 ]]; then
    matrix_skip_reason="skipped by --only-cpp-fuzz"
  fi
  record_stage "resource-matrix" "SKIPPED" "0" "${matrix_skip_reason}"
fi

# ---------------------------------------------------------------------------
# Stage 3a: 4C Native ARM64 Docker Prod Verification
# ---------------------------------------------------------------------------
ARM64_OUT="${OUT_DIR}/arm64"
ARM64_COMBINED_LOG="${OUT_DIR}/logs/arm64-prod-apk.log"
DOCKER_SUBREPORT="${TMP_ROOT}/arm64-docker-report.json"
APK_SUBREPORT="${TMP_ROOT}/arm64-apk-report.json"
if [[ "${ABORTED_BY_FAIL_FAST}" -eq 0 && ( "${SKIP_DOCKER}" -eq 0 || "${SKIP_APK}" -eq 0 ) ]]; then
  : > "${ARM64_COMBINED_LOG}"
fi

if [[ "${ABORTED_BY_FAIL_FAST}" -eq 1 ]]; then
  record_stage "docker" "SKIPPED" "0" "skipped due to --fail-fast"
elif [[ "${SKIP_DOCKER}" -eq 1 ]]; then
  docker_skip_reason="skipped by --skip-docker"
  if [[ "${ONLY_CPP_FUZZ}" -eq 1 ]]; then
    docker_skip_reason="skipped by --only-cpp-fuzz"
  fi
  record_stage "docker" "SKIPPED" "0" "${docker_skip_reason}"
else
  t0="$(date +%s)"
  mkdir -p "${ARM64_OUT}"
  echo "=== [4C ARM64 Docker Prod] Running arm64_prod_and_apk.sh (--skip-apk) ==="
  docker_rc=0
  bash "${SCRIPT_DIR}/arm64_prod_and_apk.sh" \
    --repo-root "${REPO_ROOT}" \
    --out-dir "${ARM64_OUT}" \
    --skip-apk > "${OUT_DIR}/logs/arm64-docker.log" 2>&1 || docker_rc=$?
  cat "${OUT_DIR}/logs/arm64-docker.log" >> "${ARM64_COMBINED_LOG}" || true
  if [[ -f "${ARM64_OUT}/arm64-prod-apk-report.json" ]]; then
    cp -f "${ARM64_OUT}/arm64-prod-apk-report.json" "${DOCKER_SUBREPORT}"
  fi
  t1="$(date +%s)"
  if [[ "${docker_rc}" -eq 0 ]]; then
    record_stage "docker" "PASS" "$((t1 - t0))" "Docker production E2E passed (see logs/arm64-docker.log & arm64/arm64-prod-apk-report.json)"
  else
    record_stage "docker" "FAIL" "$((t1 - t0))" "Docker production E2E failed (see logs/arm64-docker.log)"
  fi
fi

# ---------------------------------------------------------------------------
# Stage 3b: 4C Redroid ARM64 Release APK Smoke
# ---------------------------------------------------------------------------
if [[ "${ABORTED_BY_FAIL_FAST}" -eq 1 ]]; then
  record_stage "apk" "SKIPPED" "0" "skipped due to --fail-fast"
elif [[ "${SKIP_APK}" -eq 1 ]]; then
  apk_skip_reason="skipped by --skip-apk"
  if [[ "${ONLY_CPP_FUZZ}" -eq 1 ]]; then
    apk_skip_reason="skipped by --only-cpp-fuzz"
  fi
  record_stage "apk" "SKIPPED" "0" "${apk_skip_reason}"
else
  t0="$(date +%s)"
  mkdir -p "${ARM64_OUT}"
  apk_args=(--repo-root "${REPO_ROOT}" --out-dir "${ARM64_OUT}" --skip-docker)
  if [[ -n "${APK_DIR}" ]]; then
    apk_args+=(--apk-dir "${APK_DIR}")
  fi
  echo "=== [4C ARM64 APK Smoke] Running arm64_prod_and_apk.sh (--skip-docker) ==="
  apk_rc=0
  bash "${SCRIPT_DIR}/arm64_prod_and_apk.sh" "${apk_args[@]}" > "${OUT_DIR}/logs/arm64-apk.log" 2>&1 || apk_rc=$?
  cat "${OUT_DIR}/logs/arm64-apk.log" >> "${ARM64_COMBINED_LOG}" || true
  if [[ -f "${ARM64_OUT}/arm64-prod-apk-report.json" ]]; then
    cp -f "${ARM64_OUT}/arm64-prod-apk-report.json" "${APK_SUBREPORT}"
  fi
  t1="$(date +%s)"
  if [[ "${apk_rc}" -eq 0 ]]; then
    record_stage "apk" "PASS" "$((t1 - t0))" "ARM64 Release APK smoke passed (see logs/arm64-apk.log & arm64/arm64-prod-apk-report.json)"
  else
    record_stage "apk" "FAIL" "$((t1 - t0))" "ARM64 Release APK smoke failed (see logs/arm64-apk.log)"
  fi
fi

# Merge docker & apk sub-reports into arm64/arm64-prod-apk-report.json when both ran.
if [[ -f "${DOCKER_SUBREPORT}" && -f "${APK_SUBREPORT}" ]]; then
  PYTHONDONTWRITEBYTECODE=1 python3 - "${DOCKER_SUBREPORT}" "${APK_SUBREPORT}" "${ARM64_OUT}/arm64-prod-apk-report.json" <<'PY'
import json
from pathlib import Path
import sys

d_rep = json.loads(Path(sys.argv[1]).read_text(encoding="utf-8"))
a_rep = json.loads(Path(sys.argv[2]).read_text(encoding="utf-8"))
merged = {
    "arch": d_rep.get("arch") or a_rep.get("arch") or "",
    "passed": bool(d_rep.get("passed")) and bool(a_rep.get("passed")),
    "dockerProd": d_rep.get("dockerProd", {"status": "SKIPPED", "detail": ""}),
    "watchAgent": d_rep.get("watchAgent", {"status": "SKIPPED", "detail": ""}),
    "redroidApk": a_rep.get("redroidApk", {"status": "SKIPPED", "detail": "", "apks": []}),
}
Path(sys.argv[3]).write_text(json.dumps(merged, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
PY
fi

# ---------------------------------------------------------------------------
# Aggregate Reports: heavy-verify.json & HEAVY_VERIFY_REPORT.md
# (Always executed, including after --fail-fast abort, for 1A partial attestation!)
# ---------------------------------------------------------------------------
PYTHONDONTWRITEBYTECODE=1 python3 - \
  "${RESULTS_TSV}" "${OUT_DIR}" "${OVERALL_FAILED}" "${ABORTED_BY_FAIL_FAST}" \
  "${REPO_ROOT}" "${FUZZ_SECONDS}" "${CPP_FUZZ_TARGETS_PASSED}" "${CPP_FUZZ_CRASHES}" <<'PY'
import json
import platform
import subprocess
import sys
from datetime import datetime, timezone
from pathlib import Path

CANONICAL_STAGES = (
    "go-fuzz:archive",
    "go-fuzz:extmeta",
    "go-fuzz:natsort",
    "go-fuzz:kobo",
    "go-fuzz:cd2watch",
    "go-fuzz:cjk",
    "cpp-fuzz",
    "soak",
    "resource-matrix",
    "docker",
    "apk",
)
CANONICAL_SET = set(CANONICAL_STAGES)

tsv_path = Path(sys.argv[1])
out_dir = Path(sys.argv[2])
overall_failed = int(sys.argv[3]) != 0
aborted_by_fail_fast = int(sys.argv[4]) != 0
repo_root = Path(sys.argv[5])
fuzz_seconds = int(sys.argv[6])
cpp_fuzz_targets_passed = int(sys.argv[7])
cpp_fuzz_crashes = int(sys.argv[8])

commit_sha = ""
tree_oid = ""
dirty_worktree = None
try:
    p_sha = subprocess.run(["git", "-C", str(repo_root), "rev-parse", "--verify", "HEAD^{commit}"], stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
    if p_sha.returncode == 0:
        commit_sha = p_sha.stdout.strip().lower()
    p_tree = subprocess.run(["git", "-C", str(repo_root), "rev-parse", "--verify", "HEAD^{tree}"], stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
    if p_tree.returncode == 0:
        tree_oid = p_tree.stdout.strip().lower()
    p_st = subprocess.run(["git", "-C", str(repo_root), "status", "--porcelain", "--untracked-files=normal"], stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
    if p_st.returncode == 0:
        dirty_worktree = bool(p_st.stdout.strip())
except Exception:
    pass

stages = []
status_by_stage = {}
for line in tsv_path.read_text(encoding="utf-8").splitlines():
    if not line.strip():
        continue
    name, status, dur, detail = line.split("\t", 3)
    stages.append({
        "stage": name,
        "status": status,
        "durationSeconds": int(dur),
        "detail": detail,
    })
    if name in CANONICAL_SET:
        status_by_stage[name] = status

passed_stages = [s for s in CANONICAL_STAGES if status_by_stage.get(s) == "PASS"]
failed_stages = [s for s in CANONICAL_STAGES if status_by_stage.get(s) == "FAIL"]
skipped_stages = [s for s in CANONICAL_STAGES if status_by_stage.get(s) not in ("PASS", "FAIL")]

crash_dir = out_dir / "crashes"
crash_files = sorted(
    str(p.relative_to(out_dir))
    for p in crash_dir.rglob("*")
    if p.is_file()
) if crash_dir.is_dir() else []

sub_reports = {}
soak_json = out_dir / "soak" / "soak-chaos-report.json"
if soak_json.is_file():
    sub_reports["soak"] = json.loads(soak_json.read_text(encoding="utf-8"))
matrix_json = out_dir / "resource-matrix" / "resource-matrix.json"
if matrix_json.is_file():
    sub_reports["resource-matrix"] = json.loads(matrix_json.read_text(encoding="utf-8"))
arm64_json = out_dir / "arm64" / "arm64-prod-apk-report.json"
if arm64_json.is_file():
    sub_reports["arm64"] = json.loads(arm64_json.read_text(encoding="utf-8"))

summary = {
    "generatedAt": datetime.now(timezone.utc).isoformat(),
    "arch": platform.machine(),
    "commitSha": commit_sha,
    "treeOid": tree_oid,
    "dirtyWorktree": dirty_worktree,
    "passed": (not overall_failed) and len(failed_stages) == 0 and len(crash_files) == 0,
    "abortedByFailFast": aborted_by_fail_fast,
    "fuzzSeconds": fuzz_seconds,
    "cppFuzzTargetsPassed": cpp_fuzz_targets_passed,
    "cppFuzzCrashes": cpp_fuzz_crashes,
    "passedStages": passed_stages,
    "failedStages": failed_stages,
    "skippedStages": skipped_stages,
    "stages": stages,
    "crashArtifacts": crash_files,
    "subReports": sub_reports,
}
(out_dir / "heavy-verify.json").write_text(
    json.dumps(summary, ensure_ascii=False, indent=2) + "\n", encoding="utf-8"
)

md_lines = [
    "# MangaAlpha Heavy Verification Report",
    "",
    f"- **Overall Status**: `{'PASS' if summary['passed'] else 'FAIL'}`",
    f"- **Generated At (UTC)**: `{summary['generatedAt']}`",
    f"- **Host Arch**: `{summary['arch']}`",
    f"- **Aborted By Fail-Fast**: `{summary['abortedByFailFast']}`",
    f"- **Passed Stages ({len(passed_stages)})**: `{', '.join(passed_stages) or '(none)'}`",
    f"- **Failed Stages ({len(failed_stages)})**: `{', '.join(failed_stages) or '(none)'}`",
    f"- **Skipped Stages ({len(skipped_stages)})**: `{', '.join(skipped_stages) or '(none)'}`",
    f"- **Crash Artifacts**: `{len(crash_files)}`",
    "",
    "| Stage | Status | Duration (s) | Detail |",
    "| --- | --- | ---: | --- |",
]
for st in stages:
    md_lines.append(f"| `{st['stage']}` | `{st['status']}` | {st['durationSeconds']} | {st['detail']} |")

if crash_files:
    md_lines += ["", "## Discovered Crash Artifacts", ""]
    for cf in crash_files:
        md_lines.append(f"- `{cf}`")

if "soak" in sub_reports:
    sr = sub_reports["soak"]
    md_lines += [
        "",
        "## Soak & Chaos Snapshot",
        "",
        f"- **Scale**: `{sr.get('scale')}` · **Disk**: `{sr.get('disk', {}).get('mode')}`",
        f"- **Unexpected HTTP 5xx**: `{sr.get('soak', {}).get('metrics', {}).get('totalUnexpected5xx')}`",
        f"- **SQLite Integrity / FK / Rollup Drift / Non-Terminal Ingest**: "
        f"`{sr.get('audit', {}).get('integrityCheck')}` / "
        f"`{sr.get('audit', {}).get('foreignKeyViolations')}` / "
        f"`{bool(sr.get('audit', {}).get('globalRollupDiff') or sr.get('audit', {}).get('cacheRollupDiff'))}` / "
        f"`{sr.get('audit', {}).get('nonTerminalIngestLogs')}`",
    ]

if "resource-matrix" in sub_reports:
    rm = sub_reports["resource-matrix"]
    md_lines += [
        "",
        "## Resource Matrix Snapshot",
        "",
        f"- **Status**: `{'PASS' if rm.get('passed') else 'FAIL'}` · "
        f"**Host**: `{rm.get('host_cpus')} CPUs`, `{rm.get('host_mem_total_mib')} MiB RAM` · "
        f"**Seed**: `{rm.get('seed_elapsed_sec')}s` · **Total**: `{rm.get('total_elapsed_sec')}s`",
        "",
        "| Profile | Status | Elapsed (s) | Peak RSS (MiB) | Cgroup Peak (MiB) | P99 Probe (ms) | OOM Kills |",
        "| --- | --- | ---: | ---: | ---: | ---: | ---: |",
    ]
    profiles = rm.get("profiles") or {}
    for pname in ("p1_1c_768m", "p2_8c_1g", "p3_2c_4g", "p4_8c_highmem_vma"):
        p = profiles.get(pname)
        if not isinstance(p, dict):
            continue
        cg_pk = p.get("cgroup_memory_peak_mib")
        cg_txt = f"{cg_pk}" if cg_pk is not None else "-"
        p99_txt = f"{p['probe_p99_ms']}" if "probe_p99_ms" in p else "-"
        md_lines.append(
            f"| `{pname}` | `{'PASS' if p.get('passed') else 'FAIL'}` | "
            f"{p.get('elapsed_sec', 0)} | {p.get('peak_rss_mib', 0)} | {cg_txt} | {p99_txt} | {p.get('oom_kill', 0)} |"
        )

(out_dir / "HEAVY_VERIFY_REPORT.md").write_text("\n".join(md_lines) + "\n", encoding="utf-8")
PY

echo "=== Heavy Verification Summary (${OUT_DIR}/HEAVY_VERIFY_REPORT.md) ==="
cat "${OUT_DIR}/HEAVY_VERIFY_REPORT.md"

if [[ "${OVERALL_FAILED}" -ne 0 ]]; then
  exit 1
fi

if [[ "${SKIP_FUZZ}" -eq 0 && "${SKIP_CPP_FUZZ}" -eq 0 && "${CPP_FUZZ_TARGETS_PASSED}" -ge 2 && "${CPP_FUZZ_CRASHES}" -eq 0 && "${NO_RECEIPT}" -eq 0 ]] \
  && [[ -f "${REPO_ROOT}/scripts/lib/gate_attestation.py" ]] && command -v python3 >/dev/null 2>&1 && command -v git >/dev/null 2>&1; then
  wt_clean=0
  if wt_status="$(git -C "${REPO_ROOT}" status --porcelain --untracked-files=normal 2>/dev/null)" && [[ -z "${wt_status}" ]]; then
    wt_clean=1
  fi
  if [[ "${RECORD_RECEIPT}" -eq 1 && "${wt_clean}" -ne 1 ]]; then
    echo "[ERROR] Refusing to attest cpp_fuzz_60s receipt: working tree is dirty or contains untracked files." >&2
    exit 1
  fi
  if [[ "${RECORD_RECEIPT}" -eq 1 || ( "${wt_clean}" -eq 1 && "${FUZZ_SECONDS}" -ge 60 ) ]]; then
    END_HEAD_SHA="$(git -C "${REPO_ROOT}" rev-parse --verify HEAD^{commit} 2>/dev/null | tr '[:upper:]' '[:lower:]' || true)"
    if [[ -z "${START_HEAD_SHA}" || "${END_HEAD_SHA}" != "${START_HEAD_SHA}" ]]; then
      echo "[ERROR] Refusing to attest cpp_fuzz_60s receipt: git HEAD drifted during run (start=${START_HEAD_SHA:-<unknown>}, end=${END_HEAD_SHA:-<unknown>})." >&2
      exit 1
    fi
    cpp_metrics_json="$(PYTHONDONTWRITEBYTECODE=1 python3 - \
      "${CPP_FUZZ_TARGETS_PASSED}" "${FUZZ_SECONDS}" "${CPP_FUZZ_CRASHES}" ${CPP_FUZZ_TARGET_NAMES[@]+"${CPP_FUZZ_TARGET_NAMES[@]}"} <<'PY'
import json
import sys

print(json.dumps({
    "fuzz_targets_passed": int(sys.argv[1]),
    "min_fuzz_seconds": int(sys.argv[2]),
    "crashes": int(sys.argv[3]),
    "targets": sorted(sys.argv[4:]),
}, sort_keys=True))
PY
)"
    attest_args=(
      record
      --repo "${REPO_ROOT}"
      --gate cpp_fuzz_60s
      --status PASS
      --commit "${START_HEAD_SHA}"
      --runner "scripts/heavy-verify/run-all.sh"
      --evidence "scripts/heavy-verify/run-all.sh (${CPP_FUZZ_TARGETS_PASSED} C++17 libFuzzer targets, ${FUZZ_SECONDS}s each, ${CPP_FUZZ_CRASHES} crashes)"
      --metrics-json "${cpp_metrics_json}"
    )
    if [[ -n "${RECEIPTS_DIR_ARG}" ]]; then
      attest_args+=(--receipts-dir "${RECEIPTS_DIR_ARG}")
    fi
    if [[ "${RECORD_RECEIPT}" -eq 1 ]]; then
      PYTHONDONTWRITEBYTECODE=1 python3 "${REPO_ROOT}/scripts/lib/gate_attestation.py" "${attest_args[@]}"
    else
      PYTHONDONTWRITEBYTECODE=1 python3 "${REPO_ROOT}/scripts/lib/gate_attestation.py" "${attest_args[@]}" \
        || echo "[WARN] Failed to auto-attest cpp_fuzz_60s receipt (non-fatal)." >&2
    fi
  fi
fi
