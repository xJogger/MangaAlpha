/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import {
    isBubbleZoomHardwareSupported,
    parseMabmHeader,
    type MabmHeaderInfo,
} from './BubbleDetectorTypes.ts';

/**
 * Controlled same-origin static asset loader for MangaAlpha's bubble magnifier:
 *   - `'./models/bubble_micro_unet_v2.mabm'` (dynamic `arch=2` / `arch=3` / `arch=4` weights)
 *   - `'./models/bubble_core.wasm'` (single-source C++17 WASM SIMD128 engine)
 *
 * Security & invariant boundary — INVARIANT(§6.9):
 * - ONLY loads compile-time static constants under `./models/`.
 * - Accepts NO dynamic URL parameters and NEVER accesses comic pages or `/api/`.
 * - Process-wide singleton: at most 1 network fetch per asset per browser session.
 * - Immediately short-circuits to `null` (0 network fetches) when
 *   `!isBubbleZoomHardwareSupported()`.
 */

export const BUBBLE_MODEL_ASSET_URL = './models/bubble_micro_unet_v2.mabm';
export const BUBBLE_WASM_ASSET_URL = './models/bubble_core.wasm';

let cachedModelBytes: Uint8Array | null = null;
let cachedModelHeader: MabmHeaderInfo | null = null;
let modelLoadAttempted = false;
let modelInFlightPromise: Promise<Uint8Array | null> | null = null;

let cachedWasmBytes: Uint8Array | null = null;
let wasmLoadAttempted = false;
let wasmInFlightPromise: Promise<Uint8Array | null> | null = null;

function resolveSameOriginReaderRoot(): { origin: string; readerRootPath: string } | null {
    const loc =
        typeof window !== 'undefined' && window.location
            ? window.location
            : typeof self !== 'undefined' && (self as { location?: Location }).location
              ? (self as { location?: Location }).location
              : null;
    if (!loc) return null;
    const origin = loc.origin;
    if (!origin || origin === 'null') return null;
    const pathname = loc.pathname || '/reader/';
    const readerMarker = '/reader/';
    const markerIndex = pathname.indexOf(readerMarker);
    const readerRootPath =
        markerIndex >= 0
            ? pathname.slice(0, markerIndex + readerMarker.length)
            : pathname.endsWith('/reader')
              ? `${pathname}/`
              : '/reader/';
    return { origin, readerRootPath };
}

function resolveSameOriginStaticAssetUrl(relativeAssetUrl: string, requiredSuffix: string): string | null {
    const root = resolveSameOriginReaderRoot();
    if (!root) return null;
    try {
        const resolved = new URL(relativeAssetUrl, `${root.origin}${root.readerRootPath}`);
        if (resolved.origin !== root.origin) return null;
        if (!resolved.pathname.endsWith(requiredSuffix)) return null;
        return resolved.toString();
    } catch {
        return null;
    }
}

export function resolveSameOriginModelUrl(): string | null {
    return resolveSameOriginStaticAssetUrl(BUBBLE_MODEL_ASSET_URL, '/models/bubble_micro_unet_v2.mabm');
}

export function resolveSameOriginWasmUrl(): string | null {
    return resolveSameOriginStaticAssetUrl(BUBBLE_WASM_ASSET_URL, '/models/bubble_core.wasm');
}

function isValidWasmBinaryHeader(bytes: Uint8Array): boolean {
    return (
        bytes.byteLength >= 8 &&
        bytes[0] === 0x00 &&
        bytes[1] === 0x61 &&
        bytes[2] === 0x73 &&
        bytes[3] === 0x6d
    );
}

/** Returns already-loaded validated `.mabm` bytes synchronously, or `null`. */
export function getLoadedBubbleModelBytes(): Uint8Array | null {
    return cachedModelBytes;
}

/** Returns parsed header metadata (`archId`, `inputSize`, `inChannels`, `outChannels`, `quantMode`, etc.) for the loaded `.mabm`, or `null`. */
export function getLoadedBubbleModelHeader(): MabmHeaderInfo | null {
    return cachedModelHeader;
}

/** Returns already-loaded validated `bubble_core.wasm` bytes synchronously, or `null`. */
export function getLoadedBubbleWasmBytes(): Uint8Array | null {
    return cachedWasmBytes;
}

/**
 * Loads and dynamically header-validates the static `.mabm` model asset (`arch=2`, `arch=3`, or `arch=4`)
 * once per process. Never accepts a URL argument; always resolves safely to `Uint8Array | null`.
 */
export function loadBubbleModelAsset(): Promise<Uint8Array | null> {
    if (!isBubbleZoomHardwareSupported()) return Promise.resolve(null);
    if (cachedModelBytes) return Promise.resolve(cachedModelBytes);
    if (modelLoadAttempted && !modelInFlightPromise) return Promise.resolve(null);
    if (modelInFlightPromise) return modelInFlightPromise;
    if (typeof fetch !== 'function') {
        modelLoadAttempted = true;
        return Promise.resolve(null);
    }
    const targetUrl = resolveSameOriginModelUrl();
    if (!targetUrl) {
        modelLoadAttempted = true;
        return Promise.resolve(null);
    }
    modelLoadAttempted = true;
    modelInFlightPromise = (async () => {
        try {
            const response = await fetch(targetUrl, {
                method: 'GET',
                credentials: 'same-origin',
                cache: 'default',
            });
            if (!response.ok) return null;
            const buffer = await response.arrayBuffer();
            const bytes = new Uint8Array(buffer);
            const header = parseMabmHeader(bytes);
            if (!header) return null;
            cachedModelBytes = bytes;
            cachedModelHeader = header;
            return cachedModelBytes;
        } catch {
            return null;
        } finally {
            modelInFlightPromise = null;
        }
    })();
    return modelInFlightPromise;
}

/**
 * Loads and header-validates (`\0asm`) the static `bubble_core.wasm` binary once per process.
 * Never accepts a URL argument; always resolves safely to `Uint8Array | null`.
 */
export function loadBubbleWasmAsset(): Promise<Uint8Array | null> {
    if (!isBubbleZoomHardwareSupported()) return Promise.resolve(null);
    if (cachedWasmBytes) return Promise.resolve(cachedWasmBytes);
    if (wasmLoadAttempted && !wasmInFlightPromise) return Promise.resolve(null);
    if (wasmInFlightPromise) return wasmInFlightPromise;
    if (typeof fetch !== 'function') {
        wasmLoadAttempted = true;
        return Promise.resolve(null);
    }
    const targetUrl = resolveSameOriginWasmUrl();
    if (!targetUrl) {
        wasmLoadAttempted = true;
        return Promise.resolve(null);
    }
    wasmLoadAttempted = true;
    wasmInFlightPromise = (async () => {
        try {
            const response = await fetch(targetUrl, {
                method: 'GET',
                credentials: 'same-origin',
                cache: 'default',
            });
            if (!response.ok) return null;
            const buffer = await response.arrayBuffer();
            const bytes = new Uint8Array(buffer);
            if (!isValidWasmBinaryHeader(bytes)) return null;
            cachedWasmBytes = bytes;
            return cachedWasmBytes;
        } catch {
            return null;
        } finally {
            wasmInFlightPromise = null;
        }
    })();
    return wasmInFlightPromise;
}

/** Non-blocking fire-and-forget warmup once the user enables bubble magnification on supported hardware. */
export function preloadBubbleModelAsset(): void {
    if (!isBubbleZoomHardwareSupported()) return;
    if (!cachedWasmBytes && !wasmLoadAttempted && !wasmInFlightPromise) {
        void loadBubbleWasmAsset();
    }
    if (!cachedModelBytes && !modelLoadAttempted && !modelInFlightPromise) {
        void loadBubbleModelAsset();
    }
}

/** Test-only helper to reset singleton loader state between unit tests. */
export function resetBubbleModelAssetLoaderForTests(): void {
    cachedModelBytes = null;
    cachedModelHeader = null;
    modelLoadAttempted = false;
    modelInFlightPromise = null;
    cachedWasmBytes = null;
    wasmLoadAttempted = false;
    wasmInFlightPromise = null;
}
