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
MODEL_ASSET="${OUT_DIR}/models/bubble_micro_unet_v2.mabm"
WASM_ASSET="${OUT_DIR}/models/bubble_core.wasm"
"${PYTHON_BIN}" - "${MODEL_ASSET}" "${WASM_ASSET}" <<'PY'
import struct, sys, zlib
from pathlib import Path

model_path = Path(sys.argv[1])
wasm_path = Path(sys.argv[2])

if not model_path.is_file():
    raise SystemExit(f"ERROR: bubble_micro_unet_v2.mabm is missing from {model_path.parent}")
data = model_path.read_bytes()
if len(data) < 64 or data[:4] != b"MABM":
    raise SystemExit(f"ERROR: invalid MABM header in {model_path} ({len(data)} bytes)")
version, arch_id, input_size, weight_count, bias_count, expected_crc = struct.unpack_from("<6I", data, 4)
if version != 2 or arch_id not in (2, 3):
    raise SystemExit(f"ERROR: unsupported MABM version={version} arch={arch_id}")
if arch_id == 2:
    if (input_size, weight_count, bias_count, len(data)) != (256, 106512, 2105, 221508):
        raise SystemExit(
            f"ERROR: arch=2 MABM header mismatch: input={input_size} w={weight_count} b={bias_count} bytes={len(data)}"
        )
else:
    if input_size not in (256, 320):
        raise SystemExit(f"ERROR: arch=3 MABM unsupported input_size={input_size}")
    c0, c1, c2, c3, cb, n_bot, cr, out_ch = struct.unpack_from("<8H", data, 28)
    if any(b != 0 for b in data[44:64]):
        raise SystemExit("ERROR: arch=3 MABM reserved header bytes [44..63] must be zero")
    if any(ch <= 0 or (ch & 1) != 0 or ch > 1024 for ch in (c0, c1, c2, c3, cb, cr)):
        raise SystemExit("ERROR: arch=3 MABM invalid channel spec")
    if n_bot not in (3, 4) or out_ch not in (1, 2):
        raise SystemExit(f"ERROR: arch=3 MABM invalid n_bot={n_bot} out_ch={out_ch}")
    w = 4 * c0 * 9
    b = c0
    def ds_conv(ic, oc):
        return ic * (9 + oc), ic + oc
    def ds_res(ch):
        return ch * (9 + ch), 2 * ch
    for dw, db in (
        ds_res(c0),
        ds_conv(c0, c1), ds_res(c1),
        ds_conv(c1, c2), ds_res(c2),
        ds_conv(c2, c3), ds_res(c3),
        ds_conv(c3, cb),
        *(ds_res(cb) for _ in range(n_bot)),
        ds_conv(cb + c3, c3),
        ds_conv(c3 + c2, c2),
        ds_conv(c2 + c1, c1),
        ((c1 + c0 + 4) * cr, cr),
        ds_res(cr), ds_res(cr),
        (cr * out_ch, out_ch),
    ):
        w += dw
        b += db
    expected_bytes = 64 + w * 2 + b * 4
    if (weight_count, bias_count, len(data)) != (w, b, expected_bytes):
        raise SystemExit(
            f"ERROR: arch=3 MABM size mismatch: header=({weight_count},{bias_count},{len(data)}) expected=({w},{b},{expected_bytes})"
        )
actual_crc = zlib.crc32(data[64:]) & 0xFFFFFFFF
if actual_crc != expected_crc:
    raise SystemExit(f"ERROR: MABM CRC32 mismatch: actual=0x{actual_crc:08x} expected=0x{expected_crc:08x}")

if not wasm_path.is_file():
    raise SystemExit(f"ERROR: bubble_core.wasm is missing from {wasm_path.parent}")
wasm_bytes = wasm_path.read_bytes()
if len(wasm_bytes) < 8 or wasm_bytes[:4] != b"\x00asm":
    raise SystemExit(f"ERROR: invalid bubble_core.wasm header ({len(wasm_bytes)} bytes)")
print(f"Verified MABM v{version}/arch={arch_id} ({input_size}px, {len(data)} B, crc=0x{actual_crc:08x}) & WASM ({len(wasm_bytes)} B)")
PY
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
