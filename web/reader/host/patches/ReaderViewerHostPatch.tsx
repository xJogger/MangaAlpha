/*
 * Copyright (C) Contributors to the Suwayomi project
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import type { MutableRefObject } from 'react';
import { useCallback, useEffect, useRef, useState } from 'react';
import Box from '@mui/material/Box';
import { useLocation, useNavigate, useParams } from 'react-router-dom';
import { STABLE_EMPTY_OBJECT } from '@/base/Base.constants.ts';
import type { RouteStateReader } from '@/features/reader/Reader.types.ts';
import { ReaderResumeMode, ReadingMode } from '@/features/reader/Reader.types.ts';
import { getReaderSettingsStore, getReaderStore } from '@/features/reader/stores/ReaderStore.ts';
import { MANGA_META_FIELDS } from '@/lib/graphql/manga/MangaFragments.ts';
import { requestManager } from '@/lib/requests/RequestManager.ts';
import {
    KomgaHostBridge,
    isAutoWebtoonRatioTriggered,
    shouldRecordAutoWebtoonSample,
    type ChapterEPUBError,
} from '@/host/KomgaHostBridge.ts';
import { EPUBUnsupportedCard } from '@/host/StreamingLoadStatus.tsx';
import { resolveReaderParams } from '@/host/patches/ReaderRoutingAndThemePatch.ts';

export function useReaderSettingsReturnAndResume(
    isCurrentChapterReady: boolean,
    currentChapter: { mangaId: number; sourceOrder: number } | null | undefined,
): {
    resumeMode: ReaderResumeMode;
    settingsReturnPage: { pathname: string; chapterId: number; pageIndex: number } | undefined;
} {
    const { pathname, search, hash, state } = useLocation<RouteStateReader>();
    const params = useParams<{
        seriesId?: string;
        bookId?: string;
        chapterSourceOrder?: string;
        mangaId?: string;
    }>();
    const navigate = useNavigate();
    const { resumeMode = ReaderResumeMode.LAST_READ } = state ?? STABLE_EMPTY_OBJECT;
    const [settingsReturnPage] = useState(() => {
        const page = KomgaHostBridge.settingsReturnPage;
        return page?.pathname === pathname ? page : undefined;
    });

    useEffect(() => {
        const { mangaId: routeMangaId, chapterSourceOrder: routeChapterOrder } = resolveReaderParams(params);
        if (
            isCurrentChapterReady &&
            currentChapter &&
            currentChapter.mangaId === routeMangaId &&
            currentChapter.sourceOrder === routeChapterOrder &&
            resumeMode === ReaderResumeMode.START
        ) {
            navigate(
                { pathname, search, hash },
                {
                    replace: true,
                    state: { ...state, resumeMode: ReaderResumeMode.LAST_READ },
                },
            );
        }
    }, [
        isCurrentChapterReady,
        currentChapter,
        params.seriesId,
        params.bookId,
        params.chapterSourceOrder,
        params.mangaId,
        resumeMode,
        navigate,
        pathname,
        search,
        hash,
        state,
    ]);

    useEffect(() => {
        if (settingsReturnPage && settingsReturnPage === KomgaHostBridge.settingsReturnPage) {
            KomgaHostBridge.settingsReturnPage = undefined;
        }
    }, [settingsReturnPage]);

    return { resumeMode, settingsReturnPage };
}

export function useAutoWebtoonRatioProbe(
    chapterId: number,
    totalPages: number,
    isCurrentChapterRef: MutableRefObject<boolean>,
): (pageIndex: number, naturalWidth: number, naturalHeight: number) => void {
    const sampledWebtoonRatiosRef = useRef<Map<number, number>>(new Map());
    const autoWebtoonAppliedRef = useRef<boolean>(false);

    useEffect(() => {
        sampledWebtoonRatiosRef.current.clear();
        autoWebtoonAppliedRef.current = false;
    }, [chapterId]);

    return useCallback(
        (pageIndex: number, naturalWidth: number, naturalHeight: number) => {
            if (!isCurrentChapterRef.current || autoWebtoonAppliedRef.current) {
                return;
            }
            const { manga } = getReaderStore();
            const settings = getReaderSettingsStore();
            if (!manga || !settings.shouldUseAutoWebtoonMode || !settings.readingMode.isDefault) {
                return;
            }
            if (settings.readingMode.value === ReadingMode.WEBTOON) {
                return;
            }
            if (KomgaHostBridge.getSeriesAutoWebtoonPolicy(manga.id).suppressAutoWebtoon) {
                return;
            }
            const ratio = shouldRecordAutoWebtoonSample({
                pageIndex,
                naturalWidth,
                naturalHeight,
                totalPages,
            });
            if (ratio === null) {
                return;
            }
            sampledWebtoonRatiosRef.current.set(pageIndex, ratio);
            if (!isAutoWebtoonRatioTriggered(sampledWebtoonRatiosRef.current)) {
                return;
            }
            autoWebtoonAppliedRef.current = true;
            KomgaHostBridge.markAutoWebtoonDetected(manga.id);
            const { cache } = requestManager.graphQLClient.client;
            const cacheId = cache.identify({ __typename: 'MangaType', id: manga.id });
            if (cacheId) {
                const existingMeta = manga.meta ?? [];
                const nextMeta = [
                    ...existingMeta.filter((meta) => meta.key !== 'fk115_autoWebtoonDetected'),
                    {
                        __typename: 'MangaMetaType' as const,
                        mangaId: manga.id,
                        key: 'fk115_autoWebtoonDetected',
                        value: '1',
                    },
                ];
                cache.modify({
                    id: cacheId,
                    fields: {
                        meta() {
                            return nextMeta.map((meta) =>
                                cache.writeFragment({
                                    fragment: MANGA_META_FIELDS,
                                    data: {
                                        __typename: 'MangaMetaType',
                                        mangaId: manga.id,
                                        key: meta.key,
                                        value: meta.value,
                                    },
                                }),
                            );
                        },
                    },
                });
            }
        },
        [totalPages, isCurrentChapterRef],
    );
}

export const ChapterEPUBErrorOverlay = ({
    chapterId,
    error,
}: {
    chapterId: number;
    error: ChapterEPUBError;
}) => (
    <Box
        sx={{
            minHeight: '100dvh',
            width: '100%',
            minWidth: '100%',
            display: 'grid',
            placeItems: 'center',
            position: 'relative',
            p: 2,
            boxSizing: 'border-box',
        }}
    >
        <EPUBUnsupportedCard chapterId={chapterId} error={error} />
    </Box>
);
