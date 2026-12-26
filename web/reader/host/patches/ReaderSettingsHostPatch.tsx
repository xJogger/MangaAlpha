/*
 * Copyright (C) Contributors to the Suwayomi project
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import Button from '@mui/material/Button';
import Stack from '@mui/material/Stack';
import { useLingui } from '@lingui/react/macro';
import { CheckboxInput } from '@/base/components/inputs/CheckboxInput.tsx';
import { TabPanel } from '@/base/components/tabs/TabPanel.tsx';
import type { MangaGenreInfo, MangaIdInfo, MangaMetaInfo, MangaSourceNameInfo } from '@/features/manga/Manga.types.ts';
import { Mangas } from '@/features/manga/services/Mangas.ts';
import { extractOriginalKey } from '@/features/metadata/Metadata.utils.ts';
import type {
    IReaderSettings,
    IReaderSettingsWithDefaultFlag,
    ReaderCustomFilter,
    ReaderSettingsTypeProps,
} from '@/features/reader/Reader.types.ts';
import {
    ProgressBarPosition,
    ReaderBackgroundColor,
    ReaderExitMode,
    ReaderPageScaleMode,
    ReadingDirection,
    ReadingMode,
} from '@/features/reader/Reader.types.ts';
import { ReaderService } from '@/features/reader/services/ReaderService.ts';
import { ReaderSettingTab } from '@/features/reader/settings/ReaderSettings.constants.tsx';
import { isOffsetDoubleSpreadPagesEditable } from '@/features/reader/settings/ReaderSettings.utils.tsx';
import { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';
import { DEFAULT_MANGA_FILTER, sanitizeMangaFilter } from '@/host/ReaderFilterTypes.ts';
import {
    DEFAULT_BUBBLE_SETTINGS,
    sanitizeBubbleSettings,
    type BubbleMagnifierSettings,
} from '@/host/BubbleDetectorTypes.ts';
import { ReaderFilterQuickControl } from '@/host/ReaderFilterQuickControl.tsx';
import { ReaderBubbleQuickControl } from '@/host/ReaderBubbleQuickControl.tsx';
import { ReaderBubbleSettings } from '@/host/ReaderBubbleSettings.tsx';
import { useReaderHostI18n } from '@/host/useReaderHostI18n.ts';

export const HOST_DEFAULT_READER_SETTINGS_OVERRIDES: Partial<IReaderSettings> = {
    progressBarPosition: ProgressBarPosition.BOTTOM,
    pageScaleMode:
        typeof window !== 'undefined' && window.innerWidth >= 900
            ? ReaderPageScaleMode.SCREEN
            : ReaderPageScaleMode.WIDTH,
    readingDirection: ReadingDirection.RTL,
    readingMode:
        typeof window !== 'undefined' && window.innerWidth >= 900
            ? ReadingMode.DOUBLE_PAGE
            : ReadingMode.SINGLE_PAGE,
    exitMode: ReaderExitMode.MANGA,
    backgroundColor: ReaderBackgroundColor.BLACK,
    shouldShowReadingModePreview: false,
    shouldShowTapZoneLayoutPreview: false,
    shouldCropBorders: typeof window !== 'undefined' && window.innerWidth < 900,
    bubbleMagnifier: DEFAULT_BUBBLE_SETTINGS,
};

export { DEFAULT_MANGA_FILTER, DEFAULT_BUBBLE_SETTINGS };

export function isAutoWebtoonModeHost(
    manga: MangaIdInfo & MangaGenreInfo & MangaSourceNameInfo & MangaMetaInfo,
    shouldUseAutoWebtoonMode: IReaderSettings['shouldUseAutoWebtoonMode'],
    readingMode: IReaderSettingsWithDefaultFlag['readingMode'],
): boolean {
    if (!readingMode.isDefault) return false;
    const policy = KomgaHostBridge.getSeriesAutoWebtoonPolicy(manga.id);
    if (policy.suppressAutoWebtoon) return false;
    if (policy.forceWebtoon) return true;
    if (!shouldUseAutoWebtoonMode) return false;
    const detectedByRatio =
        KomgaHostBridge.isAutoWebtoonDetected(manga.id) ||
        Boolean(manga.meta?.some((meta) => meta.key === 'fk115_autoWebtoonDetected' && meta.value === '1'));
    return detectedByRatio || Mangas.isLongStripType(manga);
}

export function resolveAutoReadingModeSettings(
    mangaId: number,
    shouldUseWebtoonMode: boolean,
    settingsWithDefaultProfileFallback: IReaderSettingsWithDefaultFlag,
    defaultSettings: IReaderSettings,
    defaultSettingsMetadata: Record<string, unknown> | undefined,
): {
    automaticMode: ReadingMode | undefined;
    profile: ReadingMode;
    defaultSettingsWithAutoReadingMode: IReaderSettings;
} {
    const { readingDirection } = KomgaHostBridge.getSeriesAutoWebtoonPolicy(mangaId);
    const automaticMode = shouldUseWebtoonMode
        ? ReadingMode.WEBTOON
        : settingsWithDefaultProfileFallback.readingMode.isDefault && readingDirection === 'VERTICAL'
          ? ReadingMode.CONTINUOUS_VERTICAL
          : undefined;
    const profile = automaticMode ?? settingsWithDefaultProfileFallback.readingMode.value;
    const hasExplicitGlobalPageScaleMode = Boolean(
        defaultSettingsMetadata &&
            Object.keys(defaultSettingsMetadata).some((key) => extractOriginalKey(key) === 'pageScaleMode'),
    );
    const defaultSettingsWithAutoReadingMode: IReaderSettings = {
        ...defaultSettings,
        readingMode: automaticMode ?? defaultSettings.readingMode,
        ...(profile === ReadingMode.WEBTOON && !hasExplicitGlobalPageScaleMode
            ? { pageScaleMode: ReaderPageScaleMode.WIDTH }
            : {}),
    };
    return { automaticMode, profile, defaultSettingsWithAutoReadingMode };
}

export function applyEffectiveReadingDirectionAndMode(
    finalSettings: IReaderSettingsWithDefaultFlag,
    mangaId: number,
    currentChapterId: number | undefined,
    automaticMode: ReadingMode | undefined,
): void {
    const effectiveReadingDirection = KomgaHostBridge.resolveEffectiveReadingDirection(mangaId, currentChapterId);
    if (automaticMode !== undefined) {
        finalSettings.readingMode.value = automaticMode;
    }
    if (finalSettings.readingDirection.isDefault) {
        if (effectiveReadingDirection === 'LEFT_TO_RIGHT') {
            finalSettings.readingDirection.value = ReadingDirection.LTR;
        } else if (effectiveReadingDirection === 'RIGHT_TO_LEFT') {
            finalSettings.readingDirection.value = ReadingDirection.RTL;
        }
    }
}

export function convertCustomFilterMeta(
    value: string,
    defaultValue: ReaderCustomFilter,
    convertToObject: <T>(raw: string, fallback: T) => T,
): ReaderCustomFilter {
    const merged = convertToObject<ReaderCustomFilter>(value, defaultValue);
    return {
        ...merged,
        mangaFilter: sanitizeMangaFilter(merged.mangaFilter),
    };
}

export function convertBubbleMagnifierMeta(
    value: string,
    defaultValue: BubbleMagnifierSettings,
    convertToObject: <T>(raw: string, fallback: T) => T,
): BubbleMagnifierSettings {
    let parsed: unknown = undefined;
    try {
        parsed = JSON.parse(value);
    } catch {
        parsed = convertToObject<BubbleMagnifierSettings>(value, defaultValue);
    }
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
        return sanitizeBubbleSettings(defaultValue ?? DEFAULT_BUBBLE_SETTINGS);
    }
    const raw = parsed as Record<string, unknown>;
    const hasExplicitMode = typeof raw.magnifierMode === 'string' || typeof raw.mode === 'string';
    const base = sanitizeBubbleSettings(defaultValue ?? DEFAULT_BUBBLE_SETTINGS);
    const merged = hasExplicitMode
        ? { ...base, ...raw }
        : { ...base, ...raw, magnifierMode: undefined, mode: undefined };
    return sanitizeBubbleSettings(merged);
}

export const OffsetDoubleSpreadsSetting = ({
    settings,
    isDefaultable,
    updateSetting,
    onDefault,
}: {
    settings: IReaderSettingsWithDefaultFlag;
    isDefaultable?: boolean;
    updateSetting: (...args: Parameters<typeof ReaderService.updateSetting>) => ReturnType<typeof ReaderService.updateSetting>;
    onDefault?: ReaderSettingsTypeProps['onDefault'];
}) => {
    const { t } = useLingui();
    const { rt } = useReaderHostI18n();
    return (
        <Stack direction="row" sx={{ flexWrap: 'wrap', alignItems: 'center', gap: 1 }}>
            <CheckboxInput
                primaryText={isDefaultable ? t`Offset double spreads` : rt('默认调整双页错位')}
                secondaryText={
                    isDefaultable
                        ? settings.shouldOffsetDoubleSpreads.isDefault
                            ? rt('跟随全局')
                            : rt('本漫画单独设置')
                        : undefined
                }
                checked={settings.shouldOffsetDoubleSpreads.value}
                disabled={isDefaultable && !isOffsetDoubleSpreadPagesEditable(settings.readingMode.value)}
                onChange={(_, checked) => updateSetting('shouldOffsetDoubleSpreads', checked)}
            />
            {isDefaultable && !settings.shouldOffsetDoubleSpreads.isDefault && (
                <Button size="small" onClick={() => onDefault?.('shouldOffsetDoubleSpreads')}>
                    {rt('恢复跟随全局')}
                </Button>
            )}
        </Stack>
    );
};

export const ReaderQuickControlsHost = ({
    customFilter,
    bubbleMagnifier,
    openSettings,
}: {
    customFilter: ReaderCustomFilter;
    bubbleMagnifier: BubbleMagnifierSettings;
    openSettings: (tab?: number) => void;
}) => (
    <>
        <ReaderFilterQuickControl
            customFilter={customFilter}
            update={(value, commit) => ReaderService.updateSetting('customFilter', value, commit)}
            openFilters={() => openSettings(ReaderSettingTab.FILTER)}
        />
        <ReaderBubbleQuickControl
            bubbleMagnifier={bubbleMagnifier}
            update={(value, commit) => ReaderService.updateSetting('bubbleMagnifier', value, commit)}
            openSettings={() => openSettings(ReaderSettingTab.BUBBLE)}
        />
    </>
);

export const ReaderBubbleSettingsTabPanel = ({
    id,
    activeTab,
    areDefaultSettings,
    settings,
    updateSetting,
    deleteSetting,
}: {
    id: ReaderSettingTab;
    activeTab: number;
    areDefaultSettings?: boolean;
    settings: IReaderSettingsWithDefaultFlag;
    updateSetting: (...args: Parameters<typeof ReaderService.updateSetting>) => ReturnType<typeof ReaderService.updateSetting>;
    deleteSetting?: (...args: Parameters<typeof ReaderService.deleteSetting>) => ReturnType<typeof ReaderService.deleteSetting>;
}) => (
    <TabPanel key={id} index={id} currentIndex={activeTab} sx={{ p: areDefaultSettings ? 2 : undefined }}>
        <ReaderBubbleSettings
            settings={settings}
            updateSetting={(...args) => updateSetting(...args)}
            // @ts-expect-error - TS2322: Type boolean is not assignable to type true
            isDefaultable={!areDefaultSettings}
            onDefault={(...args) => deleteSetting?.(...args)}
        />
    </TabPanel>
);
