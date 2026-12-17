#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
JNI_DIR="${REPO_ROOT}/android/app/src/main/jni"
OUT_WASM="${REPO_ROOT}/web/reader/public/models/bubble_core.wasm"

CHECK_MODE=false
for arg in "$@"; do
  case "${arg}" in
    --check)
      CHECK_MODE=true
      ;;
    -h|--help)
      cat <<'EOF'
Usage: bash scripts/build-bubble-wasm.sh [--check]

Deterministically compiles MangaAlpha's single-source C++17 bubble detector &
MicroUNet core into a zero-libc WebAssembly SIMD128 module:
  web/reader/public/models/bubble_core.wasm

Options:
  --check   Compile to a temporary file and verify byte-for-byte parity with
            the checked-in web/reader/public/models/bubble_core.wasm.
EOF
      exit 0
      ;;
    *)
      echo "ERROR: Unknown argument: ${arg}" >&2
      exit 2
      ;;
  esac
done

can_link_wasm32() {
  local compiler="$1"
  [[ -x "${compiler}" ]] || return 1
  local resolved_dir
  resolved_dir="$(dirname "$(readlink -f "${compiler}" 2>/dev/null || printf '%s' "${compiler}")")"
  local candidate_path="${resolved_dir}:${PATH}"
  local probe_out
  probe_out="$(mktemp "${TMPDIR:-/tmp}/ma-wasm-probe.XXXXXX.wasm")"
  if printf 'extern "C" int _probe(void) { return 1; }\n' | \
    PATH="${candidate_path}" "${compiler}" \
      --target=wasm32 -std=c++17 -O2 -msimd128 -fno-exceptions -fno-rtti -nostdlib \
      -Wl,--no-entry -Wl,--export-all -x c++ - -o "${probe_out}" >/dev/null 2>&1; then
    rm -f -- "${probe_out}"
    return 0
  fi
  rm -f -- "${probe_out}"
  return 1
}

detect_clangxx() {
  local candidates=()
  if [[ -n "${CLANGXX:-}" ]]; then
    candidates+=("${CLANGXX}")
  fi
  local from_path=""
  if from_path="$(command -v clang++ 2>/dev/null || true)" && [[ -n "${from_path}" ]]; then
    candidates+=("${from_path}")
  fi
  if [[ -n "${HOME:-}" && -x "${HOME}/.local/bin/clang++" ]]; then
    candidates+=("${HOME}/.local/bin/clang++")
  fi
  if [[ -x "/usr/bin/clang++" ]]; then
    candidates+=("/usr/bin/clang++")
  fi

  local c=""
  for c in "${candidates[@]}"; do
    if can_link_wasm32 "${c}"; then
      printf '%s\n' "${c}"
      return 0
    fi
  done
  return 1
}

CLANGXX_BIN="$(detect_clangxx)" || {
  echo "ERROR: No clang++ with wasm32 + wasm-ld support found (checked \$CLANGXX, PATH, ~/.local/bin/clang++, /usr/bin/clang++)." >&2
  exit 1
}
CLANG_REAL_DIR="$(dirname "$(readlink -f "${CLANGXX_BIN}" 2>/dev/null || printf '%s' "${CLANGXX_BIN}")")"
export PATH="${CLANG_REAL_DIR}:${PATH}"

SRC_FILES=(
  "${JNI_DIR}/bubble_detector_core.cpp"
  "${JNI_DIR}/bubble_micro_unet_core.cpp"
  "${JNI_DIR}/bubble_wasm_exports.cpp"
)

for src in "${SRC_FILES[@]}"; do
  if [[ ! -f "${src}" ]]; then
    echo "ERROR: Missing C++ source file: ${src}" >&2
    exit 1
  fi
done

TMP_OUT="$(mktemp "${TMPDIR:-/tmp}/bubble_core.XXXXXX.wasm")"
trap 'rm -f -- "${TMP_OUT}"' EXIT

"${CLANGXX_BIN}" \
  --target=wasm32 \
  -std=c++17 \
  -O3 \
  -ffp-contract=off \
  -msimd128 \
  -Wall \
  -Wextra \
  -fno-exceptions \
  -fno-rtti \
  -fno-threadsafe-statics \
  -nostdlib \
  -fvisibility=hidden \
  -ffile-prefix-map="${REPO_ROOT}=." \
  -I"${JNI_DIR}" \
  -Wl,--no-entry \
  -Wl,--export-dynamic \
  -Wl,--strip-all \
  -Wl,--initial-memory=16777216 \
  -Wl,--max-memory=268435456 \
  "${SRC_FILES[@]}" \
  -o "${TMP_OUT}"

WASM_BYTES="$(wc -c < "${TMP_OUT}" | tr -d '[:space:]')"
WASM_SHA256="$(sha256sum "${TMP_OUT}" | awk '{print $1}')"

if "${CHECK_MODE}"; then
  if [[ ! -f "${OUT_WASM}" ]]; then
    echo "FAIL: Missing ${OUT_WASM}. Run 'bash scripts/build-bubble-wasm.sh' first." >&2
    exit 1
  fi
  if ! cmp -s "${TMP_OUT}" "${OUT_WASM}"; then
    echo "FAIL: ${OUT_WASM} is out of date or non-deterministic (rebuilt sha256=${WASM_SHA256}, bytes=${WASM_BYTES})." >&2
    exit 1
  fi
  echo "PASS: ${OUT_WASM} matches deterministic rebuild byte-for-byte (${WASM_BYTES} bytes, sha256=${WASM_SHA256})."
  exit 0
fi

mkdir -p "$(dirname "${OUT_WASM}")"
cp "${TMP_OUT}" "${OUT_WASM}"
echo "Built ${OUT_WASM} (${WASM_BYTES} bytes, sha256=${WASM_SHA256})."
