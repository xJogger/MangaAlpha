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
import {
    isBubbleZoomHardwareSupported,
    sanitizeBubbleSettings,
    type BubbleMagnifierSettings,
} from '@/host/BubbleDetectorTypes.ts';

export interface ReaderBubbleQuickControlProps {
    bubbleMagnifier: BubbleMagnifierSettings;
    update: (value: BubbleMagnifierSettings, commit?: boolean) => void;
    openSettings: () => void;
}

function summarize(settings: BubbleMagnifierSettings): string {
    if (!settings.enabled) return '关闭';
    return settings.zoom === 'auto' ? '自动' : `${settings.zoom}x`;
}

export const ReaderBubbleQuickControl = ({
    bubbleMagnifier,
    update,
    openSettings,
}: ReaderBubbleQuickControlProps) => {
    if (!isBubbleZoomHardwareSupported()) {
        return null;
    }
    const settings = sanitizeBubbleSettings(bubbleMagnifier);
    const toggle = () => update({ ...settings, enabled: !settings.enabled }, true);

    return (
        <Box sx={{ display: 'flex', flexDirection: 'column', gap: 0.5, minWidth: 0, maxWidth: '100%' }}>
            <Typography variant="caption" noWrap sx={{ color: 'text.secondary', maxWidth: '100%' }}>
                气泡放大 · {summarize(settings)}
            </Typography>
            <Stack direction="row" sx={{ gap: 0.5, flexWrap: 'wrap' }}>
                <Button
                    size="small"
                    variant={settings.enabled ? 'contained' : 'outlined'}
                    aria-pressed={settings.enabled}
                    onClick={toggle}
                >
                    {settings.enabled ? '气泡放大已开启' : '开启气泡放大'}
                </Button>
                <Button size="small" variant="text" onClick={openSettings}>
                    更多
                </Button>
            </Stack>
        </Box>
    );
};
