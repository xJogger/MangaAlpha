/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import { detectBubbles, detectLocalSeed } from './BubbleDetectorCore.ts';
import type { BubbleCandidate, BubbleDetectorOptions } from './BubbleDetectorTypes.ts';

/**
 * Worker entry point.
 *
 * The main thread transfers a plain RGBA buffer; the worker never touches
 * `OffscreenCanvas` or `createImageBitmap`, so the same pure-array detector
 * runs in every browser/Android WebView and under Node tests.
 */

export interface BubbleWorkerRequest {
    id: number;
    width: number;
    height: number;
    rgbaBuffer: ArrayBuffer;
    options?: BubbleDetectorOptions;
    seed?: { x: number; y: number };
}

export interface BubbleWorkerSuccess {
    id: number;
    bubbles: BubbleCandidate[];
}

export interface BubbleWorkerFailure {
    id: number;
    error: string;
}

interface WorkerScope {
    onmessage: ((event: MessageEvent<BubbleWorkerRequest>) => void) | null;
    postMessage: (message: BubbleWorkerSuccess | BubbleWorkerFailure) => void;
}

const workerScope = self as unknown as WorkerScope;

workerScope.onmessage = (event: MessageEvent<BubbleWorkerRequest>) => {
    const request = event.data;
    if (
        !request ||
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
                options,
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
