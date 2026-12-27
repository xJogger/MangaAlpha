/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// CH-19: Preload sliding window with overlap-zone in-flight reuse, independent
// visible-page reference counting (pin/unpin) exempt from LRU/memory eviction,
// and narrow-enum terminal failure state preventing implicit retry loops.
// INVARIANT(§6.3, §6.7)

export type PageLoadStatus = 'idle' | 'loading' | 'ready' | 'failed';

export interface PageLoadResult {
    url: string;
    cleanup?: () => void;
}

export type PageSlotLoader = (key: string, signal: AbortSignal) => Promise<PageLoadResult>;

export interface PageSlotSnapshot {
    key: string;
    status: PageLoadStatus;
    url?: string;
    error?: unknown;
    pinned: boolean;
    pinCount: number;
}

export interface WindowSlideReport {
    abortedKeys: string[];
    reusedKeys: string[];
    startedKeys: string[];
    skippedFailedKeys: string[];
    cachedKeys: string[];
    clearedFailedKeys: string[];
    evictedKeys: string[];
}

interface PageInFlightTask {
    controller: AbortController;
    promise: Promise<string>;
}

interface PageSlotEntry {
    key: string;
    status: PageLoadStatus;
    url?: string;
    error?: unknown;
    inFlight?: PageInFlightTask;
    cleanup?: () => void;
    deferredCleanup?: boolean;
}

export interface PreloadWindowOptions {
    maxCacheEntries?: number;
}

export const DEFAULT_PRELOAD_CACHE_LIMIT = 24;

export function isPreloadWindowKey(key: string | null | undefined): boolean {
    if (!key) return false;
    return !key.startsWith('blob:') && !key.startsWith('data:');
}

function isAbortLikeError(err: unknown): boolean {
    return Boolean(
        err &&
            typeof err === 'object' &&
            ((err as { name?: string }).name === 'AbortError' ||
                (err as { message?: string }).message === 'Page slid out of preload window'),
    );
}

/**
 * Computes clamped 0-based page indices for a sliding preload window around the
 * active page (and optional secondary spread page in double-page mode).
 */
export function computePreloadWindowIndices(
    currentIndex: number,
    totalPages: number,
    options: { behind?: number; ahead?: number; secondaryIndex?: number } = {},
): number[] {
    const total = Math.max(0, Math.floor(totalPages));
    if (total === 0) return [];
    const cur = Math.min(total - 1, Math.max(0, Math.floor(currentIndex)));
    const behind = Math.max(0, Math.floor(options.behind ?? 1));
    const ahead = Math.max(0, Math.floor(options.ahead ?? 3));
    const indices = new Set<number>();
    const start = Math.max(0, cur - behind);
    const end = Math.min(total - 1, cur + ahead);
    for (let i = start; i <= end; i += 1) indices.add(i);
    if (
        typeof options.secondaryIndex === 'number' &&
        Number.isSafeInteger(options.secondaryIndex) &&
        options.secondaryIndex >= 0 &&
        options.secondaryIndex < total
    ) {
        indices.add(options.secondaryIndex);
    }
    return Array.from(indices).sort((a, b) => a - b);
}

/**
 * Pure controller managing page preload window transitions, independent visible
 * page pinning, LRU/memory eviction protection, and terminal failure states.
 */
export class ReaderPreloadWindowController {
    private readonly maxCacheEntries: number;

    private readonly entries = new Map<string, PageSlotEntry>();

    private readonly pinCounts = new Map<string, number>();

    private readonly deferredCleanups = new Map<string, () => void>();

    private activeWindowKeys = new Set<string>();

    constructor(options: PreloadWindowOptions = {}) {
        const rawMax = options.maxCacheEntries ?? DEFAULT_PRELOAD_CACHE_LIMIT;
        this.maxCacheEntries = Math.max(1, Math.floor(Number.isFinite(rawMax) ? rawMax : DEFAULT_PRELOAD_CACHE_LIMIT));
    }

    public getPinCount(key: string): number {
        return key ? (this.pinCounts.get(key) ?? 0) : 0;
    }

    public isPinned(key: string): boolean {
        return this.getPinCount(key) > 0;
    }

    public pinPage(key: string): number {
        if (!isPreloadWindowKey(key)) return 0;
        const next = (this.pinCounts.get(key) ?? 0) + 1;
        this.pinCounts.set(key, next);
        this.touchLru(key);
        return next;
    }

    public unpinPage(key: string): number {
        if (!isPreloadWindowKey(key)) return 0;
        const current = this.pinCounts.get(key) ?? 0;
        if (current <= 1) {
            this.pinCounts.delete(key);
            const deferred = this.deferredCleanups.get(key);
            if (deferred) {
                this.deferredCleanups.delete(key);
                this.safeRunCleanup(deferred);
            }
            const entry = this.entries.get(key);
            if (entry?.deferredCleanup) {
                this.entries.delete(key);
                this.safeRunCleanup(entry.cleanup);
            } else {
                this.evictIfNeeded();
            }
            return 0;
        }
        const next = current - 1;
        this.pinCounts.set(key, next);
        return next;
    }

    public getPageState(key: string): PageSlotSnapshot {
        const entry = this.entries.get(key);
        const pinCount = this.getPinCount(key);
        return {
            key,
            status: entry?.status ?? 'idle',
            url: entry?.status === 'ready' ? entry.url : undefined,
            error: entry?.status === 'failed' ? entry.error : undefined,
            pinned: pinCount > 0,
            pinCount,
        };
    }

    public getInFlightPromise(key: string): Promise<string> | undefined {
        const entry = this.entries.get(key);
        return entry?.status === 'loading' ? entry.inFlight?.promise : undefined;
    }

    public getCachedKeys(): string[] {
        const out: string[] = [];
        for (const [key, entry] of this.entries) {
            if (entry.status === 'ready') out.push(key);
        }
        return out;
    }

    public updateWindow(nextKeys: Iterable<string>, loader: PageSlotLoader): WindowSlideReport {
        const nextSet = new Set<string>();
        for (const raw of nextKeys) {
            if (isPreloadWindowKey(raw)) nextSet.add(raw);
        }

        const report: WindowSlideReport = {
            abortedKeys: [],
            reusedKeys: [],
            startedKeys: [],
            skippedFailedKeys: [],
            cachedKeys: [],
            clearedFailedKeys: [],
            evictedKeys: [],
        };

        // 1. Cancel ONLY in-flight requests that slid outside the new window,
        // and reset terminal failures for pages that left the window so re-entry reloads.
        for (const oldKey of this.activeWindowKeys) {
            if (nextSet.has(oldKey)) continue;
            const entry = this.entries.get(oldKey);
            if (!entry) continue;
            if (entry.status === 'loading' && entry.inFlight && !this.isPinned(oldKey)) {
                const task = entry.inFlight;
                entry.inFlight = undefined;
                entry.status = 'idle';
                entry.error = undefined;
                task.controller.abort(new DOMException('Page slid out of preload window', 'AbortError'));
                report.abortedKeys.push(oldKey);
            } else if (entry.status === 'failed') {
                this.entries.delete(oldKey);
                report.clearedFailedKeys.push(oldKey);
            }
        }

        this.activeWindowKeys = nextSet;

        // 2. Preserve overlap zone tasks/cache; never implicitly retry terminal failed entries.
        for (const key of nextSet) {
            const existing = this.entries.get(key);
            if (existing?.status === 'loading' && existing.inFlight) {
                this.touchLru(key);
                report.reusedKeys.push(key);
                continue;
            }
            if (existing?.status === 'ready') {
                this.touchLru(key);
                report.cachedKeys.push(key);
                continue;
            }
            if (existing?.status === 'failed') {
                report.skippedFailedKeys.push(key);
                continue;
            }
            this.startLoad(key, loader);
            report.startedKeys.push(key);
        }

        report.evictedKeys = this.evictIfNeeded();
        return report;
    }

    public retryPage(key: string, loader: PageSlotLoader): Promise<string> | null {
        if (!isPreloadWindowKey(key)) return null;
        const existing = this.entries.get(key);
        if (existing?.status === 'loading' && existing.inFlight) {
            return existing.inFlight.promise;
        }
        if (existing?.status === 'ready' && existing.url) {
            this.touchLru(key);
            return Promise.resolve(existing.url);
        }
        return this.startLoad(key, loader);
    }

    public markFailed(key: string, error?: unknown): void {
        if (!isPreloadWindowKey(key)) return;
        const existing = this.entries.get(key);
        if (existing?.status === 'loading' && existing.inFlight) {
            return;
        }
        if (existing?.status === 'ready') {
            return;
        }
        this.entries.set(key, { key, status: 'failed', error });
    }

    public markReady(key: string, url: string, cleanup?: () => void): void {
        if (!isPreloadWindowKey(key) || !url) {
            this.safeRunCleanup(cleanup);
            return;
        }
        const existing = this.entries.get(key);
        if (existing?.status === 'loading' && existing.inFlight) {
            this.safeRunCleanup(cleanup);
            return;
        }
        if (existing?.status === 'ready') {
            if (existing.url === url) {
                if (!existing.cleanup && cleanup) {
                    existing.cleanup = cleanup;
                } else if (existing.cleanup && cleanup && cleanup !== existing.cleanup) {
                    this.safeRunCleanup(cleanup);
                }
                this.touchLru(key);
                return;
            }
            // Do not allow an unowned transient caller (without a cleanup lease) to
            // overwrite or destroy a window-owned entry's cleanup lease.
            if (existing.cleanup && !cleanup) {
                this.touchLru(key);
                return;
            }
            // Never cache unowned transient blob: URLs whose lifetime belongs to another component.
            if (url.startsWith('blob:') && !cleanup) {
                this.touchLru(key);
                return;
            }
            this.releaseOrDeferCleanup(key, existing.cleanup);
            this.entries.delete(key);
            this.entries.set(key, { key, status: 'ready', url, cleanup });
            this.evictIfNeeded();
            return;
        }
        // Never store an unowned transient blob: URL that would dangle once the caller unmounts.
        if (url.startsWith('blob:') && !cleanup) {
            if (existing?.status === 'failed') {
                this.entries.delete(key);
            }
            return;
        }
        this.entries.delete(key);
        this.entries.set(key, { key, status: 'ready', url, cleanup });
        this.evictIfNeeded();
    }

    public clearFailed(key: string): void {
        if (!key) return;
        const existing = this.entries.get(key);
        if (existing?.status === 'failed') {
            this.entries.delete(key);
        }
    }

    public clearAllFailed(): void {
        for (const [key, entry] of Array.from(this.entries.entries())) {
            if (entry.status === 'failed') {
                this.entries.delete(key);
            }
        }
    }

    public evictIfNeeded(targetLimit = this.maxCacheEntries): string[] {
        const limit = Math.max(0, Math.floor(targetLimit));
        let readyCount = 0;
        for (const entry of this.entries.values()) {
            if (entry.status === 'ready') readyCount += 1;
        }
        if (readyCount <= limit) return [];

        const evicted: string[] = [];
        for (const [key, entry] of this.entries) {
            if (readyCount <= limit) break;
            if (entry.status !== 'ready') continue;
            // Visible pinned pages are strictly exempt from eviction.
            if (this.isPinned(key)) continue;
            this.entries.delete(key);
            this.safeRunCleanup(entry.cleanup);
            evicted.push(key);
            readyCount -= 1;
        }
        return evicted;
    }

    /**
     * Memory-pressure trim: evicts all unpinned cached pages while strictly
     * preserving every pinned visible page (including both pages in double-page mode).
     */
    public evictUnderMemoryPressure(): string[] {
        return this.evictIfNeeded(0);
    }

    public clear(): void {
        this.activeWindowKeys.clear();
        for (const [key, entry] of Array.from(this.entries.entries())) {
            if (entry.status === 'loading' && entry.inFlight) {
                const task = entry.inFlight;
                entry.inFlight = undefined;
                if (!this.isPinned(key)) {
                    task.controller.abort(new DOMException('Preload cache cleared', 'AbortError'));
                }
            }
            if (this.isPinned(key)) {
                entry.deferredCleanup = true;
                if (entry.cleanup) {
                    const prev = this.deferredCleanups.get(key);
                    const nextCleanup = entry.cleanup;
                    this.deferredCleanups.set(key, () => {
                        prev?.();
                        nextCleanup();
                    });
                    entry.cleanup = undefined;
                }
                this.entries.delete(key);
            } else {
                this.entries.delete(key);
                this.safeRunCleanup(entry.cleanup);
            }
        }
    }

    private touchLru(key: string): void {
        const entry = this.entries.get(key);
        if (!entry) return;
        this.entries.delete(key);
        this.entries.set(key, entry);
    }

    private startLoad(key: string, loader: PageSlotLoader): Promise<string> {
        const controller = new AbortController();
        const entry: PageSlotEntry = {
            key,
            status: 'loading',
            url: undefined,
            error: undefined,
        };

        let rawPromise: Promise<PageLoadResult>;
        try {
            rawPromise = Promise.resolve(loader(key, controller.signal));
        } catch (err) {
            rawPromise = Promise.reject(err);
        }

        const promise = rawPromise.then(
            (result) => {
                if (this.entries.get(key) !== entry || entry.inFlight?.controller !== controller || controller.signal.aborted) {
                    this.safeRunCleanup(result?.cleanup);
                    throw new DOMException('Page slid out of preload window', 'AbortError');
                }
                entry.status = 'ready';
                entry.url = result.url;
                entry.cleanup = result.cleanup;
                entry.error = undefined;
                entry.inFlight = undefined;
                this.touchLru(key);
                this.evictIfNeeded();
                return result.url;
            },
            (err) => {
                if (this.entries.get(key) === entry && entry.inFlight?.controller === controller) {
                    entry.inFlight = undefined;
                    if (controller.signal.aborted || isAbortLikeError(err)) {
                        entry.status = 'idle';
                        entry.error = undefined;
                    } else {
                        entry.status = 'failed';
                        entry.error = err;
                    }
                }
                throw err;
            },
        );
        // Prevent unhandled rejection noise for background prefetch tasks.
        promise.catch(() => {});

        entry.inFlight = { controller, promise };
        this.entries.delete(key);
        this.entries.set(key, entry);
        return promise;
    }

    private releaseOrDeferCleanup(key: string, cleanup?: () => void): void {
        if (!cleanup) return;
        if (this.isPinned(key)) {
            const prev = this.deferredCleanups.get(key);
            this.deferredCleanups.set(
                key,
                prev
                    ? () => {
                          this.safeRunCleanup(prev);
                          this.safeRunCleanup(cleanup);
                      }
                    : cleanup,
            );
            return;
        }
        this.safeRunCleanup(cleanup);
    }

    private safeRunCleanup(cleanup?: () => void): void {
        if (!cleanup) return;
        try {
            cleanup();
        } catch {
            // Ignore cleanup errors on already-revoked resources.
        }
    }
}

export interface RequestImageLike {
    response: Promise<string>;
    abortRequest: (reason?: any) => void;
    cleanup: () => void;
    fromCache: boolean;
    updatePriority?: (priority: number) => void;
}

export type RequestImageFn = (
    url: string,
    options?: { priority?: number; shouldDecode?: boolean },
) => Promise<RequestImageLike>;

/**
 * Bridges `ReaderPreloadWindowController` onto `requestManager.requestImage`
 * (backed by `ImageSingleflight`) so slid-out background prefetches abort only
 * their own consumer while overlapping requests share a single in-flight Promise.
 */
export function createPreloadSlotLoader(
    requestImage: RequestImageFn,
    options: { priority?: number; shouldDecode?: boolean } = {},
): PageSlotLoader {
    const priority = options.priority ?? 1;
    const shouldDecode = options.shouldDecode ?? true;
    return async (url: string, signal: AbortSignal): Promise<PageLoadResult> => {
        if (signal.aborted) {
            throw new DOMException('Page slid out of preload window', 'AbortError');
        }
        const req = await requestImage(url, { priority, shouldDecode });
        const onAbort = () => {
            void req.response.catch(() => {});
            req.cleanup();
            req.abortRequest(new DOMException('Page slid out of preload window', 'AbortError'));
        };
        if (signal.aborted) {
            onAbort();
            throw new DOMException('Page slid out of preload window', 'AbortError');
        }
        signal.addEventListener('abort', onAbort, { once: true });
        try {
            const resolvedUrl = await req.response;
            signal.removeEventListener('abort', onAbort);
            if (signal.aborted) {
                req.cleanup();
                throw new DOMException('Page slid out of preload window', 'AbortError');
            }
            return {
                url: resolvedUrl,
                cleanup: () => req.cleanup(),
            };
        } catch (err) {
            signal.removeEventListener('abort', onAbort);
            req.cleanup();
            throw err;
        }
    };
}

export interface ViewportObserverLike {
    observe(target: Element): void;
    disconnect(): void;
}

export type ViewportObserverCtor = new (
    callback: (entries: ReadonlyArray<{ isIntersecting: boolean }>) => void,
) => ViewportObserverLike;

/**
 * Attaches an `IntersectionObserver` to a persistently mounted page element
 * (such as `<img>`, NEVER a transient loading spinner) and symmetrically calls
 * `pinPage`/`unpinPage` strictly while the element intersects the viewport.
 */
export function attachViewportPinObserver(
    element: Element | null | undefined,
    keys: ReadonlyArray<string>,
    controller: ReaderPreloadWindowController = readerPreloadWindow,
    ObserverCtor: ViewportObserverCtor | undefined =
        typeof IntersectionObserver === 'function' ? IntersectionObserver : undefined,
    onVisibilityChange?: (isIntersecting: boolean) => void,
): () => void {
    const uniqueKeys = Array.from(new Set(keys.filter((k) => isPreloadWindowKey(k))));
    if (!element || uniqueKeys.length === 0 || !ObserverCtor) {
        return () => {};
    }
    let pinned = false;
    const applyPinState = (nextPinned: boolean) => {
        if (nextPinned === pinned) return;
        pinned = nextPinned;
        for (const key of uniqueKeys) {
            if (pinned) controller.pinPage(key);
            else controller.unpinPage(key);
        }
        onVisibilityChange?.(pinned);
    };
    const observer = new ObserverCtor((entries) => {
        const latest = entries[entries.length - 1];
        if (latest) applyPinState(Boolean(latest.isIntersecting));
    });
    observer.observe(element);
    return () => {
        observer.disconnect();
        applyPinState(false);
    };
}

export const readerPreloadWindow = new ReaderPreloadWindowController();

export function isReaderPagePinned(key: string): boolean {
    return readerPreloadWindow.isPinned(key);
}
