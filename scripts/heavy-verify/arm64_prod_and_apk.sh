#!/usr/bin/env bash
set -euo pipefail

# Native ARM64 / Linux Docker production image verification + Redroid ARM64 Release APK smoke test.
# Part 1: Builds and boots the repository Dockerfile, verifies non-root execution,
#         /health, /setup, local library creation + scan (zero implicit unpack),
#         page listing + image read, and zero panics in container logs.
# Part 2: When running on aarch64 with --apk-dir containing mangaalpha-arm64.apk
#         and/or mangaalpha-eink.apk, boots redroid/redroid:14.0.0_64only-latest,
#         asserts arm64-v8a ABI, installs and launches each APK (delegating to
#         scripts/verify-android-emu-smoke.sh if present, plus self-contained
#         install/launch/pidof/logcat/screencap PNG verification).

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
OUT_DIR=""
APK_DIR=""
SKIP_DOCKER=0
SKIP_APK=0
DOCKER_IMAGE="mangaalpha-heavy-verify:local"
REDROID_IMAGE="redroid/redroid:14.0.0_64only-latest"
ADB_PORT=5555
HTTP_PORT=0

usage() {
  cat <<'EOF'
Usage: arm64_prod_and_apk.sh [options]

Options:
  --repo-root <dir>       Repository root (default: auto-detected)
  --out-dir <dir>         Output directory for reports and screenshots (required or temp)
  --apk-dir <dir>         Directory containing mangaalpha-arm64.apk and/or mangaalpha-eink.apk
  --docker-image <tag>    Docker image tag for production build (default: mangaalpha-heavy-verify:local)
  --redroid-image <img >  Redroid container image (default: redroid/redroid:14.0.0_64only-latest)
  --adb-port <port>       Loopback ADB port for Redroid (default: 5555)
  --http-port <port>      Loopback HTTP port for MangaAlpha container (default: auto)
  --skip-docker           Skip Part 1 (Docker production image verification)
  --skip-apk              Skip Part 2 (Redroid ARM64 APK smoke verification)
  -h, --help              Show this help
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --repo-root) REPO_ROOT="$2"; shift 2 ;;
    --out-dir) OUT_DIR="$2"; shift 2 ;;
    --apk-dir) APK_DIR="$2"; shift 2 ;;
    --docker-image) DOCKER_IMAGE="$2"; shift 2 ;;
    --redroid-image) REDROID_IMAGE="$2"; shift 2 ;;
    --adb-port) ADB_PORT="$2"; shift 2 ;;
    --http-port) HTTP_PORT="$2"; shift 2 ;;
    --skip-docker) SKIP_DOCKER=1; shift ;;
    --skip-apk) SKIP_APK=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "Unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

REPO_ROOT="$(cd "${REPO_ROOT}" && pwd)"
if [[ -z "${OUT_DIR}" ]]; then
  OUT_DIR="$(mktemp -d "${TMPDIR:-/tmp}/ma-arm64-verify.XXXXXX")"
else
  mkdir -p "${OUT_DIR}"
fi
OUT_DIR="$(cd "${OUT_DIR}" && pwd)"

TMP_ROOT="$(mktemp -d "${TMPDIR:-/tmp}/ma-arm64-work.XXXXXX")"
MA_CONTAINER="ma-heavy-prod-$$"
WATCH_AGENT_CONTAINER="ma-heavy-watch-agent-$$"
REDROID_CONTAINER="ma-heavy-redroid-$$"
MA_STARTED=0
WATCH_AGENT_STARTED=0
REDROID_STARTED=0
ADB_SERIAL="127.0.0.1:${ADB_PORT}"

cleanup() {
  local rc=$?
  if [[ "${MA_STARTED:-0}" -eq 1 ]]; then
    docker rm -f "${MA_CONTAINER}" >/dev/null 2>&1 || true
  fi
  if [[ "${WATCH_AGENT_STARTED:-0}" -eq 1 ]]; then
    docker rm -f "${WATCH_AGENT_CONTAINER}" >/dev/null 2>&1 || true
  fi
  if [[ "${REDROID_STARTED:-0}" -eq 1 ]]; then
    if command -v adb >/dev/null 2>&1; then
      adb disconnect "${ADB_SERIAL}" >/dev/null 2>&1 || true
    fi
    docker rm -f "${REDROID_CONTAINER}" >/dev/null 2>&1 || true
  fi
  rm -rf -- "${TMP_ROOT}" || true
  return "${rc}"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

pick_free_port() {
  python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()'
}

HOST_ARCH="$(uname -m)"
DOCKER_STATUS="SKIPPED"
DOCKER_DETAIL=""
WATCH_AGENT_STATUS="SKIPPED"
WATCH_AGENT_DETAIL=""
APK_STATUS="SKIPPED"
APK_DETAIL=""
APK_RESULTS_JSON="[]"
OVERALL_OK=1

# ---------------------------------------------------------------------------
# Part 1: Native Docker Production Image Verification
# ---------------------------------------------------------------------------
run_docker_part() {
  echo "=== [Part 1] Native Docker Production Image Verification (${HOST_ARCH}) ==="
  if ! command -v docker >/dev/null 2>&1; then
    DOCKER_STATUS="FAIL"
    DOCKER_DETAIL="docker command not found"
    OVERALL_OK=0
    return 1
  fi
  if [[ ! -f "${REPO_ROOT}/Dockerfile" ]]; then
    DOCKER_STATUS="FAIL"
    DOCKER_DETAIL="Dockerfile missing in ${REPO_ROOT}"
    OVERALL_OK=0
    return 1
  fi

  if [[ "${HTTP_PORT}" -eq 0 ]]; then
    HTTP_PORT="$(pick_free_port)"
  fi

  local data_dir="${TMP_ROOT}/docker-data"
  local lib_dir="${TMP_ROOT}/docker-library"
  mkdir -p "${data_dir}" "${lib_dir}/SampleSeries"
  chmod 0777 "${data_dir}"
  chmod 0755 "${lib_dir}" "${lib_dir}/SampleSeries"

  # Generate a valid minimal CBZ containing two 1x1 PNG pages.
  python3 - "${lib_dir}/SampleSeries/Vol01.cbz" <<'PY'
import sys, zipfile
from pathlib import Path

png = (
    b"\x89PNG\r\n\x1a\n"
    b"\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00\x90wS\xde"
    b"\x00\x00\x00\x0cIDAT\x08\xd7c\xf8\xcf\xc0\x00\x00\x03\x01\x01\x00\x18\xdd\x8d\xb0"
    b"\x00\x00\x00\x00IEND\xaeB\x60\x82"
)
out = Path(sys.argv[1])
with zipfile.ZipFile(out, "w", compression=zipfile.ZIP_STORED) as zf:
    zf.writestr("001.png", png)
    zf.writestr("002.png", png)
out.chmod(0o644)
PY

  echo "[Part 1] Building Docker image ${DOCKER_IMAGE}..."
  local build_cmd=(docker build -t "${DOCKER_IMAGE}" "${REPO_ROOT}")
  local buildx_help=""
  if docker buildx version >/dev/null 2>&1; then
    buildx_help="$(docker buildx build --help 2>&1 || true)"
    if [[ "${buildx_help}" == *"--load"* ]]; then
      build_cmd=(docker buildx build --load -t "${DOCKER_IMAGE}" "${REPO_ROOT}")
    fi
  fi
  if ! DOCKER_BUILDKIT=1 "${build_cmd[@]}" > "${OUT_DIR}/docker-build.log" 2>&1; then
    DOCKER_STATUS="FAIL"
    DOCKER_DETAIL="docker build failed (see docker-build.log)"
    OVERALL_OK=0
    tail -n 40 "${OUT_DIR}/docker-build.log" >&2 || true
    return 1
  fi

  echo "[Part 1] Launching container ${MA_CONTAINER} on 127.0.0.1:${HTTP_PORT}..."
  docker run -d \
    --name "${MA_CONTAINER}" \
    -p "127.0.0.1:${HTTP_PORT}:25600" \
    -v "${data_dir}:/data" \
    -v "${lib_dir}:/library:ro" \
    "${DOCKER_IMAGE}" >/dev/null
  MA_STARTED=1

  # Verify non-root execution (Dockerfile defines USER fakekomga uid 10001).
  local running_uid
  running_uid="$(docker exec "${MA_CONTAINER}" id -u | tr -d '[:space:]')"
  if [[ -z "${running_uid}" || "${running_uid}" == "0" ]]; then
    DOCKER_STATUS="FAIL"
    DOCKER_DETAIL="container is running as root (uid=${running_uid})"
    OVERALL_OK=0
    return 1
  fi
  echo "[Part 1] Verified non-root UID=${running_uid}."

  # Wait for /health 200 OK and run full setup -> library -> scan (zero unpack) -> page read E2E.
  if ! python3 - "http://127.0.0.1:${HTTP_PORT}" <<'PY'; then
import json
import sys
import time
from http.cookiejar import CookieJar
from urllib.error import HTTPError, URLError
from urllib.request import HTTPCookieProcessor, ProxyHandler, Request, build_opener

origin = sys.argv[1].rstrip("/")
jar = CookieJar()
opener = build_opener(ProxyHandler({}), HTTPCookieProcessor(jar))

def call(method, path, body=None, user_id=""):
    headers = {"Origin": origin, "X-FK115-UI": "1"}
    if user_id:
        headers["X-FK115-User-Id"] = user_id
    data = None
    if body is not None:
        data = json.dumps(body).encode("utf-8")
        headers["Content-Type"] = "application/json"
    req = Request(origin + path, data=data, method=method, headers=headers)
    try:
        with opener.open(req, timeout=20) as resp:
            return resp.status, resp.read()
    except HTTPError as err:
        return err.code, err.read()

# 1. Wait for /health == 200
deadline = time.monotonic() + 60.0
while time.monotonic() < deadline:
    try:
        st, _ = call("GET", "/health")
        if st == 200:
            break
    except (URLError, OSError):
        pass
    time.sleep(0.25)
else:
    raise SystemExit("FAIL: /health did not return 200 within 60s")

# 2. Initial admin /setup
st, raw = call("POST", "/admin/api/auth/setup", {"username": "dockeradmin", "password": "DockerVerify123!"})
if st != 201:
    raise SystemExit(f"FAIL: /admin/api/auth/setup returned {st}: {raw[:300]}")
setup_obj = json.loads(raw.decode("utf-8"))
uid = setup_obj["userId"]

# 3. Create local library mounted at /library
st, raw = call(
    "POST",
    "/admin/api/libraries",
    {"name": "DockerSmoke", "providerType": "local", "rootPath": "/library"},
    user_id=uid,
)
if st not in (200, 201):
    raise SystemExit(f"FAIL: create library returned {st}: {raw[:300]}")
lib_obj = json.loads(raw.decode("utf-8"))
lib_id = lib_obj.get("id") or lib_obj.get("library", {}).get("id")
if not lib_id:
    raise SystemExit(f"FAIL: could not extract library ID from {lib_obj}")

# 4. Trigger scan and wait for completion
st, raw = call("POST", "/admin/api/scans", {"libraryId": lib_id}, user_id=uid)
if st not in (200, 201, 202):
    raise SystemExit(f"FAIL: start scan returned {st}: {raw[:300]}")

scan_done = False
deadline = time.monotonic() + 60.0
while time.monotonic() < deadline:
    st, raw = call("GET", "/admin/api/scans", user_id=uid)
    if st != 200:
        raise SystemExit(f"FAIL: list scans returned {st}")
    runs = json.loads(raw.decode("utf-8"))
    if isinstance(runs, dict):
        runs = runs.get("runs") or runs.get("items") or []
    matching = [r for r in runs if r.get("libraryId") == lib_id]
    if matching and matching[0].get("status") in ("completed", "success"):
        scan_done = True
        break
    if matching and matching[0].get("status") in ("failed", "canceled"):
        raise SystemExit(f"FAIL: scan ended with status {matching[0]}")
    time.sleep(0.25)
if not scan_done:
    raise SystemExit("FAIL: scan did not complete within 60s")

# 5. Assert zero implicit unpack during scan
st, raw = call("GET", "/admin/api/cache", user_id=uid)
if st != 200:
    raise SystemExit(f"FAIL: /admin/api/cache returned {st}")
cache_obj = json.loads(raw.decode("utf-8"))
zip_count = int(cache_obj.get("zipIndexes") or cache_obj.get("archiveIndexes") or 0)
if zip_count != 0:
    raise SystemExit(f"FAIL: expected 0 archive indexes after scan (zero implicit unpack), got {zip_count}")

# 6. List series -> books -> pages -> page 1 PNG
st, raw = call("GET", "/api/v1/series?page=0&size=20", user_id=uid)
if st != 200:
    raise SystemExit(f"FAIL: /api/v1/series returned {st}")
series_content = json.loads(raw.decode("utf-8")).get("content") or []
if not series_content:
    raise SystemExit("FAIL: no series discovered after scan")
series_id = series_content[0]["id"]

st, raw = call("GET", f"/api/v1/series/{series_id}/books?page=0&size=20", user_id=uid)
if st != 200:
    raise SystemExit(f"FAIL: series books returned {st}")
books_content = json.loads(raw.decode("utf-8")).get("content") or []
if not books_content:
    raise SystemExit("FAIL: no books discovered in series")
book_id = books_content[0]["id"]

st, raw = call("GET", f"/api/v1/books/{book_id}/pages", user_id=uid)
if st != 200:
    raise SystemExit(f"FAIL: book pages returned {st}: {raw[:300]}")
pages = json.loads(raw.decode("utf-8"))
if len(pages) != 2:
    raise SystemExit(f"FAIL: expected 2 pages, got {len(pages)}")

st, img_bytes = call("GET", f"/api/v1/books/{book_id}/pages/1?u={uid}", user_id=uid)
if st != 200 or not img_bytes.startswith(b"\x89PNG\r\n\x1a\n"):
    raise SystemExit(f"FAIL: page 1 image read failed (status={st}, bytes={len(img_bytes)})")

print("PASS: Docker E2E setup, scan (zero implicit unpack), and page read verified.")
PY
    docker logs "${MA_CONTAINER}" > "${OUT_DIR}/docker-container.log" 2>&1 || true
    DOCKER_STATUS="FAIL"
    DOCKER_DETAIL="container HTTP E2E probe failed (see docker-container.log)"
    OVERALL_OK=0
    return 1
  fi

  docker logs "${MA_CONTAINER}" > "${OUT_DIR}/docker-container.log" 2>&1 || true
  if grep -Eq '(^panic:|fatal error:)' "${OUT_DIR}/docker-container.log"; then
    DOCKER_STATUS="FAIL"
    DOCKER_DETAIL="Go panic or fatal error detected in container logs"
    OVERALL_OK=0
    return 1
  fi

  docker rm -f "${MA_CONTAINER}" >/dev/null 2>&1 || true
  MA_STARTED=0

  # Part 1b: 5-second lightweight watch-agent mode probe using the same built image
  # (verifies non-root UID, Dockerfile watch-agent HEALTHCHECK branch, and zero panics).
  echo "[Part 1b] Launching watch-agent probe container ${WATCH_AGENT_CONTAINER}..."
  docker run -d \
    --name "${WATCH_AGENT_CONTAINER}" \
    -e FK115_MODE=watch-agent \
    -e FK115_WATCH_SERVER=http://127.0.0.1:25600 \
    -e FK115_WATCH_API_KEY=dummy-probe-key \
    -e FK115_WATCH_TARGETS=lib-probe:/library \
    -v "${lib_dir}:/library:ro" \
    "${DOCKER_IMAGE}" >/dev/null
  WATCH_AGENT_STARTED=1

  local wa_uid
  wa_uid="$(docker exec "${WATCH_AGENT_CONTAINER}" id -u 2>/dev/null | tr -d '[:space:]' || true)"
  if [[ -z "${wa_uid}" || "${wa_uid}" == "0" ]]; then
    docker logs "${WATCH_AGENT_CONTAINER}" > "${OUT_DIR}/docker-watch-agent.log" 2>&1 || true
    WATCH_AGENT_STATUS="FAIL"
    WATCH_AGENT_DETAIL="watch-agent container running as root or failed early (uid=${wa_uid})"
    DOCKER_STATUS="FAIL"
    DOCKER_DETAIL="${WATCH_AGENT_DETAIL}"
    OVERALL_OK=0
    return 1
  fi
  echo "[Part 1b] Verified watch-agent non-root UID=${wa_uid}."

  local wa_healthy=0
  local wa_try
  for wa_try in $(seq 1 10); do
    local wa_running
    wa_running="$(docker inspect -f '{{.State.Running}}' "${WATCH_AGENT_CONTAINER}" 2>/dev/null || echo "false")"
    if [[ "${wa_running}" != "true" ]]; then
      break
    fi
    if docker exec "${WATCH_AGENT_CONTAINER}" fake-komga-115 watch-agent --healthcheck >/dev/null 2>&1; then
      wa_healthy=1
      break
    fi
    sleep 0.5
  done

  docker logs "${WATCH_AGENT_CONTAINER}" > "${OUT_DIR}/docker-watch-agent.log" 2>&1 || true
  if [[ "${wa_healthy}" -ne 1 ]]; then
    WATCH_AGENT_STATUS="FAIL"
    WATCH_AGENT_DETAIL="watch-agent --healthcheck did not return 0 within 5s (see docker-watch-agent.log)"
    DOCKER_STATUS="FAIL"
    DOCKER_DETAIL="${WATCH_AGENT_DETAIL}"
    OVERALL_OK=0
    return 1
  fi
  if grep -Eq '(^panic:|fatal error:)' "${OUT_DIR}/docker-watch-agent.log"; then
    WATCH_AGENT_STATUS="FAIL"
    WATCH_AGENT_DETAIL="Go panic or fatal error detected in watch-agent logs"
    DOCKER_STATUS="FAIL"
    DOCKER_DETAIL="${WATCH_AGENT_DETAIL}"
    OVERALL_OK=0
    return 1
  fi

  docker stop -t 5 "${WATCH_AGENT_CONTAINER}" >/dev/null 2>&1 || true
  docker rm -f "${WATCH_AGENT_CONTAINER}" >/dev/null 2>&1 || true
  WATCH_AGENT_STARTED=0
  WATCH_AGENT_STATUS="PASS"
  WATCH_AGENT_DETAIL="non-root uid=${wa_uid}, fake-komga-115 watch-agent --healthcheck 0, zero panics"
  echo "[Part 1b] PASS: ${WATCH_AGENT_DETAIL}"

  DOCKER_STATUS="PASS"
  DOCKER_DETAIL="non-root uid=${running_uid}, /health 200, /setup + scan zero-unpack + page read 200, watch-agent uid=${wa_uid} healthcheck 0, zero panics"
  echo "[Part 1] PASS: ${DOCKER_DETAIL}"
}

# ---------------------------------------------------------------------------
# Part 2: Native arm64-v8a Redroid Release APK Smoke Verification
# ---------------------------------------------------------------------------
verify_png_file() {
  python3 - "$1" <<'PY'
import sys
from pathlib import Path

p = Path(sys.argv[1])
if not p.is_file():
    raise SystemExit("screenshot file missing")
data = p.read_bytes()
if len(data) < 1024:
    raise SystemExit(f"screenshot too small ({len(data)} bytes)")
if not data.startswith(b"\x89PNG\r\n\x1a\n"):
    raise SystemExit("invalid PNG magic header")
if b"IHDR" not in data[:64] or b"IEND" not in data[-32:]:
    raise SystemExit("incomplete PNG chunks (missing IHDR/IEND)")
PY
}

verify_single_apk_redroid() {
  local flavor="$1"
  local apk_path="$2"
  local pkg="$3"
  local activity="$4"
  local emu_smoke_script="${REPO_ROOT}/scripts/verify-android-emu-smoke.sh"

  echo "[Part 2] Verifying ${flavor} APK: ${apk_path} (${pkg})"

  if [[ -x "${emu_smoke_script}" ]]; then
    echo "[Part 2] Delegating to repository script: ${emu_smoke_script}"
    if ! ANDROID_SERIAL="${ADB_SERIAL}" bash "${emu_smoke_script}" --apk "${apk_path}" --flavor "${flavor}" --out-dir "${OUT_DIR}/emu-smoke-${flavor}" > "${OUT_DIR}/emu-smoke-${flavor}.log" 2>&1; then
      echo "FAIL [Part 2]: ${emu_smoke_script} failed for ${flavor}" >&2
      tail -n 40 "${OUT_DIR}/emu-smoke-${flavor}.log" >&2 || true
      return 1
    fi
  fi

  # Self-contained install -> launch -> pidof -> logcat crash scan -> screencap PNG check.
  adb -s "${ADB_SERIAL}" logcat -c || true
  if ! adb -s "${ADB_SERIAL}" install -r -g "${apk_path}" >/dev/null 2>&1; then
    adb -s "${ADB_SERIAL}" install -r "${apk_path}" >/dev/null
  fi

  adb -s "${ADB_SERIAL}" shell am force-stop "${pkg}" >/dev/null 2>&1 || true
  if ! adb -s "${ADB_SERIAL}" shell am start -W -n "${pkg}/${activity}" > "${OUT_DIR}/launch-${flavor}.log" 2>&1; then
    adb -s "${ADB_SERIAL}" shell monkey -p "${pkg}" -c android.intent.category.LAUNCHER 1 >> "${OUT_DIR}/launch-${flavor}.log" 2>&1
  fi

  sleep 6

  local pid_out
  pid_out="$(adb -s "${ADB_SERIAL}" shell pidof "${pkg}" 2>/dev/null | tr -d '\r\n' || true)"
  if [[ -z "${pid_out}" ]]; then
    adb -s "${ADB_SERIAL}" logcat -d > "${OUT_DIR}/logcat-${flavor}.txt" 2>&1 || true
    echo "FAIL [Part 2]: process ${pkg} not running after launch" >&2
    return 1
  fi

  adb -s "${ADB_SERIAL}" logcat -d > "${OUT_DIR}/logcat-${flavor}.txt" 2>&1 || true
  if grep -Eq '(FATAL EXCEPTION|UnsatisfiedLinkError|Fatal signal [0-9]+|SIGSEGV)' "${OUT_DIR}/logcat-${flavor}.txt"; then
    echo "FAIL [Part 2]: fatal crash or UnsatisfiedLinkError detected in logcat for ${flavor}" >&2
    grep -En '(FATAL EXCEPTION|UnsatisfiedLinkError|Fatal signal [0-9]+|SIGSEGV)' "${OUT_DIR}/logcat-${flavor}.txt" | head -n 20 >&2
    return 1
  fi

  local screen_png="${OUT_DIR}/redroid-${flavor}-screen.png"
  adb -s "${ADB_SERIAL}" exec-out screencap -p > "${screen_png}"
  if ! verify_png_file "${screen_png}"; then
    echo "FAIL [Part 2]: screencap PNG validation failed for ${flavor}" >&2
    return 1
  fi

  adb -s "${ADB_SERIAL}" shell am force-stop "${pkg}" >/dev/null 2>&1 || true
  echo "[Part 2] PASS ${flavor}: pid=${pid_out}, zero fatal logcat errors, PNG screenshot verified (${screen_png})."
  return 0
}

run_redroid_apk_part() {
  echo "=== [Part 2] Native ARM64 Redroid Release APK Verification (${HOST_ARCH}) ==="
  if [[ "${HOST_ARCH}" != "aarch64" && "${HOST_ARCH}" != "arm64" ]]; then
    APK_STATUS="SKIPPED"
    APK_DETAIL="host architecture is ${HOST_ARCH} (native aarch64 required for arm64-v8a Redroid)"
    echo "[Part 2] SKIPPED: ${APK_DETAIL}"
    return 0
  fi
  if [[ -z "${APK_DIR}" ]]; then
    APK_STATUS="SKIPPED"
    APK_DETAIL="--apk-dir not supplied"
    echo "[Part 2] SKIPPED: ${APK_DETAIL}"
    return 0
  fi
  if [[ ! -d "${APK_DIR}" ]]; then
    APK_STATUS="FAIL"
    APK_DETAIL="APK directory does not exist: ${APK_DIR}"
    OVERALL_OK=0
    return 1
  fi
  for tool in docker adb; do
    if ! command -v "${tool}" >/dev/null 2>&1; then
      APK_STATUS="FAIL"
      APK_DETAIL="required tool missing: ${tool}"
      OVERALL_OK=0
      return 1
    fi
  done

  local std_apk="${APK_DIR}/mangaalpha-arm64.apk"
  local eink_apk="${APK_DIR}/mangaalpha-eink.apk"
  if [[ ! -f "${std_apk}" && ! -f "${eink_apk}" ]]; then
    APK_STATUS="FAIL"
    APK_DETAIL="neither mangaalpha-arm64.apk nor mangaalpha-eink.apk found in ${APK_DIR}"
    OVERALL_OK=0
    return 1
  fi

  echo "[Part 2] Starting Redroid container ${REDROID_CONTAINER} (${REDROID_IMAGE})..."
  docker run --rm -d --privileged \
    --name "${REDROID_CONTAINER}" \
    -p "127.0.0.1:${ADB_PORT}:5555" \
    "${REDROID_IMAGE}" \
    androidboot.redroid_gpu_mode=guest \
    androidboot.redroid_width=1080 \
    androidboot.redroid_height=2400 \
    androidboot.redroid_dpi=420 >/dev/null
  REDROID_STARTED=1

  echo "[Part 2] Waiting for ADB & Android sys.boot_completed=1 on ${ADB_SERIAL}..."
  local booted=0
  local i
  for i in $(seq 1 90); do
    adb connect "${ADB_SERIAL}" >/dev/null 2>&1 || true
    local prop
    prop="$(adb -s "${ADB_SERIAL}" shell getprop sys.boot_completed 2>/dev/null | tr -d '\r\n' || true)"
    if [[ "${prop}" == "1" ]]; then
      booted=1
      break
    fi
    sleep 2
  done
  if [[ "${booted}" -ne 1 ]]; then
    APK_STATUS="FAIL"
    APK_DETAIL="Redroid failed to reach sys.boot_completed=1 within 180s"
    OVERALL_OK=0
    return 1
  fi

  local abi
  abi="$(adb -s "${ADB_SERIAL}" shell getprop ro.product.cpu.abi 2>/dev/null | tr -d '\r\n' || true)"
  if [[ "${abi}" != "arm64-v8a" ]]; then
    APK_STATUS="FAIL"
    APK_DETAIL="expected ro.product.cpu.abi=arm64-v8a, got '${abi}'"
    OVERALL_OK=0
    return 1
  fi
  echo "[Part 2] Redroid booted cleanly with ABI=${abi}."

  local any_fail=0
  local results_tmp="${TMP_ROOT}/apk-results.tsv"
  : > "${results_tmp}"

  if [[ -f "${std_apk}" ]]; then
    if verify_single_apk_redroid "standard" "${std_apk}" "io.github.xjogger.mangaalpha" "io.github.xjogger.fakekomga115.MainActivity"; then
      printf 'standard\tPASS\t%s\n' "${std_apk}" >> "${results_tmp}"
    else
      printf 'standard\tFAIL\t%s\n' "${std_apk}" >> "${results_tmp}"
      any_fail=1
    fi
  fi

  if [[ -f "${eink_apk}" ]]; then
    if verify_single_apk_redroid "eink" "${eink_apk}" "io.github.xjogger.mangaalpha.eink" "io.github.xjogger.fakekomga115.EinkBookshelfActivity"; then
      printf 'eink\tPASS\t%s\n' "${eink_apk}" >> "${results_tmp}"
    else
      printf 'eink\tFAIL\t%s\n' "${eink_apk}" >> "${results_tmp}"
      any_fail=1
    fi
  fi

  APK_RESULTS_JSON="$(python3 - "${results_tmp}" <<'PY'
import json, sys
from pathlib import Path
rows = []
for line in Path(sys.argv[1]).read_text(encoding="utf-8").splitlines():
    if not line.strip():
        continue
    flavor, st, apk = line.split("\t", 2)
    rows.append({"flavor": flavor, "status": st, "apk": Path(apk).name})
print(json.dumps(rows))
PY
)"

  if [[ "${any_fail}" -ne 0 ]]; then
    APK_STATUS="FAIL"
    APK_DETAIL="one or more Release APK smoke checks failed on Redroid (${abi})"
    OVERALL_OK=0
    return 1
  fi

  APK_STATUS="PASS"
  APK_DETAIL="Redroid ${abi} install/launch/logcat/screencap passed"
  echo "[Part 2] PASS: ${APK_DETAIL}"
}

if [[ "${SKIP_DOCKER}" -eq 0 ]]; then
  run_docker_part || true
fi
if [[ "${SKIP_APK}" -eq 0 ]]; then
  run_redroid_apk_part || true
fi

python3 - "${OUT_DIR}/arm64-prod-apk-report.json" \
  "${HOST_ARCH}" "${OVERALL_OK}" "${DOCKER_STATUS}" "${DOCKER_DETAIL}" \
  "${WATCH_AGENT_STATUS}" "${WATCH_AGENT_DETAIL}" \
  "${APK_STATUS}" "${APK_DETAIL}" "${APK_RESULTS_JSON}" <<'PY'
import json, sys
from pathlib import Path

out_path = Path(sys.argv[1])
report = {
    "arch": sys.argv[2],
    "passed": sys.argv[3] == "1",
    "dockerProd": {"status": sys.argv[4], "detail": sys.argv[5]},
    "watchAgent": {"status": sys.argv[6], "detail": sys.argv[7]},
    "redroidApk": {
        "status": sys.argv[8],
        "detail": sys.argv[9],
        "apks": json.loads(sys.argv[10]),
    },
}
out_path.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
PY

if [[ "${OVERALL_OK}" -ne 1 ]]; then
  echo "FAIL: arm64_prod_and_apk verification failed (see ${OUT_DIR}/arm64-prod-apk-report.json)." >&2
  exit 1
fi
echo "PASS: arm64_prod_and_apk verification completed (report: ${OUT_DIR}/arm64-prod-apk-report.json)."
