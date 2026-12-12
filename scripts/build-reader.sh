#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
UPSTREAM_COMMIT="7168804c7438d922d5ae17f974c5339ff06544d5"
UPSTREAM_TAG="r3592"
UPSTREAM_SHA256="f34c7b35d0d6b55f10c95274641a817e1b5839791929cc113a0b6ecc39dcc4f8"
UPSTREAM_URL="https://codeload.github.com/Suwayomi/Suwayomi-WebUI/tar.gz/${UPSTREAM_COMMIT}"

CACHE_DIR="${FK115_READER_CACHE_DIR:-${ROOT_DIR}/.cache/suwayomi-webui}"
TARBALL="${CACHE_DIR}/Suwayomi-WebUI-${UPSTREAM_COMMIT}.tar.gz"
WORK_DIR="${CACHE_DIR}/work-${UPSTREAM_COMMIT}"
OUT_DIR="${ROOT_DIR}/internal/httpserver/static/reader_dist"
HOST_DIR="${ROOT_DIR}/web/reader"

mkdir -p "${CACHE_DIR}" "${OUT_DIR}"

if [[ ! -f "${TARBALL}" ]]; then
  if [[ -f "/tmp/suwayomi-inspect/upstream.tar.gz" ]]; then
    cp "/tmp/suwayomi-inspect/upstream.tar.gz" "${TARBALL}"
  else
    echo "==> Downloading Suwayomi-WebUI ${UPSTREAM_TAG} (${UPSTREAM_COMMIT})..."
    curl -fsSL "${UPSTREAM_URL}" -o "${TARBALL}.tmp"
    mv "${TARBALL}.tmp" "${TARBALL}"
  fi
fi

ACTUAL_SHA256="$(sha256sum "${TARBALL}" | awk '{print $1}')"
if [[ "${ACTUAL_SHA256}" != "${UPSTREAM_SHA256}" ]]; then
  echo "ERROR: Suwayomi-WebUI archive SHA256 mismatch!" >&2
  echo "  expected: ${UPSTREAM_SHA256}" >&2
  echo "  actual:   ${ACTUAL_SHA256}" >&2
  rm -f "${TARBALL}"
  exit 1
fi

export COREPACK_ENABLE_DOWNLOAD_PROMPT=0
PNPM_CMD=""
if command -v pnpm >/dev/null 2>&1; then
  PNPM_CMD="pnpm"
elif command -v corepack >/dev/null 2>&1; then
  PNPM_CMD="corepack pnpm"
else
  echo "Installing pnpm via npx..."
  PNPM_CMD="npx --yes pnpm@11.1.2"
fi

rm -rf "${WORK_DIR}"
mkdir -p "${WORK_DIR}"
tar -xzf "${TARBALL}" -C "${WORK_DIR}" --strip-components=1

echo "==> Applying Komga REST host adapter..."
PYTHON_BIN=""
for candidate in python3 python; do
  if command -v "${candidate}" >/dev/null 2>&1 && "${candidate}" -c 'import sys; raise SystemExit(0 if sys.version_info >= (3, 8) else 1)' >/dev/null 2>&1; then
    PYTHON_BIN="${candidate}"
    break
  fi
done
if [[ -z "${PYTHON_BIN}" ]]; then
  echo "ERROR: Python 3 interpreter not found" >&2
  exit 1
fi
"${PYTHON_BIN}" "${HOST_DIR}/apply-host.py" "${HOST_DIR}" "${WORK_DIR}"

echo "==> Installing Suwayomi-WebUI dependencies..."
(
  cd "${WORK_DIR}"
  ${PNPM_CMD} install --frozen-lockfile --ignore-scripts
  echo "==> Building /reader bundle..."
  ${PNPM_CMD} run build
)

echo "==> Syncing bundle to internal/httpserver/static/reader_dist..."
find "${OUT_DIR}" -mindepth 1 ! -name 'placeholder.txt' -exec rm -rf {} +
cp -R "${WORK_DIR}/build/." "${OUT_DIR}/"
WORKER_ASSET="$(find "${OUT_DIR}/assets" -maxdepth 1 -type f -name 'BubbleDetectorWorker-*.js' -print -quit)"
if [[ -z "${WORKER_ASSET}" ]]; then
  echo "ERROR: BubbleDetectorWorker chunk is missing from ${OUT_DIR}/assets" >&2
  exit 1
fi
MODEL_ASSET="${OUT_DIR}/models/bubble_micro_unet_v1.mabm"
if [[ ! -f "${MODEL_ASSET}" ]]; then
  echo "ERROR: bubble_micro_unet_v1.mabm is missing from ${OUT_DIR}/models" >&2
  exit 1
fi
MODEL_BYTES="$(wc -c < "${MODEL_ASSET}" | tr -d '[:space:]')"
if [[ "${MODEL_BYTES}" != "215772" ]]; then
  echo "ERROR: bubble_micro_unet_v1.mabm byte size mismatch: ${MODEL_BYTES} != 215772" >&2
  exit 1
fi
cp "${HOST_DIR}/LICENSE" "${OUT_DIR}/LICENSE-Suwayomi.txt"
cat > "${OUT_DIR}/BUILD-MANIFEST.json" <<EOF
{
  "upstream": "https://github.com/Suwayomi/Suwayomi-WebUI",
  "tag": "${UPSTREAM_TAG}",
  "commit": "${UPSTREAM_COMMIT}",
  "license": "MPL-2.0"
}
EOF

echo "==> Built-in reader compiled successfully into ${OUT_DIR}"
