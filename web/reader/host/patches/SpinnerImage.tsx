/*
 * Copyright (C) Contributors to the Suwayomi project
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import type { Ref } from 'react';
import { useState, useEffect, useCallback, useRef } from 'react';
import { STABLE_EMPTY_OBJECT } from '@/base/Base.constants.ts';
import Box from '@mui/material/Box';
import Stack from '@mui/material/Stack';
import Button from '@mui/material/Button';
import BrokenImageIcon from '@mui/icons-material/BrokenImage';
import RefreshIcon from '@mui/icons-material/Refresh';
import ImageIcon from '@mui/icons-material/Image';
import type { SxProps, Theme } from '@mui/material/styles';
import { useLingui } from '@lingui/react/macro';
import { usePrevious } from '@mantine/hooks';
import type { ImageRequest } from '@/lib/requests/RequestManager.ts';
import { requestManager } from '@/lib/requests/RequestManager.ts';
import type { Priority } from '@/lib/Queue.ts';
import { applyStyles } from '@/base/utils/ApplyStyles.ts';
import { useIntersectionObserver } from '@/base/hooks/useIntersectionObserver.tsx';
import { noOp } from '@/lib/HelperFunctions.ts';
import { MUIUtil } from '@/lib/mui/MUI.util.ts';
import { PageLoadProgress, useReaderPageURL } from '@/host/StreamingLoadStatus.tsx';
import { isPreloadWindowKey, readerPreloadWindow, type PageLoadStatus } from '@/host/ReaderPreloadWindow.ts';
import { useSpinnerImageHost, type SpinnerImageHostProps } from '@/host/patches/SpinnerImageHostHook.ts';

type SpinnerImageLoadState =
    | { status: Extract<PageLoadStatus, 'idle'>; src: string; url?: undefined }
    | { status: Extract<PageLoadStatus, 'loading'>; src: string; url?: undefined }
    | { status: Extract<PageLoadStatus, 'ready'>; src: string; url: string }
    | { status: Extract<PageLoadStatus, 'failed'>; src: string; url?: undefined };

export interface SpinnerImageProps extends SpinnerImageHostProps {
    shouldLoad?: boolean;
    src: string;
    alt: string;
    spinnerStyle?: SxProps<Theme> & { small?: boolean };
    imgStyle?: SxProps<Theme>;
    hideImgStyle?: Omit<SxProps<Theme>, 'accentColor'>;
    onLoad?: () => void;
    onError?: () => void;
    shouldDecode?: boolean;
    useFetchApi?: boolean;
    disableCors?: boolean;
    ignoreQueue?: boolean;
    priority?: Priority;
    retryKeyPrefix?: string;
    ref?: Ref<HTMLImageElement | HTMLDivElement | null>;
}

export const SpinnerImage = ({ ref, ...props }: SpinnerImageProps) => {
    const {
        shouldLoad = true,
        shouldDecode,
        useFetchApi,
        disableCors,
        ignoreQueue,
        src: originalSrc,
        alt,
        onLoad,
        onError,
        spinnerStyle: { small, ...spinnerStyle } = STABLE_EMPTY_OBJECT,
        imgStyle,
        hideImgStyle,
        priority,
        retryKeyPrefix,
        overrideSrc,
        onSourceDimensions,
        dataPageIndex,
        dataPageSrc,
        dataHasInvert,
        dataHasAdvancedFilter,
        dataBubbleEnabled,
        dataCustomFilter,
    } = props;

    const { t } = useLingui();
    const src = useReaderPageURL(originalSrc);

    const loadingIndicatorRef = useRef<HTMLDivElement | null>(null);
    const activeImageRequestRef = useRef<ImageRequest | null>(null);
    const latestPriorityRef = useRef(priority);
    latestPriorityRef.current = priority;

    const showMissingImageIcon = !src.length;

    const [loadState, setLoadState] = useState<SpinnerImageLoadState>({ status: 'idle', src });
    const isSameSrc = loadState.src === src;
    const effectiveStatus: PageLoadStatus = isSameSrc ? loadState.status : 'idle';
    const imageSourceUrl = isSameSrc && loadState.status === 'ready' ? loadState.url : undefined;
    const isLoading = effectiveStatus === 'loading';
    const hasError = effectiveStatus === 'failed';
    const [imgLoadRetryKey, setImgLoadRetryKey] = useState(0);
    const [isVisible, setIsVisible] = useState(false);

    const host = useSpinnerImageHost({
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
    });

    const previousSrc = usePrevious(src);
    const previousImgLoadRetryKey = usePrevious(imgLoadRetryKey);
    const previousRetryKeyPrefix = usePrevious(retryKeyPrefix);

    useIntersectionObserver(
        loadingIndicatorRef,
        useCallback((entries) => setIsVisible(entries[0].isIntersecting), []),
    );

    useEffect(() => {
        const didSrcChange = previousSrc !== src;
        const canTrackPreloadWindow = isPreloadWindowKey(src);
        const isLoadedAndSrcUnchanged = Boolean(imageSourceUrl) && !didSrcChange;
        const isLocalRetry =
            hasError && previousImgLoadRetryKey !== undefined && previousImgLoadRetryKey !== imgLoadRetryKey;
        const isGlobalRetry =
            hasError && previousRetryKeyPrefix !== undefined && previousRetryKeyPrefix !== retryKeyPrefix;
        const isExplicitRetry = isLocalRetry || isGlobalRetry;
        const finalShouldLoad = shouldLoad || isExplicitRetry;

        if (!shouldLoad && hasError && !isExplicitRetry) {
            // Reset terminal failure once the page leaves the preload window so re-entry reloads.
            if (canTrackPreloadWindow) {
                readerPreloadWindow.clearFailed(src);
            }
            setLoadState({ status: 'idle', src });
            return () => {};
        }

        if (showMissingImageIcon || !finalShouldLoad || isLoadedAndSrcUnchanged || (hasError && !didSrcChange && !isExplicitRetry)) {
            return () => {};
        }

        if (isExplicitRetry) {
            if (canTrackPreloadWindow) {
                readerPreloadWindow.clearFailed(src);
            }
        } else if (canTrackPreloadWindow && readerPreloadWindow.getPageState(src).status === 'failed') {
            // Honor narrow-enum terminal failure state from the preload window without
            // triggering implicit retry loops until explicit user retry or window re-entry,
            // while still propagating onError so upstream retry controls unlock.
            setLoadState({ status: 'failed', src });
            onError?.();
            return () => {};
        }

        let isAborted = false;
        let imageRequest: ImageRequest = {
            response: Promise.resolve(''),
            cleanup: noOp,
            abortRequest: noOp,
            fromCache: false,
        };
        const abortRequest = () => {
            isAborted = true;
            void imageRequest.response.catch(() => {});
            imageRequest.cleanup();
            imageRequest.abortRequest(new DOMException('Component was unmounted', 'AbortError'));
        };
        const fetchImage = async () => {
            try {
                imageRequest = await requestManager.requestImage(src, {
                    priority: latestPriorityRef.current,
                    shouldDecode,
                    useFetchApi,
                    disableCors,
                    ignoreQueue,
                });
                if (isAborted) {
                    abortRequest();
                    return;
                }
                activeImageRequestRef.current = imageRequest;
                if (latestPriorityRef.current !== undefined) {
                    imageRequest.updatePriority?.(latestPriorityRef.current);
                }
                if (!imageRequest.fromCache) {
                    setLoadState({ status: 'loading', src });
                }
                const image = await imageRequest.response;
                if (activeImageRequestRef.current === imageRequest) activeImageRequestRef.current = null;
                if (isAborted) return;

                if (canTrackPreloadWindow) {
                    if (image.startsWith('blob:')) {
                        // Do not hand SpinnerImage's unmount-revoked blob: URL to the preload window.
                        readerPreloadWindow.clearFailed(src);
                    } else {
                        readerPreloadWindow.markReady(src, image);
                    }
                }
                setLoadState({ status: 'ready', src, url: image });
                onLoad?.();
            } catch (e) {
                if (activeImageRequestRef.current === imageRequest) activeImageRequestRef.current = null;
                if (isAborted) return;
                const wasAborted =
                    e instanceof Error && (e.name === 'AbortError' || e.message === 'Component was unmounted');
                if (wasAborted) {
                    setLoadState({ status: 'idle', src });
                } else {
                    if (canTrackPreloadWindow) {
                        readerPreloadWindow.markFailed(src, e);
                    }
                    setLoadState({ status: 'failed', src });
                    onError?.();
                }
            }
        };

        fetchImage().catch(() => {});

        return () => {
            if (activeImageRequestRef.current === imageRequest) activeImageRequestRef.current = null;
            abortRequest();
        };
    }, [src, imgLoadRetryKey, retryKeyPrefix, showMissingImageIcon, shouldLoad]);

    useEffect(() => {
        if (priority !== undefined) {
            activeImageRequestRef.current?.updatePriority?.(priority);
        }
    }, [priority]);

    return (
        <>
            {showMissingImageIcon ? (
                <Stack
                    ref={ref}
                    sx={MUIUtil.mergeSx(
                        {
                            height: '100%',
                            alignItems: 'center',
                            justifyContent: 'center',
                            background: (theme) => theme.palette.background.default,
                        },
                        spinnerStyle,
                    )}
                >
                    <ImageIcon fontSize="large" />
                </Stack>
            ) : (
                <Box
                    component="img"
                    key={`${src}_${imgLoadRetryKey}_${retryKeyPrefix}`}
                    sx={[
                        ...(Array.isArray(imgStyle) ? (imgStyle ?? []) : [imgStyle]),
                        applyStyles(!imageSourceUrl || isLoading || hasError, {
                            ...hideImgStyle,
                            ...applyStyles(!hideImgStyle, { display: 'none' }),
                        }),
                    ]}
                    ref={host.setImgNode}
                    crossOrigin={disableCors ? undefined : 'anonymous'}
                    src={overrideSrc ?? imageSourceUrl}
                    onLoad={host.handleImgLoad}
                    data-reader-page-image={dataPageSrc ? 'true' : undefined}
                    data-reader-page-index={dataPageIndex}
                    data-reader-page-src={dataPageSrc}
                    data-reader-has-invert={dataPageSrc ? (dataHasInvert ? 'true' : 'false') : undefined}
                    alt={alt}
                    draggable={false}
                />
            )}
            {(!!isLoading || (src && !imageSourceUrl) || hasError) && (
                <Stack
                    ref={loadingIndicatorRef}
                    sx={MUIUtil.mergeSx({ height: '100%', justifyContent: 'center', alignItems: 'center' }, spinnerStyle)}
                >
                    <Stack sx={{ height: '100%', alignItems: 'center', justifyContent: 'center' }}>
                        {isVisible && !!isLoading && <PageLoadProgress src={src} small={small} />}
                        {hasError && isLoading === false && (
                            <>
                                <BrokenImageIcon />
                                <Button
                                    startIcon={!small && <RefreshIcon />}
                                    onClick={(e) => {
                                        e.stopPropagation();
                                        e.preventDefault();
                                        setImgLoadRetryKey((prevState) => (prevState + 1) % 100);
                                    }}
                                    size={small ? 'small' : 'large'}
                                >
                                    {small ? <RefreshIcon /> : t`Retry`}
                                </Button>
                            </>
                        )}
                    </Stack>
                </Stack>
            )}
        </>
    );
};
