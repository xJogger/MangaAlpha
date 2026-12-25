/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import {
    instantiateBubbleCoreWasmFromBytes,
    isWasmOomError,
    loadBubbleCoreWasmFromUrl,
    type BubbleCoreWasm,
} from './BubbleCoreWasm.ts';
import type {
    BubbleCandidate,
    BubbleDetectorOptions,
    BubbleKind,
    BubbleRect,
} from './BubbleDetectorTypes.ts';
import {
    renderNaturalBubbleSticker,
    type NaturalStickerRoi,
    type StickerRgbaTint,
} from './NaturalBubbleStickerEngine.ts';
import type { ReaderCustomFilterLike } from './ReaderFilterTypes.ts';

/**
 * Worker entry point backed 100% by single-source `bubble_core.wasm` (C++17 + WASM SIMD128).
 *
 * All pixel-heavy work — Stage-1 full-page/local detection AND Stage-2/3/4
 * BubbleMicroUNet v2/v3/v4 natural cutout sticker synthesis (including
 * Fast Guided Filter, Guardrail A/B, v4 semantic neck-wall cut, R10 spike-shaving,
 * hole fill, and 3-pass O(1) contour drop shadow) — executes off the main thread
 * and transfers plain straight-alpha RGBA ArrayBuffers back to the main thread with zero copy.
 */

export interface BubbleWorkerInitWasmRequest {
    type: 'initWasm';
    wasmBuffer?: ArrayBuffer;
    wasmUrl?: string;
}

export interface BubbleWorkerInitModelRequest {
    type: 'initModel';
    modelBuffer: ArrayBuffer;
}

export interface BubbleWorkerReleaseArenaRequest {
    type: 'releaseArena';
}

export interface BubbleWorkerDetectRequest {
    type?: 'detect';
    id: number;
    width: number;
    height: number;
    rgbaBuffer: ArrayBuffer;
    options?: BubbleDetectorOptions;
    wasmUrl?: string;
    seed?: { x: number; y: number; workScale?: number; allowFallback?: boolean };
}

export interface BubbleWorkerRenderStickerRequest {
    type: 'renderSticker';
    id: number;
    cacheKey?: string;
    wasmUrl?: string;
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
}

export interface BubbleWorkerProbeStage3Request {
    type: 'probeStage3';
    id: number;
    cacheKey?: string;
    wasmUrl?: string;
    modelRgbaBuffer: ArrayBuffer;
    roi: NaturalStickerRoi;
    bubbleKind?: BubbleKind;
    invertLuma?: boolean;
}

export type BubbleWorkerRequest =
    | BubbleWorkerInitWasmRequest
    | BubbleWorkerInitModelRequest
    | BubbleWorkerReleaseArenaRequest
    | BubbleWorkerDetectRequest
    | BubbleWorkerRenderStickerRequest
    | BubbleWorkerProbeStage3Request;

export interface BubbleWorkerSuccess {
    id: number;
    bubbles: BubbleCandidate[];
    wasmMemoryBytes?: number;
}

export interface BubbleWorkerStickerSuccess {
    id: number;
    sticker: {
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
    };
    stage3EffArea?: number;
    stage3Aspect?: number;
    tightNaturalRect?: BubbleRect;
    wasmMemoryBytes?: number;
}

export interface BubbleWorkerStickerRejected {
    id: number;
    rejected: true;
    wasmMemoryBytes?: number;
}

export interface BubbleWorkerStickerExpand {
    id: number;
    expandRoi: NaturalStickerRoi;
    stage3EffArea?: number;
    stage3Aspect?: number;
    tightNaturalRect?: BubbleRect;
    wasmMemoryBytes?: number;
}

export interface BubbleWorkerStage3ProbeSuccess {
    id: number;
    stage3Valid: true;
    tightNaturalRect: BubbleRect;
    usedNeuralModel: boolean;
    stage3EffArea?: number;
    stage3Aspect?: number;
    wasmMemoryBytes?: number;
}

export interface BubbleWorkerFailure {
    id: number;
    error: string;
    oom?: boolean;
    wasmLoadFailed?: boolean;
    wasmMemoryBytes?: number;
}

interface WorkerScope {
    onmessage: ((event: MessageEvent<BubbleWorkerRequest>) => void) | null;
    postMessage: (
        message:
            | BubbleWorkerSuccess
            | BubbleWorkerStickerSuccess
            | BubbleWorkerStage3ProbeSuccess
            | BubbleWorkerStickerRejected
            | BubbleWorkerStickerExpand
            | BubbleWorkerFailure,
        transfer?: Transferable[],
    ) => void;
}

const workerScope = self as unknown as WorkerScope;

let wasmInstance: BubbleCoreWasm | null = null;
let wasmInitPromise: Promise<BubbleCoreWasm> | null = null;
let pendingModelBuffer: ArrayBuffer | null = null;
let pendingModelOomError: Error | null = null;
let serialChain: Promise<void> = Promise.resolve();

function currentWorkerWasmMemoryBytes(): number {
    if (!wasmInstance || typeof wasmInstance.memoryBytes !== 'function') {
        return 0;
    }
    const bytes = wasmInstance.memoryBytes();
    return typeof bytes === 'number' && bytes >= 0 ? bytes : 0;
}

interface CachedProbEntry {
    probSticker: Float32Array;
    probRim: Float32Array | null;
    probNeckWall: Float32Array | null;
    gridSize: number;
    usedNeuralModel: boolean;
}

const MAX_PROB_CACHE = 16;
const probCache = new Map<string, CachedProbEntry>();

function getCachedProb(key: string | undefined): CachedProbEntry | null {
    if (!key) return null;
    const hit = probCache.get(key);
    if (!hit) return null;
    probCache.delete(key);
    probCache.set(key, hit);
    return hit;
}

function putCachedProb(
    key: string | undefined,
    probSticker: Float32Array,
    probRim: Float32Array | null,
    probNeckWall: Float32Array | null,
    gridSize: number,
    usedNeuralModel: boolean,
): void {
    if (!key) return;
    probCache.delete(key);
    probCache.set(key, { probSticker, probRim, probNeckWall, gridSize, usedNeuralModel });
    while (probCache.size > MAX_PROB_CACHE) {
        const oldest = probCache.keys().next().value;
        if (oldest === undefined) break;
        probCache.delete(oldest);
    }
}

function loadPendingModelIntoWasm(wasm: BubbleCoreWasm): void {
    if (!pendingModelBuffer) return;
    const buf = pendingModelBuffer;
    pendingModelBuffer = null;
    try {
        const info = wasm.loadModel(buf);
        if (info.loaded) {
            // Invalidate stale cached masks whenever a new neural model (arch=2/3/4) is loaded. INVARIANT(§6.9)
            probCache.clear();
        }
    } catch (error) {
        if (isWasmOomError(error)) {
            throw error;
        }
        // Ignore malformed/corrupt model buffer; classic WASM fallback remains operational.
    }
}

function consumePendingModelOomError(): void {
    if (!pendingModelOomError) return;
    const error = pendingModelOomError;
    pendingModelOomError = null;
    throw error;
}

async function ensureWasmInstance(
    wasmBuffer?: ArrayBuffer,
    wasmUrl?: string,
): Promise<BubbleCoreWasm> {
    if (wasmInstance) {
        return wasmInstance;
    }
    if (!wasmInitPromise) {
        wasmInitPromise = (async () => {
            let instance: BubbleCoreWasm;
            if (wasmBuffer instanceof ArrayBuffer && wasmBuffer.byteLength > 0) {
                instance = await instantiateBubbleCoreWasmFromBytes(wasmBuffer);
            } else if (typeof wasmUrl === 'string' && wasmUrl.length > 0) {
                instance = await loadBubbleCoreWasmFromUrl(wasmUrl);
            } else {
                throw new Error('bubble_core.wasm not initialized');
            }
            wasmInstance = instance;
            return instance;
        })();
    }
    try {
        return await wasmInitPromise;
    } catch (error) {
        wasmInitPromise = null;
        throw error;
    }
}

async function ensureWasmReady(
    wasmBuffer?: ArrayBuffer,
    wasmUrl?: string,
): Promise<BubbleCoreWasm> {
    consumePendingModelOomError();
    const instance = await ensureWasmInstance(wasmBuffer, wasmUrl);
    loadPendingModelIntoWasm(instance);
    return instance;
}

async function handleRequest(request: BubbleWorkerRequest): Promise<void> {
    if (request.type === 'initWasm') {
        try {
            await ensureWasmReady(request.wasmBuffer, request.wasmUrl);
        } catch (error) {
            if (isWasmOomError(error)) {
                pendingModelOomError = error instanceof Error ? error : new Error('Bubble WASM OOM');
            }
            // Deferred to next operation error report so the caller receives a scoped failure.
        }
        return;
    }

    if (request.type === 'initModel') {
        if (request.modelBuffer instanceof ArrayBuffer && request.modelBuffer.byteLength > 0) {
            pendingModelBuffer = request.modelBuffer;
            if (wasmInstance) {
                try {
                    loadPendingModelIntoWasm(wasmInstance);
                } catch (error) {
                    if (isWasmOomError(error)) {
                        pendingModelOomError = error instanceof Error ? error : new Error('Bubble WASM OOM');
                    }
                    // Ignore malformed model buffer; classic WASM fallback remains operational.
                }
            }
        }
        return;
    }

    if (request.type === 'releaseArena') {
        try {
            wasmInstance?.freeArena();
        } catch {
            // Ignore teardown errors.
        }
        return;
    }

    if (request.type === 'probeStage3') {
        if (typeof request.id !== 'number' || !(request.modelRgbaBuffer instanceof ArrayBuffer)) {
            return;
        }
        let wasm: BubbleCoreWasm;
        try {
            wasm = await ensureWasmReady(undefined, request.wasmUrl);
        } catch (error) {
            const oom = isWasmOomError(error);
            workerScope.postMessage({
                id: request.id,
                error: error instanceof Error ? error.message : 'Failed to initialize bubble_core.wasm',
                ...(oom ? { oom: true } : { wasmLoadFailed: true }),
                wasmMemoryBytes: currentWorkerWasmMemoryBytes(),
            });
            return;
        }
        try {
            const cached = getCachedProb(request.cacheKey);
            const probed = renderNaturalBubbleSticker(
                {
                    modelRgba: new Uint8ClampedArray(request.modelRgbaBuffer),
                    roi: request.roi,
                    bubbleKind: request.bubbleKind,
                    cachedProbSticker: cached?.probSticker ?? null,
                    cachedProbRim: cached?.probRim ?? null,
                    cachedProbNeckWall: cached?.probNeckWall ?? null,
                    cachedGridSize: cached?.gridSize,
                    cachedUsedNeural: cached?.usedNeuralModel ?? false,
                    allowExpand: false,
                    allowManualFallback: false,
                    invertLuma: request.invertLuma === true,
                    stage3Only: true,
                },
                wasm,
            );
            if (!probed) {
                workerScope.postMessage({
                    id: request.id,
                    rejected: true,
                    wasmMemoryBytes: currentWorkerWasmMemoryBytes(),
                });
                return;
            }
            putCachedProb(
                request.cacheKey,
                probed.probSticker,
                probed.probRim,
                probed.probNeckWall ?? null,
                probed.gridSize,
                probed.usedNeuralModel,
            );
            workerScope.postMessage({
                id: request.id,
                stage3Valid: true,
                tightNaturalRect: probed.tightNaturalRect,
                usedNeuralModel: probed.usedNeuralModel,
                stage3EffArea: probed.stage3EffArea,
                stage3Aspect: probed.stage3Aspect,
                wasmMemoryBytes: currentWorkerWasmMemoryBytes(),
            });
        } catch (error) {
            workerScope.postMessage({
                id: request.id,
                error: error instanceof Error ? error.message : 'Bubble Stage-3 probe failed',
                oom: isWasmOomError(error),
                wasmMemoryBytes: currentWorkerWasmMemoryBytes(),
            });
        }
        return;
    }

    if (request.type === 'renderSticker') {
        if (
            typeof request.id !== 'number' ||
            !(request.modelRgbaBuffer instanceof ArrayBuffer) ||
            !(request.hdRgbaBuffer instanceof ArrayBuffer)
        ) {
            return;
        }
        let wasm: BubbleCoreWasm;
        try {
            wasm = await ensureWasmReady(undefined, request.wasmUrl);
        } catch (error) {
            const oom = isWasmOomError(error);
            workerScope.postMessage({
                id: request.id,
                error: error instanceof Error ? error.message : 'Failed to initialize bubble_core.wasm',
                ...(oom ? { oom: true } : { wasmLoadFailed: true }),
                wasmMemoryBytes: currentWorkerWasmMemoryBytes(),
            });
            return;
        }
        try {
            const cached = getCachedProb(request.cacheKey);
            const rendered = renderNaturalBubbleSticker(
                {
                    modelRgba: new Uint8ClampedArray(request.modelRgbaBuffer),
                    hdRgba: new Uint8ClampedArray(request.hdRgbaBuffer),
                    hdPixelWidth: Math.max(1, Math.floor(request.hdPixelWidth)),
                    hdPixelHeight: Math.max(1, Math.floor(request.hdPixelHeight)),
                    roi: request.roi,
                    bubbleKind: request.bubbleKind,
                    colorFilter: request.colorFilter,
                    rgbaTint: request.rgbaTint,
                    shadowEnabled: request.shadowEnabled,
                    cachedProbSticker: cached?.probSticker ?? null,
                    cachedProbRim: cached?.probRim ?? null,
                    cachedProbNeckWall: cached?.probNeckWall ?? null,
                    cachedGridSize: cached?.gridSize,
                    cachedUsedNeural: cached?.usedNeuralModel ?? false,
                    allowExpand: request.allowExpand,
                    allowManualFallback: request.allowManualFallback,
                    invertLuma: request.invertLuma === true,
                },
                wasm,
            );
            if (!rendered) {
                workerScope.postMessage({
                    id: request.id,
                    rejected: true,
                    wasmMemoryBytes: currentWorkerWasmMemoryBytes(),
                });
                return;
            }
            putCachedProb(
                request.cacheKey,
                rendered.probSticker,
                rendered.probRim,
                rendered.probNeckWall ?? null,
                rendered.gridSize,
                rendered.usedNeuralModel,
            );
            if (rendered.expandRoi) {
                workerScope.postMessage({
                    id: request.id,
                    expandRoi: rendered.expandRoi,
                    stage3EffArea: rendered.stage3EffArea,
                    stage3Aspect: rendered.stage3Aspect,
                    tightNaturalRect: rendered.tightNaturalRect,
                    wasmMemoryBytes: currentWorkerWasmMemoryBytes(),
                });
                return;
            }
            const { rgbaBuffer } = rendered;
            workerScope.postMessage(
                {
                    id: request.id,
                    sticker: {
                        rgbaBuffer,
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
                    wasmMemoryBytes: currentWorkerWasmMemoryBytes(),
                },
                [rgbaBuffer],
            );
        } catch (error) {
            workerScope.postMessage({
                id: request.id,
                error: error instanceof Error ? error.message : 'Bubble sticker rendering failed',
                oom: isWasmOomError(error),
                wasmMemoryBytes: currentWorkerWasmMemoryBytes(),
            });
        }
        return;
    }

    if (
        typeof request.id !== 'number' ||
        typeof request.width !== 'number' ||
        typeof request.height !== 'number' ||
        !(request.rgbaBuffer instanceof ArrayBuffer)
    ) {
        return;
    }

    let wasm: BubbleCoreWasm;
    try {
        wasm = await ensureWasmReady(undefined, request.wasmUrl);
    } catch (error) {
        const oom = isWasmOomError(error);
        workerScope.postMessage({
            id: request.id,
            error: error instanceof Error ? error.message : 'Failed to initialize bubble_core.wasm',
            ...(oom ? { oom: true } : { wasmLoadFailed: true }),
            wasmMemoryBytes: currentWorkerWasmMemoryBytes(),
        });
        return;
    }

    try {
        const width = Math.max(1, Math.floor(request.width));
        const height = Math.max(1, Math.floor(request.height));
        const rgba = new Uint8ClampedArray(request.rgbaBuffer);
        if (rgba.length < width * height * 4) {
            throw new Error('RGBA buffer is smaller than the declared dimensions');
        }
        const options = request.options ?? {};
        if (request.seed) {
            const seed = wasm.detectLocalSeedRgba(rgba, width, height, request.seed.x, request.seed.y, {
                allowFallback: request.seed.allowFallback === true,
                scoreThreshold: options.scoreThreshold,
                allowSilent: options.allowSilent === true,
                invertLuma: options.invertLuma === true,
                referencePageArea: options.referencePageArea,
                physicalEdgeMask: options.physicalEdgeMask,
            });
            workerScope.postMessage({
                id: request.id,
                bubbles: seed ? [seed] : [],
                wasmMemoryBytes: currentWorkerWasmMemoryBytes(),
            });
            return;
        }
        const bubbles = wasm.detectBubblesRgba(rgba, width, height, {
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
        workerScope.postMessage({
            id: request.id,
            bubbles,
            wasmMemoryBytes: currentWorkerWasmMemoryBytes(),
        });
    } catch (error) {
        workerScope.postMessage({
            id: request.id,
            error: error instanceof Error ? error.message : 'Bubble detection failed',
            oom: isWasmOomError(error),
            wasmMemoryBytes: currentWorkerWasmMemoryBytes(),
        });
    }
}

workerScope.onmessage = (event: MessageEvent<BubbleWorkerRequest>) => {
    const request = event.data;
    if (!request || typeof request !== 'object') return;
    serialChain = serialChain.then(() => handleRequest(request));
};
