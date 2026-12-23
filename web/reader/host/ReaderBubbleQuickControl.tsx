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
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';
import {
    formatFreeLoupeKeyLabel,
    isBubbleZoomHardwareSupported,
    resolveEffectiveMagnifierMode,
    sanitizeBubbleSettings,
    withMagnifierMode,
    type BubbleMagnifierSettings,
    type MagnifierMode,
} from '@/host/BubbleDetectorTypes.ts';
import { formatFreeLoupeZoom } from '@/host/FreeLoupeGeometry.ts';

export interface ReaderBubbleQuickControlProps {
    bubbleMagnifier: BubbleMagnifierSettings;
    update: (value: BubbleMagnifierSettings, commit?: boolean) => void;
    openSettings: () => void;
}

function summarize(settings: BubbleMagnifierSettings, hardwareSupported: boolean): string {
    const mode = resolveEffectiveMagnifierMode(settings, hardwareSupported);
    if (mode === 'off') return '关闭';
    if (mode === 'loupe') return `局部放大镜 · ${formatFreeLoupeZoom(settings.freeLoupeZoom)}`;
    return settings.zoom === 'auto' ? '智能气泡 · 自动' : `智能气泡 · ${settings.zoom}x`;
}

/**
 * Renders the E1 temporary-loupe hint only when AI smart-bubble mode is both
 * hardware-supported (WASM SIMD) and active.
 */
const SmartBubbleQuickHint = ({ active, keyLabel }: { active: boolean; keyLabel: string }) => {
    if (!isBubbleZoomHardwareSupported()) {
        return null;
    }
    if (!active) return null;
    return (
        <Typography variant="caption" sx={{ color: 'text.secondary', fontSize: '0.7rem', lineHeight: 1.35 }}>
            PC 端按住 {keyLabel} 键可临时启用局部放大镜
        </Typography>
    );
};

export const ReaderBubbleQuickControl = ({
    bubbleMagnifier,
    update,
    openSettings,
}: ReaderBubbleQuickControlProps) => {
    const hardwareSupported = isBubbleZoomHardwareSupported();
    const settings = sanitizeBubbleSettings(bubbleMagnifier);
    const activeMode = resolveEffectiveMagnifierMode(settings, hardwareSupported);
    const keyLabel = formatFreeLoupeKeyLabel(settings.freeLoupeKey);

    const selectMode = (mode: MagnifierMode) => {
        if (mode === 'bubble' && !hardwareSupported) return;
        update(withMagnifierMode(settings, mode), true);
    };

    const bubbleButton = (
        <Button
            size="small"
            data-reader-magnifier-mode="bubble"
            variant={activeMode === 'bubble' ? 'contained' : 'outlined'}
            aria-pressed={activeMode === 'bubble'}
            disabled={!hardwareSupported}
            onClick={() => selectMode('bubble')}
        >
            智能气泡
        </Button>
    );

    return (
        <Box
            data-reader-magnifier-quick="true"
            sx={{ display: 'flex', flexDirection: 'column', gap: 0.5, minWidth: 0, maxWidth: '100%' }}
        >
            <Typography variant="caption" noWrap sx={{ color: 'text.secondary', maxWidth: '100%' }}>
                放大镜 · {summarize(settings, hardwareSupported)}
            </Typography>
            <Stack direction="row" sx={{ gap: 0.5, flexWrap: 'wrap' }}>
                <Button
                    size="small"
                    data-reader-magnifier-mode="off"
                    variant={activeMode === 'off' ? 'contained' : 'outlined'}
                    aria-pressed={activeMode === 'off'}
                    onClick={() => selectMode('off')}
                >
                    关闭
                </Button>
                {hardwareSupported ? (
                    bubbleButton
                ) : (
                    <Tooltip title="智能气泡需要浏览器支持 WASM SIMD">
                        <span>{bubbleButton}</span>
                    </Tooltip>
                )}
                <Button
                    size="small"
                    data-reader-magnifier-mode="loupe"
                    variant={activeMode === 'loupe' ? 'contained' : 'outlined'}
                    aria-pressed={activeMode === 'loupe'}
                    onClick={() => selectMode('loupe')}
                >
                    局部放大镜
                </Button>
                <Button size="small" variant="text" onClick={openSettings}>
                    更多
                </Button>
            </Stack>
            {!hardwareSupported && (
                <Typography
                    variant="caption"
                    data-reader-bubble-unsupported-quick="true"
                    sx={{ color: 'warning.main', fontSize: '0.7rem', lineHeight: 1.35 }}
                >
                    智能气泡需要浏览器支持 WASM SIMD，可直接使用局部放大镜
                </Typography>
            )}
            <SmartBubbleQuickHint active={activeMode === 'bubble'} keyLabel={keyLabel} />
        </Box>
    );
};
