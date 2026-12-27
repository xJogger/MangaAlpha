/*
 * Copyright (C) Contributors to the Suwayomi project
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import Stack from '@mui/material/Stack';
import IconButton from '@mui/material/IconButton';
import ReplayIcon from '@mui/icons-material/Replay';
import { memo, useMemo, useRef } from 'react';
import { useLingui } from '@lingui/react/macro';
import { CustomTooltip } from '@/base/components/CustomTooltip.tsx';
import { FALLBACK_CHAPTER } from '@/features/chapter/Chapter.constants.ts';
import { IconBrowser } from '@/assets/icons/IconBrowser.tsx';
import {
    getReaderPagesStore,
    useReaderChaptersStore,
    useReaderPagesStore,
    useReaderStore,
} from '@/features/reader/stores/ReaderStore.ts';
import { defaultPromiseErrorHandler } from '@/lib/DefaultPromiseErrorHandler.ts';
import ShareIcon from '@mui/icons-material/Share';
import { ShareGuard } from '@/base/components/guard/ShareGuard.tsx';
import { ReaderPageFavoriteControl } from '@/host/ReaderPageFavoriteControl.tsx';

export const ReaderNavBarDesktopActions = memo(() => {
    const mangaTitle = useReaderStore((state) => state.manga?.title);
    const { name, realUrl } = useReaderChaptersStore('currentChapter') ?? FALLBACK_CHAPTER;
    const { t } = useLingui();
    const pageLoadStates = useReaderPagesStore('pageLoadStates');
    const pageRetryKeyPrefix = useRef<number>(0);

    const haveSomePagesFailedToLoad = useMemo(
        () => pageLoadStates.some((pageLoadState) => pageLoadState.error),
        [pageLoadStates],
    );

    return (
        <Stack sx={{ flexDirection: 'row', justifyContent: 'center', gap: 1 }}>
            <ReaderPageFavoriteControl variant="desktop" />
            <CustomTooltip title={t`Retry errored pages`} disabled={!haveSomePagesFailedToLoad}>
                <IconButton
                    onClick={() => {
                        getReaderPagesStore().setPageLoadStates((statePageLoadStates) =>
                            statePageLoadStates.map((pageLoadState) => ({
                                url: pageLoadState.url,
                                loaded: pageLoadState.loaded,
                            })),
                        );
                        getReaderPagesStore().setRetryFailedPagesKeyPrefix(`${pageRetryKeyPrefix.current}`);
                        pageRetryKeyPrefix.current = (pageRetryKeyPrefix.current + 1) % 1000;
                    }}
                    disabled={!haveSomePagesFailedToLoad}
                    color="inherit"
                >
                    <ReplayIcon />
                </IconButton>
            </CustomTooltip>
            <CustomTooltip title={t`Open in browser`} disabled={!realUrl}>
                <IconButton disabled={!realUrl} href={realUrl ?? ''} rel="noreferrer" target="_blank" color="inherit">
                    <IconBrowser />
                </IconButton>
            </CustomTooltip>
            <ShareGuard>
                <CustomTooltip title={t`Share`} disabled={!realUrl}>
                    <IconButton
                        color="inherit"
                        disabled={!realUrl}
                        onClick={() =>
                            navigator
                                .share({
                                    title: `${mangaTitle} — ${name}`,
                                    url: realUrl ? new URL(realUrl, window.location.origin).href : undefined,
                                })
                                .catch(defaultPromiseErrorHandler('MangaToolbarMenu::share'))
                        }
                    >
                        <ShareIcon />
                    </IconButton>
                </CustomTooltip>
            </ShareGuard>
        </Stack>
    );
});
