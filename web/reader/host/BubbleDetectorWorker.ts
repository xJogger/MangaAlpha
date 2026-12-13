/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import { detectBubbles, detectLocalSeed } from './BubbleDetectorCore.ts';
import type { BubbleCandidate, BubbleDetectorOptions, BubbleKind, BubbleRect } from './BubbleDetectorTypes.ts';
import { parseMabmModel, type MabmModel } from './BubbleMicroUnetCore.ts';
import {
    renderNaturalBubbleSticker,
    type NaturalStickerRoi,
    type StickerRgbaTint,
} from './NaturalBubbleStickerEngine.ts';
import type { ReaderCustomFilterLike } from './ReaderFilterTypes.ts';

/**
 * Worker entry point.
 *
 * All pixel-heavy work — classic bubble detection AND full natural cutout
 * sticker synthesis (BubbleMicroUNet inference, Fast Guided Filter 1px ink
 * snapping, optional RGBA tinting, and 3-pass O(1) box-blur contour shadow
 * pre-compositing) — executes exclusively on this background worker thread
 * and transfers plain RGBA ArrayBuffers back to the main thread with zero copy.
 */

export interface BubbleWorkerDetectRequest {
    type?: 'detect';
    id: number;
    width: number;
    height: number;
    rgbaBuffer: ArrayBuffer;
    options?: BubbleDetectorOptions;
    seed?: { x: number; y: number; workScale?: number; allowFallback?: boolean };
}

export interface BubbleWorkerInitModelRequest {
    type: 'initModel';
    modelBuffer: ArrayBuffer;
}

export interface BubbleWorkerRenderStickerRequest {
    type: 'renderSticker';
    id: number;
    cacheKey?: string;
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
}

export type BubbleWorkerRequest =
    | BubbleWorkerDetectRequest
    | BubbleWorkerInitModelRequest
    | BubbleWorkerRenderStickerRequest;

export interface BubbleWorkerSuccess {
    id: number;
    bubbles: BubbleCandidate[];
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
}

export interface BubbleWorkerStickerRejected {
    id: number;
    rejected: true;
}

export interface BubbleWorkerStickerExpand {
    id: number;
    expandRoi: NaturalStickerRoi;
}

export interface BubbleWorkerFailure {
    id: number;
    error: string;
}

interface WorkerScope {
    onmessage: ((event: MessageEvent<BubbleWorkerRequest>) => void) | null;
    postMessage: (
        message:
            | BubbleWorkerSuccess
            | BubbleWorkerStickerSuccess
            | BubbleWorkerStickerRejected
            | BubbleWorkerStickerExpand
            | BubbleWorkerFailure,
        transfer?: Transferable[],
    ) => void;
}

const workerScope = self as unknown as WorkerScope;

let loadedModel: MabmModel | null = null;

interface CachedProbEntry {
    prob256: Float32Array;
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

function putCachedProb(key: string | undefined, prob256: Float32Array, usedNeuralModel: boolean): void {
    if (!key) return;
    probCache.delete(key);
    probCache.set(key, { prob256, usedNeuralModel });
    while (probCache.size > MAX_PROB_CACHE) {
        const oldest = probCache.keys().next().value;
        if (oldest === undefined) break;
        probCache.delete(oldest);
    }
}

workerScope.onmessage = (event: MessageEvent<BubbleWorkerRequest>) => {
    const request = event.data;
    if (!request || typeof request !== 'object') return;

    if (request.type === 'initModel') {
        if (request.modelBuffer instanceof ArrayBuffer) {
            const parsed = parseMabmModel(request.modelBuffer);
            if (parsed) {
                loadedModel = parsed;
                // Invalidate any fallback-only cached masks now that neural weights are ready.
                for (const [key, entry] of probCache.entries()) {
                    if (!entry.usedNeuralModel) probCache.delete(key);
                }
            }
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
                    shadowBlurRadius: request.shadowBlurRadius,
                    shadowOffsetY: request.shadowOffsetY,
                    shadowOpacity: request.shadowOpacity,
                    devicePixelRatio: request.devicePixelRatio,
                    cachedProb256: cached?.prob256 ?? null,
                    cachedUsedNeural: cached?.usedNeuralModel ?? false,
                    allowExpand: request.allowExpand,
                    allowManualFallback: request.allowManualFallback,
                },
                loadedModel,
            );
            if (!rendered) {
                workerScope.postMessage({ id: request.id, rejected: true });
                return;
            }
            if (rendered.expandRoi) {
                workerScope.postMessage({ id: request.id, expandRoi: rendered.expandRoi });
                return;
            }
            putCachedProb(request.cacheKey, rendered.prob256, rendered.usedNeuralModel);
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
                },
                [rgbaBuffer],
            );
        } catch (error) {
            workerScope.postMessage({
                id: request.id,
                error: error instanceof Error ? error.message : 'Bubble sticker rendering failed',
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
    try {
        const width = Math.max(1, Math.floor(request.width));
        const height = Math.max(1, Math.floor(request.height));
        const rgba = new Uint8ClampedArray(request.rgbaBuffer);
        if (rgba.length < width * height * 4) {
            throw new Error('RGBA buffer is smaller than the declared dimensions');
        }
        const options = request.options ?? {};
        if (request.seed) {
            const seed = detectLocalSeed(
                { width, height, rgba },
                request.seed.x,
                request.seed.y,
                {
                    ...options,
                    workScale: request.seed.workScale,
                    allowFallback: request.seed.allowFallback,
                },
            );
            workerScope.postMessage({
                id: request.id,
                bubbles: seed ? [seed] : [],
            });
            return;
        }
        workerScope.postMessage({
            id: request.id,
            bubbles: detectBubbles({ width, height, rgba }, options),
        });
    } catch (error) {
        workerScope.postMessage({
            id: request.id,
            error: error instanceof Error ? error.message : 'Bubble detection failed',
        });
    }
};
