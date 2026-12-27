/*
 * Copyright (C) Contributors to the Suwayomi project
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import { useEffect, useRef, useState, useSyncExternalStore } from 'react';
import { usePrevious } from '@mantine/hooks';
import type { QueuePriority } from '@/lib/Queue.ts';
import { requestManager } from '@/lib/requests/RequestManager.ts';
import { ControlledPromise } from '@/lib/ControlledPromise.ts';
import { defaultPromiseErrorHandler } from '@/lib/DefaultPromiseErrorHandler.ts';
import { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';
import { isReaderPagePinned } from '@/host/ReaderPreloadWindow.ts';

export interface AutoCropBounds {
    left: number;
    top: number;
    width: number;
    height: number;
}

interface LoadedImage {
    img: HTMLImageElement;
    cleanup: () => void;
}

interface PendingCrop {
    controlled: ControlledPromise<string>;
    subscribers: number;
    controller: AbortController;
    aborted: boolean;
    priority?: QueuePriority;
    updatePriority?: (priority: QueuePriority) => void;
}

interface CropSubscription {
    promise: Promise<string>;
    cancel: () => void;
    updatePriority: (priority: QueuePriority) => void;
}

export interface AutoCropPixelHelpers {
    maxCacheSize: number;
    getDetectionDimensions: (width: number, height: number) => { width: number; height: number };
    createDownscaledImageData: (img: CanvasImageSource, width: number, height: number) => ImageData | null;
    detectCropBounds: (imageData: ImageData, width: number, height: number) => AutoCropBounds | null;
    scaleBoundsToOriginal: (
        bounds: AutoCropBounds,
        detectWidth: number,
        detectHeight: number,
        origWidth: number,
        origHeight: number,
    ) => AutoCropBounds | null;
    generateCroppedBlob: (img: CanvasImageSource, bounds: AutoCropBounds) => Promise<Blob | null>;
}

const loadImage = async (
    imageSrc: string,
    signal: AbortSignal,
    priority?: QueuePriority,
    onRequestCreated?: (updatePriority: ((nextPriority: QueuePriority) => void) | undefined) => void,
): Promise<LoadedImage> => {
    if (signal.aborted) {
        throw new DOMException('Reader auto crop aborted', 'AbortError');
    }

    const imageRequest = await requestManager.requestImage(imageSrc, { priority });
    onRequestCreated?.(imageRequest.updatePriority);

    const abortImageRequest = () => {
        void imageRequest.response.catch(() => {});
        imageRequest.cleanup();
        imageRequest.abortRequest(new DOMException('Reader auto crop aborted', 'AbortError'));
    };

    if (signal.aborted) {
        abortImageRequest();
        throw new DOMException('Reader auto crop aborted', 'AbortError');
    }

    signal.addEventListener('abort', abortImageRequest, { once: true });

    let resolvedUrl: string;
    try {
        resolvedUrl = await imageRequest.response;
    } catch (error) {
        signal.removeEventListener('abort', abortImageRequest);
        imageRequest.cleanup();
        throw error;
    }

    if (signal.aborted) {
        signal.removeEventListener('abort', abortImageRequest);
        imageRequest.cleanup();
        throw new DOMException('Reader auto crop aborted', 'AbortError');
    }

    const img = new Image();
    if (!resolvedUrl.startsWith('blob:') && !resolvedUrl.startsWith('data:')) {
        img.crossOrigin = 'anonymous';
    }

    try {
        await new Promise<void>((resolve, reject) => {
            const onAbort = () => {
                img.onload = null;
                img.onerror = null;
                img.src = '';
                reject(new DOMException('Reader auto crop aborted', 'AbortError'));
            };
            const finish = (cb: () => void) => {
                signal.removeEventListener('abort', onAbort);
                cb();
            };
            if (signal.aborted) {
                onAbort();
                return;
            }
            signal.addEventListener('abort', onAbort, { once: true });
            if (img.complete && img.naturalWidth > 0) {
                finish(resolve);
                return;
            }
            img.onload = () => finish(resolve);
            img.onerror = () => finish(() => reject(new Error('Failed to load image for cropping')));
            img.src = resolvedUrl;
            if (img.complete && img.naturalWidth > 0) {
                finish(resolve);
            }
        });
    } catch (error) {
        signal.removeEventListener('abort', abortImageRequest);
        imageRequest.cleanup();
        throw error;
    }

    signal.removeEventListener('abort', abortImageRequest);

    return {
        img,
        cleanup: () => {
            imageRequest.cleanup();
            img.src = '';
        },
    };
};

/**
 * Abortable, reference-counted, priority-aware auto-crop controller that
 * invalidates its blob cache whenever low-bandwidth mode changes.
 */
export function createReaderAutoCropHost(helpers: AutoCropPixelHelpers) {
    const cropCache = new Map<string, string>();
    const pendingCrops = new Map<string, PendingCrop>();
    let cropCacheGeneration = 0;
    const cropCacheListeners = new Set<() => void>();
    const evictionListeners = new Map<string, Set<() => void>>();

    const subscribeCropCache = (listener: () => void): (() => void) => {
        cropCacheListeners.add(listener);
        return () => {
            cropCacheListeners.delete(listener);
        };
    };

    const subscribeSrcEviction = (targetSrc: string, listener: () => void): (() => void) => {
        let listeners = evictionListeners.get(targetSrc);
        if (!listeners) {
            listeners = new Set();
            evictionListeners.set(targetSrc, listeners);
        }
        listeners.add(listener);
        return () => {
            const current = evictionListeners.get(targetSrc);
            if (!current) return;
            current.delete(listener);
            if (current.size === 0) evictionListeners.delete(targetSrc);
        };
    };

    const notifySrcEvicted = (evictedSrc: string): void => {
        const listeners = evictionListeners.get(evictedSrc);
        if (!listeners || listeners.size === 0) return;
        Array.from(listeners).forEach((listener) => listener());
    };

    const getCropCacheGeneration = (): number => cropCacheGeneration;

    const setCropCache = (src: string, resultUrl: string): void => {
        const evictedKeys: string[] = [];
        if (cropCache.has(src)) {
            const oldUrl = cropCache.get(src);
            if (oldUrl && oldUrl !== src && oldUrl !== resultUrl && oldUrl.startsWith('blob:')) {
                URL.revokeObjectURL(oldUrl);
            }
            cropCache.delete(src);
        } else {
            while (cropCache.size >= helpers.maxCacheSize) {
                let oldestKey: string | undefined;
                for (const key of cropCache.keys()) {
                    if (!isReaderPagePinned(key)) {
                        oldestKey = key;
                        break;
                    }
                }
                if (!oldestKey) break;
                const oldestUrl = cropCache.get(oldestKey);
                if (oldestUrl && oldestUrl !== oldestKey && oldestUrl.startsWith('blob:')) {
                    URL.revokeObjectURL(oldestUrl);
                }
                cropCache.delete(oldestKey);
                evictedKeys.push(oldestKey);
            }
        }
        cropCache.set(src, resultUrl);
        for (const evictedKey of evictedKeys) {
            notifySrcEvicted(evictedKey);
        }
    };

    const clearReaderAutoCropCache = (): void => {
        cropCache.forEach((url, src) => {
            if (url !== src && url.startsWith('blob:')) {
                URL.revokeObjectURL(url);
            }
        });
        cropCache.clear();

        pendingCrops.forEach((pending) => {
            pending.aborted = true;
            pending.controller.abort();
            pending.controlled.reject(new DOMException('Reader auto crop cache cleared', 'AbortError'));
        });
        pendingCrops.clear();

        cropCacheGeneration += 1;
        cropCacheListeners.forEach((listener) => listener());
    };

    KomgaHostBridge.subscribeLowBandwidthInvalidation(() => {
        clearReaderAutoCropCache();
    });

    const subscribeCropPageBorders = (imageSrc: string, priority?: QueuePriority): CropSubscription => {
        if (cropCache.has(imageSrc)) {
            const cached = cropCache.get(imageSrc)!;
            cropCache.delete(imageSrc);
            cropCache.set(imageSrc, cached);
            return {
                promise: Promise.resolve(cached),
                cancel: () => {},
                updatePriority: () => {},
            };
        }

        let pending = pendingCrops.get(imageSrc);
        if (pending && !pending.aborted) {
            pending.subscribers += 1;
            if (priority !== undefined && (pending.priority === undefined || priority > pending.priority)) {
                pending.priority = priority;
                pending.updatePriority?.(priority);
            }
        } else {
            const controlled = new ControlledPromise<string>();
            controlled.promise.catch(() => {});
            const controller = new AbortController();
            const created: PendingCrop = {
                controlled,
                subscribers: 1,
                controller,
                aborted: false,
                priority,
            };
            pendingCrops.set(imageSrc, created);
            pending = created;

            (async () => {
                let loadedImage: LoadedImage | null = null;
                const isStillActive = () =>
                    pendingCrops.get(imageSrc) === created && !created.aborted && !controller.signal.aborted;
                const resolveWithFallback = () => {
                    if (isStillActive()) {
                        setCropCache(imageSrc, imageSrc);
                        controlled.resolve(imageSrc);
                    }
                };

                try {
                    loadedImage = await loadImage(imageSrc, controller.signal, created.priority, (updatePriority) => {
                        created.updatePriority = updatePriority;
                        if (created.priority !== undefined) {
                            updatePriority?.(created.priority);
                        }
                    });
                    if (!isStillActive()) return;
                    const { img } = loadedImage;
                    const { naturalWidth: origWidth, naturalHeight: origHeight } = img;
                    const MIN_IMAGE_DIMENSION = 50;
                    if (!origWidth || !origHeight || origWidth < MIN_IMAGE_DIMENSION || origHeight < MIN_IMAGE_DIMENSION) {
                        resolveWithFallback();
                        return;
                    }
                    const { width: detectWidth, height: detectHeight } = helpers.getDetectionDimensions(
                        origWidth,
                        origHeight,
                    );
                    const imageData = helpers.createDownscaledImageData(img, detectWidth, detectHeight);
                    if (!imageData) {
                        resolveWithFallback();
                        return;
                    }
                    const bounds = helpers.detectCropBounds(imageData, detectWidth, detectHeight);
                    if (!bounds) {
                        resolveWithFallback();
                        return;
                    }
                    const scaledBounds = helpers.scaleBoundsToOriginal(
                        bounds,
                        detectWidth,
                        detectHeight,
                        origWidth,
                        origHeight,
                    );
                    if (!scaledBounds) {
                        resolveWithFallback();
                        return;
                    }
                    const blob = await helpers.generateCroppedBlob(img, scaledBounds);
                    if (!blob) {
                        resolveWithFallback();
                        return;
                    }
                    if (!isStillActive()) return;
                    const croppedUrl = URL.createObjectURL(blob);
                    setCropCache(imageSrc, croppedUrl);
                    controlled.resolve(croppedUrl);
                } catch (error) {
                    if (!isStillActive()) controlled.reject(error);
                    else resolveWithFallback();
                } finally {
                    loadedImage?.cleanup();
                    if (pendingCrops.get(imageSrc) === created) {
                        pendingCrops.delete(imageSrc);
                    }
                }
            })().catch(defaultPromiseErrorHandler('ReaderAutoCropService::cropPageBorders'));
        }

        const target = pending;
        let cancelled = false;
        return {
            promise: target.controlled.promise,
            cancel: () => {
                if (cancelled) return;
                cancelled = true;
                target.subscribers = Math.max(0, target.subscribers - 1);
                if (target.subscribers === 0 && pendingCrops.get(imageSrc) === target && !target.aborted) {
                    target.aborted = true;
                    pendingCrops.delete(imageSrc);
                    target.controller.abort();
                    target.controlled.reject(new DOMException('Reader auto crop cancelled', 'AbortError'));
                }
            },
            updatePriority: (nextPriority: QueuePriority) => {
                if (cancelled || target.aborted) return;
                target.priority = nextPriority;
                target.updatePriority?.(nextPriority);
            },
        };
    };

    const useReaderAutoCropState = (
        src: string | undefined,
        enabled: boolean,
        priority?: QueuePriority,
        inViewport?: boolean,
    ): { src: string | undefined; pending: boolean } => {
        const generation = useSyncExternalStore(subscribeCropCache, getCropCacheGeneration);
        const prevSrc = usePrevious(src);
        const cachedUrl = src && enabled ? cropCache.get(src) : undefined;
        const [cropState, setCropState] = useState<{ src: string; url: string; generation: number } | undefined>(() =>
            src && cachedUrl ? { src, url: cachedUrl, generation } : undefined,
        );
        const [evictedAt, setEvictedAt] = useState<{ src: string; generation: number } | null>(null);
        const activeSubRef = useRef<CropSubscription | null>(null);
        const latestPriorityRef = useRef(priority);
        latestPriorityRef.current = priority;

        const isEvicted = Boolean(evictedAt && evictedAt.src === src && evictedAt.generation === generation);
        const pauseReCrop = isEvicted && inViewport !== true;

        useEffect(() => {
            if (!src || !enabled) return () => {};
            return subscribeSrcEviction(src, () => {
                setCropState((prev) => (prev && prev.src === src ? undefined : prev));
                setEvictedAt({ src, generation: cropCacheGeneration });
            });
        }, [src, enabled]);

        useEffect(() => {
            if (!src || !enabled) {
                setCropState(undefined);
                setEvictedAt(null);
                return () => {};
            }

            if (pauseReCrop) {
                // Evicted while off-screen: fall back to original src and defer re-cropping
                // until this page re-enters the viewport to avoid mutual eviction thrashing.
                return () => {};
            }

            const cached = cropCache.get(src);
            if (cached) {
                setEvictedAt((prev) => (prev ? null : prev));
                setCropState({ src, url: cached, generation });
                return () => {};
            }

            setEvictedAt((prev) => (prev ? null : prev));
            let isSubscribed = true;
            const subscription = subscribeCropPageBorders(src, latestPriorityRef.current);
            activeSubRef.current = subscription;
            subscription.promise
                .then((croppedUrl) => {
                    if (activeSubRef.current === subscription) activeSubRef.current = null;
                    if (isSubscribed && cropCache.get(src) === croppedUrl) {
                        setCropState({ src, url: croppedUrl, generation });
                    }
                })
                .catch(() => {
                    if (activeSubRef.current === subscription) activeSubRef.current = null;
                });

            return () => {
                isSubscribed = false;
                if (activeSubRef.current === subscription) activeSubRef.current = null;
                subscription.cancel();
            };
        }, [src, enabled, generation, pauseReCrop]);

        useEffect(() => {
            if (priority !== undefined) {
                activeSubRef.current?.updatePriority(priority);
            }
        }, [priority]);

        if (!src || !enabled) {
            return { src, pending: false };
        }

        const isCurrentCrop =
            cropState !== undefined &&
            cropState.src === src &&
            cropState.generation === generation &&
            cropCache.get(src) === cropState.url &&
            (prevSrc === undefined || prevSrc === src);
        const resolvedCropSrc = (isCurrentCrop ? cropState.url : cachedUrl) ?? src;
        return { src: resolvedCropSrc, pending: !cachedUrl && !isCurrentCrop && !pauseReCrop };
    };

    const useReaderAutoCrop = (
        src: string | undefined,
        enabled: boolean,
        priority?: QueuePriority,
        inViewport?: boolean,
    ): string | undefined => useReaderAutoCropState(src, enabled, priority, inViewport).src;

    return { clearReaderAutoCropCache, useReaderAutoCropState, useReaderAutoCrop };
}
