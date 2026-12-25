/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

export interface SingleflightImageRequest {
    response: Promise<string>;
    abortRequest: (reason?: any) => void;
    cleanup: () => void;
    fromCache: boolean;
    updatePriority?: (priority: number) => void;
}

declare global {
    interface MangaAlphaReaderDiagSnapshot {
        readonly activeTextures: number;
        readonly activeFramebuffers: number;
        readonly unclosedImageBitmaps: number;
        readonly pinnedBlobUrls: number;
        readonly cachedBlobUrls: number;
        readonly wasmMemoryBytes: number;
    }

    interface MangaAlphaReaderDiag extends MangaAlphaReaderDiagSnapshot {
        (): MangaAlphaReaderDiagSnapshot;
        readonly snapshot: () => MangaAlphaReaderDiagSnapshot;
    }

    interface Window {
        __MA_READER_DIAG__?: MangaAlphaReaderDiag;
    }
}

interface ReaderDiagProviders {
    activeTextures: () => number;
    activeFramebuffers: () => number;
    unclosedImageBitmaps: () => number;
    cachedBlobUrls: () => number;
    wasmMemoryBytes: () => number;
    pinnedBlobCollectors: Set<() => Iterable<string>>;
}

const READER_DIAG_PROVIDERS_SYM = Symbol.for('mangaalpha.readerDiagProviders');
const activeSingleflightBlobUrls = new Map<string, number>();

function ensureReaderDiagProviders(): ReaderDiagProviders | null {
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

function trackSingleflightBlobUrl(url: string): void {
    activeSingleflightBlobUrls.set(url, (activeSingleflightBlobUrls.get(url) ?? 0) + 1);
}

function untrackSingleflightBlobUrl(url: string): void {
    const count = activeSingleflightBlobUrls.get(url);
    if (!count) return;
    if (count > 1) {
        activeSingleflightBlobUrls.set(url, count - 1);
    } else {
        activeSingleflightBlobUrls.delete(url);
    }
}

function collectSingleflightPinnedBlobUrls(): Iterable<string> {
    return activeSingleflightBlobUrls.keys();
}

export interface SingleflightImageOptions {
    priority?: number;
    shouldDecode?: boolean;
    disableCors?: boolean;
    useFetchApi?: boolean;
}

interface SingleflightConsumer {
    aborted: boolean;
    cleaned: boolean;
    priority?: number;
    rejectResponse: (reason?: unknown) => void;
}

interface InFlightImageEntry {
    key: string;
    consumers: Set<SingleflightConsumer>;
    underlying?: SingleflightImageRequest;
    underlyingPromise: Promise<SingleflightImageRequest>;
    response: Promise<string>;
    fromCache: boolean;
    settled: boolean;
    abortedUnderlying: boolean;
    cleanedUnderlying: boolean;
    decoded: boolean;
    resolvedBlobUrl?: string;
    lastAbortReason?: unknown;
}

function canonicalizeFlightUrl(url: string): string {
    try {
        const origin =
            typeof window !== 'undefined' && window.location?.origin
                ? window.location.origin
                : 'http://localhost';
        return new URL(url, origin).href;
    } catch {
        return url;
    }
}

// Deduplicates concurrent per-page image loads and prefetches into a single HTTP stream;
// aborting one consumer (e.g. prefetch cancel) never aborts the active displayed page.
// INVARIANT(§6.3)
export class ImageSingleflight {
    private readonly inFlight = new Map<string, InFlightImageEntry>();

    public get inFlightCount(): number {
        return this.inFlight.size;
    }

    public async request(
        url: string,
        options: SingleflightImageOptions,
        startUnderlying: () => Promise<SingleflightImageRequest>,
        decodeImage?: (resolvedUrl: string) => Promise<string>,
    ): Promise<SingleflightImageRequest> {
        if (!url || url.startsWith('blob:') || url.startsWith('data:')) {
            return startUnderlying();
        }

        const flightKey = `${canonicalizeFlightUrl(url)}|cors:${options.disableCors ? 1 : 0}|fetch:${options.useFetchApi ? 1 : 0}`;
        let entry = this.inFlight.get(flightKey);

        if (!entry) {
            let resolveShared!: (value: string) => void;
            let rejectShared!: (reason?: unknown) => void;
            const sharedResponse = new Promise<string>((resolve, reject) => {
                resolveShared = resolve;
                rejectShared = reject;
            });
            // Avoid unhandled rejection when every subscriber aborts individually before settlement.
            sharedResponse.catch(() => {});

            const created: InFlightImageEntry = {
                key: flightKey,
                consumers: new Set<SingleflightConsumer>(),
                underlyingPromise: Promise.resolve() as unknown as Promise<SingleflightImageRequest>,
                response: sharedResponse,
                fromCache: false,
                settled: false,
                abortedUnderlying: false,
                cleanedUnderlying: false,
                decoded: Boolean(options.shouldDecode),
            };
            // Register synchronously before any await so concurrent callers in the same tick share one request.
            this.inFlight.set(flightKey, created);
            entry = created;

            let startedPromise: Promise<SingleflightImageRequest>;
            try {
                startedPromise = startUnderlying();
            } catch (err) {
                startedPromise = Promise.reject(err);
            }
            created.underlyingPromise = startedPromise;
            startedPromise.catch(() => {});

            startedPromise.then(
                (req) => {
                    created.underlying = req;
                    created.fromCache = req.fromCache;
                    if (created.abortedUnderlying) {
                        void req.response.catch(() => {});
                        req.abortRequest(created.lastAbortReason);
                        this.maybeCleanupUnderlying(created);
                        return;
                    }
                    this.syncPriority(created);
                    req.response.then(
                        (resolvedUrl) => {
                            created.settled = true;
                            if (this.inFlight.get(flightKey) === created) {
                                this.inFlight.delete(flightKey);
                            }
                            if (
                                typeof resolvedUrl === 'string' &&
                                resolvedUrl.startsWith('blob:') &&
                                !created.cleanedUnderlying
                            ) {
                                created.resolvedBlobUrl = resolvedUrl;
                                trackSingleflightBlobUrl(resolvedUrl);
                            }
                            resolveShared(resolvedUrl);
                            this.maybeCleanupUnderlying(created);
                        },
                        (err) => {
                            created.settled = true;
                            if (this.inFlight.get(flightKey) === created) {
                                this.inFlight.delete(flightKey);
                            }
                            rejectShared(err);
                            this.maybeCleanupUnderlying(created);
                        },
                    );
                },
                (err) => {
                    created.settled = true;
                    if (this.inFlight.get(flightKey) === created) {
                        this.inFlight.delete(flightKey);
                    }
                    rejectShared(err);
                },
            );
        }

        let rejectConsumer!: (reason?: unknown) => void;
        const abortPromise = new Promise<never>((_, reject) => {
            rejectConsumer = reject;
        });
        abortPromise.catch(() => {});

        const consumer: SingleflightConsumer = {
            aborted: false,
            cleaned: false,
            priority: options.priority,
            rejectResponse: rejectConsumer,
        };
        entry.consumers.add(consumer);
        if (entry.underlying) {
            this.syncPriority(entry);
        }

        try {
            await entry.underlyingPromise;
        } catch (err) {
            consumer.aborted = true;
            consumer.cleaned = true;
            throw err;
        }

        const needsExtraDecode = Boolean(options.shouldDecode && !entry.decoded && decodeImage);
        const targetResponse = needsExtraDecode
            ? entry.response.then((resolvedUrl) => decodeImage!(resolvedUrl))
            : entry.response;
        const consumerResponse = Promise.race([targetResponse, abortPromise]);

        const flight = entry;
        return {
            response: consumerResponse,
            fromCache: flight.fromCache,
            abortRequest: (reason?: any) => {
                if (consumer.aborted) return;
                consumer.aborted = true;
                const abortErr = reason ?? new DOMException('Image request aborted', 'AbortError');
                consumer.rejectResponse(abortErr);

                if (this.hasActiveConsumer(flight)) {
                    this.syncPriority(flight);
                    return;
                }

                if (!flight.abortedUnderlying) {
                    flight.abortedUnderlying = true;
                    flight.lastAbortReason = abortErr;
                    if (this.inFlight.get(flight.key) === flight) {
                        this.inFlight.delete(flight.key);
                    }
                    if (flight.underlying) {
                        void flight.underlying.response.catch(() => {});
                        flight.underlying.abortRequest(abortErr);
                    }
                }
                this.maybeCleanupUnderlying(flight);
            },
            cleanup: () => {
                if (consumer.cleaned) return;
                consumer.cleaned = true;
                this.maybeCleanupUnderlying(flight);
            },
            updatePriority: (nextPriority: number) => {
                if (consumer.aborted) return;
                consumer.priority = nextPriority;
                this.syncPriority(flight);
            },
        };
    }

    private hasActiveConsumer(entry: InFlightImageEntry): boolean {
        for (const consumer of entry.consumers) {
            if (!consumer.aborted) {
                return true;
            }
        }
        return false;
    }

    private syncPriority(entry: InFlightImageEntry): void {
        const update = entry.underlying?.updatePriority;
        if (!update) return;
        let best: number | undefined;
        for (const consumer of entry.consumers) {
            if (consumer.aborted || consumer.priority === undefined) continue;
            if (best === undefined || consumer.priority > best) {
                best = consumer.priority;
            }
        }
        if (best !== undefined) {
            update(best);
        }
    }

    private maybeCleanupUnderlying(entry: InFlightImageEntry): void {
        if (entry.cleanedUnderlying || !entry.underlying) return;
        for (const consumer of entry.consumers) {
            if (!consumer.cleaned) return;
        }
        if (!entry.settled && !entry.abortedUnderlying) {
            return;
        }
        entry.cleanedUnderlying = true;
        if (entry.resolvedBlobUrl) {
            untrackSingleflightBlobUrl(entry.resolvedBlobUrl);
            entry.resolvedBlobUrl = undefined;
        }
        entry.underlying.cleanup();
    }
}

if (typeof window !== 'undefined') {
    const diagProviders = ensureReaderDiagProviders();
    if (diagProviders) {
        diagProviders.pinnedBlobCollectors.add(collectSingleflightPinnedBlobUrls);
    }
}
