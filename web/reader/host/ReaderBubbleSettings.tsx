/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import { useEffect, useMemo, useState } from 'react';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Divider from '@mui/material/Divider';
import FormControlLabel from '@mui/material/FormControlLabel';
import MenuItem from '@mui/material/MenuItem';
import Select from '@mui/material/Select';
import Slider from '@mui/material/Slider';
import Stack from '@mui/material/Stack';
import Switch from '@mui/material/Switch';
import Typography from '@mui/material/Typography';
import type { ReaderSettingsTypeProps } from '@/features/reader/Reader.types.ts';
import {
    BUBBLE_DISPLAY_STYLE_VALUES,
    BUBBLE_HARDWARE_UNSUPPORTED_MESSAGE,
    BUBBLE_MAGNIFIER_ZOOM_VALUES,
    clampFreeLoupeZoom,
    DEFAULT_BUBBLE_SETTINGS,
    DEFAULT_FREE_LOUPE_KEY,
    formatFreeLoupeKeyLabel,
    FREE_LOUPE_SIZE_VALUES,
    FREE_LOUPE_ZOOM_MAX,
    FREE_LOUPE_ZOOM_MIN,
    isBubbleZoomHardwareSupported,
    resolveEffectiveMagnifierMode,
    sanitizeBubbleSettings,
    validateFreeLoupeKeyInput,
    withMagnifierMode,
    type BubbleDisplayStyle,
    type BubbleMagnifierSettings,
    type BubbleMagnifierZoom,
    type FreeLoupeSizePreset,
    type MagnifierMode,
} from '@/host/BubbleDetectorTypes.ts';
import { formatFreeLoupeZoom } from '@/host/FreeLoupeGeometry.ts';
import { useReaderHostI18n } from '@/host/useReaderHostI18n.ts';

type HostTranslator = (key: string, vars?: Record<string, string | number>) => string;

function getZoomLabels(rt: HostTranslator): Record<BubbleMagnifierZoom, string> {
    return {
        auto: rt('自适应'),
        '1.5': rt('1.5 倍'),
        '2': rt('2 倍'),
        '2.5': rt('2.5 倍'),
        '3': rt('3 倍'),
    };
}

function getDisplayStyleLabels(rt: HostTranslator): Record<BubbleDisplayStyle, string> {
    return {
        natural_sticker: rt('原位异形贴纸（推荐）'),
        classic_card: rt('经典浮窗卡片'),
    };
}

function getLoupeSizeLabels(rt: HostTranslator): Record<FreeLoupeSizePreset, string> {
    return {
        compact: rt('紧凑'),
        medium: rt('标准'),
        large: rt('大窗'),
    };
}

const ToggleRow = ({
    label,
    checked,
    disabled = false,
    onChange,
}: {
    label: string;
    checked: boolean;
    disabled?: boolean;
    onChange: (checked: boolean) => void;
}) => (
    <FormControlLabel
        sx={{ m: 0, justifyContent: 'space-between', width: '100%' }}
        labelPlacement="start"
        disabled={disabled}
        control={
            <Switch
                size="small"
                checked={checked}
                disabled={disabled}
                onChange={(event) => onChange(event.target.checked)}
                slotProps={{ input: { 'aria-label': label } }}
            />
        }
        label={<Typography variant="body2">{label}</Typography>}
    />
);

function applyBubbleMagnifierAsGlobalDefault(
    current: BubbleMagnifierSettings,
    activeMode: MagnifierMode,
    isDefaultable: boolean | undefined,
    isDefault: boolean | undefined,
    updateSetting: ReaderSettingsTypeProps['updateSetting'],
    onDefault: ReaderSettingsTypeProps['onDefault'],
): void {
    const nextGlobal = withMagnifierMode(current, activeMode);
    updateSetting('bubbleMagnifier', nextGlobal, true, true);
    if (isDefaultable && !isDefault) {
        onDefault?.('bubbleMagnifier');
    }
}

export const ReaderBubbleSettings = ({
    settings,
    updateSetting,
    onDefault,
    isDefaultable,
}: ReaderSettingsTypeProps) => {
    const { rt } = useReaderHostI18n();
    const zoomLabels = getZoomLabels(rt);
    const displayStyleLabels = getDisplayStyleLabels(rt);
    const loupeSizeLabels = getLoupeSizeLabels(rt);
    const hardwareSupported = useMemo(() => isBubbleZoomHardwareSupported(), []);
    const current = sanitizeBubbleSettings(settings.bubbleMagnifier.value);
    const activeMode = resolveEffectiveMagnifierMode(current, hardwareSupported);
    const keyLabel = formatFreeLoupeKeyLabel(current.freeLoupeKey);
    const [listeningKey, setListeningKey] = useState(false);
    const [keyError, setKeyError] = useState<string>('');

    const isFinePointer = useMemo(
        () =>
            typeof window !== 'undefined' &&
            typeof window.matchMedia === 'function' &&
            window.matchMedia('(hover: hover) and (pointer: fine)').matches,
        [],
    );

    const conflictingHotkeys = useMemo(() => {
        const hotkeyMap = settings.hotkeys;
        if (!hotkeyMap || typeof hotkeyMap !== 'object') return [] as string[];
        const list: string[] = [];
        for (const bindings of Object.values(hotkeyMap)) {
            if (Array.isArray(bindings)) {
                for (const binding of bindings) {
                    if (typeof binding === 'string') list.push(binding);
                }
            }
        }
        return list;
    }, [settings.hotkeys]);

    const update = (value: BubbleMagnifierSettings, commit: boolean = true) => {
        const sanitized = sanitizeBubbleSettings(value);
        if (sanitized.magnifierMode === 'bubble' && !hardwareSupported) return;
        updateSetting('bubbleMagnifier', sanitized, commit);
    };

    const selectMode = (mode: MagnifierMode) => {
        if (mode === 'bubble' && !hardwareSupported) return;
        setListeningKey(false);
        setKeyError('');
        update(withMagnifierMode(current, mode), true);
    };

    const updateField = <Key extends keyof BubbleMagnifierSettings>(
        key: Key,
        value: BubbleMagnifierSettings[Key],
        commit: boolean = true,
    ) => update({ ...current, [key]: value }, commit);

    useEffect(() => {
        if (!listeningKey) return () => {};
        const handleKeyDown = (event: KeyboardEvent) => {
            event.preventDefault();
            event.stopPropagation();
            if (event.key === 'Escape') {
                setListeningKey(false);
                setKeyError('');
                return;
            }
            if (
                event.key === 'Shift' ||
                event.key === 'Control' ||
                event.key === 'Alt' ||
                event.key === 'Meta'
            ) {
                return;
            }
            if (event.ctrlKey || event.metaKey || event.altKey) {
                setKeyError(rt('请按单个按键，不要搭配 Ctrl / Alt / Meta 组合键'));
                return;
            }
            const result = validateFreeLoupeKeyInput(event.code, event.key, conflictingHotkeys);
            if (!result.ok) {
                setKeyError(
                    result.reason === 'conflict'
                        ? rt('该按键已与阅读器快捷键冲突，请更换其他按键')
                        : result.reason === 'forbidden'
                          ? rt('该按键为翻页或系统保留键，请更换其他单键')
                          : rt('暂不支持该按键，请选择字母、数字或常用符号键'),
                );
                return;
            }
            setKeyError('');
            setListeningKey(false);
            updateSetting(
                'bubbleMagnifier',
                sanitizeBubbleSettings({ ...current, freeLoupeKey: result.code }),
                true,
            );
        };
        document.addEventListener('keydown', handleKeyDown, true);
        return () => document.removeEventListener('keydown', handleKeyDown, true);
    }, [conflictingHotkeys, current, listeningKey, rt, updateSetting]);

    return (
        <Stack sx={{ gap: 2 }}>
            <Box>
                <Typography variant="subtitle2">{rt('放大镜')}</Typography>
                <Typography variant="caption" sx={{ color: 'text.secondary' }}>
                    {rt('可选择「智能气泡」自动识别对白框浮起放大，或切换零 AI / 零 WASM 依赖的「局部放大镜」自由查看页面细节。')}
                </Typography>
                {!hardwareSupported && (
                    <Typography
                        variant="caption"
                        data-reader-bubble-unsupported="true"
                        sx={{ display: 'block', mt: 0.75, color: 'warning.main' }}
                    >
                        {rt('{message}（智能气泡已灰显，仍可自由切换并使用局部放大镜）', {
                            message: rt(BUBBLE_HARDWARE_UNSUPPORTED_MESSAGE),
                        })}
                    </Typography>
                )}
            </Box>

            <Stack sx={{ gap: 0.75 }}>
                <Typography variant="body2">{rt('放大模式')}</Typography>
                <Stack direction="row" data-reader-magnifier-mode-group="true" sx={{ gap: 1, flexWrap: 'wrap' }}>
                    <Button
                        size="small"
                        data-reader-magnifier-setting-mode="off"
                        variant={activeMode === 'off' ? 'contained' : 'outlined'}
                        aria-pressed={activeMode === 'off'}
                        onClick={() => selectMode('off')}
                    >
                        {rt('关闭')}
                    </Button>
                    <Button
                        size="small"
                        data-reader-magnifier-setting-mode="bubble"
                        variant={activeMode === 'bubble' ? 'contained' : 'outlined'}
                        aria-pressed={activeMode === 'bubble'}
                        disabled={!hardwareSupported}
                        onClick={() => selectMode('bubble')}
                    >
                        {rt('智能气泡')}
                    </Button>
                    <Button
                        size="small"
                        data-reader-magnifier-setting-mode="loupe"
                        variant={activeMode === 'loupe' ? 'contained' : 'outlined'}
                        aria-pressed={activeMode === 'loupe'}
                        onClick={() => selectMode('loupe')}
                    >
                        {rt('局部放大镜')}
                    </Button>
                </Stack>
            </Stack>

            {activeMode === 'off' && (
                <Typography variant="caption" sx={{ color: 'text.secondary' }}>
                    {rt('已关闭放大功能，不拦截页面点击、右键、长按或快捷键。')}
                </Typography>
            )}

            {activeMode === 'bubble' && (
                <Stack sx={{ gap: 2 }}>
                    <Typography
                        variant="caption"
                        data-reader-bubble-e1-hint="true"
                        sx={{
                            px: 1.25,
                            py: 0.75,
                            borderRadius: 1,
                            bgcolor: 'action.hover',
                            color: 'text.secondary',
                        }}
                    >
                        {rt('PC 端按住 {keyLabel} 键可随时临时启用局部放大镜', { keyLabel })}
                    </Typography>

                    <ToggleRow
                        label={rt('显示识别轮廓')}
                        checked={hardwareSupported && current.showOutlines}
                        disabled={!hardwareSupported}
                        onChange={(showOutlines) => updateField('showOutlines', showOutlines)}
                    />

                    {isFinePointer && (
                        <Stack sx={{ gap: 0.5 }}>
                            <ToggleRow
                                label={rt('桌面悬停自动放大')}
                                checked={hardwareSupported && current.hoverToZoom}
                                disabled={!hardwareSupported}
                                onChange={(hoverToZoom) => updateField('hoverToZoom', hoverToZoom)}
                            />
                            <Typography variant="caption" sx={{ color: 'text.secondary' }}>
                                {rt('开启后鼠标悬停气泡 80ms 自动弹出原位贴纸，移出气泡自动收起（默认关闭）。')}
                            </Typography>
                        </Stack>
                    )}

                    <Stack sx={{ gap: 1 }}>
                        <Typography variant="body2">{rt('展示样式')}</Typography>
                        <Select
                            size="small"
                            disabled={!hardwareSupported}
                            value={current.displayStyle}
                            onChange={(event) =>
                                updateField('displayStyle', event.target.value as BubbleDisplayStyle)
                            }
                            inputProps={{ 'aria-label': rt('气泡展示样式') }}
                        >
                            {BUBBLE_DISPLAY_STYLE_VALUES.map((value) => (
                                <MenuItem key={value} value={value}>
                                    {displayStyleLabels[value]}
                                </MenuItem>
                            ))}
                        </Select>
                        <Typography variant="caption" sx={{ color: 'text.secondary' }}>
                            {rt('原位异形贴纸沿漫画气泡墨线透明抠图浮起，双击贴纸可循环切换倍率；也可切回经典矩形卡片。')}
                        </Typography>
                    </Stack>

                    <Stack sx={{ gap: 1 }}>
                        <Typography variant="body2">{rt('放大倍数')}</Typography>
                        <Select
                            size="small"
                            disabled={!hardwareSupported}
                            value={current.zoom}
                            onChange={(event) =>
                                updateField('zoom', event.target.value as BubbleMagnifierZoom)
                            }
                            inputProps={{ 'aria-label': rt('气泡放大倍数') }}
                        >
                            {BUBBLE_MAGNIFIER_ZOOM_VALUES.map((value) => (
                                <MenuItem key={value} value={value}>
                                    {zoomLabels[value]}
                                </MenuItem>
                            ))}
                        </Select>
                        <Typography variant="caption" sx={{ color: 'text.secondary' }}>
                            {rt('自适应会尽量填满可用空间；手动倍数会在不超出屏幕的前提下自动收敛。方向键顺序跟随当前阅读方向。')}
                        </Typography>
                    </Stack>
                </Stack>
            )}

            {activeMode === 'loupe' && (
                <Stack sx={{ gap: 2 }}>
                    <Stack sx={{ gap: 0.5 }}>
                        <Stack direction="row" sx={{ justifyContent: 'space-between', alignItems: 'center' }}>
                            <Typography variant="body2">{rt('默认倍率')}</Typography>
                            <Typography
                                variant="caption"
                                data-reader-loupe-zoom-value="true"
                                sx={{ color: 'text.secondary', fontVariantNumeric: 'tabular-nums' }}
                            >
                                {formatFreeLoupeZoom(current.freeLoupeZoom)}
                            </Typography>
                        </Stack>
                        <Slider
                            size="small"
                            min={FREE_LOUPE_ZOOM_MIN}
                            max={FREE_LOUPE_ZOOM_MAX}
                            step={0.05}
                            value={current.freeLoupeZoom}
                            aria-label={rt('局部放大默认倍率')}
                            onChange={(_event, val) => {
                                const next = clampFreeLoupeZoom(Array.isArray(val) ? val[0] : val);
                                updateField('freeLoupeZoom', next, false);
                            }}
                            onChangeCommitted={(_event, val) => {
                                const next = clampFreeLoupeZoom(Array.isArray(val) ? val[0] : val);
                                updateField('freeLoupeZoom', next, true);
                            }}
                        />
                    </Stack>

                    <Stack sx={{ gap: 0.75 }}>
                        <Typography variant="body2">{rt('视窗尺寸')}</Typography>
                        <Stack direction="row" sx={{ gap: 1, flexWrap: 'wrap' }}>
                            {FREE_LOUPE_SIZE_VALUES.map((preset) => (
                                <Button
                                    key={preset}
                                    size="small"
                                    data-reader-loupe-size={preset}
                                    variant={current.freeLoupeSize === preset ? 'contained' : 'outlined'}
                                    aria-pressed={current.freeLoupeSize === preset}
                                    onClick={() => updateField('freeLoupeSize', preset, true)}
                                >
                                    {loupeSizeLabels[preset]}
                                </Button>
                            ))}
                        </Stack>
                    </Stack>

                    <Stack sx={{ gap: 0.75 }}>
                        <Typography variant="body2">{rt('PC 按住快捷键')}</Typography>
                        <Stack direction="row" sx={{ gap: 1, alignItems: 'center', flexWrap: 'wrap' }}>
                            <Button
                                size="small"
                                variant={listeningKey ? 'contained' : 'outlined'}
                                data-reader-loupe-key-button="true"
                                onClick={() => {
                                    setKeyError('');
                                    setListeningKey((prev) => !prev);
                                }}
                            >
                                {listeningKey
                                    ? rt('请按单键（Esc 取消）')
                                    : rt('当前：{keyLabel}（点击修改）', { keyLabel })}
                            </Button>
                            <Button
                                size="small"
                                variant="text"
                                data-reader-loupe-key-reset="true"
                                disabled={current.freeLoupeKey === DEFAULT_FREE_LOUPE_KEY && !listeningKey}
                                onClick={() => {
                                    setListeningKey(false);
                                    setKeyError('');
                                    updateField('freeLoupeKey', DEFAULT_FREE_LOUPE_KEY, true);
                                }}
                            >
                                {rt('重置默认 Z')}
                            </Button>
                        </Stack>
                        {keyError && (
                            <Typography
                                variant="caption"
                                data-reader-loupe-key-error="true"
                                sx={{ color: 'error.main' }}
                            >
                                {keyError}
                            </Typography>
                        )}
                    </Stack>

                    <Typography variant="caption" sx={{ color: 'text.secondary', lineHeight: 1.6 }}>
                        {rt('PC 端：按住 {keyLabel} 键或右键拖动即可跟手放大，滚轮实时调节 1.5x~4.0x 倍率；Shift + 右键保留浏览器原生菜单。', {
                            keyLabel,
                        })}
                        <br />
                        {rt('手机端：单指长按漫画页面约 350ms 后拖动即可放大（自动上移避开手指），双指触屏立即取消并让位双指缩放。')}
                    </Typography>
                </Stack>
            )}

            <Divider />
            <Stack direction="row" sx={{ gap: 1, flexWrap: 'wrap' }}>
                {isDefaultable && onDefault && (
                    <Button
                        variant="outlined"
                        size="small"
                        disabled={settings.bubbleMagnifier.isDefault}
                        onClick={() => onDefault('bubbleMagnifier')}
                    >
                        {rt('恢复跟随全局')}
                    </Button>
                )}
                {isDefaultable && (
                    <Button
                        variant="contained"
                        size="small"
                        onClick={() =>
                            applyBubbleMagnifierAsGlobalDefault(
                                current,
                                activeMode,
                                isDefaultable,
                                settings.bubbleMagnifier.isDefault,
                                updateSetting,
                                onDefault,
                            )
                        }
                    >
                        {rt('设为全局默认')}
                    </Button>
                )}
                <Button
                    variant="text"
                    size="small"
                    onClick={() => {
                        setListeningKey(false);
                        setKeyError('');
                        update(DEFAULT_BUBBLE_SETTINGS);
                    }}
                >
                    {rt('重置')}
                </Button>
            </Stack>
        </Stack>
    );
};
