/*
 * Copyright (C) Contributors to the Suwayomi project
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import Button from '@mui/material/Button';
import Dialog from '@mui/material/Dialog';
import DialogActions from '@mui/material/DialogActions';
import DialogContent from '@mui/material/DialogContent';
import { useEffect, useState } from 'react';
import { useLocation, useNavigate } from 'react-router-dom';
import { ReaderService } from '@/features/reader/services/ReaderService.ts';
import { ReaderSettingsTabs } from '@/features/reader/settings/components/ReaderSettingsTabs.tsx';
import { ReaderSettingTab } from '@/features/reader/settings/ReaderSettings.constants.tsx';
import { useDisableAllHotkeysWhileMounted } from '@/features/hotkeys/Hotkeys.utils.ts';
import { applyStyles } from '@/base/utils/ApplyStyles.ts';
import { useReaderSettingsStore } from '@/features/reader/stores/ReaderStore.ts';
import { openGlobalSettingsFromReader } from '@/host/patches/ReaderRoutingAndThemePatch.ts';
import { useReaderHostI18n } from '@/host/useReaderHostI18n.ts';

export const ReaderSettings = ({
    isOpen,
    close,
    initialTab,
}: {
    isOpen: boolean;
    close: () => void;
    initialTab?: number;
}) => {
    const { rt } = useReaderHostI18n();
    const settings = useReaderSettingsStore((state) => state);
    const { pathname } = useLocation();
    const navigate = useNavigate();

    useDisableAllHotkeysWhileMounted(isOpen);

    const [activeTab, setActiveTab] = useState(initialTab ?? 0);
    const [isTransparent, setIsTransparent] = useState(false);

    useEffect(() => {
        if (isOpen) {
            setActiveTab(initialTab ?? 0);
        }
    }, [isOpen, initialTab]);

    if (!isOpen) {
        return null;
    }

    return (
        <Dialog
            open={isOpen}
            maxWidth="md"
            fullWidth
            onClose={close}
            hideBackdrop={activeTab === ReaderSettingTab.FILTER || activeTab === ReaderSettingTab.BUBBLE}
            sx={applyStyles(isTransparent, { opacity: 0.75 })}
        >
            <DialogContent sx={{ p: 0 }}>
                <ReaderSettingsTabs
                    activeTab={activeTab}
                    setActiveTab={setActiveTab}
                    settings={settings}
                    updateSetting={(...args) => ReaderService.updateSetting(...args)}
                    deleteSetting={(...args) => ReaderService.deleteSetting(...args)}
                    setTransparent={setIsTransparent}
                />
            </DialogContent>
            <DialogActions sx={{ borderTop: 1, borderColor: 'divider', px: 2 }}>
                <Button variant="outlined" onClick={() => openGlobalSettingsFromReader(pathname, close, navigate)}>
                    {rt('全局阅读器设置')}
                </Button>
            </DialogActions>
        </Dialog>
    );
};
