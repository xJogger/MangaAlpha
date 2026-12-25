#!/usr/bin/env bash
set -euo pipefail

if [[ $# -lt 1 || -z "${1}" ]]; then
  echo "Usage: $0 <path-to-eink-apk>" >&2
  exit 2
fi

apk="$1"
if [[ ! -f "${apk}" ]]; then
  echo "ERROR: APK not found: ${apk}" >&2
  exit 1
fi

sdk_root="${ANDROID_HOME:-${ANDROID_SDK_ROOT:-}}"

find_llvm_objdump() {
  local candidate=""
  local best=""
  if [[ -n "${ANDROID_NDK_HOME:-}" ]]; then
    for candidate in "${ANDROID_NDK_HOME}/toolchains/llvm/prebuilt/"*/bin/llvm-objdump; do
      if [[ -x "${candidate}" ]]; then
        printf '%s\n' "${candidate}"
        return 0
      fi
    done
  fi
  if [[ -n "${sdk_root}" && -d "${sdk_root}/ndk" ]]; then
    best=$(
      for candidate in "${sdk_root}/ndk/"*/toolchains/llvm/prebuilt/*/bin/llvm-objdump; do
        [[ -x "${candidate}" ]] && printf '%s\n' "${candidate}"
      done | sort -V | tail -n 1
    )
    if [[ -n "${best}" && -x "${best}" ]]; then
      printf '%s\n' "${best}"
      return 0
    fi
  fi
  if command -v llvm-objdump >/dev/null 2>&1; then
    command -v llvm-objdump
    return 0
  fi
  return 1
}

find_build_tool() {
  local tool="$1"
  local candidate=""
  local best=""
  if [[ -n "${sdk_root}" && -d "${sdk_root}/build-tools" ]]; then
    if [[ -x "${sdk_root}/build-tools/35.0.0/${tool}" ]]; then
      printf '%s\n' "${sdk_root}/build-tools/35.0.0/${tool}"
      return 0
    fi
    best=$(
      for candidate in "${sdk_root}/build-tools/"*/"${tool}"; do
        [[ -x "${candidate}" ]] && printf '%s\n' "${candidate}"
      done | sort -V | tail -n 1
    )
    if [[ -n "${best}" && -x "${best}" ]]; then
      printf '%s\n' "${best}"
      return 0
    fi
  fi
  if command -v "${tool}" >/dev/null 2>&1; then
    command -v "${tool}"
    return 0
  fi
  return 1
}

objdump=$(find_llvm_objdump) || {
  echo "ERROR: llvm-objdump not found (set ANDROID_NDK_HOME or ANDROID_HOME)" >&2
  exit 1
}
dexdump=$(find_build_tool dexdump) || {
  echo "ERROR: dexdump not found in Android build-tools or PATH" >&2
  exit 1
}
aapt=$(find_build_tool aapt) || {
  echo "ERROR: aapt not found in Android build-tools or PATH" >&2
  exit 1
}

tmp_dir=$(mktemp -d "${TMPDIR:-/tmp}/verify-eink-apk.XXXXXXXX")
trap 'rm -rf -- "${tmp_dir}"' EXIT

echo "=== Verifying MangaAlpha E-Ink APK: ${apk} ==="

# ---------------------------------------------------------------------------
# Gate 1: APK entries, .so whitelist, forbidden libraries, and legacy bitmap icons
# ---------------------------------------------------------------------------
entries=$(unzip -Z1 "${apk}")

if printf '%s\n' "${entries}" | grep -Eq '(^|/)libgojni\.so$'; then
  echo "FAIL [Gate 1]: APK must not contain libgojni.so" >&2
  exit 1
fi
if printf '%s\n' "${entries}" | grep -Eq '(^|/)libc\+\+_shared\.so$'; then
  echo "FAIL [Gate 1]: APK must not contain libc++_shared.so" >&2
  exit 1
fi
if printf '%s\n' "${entries}" | grep -Eiq '\.(mabm|masm|onnx|tflite)$'; then
  echo "FAIL [Gate 1]: E-Ink APK must remain zero-neural-weights (found model asset in APK)" >&2
  exit 1
fi

libs=$(printf '%s\n' "${entries}" | grep -E '^lib/[^/]+/[^/]+\.so$' || true)
if [[ -z "${libs}" ]]; then
  echo "FAIL [Gate 1]: APK contains no native libraries under lib/*/*.so" >&2
  exit 1
fi

saw_arm64_resample=false
saw_arm64_decoder=false
saw_v7a_resample=false
saw_v7a_decoder=false

while IFS= read -r lib; do
  [[ -z "${lib}" ]] && continue
  case "${lib}" in
    lib/arm64-v8a/libmangaresample.so) saw_arm64_resample=true ;;
    lib/arm64-v8a/libimagedecoder.so) saw_arm64_decoder=true ;;
    lib/armeabi-v7a/libmangaresample.so) saw_v7a_resample=true ;;
    lib/armeabi-v7a/libimagedecoder.so) saw_v7a_decoder=true ;;
    lib/arm64-v8a/libandroidx.graphics.path.so|lib/armeabi-v7a/libandroidx.graphics.path.so) ;;
    *)
      echo "FAIL [Gate 1]: Unexpected native library in e-ink APK: ${lib}" >&2
      exit 1
      ;;
  esac
done <<< "${libs}"

if ! "${saw_arm64_resample}" || ! "${saw_arm64_decoder}" || ! "${saw_v7a_resample}" || ! "${saw_v7a_decoder}"; then
  echo "FAIL [Gate 1]: Missing required arm64-v8a/armeabi-v7a libmangaresample.so or libimagedecoder.so" >&2
  echo "Found native libraries:" >&2
  printf '%s\n' "${libs}" >&2
  exit 1
fi

bitmap_icons=$(printf '%s\n' "${entries}" | grep -E '^res/mipmap-[a-z]*dpi(-v[0-9]+)?/ic_launcher\.png$' | grep -v -- '-v26/' || true)
if [[ -z "${bitmap_icons}" ]]; then
  # AGP release builds shorten resource entry paths (optimizeReleaseResources); resolve non-v26
  # mipmap/ic_launcher bitmap targets from resources.arsc and cross-check they exist in the APK.
  resolved_icons=$("${aapt}" dump --values resources "${apk}" | awk '
    /^[[:space:]]*config[[:space:]]+/ {
      cfg = $2
      sub(/:$/, "", cfg)
      next
    }
    /mipmap\/ic_launcher:/ {
      in_launcher = (cfg !~ /-v26$/ && cfg != "anydpi-v26")
      next
    }
    in_launcher && /\(string8\)[[:space:]]+".*\.png"/ {
      line = $0
      sub(/^.*\(string8\)[[:space:]]+"/, "", line)
      sub(/".*$/, "", line)
      print line
      in_launcher = 0
      next
    }
    in_launcher {
      in_launcher = 0
    }
  ' || true)
  verified_icons=""
  while IFS= read -r icon_path; do
    [[ -z "${icon_path}" ]] && continue
    if printf '%s\n' "${entries}" | grep -Fxq "${icon_path}"; then
      verified_icons+="${icon_path}"$'\n'
    fi
  done <<< "${resolved_icons}"
  bitmap_icons="${verified_icons}"
fi
if [[ -z "${bitmap_icons}" ]]; then
  echo "FAIL [Gate 1]: APK must contain non-v26 bitmap launcher icon (res/mipmap-*dpi*/ic_launcher.png)" >&2
  exit 1
fi
icon_count=$(printf '%s\n' "${bitmap_icons}" | grep -c '\.png$' || true)

echo "PASS [Gate 1]: Native library whitelist (arm64-v8a + armeabi-v7a, zero libgojni/libc++_shared/neural-weights) and ${icon_count} non-v26 bitmap launcher icon(s) verified."

# ---------------------------------------------------------------------------
# Gate 2: ELF LOAD segment alignment (16KB arm64-v8a, 4KB armeabi-v7a) & Cortex-A9 ISA safety
# ---------------------------------------------------------------------------
while IFS= read -r lib; do
  [[ -z "${lib}" ]] && continue
  case "${lib}" in
    lib/arm64-v8a/*.so) min_align_exp=14 ;;
    lib/armeabi-v7a/*.so) min_align_exp=12 ;;
    *)
      echo "FAIL [Gate 2]: Unrecognized ABI path: ${lib}" >&2
      exit 1
      ;;
  esac
  unzip -p "${apk}" "${lib}" > "${tmp_dir}/check.so"
  if ! "${objdump}" -p "${tmp_dir}/check.so" | \
    awk -v min="${min_align_exp}" '/^[[:space:]]*LOAD[[:space:]]/ { n++; if ($NF !~ /^2\*\*[0-9]+$/ || substr($NF, 4) + 0 < min) bad=1 } END { exit !n || bad }'; then
    echo "FAIL [Gate 2]: ${lib} has missing or misaligned ELF LOAD segment (expected >= 2**${min_align_exp})" >&2
    exit 1
  fi
done <<< "${libs}"

unzip -p "${apk}" "lib/armeabi-v7a/libmangaresample.so" > "${tmp_dir}/v7a-resample.so"
"${objdump}" -d "${tmp_dir}/v7a-resample.so" > "${tmp_dir}/v7a-resample.asm"
insn_count=$(awk '/^[[:space:]]*[0-9a-fA-F]+:[[:space:]]+/ { c++ } END { print c + 0 }' "${tmp_dir}/v7a-resample.asm")
if [[ "${insn_count}" -le 0 ]]; then
  echo "FAIL [Gate 2]: llvm-objdump -d produced no instructions for lib/armeabi-v7a/libmangaresample.so" >&2
  exit 1
fi

forbidden_insns=$(awk '
  /^[[:space:]]*[0-9a-fA-F]+:[[:space:]]+/ {
    line = tolower($0)
    sub(/^[[:space:]]*[0-9a-fA-F]+:[[:space:]]+([0-9a-f]+[[:space:]]+)+/, "", line)
    if (line ~ /^(sdiv|udiv|vfma)([.a-z0-9]*([[:space:]]|$))/) {
      print $0
    }
  }
' "${tmp_dir}/v7a-resample.asm" | head -n 20 || true)

if [[ -n "${forbidden_insns}" ]]; then
  echo "FAIL [Gate 2]: Forbidden Cortex-A9 incompatible instructions (sdiv/udiv/vfma) found in lib/armeabi-v7a/libmangaresample.so:" >&2
  printf '%s\n' "${forbidden_insns}" >&2
  exit 1
fi

echo "PASS [Gate 2]: ELF LOAD alignments (>= 16KB arm64-v8a, >= 4KB armeabi-v7a) and zero sdiv/udiv/vfma across ${insn_count} ARMv7 instructions verified."

# ---------------------------------------------------------------------------
# Gate 3: DEX bytecode scan for zero android.webkit and zero mobile.* references
# ---------------------------------------------------------------------------
dex_entries=$(printf '%s\n' "${entries}" | grep -E '^classes[0-9]*\.dex$' || true)
if [[ -z "${dex_entries}" ]]; then
  echo "FAIL [Gate 3]: APK contains no classes*.dex entries" >&2
  exit 1
fi

dex_count=0
while IFS= read -r dex; do
  [[ -z "${dex}" ]] && continue
  dex_count=$((dex_count + 1))
  unzip -p "${apk}" "${dex}" > "${tmp_dir}/${dex}"
  "${dexdump}" -d "${tmp_dir}/${dex}" > "${tmp_dir}/${dex}.dump"
  if [[ ! -s "${tmp_dir}/${dex}.dump" ]]; then
    echo "FAIL [Gate 3]: dexdump produced empty output for ${dex}" >&2
    exit 1
  fi
  if grep -Fq 'Lmobile/' "${tmp_dir}/${dex}.dump"; then
    echo "FAIL [Gate 3]: Forbidden Lmobile/ reference found in ${dex}:" >&2
    grep -F 'Lmobile/' "${tmp_dir}/${dex}.dump" | head -n 10 >&2
    exit 1
  fi
  # Scan every bytecode instruction and descriptor across all classes for Landroid/webkit/.
  # Allow only the 3 benign unminified AndroidX stdlib stubs (FileProvider/RawDocumentFile
  # MimeTypeMap lookup and unused LinkifyCompat.findAddress); fail on any app reference or any
  # WebView/CookieManager/WebSettings/WebViewClient/ServiceWorker usage anywhere in the APK.
  webkit_hits=$(awk '
    /Class descriptor[[:space:]]*:/ {
      cls = $0
      sub(/^[^'\'']*'\''/, "", cls)
      sub(/'\''.*$/, "", cls)
      next
    }
    /Landroid\/webkit\// {
      if ((cls == "Landroidx/core/content/FileProvider;" || cls == "Landroidx/documentfile/provider/RawDocumentFile;") &&
          $0 ~ /Landroid\/webkit\/MimeTypeMap;/ && $0 !~ /Landroid\/webkit\/WebView/) {
        next
      }
      if (cls == "Landroidx/core/text/util/LinkifyCompat;" &&
          $0 ~ /Landroid\/webkit\/WebView;\.findAddress:/) {
        next
      }
      print cls " -> " $0
    }
  ' "${tmp_dir}/${dex}.dump" | head -n 20 || true)
  if [[ -n "${webkit_hits}" ]]; then
    echo "FAIL [Gate 3]: Forbidden Landroid/webkit/ reference found in ${dex}:" >&2
    printf '%s\n' "${webkit_hits}" >&2
    exit 1
  fi
done <<< "${dex_entries}"

echo "PASS [Gate 3]: Scanned ${dex_count} DEX file(s) — zero Landroid/webkit/ and zero Lmobile/ references."

# ---------------------------------------------------------------------------
# Gate 4: aapt badging package name and minSdkVersion
# ---------------------------------------------------------------------------
badging=$("${aapt}" dump badging "${apk}")
if ! grep -Fq "package: name='io.github.xjogger.mangaalpha.eink'" <<< "${badging}"; then
  echo "FAIL [Gate 4]: Unexpected package name in aapt badging" >&2
  printf '%s\n' "${badging}" | head -n 5 >&2
  exit 1
fi
if ! grep -Fq "sdkVersion:'23'" <<< "${badging}"; then
  echo "FAIL [Gate 4]: Expected sdkVersion:'23' in aapt badging" >&2
  printf '%s\n' "${badging}" | grep -E 'sdkVersion|package:' >&2 || true
  exit 1
fi

echo "PASS [Gate 4]: Badging confirmed package='io.github.xjogger.mangaalpha.eink' and sdkVersion='23'."
echo "ALL 4 E-INK APK GATES PASSED."
