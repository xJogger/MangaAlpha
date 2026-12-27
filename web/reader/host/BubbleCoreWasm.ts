/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import type { BubbleCandidate, BubbleKind, BubbleReadingDirection } from './BubbleDetectorTypes.ts';
import { MABM_INPUT_SIZE } from './BubbleDetectorTypes.ts';
import { ensureReaderDiagProviders } from './ReaderDiagRegistry.ts';

function isBrowserWindowScope(): boolean {
    return typeof window !== 'undefined';
}

const mainThreadWasmRefs = new Set<WeakRef<BubbleCoreWasm>>();
let fallbackMainWasmBytes = 0;
let workerWasmMemoryBytesReader: (() => number) | null = null;

function readMainThreadWasmMemoryBytes(): number {
    let mainBytes = 0;
    if (typeof WeakRef === 'function') {
        for (const ref of Array.from(mainThreadWasmRefs)) {
            const inst = ref.deref();
            if (!inst) {
                mainThreadWasmRefs.delete(ref);
            } else {
                mainBytes += inst.memoryBytes();
            }
        }
    } else {
        mainBytes = fallbackMainWasmBytes;
    }
    return mainBytes;
}

function readTrackedWasmMemoryBytes(): number {
    let workerBytes = 0;
    if (workerWasmMemoryBytesReader) {
        try {
            const val = workerWasmMemoryBytesReader();
            if (typeof val === 'number' && Number.isFinite(val) && val > 0) {
                workerBytes = val;
            }
        } catch {
            workerBytes = 0;
        }
    }
    return readMainThreadWasmMemoryBytes() + workerBytes;
}

/**
 * Registers the page-local dedicated Worker WASM linear-memory reader onto
 * `window.__MA_READER_DIAG__` without requiring a main-thread `BubbleCoreWasm`
 * instance or cross-tab messaging.
 */
export function registerBubbleWorkerWasmDiagReader(reader: (() => number) | null): void {
    workerWasmMemoryBytesReader = reader;
    if (isBrowserWindowScope()) {
        const providers = ensureReaderDiagProviders();
        if (providers) {
            providers.wasmMemoryBytes = readTrackedWasmMemoryBytes;
        }
    }
}

/** Immediately untracks a torn-down main-thread `BubbleCoreWasm` instance from diagnostic totals. */
export function untrackBubbleCoreWasmForDiag(instance: BubbleCoreWasm | null | undefined): void {
    if (!instance) return;
    if (typeof WeakRef === 'function') {
        for (const ref of Array.from(mainThreadWasmRefs)) {
            const inst = ref.deref();
            if (!inst || inst === instance) {
                mainThreadWasmRefs.delete(ref);
            }
        }
    } else {
        fallbackMainWasmBytes = 0;
    }
}

export function getTrackedWasmMemoryBytes(): number {
    return readTrackedWasmMemoryBytes();
}

function registerBubbleCoreWasmForDiag(instance: BubbleCoreWasm): void {
    if (isBrowserWindowScope()) {
        if (typeof WeakRef === 'function') {
            mainThreadWasmRefs.add(new WeakRef(instance));
        } else {
            fallbackMainWasmBytes = instance.memoryBytes();
        }
        const providers = ensureReaderDiagProviders();
        if (providers) {
            providers.wasmMemoryBytes = readTrackedWasmMemoryBytes;
        }
    }
}

/**
 * Zero-dependency WebAssembly SIMD128 bridge to MangaAlpha's single-source C++17
 * speech-bubble detector & BubbleMicroUNet v2/v3/v4 core (`bubble_core.wasm`).
 *
 * Memory safety invariants:
 * - Every `ma_wasm_malloc` is paired with `ma_wasm_free` inside `try ... finally`.
 * - TypedArray views over `memory.buffer` are NEVER cached across any allocation
 *   or WASM call (because `heapMalloc` may invoke `memory.grow` and detach the
 *   previous `ArrayBuffer`).
 * - Any allocation returning `0` or export returning `BUBBLE_STATUS_OOM (-3)`
 *   throws `WasmOomError` so callers can trip the session circuit breaker cleanly.
 * INVARIANT(§6.9)
 */

export const BUBBLE_WASM_ABI_VERSION = 2;
export const BUBBLE_WASM_MIN_ABI_VERSION = 1;
export const BUBBLE_WASM_MAX_ABI_VERSION = 2;
export const BUBBLE_STATUS_OK = 0;
export const BUBBLE_STATUS_NOT_FOUND = 1;
export const BUBBLE_STATUS_CANCELED = -1;
export const BUBBLE_STATUS_INVALID_ARG = -2;
export const BUBBLE_STATUS_OOM = -3;

export class WasmOomError extends Error {
    public readonly statusCode: number;

    constructor(message = 'Bubble WASM out of memory', statusCode = BUBBLE_STATUS_OOM) {
        super(message);
        this.name = 'WasmOomError';
        this.statusCode = statusCode;
    }
}

export function isWasmOomError(error: unknown): boolean {
    if (error instanceof WasmOomError) return true;
    if (error instanceof Error) {
        if (error.name === 'WasmOomError') return true;
        if (error instanceof RangeError && /memory|alloc|out of/i.test(error.message)) return true;
        if (
            typeof WebAssembly !== 'undefined' &&
            typeof WebAssembly.RuntimeError === 'function' &&
            error instanceof WebAssembly.RuntimeError &&
            /memory|out of bounds/i.test(error.message)
        ) {
            return true;
        }
    }
    return false;
}

export function hasOnlyFiniteValues(values: Float32Array | Float64Array | readonly number[]): boolean {
    for (let i = 0; i < values.length; i += 1) {
        if (!Number.isFinite(values[i])) return false;
    }
    return true;
}

export interface BubbleWasmExports {
    memory: WebAssembly.Memory;
    ma_wasm_abi_version(): number;
    ma_wasm_malloc(size: number): number;
    ma_wasm_free(ptr: number): void;
    ma_wasm_heap_used_bytes(): number;
    ma_detect_bubbles_rgba(
        rgbaPtr: number,
        w: number,
        h: number,
        stride: number,
        maxOut: number,
        outRectsPtr: number,
        outCountPtr: number,
    ): number;
    ma_detect_bubbles_rgba_ex(
        rgbaPtr: number,
        w: number,
        h: number,
        stride: number,
        logicalW: number,
        logicalH: number,
        maxWorkingSide: number,
        readingDirection: number,
        allowSilent: number,
        invertLuma: number,
        enableBanding: number,
        roiX: number,
        roiY: number,
        roiW: number,
        roiH: number,
        scoreThreshold: number,
        maxOut: number,
        outRects6Ptr: number,
        outCountPtr: number,
    ): number;
    ma_detect_bubbles_rgba_with_context(
        rgbaPtr: number,
        w: number,
        h: number,
        stride: number,
        logicalW: number,
        logicalH: number,
        maxWorkingSide: number,
        readingDirection: number,
        allowSilent: number,
        invertLuma: number,
        enableBanding: number,
        roiX: number,
        roiY: number,
        roiW: number,
        roiH: number,
        scoreThreshold: number,
        refPageArea: number,
        physEdgeMask: number,
        maxOut: number,
        outRects6Ptr: number,
        outCountPtr: number,
    ): number;
    ma_detect_local_seed_rgba(
        rgbaPtr: number,
        w: number,
        h: number,
        stride: number,
        tapX: number,
        tapY: number,
        outRect5Ptr: number,
    ): number;
    ma_detect_local_seed_rgba_ex(
        rgbaPtr: number,
        w: number,
        h: number,
        stride: number,
        tapX: number,
        tapY: number,
        scoreThreshold: number,
        allowSilent: number,
        invertLuma: number,
        refPageArea: number,
        physEdgeMask: number,
        outRect5Ptr: number,
    ): number;
    ma_unet_model_load(dataPtr: number, sizeBytes: number): number;
    ma_unet_model_free(): void;
    ma_unet_model_input_size(): number;
    ma_unet_model_out_channels(): number;
    ma_unet_model_in_channels?(): number;
    ma_unet_model_arch_id(): number;
    ma_unet_arena_free(): void;
    ma_unet_build_input_rgba(
        rgbaPtr: number,
        stride: number,
        size: number,
        tapX: number,
        tapY: number,
        invertLuma: number,
        outInputPtr: number,
    ): number;
    ma_unet_build_input_rgba_v4?(
        rgbaPtr: number,
        strideBytes: number,
        size: number,
        inChannels: number,
        tapX: number,
        tapY: number,
        invertLuma: number,
        outInputPtr: number,
    ): number;
    ma_compute_corner_safe_geodesic_ch4?(
        lumaPtr: number,
        size: number,
        tapX: number,
        tapY: number,
        outCh4Ptr: number,
    ): number;
    ma_unet_forward_dual(inputPtr: number, outStickerPtr: number, outRimPtr: number): number;
    ma_unet_forward_v4?(
        inPtr: number,
        outStickerPtr: number,
        outRimPtr: number,
        outNeckPtr: number,
    ): number;
    ma_unet_extract_bounds_clipped(
        probStickerPtr: number,
        probRimPtr: number,
        rgbaPtr: number,
        stride: number,
        size: number,
        tapX: number,
        tapY: number,
        validW: number,
        validH: number,
        outCleanedProbPtr: number,
        outCleanedRimPtr: number,
        outBounds6Ptr: number,
    ): number;
    ma_unet_extract_bounds_rect_clipped(
        probStickerPtr: number,
        probRimPtr: number,
        rgbaPtr: number,
        stride: number,
        size: number,
        invertLuma: number,
        isDarkBubble: number,
        tapX: number,
        tapY: number,
        probThreshold: number,
        marginPx: number,
        suppressForeign: number,
        validX0: number,
        validY0: number,
        validX1: number,
        validY1: number,
        outCleanedProbPtr: number,
        outCleanedRimPtr: number,
        outBounds6Ptr: number,
    ): number;
    ma_stage3_extract_tight_bounds_v4?(
        probStickerPtr: number,
        probOwnRimPtr: number,
        probNeckWallPtr: number,
        rgbaPtr: number,
        stride: number,
        size: number,
        invertLuma: number,
        isDarkBubble: number,
        tapX: number,
        tapY: number,
        probThreshold: number,
        marginPx: number,
        suppressForeign: number,
        validX0: number,
        validY0: number,
        validX1: number,
        validY1: number,
        outCleanedProbPtr: number,
        outCleanedRimPtr: number,
        outBounds6Ptr: number,
    ): number;
    ma_unet_apply_guided_cutout_dual_clipped(
        srcRgbaPtr: number,
        srcW: number,
        srcH: number,
        srcStride: number,
        probStickerPtr: number,
        probRimPtr: number,
        gridSize: number,
        roiX: number,
        roiY: number,
        roiSpan: number,
        cropX: number,
        cropY: number,
        cropW: number,
        cropH: number,
        validW: number,
        validH: number,
        isDarkBubble: number,
        dropShadow: number,
        invertLuma: number,
        outRgbaPtr: number,
        outStride: number,
    ): number;
    ma_unet_refine_alpha_dual(
        guideLumaPtr: number,
        upsampledPPtr: number,
        upsampledRimPtr: number,
        w: number,
        h: number,
        isDarkBubble: number,
        inOutAlphaU8Ptr: number,
    ): number;
    ma_unet_classic_fallback_mask_clipped(
        rgbaPtr: number,
        stride: number,
        tapX: number,
        tapY: number,
        invertLuma: number,
        validX0: number,
        validY0: number,
        validX1: number,
        validY1: number,
        outProb256Ptr: number,
    ): number;
    ma_unet_guided_filter_snap(
        guideLumaPtr: number,
        probPtr: number,
        w: number,
        h: number,
        radius: number,
        eps: number,
        outAlphaU8Ptr: number,
    ): number;
    ma_bubble_resample_area_rgba_strip?(
        srcRgbaPtr: number,
        srcW: number,
        srcH: number,
        srcStride: number,
        srcYOffset: number,
        fullSrcH: number,
        dstW: number,
        fullDstH: number,
        dstY0: number,
        dstY1: number,
        dstRgbaPtr: number,
        dstStride: number,
    ): number;
    ma_bubble_resample_area_rgba_square_roi?(
        srcRgbaPtr: number,
        srcW: number,
        srcH: number,
        srcStride: number,
        srcYOffset: number,
        roiX: number,
        roiY: number,
        roiSpan: number,
        hdX: number,
        hdY: number,
        hdW: number,
        hdH: number,
        dstSize: number,
        dstY0: number,
        dstY1: number,
        padR: number,
        padG: number,
        padB: number,
        dstRgbaPtr: number,
        dstStride: number,
    ): number;
    ma_unet_crc32(dataPtr: number, len: number): number;
}

export interface WasmDetectBubblesOptions {
    logicalWidth?: number;
    logicalHeight?: number;
    maxWorkingSide?: number;
    readingDirection?: BubbleReadingDirection | 'vertical';
    allowSilent?: boolean;
    invertLuma?: boolean;
    enableBanding?: boolean;
    roiX?: number;
    roiY?: number;
    roiW?: number;
    roiH?: number;
    scoreThreshold?: number;
    maxCandidates?: number;
    referencePageArea?: number;
    physicalEdgeMask?: number;
}

export interface WasmDetectLocalSeedOptions {
    allowFallback?: boolean;
    scoreThreshold?: number;
    allowSilent?: boolean;
    invertLuma?: boolean;
    referencePageArea?: number;
    physicalEdgeMask?: number;
}

export interface WasmModelInfo {
    loaded: boolean;
    inputSize: number;
    inChannels: number;
    outChannels: number;
    archId: number;
}

export interface WasmForwardDualResult {
    sticker: Float32Array;
    ownRim: Float32Array | null;
    size: number;
    outChannels: number;
}

export interface WasmForwardV4Result {
    sticker: Float32Array;
    ownRim: Float32Array | null;
    neckWall: Float32Array | null;
    size: number;
    inChannels: number;
    outChannels: number;
}

export interface WasmStage3BoundsParams {
    probSticker: Float32Array;
    probRim?: Float32Array | null;
    /** Optional v4 alias for `probRim` (takes precedence if supplied). */
    probOwnRim?: Float32Array | null;
    /** Optional v4 semantic neck-wall probability map (`outCh === 3`). */
    probNeckWall?: Float32Array | null;
    guideRgba: Uint8Array | Uint8ClampedArray;
    size: number;
    invertLuma?: boolean;
    /** 0 = light, 1 = dark, 2 = auto-detect from tap-connected region (default 2). */
    isDarkBubble?: 0 | 1 | 2;
    tapX: number;
    tapY: number;
    probThreshold?: number;
    marginPx?: number;
    suppressForeign?: boolean;
    validX0?: number;
    validY0?: number;
    validX1?: number;
    validY1?: number;
}

export interface WasmStage3BoundsResult {
    minX: number;
    minY: number;
    /** Exclusive upper X bound (`<= size`). */
    maxX: number;
    /** Exclusive upper Y bound (`<= size`). */
    maxY: number;
    area: number;
    isDarkBubble: boolean;
    cleanedSticker: Float32Array;
    cleanedRim: Float32Array | null;
}

export interface WasmGuidedCutoutDualParams {
    srcRgba: Uint8Array | Uint8ClampedArray;
    srcW: number;
    srcH: number;
    probSticker: Float32Array;
    probRim?: Float32Array | null;
    gridSize: number;
    roiX: number;
    roiY: number;
    roiSpan: number;
    cropX: number;
    cropY: number;
    cropW: number;
    cropH: number;
    validW?: number;
    validH?: number;
    isDarkBubble: boolean;
    dropShadow: boolean;
    invertLuma?: boolean;
}

export interface WasmValidBounds {
    validX0: number;
    validY0: number;
    validX1: number;
    validY1: number;
}

export interface WasmResampleAreaStripParams {
    srcRgba: Uint8Array | Uint8ClampedArray;
    srcW: number;
    srcH: number;
    srcYOffset?: number;
    fullSrcH?: number;
    dstW: number;
    fullDstH: number;
    dstY0?: number;
    dstY1?: number;
    /** Optional destination buffer (`dstW * fullDstH * 4`) to receive rows `[dstY0, dstY1)` in place. */
    outDst?: Uint8ClampedArray;
}

export interface WasmResampleSquareRoiParams {
    srcRgba: Uint8Array | Uint8ClampedArray | null;
    srcW: number;
    srcH: number;
    srcYOffset?: number;
    roiX: number;
    roiY: number;
    roiSpan: number;
    hdX: number;
    hdY: number;
    hdW: number;
    hdH: number;
    dstSize: number;
    dstY0?: number;
    dstY1?: number;
    padR?: number;
    padG?: number;
    padB?: number;
    /** Optional destination buffer (`dstSize * dstSize * 4`) to receive rows `[dstY0, dstY1)` in place. */
    outDst?: Uint8ClampedArray;
}

function clamp(v: number, lo: number, hi: number): number {
    return v < lo ? lo : v > hi ? hi : v;
}

function isSupportedGridSize(size: number): boolean {
    return size === 256 || size === 320 || size === 384;
}

function toReadingDirectionCode(dir: BubbleReadingDirection | 'vertical' | undefined): number {
    if (dir === 'ltr') return 1;
    if (dir === 'vertical') return 2;
    return 0; // RTL default
}

function fromKindCode(kindCode: number): BubbleKind {
    if (kindCode === 1) return 'dark';
    if (kindCode === 2) return 'local';
    return 'white';
}

function buildTier3FallbackCandidate(
    width: number,
    height: number,
    tapX: number,
    tapY: number,
): BubbleCandidate | null {
    if (!(width > 0) || !(height > 0)) return null;
    const size = clamp(0.35 * Math.min(width, height), 120, 640);
    const w = Math.min(width, size * 1.2);
    const h = Math.min(height, size);
    const x = clamp(tapX - w * 0.5, 0, Math.max(0, width - w));
    const y = clamp(tapY - h * 0.5, 0, Math.max(0, height - h));
    if (!(w > 0) || !(h > 0)) return null;
    return {
        rect: { x, y, w, h },
        kind: 'local',
        score: 0.2,
        textDensity: 0,
    };
}

function assertWasmExports(raw: WebAssembly.Exports): BubbleWasmExports {
    const exp = raw as unknown as Partial<BubbleWasmExports>;
    const requiredFns: (keyof BubbleWasmExports)[] = [
        'ma_wasm_abi_version',
        'ma_wasm_malloc',
        'ma_wasm_free',
        'ma_wasm_heap_used_bytes',
        'ma_detect_bubbles_rgba',
        'ma_detect_bubbles_rgba_ex',
        'ma_detect_bubbles_rgba_with_context',
        'ma_detect_local_seed_rgba',
        'ma_detect_local_seed_rgba_ex',
        'ma_unet_model_load',
        'ma_unet_model_free',
        'ma_unet_model_input_size',
        'ma_unet_model_out_channels',
        'ma_unet_model_arch_id',
        'ma_unet_arena_free',
        'ma_unet_build_input_rgba',
        'ma_unet_forward_dual',
        'ma_unet_extract_bounds_clipped',
        'ma_unet_extract_bounds_rect_clipped',
        'ma_unet_apply_guided_cutout_dual_clipped',
        'ma_unet_refine_alpha_dual',
        'ma_unet_classic_fallback_mask_clipped',
        'ma_unet_guided_filter_snap',
        'ma_unet_crc32',
    ];
    if (!(exp.memory instanceof WebAssembly.Memory)) {
        throw new Error('bubble_core.wasm is missing exported linear memory');
    }
    for (const key of requiredFns) {
        if (typeof exp[key] !== 'function') {
            throw new Error(`bubble_core.wasm is missing required export: ${String(key)}`);
        }
    }
    const abi = exp.ma_wasm_abi_version!() >>> 0;
    if (abi < BUBBLE_WASM_MIN_ABI_VERSION || abi > BUBBLE_WASM_MAX_ABI_VERSION) {
        throw new Error(`Unsupported bubble_core.wasm ABI version: ${abi}`);
    }
    if (abi >= 2) {
        const requiredV2Fns: (keyof BubbleWasmExports)[] = [
            'ma_unet_model_in_channels',
            'ma_unet_build_input_rgba_v4',
            'ma_compute_corner_safe_geodesic_ch4',
            'ma_unet_forward_v4',
            'ma_stage3_extract_tight_bounds_v4',
        ];
        for (const key of requiredV2Fns) {
            if (typeof exp[key] !== 'function') {
                throw new Error(`bubble_core.wasm ABI v${abi} is missing required export: ${String(key)}`);
            }
        }
    }
    return exp as BubbleWasmExports;
}

export class BubbleCoreWasm {
    private readonly exports: BubbleWasmExports;
    private lastReportedMemoryBytes = -1;

    constructor(instance: WebAssembly.Instance) {
        this.exports = assertWasmExports(instance.exports);
        registerBubbleCoreWasmForDiag(this);
        this.reportMemoryBytes();
    }

    public memoryBytes(): number {
        return this.exports.memory.buffer.byteLength;
    }

    private reportMemoryBytes(): void {
        const bytes = this.exports.memory.buffer.byteLength;
        if (bytes === this.lastReportedMemoryBytes) return;
        this.lastReportedMemoryBytes = bytes;
        if (isBrowserWindowScope() && typeof WeakRef !== 'function') {
            fallbackMainWasmBytes = bytes;
        }
    }

    public abiVersion(): number {
        return this.exports.ma_wasm_abi_version() >>> 0;
    }

    public heapUsedBytes(): number {
        return this.exports.ma_wasm_heap_used_bytes() >>> 0;
    }

    public modelInputSize(): number {
        return this.exports.ma_unet_model_input_size() >>> 0;
    }

    public modelInChannels(): number {
        if (typeof this.exports.ma_unet_model_in_channels === 'function') {
            return this.exports.ma_unet_model_in_channels() >>> 0;
        }
        return this.isModelLoaded() ? 4 : 0;
    }

    public modelOutChannels(): number {
        return this.exports.ma_unet_model_out_channels() >>> 0;
    }

    public modelArchId(): number {
        return this.exports.ma_unet_model_arch_id() >>> 0;
    }

    public isModelLoaded(): boolean {
        return this.modelInputSize() > 0;
    }

    public getModelInfo(): WasmModelInfo {
        const inputSize = this.modelInputSize();
        return {
            loaded: inputSize > 0,
            inputSize,
            inChannels: this.modelInChannels(),
            outChannels: this.modelOutChannels(),
            archId: this.modelArchId(),
        };
    }

    private allocOrThrow(byteLength: number): number {
        const ptr = this.exports.ma_wasm_malloc(byteLength >>> 0) >>> 0;
        if (ptr === 0) {
            throw new WasmOomError(`bubble_core.wasm malloc failed for ${byteLength} bytes`, BUBBLE_STATUS_OOM);
        }
        return ptr;
    }

    private withAlloc<T>(sizes: readonly number[], fn: (ptrs: number[]) => T): T {
        const ptrs: number[] = [];
        try {
            for (const size of sizes) {
                if (size <= 0) {
                    ptrs.push(0);
                    continue;
                }
                ptrs.push(this.allocOrThrow(size));
            }
            return fn(ptrs);
        } finally {
            for (let i = ptrs.length - 1; i >= 0; i -= 1) {
                const ptr = ptrs[i];
                if (ptr !== 0) {
                    this.exports.ma_wasm_free(ptr);
                }
            }
            this.reportMemoryBytes();
        }
    }

    private writeU8(ptr: number, src: Uint8Array | Uint8ClampedArray, byteLen: number): void {
        // Fresh view over `memory.buffer` right before writing (guards against prior memory.grow).
        const dst = new Uint8Array(this.exports.memory.buffer, ptr, byteLen);
        if (src.byteLength === byteLen && src instanceof Uint8Array) {
            dst.set(src);
        } else {
            dst.set(new Uint8Array(src.buffer, src.byteOffset, byteLen));
        }
    }

    private writeF32(ptr: number, src: Float32Array, count: number): void {
        const dst = new Float32Array(this.exports.memory.buffer, ptr, count);
        dst.set(src.length === count ? src : src.subarray(0, count));
    }

    private copyOutU8(ptr: number, byteLen: number): Uint8Array {
        const view = new Uint8Array(this.exports.memory.buffer, ptr, byteLen);
        const out = new Uint8Array(byteLen);
        out.set(view);
        return out;
    }

    private copyOutU8Clamped(ptr: number, byteLen: number): Uint8ClampedArray {
        const view = new Uint8Array(this.exports.memory.buffer, ptr, byteLen);
        const out = new Uint8ClampedArray(byteLen);
        out.set(view);
        return out;
    }

    private copyOutF32(ptr: number, count: number): Float32Array {
        const view = new Float32Array(this.exports.memory.buffer, ptr, count);
        const out = new Float32Array(count);
        out.set(view);
        return out;
    }

    private copyOutI32(ptr: number, count: number): Int32Array {
        const view = new Int32Array(this.exports.memory.buffer, ptr, count);
        const out = new Int32Array(count);
        out.set(view);
        return out;
    }

    private checkStatus(status: number, op: string): number {
        if (status === BUBBLE_STATUS_OOM) {
            throw new WasmOomError(`${op} returned BUBBLE_STATUS_OOM`, status);
        }
        return status;
    }

    public crc32(bytes: Uint8Array): number {
        if (bytes.byteLength === 0) return 0;
        return this.withAlloc([bytes.byteLength], ([dataPtr]) => {
            this.writeU8(dataPtr, bytes, bytes.byteLength);
            return this.exports.ma_unet_crc32(dataPtr, bytes.byteLength >>> 0) >>> 0;
        });
    }

    public loadModel(input: Uint8Array | ArrayBuffer): WasmModelInfo {
        const bytes = input instanceof Uint8Array ? input : new Uint8Array(input);
        if (bytes.byteLength === 0) {
            this.freeModel();
            return this.getModelInfo();
        }
        const status = this.withAlloc([bytes.byteLength], ([dataPtr]) => {
            this.writeU8(dataPtr, bytes, bytes.byteLength);
            return this.exports.ma_unet_model_load(dataPtr, bytes.byteLength >>> 0);
        });
        this.checkStatus(status, 'ma_unet_model_load');
        return this.getModelInfo();
    }

    public freeModel(): void {
        this.exports.ma_unet_model_free();
        this.reportMemoryBytes();
    }

    public freeArena(): void {
        this.exports.ma_unet_arena_free();
        this.reportMemoryBytes();
    }

    public detectBubblesRgba(
        rgba: Uint8Array | Uint8ClampedArray,
        width: number,
        height: number,
        options: WasmDetectBubblesOptions = {},
    ): BubbleCandidate[] {
        const w = Math.floor(width);
        const h = Math.floor(height);
        if (w <= 0 || h <= 0) return [];
        const rgbaBytes = w * h * 4;
        if (rgba.byteLength < rgbaBytes) return [];

        const maxOut = clamp(Math.floor(options.maxCandidates ?? 200), 1, 256);
        const logicalW =
            typeof options.logicalWidth === 'number' && Number.isFinite(options.logicalWidth) && options.logicalWidth > 0
                ? options.logicalWidth
                : w;
        const logicalH =
            typeof options.logicalHeight === 'number' && Number.isFinite(options.logicalHeight) && options.logicalHeight > 0
                ? options.logicalHeight
                : h;
        const maxWorkingSide = Math.floor(options.maxWorkingSide ?? 960);
        const readingDir = toReadingDirectionCode(options.readingDirection);
        const allowSilent = options.allowSilent === true ? 1 : 0;
        const invertLuma = options.invertLuma === true ? 1 : 0;
        const enableBanding = options.enableBanding === false ? 0 : 1;
        const roiX = Math.floor(options.roiX ?? 0);
        const roiY = Math.floor(options.roiY ?? 0);
        const roiW = Math.floor(options.roiW ?? 0);
        const roiH = Math.floor(options.roiH ?? 0);
        const scoreThreshold =
            typeof options.scoreThreshold === 'number' && Number.isFinite(options.scoreThreshold)
                ? options.scoreThreshold
                : 0;
        const refPageArea =
            typeof options.referencePageArea === 'number' &&
            Number.isFinite(options.referencePageArea) &&
            options.referencePageArea > 0
                ? options.referencePageArea
                : 0;
        const physEdgeMask =
            typeof options.physicalEdgeMask === 'number' &&
            Number.isFinite(options.physicalEdgeMask) &&
            options.physicalEdgeMask >= 0
                ? Math.floor(options.physicalEdgeMask) & 0x0f
                : -1;

        return this.withAlloc([rgbaBytes, maxOut * 6 * 4, 4], ([rgbaPtr, outRectsPtr, outCountPtr]) => {
            this.writeU8(rgbaPtr, rgba, rgbaBytes);
            const status = this.checkStatus(
                this.exports.ma_detect_bubbles_rgba_with_context(
                    rgbaPtr,
                    w,
                    h,
                    w * 4,
                    logicalW,
                    logicalH,
                    maxWorkingSide,
                    readingDir,
                    allowSilent,
                    invertLuma,
                    enableBanding,
                    roiX,
                    roiY,
                    roiW,
                    roiH,
                    scoreThreshold,
                    refPageArea,
                    physEdgeMask,
                    maxOut,
                    outRectsPtr,
                    outCountPtr,
                ),
                'ma_detect_bubbles_rgba_with_context',
            );
            if (status !== BUBBLE_STATUS_OK) return [];

            // Refresh memory views AFTER WASM execution (internal heapMalloc may have grown memory).
            const count = clamp(new Int32Array(this.exports.memory.buffer, outCountPtr, 1)[0] ?? 0, 0, maxOut);
            if (count <= 0) return [];
            const rects = new Float32Array(this.exports.memory.buffer, outRectsPtr, count * 6);
            const out: BubbleCandidate[] = [];
            for (let i = 0; i < count; i += 1) {
                const base = i * 6;
                const x = rects[base + 0];
                const y = rects[base + 1];
                const rw = rects[base + 2];
                const rh = rects[base + 3];
                const score = rects[base + 4];
                const kindCode = Math.round(rects[base + 5]);
                if (!Number.isFinite(x) || !Number.isFinite(y) || !(rw > 0) || !(rh > 0)) continue;
                out.push({
                    rect: { x, y, w: rw, h: rh },
                    kind: fromKindCode(kindCode),
                    score: Number.isFinite(score) ? score : 0,
                    textDensity: 0,
                });
            }
            return out;
        });
    }

    public detectLocalSeedRgba(
        rgba: Uint8Array | Uint8ClampedArray,
        width: number,
        height: number,
        tapX: number,
        tapY: number,
        options: WasmDetectLocalSeedOptions = {},
    ): BubbleCandidate | null {
        const w = Math.floor(width);
        const h = Math.floor(height);
        if (w <= 0 || h <= 0 || !Number.isFinite(tapX) || !Number.isFinite(tapY)) return null;
        const rgbaBytes = w * h * 4;
        if (rgba.byteLength < rgbaBytes) return null;

        const scoreThreshold =
            typeof options.scoreThreshold === 'number' &&
            Number.isFinite(options.scoreThreshold) &&
            options.scoreThreshold > 0
                ? options.scoreThreshold
                : 0;
        const allowSilent = options.allowSilent === true ? 1 : 0;
        const invertLuma = options.invertLuma === true ? 1 : 0;
        const refPageArea =
            typeof options.referencePageArea === 'number' &&
            Number.isFinite(options.referencePageArea) &&
            options.referencePageArea > 0
                ? options.referencePageArea
                : 0;
        const physEdgeMask =
            typeof options.physicalEdgeMask === 'number' &&
            Number.isFinite(options.physicalEdgeMask) &&
            options.physicalEdgeMask >= 0
                ? Math.floor(options.physicalEdgeMask) & 0x0f
                : -1;

        const statusAndCand = this.withAlloc([rgbaBytes, 5 * 4], ([rgbaPtr, outRect5Ptr]) => {
            this.writeU8(rgbaPtr, rgba, rgbaBytes);
            const status = this.checkStatus(
                this.exports.ma_detect_local_seed_rgba_ex(
                    rgbaPtr,
                    w,
                    h,
                    w * 4,
                    tapX,
                    tapY,
                    scoreThreshold,
                    allowSilent,
                    invertLuma,
                    refPageArea,
                    physEdgeMask,
                    outRect5Ptr,
                ),
                'ma_detect_local_seed_rgba_ex',
            );
            if (status !== BUBBLE_STATUS_OK) {
                return { status, candidate: null as BubbleCandidate | null };
            }
            const vals = new Float32Array(this.exports.memory.buffer, outRect5Ptr, 5);
            const x = vals[0];
            const y = vals[1];
            const rw = vals[2];
            const rh = vals[3];
            const score = vals[4];
            if (!Number.isFinite(x) || !Number.isFinite(y) || !(rw > 0) || !(rh > 0)) {
                return { status: BUBBLE_STATUS_NOT_FOUND, candidate: null as BubbleCandidate | null };
            }
            return {
                status,
                candidate: {
                    rect: { x, y, w: rw, h: rh },
                    kind: 'local' as BubbleKind,
                    score: Number.isFinite(score) ? score : 0,
                    textDensity: 0,
                },
            };
        });

        if (statusAndCand.candidate) {
            return statusAndCand.candidate;
        }
        if (statusAndCand.status === BUBBLE_STATUS_NOT_FOUND && options.allowFallback === true) {
            return buildTier3FallbackCandidate(w, h, tapX, tapY);
        }
        return null;
    }

    public buildMicroUNetInputRgba(
        rgba: Uint8Array | Uint8ClampedArray,
        size: number,
        tapX: number,
        tapY: number,
        invertLuma = false,
    ): Float32Array {
        const s = Math.floor(size);
        const rgbaBytes = s * s * 4;
        const tensorCount = 4 * s * s;
        if (!isSupportedGridSize(s) || rgba.byteLength < rgbaBytes) {
            throw new Error(`Invalid MicroUNet input size=${s} or buffer length=${rgba.byteLength}`);
        }
        return this.withAlloc([rgbaBytes, tensorCount * 4], ([rgbaPtr, outInputPtr]) => {
            this.writeU8(rgbaPtr, rgba, rgbaBytes);
            const status = this.checkStatus(
                this.exports.ma_unet_build_input_rgba(
                    rgbaPtr,
                    s * 4,
                    s,
                    tapX,
                    tapY,
                    invertLuma ? 1 : 0,
                    outInputPtr,
                ),
                'ma_unet_build_input_rgba',
            );
            if (status !== BUBBLE_STATUS_OK) {
                throw new Error(`ma_unet_build_input_rgba failed with status ${status}`);
            }
            return this.copyOutF32(outInputPtr, tensorCount);
        });
    }

    public buildMicroUNetInputRgbaV4(
        rgba: Uint8Array | Uint8ClampedArray,
        size: number,
        inChannels: number,
        tapX: number,
        tapY: number,
        invertLuma = false,
    ): Float32Array {
        const s = Math.floor(size);
        const ch = Math.floor(inChannels);
        const rgbaBytes = s * s * 4;
        if (!isSupportedGridSize(s) || (ch !== 4 && ch !== 5) || rgba.byteLength < rgbaBytes) {
            throw new Error(
                `Invalid MicroUNet v4 input size=${s} inChannels=${ch} or buffer length=${rgba.byteLength}`,
            );
        }
        if (typeof this.exports.ma_unet_build_input_rgba_v4 !== 'function') {
            if (ch === 4) {
                return this.buildMicroUNetInputRgba(rgba, s, tapX, tapY, invertLuma);
            }
            throw new Error('bubble_core.wasm ABI v2 is required for 5-channel ma_unet_build_input_rgba_v4');
        }
        const tensorCount = ch * s * s;
        return this.withAlloc([rgbaBytes, tensorCount * 4], ([rgbaPtr, outInputPtr]) => {
            this.writeU8(rgbaPtr, rgba, rgbaBytes);
            const status = this.checkStatus(
                this.exports.ma_unet_build_input_rgba_v4!(
                    rgbaPtr,
                    s * 4,
                    s,
                    ch,
                    tapX,
                    tapY,
                    invertLuma ? 1 : 0,
                    outInputPtr,
                ),
                'ma_unet_build_input_rgba_v4',
            );
            if (status !== BUBBLE_STATUS_OK) {
                throw new Error(`ma_unet_build_input_rgba_v4 failed with status ${status}`);
            }
            return this.copyOutF32(outInputPtr, tensorCount);
        });
    }

    public computeCornerSafeGeodesicCh4(
        luma: Uint8Array | Uint8ClampedArray,
        size: number,
        tapX: number,
        tapY: number,
    ): Float32Array {
        if (typeof this.exports.ma_compute_corner_safe_geodesic_ch4 !== 'function') {
            throw new Error('bubble_core.wasm ABI v2 is required for ma_compute_corner_safe_geodesic_ch4');
        }
        const s = Math.floor(size);
        const planeCount = s * s;
        if (s <= 0 || s > 1024 || luma.byteLength < planeCount || !Number.isFinite(tapX) || !Number.isFinite(tapY)) {
            throw new Error(`Invalid corner-safe geodesic ch4 size=${s} or buffer length=${luma.byteLength}`);
        }
        const tx = Math.floor(tapX + 0.5);
        const ty = Math.floor(tapY + 0.5);
        return this.withAlloc([planeCount, planeCount * 4], ([lumaPtr, outCh4Ptr]) => {
            this.writeU8(lumaPtr, luma, planeCount);
            const status = this.checkStatus(
                this.exports.ma_compute_corner_safe_geodesic_ch4!(lumaPtr, s >>> 0, tx, ty, outCh4Ptr),
                'ma_compute_corner_safe_geodesic_ch4',
            );
            if (status !== BUBBLE_STATUS_OK) {
                throw new Error(`ma_compute_corner_safe_geodesic_ch4 failed with status ${status}`);
            }
            return this.copyOutF32(outCh4Ptr, planeCount);
        });
    }

    public forwardDual(input: Float32Array): WasmForwardDualResult {
        const size = this.modelInputSize();
        const outChannels = this.modelOutChannels();
        const inChannels = this.modelInChannels();
        if (
            !isSupportedGridSize(size) ||
            (outChannels !== 1 && outChannels !== 2) ||
            (inChannels !== 0 && inChannels !== 4)
        ) {
            throw new Error('BubbleMicroUNet 4-ch model is not loaded in bubble_core.wasm');
        }
        const planeCount = size * size;
        const inputCount = 4 * planeCount;
        if (input.length < inputCount) {
            throw new Error(`MicroUNet input length ${input.length} < expected ${inputCount}`);
        }
        const rimBytes = outChannels === 2 ? planeCount * 4 : 0;
        return this.withAlloc([inputCount * 4, planeCount * 4, rimBytes], ([inputPtr, outStickerPtr, outRimPtr]) => {
            this.writeF32(inputPtr, input, inputCount);
            const status = this.checkStatus(
                this.exports.ma_unet_forward_dual(inputPtr, outStickerPtr, outRimPtr),
                'ma_unet_forward_dual',
            );
            if (status !== BUBBLE_STATUS_OK) {
                throw new Error(`ma_unet_forward_dual failed with status ${status}`);
            }
            const sticker = this.copyOutF32(outStickerPtr, planeCount);
            const ownRim = outRimPtr !== 0 ? this.copyOutF32(outRimPtr, planeCount) : null;
            return { sticker, ownRim, size, outChannels };
        });
    }

    public forwardV4(input: Float32Array): WasmForwardV4Result {
        const size = this.modelInputSize();
        const inChannels = this.modelInChannels() || (size > 0 ? 4 : 0);
        const outChannels = this.modelOutChannels();
        if (
            !isSupportedGridSize(size) ||
            (inChannels !== 4 && inChannels !== 5) ||
            outChannels < 1 ||
            outChannels > 3
        ) {
            throw new Error('BubbleMicroUNet model is not loaded in bubble_core.wasm');
        }
        if (typeof this.exports.ma_unet_forward_v4 !== 'function') {
            if (inChannels === 4 && (outChannels === 1 || outChannels === 2)) {
                const dual = this.forwardDual(input);
                return { ...dual, neckWall: null, inChannels: 4 };
            }
            throw new Error('bubble_core.wasm ABI v2 is required for ma_unet_forward_v4');
        }
        const planeCount = size * size;
        const inputCount = inChannels * planeCount;
        if (input.length < inputCount) {
            throw new Error(`MicroUNet v4 input length ${input.length} < expected ${inputCount}`);
        }
        const rimBytes = outChannels >= 2 ? planeCount * 4 : 0;
        const neckBytes = outChannels >= 3 ? planeCount * 4 : 0;
        return this.withAlloc(
            [inputCount * 4, planeCount * 4, rimBytes, neckBytes],
            ([inputPtr, outStickerPtr, outRimPtr, outNeckPtr]) => {
                this.writeF32(inputPtr, input, inputCount);
                const status = this.checkStatus(
                    this.exports.ma_unet_forward_v4!(inputPtr, outStickerPtr, outRimPtr, outNeckPtr),
                    'ma_unet_forward_v4',
                );
                if (status !== BUBBLE_STATUS_OK) {
                    throw new Error(`ma_unet_forward_v4 failed with status ${status}`);
                }
                const sticker = this.copyOutF32(outStickerPtr, planeCount);
                const ownRim = outRimPtr !== 0 ? this.copyOutF32(outRimPtr, planeCount) : null;
                const neckWall = outNeckPtr !== 0 ? this.copyOutF32(outNeckPtr, planeCount) : null;
                return { sticker, ownRim, neckWall, size, inChannels, outChannels };
            },
        );
    }

    public classicFallbackMaskClipped(
        rgba: Uint8Array | Uint8ClampedArray,
        tapX: number,
        tapY: number,
        validBounds?: WasmValidBounds,
        invertLuma = false,
    ): Float32Array {
        const size = MABM_INPUT_SIZE;
        const rgbaBytes = size * size * 4;
        const planeCount = size * size;
        if (rgba.byteLength < rgbaBytes) {
            return new Float32Array(planeCount);
        }
        const vx0 = validBounds ? Math.floor(validBounds.validX0) : 0;
        const vy0 = validBounds ? Math.floor(validBounds.validY0) : 0;
        const vx1 = validBounds ? Math.floor(validBounds.validX1) : size;
        const vy1 = validBounds ? Math.floor(validBounds.validY1) : size;

        return this.withAlloc([rgbaBytes, planeCount * 4], ([rgbaPtr, outProbPtr]) => {
            this.writeU8(rgbaPtr, rgba, rgbaBytes);
            const status = this.checkStatus(
                this.exports.ma_unet_classic_fallback_mask_clipped(
                    rgbaPtr,
                    size * 4,
                    tapX,
                    tapY,
                    invertLuma ? 1 : 0,
                    vx0,
                    vy0,
                    vx1,
                    vy1,
                    outProbPtr,
                ),
                'ma_unet_classic_fallback_mask_clipped',
            );
            if (status !== BUBBLE_STATUS_OK) {
                return new Float32Array(planeCount);
            }
            return this.copyOutF32(outProbPtr, planeCount);
        });
    }

    public extractTightBubbleBoundsClipped(params: WasmStage3BoundsParams): WasmStage3BoundsResult | null {
        const size = Math.floor(params.size);
        const planeCount = size * size;
        const rgbaBytes = planeCount * 4;
        if (
            !isSupportedGridSize(size) ||
            params.probSticker.length < planeCount ||
            params.guideRgba.byteLength < rgbaBytes
        ) {
            return null;
        }
        const rimInput = params.probOwnRim ?? params.probRim ?? null;
        const hasRim = Boolean(rimInput && rimInput.length >= planeCount);
        const rimBytes = hasRim ? planeCount * 4 : 0;
        const vx0 = Math.floor(params.validX0 ?? 0);
        const vy0 = Math.floor(params.validY0 ?? 0);
        const vx1 = Math.floor(params.validX1 ?? size);
        const vy1 = Math.floor(params.validY1 ?? size);
        const probThreshold = params.probThreshold ?? 0.45;
        const marginPx = Math.floor(params.marginPx ?? 3);
        const suppressForeign = params.suppressForeign === false ? 0 : 1;
        const isDarkBubble = params.isDarkBubble ?? 2;
        const invertLuma = params.invertLuma === true ? 1 : 0;

        return this.withAlloc(
            [planeCount * 4, rimBytes, rgbaBytes, planeCount * 4, rimBytes, 6 * 4],
            ([probPtr, rimPtr, rgbaPtr, outProbPtr, outRimPtr, outBoundsPtr]) => {
                this.writeF32(probPtr, params.probSticker, planeCount);
                if (hasRim && rimInput && rimPtr !== 0) {
                    this.writeF32(rimPtr, rimInput, planeCount);
                }
                this.writeU8(rgbaPtr, params.guideRgba, rgbaBytes);

                const status = this.checkStatus(
                    this.exports.ma_unet_extract_bounds_rect_clipped(
                        probPtr,
                        rimPtr,
                        rgbaPtr,
                        size * 4,
                        size,
                        invertLuma,
                        isDarkBubble,
                        params.tapX,
                        params.tapY,
                        probThreshold,
                        marginPx,
                        suppressForeign,
                        vx0,
                        vy0,
                        vx1,
                        vy1,
                        outProbPtr,
                        outRimPtr,
                        outBoundsPtr,
                    ),
                    'ma_unet_extract_bounds_rect_clipped',
                );
                if (status !== BUBBLE_STATUS_OK) {
                    return null;
                }
                const bounds = this.copyOutI32(outBoundsPtr, 6);
                const cleanedSticker = this.copyOutF32(outProbPtr, planeCount);
                const cleanedRim = outRimPtr !== 0 ? this.copyOutF32(outRimPtr, planeCount) : null;
                return {
                    minX: bounds[0],
                    minY: bounds[1],
                    maxX: bounds[2],
                    maxY: bounds[3],
                    area: bounds[4],
                    isDarkBubble: bounds[5] !== 0,
                    cleanedSticker,
                    cleanedRim,
                };
            },
        );
    }

    public extractTightBoundsV4(params: WasmStage3BoundsParams): WasmStage3BoundsResult | null {
        const size = Math.floor(params.size);
        const planeCount = size * size;
        const rgbaBytes = planeCount * 4;
        if (
            !isSupportedGridSize(size) ||
            params.probSticker.length < planeCount ||
            params.guideRgba.byteLength < rgbaBytes
        ) {
            return null;
        }
        const rimInput = params.probOwnRim ?? params.probRim ?? null;
        const neckInput = params.probNeckWall ?? null;
        if (typeof this.exports.ma_stage3_extract_tight_bounds_v4 !== 'function') {
            if (!neckInput) {
                return this.extractTightBubbleBoundsClipped(params);
            }
            throw new Error('bubble_core.wasm ABI v2 is required for ma_stage3_extract_tight_bounds_v4');
        }
        const hasRim = Boolean(rimInput && rimInput.length >= planeCount);
        const hasNeck = Boolean(neckInput && neckInput.length >= planeCount);
        const rimBytes = hasRim ? planeCount * 4 : 0;
        const neckBytes = hasNeck ? planeCount * 4 : 0;
        const vx0 = Math.floor(params.validX0 ?? 0);
        const vy0 = Math.floor(params.validY0 ?? 0);
        const vx1 = Math.floor(params.validX1 ?? size);
        const vy1 = Math.floor(params.validY1 ?? size);
        const probThreshold = params.probThreshold ?? 0.45;
        const marginPx = Math.floor(params.marginPx ?? 3);
        const suppressForeign = params.suppressForeign === false ? 0 : 1;
        const isDarkBubble = params.isDarkBubble ?? 2;
        const invertLuma = params.invertLuma === true ? 1 : 0;

        return this.withAlloc(
            [planeCount * 4, rimBytes, neckBytes, rgbaBytes, planeCount * 4, rimBytes, 6 * 4],
            ([probPtr, rimPtr, neckPtr, rgbaPtr, outProbPtr, outRimPtr, outBoundsPtr]) => {
                this.writeF32(probPtr, params.probSticker, planeCount);
                if (hasRim && rimInput && rimPtr !== 0) {
                    this.writeF32(rimPtr, rimInput, planeCount);
                }
                if (hasNeck && neckInput && neckPtr !== 0) {
                    this.writeF32(neckPtr, neckInput, planeCount);
                }
                this.writeU8(rgbaPtr, params.guideRgba, rgbaBytes);

                const status = this.checkStatus(
                    this.exports.ma_stage3_extract_tight_bounds_v4!(
                        probPtr,
                        rimPtr,
                        neckPtr,
                        rgbaPtr,
                        size * 4,
                        size,
                        invertLuma,
                        isDarkBubble,
                        params.tapX,
                        params.tapY,
                        probThreshold,
                        marginPx,
                        suppressForeign,
                        vx0,
                        vy0,
                        vx1,
                        vy1,
                        outProbPtr,
                        outRimPtr,
                        outBoundsPtr,
                    ),
                    'ma_stage3_extract_tight_bounds_v4',
                );
                if (status !== BUBBLE_STATUS_OK) {
                    return null;
                }
                const bounds = this.copyOutI32(outBoundsPtr, 6);
                const cleanedSticker = this.copyOutF32(outProbPtr, planeCount);
                const cleanedRim = outRimPtr !== 0 ? this.copyOutF32(outRimPtr, planeCount) : null;
                return {
                    minX: bounds[0],
                    minY: bounds[1],
                    maxX: bounds[2],
                    maxY: bounds[3],
                    area: bounds[4],
                    isDarkBubble: bounds[5] !== 0,
                    cleanedSticker,
                    cleanedRim,
                };
            },
        );
    }

    /**
     * Executes C++17 Stage-4 (Fast Guided Filter r=4, Guardrail B-1 selective r=1 sharp rescue,
     * Guardrail B-2 equal-luma fgFloor, R10 dynamic spike shaving, AA-preserving hole fill,
     * and optional 3-pass O(1) contour drop-shadow compositing into straight-alpha output).
     *
     * Returns straight-alpha RGBA bytes (`cropW * cropH * 4`) with all 4 corners cleared.
     */
    public applyGuidedStickerCutoutDualClipped(params: WasmGuidedCutoutDualParams): Uint8ClampedArray {
        const srcW = Math.floor(params.srcW);
        const srcH = Math.floor(params.srcH);
        const cropW = Math.floor(params.cropW);
        const cropH = Math.floor(params.cropH);
        const gridSize = Math.floor(params.gridSize);
        const planeCount = gridSize * gridSize;
        const srcBytes = srcW * srcH * 4;
        const outBytes = cropW * cropH * 4;
        if (
            srcW <= 0 ||
            srcH <= 0 ||
            cropW <= 0 ||
            cropH <= 0 ||
            !isSupportedGridSize(gridSize) ||
            params.srcRgba.byteLength < srcBytes ||
            params.probSticker.length < planeCount
        ) {
            throw new Error('Invalid arguments to applyGuidedStickerCutoutDualClipped');
        }
        const hasRim = Boolean(params.probRim && params.probRim.length >= planeCount);
        const rimBytes = hasRim ? planeCount * 4 : 0;
        const validW = Math.floor(params.validW ?? srcW);
        const validH = Math.floor(params.validH ?? srcH);

        return this.withAlloc(
            [srcBytes, planeCount * 4, rimBytes, outBytes],
            ([srcPtr, probPtr, rimPtr, outPtr]) => {
                this.writeU8(srcPtr, params.srcRgba, srcBytes);
                this.writeF32(probPtr, params.probSticker, planeCount);
                if (hasRim && params.probRim && rimPtr !== 0) {
                    this.writeF32(rimPtr, params.probRim, planeCount);
                }
                const status = this.checkStatus(
                    this.exports.ma_unet_apply_guided_cutout_dual_clipped(
                        srcPtr,
                        srcW,
                        srcH,
                        srcW * 4,
                        probPtr,
                        rimPtr,
                        gridSize,
                        params.roiX,
                        params.roiY,
                        params.roiSpan,
                        Math.floor(params.cropX),
                        Math.floor(params.cropY),
                        cropW,
                        cropH,
                        validW,
                        validH,
                        params.isDarkBubble ? 1 : 0,
                        params.dropShadow ? 1 : 0,
                        params.invertLuma === true ? 1 : 0,
                        outPtr,
                        cropW * 4,
                    ),
                    'ma_unet_apply_guided_cutout_dual_clipped',
                );
                if (status !== BUBBLE_STATUS_OK) {
                    throw new Error(`ma_unet_apply_guided_cutout_dual_clipped failed with status ${status}`);
                }
                return this.copyOutU8Clamped(outPtr, outBytes);
            },
        );
    }

    public refineAlphaStage4Dual(
        guideLuma01: Float32Array,
        upsampledP: Float32Array | null,
        upsampledRim: Float32Array | null,
        alphaU8: Uint8Array,
        width: number,
        height: number,
        isDarkBubble: boolean,
    ): Uint8Array {
        const w = Math.floor(width);
        const h = Math.floor(height);
        const n = w * h;
        if (w <= 0 || h <= 0 || guideLuma01.length < n || alphaU8.length < n) {
            return new Uint8Array(alphaU8);
        }
        const pBytes = upsampledP && upsampledP.length >= n ? n * 4 : 0;
        const rimBytes = upsampledRim && upsampledRim.length >= n ? n * 4 : 0;
        return this.withAlloc([n * 4, pBytes, rimBytes, n], ([guidePtr, pPtr, rimPtr, alphaPtr]) => {
            this.writeF32(guidePtr, guideLuma01, n);
            if (pPtr !== 0 && upsampledP) this.writeF32(pPtr, upsampledP, n);
            if (rimPtr !== 0 && upsampledRim) this.writeF32(rimPtr, upsampledRim, n);
            this.writeU8(alphaPtr, alphaU8, n);
            const status = this.checkStatus(
                this.exports.ma_unet_refine_alpha_dual(
                    guidePtr,
                    pPtr,
                    rimPtr,
                    w,
                    h,
                    isDarkBubble ? 1 : 0,
                    alphaPtr,
                ),
                'ma_unet_refine_alpha_dual',
            );
            if (status !== BUBBLE_STATUS_OK) {
                throw new Error(`ma_unet_refine_alpha_dual failed with status ${status}`);
            }
            return this.copyOutU8(alphaPtr, n);
        });
    }

    public guidedFilterSnap(
        guideLuma01: Float32Array,
        prob: Float32Array,
        width: number,
        height: number,
        radius = 4,
        eps = 1e-3,
    ): Uint8Array {
        const w = Math.floor(width);
        const h = Math.floor(height);
        const n = w * h;
        if (w <= 0 || h <= 0 || guideLuma01.length < n || prob.length < n) {
            return new Uint8Array(Math.max(0, n));
        }
        return this.withAlloc([n * 4, n * 4, n], ([guidePtr, probPtr, outPtr]) => {
            this.writeF32(guidePtr, guideLuma01, n);
            this.writeF32(probPtr, prob, n);
            const status = this.checkStatus(
                this.exports.ma_unet_guided_filter_snap(guidePtr, probPtr, w, h, Math.floor(radius), eps, outPtr),
                'ma_unet_guided_filter_snap',
            );
            if (status !== BUBBLE_STATUS_OK) {
                throw new Error(`ma_unet_guided_filter_snap failed with status ${status}`);
            }
            return this.copyOutU8(outPtr, n);
        });
    }

    public supportsAreaResample(): boolean {
        return (
            typeof this.exports.ma_bubble_resample_area_rgba_strip === 'function' &&
            typeof this.exports.ma_bubble_resample_area_rgba_square_roi === 'function'
        );
    }

    /**
     * Deterministic 64-bit integer box/area (downscale) / identity / bilinear (upscale)
     * RGBA strip resampler in WASM (`0 LSB` bit-identical across Chromium, WebKit, Node, and Native C++17).
     */
    public resampleAreaRgbaStrip(params: WasmResampleAreaStripParams): Uint8ClampedArray {
        const fn = this.exports.ma_bubble_resample_area_rgba_strip;
        if (typeof fn !== 'function') {
            throw new Error('bubble_core.wasm does not export ma_bubble_resample_area_rgba_strip');
        }
        const srcW = Math.floor(params.srcW);
        const srcH = Math.floor(params.srcH);
        const srcYOffset = Math.floor(params.srcYOffset ?? 0);
        const fullSrcH = Math.floor(params.fullSrcH ?? srcH);
        const dstW = Math.floor(params.dstW);
        const fullDstH = Math.floor(params.fullDstH);
        const dstY0 = Math.floor(params.dstY0 ?? 0);
        const dstY1 = Math.floor(params.dstY1 ?? fullDstH);
        const sliceH = dstY1 - dstY0;
        const srcBytes = srcW * srcH * 4;
        const outBytes = dstW * sliceH * 4;
        if (
            srcW <= 0 ||
            srcH <= 0 ||
            dstW <= 0 ||
            fullDstH <= 0 ||
            sliceH <= 0 ||
            params.srcRgba.byteLength < srcBytes
        ) {
            throw new Error('Invalid arguments to resampleAreaRgbaStrip');
        }
        return this.withAlloc([srcBytes, outBytes], ([srcPtr, outPtr]) => {
            this.writeU8(srcPtr, params.srcRgba, srcBytes);
            const status = this.checkStatus(
                fn(
                    srcPtr,
                    srcW,
                    srcH,
                    srcW * 4,
                    srcYOffset,
                    fullSrcH,
                    dstW,
                    fullDstH,
                    dstY0,
                    dstY1,
                    outPtr,
                    dstW * 4,
                ),
                'ma_bubble_resample_area_rgba_strip',
            );
            if (status !== BUBBLE_STATUS_OK) {
                throw new Error(`ma_bubble_resample_area_rgba_strip failed with status ${status}`);
            }
            if (params.outDst) {
                const view = new Uint8ClampedArray(this.exports.memory.buffer, outPtr, outBytes);
                params.outDst.set(view, dstY0 * dstW * 4);
                return params.outDst;
            }
            return this.copyOutU8Clamped(outPtr, outBytes);
        });
    }

    /**
     * Deterministic 64-bit integer square-ROI RGBA resampler with exact off-page padding
     * (`0 LSB` bit-identical across Chromium, WebKit, Node, and Native C++17).
     */
    public resampleAreaRgbaSquareRoi(params: WasmResampleSquareRoiParams): Uint8ClampedArray {
        const fn = this.exports.ma_bubble_resample_area_rgba_square_roi;
        if (typeof fn !== 'function') {
            throw new Error('bubble_core.wasm does not export ma_bubble_resample_area_rgba_square_roi');
        }
        const srcW = Math.floor(params.srcW);
        const srcH = Math.floor(params.srcH);
        const srcYOffset = Math.floor(params.srcYOffset ?? 0);
        const roiX = Math.floor(params.roiX);
        const roiY = Math.floor(params.roiY);
        const roiSpan = Math.floor(params.roiSpan);
        const hdX = Math.floor(params.hdX);
        const hdY = Math.floor(params.hdY);
        const hdW = Math.floor(params.hdW);
        const hdH = Math.floor(params.hdH);
        const dstSize = Math.floor(params.dstSize);
        const dstY0 = Math.floor(params.dstY0 ?? 0);
        const dstY1 = Math.floor(params.dstY1 ?? dstSize);
        const sliceH = dstY1 - dstY0;
        const hasSrc = Boolean(params.srcRgba && srcW > 0 && srcH > 0 && hdW > 0 && hdH > 0);
        const srcBytes = hasSrc ? srcW * srcH * 4 : 0;
        const outBytes = dstSize * sliceH * 4;
        if (dstSize <= 0 || roiSpan <= 0 || sliceH <= 0 || (hasSrc && params.srcRgba!.byteLength < srcBytes)) {
            throw new Error('Invalid arguments to resampleAreaRgbaSquareRoi');
        }
        const padR = (params.padR ?? 255) & 0xff;
        const padG = (params.padG ?? 255) & 0xff;
        const padB = (params.padB ?? 255) & 0xff;

        return this.withAlloc([srcBytes, outBytes], ([srcPtr, outPtr]) => {
            if (hasSrc && srcPtr !== 0 && params.srcRgba) {
                this.writeU8(srcPtr, params.srcRgba, srcBytes);
            }
            const status = this.checkStatus(
                fn(
                    srcPtr,
                    hasSrc ? srcW : 0,
                    hasSrc ? srcH : 0,
                    hasSrc ? srcW * 4 : 0,
                    srcYOffset,
                    roiX,
                    roiY,
                    roiSpan,
                    hdX,
                    hdY,
                    hasSrc ? hdW : 0,
                    hasSrc ? hdH : 0,
                    dstSize,
                    dstY0,
                    dstY1,
                    padR,
                    padG,
                    padB,
                    outPtr,
                    dstSize * 4,
                ),
                'ma_bubble_resample_area_rgba_square_roi',
            );
            if (status !== BUBBLE_STATUS_OK) {
                throw new Error(`ma_bubble_resample_area_rgba_square_roi failed with status ${status}`);
            }
            if (params.outDst) {
                const view = new Uint8ClampedArray(this.exports.memory.buffer, outPtr, outBytes);
                params.outDst.set(view, dstY0 * dstSize * 4);
                return params.outDst;
            }
            return this.copyOutU8Clamped(outPtr, outBytes);
        });
    }
}

function toArrayBufferSlice(bytes: ArrayBuffer | Uint8Array): ArrayBuffer {
    if (bytes instanceof ArrayBuffer) return bytes;
    if (bytes.byteOffset === 0 && bytes.byteLength === bytes.buffer.byteLength) {
        return bytes.buffer as ArrayBuffer;
    }
    return bytes.buffer.slice(bytes.byteOffset, bytes.byteOffset + bytes.byteLength) as ArrayBuffer;
}

/** Instantiates `BubbleCoreWasm` directly from raw `.wasm` bytes (Node tests & Worker init). */
export async function instantiateBubbleCoreWasmFromBytes(
    bytes: ArrayBuffer | Uint8Array,
): Promise<BubbleCoreWasm> {
    const buffer = toArrayBufferSlice(bytes);
    const { instance } = await WebAssembly.instantiate(buffer, {});
    return new BubbleCoreWasm(instance);
}

/**
 * Instantiates `BubbleCoreWasm` from a same-origin `Response`, preferring
 * `WebAssembly.instantiateStreaming` and seamlessly falling back to
 * `arrayBuffer() -> WebAssembly.instantiate` if streaming fails.
 */
export async function instantiateBubbleCoreWasmFromResponse(response: Response): Promise<BubbleCoreWasm> {
    if (!response.ok) {
        throw new Error(`Failed to fetch bubble_core.wasm (HTTP ${response.status})`);
    }
    if (typeof WebAssembly.instantiateStreaming === 'function') {
        const fallbackClone = typeof response.clone === 'function' ? response.clone() : null;
        try {
            const { instance } = await WebAssembly.instantiateStreaming(response, {});
            return new BubbleCoreWasm(instance);
        } catch {
            if (fallbackClone) {
                const buf = await fallbackClone.arrayBuffer();
                return instantiateBubbleCoreWasmFromBytes(buf);
            }
        }
    }
    const buf = await response.arrayBuffer();
    return instantiateBubbleCoreWasmFromBytes(buf);
}

/**
 * Loads `bubble_core.wasm` from a validated same-origin static URL ending with
 * `/models/bubble_core.wasm` (never accesses `/api/` or dynamic page URLs).
 */
export async function loadBubbleCoreWasmFromUrl(wasmUrl: string): Promise<BubbleCoreWasm> {
    if (typeof wasmUrl !== 'string' || wasmUrl.length === 0) {
        throw new Error('Rejected non-allowlisted bubble WASM URL');
    }
    const loc =
        (typeof window !== 'undefined' ? window.location : undefined) ??
        (typeof self !== 'undefined' ? self.location : undefined) ??
        (typeof globalThis !== 'undefined' ? (globalThis as { location?: Location }).location : undefined) ??
        null;
    const baseHref =
        loc && typeof loc.href === 'string' && loc.href.length > 0
            ? loc.href
            : loc && typeof loc.origin === 'string' && loc.origin.length > 0 && loc.origin !== 'null'
              ? loc.origin
              : undefined;
    let parsed: URL;
    try {
        parsed = baseHref ? new URL(wasmUrl, baseHref) : new URL(wasmUrl);
    } catch {
        throw new Error('Rejected non-allowlisted bubble WASM URL');
    }
    if (loc) {
        if (
            !loc.origin ||
            loc.origin === 'null' ||
            parsed.origin === 'null' ||
            parsed.origin !== loc.origin ||
            !parsed.pathname.endsWith('/models/bubble_core.wasm') ||
            Boolean(parsed.search) ||
            Boolean(parsed.hash)
        ) {
            throw new Error('Rejected non-allowlisted bubble WASM URL');
        }
    } else if (
        (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') ||
        !parsed.pathname.endsWith('/models/bubble_core.wasm') ||
        Boolean(parsed.search) ||
        Boolean(parsed.hash)
    ) {
        throw new Error('Rejected non-allowlisted bubble WASM URL');
    }
    if (typeof fetch !== 'function') {
        throw new Error('fetch is unavailable for bubble_core.wasm');
    }
    const response = await fetch(parsed.href, {
        method: 'GET',
        credentials: 'same-origin',
        cache: 'default',
    });
    return instantiateBubbleCoreWasmFromResponse(response);
}

if (isBrowserWindowScope()) {
    const diagProviders = ensureReaderDiagProviders();
    if (diagProviders) {
        diagProviders.wasmMemoryBytes = readTrackedWasmMemoryBytes;
    }
}
