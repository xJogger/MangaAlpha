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
    BubbleReadingDirection,
    BubbleRect,
} from './BubbleDetectorTypes.ts';
import { BUBBLE_DETECTOR_VERSION } from './BubbleDetectorTypes.ts';
import { clampBubbleRect, clientToNatural, findBubbleAt } from './BubbleGeometry.ts';

export type BubbleDetectionPriority = 'high' | 'low';

export interface BubbleDetectionRequestOptions extends BubbleDetectorOptions {
    priority?: BubbleDetectionPriority;
    signal?: AbortSignal;
    longSide?: number;
}

export interface BubbleBand {
    index: number;
    sx: number;
    sy: number;
    sw: number;
    sh: number;
}

interface WorkerRequest {
    id: number;
    width: number;
    height: number;
    rgbaBuffer: ArrayBuffer;
    options: BubbleDetectorOptions;
    seed?: { x: number; y: number };
}

interface ActiveWorkerTask {
    id: number;
    resolve: (bubbles: BubbleCandidate[]) => void;
    reject: (error: Error) => void;
    timer: ReturnType<typeof setTimeout>;
}

interface CacheEntry {
    token: string;
    bubbles: BubbleCandidate[];
    timestamp: number;
}

const CACHE_TTL_MS = 5 * 60 * 1000;
const WORKER_TIMEOUT_MS = 2500;
const MAX_CACHE_ENTRIES_PER_IMAGE = 1;

let cache = new WeakMap<HTMLImageElement, CacheEntry>();
let worker: Worker | null = null;
let workerSequence = 0;
let generation = 0;
let activeWorkerTask: ActiveWorkerTask | null = null;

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
    const currentSrc = img.currentSrc || img.src || '';
    const pageSrc = img.dataset?.readerPageSrc ?? '';
    const detector = getActiveBubbleDetector();
    return `${detector.id}@${detector.version}|${currentSrc}|${img.naturalWidth}x${img.naturalHeight}|${pageSrc}`;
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
    if (!worker) worker = createDetectionWorker();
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
}

function rejectActiveTask(error: Error): void {
    if (!activeWorkerTask) return;
    const task = activeWorkerTask;
    activeWorkerTask = null;
    clearTimeout(task.timer);
    task.reject(error);
}

function runOnWorker(request: Omit<WorkerRequest, 'id'>, priority: BubbleDetectionPriority): Promise<BubbleCandidate[]> {
    const instance = ensureWorker();
    if (!instance) return Promise.reject(new Error('Bubble worker unavailable'));
    if (activeWorkerTask) {
        rejectActiveTask(new Error('Bubble detection superseded'));
        if (priority === 'high') terminateWorker();
    }
    const currentWorker = ensureWorker();
    if (!currentWorker) return Promise.reject(new Error('Bubble worker unavailable'));
    const id = ++workerSequence;
    const taskGeneration = generation;
    return new Promise<BubbleCandidate[]>((resolve, reject) => {
        const timer = setTimeout(() => {
            if (activeWorkerTask?.id !== id) return;
            activeWorkerTask = null;
            terminateWorker();
            reject(new Error('Bubble detection timed out'));
        }, WORKER_TIMEOUT_MS);
        activeWorkerTask = { id, resolve, reject, timer };
        currentWorker.onmessage = (event: MessageEvent<{ id: number; bubbles?: BubbleCandidate[]; error?: string }>) => {
            if (activeWorkerTask?.id !== id) return;
            const message = event.data;
            if (!message || message.id !== id) return;
            const task = activeWorkerTask;
            activeWorkerTask = null;
            clearTimeout(task.timer);
            if (message.error || taskGeneration !== generation) {
                reject(new Error(message.error || 'Bubble detection superseded'));
                return;
            }
            task.resolve(Array.isArray(message.bubbles) ? message.bubbles : []);
        };
        currentWorker.onerror = (event) => {
            if (activeWorkerTask?.id !== id) return;
            const task = activeWorkerTask;
            activeWorkerTask = null;
            clearTimeout(task.timer);
            terminateWorker();
            reject(new Error(event.message || 'Bubble worker error'));
        };
        try {
            currentWorker.postMessage({ ...request, id }, [request.rgbaBuffer]);
        } catch (error) {
            const task = activeWorkerTask;
            activeWorkerTask = null;
            if (task) clearTimeout(task.timer);
            reject(error instanceof Error ? error : new Error('Failed to post bubble detection task'));
        }
    });
}

interface RgbaRegion {
    width: number;
    height: number;
    rgba: Uint8ClampedArray;
    scale: number;
}

function readRegion(
    img: HTMLImageElement,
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
    img: HTMLImageElement,
    band: BubbleBand,
    maxLongSide: number,
    options: BubbleDetectionRequestOptions,
): Promise<BubbleCandidate[]> {
    const region = readRegion(img, band.sx, band.sy, band.sw, band.sh, maxLongSide);
    if (!region) return [];
    if (options.signal?.aborted) return [];
    const workerOptions: BubbleDetectorOptions = {
        ...options,
        readingDirection: options.readingDirection ?? 'rtl',
    };
    try {
        const bubbles = await runOnWorker(
            {
                width: region.width,
                height: region.height,
                rgbaBuffer: region.rgba.buffer as ArrayBuffer,
                options: workerOptions,
            },
            options.priority ?? 'low',
        );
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
    } catch {
        if (options.signal?.aborted) return [];
        await yieldToMainThread();
        // `runOnWorker` transfers the RGBA buffer to the worker, which detaches
        // `region.rgba` (byteLength 0). Re-read the same band from the already
        // decoded <img> so the fallback sees real pixels; this never issues a
        // second HTTP request.
        const fallback = readRegion(img, band.sx, band.sy, band.sw, band.sh, maxLongSide);
        if (!fallback) return [];
        const bubbles = detectInMainThread(fallback, workerOptions);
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
    img: HTMLImageElement,
    detector: BubbleDetector,
    options: BubbleDetectionRequestOptions,
    longSide: number,
): Promise<BubbleCandidate[]> {
    const region = readRegion(img, 0, 0, img.naturalWidth, img.naturalHeight, longSide);
    if (!region) return [];
    if (options.signal?.aborted) return [];
    const bubbles = await detector.detect(
        { width: region.width, height: region.height, rgba: region.rgba },
        {
            ...options,
            readingDirection: options.readingDirection ?? 'rtl',
        },
    );
    if (options.signal?.aborted) return [];
    const scaleX = img.naturalWidth / region.width;
    const scaleY = img.naturalHeight / region.height;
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

export async function detectForImage(
    img: HTMLImageElement,
    options: BubbleDetectionRequestOptions = {},
): Promise<BubbleCandidate[]> {
    if (!img || !(img.naturalWidth > 0) || !(img.naturalHeight > 0)) return [];
    if (!img.complete) return [];
    const token = getBubbleDetectorSourceToken(img);
    const cached = cache.get(img);
    if (
        cached &&
        cached.token === token &&
        Date.now() - cached.timestamp < CACHE_TTL_MS &&
        !options.signal?.aborted
    ) {
        return cached.bubbles;
    }
    generation += 1;
    const requestGeneration = generation;
    const longSide = options.longSide ?? defaultLongSide();
    const detector = getActiveBubbleDetector();
    const merged: BubbleCandidate[] = [];
    if (detector.id !== BUILTIN_DETECTOR_ID) {
        // External providers own their own pipeline; keep the same generation
        // and abort checks so a superseded request cannot poison the cache.
        try {
            merged.push(...(await detectWithCustomDetector(img, detector, options, longSide)));
        } catch {
            if (options.signal?.aborted || requestGeneration !== generation) return [];
        }
    } else {
        const bands = planBubbleBands(img.naturalWidth, img.naturalHeight);
        for (const band of bands) {
            if (options.signal?.aborted || requestGeneration !== generation) break;
            merged.push(...(await detectBand(img, band, longSide, options)));
        }
    }
    if (options.signal?.aborted || requestGeneration !== generation) return [];
    const deduped = dedupeBubbles(merged);
    const ordered = sortBubbles(deduped, options.readingDirection ?? 'rtl');
    const result = ordered.slice(0, options.maxCandidates ?? 200);
    if (getBubbleDetectorSourceToken(img) === token) {
        cache.set(img, { token, bubbles: result, timestamp: Date.now() });
        if (MAX_CACHE_ENTRIES_PER_IMAGE < 1) cache.delete(img);
    }
    return result;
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
    ratio = 0.45,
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
    const point = clientToNatural(img, clientX, clientY);
    if (!point) return null;
    const { sx, sy, sw, sh } = computeLocalRegionBounds(
        point.x,
        point.y,
        img.naturalWidth,
        img.naturalHeight,
        256,
        384,
    );
    const region = readRegion(img, sx, sy, sw, sh, 768);
    if (!region) return null;
    const localX = (point.x - sx) * region.scale;
    const localY = (point.y - sy) * region.scale;
    const workerOptions: BubbleDetectorOptions = {
        ...options,
        scoreThreshold: Math.min(0.28, options.scoreThreshold ?? 0.28),
        allowSilent: true,
        maxCandidates: 8,
    };
    let bubble: BubbleCandidate | null = null;
    try {
        const results = await runOnWorker(
            {
                width: region.width,
                height: region.height,
                rgbaBuffer: region.rgba.buffer as ArrayBuffer,
                options: workerOptions,
                seed: { x: localX, y: localY },
            },
            options.priority ?? 'high',
        );
        bubble = results[0] ?? null;
    } catch {
        await yieldToMainThread();
        // The worker transfer detached `region.rgba`; re-read the same crop
        // from the decoded image (no extra HTTP request) before falling back.
        const fallback = readRegion(img, sx, sy, sw, sh, 768);
        if (!fallback) return null;
        bubble = detectLocalSeed(
            { width: fallback.width, height: fallback.height, rgba: fallback.rgba },
            (point.x - sx) * fallback.scale,
            (point.y - sy) * fallback.scale,
            workerOptions,
        );
    }
    if (!bubble) return null;
    const rect: BubbleRect = {
        x: sx + bubble.rect.x / region.scale,
        y: sy + bubble.rect.y / region.scale,
        w: bubble.rect.w / region.scale,
        h: bubble.rect.h / region.scale,
    };
    const clamped = clampBubbleRect(rect, img.naturalWidth, img.naturalHeight);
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
    const { sx, sy, sw, sh } = computeLocalRegionBounds(
        point.x,
        point.y,
        img.naturalWidth,
        img.naturalHeight,
        240,
        384,
    );
    const region = readRegion(img, sx, sy, sw, sh, 960);
    if (!region) return null;
    const bubbles = detectBubbles(
        { width: region.width, height: region.height, rgba: region.rgba },
        {
            scoreThreshold: 0.36,
            allowSilent: true,
            readingDirection,
            maxCandidates: 32,
        },
    );
    const scaleX = sw / region.width;
    const scaleY = sh / region.height;
    const mapped = bubbles.map((bubble) => ({
        ...bubble,
        rect: {
            x: sx + bubble.rect.x * scaleX,
            y: sy + bubble.rect.y * scaleY,
            w: bubble.rect.w * scaleX,
            h: bubble.rect.h * scaleY,
        },
    }));
    const hit = findBubbleAt(mapped, point.x, point.y, 24);
    if (!hit) return null;
    return { bubbles: mapped, index: mapped.indexOf(hit) };
}

export function cancelBubbleDetection(): void {
    generation += 1;
    rejectActiveTask(new Error('Bubble detection cancelled'));
    terminateWorker();
}

export function clearBubbleDetectionCache(img?: HTMLImageElement): void {
    if (img) {
        cache.delete(img);
        return;
    }
    cache = new WeakMap<HTMLImageElement, CacheEntry>();
    cancelBubbleDetection();
}

export function getBubbleReadingDirection(value: number): BubbleReadingDirection {
    // ReadingDirection.RTL === 1 in the upstream enum; keep this helper free
    // of a hard import so host services stay testable in isolation.
    return value === 1 ? 'rtl' : 'ltr';
}
