/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

/**
 * Bit-exact pure-TypeScript BubbleMicroUNet v2 (.mabm) parser, 10-stage /
 * 33-conv full-resolution residual U-Net inference engine, Fast Guided Filter
 * (1px ink snapping), and upgraded zero-weight classic connected-component +
 * narrow-neck / rounded-capsule fallback mask kernel.
 *
 * Intentionally free of DOM/React imports, network calls, and TypeScript
 * enums so the exact same implementation executes in the Web Worker and under
 * Node's type-stripping test runner for golden parity checks.
 */

export const MABM_MAGIC = 'MABM';
export const MABM_VERSION = 2;
export const MABM_ARCH = 2;
export const MABM_INPUT_SIZE = 256;
export const MABM_WEIGHT_COUNT = 106512;
export const MABM_BIAS_COUNT = 2105;
export const MABM_HEADER_BYTES = 64;
export const MABM_EXPECTED_BYTES = 221508;
export const BUBBLE_UNET_TAP_SIGMA_NEAR = 14.0;
export const BUBBLE_UNET_TAP_SIGMA_FAR = 56.0;
export const BUBBLE_UNET_TAP_WEIGHT_NEAR = 0.28;
export const BUBBLE_UNET_TAP_WEIGHT_FAR = 0.42;
export const BUBBLE_UNET_TAP_WEIGHT_CAV = 0.30;
export const BUBBLE_UNET_CAV_PULL_ALPHA = 0.45;
export const BUBBLE_UNET_CAV_WHITE_LUMA_MIN = 192;
export const BUBBLE_UNET_BOT_DILATION_1 = 2;
export const BUBBLE_UNET_BOT_DILATION_2 = 4;
export const ACTIVATION_CLAMP_LIMIT = 80.0;

/** Clamped SiLU (`[-80, 80]`) matching Python/C++17 numerical stability (`Rev44-P2-5`). */
export function siluClamped(v: number): number {
    if (!Number.isFinite(v)) return Number.NaN;
    const c =
        v < -ACTIVATION_CLAMP_LIMIT
            ? -ACTIVATION_CLAMP_LIMIT
            : v > ACTIVATION_CLAMP_LIMIT
              ? ACTIVATION_CLAMP_LIMIT
              : v;
    return c / (1 + Math.exp(-c));
}

/** Clamped Sigmoid (`[-80, 80]`) matching Python/C++17 numerical stability (`Rev44-P2-5`). */
export function sigmoidClamped(v: number): number {
    if (!Number.isFinite(v)) return Number.NaN;
    const c =
        v < -ACTIVATION_CLAMP_LIMIT
            ? -ACTIVATION_CLAMP_LIMIT
            : v > ACTIVATION_CLAMP_LIMIT
              ? ACTIVATION_CLAMP_LIMIT
              : v;
    return 1 / (1 + Math.exp(-c));
}

/** Returns true iff every entry in the float buffer is finite (neither NaN nor +/-Infinity). */
export function hasOnlyFiniteValues(buf: Float32Array): boolean {
    for (let i = 0; i < buf.length; i += 1) {
        if (!Number.isFinite(buf[i])) return false;
    }
    return true;
}

export interface MabmHeader {
    version: number;
    arch: number;
    inputSize: number;
    weightCount: number;
    biasCount: number;
    crc32: number;
}

export interface MabmModel {
    header: MabmHeader;
    weights: Float32Array;
    biases: Float32Array;
}

const CRC32_TABLE: Uint32Array = (() => {
    const table = new Uint32Array(256);
    for (let i = 0; i < 256; i += 1) {
        let c = i;
        for (let k = 0; k < 8; k += 1) {
            c = (c & 1) !== 0 ? (0xedb88320 ^ (c >>> 1)) : (c >>> 1);
        }
        table[i] = c >>> 0;
    }
    return table;
})();

/** Standard IEEE 802.3 CRC32 (matches Python `zlib.crc32(data) & 0xFFFFFFFF`). */
export function computeCrc32(bytes: Uint8Array): number {
    let crc = 0xffffffff;
    for (let i = 0; i < bytes.length; i += 1) {
        crc = CRC32_TABLE[(crc ^ bytes[i]) & 0xff] ^ (crc >>> 8);
    }
    return (crc ^ 0xffffffff) >>> 0;
}

/**
 * Software IEEE-754 binary16 -> float32 unpacker, bit-identical to C++17
 * `unpackFp16` and NumPy `u16.view(np.float16).astype(np.float32)`.
 */
export function unpackFp16ToFloat32(bits: number): number {
    const sign = (bits & 0x8000) !== 0 ? -1 : 1;
    const exp = (bits >>> 10) & 0x1f;
    const frac = bits & 0x03ff;
    if (exp === 0) {
        if (frac === 0) return sign < 0 ? -0 : 0;
        return sign * frac * (2 ** -24);
    }
    if (exp === 31) {
        return frac === 0 ? sign * Infinity : Number.NaN;
    }
    return sign * (2 ** (exp - 15)) * (1 + frac / 1024);
}

function toUint8View(input: ArrayBuffer | Uint8Array | null | undefined): Uint8Array | null {
    if (!input) return null;
    if (input instanceof Uint8Array) return input;
    if (input instanceof ArrayBuffer) return new Uint8Array(input);
    return null;
}

/**
 * Validates `.mabm` v2 binary header, exact 221,508-byte length, payload
 * IEEE CRC32, and finite weight/bias invariant (`Rev44-P2-5`).
 * Never throws on malformed or truncated data.
 */
export function validateMabmBuffer(input: ArrayBuffer | Uint8Array | null | undefined): MabmHeader | null {
    const bytes = toUint8View(input);
    if (!bytes || bytes.byteLength !== MABM_EXPECTED_BYTES) return null;
    if (
        bytes[0] !== 0x4d || // 'M'
        bytes[1] !== 0x41 || // 'A'
        bytes[2] !== 0x42 || // 'B'
        bytes[3] !== 0x4d    // 'M'
    ) {
        return null;
    }
    const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
    const version = view.getUint32(4, true);
    const arch = view.getUint32(8, true);
    const inputSize = view.getUint32(12, true);
    const weightCount = view.getUint32(16, true);
    const biasCount = view.getUint32(20, true);
    const crc32 = view.getUint32(24, true);
    if (
        version !== MABM_VERSION ||
        arch !== MABM_ARCH ||
        inputSize !== MABM_INPUT_SIZE ||
        weightCount !== MABM_WEIGHT_COUNT ||
        biasCount !== MABM_BIAS_COUNT
    ) {
        return null;
    }
    const payload = bytes.subarray(MABM_HEADER_BYTES);
    const expectedPayloadBytes = weightCount * 2 + biasCount * 4;
    if (payload.byteLength !== expectedPayloadBytes) return null;
    const actualCrc = computeCrc32(payload);
    if (actualCrc !== crc32) return null;

    // Rev44-P2-5: Reject any NaN / +/-Infinity FP16 weight or FP32 bias even if CRC matches.
    let offset = MABM_HEADER_BYTES;
    for (let i = 0; i < weightCount; i += 1, offset += 2) {
        if ((view.getUint16(offset, true) & 0x7c00) === 0x7c00) {
            return null;
        }
    }
    for (let i = 0; i < biasCount; i += 1, offset += 4) {
        if (!Number.isFinite(view.getFloat32(offset, true))) {
            return null;
        }
    }
    return { version, arch, inputSize, weightCount, biasCount, crc32 };
}

/**
 * Parses and unpacks a `.mabm` v2 model once into Float32Arrays.
 * Rejects any non-finite (`NaN`/`Infinity`) decoded weight or bias (`Rev44-P2-5`).
 * Returns `null` safely on any validation or corruption error.
 */
export function parseMabmModel(input: ArrayBuffer | Uint8Array | null | undefined): MabmModel | null {
    try {
        const bytes = toUint8View(input);
        const header = validateMabmBuffer(bytes);
        if (!bytes || !header) return null;
        const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
        const weights = new Float32Array(header.weightCount);
        let offset = MABM_HEADER_BYTES;
        for (let i = 0; i < header.weightCount; i += 1, offset += 2) {
            const w = unpackFp16ToFloat32(view.getUint16(offset, true));
            if (!Number.isFinite(w)) return null;
            weights[i] = w;
        }
        const biases = new Float32Array(header.biasCount);
        for (let i = 0; i < header.biasCount; i += 1, offset += 4) {
            const b = view.getFloat32(offset, true);
            if (!Number.isFinite(b)) return null;
            biases[i] = b;
        }
        return { header, weights, biases };
    } catch {
        return null;
    }
}

export const parseMabmBuffer = parseMabmModel;

/**
 * Builds the 4-channel CHW input tensor `[4, 256, 256]` from a 256x256 RGBA buffer
 * and a tap coordinate `(tapX256, tapY256)` in `[0, 255]`, bit-aligned (0 LSB) with
 * Python (`compute_hybrid_cavity_tap_map_256`) and C++17 (`bubbleBuildMicroUNetInputRgba256`)
 * for BubbleMicroUNet v2.2:
 *
 *  1. Semi-transparent RGBA pixels (`alpha < 255`) are composited onto white paper
 *     `(255, 255, 255)` as integer RGB (`0..255`, inverted via `255 - c` if `invertLuma`),
 *     writing `chR/chG/chB = Math.fround(c * Math.fround(1 / 255))`.
 *  2. Integer BT.709-like luma `(54 * r + 183 * g + 19 * b + 128) >> 8`, `white = luma >= 192`.
 *  3. 1px 4-neighbor pre-erosion on interior `[1..254]` -> `whiteCore` (border ring preserves
 *     `white[]`), sealing 45-degree antialiased black borders against inter-bubble leakage.
 *  4. Seed at `clamp(floor(fround(tap) + 0.5), 0, 255)` or strictly nearest `whiteCore === 1`
 *     in `[-12..+12]` (row-major tie-break), then 4-connected BFS on `whiteCore`.
 *  5. Valid cavity iff `found && 48 <= areaCore <= 44000 && !spansLR && !spansTB`:
 *     pulls far-kernel center `0.55 * tap + 0.45 * mean` and builds separable 5x5 dilation `cavHint`.
 *  6. Channel 3: `0.28 * exp(-d2Tap / 392) + 0.42 * exp(-d2Eff / 6272) + (cavHint ? 0.30 : 0)`.
 */
export function buildMicroUnetInputRgba256(
    rgba256: Uint8ClampedArray | Uint8Array,
    tapX256: number,
    tapY256: number,
    invertLuma = false,
): Float32Array {
    const size = MABM_INPUT_SIZE;
    const hw = size * size;
    const out = new Float32Array(4 * hw);
    const inv255 = Math.fround(1 / 255);
    const planeR = 0;
    const planeG = hw;
    const planeB = 2 * hw;
    const planeT = 3 * hw;

    const txF = Math.fround(Number.isFinite(tapX256) ? tapX256 : 128.0);
    const tyF = Math.fround(Number.isFinite(tapY256) ? tapY256 : 128.0);

    // Step 1 & 2: Composite onto white paper -> integer RGB (0..255), write chR/G/B, compute white mask.
    const white = new Uint8Array(hw);
    for (let idx = 0; idx < hw; idx += 1) {
        const p = idx * 4;
        const a = rgba256[p + 3] ?? 255;
        let r = 255;
        let g = 255;
        let b = 255;
        if (a === 255) {
            r = rgba256[p];
            g = rgba256[p + 1];
            b = rgba256[p + 2];
        } else if (a > 0) {
            const invA = 255 - a;
            r = Math.round((rgba256[p] * a + 255 * invA) / 255);
            g = Math.round((rgba256[p + 1] * a + 255 * invA) / 255);
            b = Math.round((rgba256[p + 2] * a + 255 * invA) / 255);
            if (r > 255) r = 255;
            if (g > 255) g = 255;
            if (b > 255) b = 255;
        }
        if (invertLuma) {
            r = 255 - r;
            g = 255 - g;
            b = 255 - b;
        }
        out[planeR + idx] = Math.fround(r * inv255);
        out[planeG + idx] = Math.fround(g * inv255);
        out[planeB + idx] = Math.fround(b * inv255);
        const luma = (54 * r + 183 * g + 19 * b + 128) >> 8;
        white[idx] = luma >= BUBBLE_UNET_CAV_WHITE_LUMA_MIN ? 1 : 0;
    }

    // Step 3: 1px 4-neighbor pre-erosion on interior [1..254] (border ring preserves white[]).
    const whiteCore = new Uint8Array(hw);
    whiteCore.set(white);
    for (let y = 1; y < size - 1; y += 1) {
        const row = y * size;
        for (let x = 1; x < size - 1; x += 1) {
            const idx = row + x;
            whiteCore[idx] =
                white[idx] && white[idx - 1] && white[idx + 1] && white[idx - size] && white[idx + size]
                    ? 1
                    : 0;
        }
    }

    // Step 4: Seed lookup (floor(fround(tap) + 0.5) or strictly nearest whiteCore in [-12..+12], row-major tie-break).
    const itxRaw = Math.floor(txF + 0.5);
    const ityRaw = Math.floor(tyF + 0.5);
    const itx = itxRaw < 0 ? 0 : itxRaw > 255 ? 255 : itxRaw;
    const ity = ityRaw < 0 ? 0 : ityRaw > 255 ? 255 : ityRaw;

    let found = false;
    let sx = itx;
    let sy = ity;
    if (whiteCore[ity * size + itx] === 1) {
        found = true;
    } else {
        const y0s = ity > 12 ? ity - 12 : 0;
        const y1s = ity + 12 < size ? ity + 12 : size - 1;
        const x0s = itx > 12 ? itx - 12 : 0;
        const x1s = itx + 12 < size ? itx + 12 : size - 1;
        let bestD2 = 0x7fffffff;
        for (let py = y0s; py <= y1s; py += 1) {
            const dy = py - ity;
            const dy2 = dy * dy;
            const row = py * size;
            for (let px = x0s; px <= x1s; px += 1) {
                if (whiteCore[row + px] !== 1) continue;
                const dx = px - itx;
                const d2 = dx * dx + dy2;
                if (d2 < bestD2) {
                    bestD2 = d2;
                    sx = px;
                    sy = py;
                    found = true;
                }
            }
        }
    }

    // Step 4b & 5: 4-connected BFS on whiteCore with break-leak & dark-bubble guards + 5x5 dilation cavHint.
    let cxEff = txF;
    let cyEff = tyF;
    let cavHint: Uint8Array | null = null;

    if (found) {
        const compCore = new Uint8Array(hw);
        const queue = new Int32Array(hw);
        let head = 0;
        let tail = 0;
        const seedIdx = sy * size + sx;
        compCore[seedIdx] = 1;
        queue[tail++] = seedIdx;

        let areaCore = 0;
        let minX = sx;
        let maxX = sx;
        let minY = sy;
        let maxY = sy;
        let sumX = 0;
        let sumY = 0;

        while (head < tail) {
            const idx = queue[head++];
            const x = idx & 255;
            const y = idx >> 8;
            areaCore += 1;
            sumX += x;
            sumY += y;
            if (x < minX) minX = x;
            if (x > maxX) maxX = x;
            if (y < minY) minY = y;
            if (y > maxY) maxY = y;

            if (x > 0 && whiteCore[idx - 1] === 1 && compCore[idx - 1] === 0) {
                compCore[idx - 1] = 1;
                queue[tail++] = idx - 1;
            }
            if (x < 255 && whiteCore[idx + 1] === 1 && compCore[idx + 1] === 0) {
                compCore[idx + 1] = 1;
                queue[tail++] = idx + 1;
            }
            if (y > 0 && whiteCore[idx - size] === 1 && compCore[idx - size] === 0) {
                compCore[idx - size] = 1;
                queue[tail++] = idx - size;
            }
            if (y < 255 && whiteCore[idx + size] === 1 && compCore[idx + size] === 0) {
                compCore[idx + size] = 1;
                queue[tail++] = idx + size;
            }
        }

        const spansLR = minX <= 1 && maxX >= 254;
        const spansTB = minY <= 1 && maxY >= 254;
        if (areaCore >= 48 && areaCore <= 44000 && !spansLR && !spansTB) {
            const meanX = Math.fround(sumX / areaCore);
            const meanY = Math.fround(sumY / areaCore);
            const wTap = Math.fround(1.0 - BUBBLE_UNET_CAV_PULL_ALPHA);
            const wMean = Math.fround(BUBBLE_UNET_CAV_PULL_ALPHA);
            cxEff = Math.fround(Math.fround(wTap * txF) + Math.fround(wMean * meanX));
            cyEff = Math.fround(Math.fround(wTap * tyF) + Math.fround(wMean * meanY));

            // Separable 5x5 square dilation (radius=2): 1D horizontal 5-pt OR -> 1D vertical 5-pt OR.
            const dilH = new Uint8Array(hw);
            for (let y = 0; y < size; y += 1) {
                const row = y * size;
                for (let x = 0; x < size; x += 1) {
                    const x0 = x > 2 ? x - 2 : 0;
                    const x1 = x + 2 < size ? x + 2 : size - 1;
                    let hit = 0;
                    for (let xx = x0; xx <= x1; xx += 1) {
                        if (compCore[row + xx] !== 0) {
                            hit = 1;
                            break;
                        }
                    }
                    dilH[row + x] = hit;
                }
            }
            cavHint = new Uint8Array(hw);
            for (let y = 0; y < size; y += 1) {
                const y0 = y > 2 ? y - 2 : 0;
                const y1 = y + 2 < size ? y + 2 : size - 1;
                const dstRow = y * size;
                for (let x = 0; x < size; x += 1) {
                    let hit = 0;
                    for (let yy = y0; yy <= y1; yy += 1) {
                        if (dilH[yy * size + x] !== 0) {
                            hit = 1;
                            break;
                        }
                    }
                    cavHint[dstRow + x] = hit;
                }
            }
        }
    }

    // Step 6: Synthesize float32 Channel-4 hybrid cavity-aware tap prior.
    const twoNearSq = Math.fround(2.0 * BUBBLE_UNET_TAP_SIGMA_NEAR * BUBBLE_UNET_TAP_SIGMA_NEAR); // 392.0
    const twoFarSq = Math.fround(2.0 * BUBBLE_UNET_TAP_SIGMA_FAR * BUBBLE_UNET_TAP_SIGMA_FAR); // 6272.0
    const wNear = Math.fround(BUBBLE_UNET_TAP_WEIGHT_NEAR); // 0.28
    const wFar = Math.fround(BUBBLE_UNET_TAP_WEIGHT_FAR); // 0.42
    const wCav = Math.fround(BUBBLE_UNET_TAP_WEIGHT_CAV); // 0.30

    for (let y = 0; y < size; y += 1) {
        const dyTap = Math.fround(y - tyF);
        const dyTap2 = Math.fround(dyTap * dyTap);
        const dyEff = Math.fround(y - cyEff);
        const dyEff2 = Math.fround(dyEff * dyEff);
        const row = y * size;
        for (let x = 0; x < size; x += 1) {
            const idx = row + x;
            const dxTap = Math.fround(x - txF);
            const d2Tap = Math.fround(Math.fround(dxTap * dxTap) + dyTap2);
            const dxEff = Math.fround(x - cxEff);
            const d2Eff = Math.fround(Math.fround(dxEff * dxEff) + dyEff2);
            const gNear = Math.fround(Math.exp(Math.fround(-d2Tap / twoNearSq)));
            const gFar = Math.fround(Math.exp(Math.fround(-d2Eff / twoFarSq)));
            let val = Math.fround(Math.fround(wNear * gNear) + Math.fround(wFar * gFar));
            if (cavHint !== null && cavHint[idx] !== 0) {
                val = Math.fround(val + wCav);
            }
            out[planeT + idx] = val;
        }
    }
    return out;
}

/** Backwards-compatible alias for `buildMicroUnetInputRgba256`. */
export const buildBubbleUnetInputFromRgba = buildMicroUnetInputRgba256;

/**
 * Exact 2x bilinear upsampling locked by Redline #3:
 *   `src = clamp((dst + 0.5) * 0.5 - 0.5, 0, H - 1)`
 */
export function bilinearUpsample2x(
    src: Float32Array,
    channels: number,
    height: number,
    width: number,
    dst?: Float32Array,
    dstOffset = 0,
): Float32Array {
    const oh = height * 2;
    const ow = width * 2;
    const out = dst ?? new Float32Array(channels * oh * ow);
    const y0Arr = new Int32Array(oh);
    const y1Arr = new Int32Array(oh);
    const wyArr = new Float32Array(oh);
    const x0Arr = new Int32Array(ow);
    const x1Arr = new Int32Array(ow);
    const wxArr = new Float32Array(ow);

    const maxY = height - 1;
    const maxX = width - 1;
    for (let dy = 0; dy < oh; dy += 1) {
        let sy = (dy + 0.5) * 0.5 - 0.5;
        if (sy < 0) sy = 0;
        else if (sy > maxY) sy = maxY;
        const y0 = Math.floor(sy);
        y0Arr[dy] = y0;
        y1Arr[dy] = y0 + 1 <= maxY ? y0 + 1 : maxY;
        wyArr[dy] = sy - y0;
    }
    for (let dx = 0; dx < ow; dx += 1) {
        let sx = (dx + 0.5) * 0.5 - 0.5;
        if (sx < 0) sx = 0;
        else if (sx > maxX) sx = maxX;
        const x0 = Math.floor(sx);
        x0Arr[dx] = x0;
        x1Arr[dx] = x0 + 1 <= maxX ? x0 + 1 : maxX;
        wxArr[dx] = sx - x0;
    }

    const inHW = height * width;
    const outHW = oh * ow;
    for (let c = 0; c < channels; c += 1) {
        const srcBase = c * inHW;
        const outBase = dstOffset + c * outHW;
        for (let dy = 0; dy < oh; dy += 1) {
            const row0 = srcBase + y0Arr[dy] * width;
            const row1 = srcBase + y1Arr[dy] * width;
            const wy = wyArr[dy];
            const oneMinusWy = 1 - wy;
            const outRow = outBase + dy * ow;
            for (let dx = 0; dx < ow; dx += 1) {
                const x0 = x0Arr[dx];
                const x1 = x1Arr[dx];
                const wx = wxArr[dx];
                const oneMinusWx = 1 - wx;
                const top = src[row0 + x0] * oneMinusWx + src[row0 + x1] * wx;
                const bot = src[row1 + x0] * oneMinusWx + src[row1 + x1] * wx;
                out[outRow + dx] = top * oneMinusWy + bot * wy;
            }
        }
    }
    return out;
}

function conv3x3Silu(
    src: Float32Array,
    inC: number,
    outC: number,
    inH: number,
    inW: number,
    stride: number,
    weights: Float32Array,
    wOff: number,
    biases: Float32Array,
    bOff: number,
): Float32Array {
    const outH = Math.floor((inH + 2 - 3) / stride) + 1;
    const outW = Math.floor((inW + 2 - 3) / stride) + 1;
    const inHW = inH * inW;
    const outHW = outH * outW;
    const out = new Float32Array(outC * outHW);

    for (let oc = 0; oc < outC; oc += 1) {
        const outBase = oc * outHW;
        out.fill(biases[bOff + oc], outBase, outBase + outHW);
        for (let ic = 0; ic < inC; ic += 1) {
            const kBase = wOff + (oc * inC + ic) * 9;
            const k0 = weights[kBase];
            const k1 = weights[kBase + 1];
            const k2 = weights[kBase + 2];
            const k3 = weights[kBase + 3];
            const k4 = weights[kBase + 4];
            const k5 = weights[kBase + 5];
            const k6 = weights[kBase + 6];
            const k7 = weights[kBase + 7];
            const k8 = weights[kBase + 8];
            const srcBase = ic * inHW;

            for (let oy = 0; oy < outH; oy += 1) {
                const iy = oy * stride;
                const outRow = outBase + oy * outW;
                const hasTop = iy > 0;
                const hasBot = iy + 1 < inH;
                const rTop = srcBase + (iy - 1) * inW;
                const rMid = srcBase + iy * inW;
                const rBot = srcBase + (iy + 1) * inW;

                if (hasTop && hasBot) {
                    // Left border ox = 0
                    {
                        const ix = 0;
                        let s = src[rTop + ix] * k1 + src[rMid + ix] * k4 + src[rBot + ix] * k7;
                        if (ix + 1 < inW) {
                            s += src[rTop + ix + 1] * k2 + src[rMid + ix + 1] * k5 + src[rBot + ix + 1] * k8;
                        }
                        out[outRow] += s;
                    }
                    // Interior columns
                    const oxEnd = Math.min(outW, Math.floor((inW - 2) / stride) + 1);
                    for (let ox = 1; ox < oxEnd; ox += 1) {
                        const ix = ox * stride;
                        out[outRow + ox] +=
                            src[rTop + ix - 1] * k0 + src[rTop + ix] * k1 + src[rTop + ix + 1] * k2 +
                            src[rMid + ix - 1] * k3 + src[rMid + ix] * k4 + src[rMid + ix + 1] * k5 +
                            src[rBot + ix - 1] * k6 + src[rBot + ix] * k7 + src[rBot + ix + 1] * k8;
                    }
                    // Right border
                    for (let ox = Math.max(1, oxEnd); ox < outW; ox += 1) {
                        const ix = ox * stride;
                        let s = 0;
                        if (ix - 1 >= 0) {
                            s += src[rTop + ix - 1] * k0 + src[rMid + ix - 1] * k3 + src[rBot + ix - 1] * k6;
                        }
                        if (ix < inW) {
                            s += src[rTop + ix] * k1 + src[rMid + ix] * k4 + src[rBot + ix] * k7;
                        }
                        if (ix + 1 < inW) {
                            s += src[rTop + ix + 1] * k2 + src[rMid + ix + 1] * k5 + src[rBot + ix + 1] * k8;
                        }
                        out[outRow + ox] += s;
                    }
                } else {
                    for (let ox = 0; ox < outW; ox += 1) {
                        const ix = ox * stride;
                        let s = 0;
                        if (hasTop) {
                            if (ix > 0) s += src[rTop + ix - 1] * k0;
                            if (ix < inW) s += src[rTop + ix] * k1;
                            if (ix + 1 < inW) s += src[rTop + ix + 1] * k2;
                        }
                        if (ix > 0) s += src[rMid + ix - 1] * k3;
                        if (ix < inW) s += src[rMid + ix] * k4;
                        if (ix + 1 < inW) s += src[rMid + ix + 1] * k5;
                        if (hasBot) {
                            if (ix > 0) s += src[rBot + ix - 1] * k6;
                            if (ix < inW) s += src[rBot + ix] * k7;
                            if (ix + 1 < inW) s += src[rBot + ix + 1] * k8;
                        }
                        out[outRow + ox] += s;
                    }
                }
            }
        }
        for (let i = 0; i < outHW; i += 1) {
            out[outBase + i] = siluClamped(out[outBase + i]);
        }
    }
    return out;
}

function dwConv3x3Silu(
    src: Float32Array,
    channels: number,
    inH: number,
    inW: number,
    stride: number,
    dilation: number,
    weights: Float32Array,
    wOff: number,
    biases: Float32Array,
    bOff: number,
): Float32Array {
    const pad = dilation;
    const kSpan = 2 * dilation + 1;
    const outH = Math.floor((inH + 2 * pad - kSpan) / stride) + 1;
    const outW = Math.floor((inW + 2 * pad - kSpan) / stride) + 1;
    const inHW = inH * inW;
    const outHW = outH * outW;
    const out = new Float32Array(channels * outHW);

    if (dilation === 1) {
        const oxEnd = Math.min(outW, Math.floor((inW - 2) / stride) + 1);
        for (let c = 0; c < channels; c += 1) {
            const kBase = wOff + c * 9;
            const k0 = weights[kBase];
            const k1 = weights[kBase + 1];
            const k2 = weights[kBase + 2];
            const k3 = weights[kBase + 3];
            const k4 = weights[kBase + 4];
            const k5 = weights[kBase + 5];
            const k6 = weights[kBase + 6];
            const k7 = weights[kBase + 7];
            const k8 = weights[kBase + 8];
            const bias = biases[bOff + c];
            const srcBase = c * inHW;
            const outBase = c * outHW;

            for (let oy = 0; oy < outH; oy += 1) {
                const iy = oy * stride;
                const outRow = outBase + oy * outW;
                const hasTop = iy > 0;
                const hasBot = iy + 1 < inH;
                const rTop = srcBase + (iy - 1) * inW;
                const rMid = srcBase + iy * inW;
                const rBot = srcBase + (iy + 1) * inW;

                if (hasTop && hasBot) {
                    {
                        let s = bias + src[rTop] * k1 + src[rMid] * k4 + src[rBot] * k7;
                        if (inW > 1) {
                            s += src[rTop + 1] * k2 + src[rMid + 1] * k5 + src[rBot + 1] * k8;
                        }
                        out[outRow] = siluClamped(s);
                    }
                    for (let ox = 1; ox < oxEnd; ox += 1) {
                        const ix = ox * stride;
                        const s =
                            bias +
                            src[rTop + ix - 1] * k0 + src[rTop + ix] * k1 + src[rTop + ix + 1] * k2 +
                            src[rMid + ix - 1] * k3 + src[rMid + ix] * k4 + src[rMid + ix + 1] * k5 +
                            src[rBot + ix - 1] * k6 + src[rBot + ix] * k7 + src[rBot + ix + 1] * k8;
                        out[outRow + ox] = siluClamped(s);
                    }
                    for (let ox = Math.max(1, oxEnd); ox < outW; ox += 1) {
                        const ix = ox * stride;
                        let s = bias;
                        if (ix - 1 >= 0) {
                            s += src[rTop + ix - 1] * k0 + src[rMid + ix - 1] * k3 + src[rBot + ix - 1] * k6;
                        }
                        if (ix < inW) {
                            s += src[rTop + ix] * k1 + src[rMid + ix] * k4 + src[rBot + ix] * k7;
                        }
                        if (ix + 1 < inW) {
                            s += src[rTop + ix + 1] * k2 + src[rMid + ix + 1] * k5 + src[rBot + ix + 1] * k8;
                        }
                        out[outRow + ox] = siluClamped(s);
                    }
                } else {
                    for (let ox = 0; ox < outW; ox += 1) {
                        const ix = ox * stride;
                        let s = bias;
                        if (hasTop) {
                            if (ix > 0) s += src[rTop + ix - 1] * k0;
                            if (ix < inW) s += src[rTop + ix] * k1;
                            if (ix + 1 < inW) s += src[rTop + ix + 1] * k2;
                        }
                        if (ix > 0) s += src[rMid + ix - 1] * k3;
                        if (ix < inW) s += src[rMid + ix] * k4;
                        if (ix + 1 < inW) s += src[rMid + ix + 1] * k5;
                        if (hasBot) {
                            if (ix > 0) s += src[rBot + ix - 1] * k6;
                            if (ix < inW) s += src[rBot + ix] * k7;
                            if (ix + 1 < inW) s += src[rBot + ix + 1] * k8;
                        }
                        out[outRow + ox] = siluClamped(s);
                    }
                }
            }
        }
        return out;
    }

    // Dilated depthwise 3x3 (padding = dilation, out-of-bounds zero-padded).
    for (let c = 0; c < channels; c += 1) {
        const kBase = wOff + c * 9;
        const k0 = weights[kBase];
        const k1 = weights[kBase + 1];
        const k2 = weights[kBase + 2];
        const k3 = weights[kBase + 3];
        const k4 = weights[kBase + 4];
        const k5 = weights[kBase + 5];
        const k6 = weights[kBase + 6];
        const k7 = weights[kBase + 7];
        const k8 = weights[kBase + 8];
        const bias = biases[bOff + c];
        const srcBase = c * inHW;
        const outBase = c * outHW;

        for (let oy = 0; oy < outH; oy += 1) {
            const iy = oy * stride;
            const yTop = iy - dilation;
            const yBot = iy + dilation;
            const hasTop = yTop >= 0 && yTop < inH;
            const hasBot = yBot >= 0 && yBot < inH;
            const rTop = srcBase + yTop * inW;
            const rMid = srcBase + iy * inW;
            const rBot = srcBase + yBot * inW;
            const outRow = outBase + oy * outW;

            for (let ox = 0; ox < outW; ox += 1) {
                const ix = ox * stride;
                const xL = ix - dilation;
                const xR = ix + dilation;
                const hasL = xL >= 0 && xL < inW;
                const hasR = xR >= 0 && xR < inW;
                let s = bias;
                if (hasTop) {
                    if (hasL) s += src[rTop + xL] * k0;
                    s += src[rTop + ix] * k1;
                    if (hasR) s += src[rTop + xR] * k2;
                }
                if (hasL) s += src[rMid + xL] * k3;
                s += src[rMid + ix] * k4;
                if (hasR) s += src[rMid + xR] * k5;
                if (hasBot) {
                    if (hasL) s += src[rBot + xL] * k6;
                    s += src[rBot + ix] * k7;
                    if (hasR) s += src[rBot + xR] * k8;
                }
                out[outRow + ox] = siluClamped(s);
            }
        }
    }
    return out;
}

function pwConv1x1(
    src: Float32Array,
    inC: number,
    outC: number,
    h: number,
    w: number,
    weights: Float32Array,
    wOff: number,
    biases: Float32Array,
    bOff: number,
    act: 'silu' | 'sigmoid' | 'none',
    residualAdd?: Float32Array,
): Float32Array {
    const hw = h * w;
    const out = new Float32Array(outC * hw);

    for (let oc = 0; oc < outC; oc += 1) {
        const outBase = oc * hw;
        out.fill(biases[bOff + oc], outBase, outBase + hw);
        const wRow = wOff + oc * inC;

        let ic = 0;
        for (; ic + 3 < inC; ic += 4) {
            const w0 = weights[wRow + ic];
            const w1 = weights[wRow + ic + 1];
            const w2 = weights[wRow + ic + 2];
            const w3 = weights[wRow + ic + 3];
            const b0 = ic * hw;
            const b1 = b0 + hw;
            const b2 = b1 + hw;
            const b3 = b2 + hw;
            for (let i = 0; i < hw; i += 1) {
                out[outBase + i] +=
                    src[b0 + i] * w0 +
                    src[b1 + i] * w1 +
                    src[b2 + i] * w2 +
                    src[b3 + i] * w3;
            }
        }
        for (; ic < inC; ic += 1) {
            const w0 = weights[wRow + ic];
            const b0 = ic * hw;
            for (let i = 0; i < hw; i += 1) {
                out[outBase + i] += src[b0 + i] * w0;
            }
        }

        if (residualAdd) {
            if (act === 'silu') {
                for (let i = 0; i < hw; i += 1) {
                    const idx = outBase + i;
                    out[idx] = siluClamped(residualAdd[idx] + out[idx]);
                }
            } else {
                for (let i = 0; i < hw; i += 1) {
                    const idx = outBase + i;
                    out[idx] = residualAdd[idx] + out[idx];
                }
            }
        } else if (act === 'silu') {
            for (let i = 0; i < hw; i += 1) {
                out[outBase + i] = siluClamped(out[outBase + i]);
            }
        } else if (act === 'sigmoid') {
            for (let i = 0; i < hw; i += 1) {
                out[outBase + i] = sigmoidClamped(out[outBase + i]);
            }
        }
    }
    return out;
}

function concatUpAndSkip(
    upSrc: Float32Array,
    upC: number,
    upH: number,
    upW: number,
    skip: Float32Array,
    skipC: number,
): Float32Array {
    const outH = upH * 2;
    const outW = upW * 2;
    const outHW = outH * outW;
    const combined = new Float32Array((upC + skipC) * outHW);
    bilinearUpsample2x(upSrc, upC, upH, upW, combined, 0);
    combined.set(skip, upC * outHW);
    return combined;
}

function concatUpAndTwoSkips(
    upSrc: Float32Array,
    upC: number,
    upH: number,
    upW: number,
    skipA: Float32Array,
    skipAC: number,
    skipB: Float32Array,
    skipBC: number,
): Float32Array {
    const outH = upH * 2;
    const outW = upW * 2;
    const outHW = outH * outW;
    const combined = new Float32Array((upC + skipAC + skipBC) * outHW);
    bilinearUpsample2x(upSrc, upC, upH, upW, combined, 0);
    combined.set(skipA, upC * outHW);
    combined.set(skipB, (upC + skipAC) * outHW);
    return combined;
}

/**
 * Runs the exact 10-stage / 33-conv BubbleMicroUNet v2 forward pass from
 * disk-unpacked `.mabm` v2 weights and biases (bit-exact with Python
 * `run_mabm_v2_disk_reference_forward` and C++17).
 *
 * Input: planar Float32Array `[4, 256, 256]` in `[0, 1]`.
 * Output: Float32Array `[256 * 256]` sigmoid probabilities in `[0, 1]`.
 */
export function runBubbleMicroUnetForward(
    model: MabmModel,
    input4x256x256: Float32Array,
): Float32Array {
    const { weights, biases } = model;
    let wi = 0;
    let bi = 0;

    const dsConv = (
        x: Float32Array,
        inC: number,
        outC: number,
        h: number,
        w: number,
        stride: number,
    ): Float32Array => {
        const dwWOff = wi;
        const dwBOff = bi;
        wi += inC * 9;
        bi += inC;
        const y = dwConv3x3Silu(x, inC, h, w, stride, 1, weights, dwWOff, biases, dwBOff);

        const outH = stride === 2 ? Math.floor((h + 2 - 3) / 2) + 1 : h;
        const outW = stride === 2 ? Math.floor((w + 2 - 3) / 2) + 1 : w;
        const pwWOff = wi;
        const pwBOff = bi;
        wi += outC * inC;
        bi += outC;
        return pwConv1x1(y, inC, outC, outH, outW, weights, pwWOff, biases, pwBOff, 'silu');
    };

    const dsRes = (
        x: Float32Array,
        ch: number,
        h: number,
        w: number,
        dilation = 1,
    ): Float32Array => {
        const dwWOff = wi;
        const dwBOff = bi;
        wi += ch * 9;
        bi += ch;
        const y = dwConv3x3Silu(x, ch, h, w, 1, dilation, weights, dwWOff, biases, dwBOff);

        const pwWOff = wi;
        const pwBOff = bi;
        wi += ch * ch;
        bi += ch;
        // Exact residual activation order: SiLU(x + PWConv1x1_Linear(y)).
        return pwConv1x1(y, ch, ch, h, w, weights, pwWOff, biases, pwBOff, 'silu', x);
    };

    // 1. enc0 (256): Conv3x3(4->16, s=1, p=1) + SiLU -> DSResBlock(16, d=1) => s0 (16@256)
    const enc0WOff = wi;
    const enc0BOff = bi;
    wi += 16 * 4 * 9;
    bi += 16;
    const e0 = conv3x3Silu(input4x256x256, 4, 16, 256, 256, 1, weights, enc0WOff, biases, enc0BOff);
    const s0 = dsRes(e0, 16, 256, 256, 1);

    // 2. enc1 (128): DSConv(16->24, s=2) -> DSResBlock(24, d=1) => s1 (24@128)
    const s1 = dsRes(dsConv(s0, 16, 24, 256, 256, 2), 24, 128, 128, 1);

    // 3. enc2 (64): DSConv(24->48, s=2) -> DSResBlock(48, d=1) => s2 (48@64)
    const s2 = dsRes(dsConv(s1, 24, 48, 128, 128, 2), 48, 64, 64, 1);

    // 4. enc3 (32): DSConv(48->96, s=2) -> DSResBlock(96, d=1) => s3 (96@32)
    const s3 = dsRes(dsConv(s2, 48, 96, 64, 64, 2), 96, 32, 32, 1);

    // 5. bot (16): DSConv(96->128, s=2) -> DSResBlock(128, d=2) -> DSResBlock(128, d=4) => b (128@16)
    const d4 = dsConv(s3, 96, 128, 32, 32, 2);
    const b1 = dsRes(d4, 128, 16, 16, BUBBLE_UNET_BOT_DILATION_1);
    const b = dsRes(b1, 128, 16, 16, BUBBLE_UNET_BOT_DILATION_2);

    // 6. dec3 (32): DSConv(cat(up2x(b), s3)[224] -> 96, s=1) => u3 (96@32)
    const u3 = dsConv(concatUpAndSkip(b, 128, 16, 16, s3, 96), 224, 96, 32, 32, 1);

    // 7. dec2 (64): DSConv(cat(up2x(u3), s2)[144] -> 48, s=1) => u2 (48@64)
    const u2 = dsConv(concatUpAndSkip(u3, 96, 32, 32, s2, 48), 144, 48, 64, 64, 1);

    // 8. dec1 (128): DSConv(cat(up2x(u2), s1)[72] -> 24, s=1) => u1 (24@128)
    const u1 = dsConv(concatUpAndSkip(u2, 48, 64, 64, s1, 24), 72, 24, 128, 128, 1);

    // 9. refine256 (256): PWConv1x1(cat(up2x(u1)[24], s0[16], raw_x[4])[44] -> 24) + SiLU
    //    -> DSResBlock(24, d=1) -> DSResBlock(24, d=1) => feat256 (24@256)
    const refineCat = concatUpAndTwoSkips(u1, 24, 128, 128, s0, 16, input4x256x256, 4);
    const refProjWOff = wi;
    const refProjBOff = bi;
    wi += 24 * 44;
    bi += 24;
    const r0 = pwConv1x1(refineCat, 44, 24, 256, 256, weights, refProjWOff, biases, refProjBOff, 'silu');
    const r1 = dsRes(r0, 24, 256, 256, 1);
    const feat256 = dsRes(r1, 24, 256, 256, 1);

    // 10. head (256): Conv1x1(24 -> 1) + Sigmoid => outProb (1@256)
    const headWOff = wi;
    const headBOff = bi;
    wi += 24;
    bi += 1;
    return pwConv1x1(feat256, 24, 1, 256, 256, weights, headWOff, biases, headBOff, 'sigmoid');
}

function separableClampBoxFilter(
    src: Float32Array,
    width: number,
    height: number,
    r: number,
    tmp: Float32Array,
    out: Float32Array,
    rowPrefix: Float64Array,
    colPrefix: Float64Array,
): void {
    const win = 2 * r + 1;
    const inv = Math.fround(1 / win);
    const maxX = width - 1;
    const maxY = height - 1;

    // Horizontal clamp-to-edge box filter
    for (let y = 0; y < height; y += 1) {
        const rowOff = y * width;
        const leftVal = src[rowOff];
        const rightVal = src[rowOff + maxX];
        let acc = 0;
        rowPrefix[0] = 0;
        let idx = 1;
        for (let k = 0; k < r; k += 1) {
            acc += leftVal;
            rowPrefix[idx] = acc;
            idx += 1;
        }
        for (let x = 0; x < width; x += 1) {
            acc += src[rowOff + x];
            rowPrefix[idx] = acc;
            idx += 1;
        }
        for (let k = 0; k < r; k += 1) {
            acc += rightVal;
            rowPrefix[idx] = acc;
            idx += 1;
        }
        for (let x = 0; x < width; x += 1) {
            tmp[rowOff + x] = (rowPrefix[x + win] - rowPrefix[x]) * inv;
        }
    }

    // Vertical clamp-to-edge box filter
    for (let x = 0; x < width; x += 1) {
        const topVal = tmp[x];
        const botVal = tmp[maxY * width + x];
        let acc = 0;
        colPrefix[0] = 0;
        let idx = 1;
        for (let k = 0; k < r; k += 1) {
            acc += topVal;
            colPrefix[idx] = acc;
            idx += 1;
        }
        for (let y = 0; y < height; y += 1) {
            acc += tmp[y * width + x];
            colPrefix[idx] = acc;
            idx += 1;
        }
        for (let k = 0; k < r; k += 1) {
            acc += botVal;
            colPrefix[idx] = acc;
            idx += 1;
        }
        for (let y = 0; y < height; y += 1) {
            out[y * width + x] = (colPrefix[y + win] - colPrefix[y]) * inv;
        }
    }
}

/**
 * Bit-exact Fast Guided Filter snapping upsampled bubble probabilities to
 * high-resolution uncolored manga ink outlines.
 *
 * Matches Python `fast_guided_filter_ref` and C++17 `guidedFilterSnapMaskToNativeCrop`.
 */
export function guidedFilterSnapMaskToNativeCrop(
    guideLuma01: Float32Array,
    upsampledP: Float32Array,
    width: number,
    height: number,
    r = 4,
    eps = 1e-3,
): Uint8Array {
    const n = width * height;
    const out = new Uint8Array(n);
    if (width <= 0 || height <= 0 || guideLuma01.length < n || upsampledP.length < n) {
        return out;
    }

    const safeR = Math.max(1, Math.floor(r));
    const epsF = Math.fround(eps);
    const gg = new Float32Array(n);
    const gp = new Float32Array(n);
    for (let i = 0; i < n; i += 1) {
        const g = guideLuma01[i];
        gg[i] = g * g;
        gp[i] = g * upsampledP[i];
    }

    const tmp = new Float32Array(n);
    const rowPrefix = new Float64Array(width + 2 * safeR + 1);
    const colPrefix = new Float64Array(height + 2 * safeR + 1);

    const corrII = new Float32Array(n);
    const corrIP = new Float32Array(n);
    const meanI = new Float32Array(n);
    const meanP = new Float32Array(n);

    separableClampBoxFilter(gg, width, height, safeR, tmp, corrII, rowPrefix, colPrefix);
    separableClampBoxFilter(gp, width, height, safeR, tmp, corrIP, rowPrefix, colPrefix);
    separableClampBoxFilter(guideLuma01, width, height, safeR, tmp, meanI, rowPrefix, colPrefix);
    separableClampBoxFilter(upsampledP, width, height, safeR, tmp, meanP, rowPrefix, colPrefix);

    // Reuse gg/gp as a/b buffers
    const aBuf = gg;
    const bBuf = gp;
    for (let i = 0; i < n; i += 1) {
        const mi = meanI[i];
        const mp = meanP[i];
        const varI = Math.max(corrII[i] - mi * mi, 0);
        const covIP = corrIP[i] - mi * mp;
        const a = covIP / (varI + epsF);
        aBuf[i] = a;
        bBuf[i] = mp - a * mi;
    }

    // Reuse corrII/corrIP as meanA/meanB
    const meanA = corrII;
    const meanB = corrIP;
    separableClampBoxFilter(aBuf, width, height, safeR, tmp, meanA, rowPrefix, colPrefix);
    separableClampBoxFilter(bBuf, width, height, safeR, tmp, meanB, rowPrefix, colPrefix);

    const shift = Math.fround(0.38);
    const gain = Math.fround(2.4);
    for (let i = 0; i < n; i += 1) {
        let q = meanA[i] * guideLuma01[i] + meanB[i];
        q = (q - shift) * gain;
        if (q < 0) q = 0;
        else if (q > 1) q = 1;
        out[i] = Math.floor(q * 255 + 0.5);
    }
    return out;
}

/**
 * Generates an anti-aliased rounded capsule / squircle mask centered inside
 * the crop with guaranteed transparent outer corners (`alpha === 0`).
 */
export function buildRoundedCapsuleMask(
    width: number,
    height: number,
    centerX?: number,
    centerY?: number,
    rx?: number,
    ry?: number,
): Float32Array {
    const out = new Float32Array(width * height);
    if (width <= 0 || height <= 0) return out;
    const cx = centerX ?? (width - 1) * 0.5;
    const cy = centerY ?? (height - 1) * 0.5;
    const margin = Math.max(4, Math.round(Math.min(width, height) * 0.08));
    const halfW = Math.max(4, rx ?? Math.max(4, width * 0.5 - margin));
    const halfH = Math.max(4, ry ?? Math.max(4, height * 0.5 - margin));
    const cornerR = Math.min(halfW, halfH) * 0.48;
    const innerW = Math.max(0, halfW - cornerR);
    const innerH = Math.max(0, halfH - cornerR);
    const feather = 1.5;

    for (let y = 0; y < height; y += 1) {
        const dy = Math.abs(y - cy) - innerH;
        const qy = dy > 0 ? dy : 0;
        const row = y * width;
        for (let x = 0; x < width; x += 1) {
            const dx = Math.abs(x - cx) - innerW;
            const qx = dx > 0 ? dx : 0;
            const outsideDist = Math.hypot(qx, qy);
            const insideDist = Math.min(Math.max(dx, dy), 0);
            const sdf = outsideDist + insideDist - cornerR;
            if (sdf <= -feather) {
                out[row + x] = 1;
            } else if (sdf >= feather) {
                out[row + x] = 0;
            } else {
                out[row + x] = 0.5 - sdf / (2 * feather);
            }
        }
    }
    // Enforce strict transparent outer corners.
    out[0] = 0;
    out[width - 1] = 0;
    out[(height - 1) * width] = 0;
    out[height * width - 1] = 0;
    return out;
}

/**
 * Upgraded zero-weight classic connected-component + narrow-neck truncation +
 * hole fill + outline absorption mask kernel, with rounded-capsule fallback.
 *
 * Used for 0ms instant fallback when `.mabm` weights have not finished loading,
 * failed integrity checks, or when tapping non-standard frameless regions.
 */
export interface ClassicFallbackValidBounds {
    validX0: number;
    validY0: number;
    validX1: number;
    validY1: number;
}

export function computeClassicBubbleFallbackMask(
    rgba: Uint8ClampedArray | Uint8Array,
    width: number,
    height: number,
    tapX: number,
    tapY: number,
    hintKind?: 'white' | 'dark' | 'local',
    validBounds?: ClassicFallbackValidBounds,
): Float32Array {
    const n = width * height;
    const vx0 = validBounds ? Math.max(0, Math.min(width, Math.floor(validBounds.validX0))) : 0;
    const vy0 = validBounds ? Math.max(0, Math.min(height, Math.floor(validBounds.validY0))) : 0;
    const vx1 = validBounds ? Math.max(vx0, Math.min(width, Math.floor(validBounds.validX1))) : width;
    const vy1 = validBounds ? Math.max(vy0, Math.min(height, Math.floor(validBounds.validY1))) : height;
    const maskOutOfPage = (buf: Float32Array): Float32Array => {
        if (vx0 <= 0 && vy0 <= 0 && vx1 >= width && vy1 >= height) return buf;
        for (let y = 0; y < height; y += 1) {
            const row = y * width;
            if (y < vy0 || y >= vy1) {
                buf.fill(0, row, row + width);
                continue;
            }
            if (vx0 > 0) buf.fill(0, row, row + vx0);
            if (vx1 < width) buf.fill(0, row + vx1, row + width);
        }
        return buf;
    };
    if (width < 4 || height < 4 || rgba.length < n * 4 || vx1 <= vx0 || vy1 <= vy0) {
        return maskOutOfPage(buildRoundedCapsuleMask(Math.max(1, width), Math.max(1, height)));
    }

    const gray = new Uint8Array(n);
    for (let i = 0, p = 0; i < n; i += 1, p += 4) {
        const a = rgba[p + 3] ?? 255;
        let r = rgba[p];
        let g = rgba[p + 1];
        let b = rgba[p + 2];
        if (a < 255) {
            const invA = 255 - a;
            r = (r * a + 255 * invA) / 255;
            g = (g * a + 255 * invA) / 255;
            b = (b * a + 255 * invA) / 255;
        }
        gray[i] = Math.round(0.2126 * r + 0.7152 * g + 0.0722 * b);
    }

    const sxInit = Math.max(vx0, Math.min(vx1 - 1, Math.round(tapX)));
    const syInit = Math.max(vy0, Math.min(vy1 - 1, Math.round(tapY)));

    // Infer dark vs light bubble if hint is absent/local by sampling a 15x15 neighborhood
    // restricted strictly inside physical page bounds.
    let darkBubble = hintKind === 'dark';
    if (hintKind !== 'white' && hintKind !== 'dark') {
        let darkCount = 0;
        let brightCount = 0;
        const rad = 7;
        for (let y = Math.max(vy0, syInit - rad); y <= Math.min(vy1 - 1, syInit + rad); y += 1) {
            const row = y * width;
            for (let x = Math.max(vx0, sxInit - rad); x <= Math.min(vx1 - 1, sxInit + rad); x += 1) {
                const g = gray[row + x];
                if (g <= 68) darkCount += 1;
                else if (g >= 180) brightCount += 1;
            }
        }
        darkBubble = darkCount > brightCount * 1.4 && darkCount >= 40;
    }

    // Hard-block out-of-page white padding BEFORE erosion and flood-fill so bleed bubbles
    // opening onto a physical page edge can never leak into synthetic white padding.
    const interior = new Uint8Array(n);
    if (darkBubble) {
        for (let y = vy0; y < vy1; y += 1) {
            const row = y * width;
            for (let x = vx0; x < vx1; x += 1) {
                interior[row + x] = gray[row + x] <= 76 ? 1 : 0;
            }
        }
    } else {
        for (let y = vy0; y < vy1; y += 1) {
            const row = y * width;
            for (let x = vx0; x < vx1; x += 1) {
                interior[row + x] = gray[row + x] >= 175 ? 1 : 0;
            }
        }
    }

    // 1-step 3x3 erosion for narrow-neck truncation (prevents thin 1-2px outline breaks from leaking).
    const eroded = new Uint8Array(n);
    for (let y = 1; y < height - 1; y += 1) {
        const r0 = (y - 1) * width;
        const r1 = y * width;
        const r2 = (y + 1) * width;
        for (let x = 1; x < width - 1; x += 1) {
            if (
                interior[r1 + x] &&
                interior[r1 + x - 1] &&
                interior[r1 + x + 1] &&
                interior[r0 + x] &&
                interior[r2 + x]
            ) {
                eroded[r1 + x] = 1;
            }
        }
    }

    // Find nearest seed in eroded mask (fallback to raw interior) within 16px of tap.
    const findSeed = (mask: Uint8Array): number => {
        const initIdx = syInit * width + sxInit;
        if (mask[initIdx]) return initIdx;
        for (let rad = 1; rad <= 16; rad += 1) {
            const y0 = Math.max(0, syInit - rad);
            const y1 = Math.min(height - 1, syInit + rad);
            const x0 = Math.max(0, sxInit - rad);
            const x1 = Math.min(width - 1, sxInit + rad);
            for (let y = y0; y <= y1; y += 1) {
                const row = y * width;
                for (let x = x0; x <= x1; x += 1) {
                    if (mask[row + x]) return row + x;
                }
            }
        }
        return -1;
    };

    let workMask = eroded;
    let seedIdx = findSeed(eroded);
    if (seedIdx < 0) {
        workMask = interior;
        seedIdx = findSeed(interior);
    }
    if (seedIdx < 0) {
        return maskOutOfPage(buildRoundedCapsuleMask(width, height, tapX, tapY));
    }

    // BFS connected component from seed
    const region = new Uint8Array(n);
    const queue = new Int32Array(n);
    let qHead = 0;
    let qTail = 0;
    region[seedIdx] = 1;
    queue[qTail++] = seedIdx;

    let touchesTop = false;
    let touchesBot = false;
    let touchesLeft = false;
    let touchesRight = false;

    while (qHead < qTail) {
        const idx = queue[qHead++];
        const x = idx % width;
        const y = (idx - x) / width;
        if (y === 0) touchesTop = true;
        if (y === height - 1) touchesBot = true;
        if (x === 0) touchesLeft = true;
        if (x === width - 1) touchesRight = true;

        if (x > 0 && workMask[idx - 1] && !region[idx - 1]) {
            region[idx - 1] = 1;
            queue[qTail++] = idx - 1;
        }
        if (x + 1 < width && workMask[idx + 1] && !region[idx + 1]) {
            region[idx + 1] = 1;
            queue[qTail++] = idx + 1;
        }
        if (y > 0 && workMask[idx - width] && !region[idx - width]) {
            region[idx - width] = 1;
            queue[qTail++] = idx - width;
        }
        if (y + 1 < height && workMask[idx + width] && !region[idx + width]) {
            region[idx + width] = 1;
            queue[qTail++] = idx + width;
        }
    }

    // If eroded was used, dilate back 1px inside `interior` to restore the bubble perimeter.
    const restored = new Uint8Array(n);
    if (workMask === eroded) {
        for (let y = 0; y < height; y += 1) {
            const row = y * width;
            for (let x = 0; x < width; x += 1) {
                const idx = row + x;
                if (region[idx]) {
                    restored[idx] = 1;
                    continue;
                }
                if (!interior[idx]) continue;
                if (
                    (x > 0 && region[idx - 1]) ||
                    (x + 1 < width && region[idx + 1]) ||
                    (y > 0 && region[idx - width]) ||
                    (y + 1 < height && region[idx + width])
                ) {
                    restored[idx] = 1;
                }
            }
        }
    } else {
        restored.set(region);
    }

    // Fill internal holes (text strokes) via exterior flood-fill from image border.
    const exterior = new Uint8Array(n);
    qHead = 0;
    qTail = 0;
    const enqueueExterior = (idx: number) => {
        if (!restored[idx] && !exterior[idx]) {
            exterior[idx] = 1;
            queue[qTail++] = idx;
        }
    };
    for (let x = 0; x < width; x += 1) {
        enqueueExterior(x);
        enqueueExterior((height - 1) * width + x);
    }
    for (let y = 1; y < height - 1; y += 1) {
        enqueueExterior(y * width);
        enqueueExterior(y * width + (width - 1));
    }
    while (qHead < qTail) {
        const idx = queue[qHead++];
        const x = idx % width;
        const y = (idx - x) / width;
        if (x > 0) enqueueExterior(idx - 1);
        if (x + 1 < width) enqueueExterior(idx + 1);
        if (y > 0) enqueueExterior(idx - width);
        if (y + 1 < height) enqueueExterior(idx + width);
    }

    const filled = new Uint8Array(n);
    let area = 0;
    for (let i = 0; i < n; i += 1) {
        if (!exterior[i]) {
            filled[i] = 1;
            area += 1;
        }
    }

    const edgeCount =
        (touchesTop ? 1 : 0) +
        (touchesBot ? 1 : 0) +
        (touchesLeft ? 1 : 0) +
        (touchesRight ? 1 : 0);
    const fillRatio = area / n;
    // Leakage or tiny-fragment guard -> fall back cleanly to rounded capsule.
    if (edgeCount >= 3 || fillRatio < 0.03 || fillRatio > 0.9) {
        return maskOutOfPage(buildRoundedCapsuleMask(width, height, tapX, tapY));
    }

    // Absorb 2px dark outline around white bubbles (or 2px bright rim around dark bubbles),
    // strictly bounded within the physical page window.
    const out = new Float32Array(n);
    for (let y = vy0; y < vy1; y += 1) {
        const row = y * width;
        for (let x = vx0; x < vx1; x += 1) {
            const idx = row + x;
            if (filled[idx]) {
                out[idx] = 1;
                continue;
            }
            const isRim = darkBubble ? gray[idx] <= 110 : gray[idx] < 148;
            if (!isRim) continue;
            let near = false;
            for (let dy = -2; dy <= 2 && !near; dy += 1) {
                const yy = y + dy;
                if (yy < vy0 || yy >= vy1) continue;
                const rOff = yy * width;
                for (let dx = -2; dx <= 2; dx += 1) {
                    const xx = x + dx;
                    if (xx < vx0 || xx >= vx1) continue;
                    if (dx * dx + dy * dy <= 5 && filled[rOff + xx]) {
                        near = true;
                        break;
                    }
                }
            }
            if (near) out[idx] = 1;
        }
    }

    // Guarantee transparent outer corners.
    out[0] = 0;
    out[width - 1] = 0;
    out[(height - 1) * width] = 0;
    out[n - 1] = 0;
    return maskOutOfPage(out);
}
