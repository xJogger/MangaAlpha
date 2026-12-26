/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, you can obtain one at https://mozilla.org/MPL/2.0/.
 */

import Alert from '@mui/material/Alert';
import { useState, useSyncExternalStore } from 'react';
import { CheckboxInput } from '@/base/components/inputs/CheckboxInput.tsx';
import { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';
import type { KomgaAPIError } from '@/host/ReaderPageUrlPolicy.ts';
import { translateReaderApiError } from '@/host/ReaderHostI18n.ts';
import { useReaderHostI18n } from '@/host/useReaderHostI18n.ts';

export const LowBandwidthSetting = () => {
    const { rt } = useReaderHostI18n();
    const preference = useSyncExternalStore(
        KomgaHostBridge.subscribeLowBandwidth,
        KomgaHostBridge.getLowBandwidthPreferences,
    );
    const temporaryEnabled = useSyncExternalStore(
        KomgaHostBridge.subscribeLowBandwidth,
        KomgaHostBridge.isActiveBookTemporaryLowBandwidth,
    );
    const [saving, setSaving] = useState(false);
    const [error, setError] = useState('');
    const locked = preference?.lowBandwidthPolicy === 'force_on';
    const checked = Boolean(preference?.lowBandwidthEffective || temporaryEnabled);
    const secondaryText = locked
        ? rt('管理员已全服强制开启省流模式')
        : !preference?.lowBandwidthEffective && temporaryEnabled
            ? rt('当前卷已临时开启省流模式，取消勾选将关闭并恢复原图。')
            : rt('页面最大宽度 1280px，JPEG 75%。');

    const save = async (nextValue: boolean) => {
        setSaving(true);
        setError('');
        try {
            await KomgaHostBridge.saveLowBandwidth(nextValue);
        } catch (err) {
            const apiErr = err instanceof Error ? (err as KomgaAPIError) : null;
            setError(
                apiErr && (apiErr.code || apiErr.message)
                    ? translateReaderApiError(apiErr.code, apiErr.message, apiErr.status)
                    : rt('保存省流模式失败'),
            );
        } finally {
            setSaving(false);
        }
    };

    return (
        <>
            <CheckboxInput
                primaryText={rt('省流模式')}
                secondaryText={secondaryText}
                checked={checked}
                disabled={locked || saving || !preference}
                onChange={(_, nextChecked) => { void save(nextChecked); }}
            />
            {error && <Alert severity="error">{rt(error)}</Alert>}
        </>
    );
};
