#!/usr/bin/env bash
# Daily unsigned Android dual-flavor R8 code + resource shrinking fast-check (CH-11).
# Builds :app:assembleStandardRelease and/or :app:assembleEinkRelease with R8 enabled
# (-Pmangaalpha.r8Shrink=true), requires zero KEYSTORE_* secrets, and verifies:
#   1. Zero R8 / Missing-class errors and real minify*ReleaseWithR8 + shrink*ReleaseRes execution
#   2. mapping.txt / seeds.txt / DEX integrity for manifest Activities, JNI native methods,
#      WebView @JavascriptInterface bridges, gomobile bridge, SSIV reflection fields,
#      Ed25519/GitHub updater, and Eink bookshelf & decoder classes
#   3. Flavor physical isolation: eink APK has strictly 0 .mabm/.masm/.onnx/.tflite files
#      (plus all 4 gates in verify-android-eink-apk.sh); standard APK bundles
#      assets/bubble_micro_unet_v2.mabm and stays within the APK size budget.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"
ANDROID_DIR="${REPO_ROOT}/android"

FLAVOR="both"
REBUILD_AAR=0
MAX_STANDARD_APK_MIB=120
MAX_EINK_APK_MIB=35
JSON_SUMMARY_PATH=""
GOMOBILE_VERSION_DEFAULT="v0.0.0-20261117202452-47699113848a"

usage() {
  cat <<'EOF'
Usage: verify-android-r8-shrink.sh [options]

Options:
  --flavor <standard|eink|both>   Flavor(s) to shrink and verify (default: both)
  --rebuild-aar                   Force rebuilding android/app/libs/fk115.aar for standard flavor
  --max-standard-apk-mib <MiB>    Upper APK size bound for standardRelease (default: 120)
  --max-eink-apk-mib <MiB>        Upper APK size bound for einkRelease (default: 35)
  --json-summary <path>           Optional path to write structured JSON summary
  -h, --help                      Show this help message
EOF
}

need_arg() {
  if [[ $# -lt 2 || -z "${2}" ]]; then
    echo "[ERROR] Option $1 requires a non-empty value" >&2
    usage >&2
    exit 2
  fi
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --flavor)
      need_arg "$@"
      FLAVOR="$2"
      shift 2
      ;;
    --rebuild-aar)
      REBUILD_AAR=1
      shift
      ;;
    --max-standard-apk-mib)
      need_arg "$@"
      MAX_STANDARD_APK_MIB="$2"
      shift 2
      ;;
    --max-eink-apk-mib)
      need_arg "$@"
      MAX_EINK_APK_MIB="$2"
      shift 2
      ;;
    --json-summary)
      need_arg "$@"
      JSON_SUMMARY_PATH="$2"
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

case "${FLAVOR}" in
  standard) FLAVORS=("standard") ;;
  eink) FLAVORS=("eink") ;;
  both) FLAVORS=("eink" "standard") ;;
  *)
    echo "[ERROR] Invalid --flavor '${FLAVOR}' (expected standard, eink, or both)" >&2
    exit 2
    ;;
esac

if ! [[ "${MAX_STANDARD_APK_MIB}" =~ ^[1-9][0-9]*$ ]]; then
  echo "[ERROR] --max-standard-apk-mib must be a positive integer: ${MAX_STANDARD_APK_MIB}" >&2
  exit 2
fi
if ! [[ "${MAX_EINK_APK_MIB}" =~ ^[1-9][0-9]*$ ]]; then
  echo "[ERROR] --max-eink-apk-mib must be a positive integer: ${MAX_EINK_APK_MIB}" >&2
  exit 2
fi

SDK_ROOT="${ANDROID_HOME:-${ANDROID_SDK_ROOT:-}}"

find_build_tool() {
  local tool="$1"
  local candidate=""
  local best=""
  if [[ -n "${SDK_ROOT}" && -d "${SDK_ROOT}/build-tools" ]]; then
    if [[ -x "${SDK_ROOT}/build-tools/35.0.0/${tool}" ]]; then
      printf '%s\n' "${SDK_ROOT}/build-tools/35.0.0/${tool}"
      return 0
    fi
    best="$(
      for candidate in "${SDK_ROOT}/build-tools/"*/"${tool}"; do
        [[ -x "${candidate}" ]] && printf '%s\n' "${candidate}"
      done | sort -V | tail -n 1
    )"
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

find_ndk_home() {
  if [[ -n "${ANDROID_NDK_HOME:-}" && -d "${ANDROID_NDK_HOME}" ]]; then
    printf '%s\n' "${ANDROID_NDK_HOME}"
    return 0
  fi
  if [[ -n "${SDK_ROOT}" && -d "${SDK_ROOT}/ndk/28.2.13676358" ]]; then
    printf '%s\n' "${SDK_ROOT}/ndk/28.2.13676358"
    return 0
  fi
  if [[ -n "${SDK_ROOT}" && -d "${SDK_ROOT}/ndk" ]]; then
    local best=""
    best="$(
      for d in "${SDK_ROOT}/ndk/"*; do
        [[ -d "${d}" ]] && printf '%s\n' "${d}"
      done | sort -V | tail -n 1
    )"
    if [[ -n "${best}" ]]; then
      printf '%s\n' "${best}"
      return 0
    fi
  fi
  return 1
}

find_gradle_cmd() {
  if [[ -x "${ANDROID_DIR}/gradlew" ]]; then
    printf '%s\n' "${ANDROID_DIR}/gradlew"
    return 0
  fi
  if command -v gradle >/dev/null 2>&1; then
    command -v gradle
    return 0
  fi
  return 1
}

for req_tool in python3 unzip; do
  if ! command -v "${req_tool}" >/dev/null 2>&1; then
    echo "[ERROR] Required tool not found in PATH: ${req_tool}" >&2
    exit 1
  fi
done

GRADLE_BIN="$(find_gradle_cmd)" || {
  echo "[ERROR] Neither android/gradlew nor gradle found in PATH" >&2
  exit 1
}
DEXDUMP_BIN="$(find_build_tool dexdump)" || {
  echo "[ERROR] dexdump not found in Android build-tools or PATH (set ANDROID_HOME)" >&2
  exit 1
}
AAPT_BIN="$(find_build_tool aapt)" || {
  echo "[ERROR] aapt not found in Android build-tools or PATH (set ANDROID_HOME)" >&2
  exit 1
}
if NDK_HOME_DETECTED="$(find_ndk_home)"; then
  export ANDROID_NDK_HOME="${NDK_HOME_DETECTED}"
fi

TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/verify-android-r8-shrink.XXXXXXXX")"
GOMOD_BACKUP_DIR="${TMP_DIR}/gomod-bak"

restore_gomod_if_needed() {
  if [[ -n "${GOMOD_BACKUP_DIR}" && -d "${GOMOD_BACKUP_DIR}" ]]; then
    if [[ -f "${GOMOD_BACKUP_DIR}/go.mod" ]]; then
      cp "${GOMOD_BACKUP_DIR}/go.mod" "${REPO_ROOT}/go.mod" || true
    fi
    if [[ -f "${GOMOD_BACKUP_DIR}/go.sum" ]]; then
      cp "${GOMOD_BACKUP_DIR}/go.sum" "${REPO_ROOT}/go.sum" || true
    fi
    rm -rf -- "${GOMOD_BACKUP_DIR}" || true
  fi
}

cleanup() {
  local rc=$?
  restore_gomod_if_needed
  if [[ -n "${TMP_DIR}" && -d "${TMP_DIR}" ]]; then
    rm -rf -- "${TMP_DIR}" || true
  fi
  return "${rc}"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

ensure_standard_aar() {
  local aar_path="${ANDROID_DIR}/app/libs/fk115.aar"
  if [[ -f "${aar_path}" && "${REBUILD_AAR}" -eq 0 ]]; then
    echo "[R8] Reusing existing ${aar_path}"
    return 0
  fi

  for tool in go gomobile gobind; do
    if ! command -v "${tool}" >/dev/null 2>&1; then
      echo "[ERROR] ${tool} is required to build android/app/libs/fk115.aar for standardRelease" >&2
      return 1
    fi
  done
  if [[ -z "${ANDROID_NDK_HOME:-}" || ! -d "${ANDROID_NDK_HOME}" ]]; then
    echo "[ERROR] ANDROID_NDK_HOME not found; cannot build android/app/libs/fk115.aar" >&2
    return 1
  fi

  if [[ "${REBUILD_AAR}" -eq 1 && -e "${aar_path}" ]]; then
    echo "[R8] --rebuild-aar specified: removing existing ${aar_path} before rebuild"
    if ! rm -f -- "${aar_path}"; then
      echo "[ERROR] Failed to remove existing ${aar_path} before rebuild" >&2
      return 1
    fi
  fi
  if [[ "${REBUILD_AAR}" -eq 1 && -e "${aar_path}" ]]; then
    echo "[ERROR] Existing ${aar_path} still present after removal attempt" >&2
    return 1
  fi

  local gomobile_ver="${MA_GOMOBILE_VERSION:-${GOMOBILE_VERSION_DEFAULT}}"
  echo "[R8] Building android/app/libs/fk115.aar via gomobile bind (restoring go.mod/go.sum cleanly)..."
  if ! mkdir -p "${GOMOD_BACKUP_DIR}" "${ANDROID_DIR}/app/libs"; then
    echo "[ERROR] Failed to create backup/libs directories for fk115.aar build" >&2
    return 1
  fi
  if ! cp "${REPO_ROOT}/go.mod" "${GOMOD_BACKUP_DIR}/go.mod" ||
    ! cp "${REPO_ROOT}/go.sum" "${GOMOD_BACKUP_DIR}/go.sum"; then
    echo "[ERROR] Failed to back up go.mod/go.sum before gomobile bind" >&2
    rm -rf -- "${GOMOD_BACKUP_DIR}" || true
    return 1
  fi

  local bind_rc=0
  set +e
  (
    set -euo pipefail
    cd "${REPO_ROOT}" &&
      { GOPROXY=off go get "golang.org/x/mobile/bind@${gomobile_ver}" >/dev/null 2>&1 ||
        go get "golang.org/x/mobile/bind@${gomobile_ver}"; } &&
      gomobile bind -target=android/arm64 -androidapi 26 \
        -o "${aar_path}" ./mobile
  )
  bind_rc=$?
  set -e

  restore_gomod_if_needed
  if [[ "${bind_rc}" -ne 0 ]]; then
    echo "[ERROR] gomobile bind failed (exit ${bind_rc}); refusing to reuse any stale fk115.aar" >&2
    rm -f -- "${aar_path}" || true
    return 1
  fi
  if [[ ! -s "${aar_path}" ]]; then
    echo "[ERROR] gomobile bind did not produce non-empty ${aar_path}" >&2
    return 1
  fi
  if ! unzip -tq "${aar_path}" >/dev/null 2>&1; then
    echo "[ERROR] Built ${aar_path} failed archive integrity check" >&2
    rm -f -- "${aar_path}" || true
    return 1
  fi
  echo "[R8] Built ${aar_path} ($(du -h "${aar_path}" | awk '{print $1}'))"
}

verify_flavor() {
  local flavor="$1"
  local cap_flavor=""
  local max_mib=0
  if [[ "${flavor}" == "standard" ]]; then
    cap_flavor="Standard"
    max_mib="${MAX_STANDARD_APK_MIB}"
    local aar_rc=0
    set +e
    (
      set -euo pipefail
      trap restore_gomod_if_needed EXIT
      ensure_standard_aar
    )
    aar_rc=$?
    set -e
    if [[ "${aar_rc}" -ne 0 ]]; then
      echo "FAIL [R8:${flavor}]: ensure_standard_aar failed (exit ${aar_rc})" >&2
      return 1
    fi
  else
    cap_flavor="Eink"
    max_mib="${MAX_EINK_APK_MIB}"
  fi

  local gradle_task=":app:assemble${cap_flavor}Release"
  local minify_task=":app:minify${cap_flavor}ReleaseWithR8"
  local shrink_res_task=":app:shrink${cap_flavor}ReleaseRes"
  local build_log="${TMP_DIR}/gradle-${flavor}.log"
  local apk_path="${ANDROID_DIR}/app/build/outputs/apk/${flavor}/release/app-${flavor}-release-unsigned.apk"
  local mapping_dir="${ANDROID_DIR}/app/build/outputs/mapping/${flavor}Release"
  local mapping_txt="${mapping_dir}/mapping.txt"
  local seeds_txt="${mapping_dir}/seeds.txt"
  local flavor_json="${TMP_DIR}/summary-${flavor}.json"

  echo "=== [R8:${flavor}] Running unsigned R8 shrink build (${gradle_task}) ==="
  local t0
  t0="$(date +%s)"

  local gradle_rc=0
  set +e
  "${GRADLE_BIN}" -p "${ANDROID_DIR}" --no-daemon --stacktrace \
    -Pmangaalpha.r8Shrink=true "${gradle_task}" > "${build_log}" 2>&1
  gradle_rc=$?
  set -e
  if [[ "${gradle_rc}" -ne 0 ]]; then
    echo "FAIL [R8:${flavor}]: Gradle build failed (exit ${gradle_rc}). Tail of log:" >&2
    tail -n 80 "${build_log}" >&2 || true
    return 1
  fi

  local dur=$(( $(date +%s) - t0 ))

  if grep -Eqi '(Missing class(es)? detected while running R8|Missing class [a-zA-Z0-9_.$]+ \(referenced from|com\.android\.tools\.r8\.CompilationFailedException)' "${build_log}"; then
    echo "FAIL [R8:${flavor}]: R8 reported missing class or compilation failure in build log:" >&2
    grep -Eni '(Missing class|CompilationFailedException)' "${build_log}" | head -n 30 >&2
    return 1
  fi

  if ! grep -Fq "> Task ${minify_task}" "${build_log}"; then
    echo "FAIL [R8:${flavor}]: Expected R8 task ${minify_task} was not executed in build log" >&2
    return 1
  fi
  if ! grep -Fq "> Task ${shrink_res_task}" "${build_log}"; then
    echo "FAIL [R8:${flavor}]: Expected resource shrinking task ${shrink_res_task} was not executed in build log" >&2
    return 1
  fi

  if [[ ! -s "${apk_path}" ]]; then
    echo "FAIL [R8:${flavor}]: Unsigned release APK missing or empty: ${apk_path}" >&2
    return 1
  fi
  if [[ ! -s "${mapping_txt}" ]]; then
    echo "FAIL [R8:${flavor}]: R8 mapping.txt missing or empty: ${mapping_txt}" >&2
    return 1
  fi
  if [[ ! -s "${seeds_txt}" ]]; then
    echo "FAIL [R8:${flavor}]: R8 seeds.txt missing or empty: ${seeds_txt}" >&2
    return 1
  fi

  # Extract DEX files into TMP_DIR and run dexdump -f for exact bytecode descriptor inspection.
  local dex_work="${TMP_DIR}/dex-${flavor}"
  if ! mkdir -p "${dex_work}"; then
    echo "FAIL [R8:${flavor}]: Failed to create temporary DEX directory ${dex_work}" >&2
    return 1
  fi
  local apk_entries=""
  if ! apk_entries="$(unzip -Z1 "${apk_path}")"; then
    echo "FAIL [R8:${flavor}]: unzip -Z1 failed on ${apk_path}" >&2
    return 1
  fi
  local dex_entries=""
  dex_entries="$(printf '%s\n' "${apk_entries}" | grep -E '^classes[0-9]*\.dex$' || true)"
  if [[ -z "${dex_entries}" ]]; then
    echo "FAIL [R8:${flavor}]: APK contains no classes*.dex entries" >&2
    return 1
  fi

  local dex_dump_all="${dex_work}/all-dex-headers.txt"
  : > "${dex_dump_all}"
  local dex_count=0
  while IFS= read -r dex_name; do
    [[ -z "${dex_name}" ]] && continue
    dex_count=$((dex_count + 1))
    if ! unzip -p "${apk_path}" "${dex_name}" > "${dex_work}/${dex_name}"; then
      echo "FAIL [R8:${flavor}]: unzip -p failed extracting ${dex_name}" >&2
      return 1
    fi
    if ! "${DEXDUMP_BIN}" -f "${dex_work}/${dex_name}" >> "${dex_dump_all}"; then
      echo "FAIL [R8:${flavor}]: dexdump -f failed on ${dex_name}" >&2
      return 1
    fi
  done <<< "${dex_entries}"
  if [[ ! -s "${dex_dump_all}" ]]; then
    echo "FAIL [R8:${flavor}]: dexdump -f produced empty output" >&2
    return 1
  fi

  local badging_file="${dex_work}/badging.txt"
  if ! "${AAPT_BIN}" dump badging "${apk_path}" > "${badging_file}"; then
    echo "FAIL [R8:${flavor}]: aapt dump badging failed on ${apk_path}" >&2
    return 1
  fi
  if [[ ! -s "${badging_file}" ]]; then
    echo "FAIL [R8:${flavor}]: aapt dump badging produced empty output" >&2
    return 1
  fi

  local py_rc=0
  set +e
  PYTHONDONTWRITEBYTECODE=1 python3 - \
    "${flavor}" "${apk_path}" "${mapping_txt}" "${seeds_txt}" \
    "${dex_dump_all}" "${badging_file}" "${max_mib}" "${dex_count}" "${dur}" "${flavor_json}" <<'PY'
import json
import os
import re
import sys
import zipfile
from pathlib import Path

(
    flavor,
    apk_path_str,
    mapping_path_str,
    seeds_path_str,
    dex_dump_str,
    badging_str,
    max_mib_str,
    dex_count_str,
    dur_str,
    out_json_str,
) = sys.argv[1:]

apk_path = Path(apk_path_str)
mapping_path = Path(mapping_path_str)
seeds_path = Path(seeds_path_str)
dex_dump_path = Path(dex_dump_str)
badging_text = Path(badging_str).read_text(encoding="utf-8", errors="replace")
max_mib = int(max_mib_str)
dex_count = int(dex_count_str)
dur_sec = int(dur_str)

apk_bytes = apk_path.stat().st_size
apk_mib = apk_bytes / (1024.0 * 1024.0)
errors = []

if apk_bytes > max_mib * 1024 * 1024:
    errors.append(f"APK size {apk_mib:.2f} MiB exceeds max budget {max_mib} MiB")

# Parse mapping.txt top-level class mappings: "orig.Class -> mapped.Class:"
class_map = {}
with mapping_path.open("r", encoding="utf-8", errors="replace") as fh:
    for line in fh:
        if not line or line[0] in (" ", "\t", "#"):
            continue
        m = re.match(r"^([^\s:]+)\s+->\s+([^\s:]+):\s*$", line)
        if m:
            class_map[m.group(1)] = m.group(2)

seeds_text = seeds_path.read_text(encoding="utf-8", errors="replace")

# Parse dexdump -f into {descriptor: {"methods": set(...), "method_sigs": set(...), "fields": set(...)}}
dex_classes = {}
cur_cls = None
cur_section = None
cur_method_name = None
with dex_dump_path.open("r", encoding="utf-8", errors="replace") as fh:
    for raw_line in fh:
        line = raw_line.strip()
        if line.startswith("Class descriptor"):
            m = re.search(r"'([^']+)'", line)
            if m:
                cur_cls = m.group(1)
                dex_classes.setdefault(
                    cur_cls, {"methods": set(), "method_sigs": set(), "fields": set()}
                )
                cur_section = None
                cur_method_name = None
        elif cur_cls is not None:
            if line.startswith(("Direct methods", "Virtual methods")):
                cur_section = "methods"
                cur_method_name = None
            elif line.startswith(("Static fields", "Instance fields")):
                cur_section = "fields"
                cur_method_name = None
            elif cur_section and line.startswith("#"):
                cur_method_name = None
            elif cur_section and line.startswith("name") and "'" in line:
                m = re.search(r"'([^']+)'", line)
                if m:
                    dex_classes[cur_cls][cur_section].add(m.group(1))
                    if cur_section == "methods":
                        cur_method_name = m.group(1)
            elif cur_section == "methods" and cur_method_name and line.startswith("type") and "'" in line:
                m = re.search(r"'([^']+)'", line)
                if m:
                    dex_classes[cur_cls]["method_sigs"].add(f"{cur_method_name}{m.group(1)}")
                    cur_method_name = None

def to_descriptor(java_name: str) -> str:
    return "L" + java_name.replace(".", "/") + ";"

# 1. Identity-kept classes (must NOT be removed or obfuscated in mapping.txt or DEX)
identity_classes = [
    "io.github.xjogger.fakekomga115.NativeReaderActivity",
    "io.github.xjogger.fakekomga115.EinkBookshelfActivity",
    "io.github.xjogger.fakekomga115.InstallStatusReceiver",
    "io.github.xjogger.fakekomga115.reader.viewer.PageResampler",
    "io.github.xjogger.fakekomga115.reader.viewer.PrecomputedColorLut",
    "io.github.xjogger.fakekomga115.reader.viewer.PrecomputedColorLut$Companion",
    "io.github.xjogger.fakekomga115.reader.bubble.BubbleDetectorNative",
    "tachiyomi.decoder.ImageDecoder",
    "com.davemorrissey.labs.subscaleview.SubsamplingScaleImageView",
    "com.davemorrissey.labs.subscaleview.SubsamplingScaleImageView$Tile",
]
if flavor == "standard":
    identity_classes.extend([
        "io.github.xjogger.fakekomga115.MainActivity",
        "io.github.xjogger.fakekomga115.SettingsActivity",
        "io.github.xjogger.fakekomga115.ReaderService",
        "io.github.xjogger.fakekomga115.MainActivity$AndroidBridge",
        "io.github.xjogger.fakekomga115.MainActivity$MangaAlphaAndroid",
        "go.Seq",
        "mobile.Mobile",
        "mobile.Instance",
        "mobile.DocumentBackend",
        "mobile.UpdateProgressCallback",
    ])

for cls in identity_classes:
    mapped = class_map.get(cls)
    if mapped != cls:
        errors.append(f"Identity-kept class {cls} was altered/removed in mapping.txt (mapped={mapped!r})")
    desc = to_descriptor(cls)
    if desc not in dex_classes:
        errors.append(f"Identity-kept class {cls} ({desc}) missing from shrunk DEX")

# 2. Required un-obfuscated methods & reflected fields directly in DEX
required_methods = {
    "io.github.xjogger.fakekomga115.reader.viewer.PageResampler": [
        "resizeNative",
        "runSpatialFilterNative",
    ],
    "io.github.xjogger.fakekomga115.reader.viewer.PrecomputedColorLut": [
        "buildLutNative",
        "applyColorLutNative",
    ],
    "io.github.xjogger.fakekomga115.reader.bubble.BubbleDetectorNative": [
        "detectBitmapNative",
        "detectLocalNative",
        "loadMicroUNetNative",
        "isMicroUNetLoadedNative",
        "getMicroUNetInputSizeNative",
        "getMicroUNetOutChannelsNative",
        "getMicroUNetInChannelsNative",
        "releaseMicroUNetArenaNative",
        "predictBubbleMaskNative",
        "applyGuidedStickerCutoutNative",
    ],
    "io.github.xjogger.fakekomga115.shell.CompositeX509TrustManager": [
        "checkServerTrusted([Ljava/security/cert/X509Certificate;Ljava/lang/String;Ljava/lang/String;)Ljava/util/List;",
    ],
}
if flavor == "standard":
    required_methods["io.github.xjogger.fakekomga115.MainActivity$AndroidBridge"] = [
        "isLocalMode",
        "setSystemBarTheme",
        "getAppLanguage",
        "setAppLanguage",
    ]
    required_methods["io.github.xjogger.fakekomga115.MainActivity$MangaAlphaAndroid"] = [
        "isApp",
        "isEinkMode",
        "getUiLang",
        "setUiLang",
    ]

identity_set = set(identity_classes)
verified_method_count = 0
for cls, methods in required_methods.items():
    if cls in identity_set:
        target_cls = cls
    else:
        target_cls = class_map.get(cls)
        if not target_cls or target_cls.startswith("R8$$REMOVED$$"):
            errors.append(
                f"Class {cls} holding required un-obfuscated method(s) was stripped/inlined by R8 (mapped={target_cls!r})"
            )
            continue
    desc = to_descriptor(target_cls)
    cls_info = dex_classes.get(desc, {})
    present_names = cls_info.get("methods", set())
    present_sigs = cls_info.get("method_sigs", set())
    for m_spec in methods:
        if "(" in m_spec:
            if m_spec not in present_sigs:
                errors.append(
                    f"Required un-obfuscated method {cls}.{m_spec} missing from shrunk DEX ({desc})"
                )
            else:
                verified_method_count += 1
        else:
            if m_spec not in present_names:
                errors.append(
                    f"Required un-obfuscated method {cls}.{m_spec} missing from shrunk DEX ({desc})"
                )
            else:
                verified_method_count += 1

if not re.search(
    r"io\.github\.xjogger\.fakekomga115\.shell\.CompositeX509TrustManager:\s+"
    r"java\.util\.List\s+checkServerTrusted\("
    r"java\.security\.cert\.X509Certificate\[\],\s*java\.lang\.String,\s*java\.lang\.String\)",
    seeds_text,
):
    errors.append(
        "CompositeX509TrustManager.checkServerTrusted(X509Certificate[], String, String) missing from R8 seeds.txt"
    )

# Reflected SSIV fields (ColorFilteredRegionDecoder 5-field reflection contract)
required_fields = {
    "com.davemorrissey.labs.subscaleview.SubsamplingScaleImageView": [
        "decoder",
        "decoderLock",
        "tileMap",
    ],
    "com.davemorrissey.labs.subscaleview.SubsamplingScaleImageView$Tile": [
        "bitmap",
        "loading",
    ],
}
verified_field_count = 0
for cls, fields in required_fields.items():
    desc = to_descriptor(cls)
    present = dex_classes.get(desc, {}).get("fields", set())
    for f_name in fields:
        if f_name not in present:
            errors.append(f"Reflected field {cls}.{f_name} missing from shrunk DEX")
        else:
            verified_field_count += 1

# 3. Retained reachable core classes (may be obfuscated, must NOT be stripped or R8$$REMOVED$$)
retained_core_classes = [
    "io.github.xjogger.fakekomga115.updater.Ed25519Verifier",
    "io.github.xjogger.fakekomga115.updater.GitHubApkUpdater",
    "io.github.xjogger.fakekomga115.updater.UpdateInstaller",
    "io.github.xjogger.fakekomga115.updater.AutoUpdateChecker",
    "io.github.xjogger.fakekomga115.eink.EinkBookshelfApi",
    "io.github.xjogger.fakekomga115.eink.EinkCoverLoader",
    "io.github.xjogger.fakekomga115.eink.EinkSettingsScreenKt",
    "io.github.xjogger.fakekomga115.reader.viewer.ColorFilteredRegionDecoder",
    "io.github.xjogger.fakekomga115.shell.CompositeX509TrustManager",
    "io.github.xjogger.fakekomga115.shell.EinkDeviceProbe",
]
for cls in retained_core_classes:
    mapped = class_map.get(cls)
    if not mapped or mapped.startswith("R8$$REMOVED$$"):
        errors.append(f"Core class {cls} was stripped/inlined by R8 (mapped={mapped!r})")
    else:
        mapped_desc = to_descriptor(mapped)
        if mapped_desc not in dex_classes:
            errors.append(f"Mapped core class {cls} -> {mapped} missing from shrunk DEX")

# 4. APK entries: .mabm model isolation, native libs, and package/minSdk badging
with zipfile.ZipFile(apk_path, "r") as zf:
    infos = {info.filename: info.file_size for info in zf.infolist()}

mabm_files = sorted(name for name in infos if name.lower().endswith(".mabm"))
model_files = sorted(
    name for name in infos if name.lower().endswith((".mabm", ".masm", ".onnx", ".tflite"))
)
so_files = sorted(name for name in infos if name.startswith("lib/") and name.endswith(".so"))

if flavor == "eink":
    if model_files:
        errors.append(f"E-Ink APK must contain 0 neural model assets, found: {model_files}")
    if "package: name='io.github.xjogger.mangaalpha.eink'" not in badging_text:
        errors.append("E-Ink APK badging package mismatch")
    if "sdkVersion:'23'" not in badging_text:
        errors.append("E-Ink APK badging sdkVersion:'23' missing")
else:
    want_mabm = "assets/bubble_micro_unet_v2.mabm"
    if want_mabm not in infos or infos[want_mabm] <= 0:
        errors.append(f"Standard APK missing non-empty {want_mabm}")
    for req_so in (
        "lib/arm64-v8a/libgojni.so",
        "lib/arm64-v8a/libimagedecoder.so",
        "lib/arm64-v8a/libmangaresample.so",
    ):
        if req_so not in infos or infos[req_so] <= 0:
            errors.append(f"Standard APK missing required native library {req_so}")
    if "package: name='io.github.xjogger.mangaalpha'" not in badging_text:
        errors.append("Standard APK badging package mismatch")
    if "sdkVersion:'26'" not in badging_text:
        errors.append("Standard APK badging sdkVersion:'26' missing")
    if "io.github.xjogger.fakekomga115.MainActivity$AndroidBridge" not in seeds_text:
        errors.append("MainActivity$AndroidBridge missing from R8 seeds.txt")

summary = {
    "flavor": flavor,
    "status": "PASS" if not errors else "FAIL",
    "apk": apk_path.name,
    "apkSizeBytes": apk_bytes,
    "apkSizeMiB": round(apk_mib, 2),
    "maxApkSizeMiB": max_mib,
    "dexCount": dex_count,
    "mabmCount": len(mabm_files),
    "mabmFiles": mabm_files,
    "nativeLibs": so_files,
    "identityClassesVerified": len(identity_classes),
    "retainedCoreClassesVerified": len(retained_core_classes),
    "dexMethodsVerified": verified_method_count,
    "dexFieldsVerified": verified_field_count,
    "buildSeconds": dur_sec,
    "errors": errors,
}
Path(out_json_str).write_text(json.dumps(summary, indent=2) + "\n", encoding="utf-8")

if errors:
    for err in errors:
        print(f"FAIL [R8:{flavor}]: {err}", file=sys.stderr)
    raise SystemExit(1)

print(
    f"PASS [R8:{flavor}]: apk={apk_path.name} ({apk_mib:.2f}/{max_mib} MiB), "
    f"dex={dex_count}, mabm={len(mabm_files)}, "
    f"identityClasses={len(identity_classes)}, coreClasses={len(retained_core_classes)}, "
    f"dexMethods={verified_method_count}, reflectedFields={verified_field_count}, "
    f"build={dur_sec}s"
)
PY
  py_rc=$?
  set -e
  if [[ "${py_rc}" -ne 0 ]]; then
    echo "FAIL [R8:${flavor}]: R8 DEX/mapping verification failed (exit ${py_rc})" >&2
    return 1
  fi

  if [[ "${flavor}" == "eink" ]]; then
    echo "=== [R8:eink] Running 4-gate E-Ink APK verification on shrunk APK ==="
    local eink_gate_rc=0
    set +e
    bash "${REPO_ROOT}/scripts/verify-android-eink-apk.sh" "${apk_path}"
    eink_gate_rc=$?
    set -e
    if [[ "${eink_gate_rc}" -ne 0 ]]; then
      echo "FAIL [R8:eink]: verify-android-eink-apk.sh failed (exit ${eink_gate_rc})" >&2
      PYTHONDONTWRITEBYTECODE=1 python3 - "${flavor_json}" "${eink_gate_rc}" <<'PY' || true
import json
import sys
from pathlib import Path

p = Path(sys.argv[1])
rc = int(sys.argv[2])
if p.is_file():
    data = json.loads(p.read_text(encoding="utf-8"))
    data["status"] = "FAIL"
    data.setdefault("errors", []).append(f"verify-android-eink-apk.sh exited {rc}")
    p.write_text(json.dumps(data, indent=2) + "\n", encoding="utf-8")
PY
      return 1
    fi
  fi
}

OVERALL_RC=0
SUMMARY_FILES=()
for f in "${FLAVORS[@]}"; do
  # Never invoke verify_flavor inside an `if`/`||`/`&&` condition (which disables set -e recursively).
  flavor_rc=0
  set +e
  (
    set -euo pipefail
    trap restore_gomod_if_needed EXIT
    verify_flavor "${f}"
  )
  flavor_rc=$?
  set -e
  if [[ "${flavor_rc}" -ne 0 ]]; then
    OVERALL_RC=1
  fi
  if [[ -f "${TMP_DIR}/summary-${f}.json" ]]; then
    SUMMARY_FILES+=("${TMP_DIR}/summary-${f}.json")
  fi
done

echo ""
echo "=== Android R8 Release Shrink Summary ==="
PYTHONDONTWRITEBYTECODE=1 python3 - "${OVERALL_RC}" "${JSON_SUMMARY_PATH}" "${SUMMARY_FILES[@]}" <<'PY'
import json
import sys
from pathlib import Path

overall_rc = int(sys.argv[1])
out_path = sys.argv[2]
files = sys.argv[3:]

results = []
for f in files:
    p = Path(f)
    if p.is_file():
        results.append(json.loads(p.read_text(encoding="utf-8")))

for r in results:
    print(
        f"  - {r['flavor']:8s} | {r['status']:4s} | "
        f"{r['apkSizeMiB']:6.2f} / {r['maxApkSizeMiB']} MiB | "
        f"dex={r['dexCount']} | mabm={r['mabmCount']} | "
        f"identity={r['identityClassesVerified']} | core={r['retainedCoreClassesVerified']} | "
        f"methods={r['dexMethodsVerified']} | fields={r['dexFieldsVerified']} | "
        f"{r['buildSeconds']}s"
    )

payload = {
    "status": "PASS" if overall_rc == 0 else "FAIL",
    "flavors": results,
}
if out_path:
    Path(out_path).parent.mkdir(parents=True, exist_ok=True)
    Path(out_path).write_text(json.dumps(payload, indent=2) + "\n", encoding="utf-8")
PY

if [[ "${OVERALL_RC}" -ne 0 ]]; then
  echo "FAIL: Android R8 release shrink verification failed." >&2
  exit 1
fi
echo "PASS: Android R8 release shrink verification succeeded for flavor=${FLAVOR}."
