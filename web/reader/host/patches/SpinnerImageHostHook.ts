/*
 * Copyright (C) Contributors to the Suwayomi project
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// INVARIANT(§6.9)

import type { Ref, SyntheticEvent } from 'react';
import { useCallback, useEffect, useRef, useState } from 'react';
import {
    canUseBubbleMagnifier,
    clearUnfilteredPageSource,
    isBubbleMagnifierEnabled,
    registerUnfilteredPageSource,
    subscribeBubbleMagnifierEnabled,
} from '@/host/BubbleDetectionService.ts';
import type { ReaderCustomFilterLike } from '@/host/ReaderFilterTypes.ts';

export interface SpinnerImageHostProps {
    overrideSrc?: string;
    onSourceDimensions?: (src: string, width: number, height: number) => void;
    dataPageIndex?: number;
    dataPageSrc?: string;
    dataHasInvert?: boolean;
    dataHasAdvancedFilter?: boolean;
    dataBubbleEnabled?: boolean;
    dataCustomFilter?: ReaderCustomFilterLike;
}

export function useSpinnerImageHost({
    ref,
    src,
    imageSourceUrl,
    overrideSrc,
    onSourceDimensions,
    dataPageSrc,
    dataHasInvert,
    dataHasAdvancedFilter,
    dataBubbleEnabled,
    dataCustomFilter,
}: SpinnerImageHostProps & {
    ref?: Ref<HTMLImageElement | HTMLDivElement | null>;
    src: string;
    imageSourceUrl: string | undefined;
}) {
    const imgNodeRef = useRef<HTMLImageElement | null>(null);
    const unfilteredDimsRef = useRef<{ url: string; width: number; height: number } | null>(null);
    const unfilteredBitmapRef = useRef<{ url: string; bitmap: ImageBitmap } | null>(null);
    const latestImageSourceUrlRef = useRef<string | undefined>(undefined);
    const [bubbleEnabledViaBus, setBubbleEnabledViaBus] = useState<boolean>(() => isBubbleMagnifierEnabled());
    const [bubbleBusForcedOff, setBubbleBusForcedOff] = useState<boolean>(() => !canUseBubbleMagnifier());
    const bubbleEnabled =
        canUseBubbleMagnifier() &&
        !bubbleBusForcedOff &&
        Boolean(dataBubbleEnabled ?? bubbleEnabledViaBus);
    const bubbleEnabledRef = useRef<boolean>(bubbleEnabled);
    bubbleEnabledRef.current = bubbleEnabled;
    latestImageSourceUrlRef.current = imageSourceUrl;

    const releaseUnfilteredBitmap = useCallback(() => {
        const current = unfilteredBitmapRef.current;
        unfilteredBitmapRef.current = null;
        if (current) {
            try {
                current.bitmap.close();
            } catch {
                // Ignore already-closed bitmap.
            }
        }
    }, []);

    const setImgNode = useCallback(
        (node: HTMLImageElement | null) => {
            const prev = imgNodeRef.current;
            if (prev && prev !== node) {
                clearUnfilteredPageSource(prev);
            }
            imgNodeRef.current = node;
            if (typeof ref === 'function') {
                ref(node);
            } else if (ref && typeof ref === 'object') {
                (ref as { current: HTMLImageElement | HTMLDivElement | null }).current = node;
            }
        },
        [ref],
    );

    useEffect(() => {
        if (!dataPageSrc) return () => {};
        return subscribeBubbleMagnifierEnabled((enabled) => {
            setBubbleEnabledViaBus(enabled);
            setBubbleBusForcedOff(!enabled);
            if (!enabled) {
                bubbleEnabledRef.current = false;
                releaseUnfilteredBitmap();
                if (imgNodeRef.current) {
                    clearUnfilteredPageSource(imgNodeRef.current);
                }
            }
        });
    }, [dataPageSrc, releaseUnfilteredBitmap]);

    const publishUnfilteredMeta = useCallback(
        (node: HTMLImageElement | null) => {
            if (!node || !bubbleEnabled || !dataPageSrc || !imageSourceUrl) {
                if (node) clearUnfilteredPageSource(node);
                return;
            }
            const dims =
                unfilteredDimsRef.current?.url === imageSourceUrl
                    ? unfilteredDimsRef.current
                    : { url: imageSourceUrl, width: node.naturalWidth || 0, height: node.naturalHeight || 0 };
            const bitmap =
                unfilteredBitmapRef.current?.url === imageSourceUrl ? unfilteredBitmapRef.current.bitmap : null;
            registerUnfilteredPageSource(node, {
                unfilteredSrc: imageSourceUrl,
                unfilteredBitmap: bitmap,
                naturalWidth: dims.width,
                naturalHeight: dims.height,
                hasBakedOverride: Boolean(overrideSrc),
                hasInvert: Boolean(dataHasInvert),
                customFilter: dataCustomFilter ?? null,
            });
        },
        [bubbleEnabled, dataCustomFilter, dataHasInvert, dataPageSrc, imageSourceUrl, overrideSrc],
    );

    const captureUnfilteredBitmap = useCallback(
        (target: HTMLImageElement) => {
            if (
                !bubbleEnabled ||
                !bubbleEnabledRef.current ||
                !dataPageSrc ||
                !dataHasAdvancedFilter ||
                overrideSrc ||
                !imageSourceUrl ||
                !target.complete ||
                !(target.naturalWidth > 0) ||
                !(target.naturalHeight > 0) ||
                typeof createImageBitmap !== 'function'
            ) {
                return;
            }
            if (unfilteredBitmapRef.current?.url === imageSourceUrl) return;
            const urlAtStart = imageSourceUrl;
            void createImageBitmap(target)
                .then((bmp) => {
                    if (
                        !bubbleEnabledRef.current ||
                        imgNodeRef.current !== target ||
                        latestImageSourceUrlRef.current !== urlAtStart
                    ) {
                        try {
                            bmp.close();
                        } catch {
                            // Ignore close errors.
                        }
                        return;
                    }
                    releaseUnfilteredBitmap();
                    unfilteredBitmapRef.current = { url: urlAtStart, bitmap: bmp };
                    publishUnfilteredMeta(target);
                })
                .catch(() => {});
        },
        [
            bubbleEnabled,
            dataHasAdvancedFilter,
            dataPageSrc,
            imageSourceUrl,
            overrideSrc,
            publishUnfilteredMeta,
            releaseUnfilteredBitmap,
        ],
    );

    useEffect(() => {
        if (!bubbleEnabled || !dataHasAdvancedFilter || !dataPageSrc || !imageSourceUrl) {
            releaseUnfilteredBitmap();
        } else if (unfilteredBitmapRef.current && unfilteredBitmapRef.current.url !== imageSourceUrl) {
            releaseUnfilteredBitmap();
        }
        const node = imgNodeRef.current;
        if (!bubbleEnabled) {
            if (node) clearUnfilteredPageSource(node);
            return () => {
                if (node) clearUnfilteredPageSource(node);
            };
        }
        if (node && dataHasAdvancedFilter && !overrideSrc && node.complete && node.naturalWidth > 0) {
            captureUnfilteredBitmap(node);
        }
        publishUnfilteredMeta(node);
        return () => {
            if (node) clearUnfilteredPageSource(node);
        };
    }, [
        bubbleEnabled,
        captureUnfilteredBitmap,
        dataHasAdvancedFilter,
        dataPageSrc,
        imageSourceUrl,
        overrideSrc,
        publishUnfilteredMeta,
        releaseUnfilteredBitmap,
    ]);

    useEffect(() => () => releaseUnfilteredBitmap(), [releaseUnfilteredBitmap]);

    const handleImgLoad = useCallback(
        (event: SyntheticEvent<HTMLImageElement>) => {
            const target = event.currentTarget;
            if (!overrideSrc && imageSourceUrl && target.naturalWidth > 0) {
                unfilteredDimsRef.current = {
                    url: imageSourceUrl,
                    width: target.naturalWidth,
                    height: target.naturalHeight,
                };
                onSourceDimensions?.(src, target.naturalWidth, target.naturalHeight);
                captureUnfilteredBitmap(target);
            }
            publishUnfilteredMeta(target);
        },
        [captureUnfilteredBitmap, imageSourceUrl, onSourceDimensions, overrideSrc, publishUnfilteredMeta, src],
    );

    return { setImgNode, handleImgLoad };
}
