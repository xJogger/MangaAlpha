/*
 * Copyright (C) Contributors to the Suwayomi project
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// INVARIANT(§6.7)

import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { QueuePriority } from '@/lib/Queue.ts';
import type { IReaderSettings, ReaderCustomFilter } from '@/features/reader/Reader.types.ts';
import { ReadingMode } from '@/features/reader/Reader.types.ts';
import { useReaderAutoCropState } from '@/features/reader/services/ReaderAutoCropService.ts';
import { useReaderSettingsStore } from '@/features/reader/stores/ReaderStore.ts';
import { useReaderPageURL } from '@/host/StreamingLoadStatus.tsx';
import { attachViewportPinObserver, isPreloadWindowKey, readerPreloadWindow } from '@/host/ReaderPreloadWindow.ts';
import {
    computeTargetFilterSize,
    measureSafeAreaInsets,
    useReaderFilterViewport,
    useReaderImageFilter,
} from '@/host/ReaderImageFilterService.ts';
import {
    hasActiveAdvancedFilter,
    sanitizeMangaFilter,
    shouldBypassBakedFilterForPinchZoom,
} from '@/host/ReaderFilterTypes.ts';

export interface UseReaderPageHostParams {
    src: string;
    display: boolean;
    shouldLoad?: boolean;
    isLoaded?: boolean;
    isPrimaryPage: boolean;
    doublePage: boolean;
    priority?: QueuePriority;
    customFilter: ReaderCustomFilter;
    pageScaleMode: IReaderSettings['pageScaleMode'];
    readingMode: IReaderSettings['readingMode'];
    readerWidth: IReaderSettings['readerWidth'];
    shouldStretchPage: IReaderSettings['shouldStretchPage'];
    safeAreaInset: IReaderSettings['safeAreaInset'];
    readerNavBarWidth: number;
    scrollbar: { xSize?: number; ySize?: number } | null | undefined;
    updateRef: (element: HTMLElement | null) => void;
}

export function useReaderPageHost(params: UseReaderPageHostParams) {
    const {
        src,
        display,
        shouldLoad,
        isLoaded,
        isPrimaryPage,
        doublePage,
        priority,
        customFilter,
        pageScaleMode,
        readingMode,
        readerWidth,
        shouldStretchPage,
        safeAreaInset,
        readerNavBarWidth,
        scrollbar,
        updateRef,
    } = params;

    const resolvedSrc = useReaderPageURL(src);
    const shouldCropBorders = useReaderSettingsStore((state) => state.shouldCropBorders.value);
    const bubbleEnabled = useReaderSettingsStore((state) => Boolean(state.bubbleMagnifier?.value?.enabled));
    const isContinuous =
        readingMode === ReadingMode.WEBTOON ||
        readingMode === ReadingMode.CONTINUOUS_VERTICAL ||
        readingMode === ReadingMode.CONTINUOUS_HORIZONTAL;
    const [isInViewport, setIsInViewport] = useState<boolean>(!isContinuous);
    const { src: autoCroppedSrc, pending: autoCropPending } = useReaderAutoCropState(
        resolvedSrc,
        Boolean(shouldCropBorders && (shouldLoad || isLoaded)),
        priority,
        isContinuous ? isInViewport : display,
    );
    const baseSrc = autoCroppedSrc ?? resolvedSrc;

    const mangaFilter = sanitizeMangaFilter(customFilter.mangaFilter);
    const advancedFilterEnabled = hasActiveAdvancedFilter(mangaFilter);
    const [sourceSize, setSourceSize] = useState<{ src: string; width: number; height: number }>();
    const [observedElement, setObservedElement] = useState<HTMLElement | null>(null);
    const imgElementRef = useRef<HTMLImageElement | null>(null);

    // Paged modes pin strictly by `display` (at most 1-2 visible spread pages);
    // continuous/webtoon modes (where every page has `display === true`) observe
    // the persistently mounted `<img>` via IntersectionObserver so off-screen pages
    // unpin cleanly and cropCache LRU revokes stale blob: URLs (AT-06).
    // Pin ONLY the network page URL (resolvedSrc), never local auto-crop blob: URLs.
    useEffect(() => {
        if (!display || !resolvedSrc || !isPreloadWindowKey(resolvedSrc)) {
            setIsInViewport(false);
            return undefined;
        }
        const keys = [resolvedSrc];
        if (isContinuous) {
            if (!observedElement) {
                setIsInViewport(false);
                return undefined;
            }
            return attachViewportPinObserver(
                observedElement,
                keys,
                readerPreloadWindow,
                undefined,
                (visible) => setIsInViewport(visible),
            );
        }
        setIsInViewport(true);
        for (const key of keys) readerPreloadWindow.pinPage(key);
        return () => {
            for (const key of keys) readerPreloadWindow.unpinPage(key);
        };
    }, [isContinuous, display, observedElement, resolvedSrc]);

    const viewport = useReaderFilterViewport();
    const safeAreaOffsets = useMemo(
        () => measureSafeAreaInsets(safeAreaInset),
        [
            safeAreaInset.top,
            safeAreaInset.right,
            safeAreaInset.bottom,
            safeAreaInset.left,
            viewport.width,
            viewport.height,
        ],
    );
    const horizontalOffset = (scrollbar?.ySize ?? 0) + safeAreaOffsets.horizontal;
    const verticalOffset = (scrollbar?.xSize ?? 0) + safeAreaOffsets.vertical;

    const composedImgRef = useCallback(
        (element: HTMLElement | null) => {
            imgElementRef.current = element instanceof HTMLImageElement ? element : null;
            setObservedElement((prev) => (prev === element ? prev : element));
            updateRef(element);
        },
        [updateRef],
    );

    const handleSourceDimensions = useCallback((loadedSrc: string, width: number, height: number) => {
        setSourceSize((prev) =>
            prev?.src === loadedSrc && prev.width === width && prev.height === height
                ? prev
                : { src: loadedSrc, width, height },
        );
    }, []);

    const measuredSource = sourceSize?.src === baseSrc ? sourceSize : undefined;
    const target = measuredSource
        ? computeTargetFilterSize(
              measuredSource.width,
              measuredSource.height,
              pageScaleMode,
              readingMode,
              doublePage,
              readerWidth,
              shouldStretchPage,
              readerNavBarWidth,
              0,
              { width: viewport.width, height: viewport.height },
              viewport.devicePixelRatio,
              {
                  antiMoireEnabled: mangaFilter.antiMoire.enabled,
                  dotKeep: mangaFilter.antiMoire.dotKeep,
                  horizontalOffset,
                  verticalOffset,
              },
          )
        : undefined;

    const filterResult = useReaderImageFilter({
        src: baseSrc,
        customFilter,
        targetWidth: target?.width ?? 1,
        targetHeight: target?.height ?? 1,
        enabled: Boolean(target && (display || shouldLoad)),
        priority: (priority ?? 0) + (display || isPrimaryPage ? 100 : 0),
        autoCropPending,
    });
    const advancedActive = Boolean(target && filterResult.advancedActive);
    const pinchZoomBypass = shouldBypassBakedFilterForPinchZoom(
        viewport.pinchZoomed,
        mangaFilter,
        measuredSource?.width,
        target?.width,
    );
    const overrideSrc = advancedActive && !pinchZoomBypass ? filterResult.bakedSrc : undefined;

    useEffect(() => {
        const image = imgElementRef.current;
        if (!advancedFilterEnabled || !isLoaded || !image || overrideSrc) {
            return;
        }
        if (sourceSize?.src === baseSrc || !image.complete || !image.currentSrc) {
            return;
        }
        const { naturalWidth: width, naturalHeight: height } = image;
        if (width > 0 && height > 0) {
            setSourceSize({ src: baseSrc, width, height });
        }
    }, [advancedFilterEnabled, baseSrc, isLoaded, overrideSrc, sourceSize]);

    const pixelated =
        Boolean(overrideSrc) &&
        mangaFilter.antiMoire.dotKeep &&
        Math.abs((target?.width ?? 0) - (measuredSource?.width ?? 0)) <= 8 &&
        Math.abs((target?.height ?? 0) - (measuredSource?.height ?? 0)) <= 8;

    return {
        baseSrc,
        overrideSrc,
        handleSourceDimensions,
        composedImgRef,
        advancedFilterEnabled,
        bubbleEnabled,
        pixelated,
    };
}
