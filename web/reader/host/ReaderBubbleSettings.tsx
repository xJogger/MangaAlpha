/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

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
    BUBBLE_MAGNIFIER_ZOOM_VALUES,
    DEFAULT_BUBBLE_SETTINGS,
    sanitizeBubbleSettings,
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

const ToggleRow = ({
    label,
    checked,
    onChange,
}: {
    label: string;
    checked: boolean;
    onChange: (checked: boolean) => void;
}) => (
    <FormControlLabel
        sx={{ m: 0, justifyContent: 'space-between', width: '100%' }}
        labelPlacement="start"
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

export const ReaderBubbleSettings = ({
    settings,
    updateSetting,
    onDefault,
    isDefaultable,
}: ReaderSettingsTypeProps) => {
    const current = sanitizeBubbleSettings(settings.bubbleMagnifier.value);
    const update = (value: BubbleMagnifierSettings, commit: boolean = true) => {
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
                    点击识别到的对白气泡即可放大阅读。桌面右键或移动端长按可对任意位置局部放大。
                </Typography>
            </Box>

            <ToggleRow
                label="启用气泡放大"
                checked={current.enabled}
                onChange={(enabled) => updateField('enabled', enabled)}
            />
            <ToggleRow
                label="显示识别轮廓"
                checked={current.showOutlines}
                onChange={(showOutlines) => updateField('showOutlines', showOutlines)}
            />

            <Stack sx={{ gap: 1 }}>
                <Typography variant="body2">放大倍数</Typography>
                <Select
                    size="small"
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
                        disabled={settings.bubbleMagnifier.isDefault}
                        onClick={() => onDefault('bubbleMagnifier')}
                    >
                        恢复跟随全局
                    </Button>
                )}
                {isDefaultable && (
                    <Button
                        variant="contained"
                        size="small"
                        onClick={() => updateSetting('bubbleMagnifier', current, true, true)}
                    >
                        设为全局默认
                    </Button>
                )}
                <Button
                    variant="text"
                    size="small"
                    onClick={() => update(DEFAULT_BUBBLE_SETTINGS)}
                >
                    重置
                </Button>
            </Stack>
        </Stack>
    );
};
