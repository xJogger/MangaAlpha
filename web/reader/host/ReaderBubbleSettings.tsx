/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import { useMemo } from 'react';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Divider from '@mui/material/Divider';
import FormControlLabel from '@mui/material/FormControlLabel';
import MenuItem from '@mui/material/MenuItem';
import Select from '@mui/material/Select';
import Stack from '@mui/material/Stack';
import Switch from '@mui/material/Switch';
import Typography from '@mui/material/Typography';
import type { ReaderSettingsTypeProps } from '@/features/reader/Reader.types.ts';
import {
    BUBBLE_DISPLAY_STYLE_VALUES,
    BUBBLE_HARDWARE_UNSUPPORTED_MESSAGE,
    BUBBLE_MAGNIFIER_ZOOM_VALUES,
    DEFAULT_BUBBLE_SETTINGS,
    isBubbleZoomHardwareSupported,
    sanitizeBubbleSettings,
    type BubbleDisplayStyle,
    type BubbleMagnifierSettings,
    type BubbleMagnifierZoom,
} from '@/host/BubbleDetectorTypes.ts';

const ZOOM_LABELS: Record<BubbleMagnifierZoom, string> = {
    auto: '自适应',
    '1.5': '1.5 倍',
    '2': '2 倍',
    '2.5': '2.5 倍',
    '3': '3 倍',
};

const DISPLAY_STYLE_LABELS: Record<BubbleDisplayStyle, string> = {
    natural_sticker: '原位异形贴纸（推荐）',
    classic_card: '经典浮窗卡片',
};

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

export const ReaderBubbleSettings = ({
    settings,
    updateSetting,
    onDefault,
    isDefaultable,
}: ReaderSettingsTypeProps) => {
    const hardwareSupported = useMemo(() => isBubbleZoomHardwareSupported(), []);
    const current = sanitizeBubbleSettings(settings.bubbleMagnifier.value);
    const isFinePointer = useMemo(
        () =>
            typeof window !== 'undefined' &&
            typeof window.matchMedia === 'function' &&
            window.matchMedia('(hover: hover) and (pointer: fine)').matches,
        [],
    );
    const update = (value: BubbleMagnifierSettings, commit: boolean = true) => {
        if (!hardwareSupported) return;
        updateSetting('bubbleMagnifier', sanitizeBubbleSettings(value), commit);
    };
    const updateField = <Key extends keyof BubbleMagnifierSettings>(
        key: Key,
        value: BubbleMagnifierSettings[Key],
        commit: boolean = true,
    ) => update({ ...current, [key]: value }, commit);

    return (
        <Stack sx={{ gap: 2 }}>
            <Box>
                <Typography variant="subtitle2">气泡放大</Typography>
                <Typography variant="caption" sx={{ color: 'text.secondary' }}>
                    点击识别到的对白气泡即可原位浮起放大阅读。桌面右键或移动端长按可对任意位置局部放大。
                </Typography>
                {!hardwareSupported && (
                    <Typography
                        variant="caption"
                        data-reader-bubble-unsupported="true"
                        sx={{ display: 'block', mt: 0.75, color: 'warning.main' }}
                    >
                        {BUBBLE_HARDWARE_UNSUPPORTED_MESSAGE}
                    </Typography>
                )}
            </Box>

            <ToggleRow
                label="启用气泡放大"
                checked={hardwareSupported && current.enabled}
                disabled={!hardwareSupported}
                onChange={(enabled) => updateField('enabled', enabled)}
            />
            <ToggleRow
                label="显示识别轮廓"
                checked={hardwareSupported && current.showOutlines}
                disabled={!hardwareSupported}
                onChange={(showOutlines) => updateField('showOutlines', showOutlines)}
            />

            {isFinePointer && (
                <Stack sx={{ gap: 0.5 }}>
                    <ToggleRow
                        label="桌面悬停自动放大"
                        checked={hardwareSupported && current.hoverToZoom}
                        disabled={!hardwareSupported}
                        onChange={(hoverToZoom) => updateField('hoverToZoom', hoverToZoom)}
                    />
                    <Typography variant="caption" sx={{ color: 'text.secondary' }}>
                        开启后鼠标悬停气泡 80ms 自动弹出原位贴纸，移出气泡自动收起（默认关闭）。
                    </Typography>
                </Stack>
            )}

            <Stack sx={{ gap: 1 }}>
                <Typography variant="body2">展示样式</Typography>
                <Select
                    size="small"
                    disabled={!hardwareSupported}
                    value={current.displayStyle}
                    onChange={(event) =>
                        updateField('displayStyle', event.target.value as BubbleDisplayStyle)
                    }
                    inputProps={{ 'aria-label': '气泡展示样式' }}
                >
                    {BUBBLE_DISPLAY_STYLE_VALUES.map((value) => (
                        <MenuItem key={value} value={value}>
                            {DISPLAY_STYLE_LABELS[value]}
                        </MenuItem>
                    ))}
                </Select>
                <Typography variant="caption" sx={{ color: 'text.secondary' }}>
                    原位异形贴纸沿漫画气泡墨线透明抠图浮起，双击贴纸可循环切换倍率；也可切回经典矩形卡片。
                </Typography>
            </Stack>

            <Stack sx={{ gap: 1 }}>
                <Typography variant="body2">放大倍数</Typography>
                <Select
                    size="small"
                    disabled={!hardwareSupported}
                    value={current.zoom}
                    onChange={(event) => updateField('zoom', event.target.value as BubbleMagnifierZoom)}
                    inputProps={{ 'aria-label': '气泡放大倍数' }}
                >
                    {BUBBLE_MAGNIFIER_ZOOM_VALUES.map((value) => (
                        <MenuItem key={value} value={value}>
                            {ZOOM_LABELS[value]}
                        </MenuItem>
                    ))}
                </Select>
                <Typography variant="caption" sx={{ color: 'text.secondary' }}>
                    自适应会尽量填满可用空间；手动倍数会在不超出屏幕的前提下自动收敛。方向键顺序跟随当前阅读方向。
                </Typography>
            </Stack>

            <Divider />
            <Stack direction="row" sx={{ gap: 1, flexWrap: 'wrap' }}>
                {isDefaultable && onDefault && (
                    <Button
                        variant="outlined"
                        size="small"
                        disabled={!hardwareSupported || settings.bubbleMagnifier.isDefault}
                        onClick={() => onDefault('bubbleMagnifier')}
                    >
                        恢复跟随全局
                    </Button>
                )}
                {isDefaultable && (
                    <Button
                        variant="contained"
                        size="small"
                        disabled={!hardwareSupported}
                        onClick={() => updateSetting('bubbleMagnifier', current, true, true)}
                    >
                        设为全局默认
                    </Button>
                )}
                <Button
                    variant="text"
                    size="small"
                    disabled={!hardwareSupported}
                    onClick={() => update(DEFAULT_BUBBLE_SETTINGS)}
                >
                    重置
                </Button>
            </Stack>
        </Stack>
    );
};
