/*
 * Copyright (C) Contributors to the Suwayomi project
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import type { MangaType as UpstreamMangaType } from '@/features/manga/Manga.types.ts';

// Local enum value mirror typed against upstream `MangaType` so this canonical
// tag table can be shared by both upstream reader code and runtime host shims
// without introducing a runtime dependency on `@/features/manga/Manga.types.ts`.
const MangaType = {
    MANGA: 0 as UpstreamMangaType.MANGA,
    COMIC: 1 as UpstreamMangaType.COMIC,
    WEBTOON: 2 as UpstreamMangaType.WEBTOON,
    MANHWA: 3 as UpstreamMangaType.MANHWA,
    MANHUA: 4 as UpstreamMangaType.MANHUA,
} as const;

/**
 * Narrowed tag table so generic Manhwa/Manhua/韩漫/国漫/만화/漫画 tags do not
 * force paged comics into continuous webtoon mode.
 */
export const MANGA_TAGS_BY_MANGA_TYPE: Record<UpstreamMangaType, string[]> = {
    [MangaType.MANGA]: ['Manga', 'מנגה', '만화', '漫画', 'مانجا', 'مانگا', 'Mangá', 'Манга', 'மங்கா-', 'Truyện Nhật'],
    [MangaType.COMIC]: ['Còmic', 'Comic', 'BD', 'קומיקס', 'Komik', '코믹', 'Quadrinho', '美漫'],
    [MangaType.WEBTOON]: [
        'Webtoon',
        'webtoon',
        'Webtoons',
        'וובטון',
        '웹툰',
        'Tira llarga',
        'Long Strip',
        'Long strip',
        'long strip',
        'LongStrip',
        'רצועה ארוכה',
        '롱스트립',
        '条漫',
        '條漫',
        '长图',
        '長圖',
        '竖屏',
        '豎屏',
        '竖版',
        '豎版',
        'Vertical',
        'ويب تون (Webtoon)',
        'وبتون',
        'Webtoon‏',
        'ウェブトゥーン',
        'Веб-комикс',
        'வெப்டூன்-',
        'Вебтун',
        'Cuộn dọc',
    ],
    [MangaType.MANHWA]: [
        'Tira llarga',
        'Long Strip',
        'Long strip',
        'long strip',
        'רצועה ארוכה',
        '롱스트립',
        '条漫',
        '條漫',
    ],
    [MangaType.MANHUA]: [
        'Tira llarga',
        'Long Strip',
        'Long strip',
        'long strip',
        'רצועה ארוכה',
        '롱스트립',
        '条漫',
        '條漫',
    ],
};

const LONG_STRIP_TAGS_LOWER: readonly string[] = Object.freeze(
    Array.from(
        new Set([
            ...MANGA_TAGS_BY_MANGA_TYPE[MangaType.WEBTOON],
            ...MANGA_TAGS_BY_MANGA_TYPE[MangaType.MANHWA],
            ...MANGA_TAGS_BY_MANGA_TYPE[MangaType.MANHUA],
        ].map((tag) => tag.toLowerCase())),
    ),
);

/**
 * Matches `Mangas.isLongStripType` against series genres/tags using the single
 * canonical `MANGA_TAGS_BY_MANGA_TYPE` table.
 */
export function isLongStripSeriesGenres(genres: ReadonlyArray<string> | null | undefined): boolean {
    if (!Array.isArray(genres) || genres.length === 0) return false;
    return genres.some((raw) => {
        if (typeof raw !== 'string') return false;
        const lower = raw.trim().toLowerCase();
        if (!lower) return false;
        return LONG_STRIP_TAGS_LOWER.some((tag) => lower.includes(tag));
    });
}
