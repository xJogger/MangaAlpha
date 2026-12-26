/*
 * Copyright (C) Contributors to the Suwayomi project
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import { MangaType } from '@/features/manga/Manga.types.ts';

/**
 * Narrowed tag table so generic Manhwa/Manhua/韩漫/国漫/만화/漫画 tags do not
 * force paged comics into continuous webtoon mode.
 */
export const MANGA_TAGS_BY_MANGA_TYPE: Record<MangaType, string[]> = {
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
