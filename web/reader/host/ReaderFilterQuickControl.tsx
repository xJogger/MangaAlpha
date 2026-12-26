/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';
import type { ReaderCustomFilter } from '@/features/reader/Reader.types.ts';
import {
    sanitizeMangaFilter,
    type ReaderMangaFilter,
} from '@/host/ReaderFilterTypes.ts';
import { useReaderHostI18n } from '@/host/useReaderHostI18n.ts';

export interface ReaderFilterQuickControlProps {
    customFilter: ReaderCustomFilter;
    update: (value: ReaderCustomFilter, commit?: boolean) => void;
    openFilters: () => void;
}

function summarize(
    mangaFilter: ReaderMangaFilter,
    rt: (key: string, vars?: Record<string, string | number>) => string,
): string {
    const parts: string[] = [];
    if (mangaFilter.antiMoire.enabled) {
        parts.push(rt('去网 {amount}%', { amount: mangaFilter.antiMoire.descreen }));
        if (mangaFilter.antiMoire.sharpenEnabled && mangaFilter.antiMoire.sharpenAmount > 0) {
            parts.push(rt('锐化 {amount}%', { amount: mangaFilter.antiMoire.sharpenAmount }));
        }
    }
    if (mangaFilter.level.enabled) parts.push(rt('色阶'));
    if (mangaFilter.monochrome.enabled) parts.push(rt('单色'));
    if (mangaFilter.colorTone.enabled) parts.push(rt('色彩基调'));
    if (mangaFilter.hsv.enabled || mangaFilter.colorSelect.enabled) parts.push(rt('色彩调整'));
    return parts.length > 0 ? parts.join(' · ') : rt('原图');
}

export const ReaderFilterQuickControl = ({
    customFilter,
    update,
    openFilters,
}: ReaderFilterQuickControlProps) => {
    const { rt } = useReaderHostI18n();
    const mangaFilter = sanitizeMangaFilter(customFilter.mangaFilter);
    const antiMoireEnabled = mangaFilter.antiMoire.enabled;
    const summaryText = summarize(mangaFilter, rt);

    const toggleAntiMoire = () => {
        const next = sanitizeMangaFilter({
            ...(mangaFilter as unknown as Record<string, unknown>),
            antiMoire: { ...mangaFilter.antiMoire, enabled: !antiMoireEnabled },
        });
        update({ ...customFilter, mangaFilter: next }, true);
    };

    return (
        <Box sx={{ display: 'flex', flexDirection: 'column', gap: 0.5, minWidth: 0, maxWidth: '100%' }}>
            <Typography
                variant="caption"
                noWrap
                title={summaryText}
                sx={{ color: 'text.secondary', maxWidth: '100%' }}
            >
                {summaryText}
            </Typography>
            <Stack direction="row" sx={{ gap: 0.5, flexWrap: 'wrap' }}>
                <Button
                    size="small"
                    variant={antiMoireEnabled ? 'contained' : 'outlined'}
                    aria-pressed={antiMoireEnabled}
                    onClick={toggleAntiMoire}
                >
                    {antiMoireEnabled ? rt('抗撞网已开启') : rt('一键抗撞网清晰')}
                </Button>
                <Button size="small" variant="text" onClick={openFilters}>
                    {rt('调色与抗撞网')}
                </Button>
            </Stack>
        </Box>
    );
};
