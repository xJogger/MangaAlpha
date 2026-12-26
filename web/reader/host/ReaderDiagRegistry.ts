/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import type {} from './reader-diag.d.ts';

export interface ReaderDiagProviders {
    activeTextures: () => number;
    activeFramebuffers: () => number;
    unclosedImageBitmaps: () => number;
    cachedBlobUrls: () => number;
    wasmMemoryBytes: () => number;
    pinnedBlobCollectors: Set<() => Iterable<string>>;
}

const READER_DIAG_PROVIDERS_SYM = Symbol.for('mangaalpha.readerDiagProviders');

/**
 * Ensures the read-only `window.__MA_READER_DIAG__` aggregator is installed and
 * returns its shared provider registry for WebGL, singleflight, and WASM probes.
 */
export function ensureReaderDiagProviders(): ReaderDiagProviders | null {
    if (typeof window === 'undefined') return null;
    const existing = window.__MA_READER_DIAG__ as
        | (MangaAlphaReaderDiag & { [READER_DIAG_PROVIDERS_SYM]?: ReaderDiagProviders })
        | undefined;
    if (existing && existing[READER_DIAG_PROVIDERS_SYM]) {
        return existing[READER_DIAG_PROVIDERS_SYM]!;
    }
    const providers: ReaderDiagProviders = {
        activeTextures: () => 0,
        activeFramebuffers: () => 0,
        unclosedImageBitmaps: () => 0,
        cachedBlobUrls: () => 0,
        wasmMemoryBytes: () => 0,
        pinnedBlobCollectors: new Set(),
    };
    const computePinnedBlobUrls = (): number => {
        const urls = new Set<string>();
        for (const collect of providers.pinnedBlobCollectors) {
            try {
                for (const url of collect()) {
                    if (url) urls.add(url);
                }
            } catch {
                // Ignore isolated collector errors.
            }
        }
        return urls.size;
    };
    const buildSnapshot = (): MangaAlphaReaderDiagSnapshot => ({
        activeTextures: providers.activeTextures(),
        activeFramebuffers: providers.activeFramebuffers(),
        unclosedImageBitmaps: providers.unclosedImageBitmaps(),
        pinnedBlobUrls: computePinnedBlobUrls(),
        cachedBlobUrls: providers.cachedBlobUrls(),
        wasmMemoryBytes: providers.wasmMemoryBytes(),
    });
    const diag = function readMangaAlphaReaderDiag(): MangaAlphaReaderDiagSnapshot {
        return buildSnapshot();
    } as unknown as MangaAlphaReaderDiag & { [READER_DIAG_PROVIDERS_SYM]?: ReaderDiagProviders };
    Object.defineProperties(diag, {
        activeTextures: { enumerable: true, get: () => providers.activeTextures() },
        activeFramebuffers: { enumerable: true, get: () => providers.activeFramebuffers() },
        unclosedImageBitmaps: { enumerable: true, get: () => providers.unclosedImageBitmaps() },
        pinnedBlobUrls: { enumerable: true, get: computePinnedBlobUrls },
        cachedBlobUrls: { enumerable: true, get: () => providers.cachedBlobUrls() },
        wasmMemoryBytes: { enumerable: true, get: () => providers.wasmMemoryBytes() },
        snapshot: { enumerable: true, value: buildSnapshot },
        [READER_DIAG_PROVIDERS_SYM]: { enumerable: false, value: providers },
    });
    window.__MA_READER_DIAG__ = diag;
    return providers;
}
