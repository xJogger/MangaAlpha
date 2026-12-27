/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// INVARIANT(§6.9)

import {
    instantiateBubbleCoreWasmFromBytes,
    isWasmOomError,
    registerBubbleWorkerWasmDiagReader,
    untrackBubbleCoreWasmForDiag,
    WasmOomError,
    type BubbleCoreWasm,
} from './BubbleCoreWasm.ts';
import type {
    BubbleCandidate,
    BubbleDetector,
    BubbleDetectorOptions,
    BubbleDetectorProvider,
    BubbleDisplayStyle,
    BubbleKind,
    BubbleReadingDirection,
    BubbleRect,
} from './BubbleDetectorTypes.ts';
import {
    BUBBLE_DETECTOR_VERSION,
    isBubbleZoomHardwareSupported,
    MABM_INPUT_SIZE,
} from './BubbleDetectorTypes.ts';
import {
    clampBubbleRect,
    clientToNatural,
    computeTapCenteredLocalRoi,
    dedupeBubbles,
    findBubbleAt,
    sortBubbles,
} from './BubbleGeometry.ts';
import {
    getLoadedBubbleModelBytes,
    getLoadedBubbleModelHeader,
    getLoadedBubbleWasmBytes,
    loadBubbleModelAsset,
    loadBubbleWasmAsset,
    preloadBubbleModelAsset as preloadStaticAssets,
    resolveSameOriginWasmUrl,
} from './BubbleModelAssetLoader.ts';
import {
    computeNaturalStickerRoi,
    MAX_WALL_HIT_EXPANSION_HOPS,
    renderNaturalBubbleSticker,
    selectRefinedStage1TapBox,
    shouldRefineOffCenterMultiLobeStage1TapBox,
    type NaturalStickerRoi,
    type StickerRgbaTint,
} from './NaturalBubbleStickerEngine.ts';
import type { ReaderCustomFilterLike } from './ReaderFilterTypes.ts';

export { isBubbleZoomHardwareSupported };

export type BubbleDetectionPriority = 'high' | 'low';

export interface BubbleDetectionRequestOptions extends BubbleDetectorOptions {
    priority?: BubbleDetectionPriority;
    signal?: AbortSignal;
    longSide?: number;
    /** Explicit manual local loupe fallback (true only for user long-press/right-click/hotkey). */
    allowFallback?: boolean;
}

export interface UnfilteredPageSource {
    unfilteredSrc: string;
    /** Already-decoded in-memory unfiltered bitmap captured from the page before `overrideSrc` swaps in. */
    unfilteredBitmap?: ImageBitmap | null;
    naturalWidth: number;
    naturalHeight: number;
    hasBakedOverride: boolean;
    hasInvert: boolean;
    customFilter?: ReaderCustomFilterLike | null;
}

type ReadableImageSource = HTMLImageElement | ImageBitmap;

function getReadableSourceDims(source: ReadableImageSource): { width: number; height: number } {
    if ('naturalWidth' in source) {
        return { width: source.naturalWidth, height: source.naturalHeight };
    }
    return { width: source.width, height: source.height };
}

const UNFILTERED_REGISTRY_GLOBAL_KEY = '__mangaalphaUnfilteredPageSources';
export const MAX_UNFILTERED_DECODE_CACHE = 8;

/** R8-c single-tap neural-gated Tier-2 rescue minimum score (v4.5.0-rc: admits Tier-2 text clusters >= 0.34 with interior hit, rejects Tier-3 0.20). */
export const SINGLE_TAP_TIER2_RESCUE_MIN_SCORE = 0.34;

/** 4A long-press / right-click local candidate minimum score (strictly > 0.20 to exclude 0.20 synthetic fallback boxes, aligned with Android onLongPress). */
export const LONG_PRESS_LOCAL_CANDIDATE_MIN_SCORE = 0.20;

/** Stage-2 (R6) Hop-2 slender-strip minimum aspect ratio (`max(w/h, h/w) >= 2.2`). */
export const R6_SECOND_HOP_MIN_ASPECT = 2.2;

/** Stage-2 (R6) post-expansion max effective mask area growth ratio (`> 2.35x` trips breaker). */
export const R6_MAX_AREA_GROWTH_RATIO = 2.35;

/** Stage-2 (R6) half-panel swallow width ratio threshold (`w > 0.62 * pageW && h > 0.42 * pageH`). */
export const R6_PANEL_SWALLOW_MAX_W_RATIO = 0.62;

/** Stage-2 (R6) half-panel swallow height ratio threshold (`w > 0.62 * pageW && h > 0.42 * pageH`). */
export const R6_PANEL_SWALLOW_MAX_H_RATIO = 0.42;

/** Session circuit-breaker threshold: 2 consecutive sticker timeouts (> 6000ms) disable for session. */
export const MAX_CONSECUTIVE_STICKER_TIMEOUTS = 2;

interface UnfilteredDecodeEntry {
    img: HTMLImageElement | null;
    promise: Promise<HTMLImageElement | null>;
}

const unfilteredDecodeCache = new Map<string, UnfilteredDecodeEntry>();

let bubbleMagnifierEnabledState = false;
const bubbleEnabledListeners = new Set<(enabled: boolean) => void>();

// Runtime session circuit breaker (trips on WASM load failure, OOM, or 2 consecutive sticker timeouts > 6000ms).
let sessionCircuitBroken = false;
let sessionCircuitReason = '';
let consecutiveStickerTimeouts = 0;

// Lightweight main-thread WASM instance (Stage-1 only, NO .mabm loaded) for sync click hit-tests.
let mainThreadWasm: BubbleCoreWasm | null = null;
let mainThreadWasmInitPromise: Promise<BubbleCoreWasm | null> | null = null;

export function isBubbleSessionCircuitBroken(): boolean {
    return sessionCircuitBroken;
}

export function getBubbleSessionCircuitReason(): string {
    return sessionCircuitReason;
}

export function tripBubbleSessionCircuitBreaker(reason = 'runtime-fault'): void {
    if (sessionCircuitBroken) return;
    sessionCircuitBroken = true;
    sessionCircuitReason = reason;
    if (mainThreadWasm) {
        untrackBubbleCoreWasmForDiag(mainThreadWasm);
        try {
            mainThreadWasm.freeArena();
            mainThreadWasm.freeModel();
        } catch {
            // Ignore WASM teardown failures while tripping circuit breaker.
        }
    }
    mainThreadWasm = null;
    mainThreadWasmInitPromise = null;
    setBubbleMagnifierEnabled(false);
    cancelBubbleDetection();
}

export function recordStickerRenderOutcome(timedOut: boolean): void {
    if (!timedOut) {
        consecutiveStickerTimeouts = 0;
        return;
    }
    consecutiveStickerTimeouts += 1;
    if (consecutiveStickerTimeouts >= MAX_CONSECUTIVE_STICKER_TIMEOUTS) {
        tripBubbleSessionCircuitBreaker('consecutive-sticker-timeout');
    }
}

export function canUseBubbleMagnifier(): boolean {
    return isBubbleZoomHardwareSupported() && !sessionCircuitBroken;
}

/** Test-only helper to reset circuit breaker & timeout counters between unit tests. */
export function resetBubbleSessionCircuitBreakerForTests(): void {
    sessionCircuitBroken = false;
    sessionCircuitReason = '';
    consecutiveStickerTimeouts = 0;
}

/** Test-only helper to inject a pre-instantiated `BubbleCoreWasm` for sync click hit-test unit tests. */
export function setMainThreadWasmForTests(wasm: BubbleCoreWasm | null): void {
    mainThreadWasm = wasm;
    mainThreadWasmInitPromise = null;
}

/** Test-only helper to inspect whether the main-thread WASM instance has been released. */
export function getMainThreadWasmForTests(): BubbleCoreWasm | null {
    return mainThreadWasm;
}

/** Returns true once the lightweight main-thread WASM instance is instantiated and ready for sync probes. */
export function isMainThreadWasmReady(): boolean {
    return mainThreadWasm !== null && canUseBubbleMagnifier();
}

/** Triggers non-blocking warmup of the lightweight main-thread WASM instance (0 network when unsupported). */
export function warmMainThreadWasm(): Promise<BubbleCoreWasm | null> {
    return ensureMainThreadWasm();
}

function ensureMainThreadWasm(): Promise<BubbleCoreWasm | null> {
    if (!canUseBubbleMagnifier()) return Promise.resolve(null);
    if (mainThreadWasm) return Promise.resolve(mainThreadWasm);
    if (mainThreadWasmInitPromise) return mainThreadWasmInitPromise;
    mainThreadWasmInitPromise = (async () => {
        try {
            const bytes = getLoadedBubbleWasmBytes() ?? (await loadBubbleWasmAsset());
            if (!bytes) {
                if (typeof window !== 'undefined' && typeof fetch === 'function') {
                    tripBubbleSessionCircuitBreaker('wasm-load-failed');
                }
                return null;
            }
            const instance = await instantiateBubbleCoreWasmFromBytes(bytes);
            if (!canUseBubbleMagnifier()) {
                try {
                    instance.freeArena();
                    instance.freeModel();
                } catch {
                    // Ignore teardown failures after mid-flight circuit breaker trip.
                }
                return null;
            }
            mainThreadWasm = instance;
            return instance;
        } catch {
            tripBubbleSessionCircuitBreaker('wasm-instantiate-failed');
            return null;
        } finally {
            mainThreadWasmInitPromise = null;
        }
    })();
    return mainThreadWasmInitPromise;
}

/**
 * Ensures `mainThreadWasm` is instantiated from already-fetched `.wasm` bytes in real
 * browsers (zero extra network fetch) so 1:1 `<canvas>` pixel extraction can immediately
 * delegate deterministic resampling into C++17/WASM without tripping mock Node tests.
 */
async function ensureMainThreadWasmFromBytes(wasmBytes: Uint8Array | null): Promise<BubbleCoreWasm | null> {
    if (mainThreadWasm) return mainThreadWasm;
    if (!wasmBytes || wasmBytes.byteLength < 8 || !canUseBubbleMagnifier()) return null;
    if (typeof HTMLCanvasElement === 'undefined') return null;
    if (mainThreadWasmInitPromise) return mainThreadWasmInitPromise;
    try {
        const instance = await instantiateBubbleCoreWasmFromBytes(wasmBytes);
        if (!canUseBubbleMagnifier()) {
            try {
                instance.freeArena();
                instance.freeModel();
            } catch {
                // Ignore teardown failures.
            }
            return null;
        }
        if (!mainThreadWasm) {
            mainThreadWasm = instance;
        }
        return mainThreadWasm;
    } catch {
        return null;
    }
}

/**
 * Non-blocking warmup of `bubble_core.wasm` + `bubble_micro_unet_v2.mabm` + lightweight
 * main-thread WASM instance once the user enables bubble magnification on supported hardware.
 * Guaranteed 0 network requests when `!canUseBubbleMagnifier()`.
 */
export function preloadBubbleModelAsset(): void {
    if (!canUseBubbleMagnifier()) return;
    preloadStaticAssets();
    void ensureMainThreadWasm();
}

/**
 * Current runtime bubble-magnifier enabled state (`bubbleSettings.enabled && canUseBubbleMagnifier()`),
 * used by `SpinnerImage` to gate `ImageBitmap` capture with zero idle memory overhead.
 */
export function isBubbleMagnifierEnabled(): boolean {
    return bubbleMagnifierEnabledState;
}

/**
 * Broadcasts `bubbleSettings.enabled` changes to mounted page images.
 * Turning the feature off immediately clears the offscreen unfiltered decode LRU
 * and notifies every mounted `SpinnerImage` to `.close()` its `ImageBitmap`.
 */
export function setBubbleMagnifierEnabled(enabled: boolean): void {
    const next = Boolean(enabled) && canUseBubbleMagnifier();
    const changed = next !== bubbleMagnifierEnabledState;
    bubbleMagnifierEnabledState = next;
    if (!next) {
        unfilteredDecodeCache.clear();
        clearStage3PrewarmVerdict();
        lastSyncBandCache = null;
    }
    if (!changed && (next || !sessionCircuitBroken)) return;
    for (const listener of Array.from(bubbleEnabledListeners)) {
        try {
            listener(next);
        } catch {
            // Isolate listener errors so all mounted images still release resources.
        }
    }
}

export function subscribeBubbleMagnifierEnabled(
    listener: (enabled: boolean) => void,
): () => void {
    bubbleEnabledListeners.add(listener);
    return () => {
        bubbleEnabledListeners.delete(listener);
    };
}

/** Test hook: inspect offscreen unfiltered decode LRU size. */
export function getUnfilteredDecodeCacheSizeForTests(): number {
    return unfilteredDecodeCache.size;
}

function isInMemoryImageUrl(url: string | undefined | null): url is string {
    return typeof url === 'string' && (url.startsWith('blob:') || url.startsWith('data:'));
}

/**
 * Shared WeakMap registry populated by `SpinnerImage.tsx` with the already-in-memory
 * unfiltered `blob:` page URL (`Rev44-P1-2`), decoupling bubble detection and cutout
 * segmentation from baked `overrideSrc` filters with zero extra network requests.
 */
export function getUnfilteredPageSourceRegistry(): WeakMap<HTMLImageElement, UnfilteredPageSource> {
    const holder = globalThis as Record<string, unknown>;
    const existing = holder[UNFILTERED_REGISTRY_GLOBAL_KEY];
    if (existing instanceof WeakMap) {
        return existing as WeakMap<HTMLImageElement, UnfilteredPageSource>;
    }
    const created = new WeakMap<HTMLImageElement, UnfilteredPageSource>();
    holder[UNFILTERED_REGISTRY_GLOBAL_KEY] = created;
    return created;
}

export function registerUnfilteredPageSource(
    img: HTMLImageElement,
    source: UnfilteredPageSource,
): void {
    if (!img) return;
    getUnfilteredPageSourceRegistry().set(img, source);
}

export function getUnfilteredPageSource(img: HTMLImageElement): UnfilteredPageSource | null {
    if (!img) return null;
    return getUnfilteredPageSourceRegistry().get(img) ?? null;
}

export function clearUnfilteredPageSource(img: HTMLImageElement): void {
    if (!img) return;
    getUnfilteredPageSourceRegistry().delete(img);
}

function getCurrentImgSrc(img: HTMLImageElement): string {
    const attrSrc = typeof img.getAttribute === 'function' ? img.getAttribute('src') : null;
    return attrSrc || img.src || img.currentSrc || '';
}

function decodeInMemoryBlobImage(url: string): UnfilteredDecodeEntry | null {
    if (!isInMemoryImageUrl(url) || typeof Image === 'undefined') return null;
    const cached = unfilteredDecodeCache.get(url);
    if (cached) {
        unfilteredDecodeCache.delete(url);
        unfilteredDecodeCache.set(url, cached);
        return cached;
    }
    const entry: UnfilteredDecodeEntry = {
        img: null,
        promise: Promise.resolve(null),
    };
    entry.promise = new Promise<HTMLImageElement | null>((resolve) => {
        try {
            const offscreen = new Image();
            offscreen.decoding = 'async';
            let settled = false;
            const finish = (ok: boolean) => {
                if (settled) return;
                settled = true;
                offscreen.onload = null;
                offscreen.onerror = null;
                if (ok && offscreen.naturalWidth > 0 && offscreen.naturalHeight > 0) {
                    entry.img = offscreen;
                    resolve(offscreen);
                } else {
                    if (unfilteredDecodeCache.get(url) === entry) {
                        unfilteredDecodeCache.delete(url);
                    }
                    resolve(null);
                }
            };
            offscreen.onload = () => finish(true);
            offscreen.onerror = () => finish(false);
            offscreen.src = url;
            if (offscreen.complete && offscreen.naturalWidth > 0 && offscreen.naturalHeight > 0) {
                finish(true);
            }
        } catch {
            if (unfilteredDecodeCache.get(url) === entry) {
                unfilteredDecodeCache.delete(url);
            }
            resolve(null);
        }
    });
    unfilteredDecodeCache.set(url, entry);
    while (unfilteredDecodeCache.size > MAX_UNFILTERED_DECODE_CACHE) {
        const oldest = unfilteredDecodeCache.keys().next().value;
        if (oldest === undefined) break;
        unfilteredDecodeCache.delete(oldest);
    }
    return entry;
}

export function warmUnfilteredImage(img: HTMLImageElement): void {
    const meta = getUnfilteredPageSource(img);
    if (!meta || !meta.hasBakedOverride) return;
    if (meta.unfilteredBitmap && meta.unfilteredBitmap.width > 0 && meta.unfilteredBitmap.height > 0) return;
    if (!isInMemoryImageUrl(meta.unfilteredSrc)) return;
    if (meta.unfilteredSrc === getCurrentImgSrc(img)) return;
    decodeInMemoryBlobImage(meta.unfilteredSrc);
}

export function getDecodedUnfilteredImageSync(img: HTMLImageElement): ReadableImageSource | null {
    const meta = getUnfilteredPageSource(img);
    if (!meta || !meta.hasBakedOverride) return null;
    if (meta.unfilteredBitmap && meta.unfilteredBitmap.width > 0 && meta.unfilteredBitmap.height > 0) {
        return meta.unfilteredBitmap;
    }
    if (!isInMemoryImageUrl(meta.unfilteredSrc)) return null;
    if (meta.unfilteredSrc === getCurrentImgSrc(img)) return null;
    const entry = unfilteredDecodeCache.get(meta.unfilteredSrc);
    if (entry?.img && entry.img.complete && entry.img.naturalWidth > 0 && entry.img.naturalHeight > 0) {
        return entry.img;
    }
    return null;
}

async function resolveUnfilteredImage(
    img: HTMLImageElement,
): Promise<{ sourceImg: ReadableImageSource; isUnfilteredOverride: boolean }> {
    const syncImg = getDecodedUnfilteredImageSync(img);
    if (syncImg) {
        return { sourceImg: syncImg, isUnfilteredOverride: true };
    }
    const meta = getUnfilteredPageSource(img);
    if (!meta || !meta.hasBakedOverride || !isInMemoryImageUrl(meta.unfilteredSrc)) {
        return { sourceImg: img, isUnfilteredOverride: false };
    }
    if (meta.unfilteredSrc === getCurrentImgSrc(img)) {
        return { sourceImg: img, isUnfilteredOverride: false };
    }
    const entry = decodeInMemoryBlobImage(meta.unfilteredSrc);
    if (!entry) {
        return { sourceImg: img, isUnfilteredOverride: false };
    }
    const decoded = await entry.promise;
    if (decoded && decoded.naturalWidth > 0 && decoded.naturalHeight > 0) {
        return { sourceImg: decoded, isUnfilteredOverride: true };
    }
    return { sourceImg: img, isUnfilteredOverride: false };
}

export function scaleRectBetweenSpaces(
    rect: BubbleRect,
    scaleX: number,
    scaleY: number,
): BubbleRect {
    if (scaleX === 1 && scaleY === 1) return rect;
    return {
        x: rect.x * scaleX,
        y: rect.y * scaleY,
        w: rect.w * scaleX,
        h: rect.h * scaleY,
    };
}

export interface BubbleBand {
    index: number;
    sx: number;
    sy: number;
    sw: number;
    sh: number;
}

export class BubbleSupersededError extends Error {
    constructor(message = 'Bubble detection superseded') {
        super(message);
        this.name = 'BubbleSupersededError';
    }
}

class BubbleWorkerTimeoutError extends Error {
    constructor(message = 'Bubble detection timed out') {
        super(message);
        this.name = 'BubbleWorkerTimeoutError';
    }
}

class BubbleWasmLoadError extends Error {
    constructor(message = 'Failed to load bubble_core.wasm') {
        super(message);
        this.name = 'BubbleWasmLoadError';
    }
}

function isSupersededError(error: unknown): boolean {
    return (
        error instanceof BubbleSupersededError ||
        (error instanceof Error && error.name === 'BubbleSupersededError')
    );
}

interface WorkerDetectRequest {
    width: number;
    height: number;
    rgbaBuffer: ArrayBuffer;
    options: BubbleDetectorOptions;
    wasmBytes?: Uint8Array | null;
    wasmUrl?: string | null;
    seed?: { x: number; y: number; workScale?: number; allowFallback?: boolean };
}

export interface NaturalStickerResult {
    rgbaBuffer: ArrayBuffer;
    width: number;
    height: number;
    tightWidth: number;
    tightHeight: number;
    padLeft: number;
    padTop: number;
    padRight: number;
    padBottom: number;
    tightNaturalRect: BubbleRect;
    usedNeuralModel: boolean;
}

export interface NaturalStickerRequestOptions {
    bubbleRect: BubbleRect;
    tapPoint?: { x: number; y: number } | null;
    bubbleKind?: BubbleKind;
    /** Target pixel scale (CSS zoom * contentScale * dpr) for crisp HD crop extraction. */
    targetPixelScale?: number;
    /** Optional color filter applied ONLY to sticker foreground pixels (`Rev44-P1-2`). */
    colorFilter?: ReaderCustomFilterLike | null;
    rgbaTint?: StickerRgbaTint | null;
    shadowEnabled?: boolean;
    shadowBlurRadius?: number;
    shadowOffsetY?: number;
    shadowOpacity?: number;
    devicePixelRatio?: number;
    /** True ONLY for explicit manual local loupe (long-press / right-click / hotkey). */
    allowManualFallback?: boolean;
    /** When true, bypasses CV box framing and runs a single bounded tap-centered neural ROI pass. */
    forceTapCenteredRoi?: boolean;
    /** When true, rejects classic 256 fallback masks and accepts ONLY neural MicroUNet outputs. */
    requireNeuralModel?: boolean;
    /** When true, skips the secondary tapRoi pass after a clean non-bloated primary rejection (halves C6 prewarm latency). */
    singlePassOnly?: boolean;
    signal?: AbortSignal;
}

interface WorkerStickerRequest {
    cacheKey: string;
    modelRgbaBuffer: ArrayBuffer;
    hdRgbaBuffer: ArrayBuffer;
    hdPixelWidth: number;
    hdPixelHeight: number;
    roi: NaturalStickerRoi;
    bubbleKind?: BubbleKind;
    colorFilter?: ReaderCustomFilterLike | null;
    rgbaTint?: StickerRgbaTint | null;
    shadowEnabled?: boolean;
    devicePixelRatio?: number;
    allowExpand?: boolean;
    allowManualFallback?: boolean;
    invertLuma?: boolean;
    modelBytes: Uint8Array | null;
    wasmBytes: Uint8Array | null;
    wasmUrl: string | null;
}

export interface Stage3VerdictResult {
    tightNaturalRect: BubbleRect;
    usedNeuralModel: boolean;
}

export interface Stage3VerdictRequestOptions {
    bubbleRect: BubbleRect;
    tapPoint?: { x: number; y: number } | null;
    bubbleKind?: BubbleKind;
    /** When true, bypasses CV box framing and runs a single bounded tap-centered neural ROI pass. */
    forceTapCenteredRoi?: boolean;
    /** When true, rejects classic 256 fallback masks and accepts ONLY neural MicroUNet outputs. */
    requireNeuralModel?: boolean;
    /** When true, skips the secondary tapRoi pass after a clean non-bloated primary rejection (halves C6 prewarm latency). */
    singlePassOnly?: boolean;
    signal?: AbortSignal;
}

interface WorkerStage3ProbeRequest {
    cacheKey: string;
    modelRgbaBuffer: ArrayBuffer;
    roi: NaturalStickerRoi;
    bubbleKind?: BubbleKind;
    invertLuma?: boolean;
    modelBytes: Uint8Array | null;
    wasmBytes: Uint8Array | null;
    wasmUrl: string | null;
}

export type WorkerStage3ProbeOutcome =
    | {
          kind: 'valid';
          tightNaturalRect: BubbleRect;
          usedNeuralModel: boolean;
          stage3EffArea?: number;
          stage3Aspect?: number;
      }
    | { kind: 'rejected' };

export type WorkerStickerOutcome =
    | {
          kind: 'rendered';
          sticker: NaturalStickerResult;
          stage3EffArea?: number;
          stage3Aspect?: number;
          tightNaturalRect?: BubbleRect;
      }
    | {
          kind: 'expand';
          expandRoi: NaturalStickerRoi;
          stage3EffArea?: number;
          stage3Aspect?: number;
          tightNaturalRect?: BubbleRect;
      }
    | { kind: 'rejected' };

interface WorkerTaskMeta {
    epoch: number;
    img?: HTMLImageElement;
    imgGeneration?: number;
    signal?: AbortSignal;
    isStale: () => boolean;
}

interface WorkerDetectTask extends WorkerTaskMeta {
    kind: 'detect';
    id: number;
    request: WorkerDetectRequest;
    priority: BubbleDetectionPriority;
    resolve: (bubbles: BubbleCandidate[]) => void;
    reject: (error: Error) => void;
    timer?: ReturnType<typeof setTimeout>;
    abortListener?: () => void;
}

interface WorkerStickerTask extends WorkerTaskMeta {
    kind: 'sticker';
    id: number;
    request: WorkerStickerRequest;
    priority: BubbleDetectionPriority;
    resolve: (outcome: WorkerStickerOutcome) => void;
    reject: (error: Error) => void;
    timer?: ReturnType<typeof setTimeout>;
    abortListener?: () => void;
}

interface WorkerStage3ProbeTask extends WorkerTaskMeta {
    kind: 'stage3';
    id: number;
    request: WorkerStage3ProbeRequest;
    priority: BubbleDetectionPriority;
    resolve: (outcome: WorkerStage3ProbeOutcome) => void;
    reject: (error: Error) => void;
    timer?: ReturnType<typeof setTimeout>;
    abortListener?: () => void;
}

type WorkerTask = WorkerDetectTask | WorkerStickerTask | WorkerStage3ProbeTask;

interface CacheEntry {
    token: string;
    bubbles: BubbleCandidate[];
    timestamp: number;
}

interface InFlightImageDetection {
    token: string;
    epoch: number;
    imgGeneration: number;
    priority: BubbleDetectionPriority;
    activeWaiters: number;
    aborted: boolean;
    promise: Promise<BubbleCandidate[]>;
}

const CACHE_TTL_MS = 5 * 60 * 1000;
const WORKER_TIMEOUT_MS = 2500;
const STICKER_WORKER_TIMEOUT_MS = 6000;
const MODEL_GRACE_MS = 250;
const MAX_STICKER_HD_LONG_SIDE = 1280;
const MAX_STICKER_HD_PIXELS = 2_000_000;

let cache = new WeakMap<HTMLImageElement, CacheEntry>();
let imageGenerations = new WeakMap<HTMLImageElement, number>();
let inFlightDetections = new WeakMap<HTMLImageElement, InFlightImageDetection>();
let cancelEpoch = 0;
let worker: Worker | null = null;
let workerWasmSynced = false;
let workerModelSynced = false;
let workerWasmMemoryBytes = 0;
let workerSequence = 0;
let activeWorkerTask: WorkerTask | null = null;
const workerQueue: WorkerTask[] = [];

function updateWorkerWasmMemoryBytes(bytes: unknown): void {
    if (typeof bytes === 'number' && Number.isFinite(bytes) && bytes >= 0) {
        workerWasmMemoryBytes = Math.floor(bytes);
    }
}

function bindWorkerWasmDiagReader(): void {
    registerBubbleWorkerWasmDiagReader(() => (worker ? workerWasmMemoryBytes : 0));
}

bindWorkerWasmDiagReader();

const BUILTIN_DETECTOR_ID = 'classic-cv';

/**
 * Built-in detector backed by single-source `bubble_core.wasm`.
 * `detectForImage` routes through the module Worker so the main thread never blocks.
 */
const builtinDetector: BubbleDetector = {
    id: BUILTIN_DETECTOR_ID,
    version: BUBBLE_DETECTOR_VERSION,
    detect(input, options) {
        if (!mainThreadWasm) return [];
        return mainThreadWasm.detectBubblesRgba(input.rgba, input.width, input.height, {
            maxWorkingSide: options?.maxWorkingSide ?? 960,
            readingDirection: options?.readingDirection ?? 'rtl',
            allowSilent: options?.allowSilent === true,
            invertLuma: options?.invertLuma === true,
            enableBanding: options?.enableBanding,
            roiX: options?.roiX,
            roiY: options?.roiY,
            roiW: options?.roiW,
            roiH: options?.roiH,
            scoreThreshold: options?.scoreThreshold,
            maxCandidates: options?.maxCandidates,
            referencePageArea: options?.referencePageArea,
            physicalEdgeMask: options?.physicalEdgeMask,
        });
    },
};

const customProviders: BubbleDetectorProvider[] = [];

export function registerBubbleDetectorProvider(provider: BubbleDetectorProvider): () => void {
    if (!provider || typeof provider.id !== 'string' || typeof provider.getDetector !== 'function') {
        return () => {};
    }
    customProviders.push(provider);
    return () => {
        const index = customProviders.indexOf(provider);
        if (index >= 0) customProviders.splice(index, 1);
    };
}

export function getActiveBubbleDetector(): BubbleDetector {
    for (let index = customProviders.length - 1; index >= 0; index -= 1) {
        const detector = customProviders[index].getDetector();
        if (detector) return detector;
    }
    return builtinDetector;
}

function isMobileLike(): boolean {
    if (typeof window === 'undefined') return false;
    const coarse = typeof window.matchMedia === 'function' && window.matchMedia('(pointer: coarse)').matches;
    return coarse || window.innerWidth < 900;
}

function defaultLongSide(): number {
    return isMobileLike() ? 1280 : 1920;
}

function yieldToMainThread(): Promise<void> {
    if (typeof setTimeout === 'function') {
        return new Promise((resolve) => setTimeout(resolve, 0));
    }
    return Promise.resolve();
}

export function getBubbleDetectorSourceToken(img: HTMLImageElement): string {
    const currentSrc = getCurrentImgSrc(img);
    const pageSrc = img.dataset?.readerPageSrc ?? '';
    const detector = getActiveBubbleDetector();
    const meta = getUnfilteredPageSource(img);
    const base = `${detector.id}@${detector.version}|${currentSrc}|${img.naturalWidth}x${img.naturalHeight}|${pageSrc}`;
    if (meta?.hasBakedOverride && meta.unfilteredSrc) {
        return `${base}|unfiltered:${meta.unfilteredSrc}`;
    }
    return base;
}

export function planBubbleBands(width: number, height: number): BubbleBand[] {
    if (!(width > 0) || !(height > 0)) return [];
    const ratio = height / width;
    if (ratio <= 2.2) {
        return [{ index: 0, sx: 0, sy: 0, sw: width, sh: height }];
    }
    let bandHeight = Math.max(1024, Math.min(2048, Math.round(2.5 * width)));
    let overlap = Math.round((ratio > 8 ? 0.5 : 0.25) * bandHeight);
    let step = Math.max(1, bandHeight - overlap);
    let count = Math.max(1, Math.ceil(Math.max(0, height - bandHeight) / step) + 1);
    if (count > 64) {
        const overlapRatio = ratio > 8 ? 0.5 : 0.25;
        bandHeight = Math.min(
            height,
            Math.max(1024, Math.ceil(height / (1 + 63 * (1 - overlapRatio)))),
        );
        overlap = Math.round(overlapRatio * bandHeight);
        step = Math.max(
            1,
            bandHeight - overlap,
            Math.ceil(Math.max(0, height - bandHeight) / 63),
        );
        count = Math.max(1, Math.ceil(Math.max(0, height - bandHeight) / step) + 1);
    }
    const bands: BubbleBand[] = [];
    for (let index = 0; index < count; index += 1) {
        const sy = Math.min(Math.max(0, height - bandHeight), index * step);
        bands.push({ index, sx: 0, sy, sw: width, sh: Math.min(bandHeight, height - sy) });
        if (sy + bandHeight >= height) break;
    }
    return bands;
}

function createDetectionWorker(): Worker | null {
    if (!canUseBubbleMagnifier() || typeof Worker === 'undefined') return null;
    try {
        return new Worker(new URL('./BubbleDetectorWorker.ts', import.meta.url), { type: 'module' });
    } catch {
        return null;
    }
}

function ensureWorker(): Worker | null {
    if (!canUseBubbleMagnifier()) return null;
    bindWorkerWasmDiagReader();
    if (!worker) {
        worker = createDetectionWorker();
        workerWasmSynced = false;
        workerModelSynced = false;
        workerWasmMemoryBytes = 0;
    }
    return worker;
}

function terminateWorker(): void {
    if (worker) {
        try {
            worker.terminate();
        } catch {
            // Ignore worker teardown failures.
        }
    }
    worker = null;
    workerWasmSynced = false;
    workerModelSynced = false;
    workerWasmMemoryBytes = 0;
    bindWorkerWasmDiagReader();
}

export function releaseBubbleWorkerArena(): void {
    if (!worker) return;
    try {
        worker.postMessage({ type: 'releaseArena' });
    } catch {
        // Ignore teardown failures.
    }
}

function settleWorkerTask(
    task: WorkerTask,
    ok: boolean,
    payload: BubbleCandidate[] | WorkerStickerOutcome | WorkerStage3ProbeOutcome | Error,
): void {
    if (task.timer !== undefined) {
        clearTimeout(task.timer);
        task.timer = undefined;
    }
    if (task.abortListener && task.signal) {
        task.signal.removeEventListener('abort', task.abortListener);
        task.abortListener = undefined;
    }
    if (ok) {
        if (task.kind === 'sticker') {
            recordStickerRenderOutcome(false);
            task.resolve(payload as WorkerStickerOutcome);
        } else if (task.kind === 'stage3') {
            task.resolve(payload as WorkerStage3ProbeOutcome);
        } else {
            task.resolve(payload as BubbleCandidate[]);
        }
    } else {
        task.reject(payload as Error);
    }
}

function enqueueWorkerTask(task: WorkerTask): void {
    if (task.priority === 'high') {
        let insertIndex = workerQueue.length;
        for (let index = 0; index < workerQueue.length; index += 1) {
            if (workerQueue[index].priority !== 'high') {
                insertIndex = index;
                break;
            }
        }
        workerQueue.splice(insertIndex, 0, task);
        return;
    }
    workerQueue.push(task);
}

function cancelQueuedOrActiveTask(task: WorkerTask, error: Error): void {
    const queuedIndex = workerQueue.indexOf(task);
    if (queuedIndex >= 0) {
        workerQueue.splice(queuedIndex, 1);
        settleWorkerTask(task, false, error);
        return;
    }
    if (activeWorkerTask && activeWorkerTask.id === task.id) {
        const active = activeWorkerTask;
        activeWorkerTask = null;
        terminateWorker();
        settleWorkerTask(active, false, error);
        pumpWorkerQueue();
    }
}

function supersedeImageTasks(img: HTMLImageElement, currentGeneration: number): void {
    const error = new BubbleSupersededError('Bubble detection superseded');
    for (let index = workerQueue.length - 1; index >= 0; index -= 1) {
        const queued = workerQueue[index];
        if (queued.img === img && queued.imgGeneration !== currentGeneration) {
            workerQueue.splice(index, 1);
            settleWorkerTask(queued, false, error);
        }
    }
    if (
        activeWorkerTask &&
        activeWorkerTask.img === img &&
        activeWorkerTask.imgGeneration !== currentGeneration
    ) {
        const active = activeWorkerTask;
        activeWorkerTask = null;
        terminateWorker();
        settleWorkerTask(active, false, error);
        pumpWorkerQueue();
    }
}

function promoteImageTasks(img: HTMLImageElement, imgGeneration: number): void {
    const promoted: WorkerTask[] = [];
    for (let index = workerQueue.length - 1; index >= 0; index -= 1) {
        const queued = workerQueue[index];
        if (queued.img === img && queued.imgGeneration === imgGeneration && queued.priority !== 'high') {
            workerQueue.splice(index, 1);
            queued.priority = 'high';
            promoted.push(queued);
        }
    }
    for (let index = promoted.length - 1; index >= 0; index -= 1) {
        enqueueWorkerTask(promoted[index]);
    }
    if (
        activeWorkerTask &&
        activeWorkerTask.img === img &&
        activeWorkerTask.imgGeneration === imgGeneration
    ) {
        activeWorkerTask.priority = 'high';
    }
}

function cancelImageGenerationTasks(
    img: HTMLImageElement,
    imgGeneration: number,
    reason = 'Bubble detection aborted',
): void {
    const error = new BubbleSupersededError(reason);
    for (let index = workerQueue.length - 1; index >= 0; index -= 1) {
        const queued = workerQueue[index];
        if (queued.img === img && queued.imgGeneration === imgGeneration) {
            workerQueue.splice(index, 1);
            settleWorkerTask(queued, false, error);
        }
    }
    if (
        activeWorkerTask &&
        activeWorkerTask.img === img &&
        activeWorkerTask.imgGeneration === imgGeneration
    ) {
        const active = activeWorkerTask;
        activeWorkerTask = null;
        terminateWorker();
        settleWorkerTask(active, false, error);
        pumpWorkerQueue();
    }
}

function syncWorkerWasm(
    currentWorker: Worker,
    wasmBytes: Uint8Array | null | undefined,
    wasmUrl: string | null | undefined,
): void {
    if (workerWasmSynced) return;
    if (wasmBytes && wasmBytes.byteLength > 0) {
        const wasmCopy = wasmBytes.slice().buffer;
        currentWorker.postMessage({ type: 'initWasm', wasmBuffer: wasmCopy }, [wasmCopy]);
        workerWasmSynced = true;
    } else if (wasmUrl) {
        currentWorker.postMessage({ type: 'initWasm', wasmUrl });
        workerWasmSynced = true;
    }
}

function pumpWorkerQueue(): void {
    while (!activeWorkerTask && workerQueue.length > 0) {
        const task = workerQueue.shift()!;
        if (task.isStale()) {
            settleWorkerTask(task, false, new BubbleSupersededError('Bubble detection superseded'));
            continue;
        }
        const currentWorker = ensureWorker();
        if (!currentWorker) {
            settleWorkerTask(task, false, new Error('Bubble worker unavailable'));
            continue;
        }
        const timeoutMs =
            task.kind === 'sticker' || task.kind === 'stage3' ? STICKER_WORKER_TIMEOUT_MS : WORKER_TIMEOUT_MS;
        task.timer = setTimeout(() => {
            if (activeWorkerTask?.id !== task.id) return;
            activeWorkerTask = null;
            terminateWorker();
            if (task.kind === 'sticker') {
                recordStickerRenderOutcome(true);
            }
            settleWorkerTask(task, false, new BubbleWorkerTimeoutError('Bubble detection timed out'));
            pumpWorkerQueue();
        }, timeoutMs);
        activeWorkerTask = task;
        currentWorker.onmessage = (
            event: MessageEvent<{
                id: number;
                bubbles?: BubbleCandidate[];
                sticker?: NaturalStickerResult;
                stage3Valid?: boolean;
                usedNeuralModel?: boolean;
                expandRoi?: NaturalStickerRoi;
                stage3EffArea?: number;
                stage3Aspect?: number;
                tightNaturalRect?: BubbleRect;
                rejected?: boolean;
                error?: string;
                oom?: boolean;
                wasmLoadFailed?: boolean;
                wasmMemoryBytes?: number;
            }>,
        ) => {
            const message = event.data;
            if (message && currentWorker === worker && message.wasmMemoryBytes !== undefined) {
                updateWorkerWasmMemoryBytes(message.wasmMemoryBytes);
            }
            if (activeWorkerTask?.id !== task.id) return;
            if (!message || message.id !== task.id) return;
            activeWorkerTask = null;
            if (task.isStale()) {
                settleWorkerTask(task, false, new BubbleSupersededError('Bubble detection superseded'));
            } else if (message.oom === true) {
                tripBubbleSessionCircuitBreaker('wasm-oom');
                settleWorkerTask(task, false, new WasmOomError(message.error || 'Bubble WASM OOM'));
            } else if (message.wasmLoadFailed === true) {
                tripBubbleSessionCircuitBreaker('wasm-load-failed');
                settleWorkerTask(task, false, new BubbleWasmLoadError(message.error || 'Bubble WASM load failed'));
            } else if (message.error) {
                settleWorkerTask(task, false, new Error(message.error));
            } else if (task.kind === 'sticker') {
                if (message.rejected === true) {
                    settleWorkerTask(task, true, { kind: 'rejected' });
                } else if (message.expandRoi) {
                    settleWorkerTask(task, true, {
                        kind: 'expand',
                        expandRoi: message.expandRoi,
                        stage3EffArea: message.stage3EffArea,
                        stage3Aspect: message.stage3Aspect,
                        tightNaturalRect: message.tightNaturalRect,
                    });
                } else if (message.sticker && message.sticker.rgbaBuffer instanceof ArrayBuffer) {
                    settleWorkerTask(task, true, {
                        kind: 'rendered',
                        sticker: message.sticker,
                        stage3EffArea: message.stage3EffArea,
                        stage3Aspect: message.stage3Aspect,
                        tightNaturalRect: message.tightNaturalRect ?? message.sticker.tightNaturalRect,
                    });
                } else {
                    settleWorkerTask(task, false, new Error('Missing sticker output from worker'));
                }
            } else if (task.kind === 'stage3') {
                if (message.rejected === true) {
                    settleWorkerTask(task, true, { kind: 'rejected' });
                } else if (message.stage3Valid === true && message.tightNaturalRect) {
                    settleWorkerTask(task, true, {
                        kind: 'valid',
                        tightNaturalRect: message.tightNaturalRect,
                        usedNeuralModel: Boolean(message.usedNeuralModel),
                        stage3EffArea: message.stage3EffArea,
                        stage3Aspect: message.stage3Aspect,
                    });
                } else {
                    settleWorkerTask(task, false, new Error('Missing stage3 verdict output from worker'));
                }
            } else {
                settleWorkerTask(task, true, Array.isArray(message.bubbles) ? message.bubbles : []);
            }
            pumpWorkerQueue();
        };
        currentWorker.onerror = (event) => {
            if (activeWorkerTask?.id !== task.id) return;
            activeWorkerTask = null;
            terminateWorker();
            if (task.isStale()) {
                settleWorkerTask(task, false, new BubbleSupersededError('Bubble detection superseded'));
            } else {
                settleWorkerTask(task, false, new Error(event?.message || 'Bubble worker error'));
            }
            pumpWorkerQueue();
        };
        try {
            if (task.kind === 'sticker') {
                syncWorkerWasm(currentWorker, task.request.wasmBytes, task.request.wasmUrl);
                if (task.request.modelBytes && !workerModelSynced) {
                    const modelCopy = task.request.modelBytes.slice().buffer;
                    currentWorker.postMessage({ type: 'initModel', modelBuffer: modelCopy }, [modelCopy]);
                    workerModelSynced = true;
                }
                const {
                    modelBytes: _unusedModelBytes,
                    wasmBytes: _unusedWasmBytes,
                    ...stickerPayload
                } = task.request;
                currentWorker.postMessage(
                    {
                        type: 'renderSticker',
                        id: task.id,
                        ...stickerPayload,
                    },
                    [stickerPayload.modelRgbaBuffer, stickerPayload.hdRgbaBuffer],
                );
            } else if (task.kind === 'stage3') {
                syncWorkerWasm(currentWorker, task.request.wasmBytes, task.request.wasmUrl);
                if (task.request.modelBytes && !workerModelSynced) {
                    const modelCopy = task.request.modelBytes.slice().buffer;
                    currentWorker.postMessage({ type: 'initModel', modelBuffer: modelCopy }, [modelCopy]);
                    workerModelSynced = true;
                }
                const {
                    modelBytes: _unusedModelBytes,
                    wasmBytes: _unusedWasmBytes,
                    ...probePayload
                } = task.request;
                currentWorker.postMessage(
                    {
                        type: 'probeStage3',
                        id: task.id,
                        ...probePayload,
                    },
                    [probePayload.modelRgbaBuffer],
                );
            } else {
                syncWorkerWasm(currentWorker, task.request.wasmBytes, task.request.wasmUrl);
                const { wasmBytes: _unusedWasmBytes, ...detectPayload } = task.request;
                currentWorker.postMessage({ ...detectPayload, id: task.id }, [detectPayload.rgbaBuffer]);
            }
        } catch (error) {
            if (activeWorkerTask?.id === task.id) {
                activeWorkerTask = null;
            }
            terminateWorker();
            settleWorkerTask(
                task,
                false,
                error instanceof Error ? error : new Error('Failed to post bubble detection task'),
            );
            continue;
        }
        return;
    }
}

function runOnWorker(
    request: WorkerDetectRequest,
    priority: BubbleDetectionPriority,
    meta: WorkerTaskMeta,
): Promise<BubbleCandidate[]> {
    if (meta.isStale()) {
        return Promise.reject(new BubbleSupersededError('Bubble detection cancelled'));
    }
    if (!canUseBubbleMagnifier() || typeof Worker === 'undefined') {
        return Promise.reject(new Error('Bubble worker unavailable'));
    }
    return new Promise<BubbleCandidate[]>((resolve, reject) => {
        const task: WorkerDetectTask = {
            kind: 'detect',
            id: ++workerSequence,
            request,
            priority,
            epoch: meta.epoch,
            img: meta.img,
            imgGeneration: meta.imgGeneration,
            signal: meta.signal,
            isStale: meta.isStale,
            resolve,
            reject,
        };
        if (meta.signal) {
            task.abortListener = () => {
                cancelQueuedOrActiveTask(task, new BubbleSupersededError('Bubble detection aborted'));
            };
            meta.signal.addEventListener('abort', task.abortListener, { once: true });
        }
        enqueueWorkerTask(task);
        pumpWorkerQueue();
    });
}

function runStickerOnWorker(
    request: WorkerStickerRequest,
    meta: WorkerTaskMeta,
): Promise<WorkerStickerOutcome> {
    if (meta.isStale()) {
        return Promise.reject(new BubbleSupersededError('Bubble sticker cancelled'));
    }
    if (!canUseBubbleMagnifier() || typeof Worker === 'undefined') {
        return Promise.reject(new Error('Bubble worker unavailable'));
    }
    return new Promise<WorkerStickerOutcome>((resolve, reject) => {
        const task: WorkerStickerTask = {
            kind: 'sticker',
            id: ++workerSequence,
            request,
            priority: 'high',
            epoch: meta.epoch,
            img: meta.img,
            imgGeneration: meta.imgGeneration,
            signal: meta.signal,
            isStale: meta.isStale,
            resolve,
            reject,
        };
        if (meta.signal) {
            task.abortListener = () => {
                cancelQueuedOrActiveTask(task, new BubbleSupersededError('Bubble sticker aborted'));
            };
            meta.signal.addEventListener('abort', task.abortListener, { once: true });
        }
        enqueueWorkerTask(task);
        pumpWorkerQueue();
    });
}

function runStage3ProbeOnWorker(
    request: WorkerStage3ProbeRequest,
    meta: WorkerTaskMeta,
): Promise<WorkerStage3ProbeOutcome> {
    if (meta.isStale()) {
        return Promise.reject(new BubbleSupersededError('Bubble stage3 probe cancelled'));
    }
    if (!canUseBubbleMagnifier() || typeof Worker === 'undefined') {
        return Promise.reject(new Error('Bubble worker unavailable'));
    }
    return new Promise<WorkerStage3ProbeOutcome>((resolve, reject) => {
        const task: WorkerStage3ProbeTask = {
            kind: 'stage3',
            id: ++workerSequence,
            request,
            priority: 'high',
            epoch: meta.epoch,
            img: meta.img,
            imgGeneration: meta.imgGeneration,
            signal: meta.signal,
            isStale: meta.isStale,
            resolve,
            reject,
        };
        if (meta.signal) {
            task.abortListener = () => {
                cancelQueuedOrActiveTask(task, new BubbleSupersededError('Bubble stage3 probe aborted'));
            };
            meta.signal.addEventListener('abort', task.abortListener, { once: true });
        }
        enqueueWorkerTask(task);
        pumpWorkerQueue();
    });
}

export interface ReferencePageMetrics {
    referencePageArea: number;
    physicalEdgeMask: number;
}

export function computeReferencePageMetrics(
    roiX: number,
    roiY: number,
    roiW: number,
    roiH: number,
    workW: number,
    workH: number,
    fullSrcW: number,
    fullSrcH: number,
): ReferencePageMetrics {
    const effFullW = Math.max(roiW, fullSrcW);
    const effFullH = Math.min(Math.max(roiH, fullSrcH), Math.max(roiH, effFullW * 2));
    const scaleWorkX = workW / Math.max(1, roiW);
    const scaleWorkY = workH / Math.max(1, roiH);
    const referencePageArea = effFullW * scaleWorkX * (effFullH * scaleWorkY);
    let physicalEdgeMask = 0;
    if (roiX <= 2) physicalEdgeMask |= 1;
    if (roiX + roiW >= fullSrcW - 2) physicalEdgeMask |= 2;
    if (roiY <= 2) physicalEdgeMask |= 4;
    if (roiY + roiH >= fullSrcH - 2) physicalEdgeMask |= 8;
    return { referencePageArea, physicalEdgeMask };
}

export function toWorkerDetectorOptions(
    options: BubbleDetectionRequestOptions,
    overrides?: Partial<BubbleDetectorOptions>,
): BubbleDetectorOptions {
    const result: BubbleDetectorOptions = {
        readingDirection: options.readingDirection ?? 'rtl',
    };
    if (options.scoreThreshold !== undefined) result.scoreThreshold = options.scoreThreshold;
    if (options.allowSilent !== undefined) result.allowSilent = options.allowSilent;
    if (options.maxCandidates !== undefined) result.maxCandidates = options.maxCandidates;
    if (options.minDim !== undefined) result.minDim = options.minDim;
    if (options.maxWorkingSide !== undefined) result.maxWorkingSide = options.maxWorkingSide;
    if (options.invertLuma !== undefined) result.invertLuma = options.invertLuma;
    if (options.enableBanding !== undefined) result.enableBanding = options.enableBanding;
    if (options.roiX !== undefined) result.roiX = options.roiX;
    if (options.roiY !== undefined) result.roiY = options.roiY;
    if (options.roiW !== undefined) result.roiW = options.roiW;
    if (options.roiH !== undefined) result.roiH = options.roiH;
    if (options.referencePageArea !== undefined) result.referencePageArea = options.referencePageArea;
    if (options.physicalEdgeMask !== undefined) result.physicalEdgeMask = options.physicalEdgeMask;
    if (overrides) Object.assign(result, overrides);
    return result;
}

interface RgbaRegion {
    width: number;
    height: number;
    rgba: Uint8ClampedArray;
    scale: number;
}

/**
 * Fast (~0.02 ms) synchronous check for whether a browser `<img>` has already decoded
 * pixels into its 2D canvas backing surface. On WebKit GTK / Safari, freshly-navigated
 * large `http://` JPEGs can report `img.complete && naturalWidth > 0` while `drawImage()`
 * still writes zero pixels (`alpha === 0`). Returns `true` for mock test images lacking
 * `decode()` so Node unit tests remain unaffected.
 */
export function isImageDrawableSync(img: HTMLImageElement): boolean {
    if (!img || !img.complete || !(img.naturalWidth > 0) || !(img.naturalHeight > 0)) return false;
    if (typeof img.decode !== 'function' || typeof document === 'undefined') return true;
    const canvas = document.createElement('canvas');
    canvas.width = 16;
    canvas.height = 16;
    const context = canvas.getContext('2d', { alpha: true, willReadFrequently: true });
    if (!context) {
        canvas.width = 0;
        canvas.height = 0;
        return true;
    }
    try {
        context.drawImage(img, 0, 0, img.naturalWidth, img.naturalHeight, 0, 0, 16, 16);
        const data = context.getImageData(0, 0, 16, 16).data;
        for (let i = 3; i < data.length; i += 16) {
            if (data[i] > 0) return true;
        }
        return false;
    } catch {
        return true;
    } finally {
        canvas.width = 0;
        canvas.height = 0;
    }
}

export interface ResampleStripPlan {
    dstY0: number;
    dstY1: number;
    srcY0: number;
    srcY1: number;
}

const MAX_WASM_RESAMPLE_STRIP_PIXELS = 6_000_000;

interface SyncBandCacheEntry {
    sourceImg: ReadableImageSource;
    sourceToken: string;
    bandY: number;
    bandW: number;
    bandH: number;
    maxLongSide: number;
    needsUninvert: boolean;
    region: RgbaRegion;
}

// Single-entry current-page resampled 960px band cache (~2.5 MB) to eliminate redundant
// 22 MB canvas readbacks across prewarm -> longPress / click / rightClick on the same page.
let lastSyncBandCache: SyncBandCacheEntry | null = null;

function readCachedSyncBandRegion(
    sourceImg: ReadableImageSource,
    sourceToken: string,
    bandY: number,
    bandW: number,
    bandH: number,
    maxLongSide: number,
    needsUninvert: boolean,
): RgbaRegion | null {
    if (
        lastSyncBandCache &&
        lastSyncBandCache.sourceImg === sourceImg &&
        lastSyncBandCache.sourceToken === sourceToken &&
        lastSyncBandCache.bandY === bandY &&
        lastSyncBandCache.bandW === bandW &&
        lastSyncBandCache.bandH === bandH &&
        lastSyncBandCache.maxLongSide === maxLongSide &&
        lastSyncBandCache.needsUninvert === needsUninvert
    ) {
        return lastSyncBandCache.region;
    }
    const region = readRegion(sourceImg, 0, bandY, bandW, bandH, maxLongSide);
    if (!region) return null;
    if (needsUninvert) {
        uninvertRgbaInPlace(region.rgba);
    }
    lastSyncBandCache = {
        sourceImg,
        sourceToken,
        bandY,
        bandW,
        bandH,
        maxLongSide,
        needsUninvert,
        region,
    };
    return region;
}

function resampleAxisNeededSpanJs(dstIdx: number, srcDim: number, dstDim: number): [number, number] {
    if (dstDim < srcDim) {
        const start = Math.floor((dstIdx * srcDim) / dstDim);
        const end = Math.floor(((dstIdx + 1) * srcDim - 1) / dstDim);
        return [start, end];
    }
    if (dstDim === srcDim) {
        return [dstIdx, dstIdx];
    }
    const d2 = 2 * dstDim;
    const num = (2 * dstIdx + 1) * srcDim - dstDim;
    const maxNum = (srcDim - 1) * d2;
    if (num <= 0) return [0, 0];
    if (num >= maxNum) return [srcDim - 1, srcDim - 1];
    const s0 = Math.floor(num / d2);
    return [s0, num % d2 === 0 ? s0 : s0 + 1];
}

/**
 * Plans horizontal 1:1 source strips covering `[0, fullDstH)` while keeping each
 * browser `<canvas>` extraction under `maxSrcStripPixels` (default 2M px = 8 MB)
 * and guaranteeing exact `0 LSB` invariance against single-shot full-image resampling.
 */
export function planResampleStrips(
    srcWidth: number,
    fullSrcHeight: number,
    fullDstHeight: number,
    maxSrcStripPixels = MAX_WASM_RESAMPLE_STRIP_PIXELS,
): ResampleStripPlan[] {
    if (!(srcWidth > 0) || !(fullSrcHeight > 0) || !(fullDstHeight > 0)) return [];
    const maxStripRows = Math.max(1, Math.floor(Math.max(1, maxSrcStripPixels) / Math.max(1, srcWidth)));
    if (fullSrcHeight <= maxStripRows) {
        return [{ dstY0: 0, dstY1: fullDstHeight, srcY0: 0, srcY1: fullSrcHeight }];
    }
    const plans: ResampleStripPlan[] = [];
    let dy0 = 0;
    while (dy0 < fullDstHeight) {
        const [firstSy] = resampleAxisNeededSpanJs(dy0, fullSrcHeight, fullDstHeight);
        let dy1 = dy0 + 1;
        let lastSy = resampleAxisNeededSpanJs(dy0, fullSrcHeight, fullDstHeight)[1];
        while (dy1 < fullDstHeight) {
            const [, nextEnd] = resampleAxisNeededSpanJs(dy1, fullSrcHeight, fullDstHeight);
            if (nextEnd - firstSy + 1 > maxStripRows) break;
            lastSy = nextEnd;
            dy1 += 1;
        }
        plans.push({
            dstY0: dy0,
            dstY1: dy1,
            srcY0: firstSy,
            srcY1: lastSy + 1,
        });
        dy0 = dy1;
    }
    return plans;
}

/**
 * Plans horizontal 1:1 source strips for square-ROI resampling (`[roiY, roiY + roiSpan)`
 * intersecting `[hdY, hdY + hdH)`), returning a single pass for normal ROIs (`<= 2M` px)
 * and bounded strips for oversized 4K ROIs with exact `0 LSB` parity.
 */
export function planSquareRoiResampleStrips(
    roiY: number,
    roiSpan: number,
    hdY: number,
    hdH: number,
    hdW: number,
    dstSize: number,
    maxSrcStripPixels = MAX_WASM_RESAMPLE_STRIP_PIXELS,
): ResampleStripPlan[] {
    if (!(roiSpan > 0) || !(dstSize > 0)) return [];
    if (!(hdW > 0) || !(hdH > 0)) {
        return [{ dstY0: 0, dstY1: dstSize, srcY0: 0, srcY1: 0 }];
    }
    const maxStripRows = Math.max(1, Math.floor(Math.max(1, maxSrcStripPixels) / Math.max(1, hdW)));
    if (hdH <= maxStripRows) {
        return [{ dstY0: 0, dstY1: dstSize, srcY0: 0, srcY1: hdH }];
    }
    const inY0 = hdY - roiY;
    const visY0 = Math.max(0, inY0);
    const visY1 = Math.min(roiSpan, inY0 + hdH);
    const plans: ResampleStripPlan[] = [];
    let dy0 = 0;
    while (dy0 < dstSize) {
        let dy1 = dy0;
        let minSrcY = hdH;
        let maxSrcY = -1;
        while (dy1 < dstSize) {
            const [vy0, vy1] = resampleAxisNeededSpanJs(dy1, roiSpan, dstSize);
            let nextMin = minSrcY;
            let nextMax = maxSrcY;
            if (visY0 < visY1 && vy1 >= visY0 && vy0 < visY1) {
                const s0 = Math.max(vy0, visY0) - inY0;
                const s1 = Math.min(vy1, visY1 - 1) - inY0;
                if (s0 < nextMin) nextMin = s0;
                if (s1 > nextMax) nextMax = s1;
            }
            if (dy1 > dy0 && nextMax >= nextMin && nextMax - nextMin + 1 > maxStripRows) {
                break;
            }
            minSrcY = nextMin;
            maxSrcY = nextMax;
            dy1 += 1;
        }
        if (maxSrcY >= minSrcY) {
            plans.push({ dstY0: dy0, dstY1: dy1, srcY0: minSrcY, srcY1: maxSrcY + 1 });
        } else {
            plans.push({ dstY0: dy0, dstY1: dy1, srcY0: 0, srcY1: 0 });
        }
        dy0 = dy1;
    }
    return plans;
}

function isRealHtmlCanvas(el: unknown): el is HTMLCanvasElement {
    return typeof HTMLCanvasElement !== 'undefined' && el instanceof HTMLCanvasElement;
}

function parseHexPadColor(padColor: string): [number, number, number] {
    if (padColor === '#000000' || padColor === '#000') return [0, 0, 0];
    if (padColor === '#ffffff' || padColor === '#fff') return [255, 255, 255];
    const m = /^#([0-9a-f]{2})([0-9a-f]{2})([0-9a-f]{2})$/i.exec(padColor.trim());
    if (!m) return [255, 255, 255];
    return [Number.parseInt(m[1], 16), Number.parseInt(m[2], 16), Number.parseInt(m[3], 16)];
}

/**
 * Extracts raw 1:1 native pixels from `img` via `<canvas>` (ZERO cross-size browser
 * scaling — bit-exact `0 LSB` identical between Chromium Skia and WebKit Cairo).
 */
function readCanvasSlice1To1(
    canvas: HTMLCanvasElement,
    img: ReadableImageSource,
    sx: number,
    sy: number,
    sw: number,
    sh: number,
    padColor: string,
): Uint8ClampedArray | null {
    const intW = Math.max(1, Math.round(sw));
    const intH = Math.max(1, Math.round(sh));
    canvas.width = intW;
    canvas.height = intH;
    const context = canvas.getContext('2d', { alpha: false, willReadFrequently: true });
    if (!context) {
        canvas.width = 0;
        canvas.height = 0;
        return null;
    }
    context.fillStyle = padColor;
    context.fillRect(0, 0, intW, intH);
    context.imageSmoothingEnabled = false;
    context.drawImage(img, sx, sy, intW, intH, 0, 0, intW, intH);
    return context.getImageData(0, 0, intW, intH).data;
}

function resampleImageRegionWithWasm(
    canvas: HTMLCanvasElement,
    wasm: BubbleCoreWasm,
    img: ReadableImageSource,
    sx: number,
    sy: number,
    sw: number,
    sh: number,
    dstW: number,
    dstH: number,
    padColor: string,
): Uint8ClampedArray | null {
    const intSw = Math.max(1, Math.round(sw));
    const intSh = Math.max(1, Math.round(sh));
    if (dstW === intSw && dstH === intSh) {
        return readCanvasSlice1To1(canvas, img, sx, sy, intSw, intSh, padColor);
    }
    const strips = planResampleStrips(intSw, intSh, dstH);
    if (strips.length === 0) return null;
    const out = new Uint8ClampedArray(dstW * dstH * 4);
    for (const strip of strips) {
        const stripH = strip.srcY1 - strip.srcY0;
        const raw = readCanvasSlice1To1(canvas, img, sx, sy + strip.srcY0, intSw, stripH, padColor);
        if (!raw) return null;
        wasm.resampleAreaRgbaStrip({
            srcRgba: raw,
            srcW: intSw,
            srcH: stripH,
            srcYOffset: strip.srcY0,
            fullSrcH: intSh,
            dstW,
            fullDstH: dstH,
            dstY0: strip.dstY0,
            dstY1: strip.dstY1,
            outDst: out,
        });
    }
    return out;
}

function readRegion(
    img: ReadableImageSource,
    sx: number,
    sy: number,
    sw: number,
    sh: number,
    maxLongSide: number,
): RgbaRegion | null {
    if (!(sw > 0) || !(sh > 0)) return null;
    const scale = Math.min(1, maxLongSide / Math.max(sw, sh));
    const width = Math.max(1, Math.round(sw * scale));
    const height = Math.max(1, Math.round(sh * scale));
    if (typeof document === 'undefined') return null;
    const canvas = document.createElement('canvas');
    try {
        if (isRealHtmlCanvas(canvas) && mainThreadWasm && mainThreadWasm.supportsAreaResample()) {
            const rgba = resampleImageRegionWithWasm(
                canvas,
                mainThreadWasm,
                img,
                sx,
                sy,
                sw,
                sh,
                width,
                height,
                '#ffffff',
            );
            return rgba ? { width, height, rgba, scale } : null;
        }
        canvas.width = width;
        canvas.height = height;
        const context = canvas.getContext('2d', { alpha: false, willReadFrequently: true });
        if (!context) return null;
        context.fillStyle = '#ffffff';
        context.fillRect(0, 0, width, height);
        context.imageSmoothingEnabled = true;
        context.imageSmoothingQuality = 'medium';
        context.drawImage(img, sx, sy, sw, sh, 0, 0, width, height);
        const imageData = context.getImageData(0, 0, width, height);
        return { width, height, rgba: imageData.data, scale };
    } catch (error) {
        if (isWasmOomError(error)) {
            tripBubbleSessionCircuitBreaker('wasm-oom');
        }
        return null;
    } finally {
        canvas.width = 0;
        canvas.height = 0;
    }
}

function uninvertRgbaInPlace(rgba: Uint8ClampedArray): void {
    for (let p = 0; p < rgba.length; p += 4) {
        rgba[p] = 255 - rgba[p];
        rgba[p + 1] = 255 - rgba[p + 1];
        rgba[p + 2] = 255 - rgba[p + 2];
    }
}

function detectWithMainThreadWasm(region: RgbaRegion, options: BubbleDetectorOptions): BubbleCandidate[] {
    if (!mainThreadWasm || !canUseBubbleMagnifier()) return [];
    try {
        return mainThreadWasm.detectBubblesRgba(region.rgba, region.width, region.height, {
            maxWorkingSide: options.maxWorkingSide ?? 960,
            readingDirection: options.readingDirection ?? 'rtl',
            allowSilent: options.allowSilent === true,
            invertLuma: options.invertLuma === true,
            enableBanding: options.enableBanding,
            roiX: options.roiX,
            roiY: options.roiY,
            roiW: options.roiW,
            roiH: options.roiH,
            scoreThreshold: options.scoreThreshold,
            maxCandidates: options.maxCandidates,
            referencePageArea: options.referencePageArea,
            physicalEdgeMask: options.physicalEdgeMask,
        });
    } catch (error) {
        if (isWasmOomError(error)) {
            tripBubbleSessionCircuitBreaker('wasm-oom');
        }
        return [];
    }
}

async function detectBand(
    img: ReadableImageSource,
    band: BubbleBand,
    maxLongSide: number,
    options: BubbleDetectionRequestOptions,
    meta: WorkerTaskMeta,
    getPriority: () => BubbleDetectionPriority,
    wasmBytes: Uint8Array | null,
): Promise<BubbleCandidate[]> {
    if (meta.isStale() || !canUseBubbleMagnifier()) return [];
    const region = readRegion(img, band.sx, band.sy, band.sw, band.sh, maxLongSide);
    if (!region || meta.isStale()) return [];
    const dims = getReadableSourceDims(img);
    const refMetrics = computeReferencePageMetrics(
        band.sx,
        band.sy,
        band.sw,
        band.sh,
        region.width,
        region.height,
        dims.width,
        dims.height,
    );
    const workerOptions = toWorkerDetectorOptions(options, {
        enableBanding: false,
        referencePageArea: options.referencePageArea ?? refMetrics.referencePageArea,
        physicalEdgeMask: options.physicalEdgeMask ?? refMetrics.physicalEdgeMask,
    });
    try {
        const bubbles = await runOnWorker(
            {
                width: region.width,
                height: region.height,
                rgbaBuffer: region.rgba.buffer as ArrayBuffer,
                options: workerOptions,
                wasmBytes,
                wasmUrl: resolveSameOriginWasmUrl(),
            },
            getPriority(),
            meta,
        );
        if (meta.isStale()) return [];
        const scaleX = band.sw / region.width;
        const scaleY = band.sh / region.height;
        return bubbles.map((bubble) => ({
            ...bubble,
            rect: {
                x: band.sx + bubble.rect.x * scaleX,
                y: band.sy + bubble.rect.y * scaleY,
                w: bubble.rect.w * scaleX,
                h: bubble.rect.h * scaleY,
            },
            bandIndex: band.index,
        }));
    } catch (error) {
        if (isSupersededError(error) || meta.isStale() || !canUseBubbleMagnifier()) return [];
        if (isWasmOomError(error)) {
            tripBubbleSessionCircuitBreaker('wasm-oom');
            return [];
        }
        await yieldToMainThread();
        if (meta.isStale() || !canUseBubbleMagnifier() || !mainThreadWasm) return [];
        const fallback = readRegion(img, band.sx, band.sy, band.sw, band.sh, maxLongSide);
        if (!fallback || meta.isStale()) return [];
        const fallbackMetrics = computeReferencePageMetrics(
            band.sx,
            band.sy,
            band.sw,
            band.sh,
            fallback.width,
            fallback.height,
            dims.width,
            dims.height,
        );
        const fallbackOptions = toWorkerDetectorOptions(options, {
            enableBanding: false,
            referencePageArea: options.referencePageArea ?? fallbackMetrics.referencePageArea,
            physicalEdgeMask: options.physicalEdgeMask ?? fallbackMetrics.physicalEdgeMask,
        });
        const bubbles = detectWithMainThreadWasm(fallback, fallbackOptions);
        const scaleX = band.sw / fallback.width;
        const scaleY = band.sh / fallback.height;
        return bubbles.map((bubble) => ({
            ...bubble,
            rect: {
                x: band.sx + bubble.rect.x * scaleX,
                y: band.sy + bubble.rect.y * scaleY,
                w: bubble.rect.w * scaleX,
                h: bubble.rect.h * scaleY,
            },
            bandIndex: band.index,
        }));
    }
}

async function detectWithCustomDetector(
    img: ReadableImageSource,
    detector: BubbleDetector,
    options: BubbleDetectionRequestOptions,
    longSide: number,
    isStale: () => boolean,
): Promise<BubbleCandidate[]> {
    const dims = getReadableSourceDims(img);
    const region = readRegion(img, 0, 0, dims.width, dims.height, longSide);
    if (!region || isStale()) return [];
    const bubbles = await detector.detect(
        { width: region.width, height: region.height, rgba: region.rgba },
        toWorkerDetectorOptions(options),
    );
    if (isStale()) return [];
    const scaleX = dims.width / region.width;
    const scaleY = dims.height / region.height;
    return (Array.isArray(bubbles) ? bubbles : []).map((bubble) => ({
        ...bubble,
        rect: {
            x: bubble.rect.x * scaleX,
            y: bubble.rect.y * scaleY,
            w: bubble.rect.w * scaleX,
            h: bubble.rect.h * scaleY,
        },
        bandIndex: undefined,
    }));
}

function attachInFlightWaiter(
    img: HTMLImageElement,
    entry: InFlightImageDetection,
    signal?: AbortSignal,
): Promise<BubbleCandidate[]> {
    if (!signal) {
        entry.activeWaiters += 1;
        return entry.promise;
    }
    if (signal.aborted) {
        return Promise.resolve([]);
    }
    entry.activeWaiters += 1;
    return new Promise<BubbleCandidate[]>((resolve) => {
        let settled = false;
        const onAbort = () => {
            if (settled) return;
            settled = true;
            entry.activeWaiters = Math.max(0, entry.activeWaiters - 1);
            if (entry.activeWaiters === 0) {
                entry.aborted = true;
                if (inFlightDetections.get(img) === entry) {
                    inFlightDetections.delete(img);
                }
                cancelImageGenerationTasks(img, entry.imgGeneration, 'Bubble detection aborted');
            }
            resolve([]);
        };
        signal.addEventListener('abort', onAbort, { once: true });
        entry.promise.then(
            (bubbles) => {
                if (settled) return;
                settled = true;
                signal.removeEventListener('abort', onAbort);
                resolve(bubbles);
            },
            () => {
                if (settled) return;
                settled = true;
                signal.removeEventListener('abort', onAbort);
                resolve([]);
            },
        );
    });
}

async function resolveWasmBytesWithGrace(graceMs: number): Promise<Uint8Array | null> {
    if (!canUseBubbleMagnifier()) return null;
    const loaded = getLoadedBubbleWasmBytes();
    if (loaded) return loaded;
    const loadPromise = loadBubbleWasmAsset();
    if (graceMs <= 0 || typeof setTimeout !== 'function') {
        return getLoadedBubbleWasmBytes();
    }
    return new Promise<Uint8Array | null>((resolve) => {
        let settled = false;
        const timer = setTimeout(() => {
            if (settled) return;
            settled = true;
            resolve(getLoadedBubbleWasmBytes());
        }, graceMs);
        loadPromise.then(
            (bytes) => {
                if (settled) return;
                settled = true;
                clearTimeout(timer);
                resolve(bytes);
            },
            () => {
                if (settled) return;
                settled = true;
                clearTimeout(timer);
                resolve(null);
            },
        );
    });
}

async function runFullPageDetection(
    img: HTMLImageElement,
    token: string,
    options: BubbleDetectionRequestOptions,
    entry: InFlightImageDetection,
): Promise<BubbleCandidate[]> {
    const { epoch, imgGeneration } = entry;
    const isStale = () =>
        entry.aborted ||
        !canUseBubbleMagnifier() ||
        epoch !== cancelEpoch ||
        imageGenerations.get(img) !== imgGeneration;
    const taskMeta: WorkerTaskMeta = {
        epoch,
        img,
        imgGeneration,
        isStale,
    };
    const meta = getUnfilteredPageSource(img);
    const syncDecoded = meta?.hasBakedOverride ? getDecodedUnfilteredImageSync(img) : null;
    const needsAsyncUnfiltered = Boolean(
        meta?.hasBakedOverride &&
            !syncDecoded &&
            isInMemoryImageUrl(meta.unfilteredSrc) &&
            meta.unfilteredSrc !== getCurrentImgSrc(img),
    );
    const syncWasm = getLoadedBubbleWasmBytes();
    const needsAsyncWasm = Boolean(!syncWasm && typeof fetch === 'function' && resolveSameOriginWasmUrl());
    let sourceImg: ReadableImageSource = syncDecoded ?? img;
    let isUnfilteredOverride = Boolean(syncDecoded);
    let wasmBytes: Uint8Array | null = syncWasm;
    if (needsAsyncUnfiltered && needsAsyncWasm) {
        const [resolved, resolvedWasm] = await Promise.all([
            resolveUnfilteredImage(img),
            resolveWasmBytesWithGrace(MODEL_GRACE_MS),
        ]);
        sourceImg = resolved.sourceImg;
        isUnfilteredOverride = resolved.isUnfilteredOverride;
        wasmBytes = resolvedWasm;
    } else if (needsAsyncUnfiltered) {
        const resolved = await resolveUnfilteredImage(img);
        sourceImg = resolved.sourceImg;
        isUnfilteredOverride = resolved.isUnfilteredOverride;
    } else if (needsAsyncWasm) {
        wasmBytes = await resolveWasmBytesWithGrace(MODEL_GRACE_MS);
    }
    if (wasmBytes && !mainThreadWasm) {
        await ensureMainThreadWasmFromBytes(wasmBytes);
    }
    if (isStale()) return [];
    const needsUninvert = Boolean(
        !isUnfilteredOverride &&
            meta?.hasBakedOverride &&
            (meta.hasInvert || img.dataset?.readerHasInvert === 'true'),
    );
    const effectiveOptions: BubbleDetectionRequestOptions = needsUninvert
        ? { ...options, invertLuma: true }
        : options;
    const sourceDims = getReadableSourceDims(sourceImg);
    const dispScaleX = img.naturalWidth / Math.max(1, sourceDims.width);
    const dispScaleY = img.naturalHeight / Math.max(1, sourceDims.height);
    const longSide = options.longSide ?? defaultLongSide();
    const detector = getActiveBubbleDetector();
    const merged: BubbleCandidate[] = [];
    if (detector.id !== BUILTIN_DETECTOR_ID) {
        try {
            merged.push(...(await detectWithCustomDetector(sourceImg, detector, effectiveOptions, longSide, isStale)));
        } catch (error) {
            if (isSupersededError(error) || isStale()) return [];
        }
    } else {
        const bands = planBubbleBands(sourceDims.width, sourceDims.height);
        for (const band of bands) {
            if (isStale()) return [];
            const bandBubbles = await detectBand(
                sourceImg,
                band,
                longSide,
                effectiveOptions,
                taskMeta,
                () => entry.priority,
                wasmBytes,
            );
            if (isStale()) return [];
            merged.push(...bandBubbles);
        }
    }
    if (isStale()) return [];
    const scaledMerged =
        dispScaleX === 1 && dispScaleY === 1
            ? merged
            : merged.map((bubble) => ({
                  ...bubble,
                  rect: scaleRectBetweenSpaces(bubble.rect, dispScaleX, dispScaleY),
              }));
    const deduped = dedupeBubbles(scaledMerged);
    const ordered = sortBubbles(deduped, options.readingDirection ?? 'rtl');
    const result = ordered.slice(0, options.maxCandidates ?? 200);
    if (!isStale() && getBubbleDetectorSourceToken(img) === token) {
        cache.set(img, { token, bubbles: result, timestamp: Date.now() });
    }
    return result;
}

export function detectForImage(
    img: HTMLImageElement,
    options: BubbleDetectionRequestOptions = {},
): Promise<BubbleCandidate[]> {
    if (!canUseBubbleMagnifier()) return Promise.resolve([]);
    if (!img || !(img.naturalWidth > 0) || !(img.naturalHeight > 0)) return Promise.resolve([]);
    if (!img.complete) return Promise.resolve([]);
    if (options.signal?.aborted) return Promise.resolve([]);
    const token = getBubbleDetectorSourceToken(img);
    const cached = cache.get(img);
    if (
        cached &&
        cached.token === token &&
        Date.now() - cached.timestamp < CACHE_TTL_MS &&
        !options.signal?.aborted
    ) {
        return Promise.resolve(cached.bubbles);
    }
    const requestedPriority: BubbleDetectionPriority = options.priority ?? 'low';
    const existing = inFlightDetections.get(img);
    if (
        existing &&
        existing.token === token &&
        !existing.aborted &&
        existing.epoch === cancelEpoch &&
        imageGenerations.get(img) === existing.imgGeneration
    ) {
        if (requestedPriority === 'high' && existing.priority !== 'high') {
            existing.priority = 'high';
            promoteImageTasks(img, existing.imgGeneration);
        }
        return attachInFlightWaiter(img, existing, options.signal);
    }
    const imgGeneration = (imageGenerations.get(img) ?? 0) + 1;
    imageGenerations.set(img, imgGeneration);
    const epoch = cancelEpoch;
    if (existing) {
        inFlightDetections.delete(img);
    }
    supersedeImageTasks(img, imgGeneration);
    const entry: InFlightImageDetection = {
        token,
        epoch,
        imgGeneration,
        priority: requestedPriority,
        activeWaiters: 0,
        aborted: false,
        promise: Promise.resolve([]),
    };
    inFlightDetections.set(img, entry);
    entry.promise = runFullPageDetection(img, token, options, entry).finally(() => {
        if (inFlightDetections.get(img) === entry) {
            inFlightDetections.delete(img);
        }
    });
    return attachInFlightWaiter(img, entry, options.signal);
}

export interface LocalRegionBounds {
    sx: number;
    sy: number;
    sw: number;
    sh: number;
}

export function computeLocalRegionBounds(
    pointX: number,
    pointY: number,
    naturalWidth: number,
    naturalHeight: number,
    minRadius: number,
    maxRadius: number,
    ratio = 0.65,
): LocalRegionBounds {
    if (!(naturalWidth > 0) || !(naturalHeight > 0)) {
        return { sx: 0, sy: 0, sw: 0, sh: 0 };
    }
    const radius = Math.max(
        minRadius,
        Math.min(maxRadius, Math.round(ratio * Math.min(naturalWidth, naturalHeight))),
    );
    const sw = Math.min(naturalWidth, radius * 2);
    const sh = Math.min(naturalHeight, radius * 2);
    const sx = Math.max(0, Math.min(naturalWidth - sw, Math.floor(pointX - sw / 2)));
    const sy = Math.max(0, Math.min(naturalHeight - sh, Math.floor(pointY - sh / 2)));
    return { sx, sy, sw, sh };
}

export async function detectLocalForImage(
    img: HTMLImageElement,
    clientX: number,
    clientY: number,
    options: BubbleDetectionRequestOptions = {},
): Promise<BubbleCandidate | null> {
    if (!canUseBubbleMagnifier()) return null;
    if (!img || !(img.naturalWidth > 0) || !(img.naturalHeight > 0) || !img.complete) return null;
    const epoch = cancelEpoch;
    const isStale = () => Boolean(options.signal?.aborted) || epoch !== cancelEpoch || !canUseBubbleMagnifier();
    if (isStale()) return null;
    const dispPoint = clientToNatural(img, clientX, clientY);
    if (!dispPoint) return null;
    const [{ sourceImg, isUnfilteredOverride }, wasmBytes] = await Promise.all([
        resolveUnfilteredImage(img),
        resolveWasmBytesWithGrace(MODEL_GRACE_MS),
    ]);
    if (wasmBytes && !mainThreadWasm) {
        await ensureMainThreadWasmFromBytes(wasmBytes);
    }
    if (isStale()) return null;
    const meta = getUnfilteredPageSource(img);
    const needsUninvert = Boolean(
        !isUnfilteredOverride &&
            meta?.hasBakedOverride &&
            (meta.hasInvert || img.dataset?.readerHasInvert === 'true'),
    );
    const sourceDims = getReadableSourceDims(sourceImg);
    const toOrigX = sourceDims.width / Math.max(1, img.naturalWidth);
    const toOrigY = sourceDims.height / Math.max(1, img.naturalHeight);
    const origPoint = { x: dispPoint.x * toOrigX, y: dispPoint.y * toOrigY };
    const { sx, sy, sw, sh } = computeLocalRegionBounds(
        origPoint.x,
        origPoint.y,
        sourceDims.width,
        sourceDims.height,
        280,
        720,
        0.65,
    );
    const region = readRegion(sourceImg, sx, sy, sw, sh, 768);
    if (!region || isStale()) return null;
    if (needsUninvert) {
        uninvertRgbaInPlace(region.rgba);
    }
    const localX = (origPoint.x - sx) * region.scale;
    const localY = (origPoint.y - sy) * region.scale;
    const allowFallback = Boolean(options.allowFallback);
    const refMetrics = computeReferencePageMetrics(
        sx,
        sy,
        sw,
        sh,
        region.width,
        region.height,
        sourceDims.width,
        sourceDims.height,
    );
    const workerOptions = toWorkerDetectorOptions(options, {
        scoreThreshold: Math.min(0.28, options.scoreThreshold ?? 0.28),
        allowSilent: options.allowSilent === true,
        maxCandidates: 8,
        referencePageArea: options.referencePageArea ?? refMetrics.referencePageArea,
        physicalEdgeMask: options.physicalEdgeMask ?? refMetrics.physicalEdgeMask,
    });
    let bubble: BubbleCandidate | null = null;
    try {
        const results = await runOnWorker(
            {
                width: region.width,
                height: region.height,
                rgbaBuffer: region.rgba.buffer as ArrayBuffer,
                options: workerOptions,
                wasmBytes,
                wasmUrl: resolveSameOriginWasmUrl(),
                seed: { x: localX, y: localY, workScale: region.scale, allowFallback },
            },
            options.priority ?? 'high',
            { epoch, signal: options.signal, isStale },
        );
        if (isStale()) return null;
        bubble = results[0] ?? null;
    } catch (error) {
        if (isSupersededError(error) || isStale()) return null;
        if (isWasmOomError(error)) {
            tripBubbleSessionCircuitBreaker('wasm-oom');
            return null;
        }
        await yieldToMainThread();
        if (isStale() || !mainThreadWasm) return null;
        const fallback = readRegion(sourceImg, sx, sy, sw, sh, 768);
        if (!fallback || isStale()) return null;
        if (needsUninvert) {
            uninvertRgbaInPlace(fallback.rgba);
        }
        const fallbackMetrics = computeReferencePageMetrics(
            sx,
            sy,
            sw,
            sh,
            fallback.width,
            fallback.height,
            sourceDims.width,
            sourceDims.height,
        );
        try {
            bubble = mainThreadWasm.detectLocalSeedRgba(
                fallback.rgba,
                fallback.width,
                fallback.height,
                (origPoint.x - sx) * fallback.scale,
                (origPoint.y - sy) * fallback.scale,
                {
                    allowFallback,
                    scoreThreshold: workerOptions.scoreThreshold,
                    allowSilent: workerOptions.allowSilent === true,
                    invertLuma: workerOptions.invertLuma === true,
                    referencePageArea: options.referencePageArea ?? fallbackMetrics.referencePageArea,
                    physicalEdgeMask: options.physicalEdgeMask ?? fallbackMetrics.physicalEdgeMask,
                },
            );
        } catch (err) {
            if (isWasmOomError(err)) {
                tripBubbleSessionCircuitBreaker('wasm-oom');
            }
            return null;
        }
    }
    if (!bubble || isStale()) return null;
    const origRect: BubbleRect = {
        x: sx + (bubble.rect.x * sw) / Math.max(1, region.width),
        y: sy + (bubble.rect.y * sh) / Math.max(1, region.height),
        w: (bubble.rect.w * sw) / Math.max(1, region.width),
        h: (bubble.rect.h * sh) / Math.max(1, region.height),
    };
    const dispRect = scaleRectBetweenSpaces(origRect, 1 / toOrigX, 1 / toOrigY);
    const clamped = clampBubbleRect(dispRect, img.naturalWidth, img.naturalHeight);
    if (!clamped) return null;
    return { ...bubble, rect: clamped, kind: 'local', bandIndex: undefined };
}

export function getCachedBubbles(img: HTMLImageElement): BubbleCandidate[] | null {
    const cached = cache.get(img);
    if (!cached || cached.token !== getBubbleDetectorSourceToken(img)) return null;
    if (Date.now() - cached.timestamp >= CACHE_TTL_MS) return null;
    return cached.bubbles;
}

export interface SingleTapTier2RescueGateInput {
    displayStyle: BubbleDisplayStyle;
    wasmReady: boolean;
    unetReady: boolean;
    circuitBroken: boolean;
    toleranceNatural?: number;
}

/**
 * Pure R8-c single-tap neural-gated Tier-2 rescue admission predicate (v4.5.0-rc):
 * Admits Tier-2 white-paper text clusters (`score >= 0.34`) strictly when the tap lands
 * inside or on the candidate border (`borderDistance <= 0`, zero outer tolerance band so
 * blank-margin taps pass through 100% to page turn / menu) in `natural_sticker` mode with
 * WASM+UNet ready, while hard-rejecting low-confidence fragments and Tier-3 (`0.20`)
 * blank-area fallback boxes.
 */
export function evaluateSingleTapTier2RescueCandidate(
    candidate: BubbleCandidate | null | undefined,
    tapX: number,
    tapY: number,
    gate: SingleTapTier2RescueGateInput,
): BubbleCandidate | null {
    if (gate.displayStyle !== 'natural_sticker') return null;
    if (!gate.wasmReady || !gate.unetReady || gate.circuitBroken) return null;
    if (!candidate || !Number.isFinite(candidate.score) || candidate.score < SINGLE_TAP_TIER2_RESCUE_MIN_SCORE) {
        return null;
    }
    return findBubbleAt([candidate], tapX, tapY, 0);
}

export interface ClickCandidateSyncOptions {
    displayStyle?: BubbleDisplayStyle;
    toleranceNatural?: number;
}

/**
 * Synchronous local hit test used by the click predicate (`consumeBubbleClick`),
 * powered 100% by single-source `bubble_core.wasm` (zero duplicate TS CV code).
 *
 * Includes R8-c single-tap neural-gated Tier-2 rescue when Stage-1 misses in
 * `natural_sticker` mode and WASM + `.mabm` are ready (requiring `score >= 0.34` and interior hit).
 */
export function detectClickCandidateSync(
    img: HTMLImageElement,
    clientX: number,
    clientY: number,
    readingDirection: BubbleReadingDirection = 'rtl',
    clickOptions?: ClickCandidateSyncOptions,
): { bubbles: BubbleCandidate[]; index: number } | null {
    if (!canUseBubbleMagnifier()) return null;
    if (!img || !(img.naturalWidth > 0) || !(img.naturalHeight > 0) || !img.complete) return null;
    const point = clientToNatural(img, clientX, clientY);
    if (!point) return null;
    const tolerance = clickOptions?.toleranceNatural ?? 24;
    const cached = getCachedBubbles(img);
    if (cached) {
        const hit = findBubbleAt(cached, point.x, point.y, tolerance);
        if (hit) {
            return { bubbles: cached, index: cached.indexOf(hit) };
        }
    }
    if (!mainThreadWasm) {
        void ensureMainThreadWasm();
        return null;
    }
    const meta = getUnfilteredPageSource(img);
    const decodedUnfiltered = meta?.hasBakedOverride ? getDecodedUnfilteredImageSync(img) : null;
    if (meta?.hasBakedOverride && !decodedUnfiltered) {
        warmUnfilteredImage(img);
    }
    const sourceImg: ReadableImageSource = decodedUnfiltered ?? img;
    const sourceDims = getReadableSourceDims(sourceImg);
    const toOrigX = sourceDims.width / Math.max(1, img.naturalWidth);
    const toOrigY = sourceDims.height / Math.max(1, img.naturalHeight);
    const origPoint = { x: point.x * toOrigX, y: point.y * toOrigY };
    const { sx, sy, sw, sh } = computeLocalRegionBounds(
        origPoint.x,
        origPoint.y,
        sourceDims.width,
        sourceDims.height,
        280,
        720,
        0.65,
    );

    // Build a webtoon-safe context band (width = full page width, height <= 2 * width)
    // so C++17 `detectBubblesRgba` natively computes exact `physEdgeMask` (physBt vs innerRoiBt)
    // and capped `fullRefWorkArea` without drawing huge 12,000px webtoons on click.
    const bandW = sourceDims.width;
    const maxBandH = Math.min(sourceDims.height, Math.max(sh + 16, sourceDims.width * 2));
    let bandY = Math.max(0, Math.min(sourceDims.height - maxBandH, Math.floor(origPoint.y - maxBandH * 0.5)));
    if (sy > 0 && sy - bandY < 4) {
        bandY = Math.max(0, sy - 4);
    }
    if (sy + sh < sourceDims.height && bandY + maxBandH - (sy + sh) < 4) {
        bandY = Math.min(sourceDims.height - maxBandH, sy + sh + 4 - maxBandH);
    }
    const bandH = Math.min(sourceDims.height - bandY, maxBandH);

    const needsUninvert = Boolean(
        !decodedUnfiltered &&
            meta?.hasBakedOverride &&
            (meta.hasInvert || img.dataset?.readerHasInvert === 'true'),
    );
    const bandRegion = readCachedSyncBandRegion(
        sourceImg,
        getBubbleDetectorSourceToken(img),
        bandY,
        bandW,
        bandH,
        960,
        needsUninvert,
    );
    if (!bandRegion) return null;

    const bandRefMetrics = computeReferencePageMetrics(
        0,
        bandY,
        bandW,
        bandH,
        bandRegion.width,
        bandRegion.height,
        sourceDims.width,
        sourceDims.height,
    );

    const roiX = Math.max(0, Math.min(bandRegion.width - 1, Math.floor((sx / Math.max(1, bandW)) * bandRegion.width)));
    const roiY = Math.max(
        0,
        Math.min(bandRegion.height - 1, Math.floor(((sy - bandY) / Math.max(1, bandH)) * bandRegion.height)),
    );
    const roiRight = Math.max(
        roiX + 1,
        Math.min(bandRegion.width, Math.ceil(((sx + sw) / Math.max(1, bandW)) * bandRegion.width)),
    );
    const roiBottom = Math.max(
        roiY + 1,
        Math.min(bandRegion.height, Math.ceil(((sy + sh - bandY) / Math.max(1, bandH)) * bandRegion.height)),
    );
    const roiW = roiRight - roiX;
    const roiH = roiBottom - roiY;

    let bubbles: BubbleCandidate[];
    try {
        bubbles = mainThreadWasm.detectBubblesRgba(bandRegion.rgba, bandRegion.width, bandRegion.height, {
            logicalWidth: bandW,
            logicalHeight: bandH,
            maxWorkingSide: 960,
            readingDirection,
            allowSilent: false,
            invertLuma: false,
            enableBanding: false,
            roiX,
            roiY,
            roiW,
            roiH,
            scoreThreshold: 0.36,
            maxCandidates: 32,
            referencePageArea: bandRefMetrics.referencePageArea,
            physicalEdgeMask: bandRefMetrics.physicalEdgeMask,
        });
    } catch (error) {
        if (isWasmOomError(error)) {
            tripBubbleSessionCircuitBreaker('wasm-oom');
        }
        return null;
    }

    const mapped = bubbles.map((bubble) => ({
        ...bubble,
        rect: {
            x: bubble.rect.x / toOrigX,
            y: (bandY + bubble.rect.y) / toOrigY,
            w: bubble.rect.w / toOrigX,
            h: bubble.rect.h / toOrigY,
        },
    }));
    const hit = findBubbleAt(mapped, point.x, point.y, tolerance);
    if (hit) {
        return { bubbles: mapped, index: mapped.indexOf(hit) };
    }

    // R8-c single-tap neural-gated Tier-2 rescue (strictly requires natural_sticker + WASM + .mabm + score >= 0.34 + interior hit).
    const displayStyle = clickOptions?.displayStyle ?? 'natural_sticker';
    const unetReady = getLoadedBubbleModelBytes() !== null;
    if (displayStyle === 'natural_sticker' && unetReady && canUseBubbleMagnifier()) {
        try {
            const tapBandX = (origPoint.x / Math.max(1, bandW)) * bandRegion.width;
            const tapBandY = ((origPoint.y - bandY) / Math.max(1, bandH)) * bandRegion.height;
            const seed = mainThreadWasm.detectLocalSeedRgba(
                bandRegion.rgba,
                bandRegion.width,
                bandRegion.height,
                tapBandX,
                tapBandY,
                {
                    allowFallback: false,
                    scoreThreshold: 0.36,
                    referencePageArea: bandRefMetrics.referencePageArea,
                    physicalEdgeMask: bandRefMetrics.physicalEdgeMask,
                },
            );
            if (seed) {
                const scaleX = bandW / Math.max(1, bandRegion.width);
                const scaleY = bandH / Math.max(1, bandRegion.height);
                const mappedSeed: BubbleCandidate = {
                    ...seed,
                    rect: {
                        x: (seed.rect.x * scaleX) / toOrigX,
                        y: (bandY + seed.rect.y * scaleY) / toOrigY,
                        w: (seed.rect.w * scaleX) / toOrigX,
                        h: (seed.rect.h * scaleY) / toOrigY,
                    },
                };
                const rescued = evaluateSingleTapTier2RescueCandidate(mappedSeed, point.x, point.y, {
                    displayStyle,
                    wasmReady: true,
                    unetReady,
                    circuitBroken: sessionCircuitBroken,
                    toleranceNatural: tolerance,
                });
                if (rescued) {
                    return { bubbles: [rescued], index: 0 };
                }
            }
            // High-res 768px local-crop Tier-2 retry when 960px full-page downscale blurred out
            // a small high-contrast bubble (e.g. smooth oval on dark sofa). Strict score >= 0.70
            // avoids false C4 blank-tap intercepts while matching LP local-crop recall.
            if (!seed) {
                const localRegion = readRegion(sourceImg, sx, sy, sw, sh, 768);
                if (localRegion) {
                    if (needsUninvert) {
                        uninvertRgbaInPlace(localRegion.rgba);
                    }
                    const localRefMetrics = computeReferencePageMetrics(
                        sx,
                        sy,
                        sw,
                        sh,
                        localRegion.width,
                        localRegion.height,
                        sourceDims.width,
                        sourceDims.height,
                    );
                    const tapLocalX = ((origPoint.x - sx) / Math.max(1, sw)) * localRegion.width;
                    const tapLocalY = ((origPoint.y - sy) / Math.max(1, sh)) * localRegion.height;
                    const localSeed = mainThreadWasm.detectLocalSeedRgba(
                        localRegion.rgba,
                        localRegion.width,
                        localRegion.height,
                        tapLocalX,
                        tapLocalY,
                        {
                            allowFallback: false,
                            scoreThreshold: 0.7,
                            referencePageArea: localRefMetrics.referencePageArea,
                            physicalEdgeMask: localRefMetrics.physicalEdgeMask,
                        },
                    );
                    if (localSeed) {
                        const lScaleX = sw / Math.max(1, localRegion.width);
                        const lScaleY = sh / Math.max(1, localRegion.height);
                        const mappedLocalSeed: BubbleCandidate = {
                            ...localSeed,
                            rect: {
                                x: (sx + localSeed.rect.x * lScaleX) / toOrigX,
                                y: (sy + localSeed.rect.y * lScaleY) / toOrigY,
                                w: (localSeed.rect.w * lScaleX) / toOrigX,
                                h: (localSeed.rect.h * lScaleY) / toOrigY,
                            },
                        };
                        const rescuedLocal = evaluateSingleTapTier2RescueCandidate(mappedLocalSeed, point.x, point.y, {
                            displayStyle,
                            wasmReady: true,
                            unetReady,
                            circuitBroken: sessionCircuitBroken,
                            toleranceNatural: tolerance,
                        });
                        if (rescuedLocal) {
                            return { bubbles: [rescuedLocal], index: 0 };
                        }
                    }
                }
            }
        } catch (error) {
            if (isWasmOomError(error)) {
                tripBubbleSessionCircuitBreaker('wasm-oom');
            }
        }
    }

    return null;
}

/**
 * 4A long-press / right-click local candidate predicate:
 * Strictly admits only candidates with `score > LONG_PRESS_LOCAL_CANDIDATE_MIN_SCORE` (`> 0.20`,
 * rejecting `0.20` Tier-3 synthetic fallback boxes, aligned with Android `onLongPress`) whose
 * box matches `(tapX, tapY)` within `toleranceNatural` (default `24`).
 */
export function evaluateLongPressLocalCandidate(
    candidate: BubbleCandidate | null | undefined,
    tapX: number,
    tapY: number,
    toleranceNatural = 24,
): BubbleCandidate | null {
    if (
        candidate == null ||
        !Number.isFinite(candidate.score) ||
        !(candidate.score > LONG_PRESS_LOCAL_CANDIDATE_MIN_SCORE)
    ) {
        return null;
    }
    return findBubbleAt([candidate], tapX, tapY, toleranceNatural);
}

/**
 * Synchronous local hit probe used by `4A` right-click (`contextmenu`) routing:
 * Checks cached full-page bubbles, then local Stage-1 (`detectBubblesRgba`), then
 * `detectLocalSeedRgba(..., { allowFallback: false })` gated by `evaluateLongPressLocalCandidate`
 * (`score > 0.20`). Returns `null` on blank artwork so native browser menus pass through untouched.
 */
export function probeLocalBubbleCandidateSync(
    img: HTMLImageElement,
    clientX: number,
    clientY: number,
    readingDirection: BubbleReadingDirection = 'rtl',
    options?: ClickCandidateSyncOptions,
): BubbleCandidate | null {
    if (!canUseBubbleMagnifier()) return null;
    if (!img || !(img.naturalWidth > 0) || !(img.naturalHeight > 0) || !img.complete) return null;
    const point = clientToNatural(img, clientX, clientY);
    if (!point) return null;
    const tolerance = options?.toleranceNatural ?? 24;
    const cached = getCachedBubbles(img);
    if (cached) {
        const hit = findBubbleAt(cached, point.x, point.y, tolerance);
        if (hit) {
            return hit;
        }
    }
    if (!mainThreadWasm || isBubbleSessionCircuitBroken()) {
        void ensureMainThreadWasm();
        return null;
    }
    const meta = getUnfilteredPageSource(img);
    const decodedUnfiltered = meta?.hasBakedOverride ? getDecodedUnfilteredImageSync(img) : null;
    if (meta?.hasBakedOverride && !decodedUnfiltered) {
        warmUnfilteredImage(img);
    }
    const sourceImg: ReadableImageSource = decodedUnfiltered ?? img;
    const sourceDims = getReadableSourceDims(sourceImg);
    const toOrigX = sourceDims.width / Math.max(1, img.naturalWidth);
    const toOrigY = sourceDims.height / Math.max(1, img.naturalHeight);
    const origPoint = { x: point.x * toOrigX, y: point.y * toOrigY };
    const { sx, sy, sw, sh } = computeLocalRegionBounds(
        origPoint.x,
        origPoint.y,
        sourceDims.width,
        sourceDims.height,
        280,
        720,
        0.65,
    );

    const bandW = sourceDims.width;
    const maxBandH = Math.min(sourceDims.height, Math.max(sh + 16, sourceDims.width * 2));
    let bandY = Math.max(0, Math.min(sourceDims.height - maxBandH, Math.floor(origPoint.y - maxBandH * 0.5)));
    if (sy > 0 && sy - bandY < 4) {
        bandY = Math.max(0, sy - 4);
    }
    if (sy + sh < sourceDims.height && bandY + maxBandH - (sy + sh) < 4) {
        bandY = Math.min(sourceDims.height - maxBandH, sy + sh + 4 - maxBandH);
    }
    const bandH = Math.min(sourceDims.height - bandY, maxBandH);

    const needsUninvert = Boolean(
        !decodedUnfiltered &&
            meta?.hasBakedOverride &&
            (meta.hasInvert || img.dataset?.readerHasInvert === 'true'),
    );
    const bandRegion = readCachedSyncBandRegion(
        sourceImg,
        getBubbleDetectorSourceToken(img),
        bandY,
        bandW,
        bandH,
        960,
        needsUninvert,
    );
    if (!bandRegion) return null;

    const bandRefMetrics = computeReferencePageMetrics(
        0,
        bandY,
        bandW,
        bandH,
        bandRegion.width,
        bandRegion.height,
        sourceDims.width,
        sourceDims.height,
    );

    const roiX = Math.max(0, Math.min(bandRegion.width - 1, Math.floor((sx / Math.max(1, bandW)) * bandRegion.width)));
    const roiY = Math.max(
        0,
        Math.min(bandRegion.height - 1, Math.floor(((sy - bandY) / Math.max(1, bandH)) * bandRegion.height)),
    );
    const roiRight = Math.max(
        roiX + 1,
        Math.min(bandRegion.width, Math.ceil(((sx + sw) / Math.max(1, bandW)) * bandRegion.width)),
    );
    const roiBottom = Math.max(
        roiY + 1,
        Math.min(bandRegion.height, Math.ceil(((sy + sh - bandY) / Math.max(1, bandH)) * bandRegion.height)),
    );
    const roiW = roiRight - roiX;
    const roiH = roiBottom - roiY;

    let bubbles: BubbleCandidate[];
    try {
        bubbles = mainThreadWasm.detectBubblesRgba(bandRegion.rgba, bandRegion.width, bandRegion.height, {
            logicalWidth: bandW,
            logicalHeight: bandH,
            maxWorkingSide: 960,
            readingDirection,
            allowSilent: false,
            invertLuma: false,
            enableBanding: false,
            roiX,
            roiY,
            roiW,
            roiH,
            scoreThreshold: 0.36,
            maxCandidates: 32,
            referencePageArea: bandRefMetrics.referencePageArea,
            physicalEdgeMask: bandRefMetrics.physicalEdgeMask,
        });
    } catch (error) {
        if (isWasmOomError(error)) {
            tripBubbleSessionCircuitBreaker('wasm-oom');
        }
        return null;
    }

    const mapped = bubbles.map((bubble) => ({
        ...bubble,
        rect: {
            x: bubble.rect.x / toOrigX,
            y: (bandY + bubble.rect.y) / toOrigY,
            w: bubble.rect.w / toOrigX,
            h: bubble.rect.h / toOrigY,
        },
    }));
    const hit = findBubbleAt(mapped, point.x, point.y, tolerance);
    if (hit) {
        return hit;
    }

    if (!canUseBubbleMagnifier()) return null;
    try {
        const tapBandX = (origPoint.x / Math.max(1, bandW)) * bandRegion.width;
        const tapBandY = ((origPoint.y - bandY) / Math.max(1, bandH)) * bandRegion.height;
        const seed = mainThreadWasm.detectLocalSeedRgba(
            bandRegion.rgba,
            bandRegion.width,
            bandRegion.height,
            tapBandX,
            tapBandY,
            {
                allowFallback: false,
                scoreThreshold: 0.36,
                referencePageArea: bandRefMetrics.referencePageArea,
                physicalEdgeMask: bandRefMetrics.physicalEdgeMask,
            },
        );
        if (seed) {
            const scaleX = bandW / Math.max(1, bandRegion.width);
            const scaleY = bandH / Math.max(1, bandRegion.height);
            const mappedSeed: BubbleCandidate = {
                ...seed,
                rect: {
                    x: (seed.rect.x * scaleX) / toOrigX,
                    y: (bandY + seed.rect.y * scaleY) / toOrigY,
                    w: (seed.rect.w * scaleX) / toOrigX,
                    h: (seed.rect.h * scaleY) / toOrigY,
                },
            };
            return evaluateLongPressLocalCandidate(mappedSeed, point.x, point.y, tolerance);
        }
    } catch (error) {
        if (isWasmOomError(error)) {
            tripBubbleSessionCircuitBreaker('wasm-oom');
        }
    }

    return null;
}

export function cancelBubbleDetection(): void {
    cancelEpoch += 1;
    inFlightDetections = new WeakMap<HTMLImageElement, InFlightImageDetection>();
    const error = new BubbleSupersededError('Bubble detection cancelled');
    const queued = workerQueue.splice(0, workerQueue.length);
    if (activeWorkerTask) {
        const active = activeWorkerTask;
        activeWorkerTask = null;
        terminateWorker();
        settleWorkerTask(active, false, error);
    } else {
        terminateWorker();
    }
    for (const task of queued) {
        settleWorkerTask(task, false, error);
    }
}

export function clearBubbleDetectionCache(img?: HTMLImageElement): void {
    clearStage3PrewarmVerdict();
    lastSyncBandCache = null;
    if (img) {
        cache.delete(img);
        return;
    }
    cache = new WeakMap<HTMLImageElement, CacheEntry>();
    imageGenerations = new WeakMap<HTMLImageElement, number>();
    inFlightDetections = new WeakMap<HTMLImageElement, InFlightImageDetection>();
    unfilteredDecodeCache.clear();
    cancelBubbleDetection();
}

export function getBubbleReadingDirection(value: number): BubbleReadingDirection {
    return value === 1 ? 'rtl' : 'ltr';
}

export function normalizeModelGridSize(modelSize: number | undefined): number {
    return modelSize === 384 ? 384 : modelSize === 320 ? 320 : MABM_INPUT_SIZE;
}

function readSquareModelRoi(
    img: ReadableImageSource,
    roi: NaturalStickerRoi,
    modelSize = roi.modelSize ?? MABM_INPUT_SIZE,
    padColor = '#ffffff',
): Uint8ClampedArray | null {
    if (typeof document === 'undefined') return null;
    const size = normalizeModelGridSize(modelSize);
    const canvas = document.createElement('canvas');
    try {
        if (isRealHtmlCanvas(canvas) && mainThreadWasm && mainThreadWasm.supportsAreaResample()) {
            const [padR, padG, padB] = parseHexPadColor(padColor);
            const intHdW = Math.max(0, Math.round(roi.hdW));
            const intHdH = Math.max(0, Math.round(roi.hdH));
            const intSpan = Math.max(1, Math.round(roi.roiSpan));
            const intRoiX = Math.round(roi.roiX);
            const intRoiY = Math.round(roi.roiY);
            const intHdX = Math.round(roi.hdX);
            const intHdY = Math.round(roi.hdY);
            const strips = planSquareRoiResampleStrips(intRoiY, intSpan, intHdY, intHdH, intHdW, size);
            if (strips.length === 0) return null;
            const out = new Uint8ClampedArray(size * size * 4);
            for (const strip of strips) {
                const stripH = strip.srcY1 - strip.srcY0;
                const raw =
                    stripH > 0 && intHdW > 0
                        ? readCanvasSlice1To1(canvas, img, intHdX, intHdY + strip.srcY0, intHdW, stripH, padColor)
                        : null;
                if (stripH > 0 && intHdW > 0 && !raw) return null;
                mainThreadWasm.resampleAreaRgbaSquareRoi({
                    srcRgba: raw,
                    srcW: raw ? intHdW : 0,
                    srcH: raw ? stripH : 0,
                    srcYOffset: strip.srcY0,
                    roiX: intRoiX,
                    roiY: intRoiY,
                    roiSpan: intSpan,
                    hdX: intHdX,
                    hdY: intHdY,
                    hdW: intHdW,
                    hdH: intHdH,
                    dstSize: size,
                    dstY0: strip.dstY0,
                    dstY1: strip.dstY1,
                    padR,
                    padG,
                    padB,
                    outDst: out,
                });
            }
            return out;
        }
        canvas.width = size;
        canvas.height = size;
        const context = canvas.getContext('2d', { alpha: false, willReadFrequently: true });
        if (!context) return null;
        context.fillStyle = padColor;
        context.fillRect(0, 0, size, size);
        const dstX = ((roi.hdX - roi.roiX) / roi.roiSpan) * size;
        const dstY = ((roi.hdY - roi.roiY) / roi.roiSpan) * size;
        const dstW = (roi.hdW / roi.roiSpan) * size;
        const dstH = (roi.hdH / roi.roiSpan) * size;
        context.imageSmoothingEnabled = true;
        context.imageSmoothingQuality = 'medium';
        context.drawImage(img, roi.hdX, roi.hdY, roi.hdW, roi.hdH, dstX, dstY, dstW, dstH);
        return context.getImageData(0, 0, size, size).data;
    } catch (error) {
        if (isWasmOomError(error)) {
            tripBubbleSessionCircuitBreaker('wasm-oom');
        }
        return null;
    } finally {
        canvas.width = 0;
        canvas.height = 0;
    }
}

function readHdStickerRegion(
    img: ReadableImageSource,
    roi: NaturalStickerRoi,
    targetPixelScale: number,
): { width: number; height: number; rgba: Uint8ClampedArray } | null {
    if (typeof document === 'undefined') return null;
    const safeScale = Number.isFinite(targetPixelScale) && targetPixelScale > 0 ? targetPixelScale : 1;
    let width = Math.max(1, Math.round(roi.hdW * safeScale));
    let height = Math.max(1, Math.round(roi.hdH * safeScale));
    const longSide = Math.max(width, height);
    const longScale = longSide > MAX_STICKER_HD_LONG_SIDE ? MAX_STICKER_HD_LONG_SIDE / longSide : 1;
    const pixelScale =
        width * height > MAX_STICKER_HD_PIXELS
            ? Math.sqrt(MAX_STICKER_HD_PIXELS / Math.max(1, width * height))
            : 1;
    const clampScale = Math.min(1, longScale, pixelScale);
    if (clampScale < 1) {
        width = Math.max(1, Math.floor(width * clampScale));
        height = Math.max(1, Math.floor(height * clampScale));
    }
    const canvas = document.createElement('canvas');
    try {
        if (isRealHtmlCanvas(canvas) && mainThreadWasm && mainThreadWasm.supportsAreaResample()) {
            const rgba = resampleImageRegionWithWasm(
                canvas,
                mainThreadWasm,
                img,
                roi.hdX,
                roi.hdY,
                roi.hdW,
                roi.hdH,
                width,
                height,
                '#ffffff',
            );
            return rgba ? { width, height, rgba } : null;
        }
        canvas.width = width;
        canvas.height = height;
        const context = canvas.getContext('2d', { alpha: false, willReadFrequently: true });
        if (!context) return null;
        context.fillStyle = '#ffffff';
        context.fillRect(0, 0, width, height);
        context.imageSmoothingEnabled = true;
        context.imageSmoothingQuality = 'high';
        context.drawImage(img, roi.hdX, roi.hdY, roi.hdW, roi.hdH, 0, 0, width, height);
        return { width, height, rgba: context.getImageData(0, 0, width, height).data };
    } catch (error) {
        if (isWasmOomError(error)) {
            tripBubbleSessionCircuitBreaker('wasm-oom');
        }
        return null;
    } finally {
        canvas.width = 0;
        canvas.height = 0;
    }
}

async function resolveModelBytesWithGrace(graceMs: number): Promise<Uint8Array | null> {
    if (!canUseBubbleMagnifier()) return null;
    const loaded = getLoadedBubbleModelBytes();
    if (loaded) return loaded;
    const loadPromise = loadBubbleModelAsset();
    if (graceMs <= 0 || typeof setTimeout !== 'function') {
        return getLoadedBubbleModelBytes();
    }
    return new Promise<Uint8Array | null>((resolve) => {
        let settled = false;
        const timer = setTimeout(() => {
            if (settled) return;
            settled = true;
            resolve(getLoadedBubbleModelBytes());
        }, graceMs);
        loadPromise.then(
            (bytes) => {
                if (settled) return;
                settled = true;
                clearTimeout(timer);
                resolve(bytes);
            },
            () => {
                if (settled) return;
                settled = true;
                clearTimeout(timer);
                resolve(null);
            },
        );
    });
}

/**
 * Stage-2 (R6) Hop-2 slender-strip aspect gate: only elongated speech strips
 * (`aspect >= 2.2`) may chase a second wall-hit expansion hop, blocking
 * isotropic 2D consecutive ballooning.
 */
export function canAttemptSecondR6Hop(aspect: number): boolean {
    return Number.isFinite(aspect) && aspect >= R6_SECOND_HOP_MIN_ASPECT;
}

/**
 * Stage-2 (R6) post-expansion hard circuit breaker: rejects an expanded hop (preserving
 * the previous hop's clean single bubble) whenever effective mask area balloons past
 * `2.35x` (broken-outline bleed into adjacent bubble / gutter) or the tight box swallows
 * more than half a panel (`w > 0.62 * pageWidth && h > 0.42 * pageHeight`).
 */
export function shouldAcceptR6ExpandedHop(
    prevEffArea: number | null,
    retryEffArea: number | undefined,
    retryTightRect: { w: number; h: number } | null | undefined,
    pageWidth: number,
    pageHeight: number,
): boolean {
    if (retryEffArea !== undefined && !Number.isFinite(retryEffArea)) {
        return false;
    }
    if (
        retryTightRect != null &&
        (!Number.isFinite(retryTightRect.w) || !Number.isFinite(retryTightRect.h))
    ) {
        return false;
    }
    if (
        prevEffArea != null &&
        Number.isFinite(prevEffArea) &&
        prevEffArea > 0 &&
        typeof retryEffArea === 'number' &&
        retryEffArea > prevEffArea * R6_MAX_AREA_GROWTH_RATIO
    ) {
        return false;
    }
    if (
        retryTightRect != null &&
        pageWidth > 0 &&
        pageHeight > 0 &&
        retryTightRect.w > pageWidth * R6_PANEL_SWALLOW_MAX_W_RATIO &&
        retryTightRect.h > pageHeight * R6_PANEL_SWALLOW_MAX_H_RATIO
    ) {
        return false;
    }
    return true;
}

/**
 * Pure R6 multi-hop expansion coordinator (`hop < MAX_WALL_HIT_EXPANSION_HOPS = 2`)
 * with v4.5.0-rc hard breakers (mirroring Android `BubbleDetectionCoordinator.kt`):
 * - Hop 2 requires an elongated strip (`aspect >= 2.2`).
 * - Any expanded hop causing area blowup (`> 2.35x`) or half-panel swallow
 *   (`w > 0.62 * pageW && h > 0.42 * pageH`) is immediately rejected and rolls back
 *   to the previous valid hop (`allowExpand = false`, instant Worker `probCache` hit).
 */
export async function runR6StickerHopLoop(
    initialRoi: NaturalStickerRoi,
    executePass: (roi: NaturalStickerRoi, allowExpand: boolean) => Promise<WorkerStickerOutcome | null>,
    isStale: () => boolean,
    maxHops = MAX_WALL_HIT_EXPANSION_HOPS,
    pageDims?: { width: number; height: number },
): Promise<NaturalStickerResult | null> {
    let currentRoi = initialRoi;
    let lastValidRoi: NaturalStickerRoi | null = null;
    let lastValidEffArea: number | null = null;
    const pageW = pageDims?.width ?? initialRoi.pageWidth ?? 0;
    const pageH = pageDims?.height ?? initialRoi.pageHeight ?? 0;
    let hop = 0;

    const renderLastValid = async (): Promise<NaturalStickerResult | null> => {
        if (!lastValidRoi) return null;
        const fallback = await executePass(lastValidRoi, false);
        return !isStale() && fallback?.kind === 'rendered' ? fallback.sticker : null;
    };

    while (hop < maxHops) {
        if (isStale()) return null;
        const outcome = await executePass(currentRoi, true);
        if (isStale()) return null;
        if (!outcome || outcome.kind === 'rejected') {
            return renderLastValid();
        }
        if (hop > 0) {
            const retryTightRect =
                outcome.tightNaturalRect ??
                (outcome.kind === 'rendered' ? outcome.sticker.tightNaturalRect : null);
            if (!shouldAcceptR6ExpandedHop(lastValidEffArea, outcome.stage3EffArea, retryTightRect, pageW, pageH)) {
                return renderLastValid();
            }
        }
        if (outcome.kind === 'rendered') {
            return outcome.sticker;
        }
        const curAspect =
            outcome.stage3Aspect ??
            (outcome.tightNaturalRect && outcome.tightNaturalRect.w > 0 && outcome.tightNaturalRect.h > 0
                ? Math.max(
                      outcome.tightNaturalRect.w / outcome.tightNaturalRect.h,
                      outcome.tightNaturalRect.h / outcome.tightNaturalRect.w,
                  )
                : 0);
        if (hop >= 1 && !canAttemptSecondR6Hop(curAspect)) {
            const fallback = await executePass(currentRoi, false);
            return !isStale() && fallback?.kind === 'rendered' ? fallback.sticker : null;
        }
        lastValidRoi = currentRoi;
        lastValidEffArea =
            typeof outcome.stage3EffArea === 'number' && Number.isFinite(outcome.stage3EffArea)
                ? outcome.stage3EffArea
                : lastValidEffArea;
        currentRoi = outcome.expandRoi;
        hop += 1;
    }

    if (isStale()) return null;
    const finalOutcome = await executePass(currentRoi, false);
    if (isStale()) return null;
    if (
        finalOutcome?.kind === 'rendered' &&
        (lastValidRoi === null ||
            shouldAcceptR6ExpandedHop(
                lastValidEffArea,
                finalOutcome.stage3EffArea,
                finalOutcome.tightNaturalRect ?? finalOutcome.sticker.tightNaturalRect,
                pageW,
                pageH,
            ))
    ) {
        return finalOutcome.sticker;
    }
    return renderLastValid();
}

/**
 * Returns true when `rect` exceeds Stage-2 oversized box thresholds
 * (`longSide > 0.72 * min(pageW, pageH)` or `area > 28%` of page area).
 */
export function isOversizedBubbleRect(
    rect: { w: number; h: number } | null | undefined,
    pageWidth: number,
    pageHeight: number,
): boolean {
    if (!rect || !(pageWidth > 0) || !(pageHeight > 0)) return false;
    if (!Number.isFinite(rect.w) || !Number.isFinite(rect.h)) return false;
    const pageMinSide = Math.min(pageWidth, pageHeight);
    const pageArea = pageWidth * pageHeight;
    return Math.max(rect.w, rect.h) > 0.72 * pageMinSide || rect.w * rect.h > 0.28 * pageArea;
}

/**
 * Returns true when `rect` swallows more than half a panel (`w > 0.62 * pageW && h > 0.42 * pageH`).
 */
export function isHalfPanelSwallowRect(
    rect: { w: number; h: number } | null | undefined,
    pageWidth: number,
    pageHeight: number,
): boolean {
    if (!rect || !(pageWidth > 0) || !(pageHeight > 0)) return false;
    if (!Number.isFinite(rect.w) || !Number.isFinite(rect.h)) return false;
    return (
        rect.w > pageWidth * R6_PANEL_SWALLOW_MAX_W_RATIO &&
        rect.h > pageHeight * R6_PANEL_SWALLOW_MAX_H_RATIO
    );
}

function isSameNaturalRoi(a: NaturalStickerRoi, b: NaturalStickerRoi): boolean {
    return (
        Math.abs(a.roiX - b.roiX) <= 2 &&
        Math.abs(a.roiY - b.roiY) <= 2 &&
        Math.abs(a.roiSpan - b.roiSpan) <= 4 &&
        normalizeModelGridSize(a.modelSize) === normalizeModelGridSize(b.modelSize)
    );
}

async function refineMultiLobeTapBubbleRectIfNeeded(params: {
    origBubbleRect: BubbleRect;
    origTapPoint: { x: number; y: number } | null;
    sourceImg: ReadableImageSource;
    sourceDims: { width: number; height: number };
    needsUninvert: boolean;
    forceTapCenteredRoi?: boolean;
    bubbleKind?: BubbleKind;
    wasmBytes: Uint8Array | null;
    isStale: () => boolean;
}): Promise<BubbleRect> {
    const {
        origBubbleRect,
        origTapPoint,
        sourceImg,
        sourceDims,
        needsUninvert,
        forceTapCenteredRoi,
        bubbleKind,
        wasmBytes,
        isStale,
    } = params;
    if (forceTapCenteredRoi || bubbleKind === 'local' || !origTapPoint) {
        return origBubbleRect;
    }
    const shouldRefine = shouldRefineOffCenterMultiLobeStage1TapBox({
        rect: origBubbleRect,
        pageWidth: sourceDims.width,
        pageHeight: sourceDims.height,
        tapX: origTapPoint.x,
        tapY: origTapPoint.y,
    });
    if (!shouldRefine) {
        return origBubbleRect;
    }
    if (wasmBytes && !mainThreadWasm) {
        await ensureMainThreadWasmFromBytes(wasmBytes);
        if (isStale()) return origBubbleRect;
    }
    if (!mainThreadWasm || isBubbleSessionCircuitBroken()) {
        return origBubbleRect;
    }
    const { sx, sy, sw, sh } = computeLocalRegionBounds(
        origTapPoint.x,
        origTapPoint.y,
        sourceDims.width,
        sourceDims.height,
        280,
        720,
        0.65,
    );
    const localRegion = readRegion(sourceImg, sx, sy, sw, sh, 768);
    if (!localRegion || isStale()) {
        return origBubbleRect;
    }
    if (needsUninvert) {
        uninvertRgbaInPlace(localRegion.rgba);
    }
    const localRefMetrics = computeReferencePageMetrics(
        sx,
        sy,
        sw,
        sh,
        localRegion.width,
        localRegion.height,
        sourceDims.width,
        sourceDims.height,
    );
    try {
        const seed = mainThreadWasm.detectLocalSeedRgba(
            localRegion.rgba,
            localRegion.width,
            localRegion.height,
            (origTapPoint.x - sx) * localRegion.scale,
            (origTapPoint.y - sy) * localRegion.scale,
            {
                allowFallback: false,
                scoreThreshold: 0.28,
                referencePageArea: localRefMetrics.referencePageArea,
                physicalEdgeMask: localRefMetrics.physicalEdgeMask,
            },
        );
        if (!seed || !(seed.score > LONG_PRESS_LOCAL_CANDIDATE_MIN_SCORE)) {
            return origBubbleRect;
        }
        const mappedSeedRect: BubbleRect = {
            x: sx + (seed.rect.x * sw) / Math.max(1, localRegion.width),
            y: sy + (seed.rect.y * sh) / Math.max(1, localRegion.height),
            w: (seed.rect.w * sw) / Math.max(1, localRegion.width),
            h: (seed.rect.h * sh) / Math.max(1, localRegion.height),
        };
        return selectRefinedStage1TapBox(origBubbleRect, mappedSeedRect, origTapPoint);
    } catch (error) {
        if (isWasmOomError(error)) {
            tripBubbleSessionCircuitBreaker('wasm-oom');
        }
        return origBubbleRect;
    }
}

/**
 * Extracts ROI + HD pixels from the unfiltered in-memory original image (zero network
 * page fetches; decoupled from baked `overrideSrc` filters per `Rev44-P1-2`) and delegates
 * the entire Stage-2/3/4 sticker pipeline to `BubbleDetectorWorker.ts` (`bubble_core.wasm`),
 * running up to `MAX_WALL_HIT_EXPANSION_HOPS = 2` R6 anchored wall-hit hops with safe
 * fallback to the previous valid hop and a unified tap-centered 384px neural rescue pass
 * when an oversized/offset CV box fails Stage-3 or triggers half-panel swallow.
 */
export async function renderNaturalStickerForImage(
    img: HTMLImageElement,
    options: NaturalStickerRequestOptions,
): Promise<NaturalStickerResult | null> {
    if (!canUseBubbleMagnifier()) return null;
    if (!img || !(img.naturalWidth > 0) || !(img.naturalHeight > 0) || !img.complete) return null;
    const epoch = cancelEpoch;
    const isStale = () => Boolean(options.signal?.aborted) || epoch !== cancelEpoch || !canUseBubbleMagnifier();
    if (isStale()) return null;

    const [{ sourceImg, isUnfilteredOverride }, modelBytes, wasmBytes] = await Promise.all([
        resolveUnfilteredImage(img),
        resolveModelBytesWithGrace(MODEL_GRACE_MS),
        resolveWasmBytesWithGrace(MODEL_GRACE_MS),
    ]);
    if (wasmBytes && !mainThreadWasm) {
        await ensureMainThreadWasmFromBytes(wasmBytes);
    }
    if (isStale()) return null;
    if (options.requireNeuralModel && !modelBytes) return null;

    const meta = getUnfilteredPageSource(img);
    const needsUninvert = Boolean(
        !isUnfilteredOverride &&
            meta?.hasBakedOverride &&
            (meta.hasInvert || img.dataset?.readerHasInvert === 'true'),
    );
    const modelPadColor = needsUninvert ? '#000000' : '#ffffff';
    const effectiveColorFilter =
        meta?.hasBakedOverride && !isUnfilteredOverride ? null : (options.colorFilter ?? null);

    const activeModelSize = modelBytes ? (getLoadedBubbleModelHeader()?.inputSize ?? MABM_INPUT_SIZE) : MABM_INPUT_SIZE;
    const sourceDims = getReadableSourceDims(sourceImg);
    const toOrigX = sourceDims.width / Math.max(1, img.naturalWidth);
    const toOrigY = sourceDims.height / Math.max(1, img.naturalHeight);
    const origBubbleRect = scaleRectBetweenSpaces(options.bubbleRect, toOrigX, toOrigY);
    const origTapPoint = options.tapPoint
        ? { x: options.tapPoint.x * toOrigX, y: options.tapPoint.y * toOrigY }
        : null;
    const effectiveBubbleRect = await refineMultiLobeTapBubbleRectIfNeeded({
        origBubbleRect,
        origTapPoint,
        sourceImg,
        sourceDims,
        needsUninvert,
        forceTapCenteredRoi: options.forceTapCenteredRoi,
        bubbleKind: options.bubbleKind,
        wasmBytes,
        isStale,
    });

    const tapRoi = origTapPoint
        ? computeTapCenteredLocalRoi(origTapPoint, sourceDims.width, sourceDims.height, activeModelSize)
        : null;
    const roi1 =
        options.forceTapCenteredRoi && tapRoi
            ? tapRoi
            : computeNaturalStickerRoi(
                  effectiveBubbleRect,
                  sourceDims.width,
                  sourceDims.height,
                  origTapPoint,
                  1.48,
                  activeModelSize,
              );
    const targetPixelScale =
        (options.targetPixelScale ?? 1) *
        Math.max(
            img.naturalWidth / Math.max(1, sourceDims.width),
            img.naturalHeight / Math.max(1, sourceDims.height),
        );
    const sourceToken = getBubbleDetectorSourceToken(img);

    const executePass = async (
        roi: NaturalStickerRoi,
        allowExpand: boolean,
    ): Promise<WorkerStickerOutcome | null> => {
        const gridSize = normalizeModelGridSize(roi.modelSize);
        const modelRgba = readSquareModelRoi(sourceImg, roi, gridSize, modelPadColor);
        const hdRegion = readHdStickerRegion(sourceImg, roi, targetPixelScale);
        if (!modelRgba || !hdRegion || isStale()) return null;

        const cacheKey = `${sourceToken}|${gridSize}|${roi.roiX},${roi.roiY},${roi.roiSpan}|${Math.round(roi.tapModelX)},${Math.round(roi.tapModelY)}|inv:${needsUninvert ? 1 : 0}`;
        try {
            return await runStickerOnWorker(
                {
                    cacheKey,
                    modelRgbaBuffer: modelRgba.buffer as ArrayBuffer,
                    hdRgbaBuffer: hdRegion.rgba.buffer as ArrayBuffer,
                    hdPixelWidth: hdRegion.width,
                    hdPixelHeight: hdRegion.height,
                    roi,
                    bubbleKind: options.bubbleKind,
                    colorFilter: effectiveColorFilter,
                    rgbaTint: options.rgbaTint,
                    shadowEnabled: options.shadowEnabled,
                    devicePixelRatio: options.devicePixelRatio,
                    allowExpand,
                    allowManualFallback: Boolean(options.allowManualFallback),
                    invertLuma: needsUninvert,
                    modelBytes,
                    wasmBytes,
                    wasmUrl: resolveSameOriginWasmUrl(),
                },
                { epoch, signal: options.signal, isStale },
            );
        } catch (error) {
            if (isSupersededError(error) || isStale()) return null;
            if (isWasmOomError(error)) {
                tripBubbleSessionCircuitBreaker('wasm-oom');
                return null;
            }
            if (error instanceof BubbleWorkerTimeoutError || error instanceof BubbleWasmLoadError) {
                return null;
            }
            await yieldToMainThread();
            if (isStale() || !mainThreadWasm) return null;
            // Worker crashed transiently: reuse single-source WASM on freshly re-read pixels (zero network).
            const fallbackModel = readSquareModelRoi(sourceImg, roi, MABM_INPUT_SIZE, modelPadColor);
            const fallbackHd = readHdStickerRegion(sourceImg, roi, targetPixelScale);
            if (!fallbackModel || !fallbackHd || isStale()) return null;
            const fallbackScale = MABM_INPUT_SIZE / gridSize;
            const fallbackRoi: NaturalStickerRoi =
                gridSize === MABM_INPUT_SIZE
                    ? { ...roi, modelSize: MABM_INPUT_SIZE }
                    : {
                          ...roi,
                          modelSize: MABM_INPUT_SIZE,
                          tapModelX: Math.max(0, Math.min(MABM_INPUT_SIZE - 1, roi.tapModelX * fallbackScale)),
                          tapModelY: Math.max(0, Math.min(MABM_INPUT_SIZE - 1, roi.tapModelY * fallbackScale)),
                          ...(typeof roi.rawTapModelX === 'number' && typeof roi.rawTapModelY === 'number'
                              ? {
                                    rawTapModelX: Math.max(
                                        0,
                                        Math.min(MABM_INPUT_SIZE - 1, roi.rawTapModelX * fallbackScale),
                                    ),
                                    rawTapModelY: Math.max(
                                        0,
                                        Math.min(MABM_INPUT_SIZE - 1, roi.rawTapModelY * fallbackScale),
                                    ),
                                }
                              : {}),
                      };
            try {
                const rendered = renderNaturalBubbleSticker(
                    {
                        modelRgba: fallbackModel,
                        hdRgba: fallbackHd.rgba,
                        hdPixelWidth: fallbackHd.width,
                        hdPixelHeight: fallbackHd.height,
                        roi: fallbackRoi,
                        bubbleKind: options.bubbleKind,
                        colorFilter: effectiveColorFilter,
                        rgbaTint: options.rgbaTint,
                        shadowEnabled: options.shadowEnabled,
                        allowExpand,
                        allowManualFallback: Boolean(options.allowManualFallback),
                        invertLuma: needsUninvert,
                    },
                    mainThreadWasm,
                );
                if (!rendered) return { kind: 'rejected' };
                if (rendered.expandRoi) {
                    return {
                        kind: 'expand',
                        expandRoi: rendered.expandRoi,
                        stage3EffArea: rendered.stage3EffArea,
                        stage3Aspect: rendered.stage3Aspect,
                        tightNaturalRect: rendered.tightNaturalRect,
                    };
                }
                return {
                    kind: 'rendered',
                    sticker: {
                        rgbaBuffer: rendered.rgbaBuffer,
                        width: rendered.width,
                        height: rendered.height,
                        tightWidth: rendered.tightWidth,
                        tightHeight: rendered.tightHeight,
                        padLeft: rendered.padLeft,
                        padTop: rendered.padTop,
                        padRight: rendered.padRight,
                        padBottom: rendered.padBottom,
                        tightNaturalRect: rendered.tightNaturalRect,
                        usedNeuralModel: rendered.usedNeuralModel,
                    },
                    stage3EffArea: rendered.stage3EffArea,
                    stage3Aspect: rendered.stage3Aspect,
                    tightNaturalRect: rendered.tightNaturalRect,
                };
            } catch (err) {
                if (isWasmOomError(err)) {
                    tripBubbleSessionCircuitBreaker('wasm-oom');
                }
                return null;
            }
        }
    };

    let sticker: NaturalStickerResult | null = null;
    if (options.forceTapCenteredRoi && tapRoi) {
        const direct = await executePass(tapRoi, false);
        if (
            !isStale() &&
            direct?.kind === 'rendered' &&
            (!options.requireNeuralModel || direct.sticker.usedNeuralModel) &&
            !isHalfPanelSwallowRect(direct.sticker.tightNaturalRect, sourceDims.width, sourceDims.height)
        ) {
            sticker = direct.sticker;
        }
    } else {
        sticker = await runR6StickerHopLoop(roi1, executePass, isStale, MAX_WALL_HIT_EXPANSION_HOPS, {
            width: sourceDims.width,
            height: sourceDims.height,
        });
        const oversizedHalfPanelSwallow = Boolean(
            sticker &&
                isOversizedBubbleRect(origBubbleRect, sourceDims.width, sourceDims.height) &&
                isHalfPanelSwallowRect(sticker.tightNaturalRect, sourceDims.width, sourceDims.height),
        );
        if (
            (!sticker || oversizedHalfPanelSwallow) &&
            !isStale() &&
            !options.allowManualFallback &&
            modelBytes !== null &&
            tapRoi !== null &&
            !isSameNaturalRoi(roi1, tapRoi)
        ) {
            const fallbackOutcome = await executePass(tapRoi, false);
            if (
                !isStale() &&
                fallbackOutcome?.kind === 'rendered' &&
                fallbackOutcome.sticker.usedNeuralModel &&
                !isHalfPanelSwallowRect(
                    fallbackOutcome.sticker.tightNaturalRect,
                    sourceDims.width,
                    sourceDims.height,
                )
            ) {
                sticker = fallbackOutcome.sticker;
            } else if (oversizedHalfPanelSwallow) {
                sticker = null;
            }
        } else if (oversizedHalfPanelSwallow) {
            sticker = null;
        }
    }
    if (!sticker || isStale()) return null;
    if (options.requireNeuralModel && !sticker.usedNeuralModel) return null;
    if (toOrigX === 1 && toOrigY === 1) {
        return sticker;
    }
    return {
        ...sticker,
        tightNaturalRect: scaleRectBetweenSpaces(sticker.tightNaturalRect, 1 / toOrigX, 1 / toOrigY),
    };
}

/**
 * Lightweight Stage-3-only verdict probe for C6 `180ms` prewarm & tap-centered neural checks:
 * reads ONLY the square model ROI (ZERO HD pixel copy) and runs Stage-2/3 neural inference +
 * mask validity & text ink density gating in `BubbleDetectorWorker` (`type: 'probeStage3'`,
 * skipping full HD Stage-4 Guided Filter cutout synthesis while still warming `probCache`).
 */
export async function probeStage3VerdictForImage(
    img: HTMLImageElement,
    options: Stage3VerdictRequestOptions,
): Promise<Stage3VerdictResult | null> {
    if (!canUseBubbleMagnifier()) return null;
    if (!img || !(img.naturalWidth > 0) || !(img.naturalHeight > 0) || !img.complete) return null;
    const epoch = cancelEpoch;
    const isStale = () => Boolean(options.signal?.aborted) || epoch !== cancelEpoch || !canUseBubbleMagnifier();
    if (isStale()) return null;

    const [{ sourceImg, isUnfilteredOverride }, modelBytes, wasmBytes] = await Promise.all([
        resolveUnfilteredImage(img),
        resolveModelBytesWithGrace(MODEL_GRACE_MS),
        resolveWasmBytesWithGrace(MODEL_GRACE_MS),
    ]);
    if (wasmBytes && !mainThreadWasm) {
        await ensureMainThreadWasmFromBytes(wasmBytes);
    }
    if (isStale()) return null;
    if (options.requireNeuralModel && !modelBytes) return null;

    const meta = getUnfilteredPageSource(img);
    const needsUninvert = Boolean(
        !isUnfilteredOverride &&
            meta?.hasBakedOverride &&
            (meta.hasInvert || img.dataset?.readerHasInvert === 'true'),
    );
    const modelPadColor = needsUninvert ? '#000000' : '#ffffff';

    const activeModelSize = modelBytes ? (getLoadedBubbleModelHeader()?.inputSize ?? MABM_INPUT_SIZE) : MABM_INPUT_SIZE;
    const sourceDims = getReadableSourceDims(sourceImg);
    const toOrigX = sourceDims.width / Math.max(1, img.naturalWidth);
    const toOrigY = sourceDims.height / Math.max(1, img.naturalHeight);
    const origBubbleRect = scaleRectBetweenSpaces(options.bubbleRect, toOrigX, toOrigY);
    const origTapPoint = options.tapPoint
        ? { x: options.tapPoint.x * toOrigX, y: options.tapPoint.y * toOrigY }
        : null;
    const effectiveBubbleRect = await refineMultiLobeTapBubbleRectIfNeeded({
        origBubbleRect,
        origTapPoint,
        sourceImg,
        sourceDims,
        needsUninvert,
        forceTapCenteredRoi: options.forceTapCenteredRoi,
        bubbleKind: options.bubbleKind,
        wasmBytes,
        isStale,
    });

    const tapRoi = origTapPoint
        ? computeTapCenteredLocalRoi(origTapPoint, sourceDims.width, sourceDims.height, activeModelSize)
        : null;
    const roi1 =
        options.forceTapCenteredRoi && tapRoi
            ? tapRoi
            : computeNaturalStickerRoi(
                  effectiveBubbleRect,
                  sourceDims.width,
                  sourceDims.height,
                  origTapPoint,
                  1.48,
                  activeModelSize,
              );
    const sourceToken = getBubbleDetectorSourceToken(img);

    const executeStage3Pass = async (roi: NaturalStickerRoi): Promise<WorkerStage3ProbeOutcome | null> => {
        const gridSize = normalizeModelGridSize(roi.modelSize);
        const modelRgba = readSquareModelRoi(sourceImg, roi, gridSize, modelPadColor);
        if (!modelRgba || isStale()) return null;

        const cacheKey = `${sourceToken}|${gridSize}|${roi.roiX},${roi.roiY},${roi.roiSpan}|${Math.round(roi.tapModelX)},${Math.round(roi.tapModelY)}|inv:${needsUninvert ? 1 : 0}`;
        try {
            return await runStage3ProbeOnWorker(
                {
                    cacheKey,
                    modelRgbaBuffer: modelRgba.buffer as ArrayBuffer,
                    roi,
                    bubbleKind: options.bubbleKind,
                    invertLuma: needsUninvert,
                    modelBytes,
                    wasmBytes,
                    wasmUrl: resolveSameOriginWasmUrl(),
                },
                { epoch, signal: options.signal, isStale },
            );
        } catch (error) {
            if (isSupersededError(error) || isStale()) return null;
            if (isWasmOomError(error)) {
                tripBubbleSessionCircuitBreaker('wasm-oom');
                return null;
            }
            if (error instanceof BubbleWorkerTimeoutError || error instanceof BubbleWasmLoadError) {
                return null;
            }
            await yieldToMainThread();
            if (isStale() || !mainThreadWasm) return null;
            const fallbackModel = readSquareModelRoi(sourceImg, roi, MABM_INPUT_SIZE, modelPadColor);
            if (!fallbackModel || isStale()) return null;
            const fallbackScale = MABM_INPUT_SIZE / gridSize;
            const fallbackRoi: NaturalStickerRoi =
                gridSize === MABM_INPUT_SIZE
                    ? { ...roi, modelSize: MABM_INPUT_SIZE }
                    : {
                          ...roi,
                          modelSize: MABM_INPUT_SIZE,
                          tapModelX: Math.max(0, Math.min(MABM_INPUT_SIZE - 1, roi.tapModelX * fallbackScale)),
                          tapModelY: Math.max(0, Math.min(MABM_INPUT_SIZE - 1, roi.tapModelY * fallbackScale)),
                          ...(typeof roi.rawTapModelX === 'number' && typeof roi.rawTapModelY === 'number'
                              ? {
                                    rawTapModelX: Math.max(
                                        0,
                                        Math.min(MABM_INPUT_SIZE - 1, roi.rawTapModelX * fallbackScale),
                                    ),
                                    rawTapModelY: Math.max(
                                        0,
                                        Math.min(MABM_INPUT_SIZE - 1, roi.rawTapModelY * fallbackScale),
                                    ),
                                }
                              : {}),
                      };
            try {
                const probed = renderNaturalBubbleSticker(
                    {
                        modelRgba: fallbackModel,
                        roi: fallbackRoi,
                        bubbleKind: options.bubbleKind,
                        allowExpand: false,
                        allowManualFallback: false,
                        invertLuma: needsUninvert,
                        stage3Only: true,
                    },
                    mainThreadWasm,
                );
                if (!probed) return { kind: 'rejected' };
                return {
                    kind: 'valid',
                    tightNaturalRect: probed.tightNaturalRect,
                    usedNeuralModel: probed.usedNeuralModel,
                    stage3EffArea: probed.stage3EffArea,
                    stage3Aspect: probed.stage3Aspect,
                };
            } catch (err) {
                if (isWasmOomError(err)) {
                    tripBubbleSessionCircuitBreaker('wasm-oom');
                }
                return null;
            }
        }
    };

    let result: Stage3VerdictResult | null = null;
    if (options.forceTapCenteredRoi && tapRoi) {
        const direct = await executeStage3Pass(tapRoi);
        if (
            !isStale() &&
            direct?.kind === 'valid' &&
            (!options.requireNeuralModel || direct.usedNeuralModel) &&
            !isHalfPanelSwallowRect(direct.tightNaturalRect, sourceDims.width, sourceDims.height)
        ) {
            result = {
                tightNaturalRect: direct.tightNaturalRect,
                usedNeuralModel: direct.usedNeuralModel,
            };
        }
    } else {
        const primary = await executeStage3Pass(roi1);
        if (isStale()) return null;
        if (primary?.kind === 'valid') {
            result = {
                tightNaturalRect: primary.tightNaturalRect,
                usedNeuralModel: primary.usedNeuralModel,
            };
        }
        const oversizedHalfPanelSwallow = Boolean(
            result &&
                isOversizedBubbleRect(origBubbleRect, sourceDims.width, sourceDims.height) &&
                isHalfPanelSwallowRect(result.tightNaturalRect, sourceDims.width, sourceDims.height),
        );
        if (
            ((!result && !options.singlePassOnly) || oversizedHalfPanelSwallow) &&
            !isStale() &&
            modelBytes !== null &&
            tapRoi !== null &&
            !isSameNaturalRoi(roi1, tapRoi)
        ) {
            const fallbackOutcome = await executeStage3Pass(tapRoi);
            if (
                !isStale() &&
                fallbackOutcome?.kind === 'valid' &&
                fallbackOutcome.usedNeuralModel &&
                !isHalfPanelSwallowRect(fallbackOutcome.tightNaturalRect, sourceDims.width, sourceDims.height)
            ) {
                result = {
                    tightNaturalRect: fallbackOutcome.tightNaturalRect,
                    usedNeuralModel: fallbackOutcome.usedNeuralModel,
                };
            } else if (oversizedHalfPanelSwallow) {
                result = null;
            }
        } else if (oversizedHalfPanelSwallow) {
            result = null;
        }
    }
    if (!result || isStale()) return null;
    if (options.requireNeuralModel && !result.usedNeuralModel) return null;
    if (toOrigX === 1 && toOrigY === 1) {
        return result;
    }
    return {
        ...result,
        tightNaturalRect: scaleRectBetweenSpaces(result.tightNaturalRect, 1 / toOrigX, 1 / toOrigY),
    };
}

/**
 * Unified 384px tap-centered neural fallback probe when full-page/local CV misses on
 * long-press or cold-WASM handoff: executes ONE bounded tap-centered Stage-3-only
 * MicroUNet pass (`requireNeuralModel: true`, zero Stage-4 HD cutout, zero classic fallback)
 * and returns a tight candidate only when Stage-3 neural gating approves it.
 */
export async function probeTapCenteredNeuralBubble(
    img: HTMLImageElement,
    clientX: number,
    clientY: number,
    options?: { signal?: AbortSignal },
): Promise<BubbleCandidate | null> {
    if (!canUseBubbleMagnifier()) return null;
    if (!img || !(img.naturalWidth > 0) || !(img.naturalHeight > 0) || !img.complete) return null;
    if (options?.signal?.aborted) return null;
    const point = clientToNatural(img, clientX, clientY);
    if (!point) return null;
    const modelBytes = await resolveModelBytesWithGrace(MODEL_GRACE_MS);
    if (!modelBytes || options?.signal?.aborted || !canUseBubbleMagnifier()) return null;
    const activeModelSize = getLoadedBubbleModelHeader()?.inputSize ?? MABM_INPUT_SIZE;
    const tapRoi = computeTapCenteredLocalRoi(point, img.naturalWidth, img.naturalHeight, activeModelSize);
    if (!tapRoi) return null;
    const syntheticRect = clampBubbleRect(
        {
            x: point.x - tapRoi.roiSpan * 0.25,
            y: point.y - tapRoi.roiSpan * 0.25,
            w: tapRoi.roiSpan * 0.5,
            h: tapRoi.roiSpan * 0.5,
        },
        img.naturalWidth,
        img.naturalHeight,
    );
    if (!syntheticRect) return null;
    const stage3Result = await probeStage3VerdictForImage(img, {
        bubbleRect: syntheticRect,
        tapPoint: point,
        bubbleKind: 'local',
        forceTapCenteredRoi: true,
        requireNeuralModel: true,
        signal: options?.signal,
    });
    if (!stage3Result || !stage3Result.usedNeuralModel || options?.signal?.aborted) return null;
    const clamped = clampBubbleRect(stage3Result.tightNaturalRect, img.naturalWidth, img.naturalHeight);
    if (!clamped) return null;
    return {
        rect: clamped,
        score: 0.5,
        kind: 'local',
        textDensity: 0,
    };
}

export type Stage3PrewarmVerdict = 'valid' | 'vetoed';

export const STAGE3_PREWARM_DELAY_MS = 180;
export const STAGE3_PREWARM_MOVE_TOLERANCE_PX = 8;
export const STAGE3_PREWARM_VERDICT_TTL_MS = 2500;

export interface Stage3PrewarmEligibility {
    magnifierMode?: string;
    enabled: boolean;
    overlayVisible: boolean;
    hasBlockingModal: boolean;
    hasOpenPopup: boolean;
    freeLoupeActive?: boolean;
    visualViewportScale?: number;
    touchCount?: number;
}

interface Stage3PrewarmVerdictEntry {
    key: string;
    verdict: Stage3PrewarmVerdict;
    timestampMs: number;
}

let stage3PrewarmVerdictEntry: Stage3PrewarmVerdictEntry | null = null;

export function buildStage3PrewarmVerdictKey(
    pageToken: string,
    natX: number,
    natY: number,
): string {
    if (!pageToken || !Number.isFinite(natX) || !Number.isFinite(natY)) return '';
    return `${pageToken}|${Math.round(natX / 8)},${Math.round(natY / 8)}`;
}

export function setStage3PrewarmVerdict(
    pageToken: string,
    natX: number,
    natY: number,
    verdict: Stage3PrewarmVerdict,
    nowMs: number = Date.now(),
): void {
    const key = buildStage3PrewarmVerdictKey(pageToken, natX, natY);
    if (!key || !Number.isFinite(nowMs)) return;
    stage3PrewarmVerdictEntry = { key, verdict, timestampMs: nowMs };
}

export function getStage3PrewarmVerdict(
    pageToken: string,
    natX: number,
    natY: number,
    nowMs: number = Date.now(),
    ttlMs: number = STAGE3_PREWARM_VERDICT_TTL_MS,
): Stage3PrewarmVerdict | null {
    const entry = stage3PrewarmVerdictEntry;
    if (!entry) return null;
    if (!Number.isFinite(nowMs) || nowMs < entry.timestampMs || nowMs - entry.timestampMs > ttlMs) {
        stage3PrewarmVerdictEntry = null;
        return null;
    }
    const key = buildStage3PrewarmVerdictKey(pageToken, natX, natY);
    if (!key || entry.key !== key) return null;
    return entry.verdict;
}

export function clearStage3PrewarmVerdict(): void {
    stage3PrewarmVerdictEntry = null;
}

/**
 * Pure C6 prewarm gate: guarantees 0 prewarm/Worker activation when
 * `magnifierMode !== 'bubble'`, disabled, overlay/modal/popup/loupe active,
 * zoomed, or multi-touch.
 */
export function shouldStartStage3Prewarm(state: Stage3PrewarmEligibility): boolean {
    if (state.magnifierMode !== undefined && state.magnifierMode !== 'bubble') return false;
    if (!state.enabled) return false;
    if (state.overlayVisible || state.hasBlockingModal || state.hasOpenPopup) return false;
    if (state.freeLoupeActive === true) return false;
    if (state.visualViewportScale !== undefined && state.visualViewportScale > 1.01) return false;
    if (state.touchCount !== undefined && state.touchCount !== 1) return false;
    return true;
}

/**
 * Pure C6 synchronous contextmenu pass-through check: when Stage-3 already
 * vetoed the point and no popup is open, let the native browser menu pass through.
 */
export function shouldAllowContextMenuPassThroughFromVerdict(
    verdict: Stage3PrewarmVerdict | null,
    isPopupOpen: boolean,
): boolean {
    return !isPopupOpen && verdict === 'vetoed';
}

export interface Stage3PrewarmOptions {
    readingDirection?: BubbleReadingDirection;
    displayStyle?: BubbleDisplayStyle;
    signal?: AbortSignal;
    shouldAbort?: () => boolean;
}

/**
 * C6 silent stationary touch prewarm (`180ms`): runs Stage-1 + Stage-3-only Worker
 * verification (`probeStage3VerdictForImage`, zero HD Stage-4 cutout synthesis) at
 * `(clientX, clientY)` with `AbortSignal` cancellation and zero UI side effects,
 * populating the short-lived single-entry verdict cache (`'valid' | 'vetoed'`) so
 * subsequent `contextmenu` / `520ms` long-press can pass native menus through
 * synchronously when Stage-3 vetoes a false Stage-1 box.
 *
 * Strictly inactive (0 Worker / 0 WASM) whenever `!isBubbleMagnifierEnabled()`
 * (i.e. `'off'` or `'loupe'` modes) or hardware/circuit-breaker is unavailable.
 */
export async function prewarmStage3VerdictForImage(
    img: HTMLImageElement,
    clientX: number,
    clientY: number,
    options?: Stage3PrewarmOptions,
): Promise<Stage3PrewarmVerdict | null> {
    if (!isBubbleMagnifierEnabled() || !canUseBubbleMagnifier()) return null;
    if (!img || !(img.naturalWidth > 0) || !(img.naturalHeight > 0) || !img.complete) return null;
    if (img.isConnected === false) return null;
    if (options?.signal?.aborted) return null;
    const point = clientToNatural(img, clientX, clientY);
    if (!point) return null;

    const startToken = getBubbleDetectorSourceToken(img);
    const existing = getStage3PrewarmVerdict(startToken, point.x, point.y);
    if (existing) return existing;

    const epoch = cancelEpoch;
    const isPageStillValid = () =>
        epoch === cancelEpoch &&
        isBubbleMagnifierEnabled() &&
        canUseBubbleMagnifier() &&
        img.isConnected !== false &&
        getBubbleDetectorSourceToken(img) === startToken;
    const isAborted = () => Boolean(options?.signal?.aborted) || Boolean(options?.shouldAbort?.()) || !isPageStillValid();
    if (isAborted()) return null;

    const readingDirection = options?.readingDirection ?? 'rtl';
    const displayStyle = options?.displayStyle ?? 'natural_sticker';

    let candidate = probeLocalBubbleCandidateSync(img, clientX, clientY, readingDirection, { displayStyle });
    if (!candidate && !isMainThreadWasmReady()) {
        const asyncCand = await detectLocalForImage(img, clientX, clientY, {
            priority: 'high',
            readingDirection,
            allowFallback: false,
            signal: options?.signal,
        });
        if (isAborted()) return null;
        if (asyncCand && Number.isFinite(asyncCand.score) && asyncCand.score > LONG_PRESS_LOCAL_CANDIDATE_MIN_SCORE) {
            candidate = asyncCand;
        }
    }
    if (isAborted()) return null;

    if (candidate) {
        if (displayStyle === 'classic_card') {
            setStage3PrewarmVerdict(startToken, point.x, point.y, 'valid');
            return 'valid';
        }
        const stage3Verdict = await probeStage3VerdictForImage(img, {
            bubbleRect: candidate.rect,
            tapPoint: point,
            bubbleKind: candidate.kind,
            singlePassOnly: true,
            signal: options?.signal,
        });
        if (isAborted()) return null;
        const verdict: Stage3PrewarmVerdict = stage3Verdict ? 'valid' : 'vetoed';
        setStage3PrewarmVerdict(startToken, point.x, point.y, verdict);
        return verdict;
    }

    if (displayStyle === 'natural_sticker') {
        const neuralCandidate = await probeTapCenteredNeuralBubble(img, clientX, clientY, {
            signal: options?.signal,
        });
        if (isAborted()) return null;
        const verdict: Stage3PrewarmVerdict = neuralCandidate ? 'valid' : 'vetoed';
        setStage3PrewarmVerdict(startToken, point.x, point.y, verdict);
        return verdict;
    }

    setStage3PrewarmVerdict(startToken, point.x, point.y, 'vetoed');
    return 'vetoed';
}
