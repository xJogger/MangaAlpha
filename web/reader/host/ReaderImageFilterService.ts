/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import { useEffect, useRef, useState } from 'react';
import { requestManager, type ImageRequest } from '@/lib/requests/RequestManager.ts';
import { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';
import { useReaderPageURL } from '@/host/StreamingLoadStatus.tsx';
import {
    getMangaFilterSignature,
    hasActiveAdvancedFilter,
    isPinchZoomedScale,
    isReaderFilterViewportEqual,
    resolveFilterBakeDebounceMs,
    type ReaderCustomFilterLike,
    type ReaderFilterViewport,
} from '@/host/ReaderFilterTypes.ts';

export {
    FILTER_BAKE_DEBOUNCE_MS,
    MAX_TARGET_DIMENSION,
    MAX_TARGET_PIXELS,
    computeTargetFilterSize,
} from '@/host/ReaderFilterTypes.ts';
export type {
    ReaderFilterViewport,
    TargetFilterSizeOptions,
    TargetFilterSizeResult,
} from '@/host/ReaderFilterTypes.ts';

import {
    WebGLFilterRenderer,
    type FilterRendererKind,
} from '@/host/WebGLFilterRenderer.ts';

const FILTER_CACHE_LIMIT = 120;
const FILTER_BAKE_RETRY_MS = 900;
const FILTER_BAKE_MAX_RETRIES = 2;
const VIEWPORT_REFRESH_DEBOUNCE_MS = 100;

interface FilterCacheEntry {
    key: string;
    url: string;
    width: number;
    height: number;
    renderer: FilterRendererKind;
}

interface BakeConsumer {
    aborted: boolean;
    priority: number;
    reject: (reason: unknown) => void;
}

interface InflightBake {
    key: string;
    controller: AbortController;
    consumers: Set<BakeConsumer>;
    imageRequest?: ImageRequest;
    priority: number;
    cancelled: boolean;
    promise: Promise<FilterCacheEntry>;
}

const filterCache = new Map<string, FilterCacheEntry>();
const inflightBakes = new Map<string, InflightBake>();

/**
 * Reference counts for blob URLs currently rendered by a `<img>`.
 *
 * LRU eviction and low-bandwidth clearing must not revoke a URL that is still
 * on screen (scrolling a 120+ page strip would otherwise turn visible images
 * into broken thumbnails). Pinned URLs are skipped by eviction and revoked
 * only once their last consumer unpins them and they are no longer cached.
 * INVARIANT(§6.7)
 */
const pinnedUrls = new Map<string, number>();

function isPinnedUrl(url: string): boolean {
    return (pinnedUrls.get(url) ?? 0) > 0;
}

function isCachedUrl(url: string): boolean {
    for (const entry of filterCache.values()) {
        if (entry.url === url) return true;
    }
    return false;
}

function pinUrl(url: string | undefined): void {
    if (!url || !url.startsWith('blob:')) return;
    pinnedUrls.set(url, (pinnedUrls.get(url) ?? 0) + 1);
}

function unpinUrl(url: string | undefined): void {
    if (!url || !url.startsWith('blob:')) return;
    const count = pinnedUrls.get(url);
    if (!count) return;
    if (count > 1) {
        pinnedUrls.set(url, count - 1);
        return;
    }
    pinnedUrls.delete(url);
    if (!isCachedUrl(url)) URL.revokeObjectURL(url);
}

function revokeUnlessPinned(url: string): void {
    if (!isPinnedUrl(url)) URL.revokeObjectURL(url);
}

function abortError(reason?: unknown): Error {
    if (reason instanceof Error) return reason;
    return new DOMException('Reader image filter aborted', 'AbortError');
}

function isAbortError(error: unknown): boolean {
    return Boolean(error && typeof error === 'object' && (error as { name?: string }).name === 'AbortError');
}

export function buildFilterCacheKey(
    inputSrc: string,
    filterSignature: string,
    targetWidth: number,
    targetHeight: number,
): string {
    return `${inputSrc}|${filterSignature}|${Math.round(targetWidth)}x${Math.round(targetHeight)}`;
}

function peekFilterCache(key: string): FilterCacheEntry | undefined {
    return filterCache.get(key);
}

function touchFilterCache(key: string): FilterCacheEntry | undefined {
    const entry = filterCache.get(key);
    if (!entry) return undefined;
    filterCache.delete(key);
    filterCache.set(key, entry);
    return entry;
}

function putFilterCache(entry: FilterCacheEntry): void {
    const previous = filterCache.get(entry.key);
    if (previous && previous.url !== entry.url) {
        revokeUnlessPinned(previous.url);
    }
    filterCache.delete(entry.key);
    filterCache.set(entry.key, entry);
    while (filterCache.size > FILTER_CACHE_LIMIT) {
        // Never evict a URL that is still mounted in an <img>. If every entry
        // is pinned the cache may briefly exceed the soft limit; those entries
        // are revoked by `unpinUrl` as soon as the visible pages move on.
        let oldestKey: string | undefined;
        for (const [key, value] of filterCache) {
            if (!isPinnedUrl(value.url)) {
                oldestKey = key;
                break;
            }
        }
        if (oldestKey === undefined) break;
        const oldest = filterCache.get(oldestKey);
        filterCache.delete(oldestKey);
        if (oldest) URL.revokeObjectURL(oldest.url);
    }
}

/** Low-bandwidth mode changes the page URL, so every baked page is stale. */
export function clearReaderImageFilterCache(): void {
    for (const entry of filterCache.values()) {
        // Pinned URLs are still rendered; mark them evicted by removing them
        // from the cache now and let `unpinUrl` revoke them once React has
        // swapped the <img> `src`.
        revokeUnlessPinned(entry.url);
    }
    filterCache.clear();
    for (const bake of inflightBakes.values()) {
        bake.cancelled = true;
        bake.controller.abort(abortError('Low bandwidth changed'));
        try {
            bake.imageRequest?.abortRequest(abortError('Low bandwidth changed'));
        } catch {
            // Ignore abort races.
        }
    }
    inflightBakes.clear();
}

let lowBandwidthUnsubscribe: (() => void) | undefined;

export function ensureReaderImageFilterService(): void {
    if (lowBandwidthUnsubscribe) return;
    lowBandwidthUnsubscribe = KomgaHostBridge.subscribeLowBandwidthInvalidation(() => {
        clearReaderImageFilterCache();
    });
}

function loadImageElement(src: string, signal: AbortSignal): Promise<HTMLImageElement> {
    return new Promise<HTMLImageElement>((resolve, reject) => {
        if (signal.aborted) {
            reject(abortError(signal.reason));
            return;
        }
        const image = new Image();
        image.decoding = 'async';
        if (!src.startsWith('blob:') && !src.startsWith('data:')) {
            image.crossOrigin = 'anonymous';
        }
        const cleanup = () => {
            image.onload = null;
            image.onerror = null;
            signal.removeEventListener('abort', handleAbort);
        };
        const handleAbort = () => {
            cleanup();
            image.src = '';
            reject(abortError(signal.reason));
        };
        image.onload = () => {
            cleanup();
            resolve(image);
        };
        image.onerror = () => {
            cleanup();
            reject(new Error('Failed to decode reader filter source image'));
        };
        signal.addEventListener('abort', handleAbort, { once: true });
        image.src = src;
    });
}

async function bakeToEntry(
    bake: InflightBake,
    inputSrc: string,
    customFilter: ReaderCustomFilterLike,
    targetWidth: number,
    targetHeight: number,
): Promise<FilterCacheEntry> {
    const mangaFilter = customFilter.mangaFilter;
    if (!mangaFilter) throw new Error('Missing manga filter configuration');
    const localSource = inputSrc.startsWith('blob:') || inputSrc.startsWith('data:');
    let imageRequest: ImageRequest | undefined;
    let resolvedSrc = inputSrc;

    try {
        if (!localSource) {
            imageRequest = await requestManager.requestImage(inputSrc, {
                priority: bake.priority,
                shouldDecode: true,
            });
            bake.imageRequest = imageRequest;
            if (bake.cancelled || bake.controller.signal.aborted) {
                imageRequest.abortRequest(abortError(bake.controller.signal.reason));
                throw abortError(bake.controller.signal.reason);
            }
            resolvedSrc = await imageRequest.response;
        }

        if (bake.cancelled) throw abortError(bake.controller.signal.reason);
        const image = await loadImageElement(resolvedSrc, bake.controller.signal);
        const sourceWidth = image.naturalWidth || image.width || targetWidth;
        const sourceHeight = image.naturalHeight || image.height || targetHeight;
        const result = await WebGLFilterRenderer.render({
            source: image,
            sourceWidth,
            sourceHeight,
            targetWidth,
            targetHeight,
            mangaFilter,
            customFilter,
            priority: bake.priority,
            signal: bake.controller.signal,
        });
        if (bake.cancelled || bake.controller.signal.aborted) {
            throw abortError(bake.controller.signal.reason);
        }
        const bakedUrl = URL.createObjectURL(result.blob);
        try {
            const decoded = await loadImageElement(bakedUrl, bake.controller.signal);
            await decoded.decode?.().catch(() => {});
        } catch (error) {
            if (bake.cancelled || bake.controller.signal.aborted || isAbortError(error)) {
                URL.revokeObjectURL(bakedUrl);
                throw error;
            }
            // Ignore pre-decode quirks on fallback renderers; the image element still displays the blob URL.
        }
        if (bake.cancelled || bake.controller.signal.aborted) {
            URL.revokeObjectURL(bakedUrl);
            throw abortError(bake.controller.signal.reason);
        }
        return {
            key: bake.key,
            url: bakedUrl,
            width: targetWidth,
            height: targetHeight,
            renderer: result.renderer,
        };
    } finally {
        imageRequest?.cleanup();
    }
}

function createInflightBake(
    key: string,
    inputSrc: string,
    customFilter: ReaderCustomFilterLike,
    targetWidth: number,
    targetHeight: number,
    priority: number,
): InflightBake {
    const controller = new AbortController();
    const bake: InflightBake = {
        key,
        controller,
        consumers: new Set(),
        priority,
        cancelled: false,
        promise: Promise.resolve() as unknown as Promise<FilterCacheEntry>,
    };
    inflightBakes.set(key, bake);
    bake.promise = (async () => {
        try {
            const entry = await bakeToEntry(bake, inputSrc, customFilter, targetWidth, targetHeight);
            if (!bake.cancelled && !bake.controller.signal.aborted) {
                putFilterCache(entry);
            } else {
                URL.revokeObjectURL(entry.url);
                throw abortError(bake.controller.signal.reason);
            }
            return entry;
        } finally {
            if (inflightBakes.get(key) === bake) {
                inflightBakes.delete(key);
            }
        }
    })();
    bake.promise.catch(() => {});
    return bake;
}

function joinInflightBake(
    bake: InflightBake,
    signal: AbortSignal,
    priority: number,
): Promise<FilterCacheEntry> {
    if (priority > bake.priority) {
        bake.priority = priority;
        const request = bake.imageRequest as unknown as { updatePriority?: (value: number) => void } | undefined;
        request?.updatePriority?.(priority);
    }
    return new Promise<FilterCacheEntry>((resolve, reject) => {
        if (signal.aborted) {
            reject(abortError(signal.reason));
            return;
        }
        const consumer: BakeConsumer = { aborted: false, priority, reject };
        const cleanup = () => {
            signal.removeEventListener('abort', handleAbort);
        };
        const handleAbort = () => {
            if (consumer.aborted) return;
            consumer.aborted = true;
            bake.consumers.delete(consumer);
            cleanup();
            reject(abortError(signal.reason));
            if (bake.consumers.size === 0) {
                bake.cancelled = true;
                bake.controller.abort(abortError(signal.reason));
                try {
                    bake.imageRequest?.abortRequest(abortError(signal.reason));
                } catch {
                    // Ignore abort races.
                }
                if (inflightBakes.get(bake.key) === bake) {
                    inflightBakes.delete(bake.key);
                }
            }
        };
        bake.consumers.add(consumer);
        signal.addEventListener('abort', handleAbort, { once: true });
        bake.promise.then(
            (entry) => {
                if (consumer.aborted) return;
                cleanup();
                bake.consumers.delete(consumer);
                resolve(entry);
            },
            (error) => {
                if (consumer.aborted) return;
                cleanup();
                bake.consumers.delete(consumer);
                reject(error);
            },
        );
    });
}

export function requestFilterBake(
    key: string,
    inputSrc: string,
    customFilter: ReaderCustomFilterLike,
    targetWidth: number,
    targetHeight: number,
    priority: number,
    signal: AbortSignal,
): Promise<FilterCacheEntry> {
    const existing = inflightBakes.get(key);
    if (existing) return joinInflightBake(existing, signal, priority);
    const bake = createInflightBake(key, inputSrc, customFilter, targetWidth, targetHeight, priority);
    return joinInflightBake(bake, signal, priority);
}

function updateInflightPriority(key: string, priority: number): void {
    const bake = inflightBakes.get(key);
    if (!bake || priority <= bake.priority) return;
    bake.priority = priority;
    const request = bake.imageRequest as unknown as { updatePriority?: (value: number) => void } | undefined;
    request?.updatePriority?.(priority);
}

export interface UseReaderImageFilterOptions {
    src: string;
    customFilter: ReaderCustomFilterLike;
    targetWidth: number;
    targetHeight: number;
    enabled: boolean;
    priority?: number;
    autoCropPending?: boolean;
}

export interface UseReaderImageFilterResult {
    src: string;
    bakedSrc?: string;
    advancedActive: boolean;
    pending: boolean;
    renderer: FilterRendererKind | null;
}

/**
 * React glue used by ReaderPage. The returned `src` is either the previous
 * baked blob URL for the same page or the original resolved page URL while a
 * new bake is in flight, so switching a slider never flashes an empty page.
 */
export function useReaderImageFilter(options: UseReaderImageFilterOptions): UseReaderImageFilterResult {
    ensureReaderImageFilterService();
    const resolvedSrc = useReaderPageURL(options.src);
    const mangaFilter = options.customFilter?.mangaFilter;
    const signature = getMangaFilterSignature(options.customFilter);
    const targetWidth = Math.max(1, Math.round(options.targetWidth || 0));
    const targetHeight = Math.max(1, Math.round(options.targetHeight || 0));
    const priority = Number.isFinite(options.priority) ? options.priority! : 0;
    const priorityRef = useRef(priority);
    priorityRef.current = priority;
    const autoCropPending = Boolean(options.autoCropPending);
    const advancedActive = Boolean(
        options.enabled && mangaFilter && hasActiveAdvancedFilter(mangaFilter),
    );
    const active = advancedActive && Boolean(resolvedSrc) && targetWidth > 1 && targetHeight > 1;
    const cacheKey = active
        ? buildFilterCacheKey(resolvedSrc, signature, targetWidth, targetHeight)
        : '';

    const [display, setDisplay] = useState<{ key: string; url: string; source: string } | undefined>();
    const [pending, setPending] = useState(false);
    const [renderer, setRenderer] = useState<FilterRendererKind | null>(null);
    const prevRequestRef = useRef<{ src: string; signature: string } | null>(null);

    useEffect(() => {
        if (!active) {
            setPending(false);
            return;
        }
        if (autoCropPending) return;
        const cached = touchFilterCache(cacheKey);
        if (!cached) return;
        setDisplay({ key: cacheKey, url: cached.url, source: resolvedSrc });
        setRenderer(cached.renderer);
        setPending(false);
    }, [active, autoCropPending, cacheKey, resolvedSrc]);

    useEffect(() => {
        if (!active) {
            prevRequestRef.current = null;
            return;
        }
        if (autoCropPending) return;
        const debounceMs = resolveFilterBakeDebounceMs(prevRequestRef.current, resolvedSrc, signature);
        prevRequestRef.current = { src: resolvedSrc, signature };
        if (peekFilterCache(cacheKey)) return;
        let cancelled = false;
        const controller = new AbortController();
        let retries = 0;
        let debounceTimer: number | undefined;
        let retryTimer: number | undefined;
        setPending(true);

        const start = () => {
            if (cancelled) return;
            requestFilterBake(
                cacheKey,
                resolvedSrc,
                options.customFilter,
                targetWidth,
                targetHeight,
                priorityRef.current,
                controller.signal,
            ).then(
                (entry) => {
                    if (cancelled) return;
                    setDisplay({ key: cacheKey, url: entry.url, source: resolvedSrc });
                    setRenderer(entry.renderer);
                    setPending(false);
                },
                (error) => {
                    if (cancelled || isAbortError(error)) return;
                    // Transient GPU/network blips should not leave the page
                    // permanently stuck on the CSS fast path. Retry with a
                    // short backoff, then give up until the inputs change.
                    if (retries < FILTER_BAKE_MAX_RETRIES) {
                        retries += 1;
                        retryTimer = window.setTimeout(start, FILTER_BAKE_RETRY_MS * retries);
                        return;
                    }
                    setPending(false);
                },
            );
        };

        if (debounceMs > 0) {
            debounceTimer = window.setTimeout(start, debounceMs);
        } else {
            start();
        }

        return () => {
            cancelled = true;
            if (debounceTimer !== undefined) window.clearTimeout(debounceTimer);
            if (retryTimer !== undefined) window.clearTimeout(retryTimer);
            controller.abort(abortError('Reader page filter re-requested'));
        };
    }, [active, autoCropPending, cacheKey, resolvedSrc, signature, targetWidth, targetHeight]);

    useEffect(() => {
        if (!active) return;
        updateInflightPriority(cacheKey, priority);
    }, [active, cacheKey, priority]);

    const cachedNow = active ? peekFilterCache(cacheKey) : undefined;
    const retained =
        active && display && display.source === resolvedSrc && peekFilterCache(display.key)?.url === display.url
            ? display.url
            : undefined;
    const bakedSrc = cachedNow?.url ?? retained;

    useEffect(() => {
        if (!bakedSrc) return undefined;
        pinUrl(bakedSrc);
        return () => unpinUrl(bakedSrc);
    }, [bakedSrc]);

    if (!active) {
        return { src: resolvedSrc, bakedSrc: undefined, advancedActive: false, pending: false, renderer: null };
    }

    return {
        src: bakedSrc ?? resolvedSrc,
        bakedSrc,
        advancedActive: true,
        pending,
        renderer: cachedNow?.renderer ?? renderer,
    };
}

let viewportMetrics: ReaderFilterViewport | undefined;
let viewportRefreshTimer: number | undefined;
let viewportDprQuery: MediaQueryList | undefined;
let viewportListening = false;
const viewportSubscribers = new Set<(metrics: ReaderFilterViewport) => void>();

function readViewportMetrics(): ReaderFilterViewport {
    if (typeof window === 'undefined') {
        return { width: 1, height: 1, devicePixelRatio: 1, pinchZoomed: false };
    }
    return {
        width: Math.max(1, window.innerWidth),
        height: Math.max(1, window.innerHeight),
        devicePixelRatio: window.devicePixelRatio || 1,
        pinchZoomed: isPinchZoomedScale(window.visualViewport?.scale ?? 1),
    };
}

function publishViewportMetrics(): void {
    const next = readViewportMetrics();
    if (isReaderFilterViewportEqual(viewportMetrics, next)) return;
    viewportMetrics = next;
    for (const subscriber of viewportSubscribers) subscriber(next);
}

function scheduleViewportRefresh(): void {
    if (typeof window === 'undefined') return;
    window.clearTimeout(viewportRefreshTimer);
    viewportRefreshTimer = window.setTimeout(publishViewportMetrics, VIEWPORT_REFRESH_DEBOUNCE_MS);
}

function watchViewportDpr(): void {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return;
    viewportDprQuery?.removeEventListener?.('change', handleViewportDprChange);
    viewportDprQuery = window.matchMedia(`(resolution: ${window.devicePixelRatio || 1}dppx)`);
    viewportDprQuery.addEventListener?.('change', handleViewportDprChange);
}

function handleViewportDprChange(): void {
    scheduleViewportRefresh();
    watchViewportDpr();
}

function startViewportListening(): void {
    if (viewportListening || typeof window === 'undefined') return;
    viewportListening = true;
    window.addEventListener('resize', scheduleViewportRefresh);
    window.addEventListener('orientationchange', scheduleViewportRefresh);
    window.visualViewport?.addEventListener('resize', scheduleViewportRefresh);
    watchViewportDpr();
}

function stopViewportListening(): void {
    if (!viewportListening || typeof window === 'undefined') return;
    viewportListening = false;
    window.removeEventListener('resize', scheduleViewportRefresh);
    window.removeEventListener('orientationchange', scheduleViewportRefresh);
    window.visualViewport?.removeEventListener('resize', scheduleViewportRefresh);
    viewportDprQuery?.removeEventListener?.('change', handleViewportDprChange);
    viewportDprQuery = undefined;
    window.clearTimeout(viewportRefreshTimer);
    viewportRefreshTimer = undefined;
    viewportMetrics = undefined;
}

/**
 * Debounced, shared viewport/DPR metrics. All mounted pages subscribe to a
 * single set of listeners so a 120-page strip does not register 120 resize
 * handlers. Re-baking is triggered 100ms after the browser settles.
 */
export function useReaderFilterViewport(): ReaderFilterViewport {
    const [metrics, setMetrics] = useState<ReaderFilterViewport>(
        () => viewportMetrics ?? readViewportMetrics(),
    );
    useEffect(() => {
        const update = (next: ReaderFilterViewport) => setMetrics(next);
        viewportSubscribers.add(update);
        startViewportListening();
        const current = viewportMetrics ?? readViewportMetrics();
        viewportMetrics = current;
        setMetrics((prev) => (isReaderFilterViewportEqual(prev, current) ? prev : current));
        return () => {
            viewportSubscribers.delete(update);
            if (viewportSubscribers.size === 0) stopViewportListening();
        };
    }, []);
    return metrics;
}

export interface SafeAreaFlags {
    top?: boolean;
    right?: boolean;
    bottom?: boolean;
    left?: boolean;
}

export interface SafeAreaOffsets {
    horizontal: number;
    vertical: number;
}

/**
 * Resolves the CSS `env(safe-area-inset-*)` values that upstream
 * `getSafeAreaInsets()` enables into numeric CSS pixels for the bake budget.
 * Results are cached per viewport size so a 120-page strip performs one probe
 * instead of one layout-forcing probe per mounted page.
 */
let safeAreaCacheKey = '';
let safeAreaCache: SafeAreaOffsets = { horizontal: 0, vertical: 0 };

export function measureSafeAreaInsets(flags: SafeAreaFlags | undefined): SafeAreaOffsets {
    if (!flags || typeof document === 'undefined' || !document.body) {
        return { horizontal: 0, vertical: 0 };
    }
    if (!flags.top && !flags.right && !flags.bottom && !flags.left) {
        return { horizontal: 0, vertical: 0 };
    }
    const viewportKey =
        typeof window === 'undefined' ? '' : `${window.innerWidth}x${window.innerHeight}`;
    const cacheKey = `${Number(Boolean(flags.top))}${Number(Boolean(flags.right))}${Number(
        Boolean(flags.bottom),
    )}${Number(Boolean(flags.left))}|${viewportKey}`;
    if (cacheKey === safeAreaCacheKey) return safeAreaCache;
    const probe = document.createElement('div');
    probe.setAttribute('aria-hidden', 'true');
    probe.style.cssText =
        'position:fixed;left:-9999px;top:-9999px;width:0;height:0;visibility:hidden;pointer-events:none;';
    probe.style.paddingTop = flags.top ? 'env(safe-area-inset-top, 0px)' : '0px';
    probe.style.paddingRight = flags.right ? 'env(safe-area-inset-right, 0px)' : '0px';
    probe.style.paddingBottom = flags.bottom ? 'env(safe-area-inset-bottom, 0px)' : '0px';
    probe.style.paddingLeft = flags.left ? 'env(safe-area-inset-left, 0px)' : '0px';
    document.body.appendChild(probe);
    const computed = getComputedStyle(probe);
    const read = (value: string) => {
        const numeric = parseFloat(value);
        return Number.isFinite(numeric) ? Math.max(0, numeric) : 0;
    };
    const top = read(computed.paddingTop);
    const right = read(computed.paddingRight);
    const bottom = read(computed.paddingBottom);
    const left = read(computed.paddingLeft);
    probe.remove();
    safeAreaCacheKey = cacheKey;
    safeAreaCache = { horizontal: right + left, vertical: top + bottom };
    return safeAreaCache;
}
