/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import { useEffect, useState } from 'react';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Chip from '@mui/material/Chip';
import Collapse from '@mui/material/Collapse';
import Divider from '@mui/material/Divider';
import FormControlLabel from '@mui/material/FormControlLabel';
import MenuItem from '@mui/material/MenuItem';
import Slider from '@mui/material/Slider';
import Stack from '@mui/material/Stack';
import Switch from '@mui/material/Switch';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';
import type { ReaderCustomFilter } from '@/features/reader/Reader.types.ts';
import {
    MANGA_FILTER_LIMITS,
    MANGA_FILTER_PRESET_LIST,
    computeLevelCurveLUT,
    matchMangaFilterPreset,
    sanitizeMangaFilter,
    type ReaderMangaFilter,
    type ResizeInterpolationMode,
} from '@/host/ReaderFilterTypes.ts';
import { useReaderHostI18n } from '@/host/useReaderHostI18n.ts';

export interface MangaFilterSettingsProps {
    customFilter: ReaderCustomFilter;
    update: (value: ReaderCustomFilter, commit?: boolean) => void;
    /** True while editing the global defaults instead of a single series. */
    isGlobalDefault?: boolean;
    /** True when the current series inherits the global defaults. */
    isDefault?: boolean;
    onFollowGlobal?: () => void;
    onMakeGlobal?: () => void;
}

type HostTranslator = (key: string, vars?: Record<string, string | number>) => string;

function getInterpolationOptions(rt: HostTranslator): { value: ResizeInterpolationMode; label: string }[] {
    return [
        { value: 'lanczos3', label: rt('Lanczos3（锐利）') },
        { value: 'spline36', label: rt('Spline36（平稳）') },
        { value: 'mitchell', label: rt('Mitchell（柔和去网）') },
        { value: 'bicubic', label: rt('Bicubic（经典）') },
        { value: 'bilinear', label: rt('Bilinear（最快）') },
        { value: 'area', label: rt('Area（区域平均）') },
    ];
}

function getPaperSwatches(rt: HostTranslator): { color: string; label: string }[] {
    return [
        { color: '#ffffff', label: rt('纯白') },
        { color: '#f3ead8', label: rt('暖米') },
        { color: '#e8d9b5', label: rt('羊皮') },
        { color: '#dce8d5', label: rt('浅绿') },
    ];
}

interface FilterSliderProps {
    label: string;
    value: number;
    min: number;
    max: number;
    step?: number;
    disabled?: boolean;
    format?: (value: number) => string;
    onChange: (value: number) => void;
    onChangeCommitted: (value: number) => void;
}

const FilterSlider = ({
    label,
    value,
    min,
    max,
    step = 1,
    disabled,
    format,
    onChange,
    onChangeCommitted,
}: FilterSliderProps) => {
    const read = (next: number | number[]) => (Array.isArray(next) ? next[0] : next);
    return (
        <Box sx={{ minWidth: 0 }}>
            <Stack direction="row" sx={{ justifyContent: 'space-between', alignItems: 'baseline', gap: 1 }}>
                <Typography variant="caption" sx={{ color: 'text.secondary' }}>
                    {label}
                </Typography>
                <Typography variant="caption" sx={{ fontVariantNumeric: 'tabular-nums' }}>
                    {format ? format(value) : value}
                </Typography>
            </Stack>
            <Slider
                size="small"
                aria-label={label}
                value={value}
                min={min}
                max={max}
                step={step}
                disabled={disabled}
                onChange={(_, next) => onChange(read(next))}
                onChangeCommitted={(_, next) => onChangeCommitted(read(next))}
            />
        </Box>
    );
};

const ToggleRow = ({
    label,
    checked,
    onChange,
    disabled,
}: {
    label: string;
    checked: boolean;
    onChange: (checked: boolean) => void;
    disabled?: boolean;
}) => (
    <FormControlLabel
        sx={{ m: 0, justifyContent: 'space-between', width: '100%' }}
        labelPlacement="start"
        disabled={disabled}
        control={
            <Switch
                size="small"
                checked={checked}
                onChange={(event) => onChange(event.target.checked)}
                slotProps={{ input: { 'aria-label': label } }}
            />
        }
        label={<Typography variant="body2">{label}</Typography>}
    />
);

const SectionTitle = ({ title, hint }: { title: string; hint?: string }) => (
    <Box>
        <Typography variant="subtitle2">{title}</Typography>
        {hint ? (
            <Typography variant="caption" sx={{ color: 'text.secondary' }}>
                {hint}
            </Typography>
        ) : null}
    </Box>
);

export const MangaFilterSettings = ({
    customFilter,
    update,
    isGlobalDefault = false,
    isDefault = false,
    onFollowGlobal,
    onMakeGlobal,
}: MangaFilterSettingsProps) => {
    const { rt } = useReaderHostI18n();
    const mangaFilter = sanitizeMangaFilter(customFilter.mangaFilter);
    const interpolationOptions = getInterpolationOptions(rt);
    const paperSwatches = getPaperSwatches(rt);
    const [toneOpen, setToneOpen] = useState(() => mangaFilter.colorTone.enabled);
    const [hsvOpen, setHsvOpen] = useState(
        () => mangaFilter.hsv.enabled || mangaFilter.colorSelect.enabled,
    );
    const activePreset = matchMangaFilterPreset(mangaFilter);

    useEffect(() => {
        if (mangaFilter.hsv.enabled || mangaFilter.colorSelect.enabled) setHsvOpen(true);
    }, [mangaFilter.hsv.enabled, mangaFilter.colorSelect.enabled]);

    useEffect(() => {
        if (mangaFilter.colorTone.enabled) setToneOpen(true);
    }, [mangaFilter.colorTone.enabled]);

    const commitFilter = (next: ReaderMangaFilter, commit = true) => {
        update({ ...customFilter, mangaFilter: next }, commit);
    };

    const patchModule = <K extends keyof ReaderMangaFilter>(
        key: K,
        patch: Partial<ReaderMangaFilter[K]>,
        commit: boolean,
    ) => {
        const next = sanitizeMangaFilter({
            ...(mangaFilter as unknown as Record<string, unknown>),
            [key]: { ...(mangaFilter[key] as unknown as Record<string, unknown>), ...patch },
        });
        commitFilter(next, commit);
    };

    const { antiMoire, level, monochrome, colorTone, hsv, colorSelect } = mangaFilter;
    const levelLut = computeLevelCurveLUT(level, 65);
    const curvePoints = levelLut
        .map((value, index) => `${(index / (levelLut.length - 1)) * 100},${(1 - value) * 100}`)
        .join(' ');

    return (
        <Stack sx={{ gap: 2, minWidth: 0 }}>
            <SectionTitle
                title={rt('漫画滤镜与抗撞网')}
                hint={rt('GPU 烘焙：去网纹、缩放、锐化与调色一次完成')}
            />

            <Box
                sx={{
                    px: 1.25,
                    py: 1,
                    borderRadius: 1,
                    bgcolor: 'action.hover',
                    display: 'flex',
                    flexDirection: 'column',
                    gap: 0.75,
                }}
            >
                <Typography variant="body2" sx={{ fontWeight: 600 }}>
                    {isGlobalDefault
                        ? rt('全局默认滤镜')
                        : isDefault
                          ? rt('跟随全局默认')
                          : rt('本漫画单独设置')}
                </Typography>
                <Typography variant="caption" sx={{ color: 'text.secondary' }}>
                    {isGlobalDefault
                        ? rt('未单独设置滤镜的作品都会使用这里的配置。')
                        : isDefault
                          ? rt('修改任意选项后会为本漫画创建独立配置。')
                          : rt('当前配置只影响本漫画，不会改动全局默认。')}
                </Typography>
                {!isGlobalDefault ? (
                    <Stack direction="row" sx={{ gap: 1, flexWrap: 'wrap' }}>
                        {!isDefault && onFollowGlobal ? (
                            <Button size="small" variant="outlined" onClick={onFollowGlobal}>
                                {rt('恢复跟随全局')}
                            </Button>
                        ) : null}
                        {onMakeGlobal ? (
                            <Button size="small" variant="outlined" onClick={onMakeGlobal}>
                                {rt('设为全局默认')}
                            </Button>
                        ) : null}
                    </Stack>
                ) : null}
            </Box>

            <Box>
                <Typography variant="caption" sx={{ color: 'text.secondary' }}>
                    {rt('预设')}
                </Typography>
                <Stack direction="row" sx={{ gap: 0.75, flexWrap: 'wrap', mt: 0.5 }}>
                    {MANGA_FILTER_PRESET_LIST.map((preset) => (
                        <Chip
                            key={preset.id}
                            size="small"
                            label={rt(preset.label)}
                            title={preset.description ? rt(preset.description) : undefined}
                            color={activePreset === preset.id ? 'primary' : 'default'}
                            variant={activePreset === preset.id ? 'filled' : 'outlined'}
                            onClick={() => {
                                if (preset.filter.colorTone.enabled) setToneOpen(true);
                                if (preset.filter.hsv.enabled || preset.filter.colorSelect.enabled) {
                                    setHsvOpen(true);
                                }
                                commitFilter(preset.filter, true);
                            }}
                        />
                    ))}
                </Stack>
            </Box>

            <Divider />

            <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1 }}>
                <ToggleRow
                    label={rt('抗撞网 / 去网纹')}
                    checked={antiMoire.enabled}
                    onChange={(checked) => patchModule('antiMoire', { enabled: checked }, true)}
                />
                <TextField
                    select
                    size="small"
                    label={rt('缩放插值')}
                    value={antiMoire.interpolation}
                    disabled={!antiMoire.enabled}
                    onChange={(event) =>
                        patchModule(
                            'antiMoire',
                            { interpolation: event.target.value as ResizeInterpolationMode },
                            true,
                        )
                    }
                    sx={{ width: '100%' }}
                >
                    {interpolationOptions.map((option) => (
                        <MenuItem key={option.value} value={option.value}>
                            {option.label}
                        </MenuItem>
                    ))}
                </TextField>
                <FilterSlider
                    label={rt('去网强度')}
                    value={antiMoire.descreen}
                    min={MANGA_FILTER_LIMITS.antiMoire.descreen.min}
                    max={MANGA_FILTER_LIMITS.antiMoire.descreen.max}
                    disabled={!antiMoire.enabled}
                    format={(value) => `${value}%`}
                    onChange={(value) => patchModule('antiMoire', { descreen: value }, false)}
                    onChangeCommitted={(value) => patchModule('antiMoire', { descreen: value }, true)}
                />
                <ToggleRow
                    label={rt('仅大图缩小时自适应生效（推荐）')}
                    checked={antiMoire.scaleAdaptive !== false}
                    disabled={!antiMoire.enabled}
                    onChange={(checked) => patchModule('antiMoire', { scaleAdaptive: checked }, true)}
                />
                <ToggleRow
                    label={rt('不放大超过原图分辨率')}
                    checked={antiMoire.dotKeep}
                    disabled={!antiMoire.enabled}
                    onChange={(checked) => patchModule('antiMoire', { dotKeep: checked }, true)}
                />
                <ToggleRow
                    label={rt('USM 锐化')}
                    checked={antiMoire.sharpenEnabled}
                    disabled={!antiMoire.enabled}
                    onChange={(checked) => patchModule('antiMoire', { sharpenEnabled: checked }, true)}
                />
                <FilterSlider
                    label={rt('锐化强度')}
                    value={antiMoire.sharpenAmount}
                    min={MANGA_FILTER_LIMITS.antiMoire.sharpenAmount.min}
                    max={MANGA_FILTER_LIMITS.antiMoire.sharpenAmount.max}
                    disabled={!antiMoire.enabled || !antiMoire.sharpenEnabled}
                    format={(value) => `${value}%`}
                    onChange={(value) => patchModule('antiMoire', { sharpenAmount: value }, false)}
                    onChangeCommitted={(value) => patchModule('antiMoire', { sharpenAmount: value }, true)}
                />
                <FilterSlider
                    label={rt('锐化半径')}
                    value={antiMoire.sharpenRadius}
                    min={MANGA_FILTER_LIMITS.antiMoire.sharpenRadius.min}
                    max={MANGA_FILTER_LIMITS.antiMoire.sharpenRadius.max}
                    step={MANGA_FILTER_LIMITS.antiMoire.sharpenRadius.step}
                    disabled={!antiMoire.enabled || !antiMoire.sharpenEnabled}
                    format={(value) => `${value.toFixed(1)} px`}
                    onChange={(value) => patchModule('antiMoire', { sharpenRadius: value }, false)}
                    onChangeCommitted={(value) => patchModule('antiMoire', { sharpenRadius: value }, true)}
                />
                <FilterSlider
                    label={rt('锐化阈值')}
                    value={antiMoire.sharpenThreshold}
                    min={MANGA_FILTER_LIMITS.antiMoire.sharpenThreshold.min}
                    max={MANGA_FILTER_LIMITS.antiMoire.sharpenThreshold.max}
                    disabled={!antiMoire.enabled || !antiMoire.sharpenEnabled}
                    onChange={(value) => patchModule('antiMoire', { sharpenThreshold: value }, false)}
                    onChangeCommitted={(value) => patchModule('antiMoire', { sharpenThreshold: value }, true)}
                />
            </Box>

            <Divider />

            <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1 }}>
                <ToggleRow
                    label={rt('色阶（Levels）')}
                    checked={level.enabled}
                    onChange={(checked) => patchModule('level', { enabled: checked }, true)}
                />
                <Box
                    sx={{
                        width: '100%',
                        height: 104,
                        borderRadius: 1,
                        border: '1px solid',
                        borderColor: 'divider',
                        bgcolor: 'action.hover',
                        color: 'primary.main',
                        overflow: 'hidden',
                        opacity: level.enabled ? 1 : 0.45,
                    }}
                >
                    <svg viewBox="0 0 100 100" preserveAspectRatio="none" width="100%" height="100%">
                        {[0, 25, 50, 75, 100].map((position) => (
                            <g key={`grid-${position}`} stroke="currentColor" opacity={0.16} strokeWidth={0.5}>
                                <line x1={position} y1={0} x2={position} y2={100} />
                                <line x1={0} y1={position} x2={100} y2={position} />
                            </g>
                        ))}
                        <polyline
                            fill="none"
                            stroke="currentColor"
                            strokeWidth={1.6}
                            vectorEffect="non-scaling-stroke"
                            points={curvePoints}
                        />
                    </svg>
                </Box>
                <FilterSlider
                    label={rt('黑场')}
                    value={level.black}
                    min={MANGA_FILTER_LIMITS.level.black.min}
                    max={MANGA_FILTER_LIMITS.level.black.max}
                    disabled={!level.enabled}
                    format={(value) => `${value}%`}
                    onChange={(value) => patchModule('level', { black: value }, false)}
                    onChangeCommitted={(value) => patchModule('level', { black: value }, true)}
                />
                <FilterSlider
                    label={rt('白场')}
                    value={level.white}
                    min={MANGA_FILTER_LIMITS.level.white.min}
                    max={MANGA_FILTER_LIMITS.level.white.max}
                    disabled={!level.enabled}
                    format={(value) => `${value}%`}
                    onChange={(value) => patchModule('level', { white: value }, false)}
                    onChangeCommitted={(value) => patchModule('level', { white: value }, true)}
                />
                <FilterSlider
                    label={rt('中间调')}
                    value={level.center}
                    min={MANGA_FILTER_LIMITS.level.center.min}
                    max={MANGA_FILTER_LIMITS.level.center.max}
                    disabled={!level.enabled}
                    format={(value) => `${value}%`}
                    onChange={(value) => patchModule('level', { center: value }, false)}
                    onChangeCommitted={(value) => patchModule('level', { center: value }, true)}
                />
                <FilterSlider
                    label={rt('输出黑场')}
                    value={level.minimum}
                    min={MANGA_FILTER_LIMITS.level.minimum.min}
                    max={MANGA_FILTER_LIMITS.level.minimum.max}
                    disabled={!level.enabled}
                    format={(value) => `${value}%`}
                    onChange={(value) => patchModule('level', { minimum: value }, false)}
                    onChangeCommitted={(value) => patchModule('level', { minimum: value }, true)}
                />
                <FilterSlider
                    label={rt('输出白场')}
                    value={level.maximum}
                    min={MANGA_FILTER_LIMITS.level.maximum.min}
                    max={MANGA_FILTER_LIMITS.level.maximum.max}
                    disabled={!level.enabled}
                    format={(value) => `${value}%`}
                    onChange={(value) => patchModule('level', { maximum: value }, false)}
                    onChangeCommitted={(value) => patchModule('level', { maximum: value }, true)}
                />
            </Box>

            <Divider />

            <Box sx={{ display: 'flex', flexDirection: 'column', gap: 1 }}>
                <ToggleRow
                    label={rt('单色 / 纸张着色')}
                    checked={monochrome.enabled}
                    onChange={(checked) => patchModule('monochrome', { enabled: checked }, true)}
                />
                <FilterSlider
                    label={rt('单色强度')}
                    value={monochrome.intensity}
                    min={MANGA_FILTER_LIMITS.monochrome.intensity.min}
                    max={MANGA_FILTER_LIMITS.monochrome.intensity.max}
                    disabled={!monochrome.enabled}
                    format={(value) => `${value}%`}
                    onChange={(value) => patchModule('monochrome', { intensity: value }, false)}
                    onChangeCommitted={(value) => patchModule('monochrome', { intensity: value }, true)}
                />
                <Box>
                    <Typography variant="caption" sx={{ color: 'text.secondary' }}>
                        {rt('纸张颜色')}
                    </Typography>
                    <Stack direction="row" sx={{ gap: 1, flexWrap: 'wrap', mt: 0.5, alignItems: 'center' }}>
                        {paperSwatches.map((swatch) => (
                            <Button
                                key={swatch.color}
                                size="small"
                                aria-label={rt('纸张颜色 {label}', { label: swatch.label })}
                                title={swatch.label}
                                onClick={() =>
                                    patchModule('monochrome', { tintColor: swatch.color }, true)
                                }
                                disabled={!monochrome.enabled}
                                sx={{
                                    minWidth: 0,
                                    width: 34,
                                    height: 34,
                                    p: 0,
                                    borderRadius: '50%',
                                    bgcolor: swatch.color,
                                    border: '2px solid',
                                    borderColor:
                                        monochrome.tintColor.toLowerCase() === swatch.color
                                            ? 'primary.main'
                                            : 'divider',
                                    '&:hover': { bgcolor: swatch.color, opacity: 0.85 },
                                }}
                            />
                        ))}
                        <Box
                            component="label"
                            sx={{
                                width: 34,
                                height: 34,
                                borderRadius: '50%',
                                border: '2px dashed',
                                borderColor: 'divider',
                                display: 'inline-flex',
                                alignItems: 'center',
                                justifyContent: 'center',
                                cursor: monochrome.enabled ? 'pointer' : 'not-allowed',
                                opacity: monochrome.enabled ? 1 : 0.5,
                                overflow: 'hidden',
                            }}
                            title={rt('自定义纸张颜色')}
                        >
                            <input
                                type="color"
                                aria-label={rt('自定义纸张颜色')}
                                value={monochrome.tintColor}
                                disabled={!monochrome.enabled}
                                onChange={(event) =>
                                    patchModule('monochrome', { tintColor: event.target.value }, true)
                                }
                                style={{
                                    width: 48,
                                    height: 48,
                                    padding: 0,
                                    border: 'none',
                                    background: 'transparent',
                                    cursor: 'inherit',
                                }}
                            />
                        </Box>
                    </Stack>
                </Box>
            </Box>

            <Divider />

            <Box>
                <Button
                    size="small"
                    variant="text"
                    fullWidth
                    aria-expanded={toneOpen}
                    onClick={() => setToneOpen((open) => !open)}
                    sx={{ justifyContent: 'space-between' }}
                >
                    <span>{rt('色彩基调')}</span>
                    <span>{toneOpen ? rt('收起') : rt('展开')}</span>
                </Button>
                <Collapse in={toneOpen} unmountOnExit>
                    <Stack sx={{ gap: 1, pt: 1 }}>
                        <ToggleRow
                            label={rt('启用色彩基调')}
                            checked={colorTone.enabled}
                            onChange={(checked) => patchModule('colorTone', { enabled: checked }, true)}
                        />
                        <Stack direction="row" sx={{ gap: 1.5 }}>
                            <Box sx={{ flex: 1, minWidth: 0 }}>
                                <Typography variant="caption" sx={{ color: 'text.secondary' }}>
                                    {rt('暗部颜色')}
                                </Typography>
                                <input
                                    type="color"
                                    aria-label={rt('暗部颜色')}
                                    value={colorTone.darkColor}
                                    disabled={!colorTone.enabled}
                                    onChange={(event) =>
                                        patchModule('colorTone', { darkColor: event.target.value }, true)
                                    }
                                    style={{ display: 'block', width: '100%', height: 30, border: 'none', padding: 0 }}
                                />
                            </Box>
                            <Box sx={{ flex: 1, minWidth: 0 }}>
                                <Typography variant="caption" sx={{ color: 'text.secondary' }}>
                                    {rt('亮部颜色')}
                                </Typography>
                                <input
                                    type="color"
                                    aria-label={rt('亮部颜色')}
                                    value={colorTone.lightColor}
                                    disabled={!colorTone.enabled}
                                    onChange={(event) =>
                                        patchModule('colorTone', { lightColor: event.target.value }, true)
                                    }
                                    style={{ display: 'block', width: '100%', height: 30, border: 'none', padding: 0 }}
                                />
                            </Box>
                        </Stack>
                        <FilterSlider
                            label={rt('基调强度')}
                            value={colorTone.toneAmount}
                            min={MANGA_FILTER_LIMITS.colorTone.toneAmount.min}
                            max={MANGA_FILTER_LIMITS.colorTone.toneAmount.max}
                            disabled={!colorTone.enabled}
                            format={(value) => `${value}%`}
                            onChange={(value) => patchModule('colorTone', { toneAmount: value }, false)}
                            onChangeCommitted={(value) => patchModule('colorTone', { toneAmount: value }, true)}
                        />
                        <FilterSlider
                            label={rt('去色程度')}
                            value={colorTone.desaturation}
                            min={MANGA_FILTER_LIMITS.colorTone.desaturation.min}
                            max={MANGA_FILTER_LIMITS.colorTone.desaturation.max}
                            disabled={!colorTone.enabled}
                            format={(value) => `${value}%`}
                            onChange={(value) => patchModule('colorTone', { desaturation: value }, false)}
                            onChangeCommitted={(value) => patchModule('colorTone', { desaturation: value }, true)}
                        />
                    </Stack>
                </Collapse>
            </Box>

            <Box>
                <Button
                    size="small"
                    variant="text"
                    fullWidth
                    aria-expanded={hsvOpen}
                    onClick={() => setHsvOpen((open) => !open)}
                    sx={{ justifyContent: 'space-between' }}
                >
                    <span>{rt('HSV 与色彩选择')}</span>
                    <span>{hsvOpen ? rt('收起') : rt('展开')}</span>
                </Button>
                <Collapse in={hsvOpen} unmountOnExit>
                    <Stack sx={{ gap: 1, pt: 1 }}>
                        <ToggleRow
                            label={rt('启用 HSV 调整')}
                            checked={hsv.enabled}
                            onChange={(checked) => patchModule('hsv', { enabled: checked }, true)}
                        />
                        <FilterSlider
                            label={rt('色相旋转')}
                            value={hsv.hue}
                            min={MANGA_FILTER_LIMITS.hsv.hue.min}
                            max={MANGA_FILTER_LIMITS.hsv.hue.max}
                            disabled={!hsv.enabled}
                            format={(value) => `${value}°`}
                            onChange={(value) => patchModule('hsv', { hue: value }, false)}
                            onChangeCommitted={(value) => patchModule('hsv', { hue: value }, true)}
                        />
                        <FilterSlider
                            label={rt('饱和度调整')}
                            value={hsv.saturation}
                            min={MANGA_FILTER_LIMITS.hsv.saturation.min}
                            max={MANGA_FILTER_LIMITS.hsv.saturation.max}
                            disabled={!hsv.enabled}
                            format={(value) => `${value}%`}
                            onChange={(value) => patchModule('hsv', { saturation: value }, false)}
                            onChangeCommitted={(value) => patchModule('hsv', { saturation: value }, true)}
                        />
                        <FilterSlider
                            label={rt('明度调整')}
                            value={hsv.value}
                            min={MANGA_FILTER_LIMITS.hsv.value.min}
                            max={MANGA_FILTER_LIMITS.hsv.value.max}
                            disabled={!hsv.enabled}
                            format={(value) => `${value}%`}
                            onChange={(value) => patchModule('hsv', { value: value }, false)}
                            onChangeCommitted={(value) => patchModule('hsv', { value: value }, true)}
                        />
                        <Divider />
                        <ToggleRow
                            label={rt('启用色彩选择')}
                            checked={colorSelect.enabled}
                            onChange={(checked) => patchModule('colorSelect', { enabled: checked }, true)}
                        />
                        <FilterSlider
                            label={rt('目标色相')}
                            value={colorSelect.hue}
                            min={MANGA_FILTER_LIMITS.colorSelect.hue.min}
                            max={MANGA_FILTER_LIMITS.colorSelect.hue.max}
                            disabled={!colorSelect.enabled}
                            format={(value) => `${value}°`}
                            onChange={(value) => patchModule('colorSelect', { hue: value }, false)}
                            onChangeCommitted={(value) => patchModule('colorSelect', { hue: value }, true)}
                        />
                        <FilterSlider
                            label={rt('色彩范围')}
                            value={colorSelect.range}
                            min={MANGA_FILTER_LIMITS.colorSelect.range.min}
                            max={MANGA_FILTER_LIMITS.colorSelect.range.max}
                            disabled={!colorSelect.enabled}
                            format={(value) => `${value}%`}
                            onChange={(value) => patchModule('colorSelect', { range: value }, false)}
                            onChangeCommitted={(value) => patchModule('colorSelect', { range: value }, true)}
                        />
                        <FilterSlider
                            label={rt('过渡曲线')}
                            value={colorSelect.curve}
                            min={MANGA_FILTER_LIMITS.colorSelect.curve.min}
                            max={MANGA_FILTER_LIMITS.colorSelect.curve.max}
                            disabled={!colorSelect.enabled}
                            format={(value) => (value / 100).toFixed(2)}
                            onChange={(value) => patchModule('colorSelect', { curve: value }, false)}
                            onChangeCommitted={(value) => patchModule('colorSelect', { curve: value }, true)}
                        />
                    </Stack>
                </Collapse>
            </Box>
        </Stack>
    );
};
