/*
 * Copyright (C) Contributors to the Suwayomi project
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// INVARIANT(§6.6)

import type { MouseEvent } from 'react';
import type { ApolloClient } from '@apollo/client';
import type { ThemeOptions } from '@mui/material/styles';
import type { NavigateFunction } from 'react-router-dom';
import { AppRoutes } from '@/base/AppRoute.constants.ts';
import { ThemeMode } from '@/features/theme/AppTheme.types.ts';
import { GET_GLOBAL_METADATA, GET_GLOBAL_METADATAS } from '@/lib/graphql/metadata/GlobalMetadataQuery.ts';
import { GET_MANGA_META } from '@/lib/graphql/manga/MangaQuery.ts';
import { GET_CHAPTERS_READER } from '@/lib/graphql/chapter/ChapterQuery.ts';
import { ChapterOrderBy, SortOrder } from '@/lib/graphql/generated/graphql-base.types.ts';
import { getReaderChaptersStore, getReaderPagesStore } from '@/features/reader/stores/ReaderStore.ts';
import { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';
import { parseKomgaPageUrl } from '@/host/StreamingLoadStatus.tsx';

export function resolveReaderRoutePath(mangaId: number, chapterSourceOrder: number): string {
    const route = KomgaHostBridge.resolveBookRoute(mangaId, chapterSourceOrder);
    if (route) {
        return `/series/${encodeURIComponent(route.seriesId)}/book/${encodeURIComponent(route.bookId)}`;
    }
    return `/manga/${mangaId}/chapter/${chapterSourceOrder}`;
}

export function resolveReaderParams(params: {
    seriesId?: string;
    bookId?: string;
    chapterSourceOrder?: string;
    mangaId?: string;
}): { mangaId: number; chapterSourceOrder: number } {
    const resolved =
        params.seriesId && params.bookId ? KomgaHostBridge.resolveMemoryIds(params.seriesId, params.bookId) : null;
    return {
        mangaId: resolved ? resolved.mangaId : Number(params.mangaId),
        chapterSourceOrder: resolved ? resolved.chapterSourceOrder : Number(params.chapterSourceOrder),
    };
}

export const subscribeToShelfTheme = (onChange: () => void): (() => void) => {
    window.addEventListener('reader-theme-change', onChange);
    return () => window.removeEventListener('reader-theme-change', onChange);
};

export const getShelfThemeMode = (): ThemeMode => {
    const { readerThemeMode } = document.documentElement.dataset;
    return readerThemeMode === ThemeMode.LIGHT || readerThemeMode === ThemeMode.DARK
        ? readerThemeMode
        : ThemeMode.SYSTEM;
};

export function resolveSingleColorSchemeThemeOptions(
    appColorTheme: Record<string, any>,
    mode: 'light' | 'dark',
): ThemeOptions {
    const { colorSchemes, ...baseTheme } = appColorTheme;
    const colorScheme = colorSchemes?.[mode];
    const palette = { ...(typeof colorScheme === 'object' ? colorScheme.palette : undefined), mode };
    return { ...baseTheme, cssVariables: false as const, palette };
}

export function attachApolloHostCallbacks(client: ApolloClient): void {
    const { cache } = client;
    KomgaHostBridge.onChapterListRefreshed = (mangaId, data) => {
        cache.writeQuery({
            query: GET_CHAPTERS_READER,
            variables: {
                condition: { mangaId },
                order: [{ by: ChapterOrderBy.SourceOrder, byType: SortOrder.Desc }],
            },
            data,
        });
    };
    KomgaHostBridge.onReaderMetadataRefreshed = (globalKeys, mangaIds) => {
        cache.batch({
            update: () => {
                if (globalKeys.length) {
                    cache.writeQuery({ query: GET_GLOBAL_METADATAS, data: KomgaHostBridge.getGlobalMetadatas() });
                }
                for (const key of globalKeys) {
                    cache.writeQuery({
                        query: GET_GLOBAL_METADATA,
                        variables: { key },
                        data: KomgaHostBridge.getGlobalMetadata(key),
                    });
                }
                for (const id of mangaIds) {
                    cache.writeQuery({
                        query: GET_MANGA_META,
                        variables: { id },
                        data: { manga: { __typename: 'MangaType', id, meta: KomgaHostBridge.getMangaMeta(id) } },
                    });
                }
            },
        });
    };
}

export function loadReaderPageImageSource(img: HTMLImageElement, url: string): void {
    img.crossOrigin = 'anonymous';
    const parsedPage = parseKomgaPageUrl(url);
    const requestUrl = parsedPage ? KomgaHostBridge.readerPageURL(url, parsedPage.bookId) : url;
    const warmPage = KomgaHostBridge.getWarmedPage(requestUrl);
    if (warmPage) {
        void warmPage.then((blob) => {
            if (!blob) {
                img.src = requestUrl;
                return;
            }
            const objectUrl = URL.createObjectURL(blob);
            const cleanup = () => URL.revokeObjectURL(objectUrl);
            img.addEventListener('load', cleanup, { once: true });
            img.addEventListener('error', cleanup, { once: true });
            img.src = objectUrl;
        });
    } else {
        img.src = requestUrl;
    }
}

export function buildChapterPageUrls(tmpPages: string[], sourceId?: string): string[] {
    return tmpPages.map((page) => {
        const url = new URL(page, window.location.origin);
        if (sourceId) url.searchParams.set('sourceId', sourceId);
        return url.pathname + url.search;
    });
}

export function getSeriesLinkHref(seriesId?: string): string {
    return seriesId ? `/series/${encodeURIComponent(seriesId)}` : '/';
}

export function handleSeriesExitClick(e: MouseEvent, seriesId?: string, stopPropagation = false): void {
    if (stopPropagation) e.stopPropagation();
    if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
    e.preventDefault();
    void KomgaHostBridge.exitToSeries(seriesId);
}

export function openGlobalSettingsFromReader(
    pathname: string,
    close: () => void,
    navigate: NavigateFunction,
): void {
    const { currentChapter } = getReaderChaptersStore();
    if (currentChapter) {
        KomgaHostBridge.settingsReturnPage = {
            pathname,
            chapterId: currentChapter.id,
            pageIndex: getReaderPagesStore().currentPageIndex,
        };
    }
    close();
    navigate(AppRoutes.settings.children.reader.path, { state: { fromReader: true } });
}

export function navigateToReaderChapterPreserveSearch(
    navigate: (to: { pathname: string; search: string }, options: Record<string, unknown>) => void,
    mangaId: number,
    sourceOrder: number,
    options: Record<string, unknown>,
): void {
    const nextSearchParams = new URLSearchParams(window.location.search);
    nextSearchParams.delete('page');
    const nextSearch = nextSearchParams.toString();
    navigate(
        {
            pathname: resolveReaderRoutePath(mangaId, sourceOrder),
            search: nextSearch ? `?${nextSearch}` : '',
        },
        options,
    );
}

export async function fetchImageBlobWithWarmPage(
    url: string,
    signal: AbortSignal,
    isDisposed: () => boolean,
    setObjectUrl: (url: string) => void,
    fetcher: (url: string, opts: Record<string, unknown>) => Promise<Response>,
    optionallyDecodeImage: (url: string) => Promise<string>,
    warmPage?: Promise<Blob | null>,
): Promise<string> {
    const warmed = warmPage && (await warmPage);
    signal.throwIfAborted();
    const blob =
        warmed ??
        (await fetcher(url, { checkResponseIsJson: false, config: { signal, priority: 'low' } }).then((d) => d.blob()));
    signal.throwIfAborted();
    if (!blob) throw new Error('Missing image response');
    if (isDisposed()) throw new DOMException('Image request disposed', 'AbortError');
    const objectUrl = URL.createObjectURL(blob);
    setObjectUrl(objectUrl);
    return optionallyDecodeImage(objectUrl);
}

