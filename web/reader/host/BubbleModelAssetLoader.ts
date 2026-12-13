/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import { MABM_EXPECTED_BYTES, validateMabmBuffer } from './BubbleMicroUnetCore.ts';

/**
 * Controlled same-origin static model asset loader for BubbleMicroUNet v2.
 *
 * Security & invariant boundary (§6.9):
 * - ONLY loads the compile-time constant `'./models/bubble_micro_unet_v2.mabm'`.
 * - Accepts NO dynamic URL parameters and NEVER accesses comic pages or `/api/`.
 * - Process-wide singleton: at most 1 network fetch per browser session, with
 *   exact 221,508-byte length + header + IEEE CRC32 + finite weight verification.
 * - Fails safely to `null` (so callers transparently fall back to the 0ms
 *   classic mask kernel) without throwing unhandled rejections.
 */

export const BUBBLE_MODEL_ASSET_URL = './models/bubble_micro_unet_v2.mabm';

let cachedBytes: Uint8Array | null = null;
let loadAttempted = false;
let inFlightPromise: Promise<Uint8Array | null> | null = null;

function resolveSameOriginModelUrl(): string | null {
    if (typeof window === 'undefined' || !window.location) return null;
    const origin = window.location.origin;
    if (!origin || origin === 'null') return null;
    const pathname = window.location.pathname || '/reader/';
    const readerMarker = '/reader/';
    const markerIndex = pathname.indexOf(readerMarker);
    const readerRootPath =
        markerIndex >= 0
            ? pathname.slice(0, markerIndex + readerMarker.length)
            : pathname.endsWith('/reader')
              ? `${pathname}/`
              : '/reader/';
    try {
        const resolved = new URL(BUBBLE_MODEL_ASSET_URL, `${origin}${readerRootPath}`);
        if (resolved.origin !== origin) return null;
        if (!resolved.pathname.endsWith('/models/bubble_micro_unet_v2.mabm')) return null;
        return resolved.toString();
    } catch {
        return null;
    }
}

/** Returns already-loaded validated `.mabm` bytes synchronously, or `null`. */
export function getLoadedBubbleModelBytes(): Uint8Array | null {
    return cachedBytes;
}

/**
 * Loads and validates the static `.mabm` model asset once per process.
 * Never accepts a URL argument; always resolves safely to `Uint8Array | null`.
 */
export function loadBubbleModelAsset(): Promise<Uint8Array | null> {
    if (cachedBytes) return Promise.resolve(cachedBytes);
    if (loadAttempted && !inFlightPromise) return Promise.resolve(null);
    if (inFlightPromise) return inFlightPromise;
    if (typeof fetch !== 'function') {
        loadAttempted = true;
        return Promise.resolve(null);
    }
    const targetUrl = resolveSameOriginModelUrl();
    if (!targetUrl) {
        loadAttempted = true;
        return Promise.resolve(null);
    }
    loadAttempted = true;
    inFlightPromise = (async () => {
        try {
            const response = await fetch(targetUrl, {
                method: 'GET',
                credentials: 'same-origin',
                cache: 'force-cache',
            });
            if (!response.ok) return null;
            const buffer = await response.arrayBuffer();
            if (buffer.byteLength !== MABM_EXPECTED_BYTES) return null;
            const bytes = new Uint8Array(buffer);
            if (!validateMabmBuffer(bytes)) return null;
            cachedBytes = bytes;
            return cachedBytes;
        } catch {
            return null;
        } finally {
            inFlightPromise = null;
        }
    })();
    return inFlightPromise;
}

/** Non-blocking fire-and-forget warmup once the user enables bubble magnification. */
export function preloadBubbleModelAsset(): void {
    if (cachedBytes || loadAttempted || inFlightPromise) return;
    void loadBubbleModelAsset();
}

/** Test-only helper to reset singleton loader state between unit tests. */
export function resetBubbleModelAssetLoaderForTests(): void {
    cachedBytes = null;
    loadAttempted = false;
    inFlightPromise = null;
}
