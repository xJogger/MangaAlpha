/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import { dedupeBubbles, detectBubbles, detectLocalSeed, sortBubbles } from './BubbleDetectorCore.ts';
import type {
    BubbleCandidate,
    BubbleDetector,
    BubbleDetectorOptions,
    BubbleDetectorProvider,
    BubbleKind,
    BubbleReadingDirection,
    BubbleRect,
} from './BubbleDetectorTypes.ts';
import { BUBBLE_DETECTOR_VERSION } from './BubbleDetectorTypes.ts';
import { clampBubbleRect, clientToNatural, findBubbleAt } from './BubbleGeometry.ts';
import { MABM_INPUT_SIZE } from './BubbleMicroUnetCore.ts';
import {
    getLoadedBubbleModelBytes,
    loadBubbleModelAsset,
    preloadBubbleModelAsset,
} from './BubbleModelAssetLoader.ts';
import {
    computeNaturalStickerRoi,
    renderNaturalBubbleSticker,
    type NaturalStickerRoi,
    type StickerRgbaTint,
} from './NaturalBubbleStickerEngine.ts';
import type { ReaderCustomFilterLike } from './ReaderFilterTypes.ts';

export { preloadBubbleModelAsset };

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

interface UnfilteredDecodeEntry {
    img: HTMLImageElement | null;
    promise: Promise<HTMLImageElement | null>;
}

const unfilteredDecodeCache = new Map<string, UnfilteredDecodeEntry>();

let bubbleMagnifierEnabledState = false;
const bubbleEnabledListeners = new Set<(enabled: boolean) => void>();

/**
 * Current runtime bubble-magnifier enabled state (`bubbleSettings.enabled`),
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
    const next = Boolean(enabled);
    if (next === bubbleMagnifierEnabledState) return;
    bubbleMagnifierEnabledState = next;
    if (!next) {
        unfilteredDecodeCache.clear();
    }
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
    shadowBlurRadius?: number;
    shadowOffsetY?: number;
    shadowOpacity?: number;
    devicePixelRatio?: number;
    allowExpand?: boolean;
    allowManualFallback?: boolean;
    modelBytes: Uint8Array | null;
}

type WorkerStickerOutcome =
    | { kind: 'rendered'; sticker: NaturalStickerResult }
    | { kind: 'expand'; expandRoi: NaturalStickerRoi }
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

type WorkerTask = WorkerDetectTask | WorkerStickerTask;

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
const STICKER_WORKER_TIMEOUT_MS = 8000;
const MODEL_GRACE_MS = 250;
const MAX_STICKER_HD_LONG_SIDE = 1280;
const MAX_STICKER_HD_PIXELS = 2_000_000;
const MAX_CACHE_ENTRIES_PER_IMAGE = 1;

let cache = new WeakMap<HTMLImageElement, CacheEntry>();
let imageGenerations = new WeakMap<HTMLImageElement, number>();
let inFlightDetections = new WeakMap<HTMLImageElement, InFlightImageDetection>();
let cancelEpoch = 0;
let worker: Worker | null = null;
let workerModelSynced = false;
let workerSequence = 0;
let activeWorkerTask: WorkerTask | null = null;
const workerQueue: WorkerTask[] = [];

const BUILTIN_DETECTOR_ID = 'classic-cv';

/**
 * Built-in detector. `detectForImage` keeps the worker path for this id so
 * the page never blocks; the object itself is only used for identity/version
 * and as the synchronous main-thread fallback.
 */
const builtinDetector: BubbleDetector = {
    id: BUILTIN_DETECTOR_ID,
    version: BUBBLE_DETECTOR_VERSION,
    detect(input, options) {
        return detectBubbles(input, options);
    },
};

const customProviders: BubbleDetectorProvider[] = [];

/**
 * Registers a pluggable detector provider. The most recently registered
 * provider whose `getDetector()` returns a detector becomes active; removing
 * it restores the previous provider or the built-in `'classic-cv'`.
 */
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
        // Very long strips must stay bounded: recompute the band height so 64
        // bands (with the configured overlap) can cover the whole page, then
        // widen the step if rounding still leaves one band too many.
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
    if (typeof Worker === 'undefined') return null;
    try {
        return new Worker(new URL('./BubbleDetectorWorker.ts', import.meta.url), { type: 'module' });
    } catch {
        return null;
    }
}

function ensureWorker(): Worker | null {
    if (!worker) {
        worker = createDetectionWorker();
        workerModelSynced = false;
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
    workerModelSynced = false;
}

function settleWorkerTask(
    task: WorkerTask,
    ok: boolean,
    payload: BubbleCandidate[] | WorkerStickerOutcome | Error,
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
            task.resolve(payload as WorkerStickerOutcome);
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
        const timeoutMs = task.kind === 'sticker' ? STICKER_WORKER_TIMEOUT_MS : WORKER_TIMEOUT_MS;
        task.timer = setTimeout(() => {
            if (activeWorkerTask?.id !== task.id) return;
            activeWorkerTask = null;
            terminateWorker();
            settleWorkerTask(task, false, new Error('Bubble detection timed out'));
            pumpWorkerQueue();
        }, timeoutMs);
        activeWorkerTask = task;
        currentWorker.onmessage = (
            event: MessageEvent<{
                id: number;
                bubbles?: BubbleCandidate[];
                sticker?: NaturalStickerResult;
                expandRoi?: NaturalStickerRoi;
                rejected?: boolean;
                error?: string;
            }>,
        ) => {
            if (activeWorkerTask?.id !== task.id) return;
            const message = event.data;
            if (!message || message.id !== task.id) return;
            activeWorkerTask = null;
            if (task.isStale()) {
                settleWorkerTask(task, false, new BubbleSupersededError('Bubble detection superseded'));
            } else if (message.error) {
                settleWorkerTask(task, false, new Error(message.error));
            } else if (task.kind === 'sticker') {
                if (message.rejected === true) {
                    settleWorkerTask(task, true, { kind: 'rejected' });
                } else if (message.expandRoi) {
                    settleWorkerTask(task, true, { kind: 'expand', expandRoi: message.expandRoi });
                } else if (message.sticker && message.sticker.rgbaBuffer instanceof ArrayBuffer) {
                    settleWorkerTask(task, true, { kind: 'rendered', sticker: message.sticker });
                } else {
                    settleWorkerTask(task, false, new Error('Missing sticker output from worker'));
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
                if (task.request.modelBytes && !workerModelSynced) {
                    const modelCopy = task.request.modelBytes.slice().buffer;
                    currentWorker.postMessage({ type: 'initModel', modelBuffer: modelCopy }, [modelCopy]);
                    workerModelSynced = true;
                }
                const { modelBytes: _unusedModelBytes, ...stickerPayload } = task.request;
                currentWorker.postMessage(
                    {
                        type: 'renderSticker',
                        id: task.id,
                        ...stickerPayload,
                    },
                    [stickerPayload.modelRgbaBuffer, stickerPayload.hdRgbaBuffer],
                );
            } else {
                currentWorker.postMessage({ ...task.request, id: task.id }, [task.request.rgbaBuffer]);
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
    if (typeof Worker === 'undefined') {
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
    if (typeof Worker === 'undefined') {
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

export interface ReferencePageMetrics {
    referencePageArea: number;
    physicalEdgeMask: number;
}

/**
 * Computes webtoon-safe capped full-page reference area (in work-canvas pixel coordinates)
 * and 4-bit physical page edge mask (`1=left, 2=right, 4=top, 8=bottom`) for any ROI/band,
 * aligned 1:1 with Android C++17 Stage-1 gating.
 */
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
    canvas.width = width;
    canvas.height = height;
    const context = canvas.getContext('2d', { alpha: false, willReadFrequently: true });
    if (!context) {
        canvas.width = 0;
        canvas.height = 0;
        return null;
    }
    try {
        context.fillStyle = '#ffffff';
        context.fillRect(0, 0, width, height);
        context.imageSmoothingEnabled = true;
        context.imageSmoothingQuality = 'high';
        context.drawImage(img, sx, sy, sw, sh, 0, 0, width, height);
        const imageData = context.getImageData(0, 0, width, height);
        return { width, height, rgba: imageData.data, scale };
    } catch {
        // A tainted canvas cannot be read without fetching the page again,
        // which this feature intentionally never does.
        return null;
    } finally {
        canvas.width = 0;
        canvas.height = 0;
    }
}

function detectInMainThread(region: RgbaRegion, options: BubbleDetectorOptions): BubbleCandidate[] {
    return detectBubbles({ width: region.width, height: region.height, rgba: region.rgba }, options);
}

async function detectBand(
    img: ReadableImageSource,
    band: BubbleBand,
    maxLongSide: number,
    options: BubbleDetectionRequestOptions,
    meta: WorkerTaskMeta,
    getPriority: () => BubbleDetectionPriority,
): Promise<BubbleCandidate[]> {
    if (meta.isStale()) return [];
    const region = readRegion(img, band.sx, band.sy, band.sw, band.sh, maxLongSide);
    if (!region) return [];
    if (meta.isStale()) return [];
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
        if (isSupersededError(error) || meta.isStale()) return [];
        await yieldToMainThread();
        if (meta.isStale()) return [];
        // `runOnWorker` transfers the RGBA buffer to the worker, which detaches
        // `region.rgba` (byteLength 0). Re-read the same band from the already
        // decoded <img> so the fallback sees real pixels; this never issues a
        // second HTTP request.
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
            referencePageArea: options.referencePageArea ?? fallbackMetrics.referencePageArea,
            physicalEdgeMask: options.physicalEdgeMask ?? fallbackMetrics.physicalEdgeMask,
        });
        const bubbles = detectInMainThread(fallback, fallbackOptions);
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
    if (!region) return [];
    if (isStale()) return [];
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

async function runFullPageDetection(
    img: HTMLImageElement,
    token: string,
    options: BubbleDetectionRequestOptions,
    entry: InFlightImageDetection,
): Promise<BubbleCandidate[]> {
    const { epoch, imgGeneration } = entry;
    const isStale = () =>
        entry.aborted ||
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
    const sourceImg = needsAsyncUnfiltered
        ? (await resolveUnfilteredImage(img)).sourceImg
        : (syncDecoded ?? img);
    if (isStale()) return [];
    const sourceDims = getReadableSourceDims(sourceImg);
    const dispScaleX = img.naturalWidth / Math.max(1, sourceDims.width);
    const dispScaleY = img.naturalHeight / Math.max(1, sourceDims.height);
    const longSide = options.longSide ?? defaultLongSide();
    const detector = getActiveBubbleDetector();
    const merged: BubbleCandidate[] = [];
    if (detector.id !== BUILTIN_DETECTOR_ID) {
        // External providers own their own pipeline; keep per-image generation
        // and abort checks so a superseded request cannot poison the cache.
        try {
            merged.push(...(await detectWithCustomDetector(sourceImg, detector, options, longSide, isStale)));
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
                options,
                taskMeta,
                () => entry.priority,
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
        if (MAX_CACHE_ENTRIES_PER_IMAGE < 1) cache.delete(img);
    }
    return result;
}

export function detectForImage(
    img: HTMLImageElement,
    options: BubbleDetectionRequestOptions = {},
): Promise<BubbleCandidate[]> {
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

/**
 * Pure geometry helper for the local bubble search window. The window size is
 * clamped first and the origin is then pulled inside the image bounds, so a
 * click near an edge never shrinks the crop. Shrinking matters because the
 * detector's max stroke budget scales with the region width: on a 480px-wide
 * long strip a right-edge click used to produce a ~342px crop, which made
 * `0.08 * width` too small and dropped legitimate text strokes.
 */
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
    if (!img || !(img.naturalWidth > 0) || !(img.naturalHeight > 0) || !img.complete) return null;
    const epoch = cancelEpoch;
    const isStale = () => Boolean(options.signal?.aborted) || epoch !== cancelEpoch;
    if (isStale()) return null;
    const dispPoint = clientToNatural(img, clientX, clientY);
    if (!dispPoint) return null;
    const { sourceImg } = await resolveUnfilteredImage(img);
    if (isStale()) return null;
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
                seed: { x: localX, y: localY, workScale: region.scale, allowFallback },
            },
            options.priority ?? 'high',
            { epoch, signal: options.signal, isStale },
        );
        if (isStale()) return null;
        bubble = results[0] ?? null;
    } catch (error) {
        if (isSupersededError(error) || isStale()) return null;
        await yieldToMainThread();
        if (isStale()) return null;
        // The worker transfer detached `region.rgba`; re-read the same crop
        // from the decoded image (no extra HTTP request) before falling back.
        const fallback = readRegion(sourceImg, sx, sy, sw, sh, 768);
        if (!fallback || isStale()) return null;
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
        const fallbackOptions = toWorkerDetectorOptions(options, {
            scoreThreshold: Math.min(0.28, options.scoreThreshold ?? 0.28),
            allowSilent: options.allowSilent === true,
            maxCandidates: 8,
            referencePageArea: options.referencePageArea ?? fallbackMetrics.referencePageArea,
            physicalEdgeMask: options.physicalEdgeMask ?? fallbackMetrics.physicalEdgeMask,
        });
        bubble = detectLocalSeed(
            { width: fallback.width, height: fallback.height, rgba: fallback.rgba },
            (origPoint.x - sx) * fallback.scale,
            (origPoint.y - sy) * fallback.scale,
            { ...fallbackOptions, workScale: fallback.scale, allowFallback },
        );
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

/**
 * Synchronous local hit test used by the click predicate. It only reads a
 * small region around the click so the page can either open the popup or let
 * the existing tap-zone logic run without waiting for a worker round trip.
 */
export function detectClickCandidateSync(
    img: HTMLImageElement,
    clientX: number,
    clientY: number,
    readingDirection: BubbleReadingDirection = 'rtl',
): { bubbles: BubbleCandidate[]; index: number } | null {
    if (!img || !(img.naturalWidth > 0) || !(img.naturalHeight > 0) || !img.complete) return null;
    const point = clientToNatural(img, clientX, clientY);
    if (!point) return null;
    const cached = getCachedBubbles(img);
    if (cached) {
        const hit = findBubbleAt(cached, point.x, point.y, 24);
        if (hit) {
            return { bubbles: cached, index: cached.indexOf(hit) };
        }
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
    const region = readRegion(sourceImg, sx, sy, sw, sh, 960);
    if (!region) return null;
    if (
        !decodedUnfiltered &&
        meta?.hasBakedOverride &&
        (meta.hasInvert || img.dataset?.readerHasInvert === 'true')
    ) {
        // First-click race before offscreen blob decode settles: un-invert local crop in memory.
        const pixels = region.rgba;
        for (let p = 0; p < pixels.length; p += 4) {
            pixels[p] = 255 - pixels[p];
            pixels[p + 1] = 255 - pixels[p + 1];
            pixels[p + 2] = 255 - pixels[p + 2];
        }
    }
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
    const bubbles = detectBubbles(
        { width: region.width, height: region.height, rgba: region.rgba },
        {
            scoreThreshold: 0.36,
            allowSilent: false,
            readingDirection,
            maxCandidates: 32,
            referencePageArea: refMetrics.referencePageArea,
            physicalEdgeMask: refMetrics.physicalEdgeMask,
        },
    );
    const scaleX = (sw / region.width) / toOrigX;
    const scaleY = (sh / region.height) / toOrigY;
    const origOffsetX = sx / toOrigX;
    const origOffsetY = sy / toOrigY;
    const mapped = bubbles.map((bubble) => ({
        ...bubble,
        rect: {
            x: origOffsetX + bubble.rect.x * scaleX,
            y: origOffsetY + bubble.rect.y * scaleY,
            w: bubble.rect.w * scaleX,
            h: bubble.rect.h * scaleY,
        },
    }));
    const hit = findBubbleAt(mapped, point.x, point.y, 24);
    if (!hit) return null;
    return { bubbles: mapped, index: mapped.indexOf(hit) };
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
    // ReadingDirection.RTL === 1 in the upstream enum; keep this helper free
    // of a hard import so host services stay testable in isolation.
    return value === 1 ? 'rtl' : 'ltr';
}

function readSquareModelRoi(img: ReadableImageSource, roi: NaturalStickerRoi): Uint8ClampedArray | null {
    if (typeof document === 'undefined') return null;
    const size = MABM_INPUT_SIZE;
    const canvas = document.createElement('canvas');
    canvas.width = size;
    canvas.height = size;
    const context = canvas.getContext('2d', { alpha: false, willReadFrequently: true });
    if (!context) {
        canvas.width = 0;
        canvas.height = 0;
        return null;
    }
    try {
        // Fill out-of-page margins white (exact match to BubbleMicroUNet training framing).
        context.fillStyle = '#ffffff';
        context.fillRect(0, 0, size, size);
        context.imageSmoothingEnabled = true;
        context.imageSmoothingQuality = 'high';
        const dstX = ((roi.hdX - roi.roiX) / roi.roiSpan) * size;
        const dstY = ((roi.hdY - roi.roiY) / roi.roiSpan) * size;
        const dstW = (roi.hdW / roi.roiSpan) * size;
        const dstH = (roi.hdH / roi.roiSpan) * size;
        context.drawImage(img, roi.hdX, roi.hdY, roi.hdW, roi.hdH, dstX, dstY, dstW, dstH);
        return context.getImageData(0, 0, size, size).data;
    } catch {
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
    canvas.width = width;
    canvas.height = height;
    const context = canvas.getContext('2d', { alpha: false, willReadFrequently: true });
    if (!context) {
        canvas.width = 0;
        canvas.height = 0;
        return null;
    }
    try {
        context.fillStyle = '#ffffff';
        context.fillRect(0, 0, width, height);
        context.imageSmoothingEnabled = true;
        context.imageSmoothingQuality = 'high';
        context.drawImage(img, roi.hdX, roi.hdY, roi.hdW, roi.hdH, 0, 0, width, height);
        return { width, height, rgba: context.getImageData(0, 0, width, height).data };
    } catch {
        return null;
    } finally {
        canvas.width = 0;
        canvas.height = 0;
    }
}

async function resolveModelBytesWithGrace(graceMs: number): Promise<Uint8Array | null> {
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
 * Extracts ROI + HD pixels from the unfiltered in-memory original image (zero
 * network page fetches; decoupled from baked `overrideSrc` filters per `Rev44-P1-2`)
 * and delegates the entire v2.2 sticker pipeline (BubbleMicroUNet v2.2 -> Stage-2
 * single 1.46x/1.65x inner-wall auto-expand -> Stage-3 black-line neck cut + internal
 * bold-text exemption + 6-metric/R5 spiky-burst gate -> Stage-4 BT.709 Fast Guided Filter
 * + white-core dark-spike shaving + AA-preserving hole closing -> foreground-only color
 * filter + RGBA tint + independent 3-pass O(1) box-blur shadow) to `BubbleDetectorWorker.ts`.
 *
 * Returns `null` when Stage-3 rejects a non-bubble click (never falls back to
 * rectangular card).
 */
export async function renderNaturalStickerForImage(
    img: HTMLImageElement,
    options: NaturalStickerRequestOptions,
): Promise<NaturalStickerResult | null> {
    if (!img || !(img.naturalWidth > 0) || !(img.naturalHeight > 0) || !img.complete) return null;
    const epoch = cancelEpoch;
    const isStale = () => Boolean(options.signal?.aborted) || epoch !== cancelEpoch;
    if (isStale()) return null;

    const [{ sourceImg, isUnfilteredOverride }, modelBytes] = await Promise.all([
        resolveUnfilteredImage(img),
        resolveModelBytesWithGrace(MODEL_GRACE_MS),
    ]);
    if (isStale()) return null;

    const meta = getUnfilteredPageSource(img);
    const effectiveColorFilter =
        meta?.hasBakedOverride && !isUnfilteredOverride ? null : (options.colorFilter ?? null);

    const sourceDims = getReadableSourceDims(sourceImg);
    const toOrigX = sourceDims.width / Math.max(1, img.naturalWidth);
    const toOrigY = sourceDims.height / Math.max(1, img.naturalHeight);
    const origBubbleRect = scaleRectBetweenSpaces(options.bubbleRect, toOrigX, toOrigY);
    const origTapPoint = options.tapPoint
        ? { x: options.tapPoint.x * toOrigX, y: options.tapPoint.y * toOrigY }
        : null;

    const roi1 = computeNaturalStickerRoi(
        origBubbleRect,
        sourceDims.width,
        sourceDims.height,
        origTapPoint,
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
        const modelRgba = readSquareModelRoi(sourceImg, roi);
        const hdRegion = readHdStickerRegion(sourceImg, roi, targetPixelScale);
        if (!modelRgba || !hdRegion || isStale()) return null;

        const cacheKey = `${sourceToken}|${roi.roiX},${roi.roiY},${roi.roiSpan}|${Math.round(roi.tapModelX)},${Math.round(roi.tapModelY)}`;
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
                    shadowBlurRadius: options.shadowBlurRadius,
                    shadowOffsetY: options.shadowOffsetY,
                    shadowOpacity: options.shadowOpacity,
                    devicePixelRatio: options.devicePixelRatio,
                    allowExpand,
                    allowManualFallback: Boolean(options.allowManualFallback),
                    modelBytes,
                },
                { epoch, signal: options.signal, isStale },
            );
        } catch (error) {
            if (isSupersededError(error) || isStale()) return null;
            await yieldToMainThread();
            if (isStale()) return null;
            // Worker unavailable or crashed: zero-network classic fallback on freshly re-read pixels.
            const fallbackModel = readSquareModelRoi(sourceImg, roi);
            const fallbackHd = readHdStickerRegion(sourceImg, roi, targetPixelScale);
            if (!fallbackModel || !fallbackHd || isStale()) return null;
            const rendered = renderNaturalBubbleSticker(
                {
                    modelRgba: fallbackModel,
                    hdRgba: fallbackHd.rgba,
                    hdPixelWidth: fallbackHd.width,
                    hdPixelHeight: fallbackHd.height,
                    roi,
                    bubbleKind: options.bubbleKind,
                    colorFilter: effectiveColorFilter,
                    rgbaTint: options.rgbaTint,
                    shadowEnabled: options.shadowEnabled,
                    shadowBlurRadius: options.shadowBlurRadius,
                    shadowOffsetY: options.shadowOffsetY,
                    shadowOpacity: options.shadowOpacity,
                    devicePixelRatio: options.devicePixelRatio,
                    allowExpand,
                    allowManualFallback: Boolean(options.allowManualFallback),
                },
                null,
            );
            if (!rendered) return { kind: 'rejected' };
            if (rendered.expandRoi) return { kind: 'expand', expandRoi: rendered.expandRoi };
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
            };
        }
    };

    let outcome = await executePass(roi1, true);
    if (!outcome || isStale()) return null;
    if (outcome.kind === 'expand') {
        // Stage-2 (2A): strictly at most ONE expanded Pass-2 re-run.
        outcome = await executePass(outcome.expandRoi, false);
        if (!outcome || isStale()) return null;
    }
    if (outcome.kind !== 'rendered') {
        return null;
    }
    const { sticker } = outcome;
    if (toOrigX === 1 && toOrigY === 1) {
        return sticker;
    }
    return {
        ...sticker,
        tightNaturalRect: scaleRectBetweenSpaces(sticker.tightNaturalRect, 1 / toOrigX, 1 / toOrigY),
    };
}
