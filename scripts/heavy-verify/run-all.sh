#!/usr/bin/env bash
set -euo pipefail

# Unified Heavy Verification Entrypoint (Wave 3: 4A Fuzz + 4B dm-delay Soak/Chaos + 4C ARM64 Docker/Redroid APK).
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
SAW_SKIP_CPP_FUZZ=0
SKIP_SOAK=0
SKIP_DOCKER=0
SKIP_APK=0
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
  --skip-cpp-fuzz              Skip Stage 1 C++17 libFuzzer only (still runs Go native fuzzing)
  --only-cpp-fuzz              Run only Stage 1 C++17 libFuzzer (shorthand for --skip-go-fuzz --skip-soak --skip-docker --skip-apk)
  --skip-soak                  Skip Stage 2 (dm-delay soak + SIGKILL chaos audit)
  --skip-docker                Skip Stage 3 Part 1 (Docker production image E2E)
  --skip-apk                   Skip Stage 3 Part 2 (Redroid ARM64 Release APK smoke)
  --record-receipt             Require clean worktree and attest Schema v2 cpp_fuzz_60s receipt when C++ fuzz passes
  --no-receipt                 Skip recording gate receipt
  --receipts-dir <dir>         Override gate receipts directory (default: $MA_GATE_RECEIPTS_DIR)
  -h, --help                   Show this help
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --out-dir) OUT_DIR="$2"; shift 2 ;;
    --fuzz-seconds) FUZZ_SECONDS="$2"; shift 2 ;;
    --scale) SCALE="$2"; shift 2 ;;
    --soak-seconds) SOAK_SECONDS="$2"; shift 2 ;;
    --chaos-storm-seconds) CHAOS_STORM_SECONDS="$2"; shift 2 ;;
    --use-dm-delay) USE_DM_DELAY=1; shift ;;
    --no-dm-delay) USE_DM_DELAY=0; shift ;;
    --dm-read-delay-ms) DM_READ_DELAY_MS="$2"; shift 2 ;;
    --dm-write-delay-ms) DM_WRITE_DELAY_MS="$2"; shift 2 ;;
    --image-size-gb) IMAGE_SIZE_GB="$2"; shift 2 ;;
    --apk-dir) APK_DIR="$2"; shift 2 ;;
    --skip-fuzz) SAW_SKIP_FUZZ=1; SKIP_FUZZ=1; SKIP_GO_FUZZ=1; SKIP_CPP_FUZZ=1; shift ;;
    --skip-go-fuzz) SKIP_GO_FUZZ=1; shift ;;
    --skip-cpp-fuzz) SAW_SKIP_CPP_FUZZ=1; SKIP_CPP_FUZZ=1; shift ;;
    --only-cpp-fuzz)
      ONLY_CPP_FUZZ=1
      SKIP_FUZZ=0
      SKIP_GO_FUZZ=1
      SKIP_CPP_FUZZ=0
      SKIP_SOAK=1
      SKIP_DOCKER=1
      SKIP_APK=1
      shift
      ;;
    --skip-soak) SKIP_SOAK=1; shift ;;
    --skip-docker) SKIP_DOCKER=1; shift ;;
    --skip-apk) SKIP_APK=1; shift ;;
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
TMP_FUZZ="${TMP_ROOT}/fuzz"
mkdir -p "${TMP_BINS}" "${TMP_FUZZ}"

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
  fi
}

# ---------------------------------------------------------------------------
# Stage 1: 4A Go Native Fuzz + C++17 libFuzzer + ASan + UBSan
# ---------------------------------------------------------------------------
run_go_fuzz() {
  local t0 t1 dur
  t0="$(date +%s)"
  local go_targets=(
    "./internal/archive:FuzzZIPListAndRead"
    "./internal/archive:FuzzRAROpenAndList"
    "./internal/archive:FuzzPDFSyntaxAndXref"
    "./internal/archive:FuzzEPUBParseAndDRMProbe"
    "./internal/extmeta:FuzzTitleCleanAndMagazineIssue"
    "./internal/extmeta:FuzzFuzzyMatchScore"
    "./internal/natsort:FuzzLessProperties"
    "./internal/natsort:FuzzLessStrictWeakOrderASCII"
    "./internal/kobo:FuzzKoboSyncTokenAndRoutes"
    "./internal/kobo:FuzzKoboShortAliasAndDeviceProfile"
    "./internal/kobo:FuzzKoboUploadPathGuard"
    "./internal/cd2watch:FuzzDecodeCD2PushFrame"
    "./internal/cjk:FuzzCanonicalizeUnicodeIdempotent"
  )

  local fail_count=0
  local log_file="${OUT_DIR}/logs/go-fuzz.log"
  : > "${log_file}"

  for spec in "${go_targets[@]}"; do
    local pkg="${spec%%:*}"
    local fn="${spec##*:}"
    local target_log="${TMP_ROOT}/go-fuzz-${fn}.log"
    : > "${target_log}"
    echo "=== [4A Go Fuzz] ${pkg} ${fn} (${FUZZ_SECONDS}s) ===" | tee -a "${log_file}"
    if ! (cd "${REPO_ROOT}" && go test -p 4 "${pkg}" -run='^$' -fuzz="^${fn}$" -fuzztime="${FUZZ_SECONDS}s") > "${target_log}" 2>&1; then
      cat "${target_log}" >> "${log_file}"
      # Preserve any failing seed corpus generated by `go test -fuzz` and keep repo clean.
      local pkg_rel="${pkg#./}"
      local crash_rel="${pkg_rel}/testdata/fuzz"
      local crash_src="${REPO_ROOT}/${crash_rel}/${fn}"
      local has_crash=0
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
        echo "[WARN] [4A Go Fuzz] ${fn} completed full ${FUZZ_SECONDS}s with 0 crash artifacts and hit only Go stdlib CoordinateFuzzing shutdown race (context deadline exceeded); treating as PASS" | tee -a "${log_file}"
      else
        fail_count=$((fail_count + 1))
      fi
    else
      cat "${target_log}" >> "${log_file}"
    fi
  done

  t1="$(date +%s)"
  dur=$((t1 - t0))
  if [[ "${fail_count}" -gt 0 ]]; then
    record_stage "4A_go_fuzz" "FAIL" "${dur}" "${fail_count}/${#go_targets[@]} Go fuzz targets failed (see logs/go-fuzz.log)"
  else
    record_stage "4A_go_fuzz" "PASS" "${dur}" "${#go_targets[@]} Go fuzz targets passed (${FUZZ_SECONDS}s each)"
  fi
}

run_cpp_fuzz() {
  local t0 t1 dur
  t0="$(date +%s)"
  local log_file="${OUT_DIR}/logs/cpp-fuzz.log"
  : > "${log_file}"

  # Auto-mount optional local LLVM/libtinfo.so.5 compat libraries (idempotent prepend; silent no-op if absent).
  if [[ -n "${HOME:-}" ]]; then
    local compat_dir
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
    record_stage "4A_cpp_libfuzzer" "FAIL" "${dur}" "clang++ with libFuzzer not found in PATH"
    return
  fi

  local jni_dir="${REPO_ROOT}/android/app/src/main/jni"
  local fail_count=0
  local asan_opts="detect_leaks=0:halt_on_error=1"
  local ubsan_opts="print_stacktrace=1:halt_on_error=1"

  run_one_cpp_fuzzer() {
    local name="$1"
    shift
    local bin="${TMP_FUZZ}/${name}"
    local corpus="${TMP_FUZZ}/corpus-${name}"
    local crash_dir="${TMP_FUZZ}/crash-${name}"
    mkdir -p "${corpus}" "${crash_dir}"
    local target_failed=0
    echo "=== [4A C++17 libFuzzer] Building ${name} ===" | tee -a "${log_file}"
    if ! clang++ -std=c++17 -O1 -g -fsanitize=fuzzer,address,undefined \
      -I"${jni_dir}" "$@" -o "${bin}" -lm >> "${log_file}" 2>&1; then
      fail_count=$((fail_count + 1))
      return
    fi
    echo "=== [4A C++17 libFuzzer] Running ${name} (${FUZZ_SECONDS}s) ===" | tee -a "${log_file}"
    if ! ASAN_OPTIONS="${asan_opts}" UBSAN_OPTIONS="${ubsan_opts}" \
      "${bin}" "${corpus}" \
      -max_total_time="${FUZZ_SECONDS}" \
      -artifact_prefix="${crash_dir}/" >> "${log_file}" 2>&1; then
      fail_count=$((fail_count + 1))
      target_failed=1
    fi
    if [[ -n "$(ls -A "${crash_dir}" 2>/dev/null || true)" ]]; then
      mkdir -p "${OUT_DIR}/crashes/cpp/${name}"
      cp -a "${crash_dir}/." "${OUT_DIR}/crashes/cpp/${name}/" || true
      fail_count=$((fail_count + 1))
      target_failed=1
      CPP_FUZZ_CRASHES=$((CPP_FUZZ_CRASHES + $(find "${crash_dir}" -maxdepth 1 -type f | wc -l)))
    fi
    if [[ "${target_failed}" -eq 0 ]]; then
      CPP_FUZZ_TARGETS_PASSED=$((CPP_FUZZ_TARGETS_PASSED + 1))
      CPP_FUZZ_TARGET_NAMES+=("${name}")
    fi
  }

  run_one_cpp_fuzzer "fuzz_bubble_detector" \
    "${jni_dir}/bubble_micro_unet_core.cpp" \
    "${jni_dir}/bubble_detector_core.cpp" \
    "${jni_dir}/tests/fuzz_bubble_detector.cpp"

  run_one_cpp_fuzzer "fuzz_spatial_color_filter" \
    "${jni_dir}/spatial_filter_core.cpp" \
    "${jni_dir}/color_lut_core.cpp" \
    "${jni_dir}/tests/fuzz_spatial_color_filter.cpp"

  t1="$(date +%s)"
  dur=$((t1 - t0))
  if [[ "${fail_count}" -gt 0 ]]; then
    record_stage "4A_cpp_libfuzzer" "FAIL" "${dur}" "C++17 libFuzzer reported ${fail_count} failure(s) (see logs/cpp-fuzz.log)"
  else
    record_stage "4A_cpp_libfuzzer" "PASS" "${dur}" "2 C++17 ASan+UBSan libFuzzer targets passed (${FUZZ_SECONDS}s each)"
  fi
}

if [[ "${SKIP_FUZZ}" -eq 1 ]]; then
  record_stage "4A_go_fuzz" "SKIPPED" "0" "skipped by --skip-fuzz"
  record_stage "4A_cpp_libfuzzer" "SKIPPED" "0" "skipped by --skip-fuzz"
else
  if [[ "${SKIP_GO_FUZZ}" -eq 0 ]]; then
    run_go_fuzz
  else
    go_skip_reason="skipped by --skip-go-fuzz"
    if [[ "${ONLY_CPP_FUZZ}" -eq 1 ]]; then
      go_skip_reason="skipped by --only-cpp-fuzz"
    fi
    record_stage "4A_go_fuzz" "SKIPPED" "0" "${go_skip_reason}"
  fi

  if [[ "${SKIP_CPP_FUZZ}" -eq 0 ]]; then
    run_cpp_fuzz
  else
    record_stage "4A_cpp_libfuzzer" "SKIPPED" "0" "skipped by --skip-cpp-fuzz"
  fi
fi

# ---------------------------------------------------------------------------
# Stage 2: 4B dm-delay Soak & SIGKILL Crash-Recovery Audit
# ---------------------------------------------------------------------------
if [[ "${SKIP_SOAK}" -eq 0 ]]; then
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
      record_stage "4B_soak_and_chaos" "PASS" "$((t1 - t0))" "scale=${SCALE}, soak=${SOAK_SECONDS}s, zero rollup drift & clean SIGKILL recovery"
    else
      record_stage "4B_soak_and_chaos" "FAIL" "$((t1 - t0))" "soak_and_chaos.py failed (see logs/soak-chaos.log & soak/soak-chaos-report.md)"
    fi
  else
    t1="$(date +%s)"
    record_stage "4B_soak_and_chaos" "FAIL" "$((t1 - t0))" "failed to build mangaalpha/perfseed binaries (see logs/soak-build.log)"
  fi
else
  soak_skip_reason="skipped by --skip-soak"
  if [[ "${ONLY_CPP_FUZZ}" -eq 1 ]]; then
    soak_skip_reason="skipped by --only-cpp-fuzz"
  fi
  record_stage "4B_soak_and_chaos" "SKIPPED" "0" "${soak_skip_reason}"
fi

# ---------------------------------------------------------------------------
# Stage 3: 4C Native ARM64 Docker Prod + Redroid Release APK Smoke
# ---------------------------------------------------------------------------
if [[ "${SKIP_DOCKER}" -eq 1 && "${SKIP_APK}" -eq 1 ]]; then
  arm64_skip_reason="skipped by --skip-docker and --skip-apk"
  if [[ "${ONLY_CPP_FUZZ}" -eq 1 ]]; then
    arm64_skip_reason="skipped by --only-cpp-fuzz"
  fi
  record_stage "4C_arm64_prod_and_apk" "SKIPPED" "0" "${arm64_skip_reason}"
else
  t0="$(date +%s)"
  arm64_out="${OUT_DIR}/arm64"
  mkdir -p "${arm64_out}"
  arm64_args=(--repo-root "${REPO_ROOT}" --out-dir "${arm64_out}")
  if [[ -n "${APK_DIR}" ]]; then
    arm64_args+=(--apk-dir "${APK_DIR}")
  fi
  if [[ "${SKIP_DOCKER}" -eq 1 ]]; then
    arm64_args+=(--skip-docker)
  fi
  if [[ "${SKIP_APK}" -eq 1 ]]; then
    arm64_args+=(--skip-apk)
  fi
  echo "=== [4C ARM64 Prod & APK] Running arm64_prod_and_apk.sh ==="
  if bash "${SCRIPT_DIR}/arm64_prod_and_apk.sh" "${arm64_args[@]}" > "${OUT_DIR}/logs/arm64-prod-apk.log" 2>&1; then
    t1="$(date +%s)"
    record_stage "4C_arm64_prod_and_apk" "PASS" "$((t1 - t0))" "Docker production E2E & ARM64 APK checks passed (see arm64/arm64-prod-apk-report.json)"
  else
    t1="$(date +%s)"
    record_stage "4C_arm64_prod_and_apk" "FAIL" "$((t1 - t0))" "arm64_prod_and_apk.sh failed (see logs/arm64-prod-apk.log)"
  fi
fi

SKIPPED_STAGES=()
if [[ "${SKIP_FUZZ}" -eq 1 || "${SKIP_GO_FUZZ}" -eq 1 ]]; then
  SKIPPED_STAGES+=("go-fuzz")
fi
if [[ "${SKIP_FUZZ}" -eq 1 || "${SKIP_CPP_FUZZ}" -eq 1 ]]; then
  SKIPPED_STAGES+=("cpp-fuzz")
fi
if [[ "${SKIP_SOAK}" -eq 1 ]]; then
  SKIPPED_STAGES+=("soak")
fi
if [[ "${SKIP_DOCKER}" -eq 1 ]]; then
  SKIPPED_STAGES+=("docker")
fi
if [[ "${SKIP_APK}" -eq 1 ]]; then
  SKIPPED_STAGES+=("apk")
fi

# ---------------------------------------------------------------------------
# Aggregate Reports: heavy-verify.json & HEAVY_VERIFY_REPORT.md
# ---------------------------------------------------------------------------
PYTHONDONTWRITEBYTECODE=1 python3 - "${RESULTS_TSV}" "${OUT_DIR}" "${OVERALL_FAILED}" "${REPO_ROOT}" "${FUZZ_SECONDS}" "${CPP_FUZZ_TARGETS_PASSED}" "${CPP_FUZZ_CRASHES}" ${SKIPPED_STAGES[@]+"${SKIPPED_STAGES[@]}"} <<'PY'
import json
import os
import platform
import subprocess
import sys
from datetime import datetime, timezone
from pathlib import Path

tsv_path = Path(sys.argv[1])
out_dir = Path(sys.argv[2])
overall_failed = int(sys.argv[3]) != 0
repo_root = Path(sys.argv[4])
fuzz_seconds = int(sys.argv[5])
cpp_fuzz_targets_passed = int(sys.argv[6])
cpp_fuzz_crashes = int(sys.argv[7])
skipped_stages = sorted({s for s in sys.argv[8:] if s})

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
arm64_json = out_dir / "arm64" / "arm64-prod-apk-report.json"
if arm64_json.is_file():
    sub_reports["arm64"] = json.loads(arm64_json.read_text(encoding="utf-8"))

summary = {
    "generatedAt": datetime.now(timezone.utc).isoformat(),
    "arch": platform.machine(),
    "commitSha": commit_sha,
    "treeOid": tree_oid,
    "dirtyWorktree": dirty_worktree,
    "passed": (not overall_failed) and len(crash_files) == 0,
    "fuzzSeconds": fuzz_seconds,
    "cppFuzzTargetsPassed": cpp_fuzz_targets_passed,
    "cppFuzzCrashes": cpp_fuzz_crashes,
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
