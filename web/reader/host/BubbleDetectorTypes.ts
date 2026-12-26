/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

/**
 * Pure types and validation for the optional speech-bubble magnifier.
 *
 * This module is intentionally free of DOM/React imports and TypeScript
 * enums so Node's type-stripping test runner can execute the shared
 * detector/geometry code directly.
 */

export type BubbleMagnifierZoom = 'auto' | '1.5' | '2' | '2.5' | '3';
export type BubbleDisplayStyle = 'natural_sticker' | 'classic_card';
export type BubbleKind = 'white' | 'dark' | 'local';
export type BubbleReadingDirection = 'ltr' | 'rtl';
export type MagnifierMode = 'off' | 'bubble' | 'loupe';
export type FreeLoupeSizePreset = 'compact' | 'medium' | 'large';

export interface BubbleRect {
    x: number;
    y: number;
    w: number;
    h: number;
}

export interface BubbleMagnifierSettings {
    /** Default off: strictly mirrors `magnifierMode === 'bubble'` for legacy JSON compatibility. */
    enabled: boolean;
    /** Unified 3-mode magnifier mode: 'off' | 'bubble' | 'loupe'. */
    magnifierMode: MagnifierMode;
    /** Optional very thin outlines on the current page/spread. Default off. */
    showOutlines: boolean;
    /** Magnification preference; the popup may clamp it down to fit the viewport. */
    zoom: BubbleMagnifierZoom;
    /** Display style: natural irregular cutout sticker (default) or classic card. */
    displayStyle: BubbleDisplayStyle;
    /** Desktop fine-pointer hover-to-zoom toggle. Default off. */
    hoverToZoom: boolean;
    /** PC hold-to-zoom hotkey code for the zero-AI free loupe (default 'KeyZ'). */
    freeLoupeKey: string;
    /** Default magnification for the zero-AI free loupe (1.5 ~ 4.0, default 2.2). */
    freeLoupeZoom: number;
    /** Rounded-rectangle lens size preset ('compact' | 'medium' | 'large'). */
    freeLoupeSize: FreeLoupeSizePreset;
}

export interface BubbleCandidate {
    rect: BubbleRect;
    kind: BubbleKind;
    score: number;
    textDensity: number;
    /** Optional band original offset for diagnostics. */
    bandIndex?: number;
}

export interface BubbleDetectorInput {
    width: number;
    height: number;
    rgba: Uint8ClampedArray | Uint8Array;
}

export interface BubbleDetectorOptions {
    scoreThreshold?: number;
    allowSilent?: boolean;
    readingDirection?: BubbleReadingDirection;
    maxCandidates?: number;
    minDim?: number;
    maxWorkingSide?: number;
    invertLuma?: boolean;
    enableBanding?: boolean;
    roiX?: number;
    roiY?: number;
    roiW?: number;
    roiH?: number;
    referencePageArea?: number;
    physicalEdgeMask?: number;
}

export interface BubbleDetectorResult {
    bubbles: BubbleCandidate[];
    width: number;
    height: number;
}

/**
 * Pluggable detector contract.
 *
 * Providers register from host code (or tests) without touching the worker
 * pipeline. Interfaces instead of enums keep this file compatible with Node's
 * type-stripping test runner.
 */
export interface BubbleDetector {
    readonly id: string;
    readonly version: string;
    detect(
        input: BubbleDetectorInput,
        options?: BubbleDetectorOptions,
    ): Promise<BubbleCandidate[]> | BubbleCandidate[];
}

export interface BubbleDetectorProvider {
    readonly id: string;
    getDetector(): BubbleDetector | null;
}

export const BUBBLE_DETECTOR_VERSION = 'wasm-simd-3';
export const BUBBLE_DETECTOR_WORKER_NAME = 'BubbleDetectorWorker';

export const BUBBLE_HARDWARE_UNSUPPORTED_MESSAGE =
    '当前浏览器或设备硬件不支持气泡放大（需现代浏览器 WebAssembly SIMD 支持）';

/**
 * Standard 31-byte synchronous `wasm-feature-detect` WebAssembly 128-bit SIMD probe.
 * Validated in < 0.05ms with zero allocation or network access.
 */
export const WASM_SIMD128_PROBE_BYTES = new Uint8Array([
    0, 97, 115, 109, 1, 0, 0, 0, 1, 5, 1, 96, 0, 1, 123, 3, 2, 1, 0, 10, 10, 1, 8, 0, 65, 0, 253, 15, 253, 98, 11,
]);

export const MIN_BUBBLE_DEVICE_MEMORY_GB = 2;

export interface BubbleHardwareProbeEnv {
    WebAssembly?: { validate?: (bytes: BufferSource) => boolean } | undefined;
    Worker?: unknown;
    OffscreenCanvas?: unknown;
    createImageBitmap?: unknown;
    navigator?: { deviceMemory?: unknown } | null | undefined;
}

/**
 * Synchronous Web hardware/browser admission gate for speech-bubble magnification:
 *   1. `WebAssembly.validate(WASM_SIMD128_PROBE_BYTES) === true` (128-bit WASM SIMD).
 *   2. Dedicated `Worker` AND (`OffscreenCanvas` OR `createImageBitmap`) available.
 *   3. When `navigator.deviceMemory` is exposed as a finite number, requires `>= 2` GB.
 *
 * Never throws; returns `false` on any error or unsupported environment so UI
 * hides/disables controls and triggers 0 Worker spawns and 0 `.wasm`/`.mabm` fetches.
 * INVARIANT(§6.9)
 */
export function isBubbleZoomHardwareSupported(env?: BubbleHardwareProbeEnv): boolean {
    const scope = env ?? (globalThis as unknown as BubbleHardwareProbeEnv);
    try {
        const wasm = scope?.WebAssembly;
        if (!wasm || typeof wasm.validate !== 'function') return false;
        if (wasm.validate(WASM_SIMD128_PROBE_BYTES) !== true) return false;
    } catch {
        return false;
    }

    if (typeof scope?.Worker !== 'function') return false;
    if (typeof scope?.OffscreenCanvas !== 'function' && typeof scope?.createImageBitmap !== 'function') {
        return false;
    }

    const nav = scope?.navigator;
    if (nav && typeof nav === 'object' && 'deviceMemory' in nav) {
        const mem = nav.deviceMemory;
        if (typeof mem === 'number' && Number.isFinite(mem) && mem < MIN_BUBBLE_DEVICE_MEMORY_GB) {
            return false;
        }
    }

    return true;
}

export const MABM_HEADER_BYTES = 64;
export const MABM_VERSION = 2;
export const MABM_ARCH_V2_ID = 2;
export const MABM_ARCH_V3_ID = 3;
export const MABM_ARCH_V4_ID = 4;
export const MABM_ARCH_V5_ID = 5;
export const MABM_INPUT_SIZE = 256;
export const MABM_MAX_INPUT_SIZE = 384;
export const MABM_V2_WEIGHT_COUNT = 106512;
export const MABM_V2_BIAS_COUNT = 2105;
export const MABM_V2_EXPECTED_BYTES = 221508;

export interface MabmHeaderInfo {
    version: number;
    archId: number;
    inputSize: number;
    weightCount: number;
    biasCount: number;
    crc32: number;
    inChannels: number;
    outChannels: number;
    dAttn: number;
    numHeads: number;
    quantMode: number;
    scaleCount: number;
    expectedBytes: number;
}

/**
 * Pure dynamic parameter count & file size calculator for `arch=3` `.mabm` models
 * (1:1 parity with `android/app/src/main/jni/bubble_micro_unet_core.cpp#bubbleComputeArch3ParamCounts`).
 */
export function computeArch3MabmParamCounts(
    c0: number,
    c1: number,
    c2: number,
    c3: number,
    cb: number,
    nBot: number,
    cr: number,
    outChannels: number,
): { weightCount: number; biasCount: number; fileBytes: number } | null {
    const chs = [c0, c1, c2, c3, cb, cr];
    for (const ch of chs) {
        if (!Number.isInteger(ch) || ch <= 0 || (ch & 1) !== 0 || ch > 1024) return null;
    }
    if (nBot !== 3 && nBot !== 4) return null;
    if (outChannels !== 1 && outChannels !== 2) return null;

    let w = 4 * c0 * 9;
    let b = c0;
    const dsConv = (ic: number, oc: number) => {
        w += ic * (9 + oc);
        b += ic + oc;
    };
    const dsRes = (ch: number) => {
        w += ch * (9 + ch);
        b += 2 * ch;
    };

    dsRes(c0);
    dsConv(c0, c1);
    dsRes(c1);
    dsConv(c1, c2);
    dsRes(c2);
    dsConv(c2, c3);
    dsRes(c3);
    dsConv(c3, cb);
    for (let k = 0; k < nBot; k += 1) {
        dsRes(cb);
    }
    dsConv(cb + c3, c3);
    dsConv(c3 + c2, c2);
    dsConv(c2 + c1, c1);
    w += (c1 + c0 + 4) * cr;
    b += cr;
    dsRes(cr);
    dsRes(cr);
    w += cr * outChannels;
    b += outChannels;

    const fileBytes = MABM_HEADER_BYTES + w * 2 + b * 4;
    if (!Number.isSafeInteger(fileBytes) || w > 0xffffffff || b > 0xffffffff) return null;
    return { weightCount: w, biasCount: b, fileBytes };
}

/**
 * Pure dynamic parameter count, scale count, and file size calculator for `arch=4` `.mabm`
 * models (1:1 parity with `android/app/src/main/jni/bubble_micro_unet_core.cpp#bubbleComputeArch4ParamCounts`).
 *
 * Layer schedule (37 layers when `dAttn > 0 && nBot === 3`, 35 when `dAttn === 0 && nBot === 3`):
 *   enc0_conv(inCh*9->c0), enc0_res(c0), down1(c0->c1), enc1_res(c1), down2(c1->c2), enc2_res(c2),
 *   down3(c2->c3), enc3_res(c3), down4(c3->cb), nBot*bot(cb), optional [mhsa_qkv(cb->3*dAttn), mhsa_proj(dAttn->cb)],
 *   dec3(cb+c3->c3), dec2(c3+c2->c2), dec1(c2+c1->c1), refine_proj(c1+c0+inCh->cr), 2*refine_res(cr), head(cr->outCh).
 */
export function computeArch4MabmParamCounts(
    c0: number,
    c1: number,
    c2: number,
    c3: number,
    cb: number,
    nBot: number,
    cr: number,
    outChannels: number,
    inChannels: number,
    dAttn: number,
    numHeads: number,
    quantMode: number,
): { weightCount: number; biasCount: number; scaleCount: number; fileBytes: number } | null {
    const mainChs = [c0, c1, c2, c3, cb];
    for (const ch of mainChs) {
        if (!Number.isInteger(ch) || ch < 8 || ch > 768 || (ch & 3) !== 0) return null;
    }
    if (!Number.isInteger(nBot) || nBot < 1 || nBot > 4) return null;
    if (!Number.isInteger(cr) || cr < 8 || cr > 128 || (cr & 3) !== 0) return null;
    if (!Number.isInteger(outChannels) || outChannels < 1 || outChannels > 3) return null;
    if (inChannels !== 5) return null;
    if (dAttn === 0) {
        if (numHeads !== 0) return null;
    } else {
        if (!Number.isInteger(dAttn) || dAttn < 16 || dAttn > 128 || (dAttn & 3) !== 0) return null;
        if (numHeads !== 1 && numHeads !== 2 && numHeads !== 4 && numHeads !== 8) return null;
        if (dAttn % numHeads !== 0) return null;
    }
    if (quantMode !== 0 && quantMode !== 1) return null;

    let w = 0;
    let b = 0;
    const pushLayer = (oc: number, elemsPerOutCh: number) => {
        w += oc * elemsPerOutCh;
        b += oc;
    };
    const pushDsConv = (ic: number, oc: number) => {
        pushLayer(ic, 9);
        pushLayer(oc, ic);
    };
    const pushDsRes = (ch: number) => {
        pushLayer(ch, 9);
        pushLayer(ch, ch);
    };

    pushLayer(c0, inChannels * 9);
    pushDsRes(c0);
    pushDsConv(c0, c1);
    pushDsRes(c1);
    pushDsConv(c1, c2);
    pushDsRes(c2);
    pushDsConv(c2, c3);
    pushDsRes(c3);
    pushDsConv(c3, cb);
    for (let k = 0; k < nBot; k += 1) {
        pushDsRes(cb);
    }
    if (dAttn > 0) {
        pushLayer(3 * dAttn, cb);
        pushLayer(cb, dAttn);
    }
    pushDsConv(cb + c3, c3);
    pushDsConv(c3 + c2, c2);
    pushDsConv(c2 + c1, c1);
    pushLayer(cr, c1 + c0 + inChannels);
    pushDsRes(cr);
    pushDsRes(cr);
    pushLayer(outChannels, cr);

    const scaleCount = quantMode === 1 ? b : 0;
    const bytesPerWeight = quantMode === 1 ? 1 : 2;
    const fileBytes = MABM_HEADER_BYTES + scaleCount * 2 + w * bytesPerWeight + b * 4;
    if (
        !Number.isSafeInteger(fileBytes) ||
        w > 0xffffffff ||
        b > 0xffffffff ||
        scaleCount > 0xffffffff ||
        w * 4 > 0xffffffff ||
        b * 4 > 0xffffffff
    ) {
        return null;
    }
    return { weightCount: w, biasCount: b, scaleCount, fileBytes };
}

/**
 * Pure dynamic parameter count, scale count, and file size calculator for `arch=5` `.mabm`
 * models (1:1 parity with `android/app/src/main/jni/bubble_micro_unet_core.cpp#bubbleComputeArch5ParamCounts`).
 *
 * Layer schedule (43 layers when `dAttn > 0 && nBot === 4`, 41 when `dAttn > 0 && nBot === 3`):
 *   Identical to `arch=4` plus parallel `15x1` vertical and `1x15` horizontal StripDW layers
 *   immediately after `enc1_res` (`c1`) and `enc2_res` (`c2`) 3x3 DWConv (`+30*(c1+c2)` weights,
 *   `+2*(c1+c2)` biases/scales), supporting even channels (`ch % 2 === 0`) and `quantMode in {1, 2}`.
 * INVARIANT(§6.15)
 */
export function computeArch5MabmParamCounts(
    c0: number,
    c1: number,
    c2: number,
    c3: number,
    cb: number,
    nBot: number,
    cr: number,
    outChannels: number,
    inChannels: number,
    dAttn: number,
    numHeads: number,
    quantMode: number,
): { weightCount: number; biasCount: number; scaleCount: number; fileBytes: number } | null {
    const mainChs = [c0, c1, c2, c3, cb];
    for (const ch of mainChs) {
        if (!Number.isInteger(ch) || ch < 8 || ch > 768 || (ch & 1) !== 0) return null;
    }
    if (!Number.isInteger(nBot) || nBot < 1 || nBot > 4) return null;
    if (!Number.isInteger(cr) || cr < 8 || cr > 128 || (cr & 1) !== 0) return null;
    if (!Number.isInteger(outChannels) || outChannels < 1 || outChannels > 3) return null;
    if (inChannels !== 5) return null;
    if (dAttn === 0) {
        if (numHeads !== 0) return null;
    } else {
        if (!Number.isInteger(dAttn) || dAttn < 16 || dAttn > 128 || (dAttn & 3) !== 0) return null;
        if (numHeads !== 1 && numHeads !== 2 && numHeads !== 4 && numHeads !== 8) return null;
        if (dAttn % numHeads !== 0) return null;
    }
    if (quantMode !== 1 && quantMode !== 2) return null;

    let w = 0;
    let b = 0;
    const pushLayer = (oc: number, elemsPerOutCh: number) => {
        w += oc * elemsPerOutCh;
        b += oc;
    };
    const pushDsConv = (ic: number, oc: number) => {
        pushLayer(ic, 9);
        pushLayer(oc, ic);
    };
    const pushDsRes = (ch: number) => {
        pushLayer(ch, 9);
        pushLayer(ch, ch);
    };
    const pushDsResWithStrip = (ch: number) => {
        pushLayer(ch, 9);
        pushLayer(ch, 15);
        pushLayer(ch, 15);
        pushLayer(ch, ch);
    };

    pushLayer(c0, inChannels * 9);
    pushDsRes(c0);
    pushDsConv(c0, c1);
    pushDsResWithStrip(c1);
    pushDsConv(c1, c2);
    pushDsResWithStrip(c2);
    pushDsConv(c2, c3);
    pushDsRes(c3);
    pushDsConv(c3, cb);
    for (let k = 0; k < nBot; k += 1) {
        pushDsRes(cb);
    }
    if (dAttn > 0) {
        pushLayer(3 * dAttn, cb);
        pushLayer(cb, dAttn);
    }
    pushDsConv(cb + c3, c3);
    pushDsConv(c3 + c2, c2);
    pushDsConv(c2 + c1, c1);
    pushLayer(cr, c1 + c0 + inChannels);
    pushDsRes(cr);
    pushDsRes(cr);
    pushLayer(outChannels, cr);

    const scaleCount = b;
    const fileBytes = MABM_HEADER_BYTES + scaleCount * 2 + w + b * 4;
    if (
        !Number.isSafeInteger(fileBytes) ||
        w > 0xffffffff ||
        b > 0xffffffff ||
        scaleCount > 0xffffffff ||
        w * 4 > 0xffffffff ||
        b * 4 > 0xffffffff
    ) {
        return null;
    }
    return { weightCount: w, biasCount: b, scaleCount, fileBytes };
}

let mabmCrc32Table: Uint32Array | null = null;

function computeMabmPayloadCrc32(bytes: Uint8Array): number {
    if (!mabmCrc32Table) {
        const tbl = new Uint32Array(256);
        for (let i = 0; i < 256; i += 1) {
            let c = i;
            for (let bit = 0; bit < 8; bit += 1) {
                c = (c & 1) !== 0 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
            }
            tbl[i] = c >>> 0;
        }
        mabmCrc32Table = tbl;
    }
    let crc = 0xffffffff;
    for (let i = MABM_HEADER_BYTES; i < bytes.byteLength; i += 1) {
        crc = mabmCrc32Table[(crc ^ bytes[i]) & 0xff] ^ (crc >>> 8);
    }
    return (crc ^ 0xffffffff) >>> 0;
}

/**
 * Dynamically validates the 64-byte `.mabm` header, exact payload length, and IEEE 802.3 CRC32
 * across all four supported architectures:
 * - `arch=2`: legacy `256x256`, 4-in/1-out, FP16 (`221,508 B`)
 * - `arch=3`: dynamic `256|320`, 4-in/1..2-out, FP16, 20 zero bytes `[44..63]`
 * - `arch=4`: dynamic `256|320|384`, 5-in/1..3-out, optional TinyMHSA, FP16 or W8A32 INT8, 8 zero bytes `[56..63]`
 * - `arch=5`: dynamic `256|320|384`, 5-in/1..3-out, even channels, StripDW `15x1/1x15`, optional TinyMHSA,
 *   W8A32 (`quantMode=1`) or W8A8 (`quantMode=2`), 8 zero bytes `[56..63]`
 * Full finite weight/scale/bias unpacking and `INT8_MIN (-128)` rejection run inside `bubble_core.wasm`.
 */
export function parseMabmHeader(input: ArrayBuffer | Uint8Array): MabmHeaderInfo | null {
    const bytes = input instanceof Uint8Array ? input : new Uint8Array(input);
    if (bytes.byteLength < MABM_HEADER_BYTES) return null;
    if (bytes[0] !== 0x4d || bytes[1] !== 0x41 || bytes[2] !== 0x42 || bytes[3] !== 0x4d) {
        return null;
    }
    const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
    const version = view.getUint32(4, true);
    const archId = view.getUint32(8, true);
    const inputSize = view.getUint32(12, true);
    const weightCount = view.getUint32(16, true);
    const biasCount = view.getUint32(20, true);
    const crc32 = view.getUint32(24, true);

    if (version !== MABM_VERSION) return null;

    if (archId === MABM_ARCH_V2_ID) {
        if (
            inputSize !== MABM_INPUT_SIZE ||
            weightCount !== MABM_V2_WEIGHT_COUNT ||
            biasCount !== MABM_V2_BIAS_COUNT ||
            bytes.byteLength !== MABM_V2_EXPECTED_BYTES ||
            computeMabmPayloadCrc32(bytes) !== crc32
        ) {
            return null;
        }
        return {
            version,
            archId,
            inputSize,
            weightCount,
            biasCount,
            crc32,
            inChannels: 4,
            outChannels: 1,
            dAttn: 0,
            numHeads: 0,
            quantMode: 0,
            scaleCount: 0,
            expectedBytes: MABM_V2_EXPECTED_BYTES,
        };
    }

    if (archId === MABM_ARCH_V3_ID) {
        if ((inputSize !== 256 && inputSize !== 320) || (inputSize & 15) !== 0) {
            return null;
        }
        const c0 = view.getUint16(28, true);
        const c1 = view.getUint16(30, true);
        const c2 = view.getUint16(32, true);
        const c3 = view.getUint16(34, true);
        const cb = view.getUint16(36, true);
        const nBot = view.getUint16(38, true);
        const cr = view.getUint16(40, true);
        const outChannels = view.getUint16(42, true);
        for (let i = 44; i < MABM_HEADER_BYTES; i += 1) {
            if (bytes[i] !== 0) return null;
        }
        const spec = computeArch3MabmParamCounts(c0, c1, c2, c3, cb, nBot, cr, outChannels);
        if (!spec) return null;
        if (
            weightCount !== spec.weightCount ||
            biasCount !== spec.biasCount ||
            bytes.byteLength !== spec.fileBytes ||
            computeMabmPayloadCrc32(bytes) !== crc32
        ) {
            return null;
        }
        return {
            version,
            archId,
            inputSize,
            weightCount,
            biasCount,
            crc32,
            inChannels: 4,
            outChannels,
            dAttn: 0,
            numHeads: 0,
            quantMode: 0,
            scaleCount: 0,
            expectedBytes: spec.fileBytes,
        };
    }

    if (archId === MABM_ARCH_V4_ID || archId === MABM_ARCH_V5_ID) {
        if ((inputSize !== 256 && inputSize !== 320 && inputSize !== 384) || (inputSize & 15) !== 0) {
            return null;
        }
        const c0 = view.getUint16(28, true);
        const c1 = view.getUint16(30, true);
        const c2 = view.getUint16(32, true);
        const c3 = view.getUint16(34, true);
        const cb = view.getUint16(36, true);
        const nBot = view.getUint16(38, true);
        const cr = view.getUint16(40, true);
        const outChannels = view.getUint16(42, true);
        const inChannels = view.getUint16(44, true);
        const dAttn = view.getUint16(46, true);
        const numHeads = view.getUint16(48, true);
        const quantMode = view.getUint16(50, true);
        const scaleCount = view.getUint32(52, true);
        for (let i = 56; i < MABM_HEADER_BYTES; i += 1) {
            if (bytes[i] !== 0) return null;
        }
        const spec =
            archId === MABM_ARCH_V5_ID
                ? computeArch5MabmParamCounts(
                      c0,
                      c1,
                      c2,
                      c3,
                      cb,
                      nBot,
                      cr,
                      outChannels,
                      inChannels,
                      dAttn,
                      numHeads,
                      quantMode,
                  )
                : computeArch4MabmParamCounts(
                      c0,
                      c1,
                      c2,
                      c3,
                      cb,
                      nBot,
                      cr,
                      outChannels,
                      inChannels,
                      dAttn,
                      numHeads,
                      quantMode,
                  );
        if (!spec) return null;
        if (
            weightCount !== spec.weightCount ||
            biasCount !== spec.biasCount ||
            scaleCount !== spec.scaleCount ||
            bytes.byteLength !== spec.fileBytes ||
            computeMabmPayloadCrc32(bytes) !== crc32
        ) {
            return null;
        }
        return {
            version,
            archId,
            inputSize,
            weightCount,
            biasCount,
            crc32,
            inChannels,
            outChannels,
            dAttn,
            numHeads,
            quantMode,
            scaleCount,
            expectedBytes: spec.fileBytes,
        };
    }

    return null;
}

export const BUBBLE_MAGNIFIER_ZOOM_VALUES: readonly BubbleMagnifierZoom[] = Object.freeze([
    'auto',
    '1.5',
    '2',
    '2.5',
    '3',
]);

export const BUBBLE_DISPLAY_STYLE_VALUES: readonly BubbleDisplayStyle[] = Object.freeze([
    'natural_sticker',
    'classic_card',
]);

export const MAGNIFIER_MODE_VALUES: readonly MagnifierMode[] = Object.freeze([
    'off',
    'bubble',
    'loupe',
]);

export const FREE_LOUPE_SIZE_VALUES: readonly FreeLoupeSizePreset[] = Object.freeze([
    'compact',
    'medium',
    'large',
]);

export const DEFAULT_FREE_LOUPE_KEY = 'KeyZ';
export const FREE_LOUPE_ZOOM_MIN = 1.5;
export const FREE_LOUPE_ZOOM_MAX = 4.0;
export const FREE_LOUPE_ZOOM_DEFAULT = 2.2;
export const FREE_LOUPE_ZOOM_STEP = 0.25;

export const FORBIDDEN_FREE_LOUPE_CODES: ReadonlySet<string> = new Set([
    'Escape',
    'Enter',
    'NumpadEnter',
    'Tab',
    'Backspace',
    'Delete',
    'Space',
    'ArrowLeft',
    'ArrowRight',
    'ArrowUp',
    'ArrowDown',
    'PageUp',
    'PageDown',
    'Home',
    'End',
    'KeyA',
    'KeyD',
    'KeyW',
    'KeyS',
    'Comma',
    'Period',
    'ShiftLeft',
    'ShiftRight',
    'ControlLeft',
    'ControlRight',
    'AltLeft',
    'AltRight',
    'MetaLeft',
    'MetaRight',
    'CapsLock',
    'ContextMenu',
]);

const SAFE_PUNCTUATION_CODES: Readonly<Record<string, string>> = Object.freeze({
    Backquote: '`',
    Minus: '-',
    Equal: '=',
    BracketLeft: '[',
    BracketRight: ']',
    Semicolon: ';',
    Quote: "'",
    Slash: '/',
    Backslash: '\\',
});

const CHAR_TO_PUNCTUATION_CODE: Readonly<Record<string, string>> = Object.freeze({
    '`': 'Backquote',
    '-': 'Minus',
    '=': 'Equal',
    '[': 'BracketLeft',
    ']': 'BracketRight',
    ';': 'Semicolon',
    "'": 'Quote',
    '/': 'Slash',
    '\\': 'Backslash',
});

export function clampFreeLoupeZoom(
    value: unknown,
    fallback: number = FREE_LOUPE_ZOOM_DEFAULT,
): number {
    const parsed =
        typeof value === 'number'
            ? value
            : typeof value === 'string'
              ? Number.parseFloat(value)
              : Number.NaN;
    if (!Number.isFinite(parsed)) return fallback;
    const clamped = Math.min(FREE_LOUPE_ZOOM_MAX, Math.max(FREE_LOUPE_ZOOM_MIN, parsed));
    return Math.round(clamped * 100) / 100;
}

export function normalizeFreeLoupeKeyCode(raw: unknown): string | null {
    if (typeof raw !== 'string') return null;
    const trimmed = raw.trim();
    if (!trimmed) return null;
    if (/^Key[A-Z]$/.test(trimmed)) return trimmed;
    if (/^Digit[0-9]$/.test(trimmed)) return trimmed;
    if (Object.prototype.hasOwnProperty.call(SAFE_PUNCTUATION_CODES, trimmed)) return trimmed;
    const keyMatch = /^key([a-z])$/i.exec(trimmed);
    if (keyMatch) return `Key${keyMatch[1].toUpperCase()}`;
    const digitMatch = /^digit([0-9])$/i.exec(trimmed);
    if (digitMatch) return `Digit${digitMatch[1]}`;
    if (trimmed.length === 1) {
        if (/^[a-zA-Z]$/.test(trimmed)) return `Key${trimmed.toUpperCase()}`;
        if (/^[0-9]$/.test(trimmed)) return `Digit${trimmed}`;
        if (Object.prototype.hasOwnProperty.call(CHAR_TO_PUNCTUATION_CODE, trimmed)) {
            return CHAR_TO_PUNCTUATION_CODE[trimmed];
        }
    }
    return null;
}

export function sanitizeFreeLoupeKey(value: unknown): string {
    const normalized = normalizeFreeLoupeKeyCode(value);
    if (!normalized || FORBIDDEN_FREE_LOUPE_CODES.has(normalized)) {
        return DEFAULT_FREE_LOUPE_KEY;
    }
    return normalized;
}

export function formatFreeLoupeKeyLabel(code: string): string {
    const safe = sanitizeFreeLoupeKey(code);
    if (safe.startsWith('Key')) return safe.slice(3);
    if (safe.startsWith('Digit')) return safe.slice(5);
    return SAFE_PUNCTUATION_CODES[safe] ?? 'Z';
}

export type FreeLoupeKeyValidationResult =
    | { ok: true; code: string; label: string }
    | { ok: false; reason: 'forbidden' | 'conflict' | 'unsupported' };

export function validateFreeLoupeKeyInput(
    code: string | undefined,
    key: string | undefined,
    conflictingBindings?: readonly string[],
): FreeLoupeKeyValidationResult {
    const rawCode = typeof code === 'string' ? code.trim() : '';
    const rawKey = typeof key === 'string' ? key : '';
    if (
        FORBIDDEN_FREE_LOUPE_CODES.has(rawCode) ||
        rawKey === 'Escape' ||
        rawKey === ' ' ||
        rawKey === 'Enter' ||
        rawKey === 'Tab' ||
        rawKey === 'Backspace' ||
        rawKey === 'Delete' ||
        rawKey.startsWith('Arrow') ||
        rawKey === 'PageUp' ||
        rawKey === 'PageDown' ||
        rawKey === 'Home' ||
        rawKey === 'End'
    ) {
        return { ok: false, reason: 'forbidden' };
    }
    const normalized = normalizeFreeLoupeKeyCode(rawCode) ?? normalizeFreeLoupeKeyCode(rawKey);
    if (!normalized) {
        return { ok: false, reason: 'unsupported' };
    }
    if (FORBIDDEN_FREE_LOUPE_CODES.has(normalized)) {
        return { ok: false, reason: 'forbidden' };
    }
    const label = formatFreeLoupeKeyLabel(normalized);
    if (conflictingBindings && conflictingBindings.length > 0) {
        const lowerLabel = label.toLowerCase();
        const hasConflict = conflictingBindings.some((binding) => {
            if (typeof binding !== 'string') return false;
            const trimmed = binding.trim().toLowerCase();
            if (!trimmed || trimmed.includes('+')) return false;
            return trimmed === lowerLabel || normalizeFreeLoupeKeyCode(trimmed) === normalized;
        });
        if (hasConflict) {
            return { ok: false, reason: 'conflict' };
        }
    }
    return { ok: true, code: normalized, label };
}

export function matchesFreeLoupeKey(
    event: { code?: string; key?: string },
    configuredCode: string,
): boolean {
    const target = sanitizeFreeLoupeKey(configuredCode);
    if (typeof event.code === 'string' && event.code.trim().length > 0) {
        const normCode = normalizeFreeLoupeKeyCode(event.code);
        if (normCode === target) return true;
        if (normCode !== null) return false;
    }
    if (typeof event.key === 'string' && event.key.length > 0) {
        const normKey = normalizeFreeLoupeKeyCode(event.key);
        return normKey === target;
    }
    return false;
}

export const DEFAULT_BUBBLE_SETTINGS: BubbleMagnifierSettings = Object.freeze({
    enabled: false,
    magnifierMode: 'off' as MagnifierMode,
    showOutlines: false,
    zoom: 'auto' as BubbleMagnifierZoom,
    displayStyle: 'natural_sticker' as BubbleDisplayStyle,
    hoverToZoom: false,
    freeLoupeKey: DEFAULT_FREE_LOUPE_KEY,
    freeLoupeZoom: FREE_LOUPE_ZOOM_DEFAULT,
    freeLoupeSize: 'medium' as FreeLoupeSizePreset,
});

function asRecord(value: unknown): Record<string, unknown> {
    return value && typeof value === 'object' ? (value as Record<string, unknown>) : {};
}

export function sanitizeBubbleSettings(value: unknown): BubbleMagnifierSettings {
    const record = asRecord(value);
    const zoom = record.zoom;
    const displayStyle = record.displayStyle;
    const rawMode =
        typeof record.magnifierMode === 'string'
            ? record.magnifierMode
            : typeof record.mode === 'string'
              ? record.mode
              : undefined;
    const magnifierMode: MagnifierMode =
        rawMode !== undefined && (MAGNIFIER_MODE_VALUES as readonly string[]).includes(rawMode)
            ? (rawMode as MagnifierMode)
            : record.enabled === true
              ? 'bubble'
              : 'off';
    const freeLoupeSize = record.freeLoupeSize;
    return {
        enabled: magnifierMode === 'bubble',
        magnifierMode,
        showOutlines: record.showOutlines === true,
        zoom:
            typeof zoom === 'string' && (BUBBLE_MAGNIFIER_ZOOM_VALUES as readonly string[]).includes(zoom)
                ? (zoom as BubbleMagnifierZoom)
                : DEFAULT_BUBBLE_SETTINGS.zoom,
        displayStyle:
            typeof displayStyle === 'string' &&
            (BUBBLE_DISPLAY_STYLE_VALUES as readonly string[]).includes(displayStyle)
                ? (displayStyle as BubbleDisplayStyle)
                : DEFAULT_BUBBLE_SETTINGS.displayStyle,
        hoverToZoom: record.hoverToZoom === true,
        freeLoupeKey: sanitizeFreeLoupeKey(record.freeLoupeKey),
        freeLoupeZoom: clampFreeLoupeZoom(record.freeLoupeZoom, DEFAULT_BUBBLE_SETTINGS.freeLoupeZoom),
        freeLoupeSize:
            typeof freeLoupeSize === 'string' &&
            (FREE_LOUPE_SIZE_VALUES as readonly string[]).includes(freeLoupeSize)
                ? (freeLoupeSize as FreeLoupeSizePreset)
                : DEFAULT_BUBBLE_SETTINGS.freeLoupeSize,
    };
}

export function withMagnifierMode(
    settings: BubbleMagnifierSettings,
    mode: MagnifierMode,
): BubbleMagnifierSettings {
    return sanitizeBubbleSettings({
        ...settings,
        magnifierMode: mode,
        enabled: mode === 'bubble',
    });
}

export function resolveEffectiveMagnifierMode(
    settings: BubbleMagnifierSettings,
    hardwareSupported: boolean = isBubbleZoomHardwareSupported(),
): MagnifierMode {
    const safe = sanitizeBubbleSettings(settings);
    if (safe.magnifierMode === 'bubble' && !hardwareSupported) {
        return 'off';
    }
    return safe.magnifierMode;
}

export function bubbleSettingsSignature(settings: BubbleMagnifierSettings): string {
    const safe = sanitizeBubbleSettings(settings);
    return `${safe.enabled ? 1 : 0}:${safe.showOutlines ? 1 : 0}:${safe.zoom}:${safe.displayStyle}:${safe.hoverToZoom ? 1 : 0}:${safe.magnifierMode}:${safe.freeLoupeKey}:${safe.freeLoupeZoom}:${safe.freeLoupeSize}`;
}

export function isBubbleRect(value: unknown): value is BubbleRect {
    const rect = asRecord(value);
    return (
        typeof rect.x === 'number' &&
        typeof rect.y === 'number' &&
        typeof rect.w === 'number' &&
        typeof rect.h === 'number' &&
        Number.isFinite(rect.x) &&
        Number.isFinite(rect.y) &&
        Number.isFinite(rect.w) &&
        Number.isFinite(rect.h) &&
        rect.w > 0 &&
        rect.h > 0
    );
}
