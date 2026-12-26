/*
 * Copyright (C) Contributors to the Suwayomi project
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import Stack from '@mui/material/Stack';
import Link from '@mui/material/Link';
import { memo } from 'react';
import { CustomTooltip } from '@/base/components/CustomTooltip.tsx';
import { TypographyMaxLines } from '@/base/components/texts/TypographyMaxLines.tsx';
import { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';
import { getSeriesLinkHref, handleSeriesExitClick } from '@/host/patches/ReaderRoutingAndThemePatch.ts';

export const ReaderNavBarDesktopMetadata = memo(
    ({
        mangaId,
        mangaTitle,
        chapterTitle,
        scanlator,
    }: {
        mangaId: number;
        mangaTitle: string;
        chapterTitle: string;
        scanlator?: string | null;
    }) => {
        const seriesId = KomgaHostBridge.getSeriesIdForManga(mangaId);
        return (
            <Stack>
                <CustomTooltip title={mangaTitle} placement="right">
                    <TypographyMaxLines lines={3} variant="h6" component="h1" sx={{ textAlign: 'center' }}>
                        <Link
                            href={getSeriesLinkHref(seriesId)}
                            onClick={(e) => handleSeriesExitClick(e, seriesId)}
                            sx={{ textDecoration: 'none', color: 'inherit' }}
                        >
                            {mangaTitle}
                        </Link>
                    </TypographyMaxLines>
                </CustomTooltip>
                <CustomTooltip title={chapterTitle} placement="right">
                    <TypographyMaxLines lines={4} variant="body1" component="h2" sx={{ textAlign: 'center' }}>
                        {chapterTitle}
                    </TypographyMaxLines>
                </CustomTooltip>
                {scanlator && (
                    <CustomTooltip title={scanlator} placement="right">
                        <TypographyMaxLines
                            lines={4}
                            variant="body2"
                            component="h3"
                            color="textDisabled"
                            sx={{ textAlign: 'center' }}
                        >
                            {scanlator}
                        </TypographyMaxLines>
                    </CustomTooltip>
                )}
            </Stack>
        );
    },
);
