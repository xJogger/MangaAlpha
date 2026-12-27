/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// CH-18: Non-blocking compact bilingual cross-device progress conflict banner.
// Floats without intercepting reader swipe/tap gestures or blocking local saves,
// uses elastic fluid layout (no fixed px dimensions), and auto-dismisses on
// explicit Dismiss or local page turn.

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Paper from '@mui/material/Paper';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';
import React, { useCallback, useEffect, useRef, useState } from 'react';
import { ReaderControls } from '@/features/reader/services/ReaderControls.ts';
import { useReaderChaptersStore, useReaderPagesStore } from '@/features/reader/stores/ReaderStore.ts';
import { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';
import {
    ProgressConflictController,
    type ProgressConflictState,
} from '@/host/ReaderProgressConflict.ts';
import { useReaderHostI18n } from '@/host/useReaderHostI18n.ts';

export const ReaderProgressConflictBanner: React.FC = () => {
    const { rt } = useReaderHostI18n();
    const currentChapter = useReaderChaptersStore('currentChapter');
    const isCurrentChapterReady = useReaderChaptersStore('isCurrentChapterReady');
    const currentPageIndex = useReaderPagesStore('currentPageIndex');
    const totalPages = useReaderPagesStore('totalPages');

    const [conflictState, setConflictState] = useState<ProgressConflictState>({
        phase: 'idle',
        bookId: '',
        localPage: 1,
        probeAttempts: 0,
        conflict: null,
    });

    const controllerRef = useRef<ProgressConflictController | null>(null);
    const trackedBookRef = useRef<string>('');
    const trackedChapterIdRef = useRef<number | null>(null);
    const lastObservedPageRef = useRef<number>(-1);
    const pendingJumpTargetPageRef = useRef<number | null>(null);

    if (!controllerRef.current) {
        controllerRef.current = new ProgressConflictController({
            onChange: (next) => setConflictState(next),
            onRemoteBaselineSync: (remoteUpdatedAt, targetBookId, snapshot) => {
                if (!KomgaHostBridge.isIncognito()) {
                    KomgaHostBridge.syncProgressClock(remoteUpdatedAt, targetBookId, snapshot);
                }
            },
        });
    }

    const chapterId = currentChapter?.id;
    const bookId = chapterId !== undefined ? (KomgaHostBridge.getBookIdForChapter(chapterId) ?? '') : '';

    useEffect(() => {
        const controller = controllerRef.current!;
        if (!bookId || chapterId === undefined || KomgaHostBridge.isIncognito()) {
            trackedBookRef.current = '';
            trackedChapterIdRef.current = null;
            lastObservedPageRef.current = -1;
            pendingJumpTargetPageRef.current = null;
            controller.dismiss({ syncBaseline: false });
            return undefined;
        }
        if (!isCurrentChapterReady) {
            if (trackedBookRef.current !== bookId || trackedChapterIdRef.current !== chapterId) {
                trackedBookRef.current = '';
                trackedChapterIdRef.current = null;
                lastObservedPageRef.current = -1;
                pendingJumpTargetPageRef.current = null;
                controller.dismiss({ syncBaseline: false });
            }
            return undefined;
        }
        if (trackedBookRef.current === bookId && trackedChapterIdRef.current === chapterId) return undefined;

        trackedBookRef.current = bookId;
        trackedChapterIdRef.current = chapterId;
        const initialPage = Math.max(1, (currentPageIndex ?? 0) + 1);
        lastObservedPageRef.current = initialPage;
        pendingJumpTargetPageRef.current = null;
        const localUpdatedAt = KomgaHostBridge.getBookProgressTimestamp(bookId);

        // Zero-wait local open: lock initialPage only after isCurrentChapterReady
        // settles so initial page hydration is never mistaken for a user page turn.
        void controller.enterBook({
            bookId,
            localPage: initialPage,
            totalPages: totalPages || currentChapter?.pageCount || 0,
            localUpdatedAt,
            probe: (signal) => KomgaHostBridge.probeRemoteBookProgress(bookId, signal),
        });
        return undefined;
    }, [bookId, chapterId, isCurrentChapterReady, currentChapter?.pageCount, currentPageIndex, totalPages]);

    useEffect(() => {
        if (
            !isCurrentChapterReady ||
            !bookId ||
            chapterId === undefined ||
            trackedBookRef.current !== bookId ||
            trackedChapterIdRef.current !== chapterId
        ) {
            return;
        }
        const nextPage = Math.max(1, (currentPageIndex ?? 0) + 1);
        if (lastObservedPageRef.current === -1) {
            lastObservedPageRef.current = nextPage;
            pendingJumpTargetPageRef.current = null;
            return;
        }
        if (nextPage === lastObservedPageRef.current) return;
        lastObservedPageRef.current = nextPage;
        if (pendingJumpTargetPageRef.current !== null) {
            const expectedTarget = pendingJumpTargetPageRef.current;
            pendingJumpTargetPageRef.current = null;
            if (nextPage === expectedTarget) {
                return;
            }
        }
        controllerRef.current?.onLocalPageTurn(nextPage);
    }, [bookId, chapterId, isCurrentChapterReady, currentPageIndex]);

    useEffect(
        () => () => {
            controllerRef.current?.dispose();
        },
        [],
    );

    const handleJump = useCallback(
        (e: React.MouseEvent<HTMLButtonElement>) => {
            e.stopPropagation();
            const accepted = controllerRef.current?.acceptJump();
            if (!accepted) return;
            if (!KomgaHostBridge.isIncognito()) {
                KomgaHostBridge.syncProgressClock(accepted.remoteUpdatedAt, accepted.bookId, {
                    page: accepted.remotePage,
                    completed: accepted.remoteCompleted,
                });
            }
            const targetIndex = Math.max(0, accepted.remotePage - 1);
            // Keep lastObservedPageRef at the pre-jump page so landing on remotePage
            // consumes pendingJumpTargetPageRef cleanly without swallowing the next manual turn.
            pendingJumpTargetPageRef.current =
                lastObservedPageRef.current === accepted.remotePage ? null : accepted.remotePage;
            if (chapterId !== undefined) {
                KomgaHostBridge.setLivePage(chapterId, targetIndex);
            }
            ReaderControls.openPage(targetIndex, undefined, false);
        },
        [chapterId],
    );

    const handleDismiss = useCallback((e: React.MouseEvent<HTMLButtonElement>) => {
        e.stopPropagation();
        const dismissed = controllerRef.current?.dismiss();
        if (dismissed && !KomgaHostBridge.isIncognito()) {
            KomgaHostBridge.syncProgressClock(dismissed.remoteUpdatedAt, dismissed.bookId);
        }
    }, []);

    if (conflictState.phase !== 'conflict' || !conflictState.conflict) {
        return null;
    }

    const { remotePage } = conflictState.conflict;

    return (
        <Box
            role="status"
            aria-live="polite"
            aria-label={rt('跨设备进度提示')}
            data-progress-conflict-banner="true"
            sx={{
                position: 'fixed',
                top: 'max(12px, env(safe-area-inset-top))',
                left: 0,
                right: 0,
                zIndex: 1300,
                display: 'flex',
                justifyContent: 'center',
                px: 1.5,
                pointerEvents: 'none',
            }}
        >
            <Paper
                elevation={6}
                onClick={(e) => e.stopPropagation()}
                onPointerDown={(e) => e.stopPropagation()}
                onTouchStart={(e) => e.stopPropagation()}
                sx={{
                    pointerEvents: 'auto',
                    display: 'flex',
                    flexWrap: 'wrap',
                    alignItems: 'center',
                    justifyContent: 'space-between',
                    gap: 1,
                    maxWidth: 'min(100%, 34rem)',
                    minWidth: 0,
                    px: 1.5,
                    py: 0.75,
                    borderRadius: 2,
                    bgcolor: 'rgba(20, 23, 31, 0.92)',
                    color: '#f8fafc',
                    border: '1px solid rgba(255, 255, 255, 0.16)',
                    backdropFilter: 'blur(8px)',
                }}
            >
                <Typography
                    variant="body2"
                    sx={{
                        flex: '1 1 auto',
                        minWidth: 0,
                        fontSize: '0.85rem',
                        lineHeight: 1.4,
                        wordBreak: 'normal',
                        overflowWrap: 'break-word',
                    }}
                >
                    {rt('其他设备已读到第 {page} 页', { page: remotePage })}
                </Typography>
                <Stack direction="row" spacing={0.75} sx={{ flexShrink: 0, flexWrap: 'wrap' }}>
                    <Button
                        size="small"
                        variant="contained"
                        data-progress-conflict-action="jump"
                        onClick={handleJump}
                        sx={{ minWidth: 0, px: 1.25, py: 0.25, lineHeight: 1.35, textTransform: 'none' }}
                    >
                        {rt('跳转')}
                    </Button>
                    <Button
                        size="small"
                        variant="text"
                        color="inherit"
                        data-progress-conflict-action="dismiss"
                        onClick={handleDismiss}
                        sx={{
                            minWidth: 0,
                            px: 1,
                            py: 0.25,
                            lineHeight: 1.35,
                            textTransform: 'none',
                            color: 'rgba(248, 250, 252, 0.82)',
                        }}
                    >
                        {rt('忽略')}
                    </Button>
                </Stack>
            </Paper>
        </Box>
    );
};
