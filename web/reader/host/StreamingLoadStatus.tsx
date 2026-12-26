/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Chip from '@mui/material/Chip';
import CircularProgress from '@mui/material/CircularProgress';
import LinearProgress from '@mui/material/LinearProgress';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';
import { useTheme } from '@mui/material/styles';
import React, { useEffect, useState, useSyncExternalStore } from 'react';
import { KomgaHostBridge, type ChapterEPUBError, type NextReadableChapterTarget } from '@/host/KomgaHostBridge.ts';
import { ReactRouter } from '@/lib/react-router/ReactRouter.ts';
import { ReaderBackgroundColor, ReaderResumeMode } from '@/features/reader/Reader.types.ts';
import { ReaderService } from '@/features/reader/services/ReaderService.ts';
import {
    getReaderPagesStore,
    useReaderPagesStore,
    useReaderSettingsStore,
} from '@/features/reader/stores/ReaderStore.ts';
import { useReaderHostI18n } from '@/host/useReaderHostI18n.ts';

type HostTranslator = (key: string, vars?: Record<string, string | number>) => string;

export interface BookLoadProgress {
    active: boolean;
    bookId: string;
    stage: string;
    message?: string;
    provider?: string;
    pageNumber?: number;
    bytesLoaded?: number;
    bytesTotal?: number;
    pagesFound?: number;
    elapsedMs?: number;
}

const PAGE_URL_RE = /^\/api\/v1\/books\/([^/?#]+)\/pages\/(\d+)(?:[?#]|$)/;

export function parseKomgaPageUrl(src: string): { bookId: string; pageNumber: number } | null {
    if (!src) return null;
    let url: URL;
    try {
        url = new URL(src, window.location.origin);
    } catch {
        return null;
    }
    if (url.origin !== window.location.origin) return null;
    const match = PAGE_URL_RE.exec(url.pathname);
    if (!match) return null;
    const pageNumber = parseInt(match[2], 10);
    if (Number.isNaN(pageNumber) || pageNumber < 1) return null;
    try {
        return { bookId: decodeURIComponent(match[1]), pageNumber };
    } catch {
        return { bookId: match[1], pageNumber };
    }
}

export function useReaderPageURL(src: string): string {
    const bookId = parseKomgaPageUrl(src)?.bookId;
    return useSyncExternalStore(
        KomgaHostBridge.subscribeLowBandwidth,
        () => bookId ? KomgaHostBridge.readerPageURL(src, bookId) : src,
    );
}

const SlowLoadPrompt: React.FC<{ bookId?: string; page?: number; elapsed: number; observedBytes: number }> = ({
    bookId, page = 0, elapsed, observedBytes,
}) => {
    const { rt } = useReaderHostI18n();
    const allowed = useSyncExternalStore(
        KomgaHostBridge.subscribeLowBandwidth,
        () => Boolean(bookId && KomgaHostBridge.allowLowBandwidthPrompt(bookId)),
    );
    if (!bookId || !allowed || elapsed <= 3500 ||
        Math.max(observedBytes, KomgaHostBridge.observedPageSize(bookId, page)) < 1572864) return null;

    return (
        <Stack direction="row" useFlexGap sx={{ flexWrap: 'wrap', justifyContent: 'center', gap: 0.5, pointerEvents: 'auto' }}>
            <Button size="small" variant="contained" onClick={(event) => {
                event.stopPropagation();
                KomgaHostBridge.setLowBandwidthSession(bookId, true);
            }}>
                {rt('页面较大，本次临时开启省流模式')}
            </Button>
            <Button size="small" color="inherit" onClick={(event) => {
                event.stopPropagation();
                KomgaHostBridge.setLowBandwidthSession(bookId, false);
            }}>
                {rt('忽略')}
            </Button>
        </Stack>
    );
};

function formatBytes(bytes?: number): string {
    const n = Number(bytes || 0);
    if (n <= 0) return '0 B';
    if (n < 1024) return `${n} B`;
    if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KiB`;
    if (n < 1024 * 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(2)} MiB`;
    return `${(n / (1024 * 1024 * 1024)).toFixed(2)} GiB`;
}

function providerLabel(provider: string | undefined, rt: HostTranslator): string {
    switch (provider) {
        case '115':
            return rt('115 网盘串流');
        case 'webdav':
            return rt('WebDAV 串流');
        case 'gdrive':
            return rt('Google Drive 串流');
        case 'remote_ma':
            return rt('远端 MangaAlpha 串流');
        case 'suwayomi':
            return rt('Suwayomi 串流');
        case 'local':
            return rt('本地归档');
        case 'union':
            return rt('联合书库');
        default:
            return '';
    }
}

function stageFallbackLabel(stage: string | undefined, mode: 'index' | 'page', rt: HostTranslator): string {
    switch (stage) {
        case 'indexing':
            return rt('正在解析归档目录索引…');
        case 'downloading':
            return rt('正在从网络源拉取数据分块…');
        case 'decompressing':
            return rt('正在解压漫画页面…');
        default:
            return mode === 'index' ? rt('正在打开漫画章节…') : rt('正在缓冲图像数据…');
    }
}

const MAX_ACTIVE_LOAD_STATUS_POLLERS = 1;
const LOAD_STATUS_POLL_INTERVAL_MS = 350;

interface LoadStatusPollerEntry {
    id: number;
    bookId: string;
    pageNumber: number;
    startedAt: number;
    readyAt: number;
    lastStatus: BookLoadProgress | null;
    detailVisible: boolean;
    onUpdate: (status: BookLoadProgress | null, elapsedMs: number, detailVisible: boolean) => void;
}

interface ActiveLoadStatusPoll {
    entry: LoadStatusPollerEntry;
    controller: AbortController | null;
    timer: ReturnType<typeof setTimeout> | null;
}

function isDocumentHidden(): boolean {
    return typeof document !== 'undefined' && (document.hidden === true || document.visibilityState === 'hidden');
}

function compareLoadStatusEntries(
    a: LoadStatusPollerEntry,
    b: LoadStatusPollerEntry,
    currentPageNumber: number,
    activeBookId: string | null,
): number {
    const aIsIndex = a.pageNumber === 0;
    const bIsIndex = b.pageNumber === 0;
    if (aIsIndex !== bIsIndex) return aIsIndex ? -1 : 1;

    if (activeBookId) {
        const aIsActiveBook = a.bookId === activeBookId;
        const bIsActiveBook = b.bookId === activeBookId;
        if (aIsActiveBook !== bIsActiveBook) return aIsActiveBook ? -1 : 1;
    }

    if (!aIsIndex && !bIsIndex) {
        const aDist = Math.abs(a.pageNumber - currentPageNumber);
        const bDist = Math.abs(b.pageNumber - currentPageNumber);
        if (aDist !== bDist) return aDist - bDist;

        const aForward = a.pageNumber >= currentPageNumber;
        const bForward = b.pageNumber >= currentPageNumber;
        if (aForward !== bForward) return aForward ? -1 : 1;

        if (a.pageNumber !== b.pageNumber) return a.pageNumber - b.pageNumber;
    }

    return a.id - b.id;
}

class LoadStatusPollCoordinator {
    private nextId = 1;

    private readonly entries = new Map<number, LoadStatusPollerEntry>();

    private readonly activePolls = new Map<number, ActiveLoadStatusPoll>();

    private listeningVisibility = false;

    private readonly onVisibilityChange = () => {
        if (isDocumentHidden()) {
            this.pauseAll();
        } else {
            this.reschedule();
        }
    };

    private ensureVisibilityListener(): void {
        if (this.listeningVisibility || typeof document === 'undefined') return;
        document.addEventListener('visibilitychange', this.onVisibilityChange);
        this.listeningVisibility = true;
    }

    private maybeDetachVisibilityListener(): void {
        if (!this.listeningVisibility || this.entries.size > 0 || typeof document === 'undefined') return;
        document.removeEventListener('visibilitychange', this.onVisibilityChange);
        this.listeningVisibility = false;
    }

    private stopActivePoll(entryId: number): void {
        const state = this.activePolls.get(entryId);
        if (!state) return;
        this.activePolls.delete(entryId);
        if (state.timer !== null) {
            clearTimeout(state.timer);
            state.timer = null;
        }
        if (state.controller) {
            state.controller.abort();
            state.controller = null;
        }
    }

    private pauseAll(): void {
        for (const entryId of Array.from(this.activePolls.keys())) {
            this.stopActivePoll(entryId);
        }
    }

    private startActivePoll(entry: LoadStatusPollerEntry): void {
        const state: ActiveLoadStatusPoll = {
            entry,
            controller: null,
            timer: null,
        };
        this.activePolls.set(entry.id, state);
        const remainingDelay = Math.max(0, entry.readyAt - Date.now());
        if (remainingDelay > 0) {
            state.timer = setTimeout(() => {
                void this.pollOnce(state);
            }, remainingDelay);
        } else {
            void this.pollOnce(state);
        }
    }

    private async pollOnce(state: ActiveLoadStatusPoll): Promise<void> {
        const { entry } = state;
        if (this.activePolls.get(entry.id) !== state || isDocumentHidden()) {
            return;
        }
        state.timer = null;
        entry.detailVisible = true;
        entry.onUpdate(entry.lastStatus, Date.now() - entry.startedAt, true);

        const controller = new AbortController();
        state.controller = controller;
        const endpoint =
            entry.pageNumber > 0
                ? `/api/v1/books/${encodeURIComponent(entry.bookId)}/load-status?page=${entry.pageNumber}`
                : `/api/v1/books/${encodeURIComponent(entry.bookId)}/load-status`;

        try {
            const resp = await fetch(endpoint, {
                credentials: 'same-origin',
                headers: { 'X-FK115-UI': '1' },
                signal: controller.signal,
            });
            if (resp.ok && this.activePolls.get(entry.id) === state && !isDocumentHidden()) {
                const data = (await resp.json()) as BookLoadProgress;
                if (this.activePolls.get(entry.id) === state && !isDocumentHidden()) {
                    entry.lastStatus = data;
                    entry.onUpdate(data, Date.now() - entry.startedAt, true);
                }
            }
        } catch {
            // Ignore transient abort/network errors during polling
        } finally {
            if (state.controller === controller) {
                state.controller = null;
            }
        }

        if (this.activePolls.get(entry.id) === state && !isDocumentHidden()) {
            entry.onUpdate(entry.lastStatus, Date.now() - entry.startedAt, true);
            state.timer = setTimeout(() => {
                void this.pollOnce(state);
            }, LOAD_STATUS_POLL_INTERVAL_MS);
        }
    }

    public register(
        bookId: string,
        pageNumber: number,
        delayMs: number,
        onUpdate: (status: BookLoadProgress | null, elapsedMs: number, detailVisible: boolean) => void,
    ): () => void {
        const now = Date.now();
        const entry: LoadStatusPollerEntry = {
            id: this.nextId++,
            bookId,
            pageNumber,
            startedAt: now,
            readyAt: now + delayMs,
            lastStatus: null,
            detailVisible: delayMs === 0,
            onUpdate,
        };
        this.entries.set(entry.id, entry);
        this.ensureVisibilityListener();
        this.reschedule();

        return () => {
            this.entries.delete(entry.id);
            this.stopActivePoll(entry.id);
            this.maybeDetachVisibilityListener();
            this.reschedule();
        };
    }

    public reschedule(): void {
        if (isDocumentHidden() || this.entries.size === 0) {
            this.pauseAll();
            return;
        }
        const currentPageNumber = Math.max(1, (getReaderPagesStore().currentPageIndex ?? 0) + 1);
        const activeBookId = KomgaHostBridge.getActiveBookId();
        const ranked = Array.from(this.entries.values()).sort((a, b) =>
            compareLoadStatusEntries(a, b, currentPageNumber, activeBookId),
        );
        const desired = ranked.slice(0, MAX_ACTIVE_LOAD_STATUS_POLLERS);
        const desiredIds = new Set(desired.map((entry) => entry.id));

        for (const entryId of Array.from(this.activePolls.keys())) {
            if (!desiredIds.has(entryId)) {
                this.stopActivePoll(entryId);
            }
        }
        for (const entry of desired) {
            if (!this.activePolls.has(entry.id)) {
                this.startActivePoll(entry);
            }
        }
    }
}

const loadStatusCoordinator = new LoadStatusPollCoordinator();

function useBookLoadStatus(
    bookId: string | undefined,
    pageNumber: number,
    active: boolean,
    delayMs: number,
): { status: BookLoadProgress | null; elapsedMs: number; detailVisible: boolean } {
    const [status, setStatus] = useState<BookLoadProgress | null>(null);
    const [elapsedMs, setElapsedMs] = useState(0);
    const [detailVisible, setDetailVisible] = useState(delayMs === 0);
    const currentPageIndex = useReaderPagesStore('currentPageIndex');

    useEffect(() => {
        if (!active || !bookId) {
            setStatus(null);
            setElapsedMs(0);
            setDetailVisible(delayMs === 0);
            return () => {};
        }

        setStatus(null);
        setElapsedMs(0);
        setDetailVisible(delayMs === 0);

        let cancelled = false;
        const unregister = loadStatusCoordinator.register(
            bookId,
            pageNumber,
            delayMs,
            (nextStatus, nextElapsedMs, nextDetailVisible) => {
                if (cancelled) return;
                setStatus(nextStatus);
                setElapsedMs(nextElapsedMs);
                setDetailVisible(nextDetailVisible);
            },
        );

        return () => {
            cancelled = true;
            unregister();
        };
    }, [bookId, pageNumber, active, delayMs]);

    useEffect(() => {
        if (active && bookId) {
            loadStatusCoordinator.reschedule();
        }
    }, [active, bookId, currentPageIndex]);

    return { status, elapsedMs, detailVisible };
}

function computeProgressPercent(status: BookLoadProgress | null): number | null {
    if (!status || !status.active) return null;
    const loaded = Number(status.bytesLoaded || 0);
    const total = Number(status.bytesTotal || 0);
    if (loaded <= 0 || total <= 0) return null;
    return Math.max(1, Math.min(99, Math.round((loaded / total) * 100)));
}

function useLoadTextColors(): { primary: string; secondary: string; trackBg: string; chipBg: string; chipColor: string; chipBorder: string } {
    const theme = useTheme();
    const backgroundColor = useReaderSettingsStore('backgroundColor');
    const isLightCanvas =
        backgroundColor === ReaderBackgroundColor.WHITE ||
        backgroundColor === ReaderBackgroundColor.GRAY ||
        ((backgroundColor === ReaderBackgroundColor.THEME || backgroundColor === ReaderBackgroundColor.AUTO) &&
            theme.palette.mode === 'light');
    if (isLightCanvas) {
        return {
            primary: '#111827',
            secondary: 'rgba(17, 24, 39, 0.72)',
            trackBg: 'rgba(17, 24, 39, 0.14)',
            chipBg: 'rgba(79, 70, 229, 0.12)',
            chipColor: '#3730a3',
            chipBorder: 'rgba(79, 70, 229, 0.28)',
        };
    }
    return {
        primary: '#f8fafc',
        secondary: 'rgba(226, 232, 240, 0.74)',
        trackBg: 'rgba(255, 255, 255, 0.14)',
        chipBg: 'rgba(99, 102, 241, 0.22)',
        chipColor: '#c7d2fe',
        chipBorder: 'rgba(129, 140, 248, 0.35)',
    };
}

export const BookIndexProgress: React.FC<{ bookId?: string }> = ({ bookId }) => {
    const { rt } = useReaderHostI18n();
    const { status, elapsedMs } = useBookLoadStatus(bookId, 0, Boolean(bookId), 120);
    const colors = useLoadTextColors();
    const pct = computeProgressPercent(status);
    const provText = providerLabel(status?.provider, rt);
    const stageText = (status?.active && status.message && rt(status.message)) || stageFallbackLabel(status?.stage, 'index', rt);
    const loaded = Number(status?.bytesLoaded || 0);
    const total = Number(status?.bytesTotal || 0);
    const pagesFound = Number(status?.pagesFound || 0);
    const shownElapsed = Math.max(elapsedMs, Number(status?.elapsedMs || 0));

    const metaParts: string[] = [];
    if (loaded > 0 && total > 0 && pct !== null) {
        metaParts.push(`${formatBytes(loaded)} / ${formatBytes(total)} (${pct}%)`);
    } else if (loaded > 0) {
        metaParts.push(rt('已读取 {size}', { size: formatBytes(loaded) }));
    }
    if (pagesFound > 0) {
        metaParts.push(rt('已发现 {count} 页', { count: pagesFound }));
    }
    if (shownElapsed >= 1200) {
        metaParts.push(rt('已耗时 {seconds}s', { seconds: (shownElapsed / 1000).toFixed(1) }));
    }

    return (
        <Stack
            spacing={1.5}
            sx={{
                alignItems: 'center',
                width: 'min(320px, 84vw)',
                px: 2,
                py: 2,
                bgcolor: 'transparent',
                color: colors.primary,
                textAlign: 'center',
            }}
        >
            <CircularProgress
                thickness={4.5}
                size={38}
                variant={pct !== null ? 'determinate' : 'indeterminate'}
                value={pct ?? undefined}
            />
            {provText && (
                <Chip
                    size="small"
                    label={provText}
                    sx={{
                        height: 22,
                        fontSize: '0.72rem',
                        bgcolor: colors.chipBg,
                        color: colors.chipColor,
                        border: `1px solid ${colors.chipBorder}`,
                    }}
                />
            )}
            <Typography variant="body2" sx={{ fontWeight: 500, color: colors.primary, lineHeight: 1.45 }}>
                {stageText}
            </Typography>
            <Box sx={{ width: '100%' }}>
                <LinearProgress
                    variant={pct !== null ? 'determinate' : 'indeterminate'}
                    value={pct ?? undefined}
                    sx={{
                        height: 6,
                        borderRadius: 99,
                        bgcolor: colors.trackBg,
                    }}
                />
            </Box>
            <SlowLoadPrompt bookId={bookId} elapsed={elapsedMs} observedBytes={Math.max(loaded, total)} />
            {metaParts.length > 0 && (
                <Typography variant="caption" sx={{ color: colors.secondary }}>
                    {metaParts.join(' · ')}
                </Typography>
            )}
        </Stack>
    );
};

export const PageLoadProgress: React.FC<{ src: string; small?: boolean }> = ({ src, small }) => {
    const { rt } = useReaderHostI18n();
    const parsed = parseKomgaPageUrl(src);
    const shouldTrack = !small && parsed !== null;
    const colors = useLoadTextColors();
    const { status, elapsedMs, detailVisible } = useBookLoadStatus(
        parsed?.bookId,
        parsed?.pageNumber ?? 0,
        shouldTrack,
        240,
    );

    if (!shouldTrack || !detailVisible) {
        return <CircularProgress thickness={5} />;
    }

    const pct = computeProgressPercent(status);
    const provText = providerLabel(status?.provider, rt);
    const loaded = Number(status?.bytesLoaded || 0);
    const total = Number(status?.bytesTotal || 0);
    const shownElapsed = Math.max(elapsedMs, Number(status?.elapsedMs || 0));

    let label = rt('第 {page} 页 · 正在接收图像…', { page: parsed.pageNumber });
    if (status?.active) {
        label = rt('第 {page} 页 · {status}', {
            page: parsed.pageNumber,
            status: status.message ? rt(status.message) : stageFallbackLabel(status.stage, 'page', rt),
        });
    }

    const subParts: string[] = [];
    if (provText) subParts.push(provText);
    if (loaded > 0 && total > 0 && pct !== null) {
        subParts.push(`${formatBytes(loaded)} / ${formatBytes(total)} (${pct}%)`);
    } else if (loaded > 0) {
        subParts.push(rt('已缓冲 {size}', { size: formatBytes(loaded) }));
    }
    if (shownElapsed >= 1200) {
        subParts.push(`${(shownElapsed / 1000).toFixed(1)}s`);
    }

    return (
        <Stack
            spacing={1}
            sx={{
                alignItems: 'center',
                px: 2,
                py: 1.5,
                bgcolor: 'transparent',
                color: colors.primary,
                maxWidth: 'min(280px, 82vw)',
                textAlign: 'center',
            }}
        >
            <CircularProgress
                thickness={4.5}
                size={34}
                variant={pct !== null ? 'determinate' : 'indeterminate'}
                value={pct ?? undefined}
            />
            <Typography variant="caption" sx={{ color: colors.primary, fontWeight: 500, lineHeight: 1.4 }}>
                {label}
            </Typography>
            <Box sx={{ width: 170, maxWidth: '100%' }}>
                <LinearProgress
                    variant={pct !== null ? 'determinate' : 'indeterminate'}
                    value={pct ?? undefined}
                    sx={{
                        height: 5,
                        borderRadius: 99,
                        bgcolor: colors.trackBg,
                    }}
                />
            </Box>
            <SlowLoadPrompt
                bookId={parsed.bookId}
                page={parsed.pageNumber}
                elapsed={elapsedMs}
                observedBytes={Math.max(loaded, total)}
            />
            {subParts.length > 0 && (
                <Typography variant="caption" sx={{ color: colors.secondary, fontSize: '0.7rem' }}>
                    {subParts.join(' · ')}
                </Typography>
            )}
        </Stack>
    );
};

function epubErrorCopy(code: ChapterEPUBError['code'], rt: HostTranslator): {
    badge: string;
    title: string;
    description: string;
    canDownload: boolean;
} {
    switch (code) {
        case 'EPUB_REFLOW_UNSUPPORTED':
            return {
                badge: rt('EPUB · 文本'),
                title: rt('该文件为文字排版型 EPUB，不支持漫画按页阅读'),
                description: rt('可下载原 EPUB 文件至电子书阅读器打开，或通过 Kobo 无线同步原样阅读。'),
                canDownload: true,
            };
        case 'EPUB_DRM_UNSUPPORTED':
            return {
                badge: rt('EPUB · DRM'),
                title: rt('该 EPUB 受 DRM 加密保护，暂不支持在线阅读'),
                description: rt('受版权加密保护的 EPUB 无法在线解析图片页面，可下载原文件至已授权的阅读器打开。'),
                canDownload: true,
            };
        default:
            return {
                badge: rt('EPUB 解析失败'),
                title: rt('EPUB 文件结构损坏或无法解析'),
                description: rt('无法读取该 EPUB 的目录或页面结构，请检查源文件是否完整。'),
                canDownload: false,
            };
    }
}

export const EPUBUnsupportedCard: React.FC<{ chapterId: number; error: ChapterEPUBError }> = ({ chapterId, error }) => {
    const { rt } = useReaderHostI18n();
    const theme = useTheme();
    const backgroundColor = useReaderSettingsStore('backgroundColor');
    const [nextChapter, setNextChapter] = useState<NextReadableChapterTarget | null>(null);
    const [checkingNext, setCheckingNext] = useState(true);
    const [skipping, setSkipping] = useState(false);

    useEffect(() => {
        let cancelled = false;
        setCheckingNext(true);
        setNextChapter(null);
        setSkipping(false);
        void KomgaHostBridge.findNextReadableChapter(chapterId)
            .then((target) => {
                if (!cancelled) {
                    setNextChapter(target);
                    setCheckingNext(false);
                }
            })
            .catch(() => {
                if (!cancelled) {
                    setNextChapter(null);
                    setCheckingNext(false);
                }
            });
        return () => {
            cancelled = true;
        };
    }, [chapterId]);

    const isLightCanvas =
        backgroundColor === ReaderBackgroundColor.WHITE ||
        backgroundColor === ReaderBackgroundColor.GRAY ||
        ((backgroundColor === ReaderBackgroundColor.THEME || backgroundColor === ReaderBackgroundColor.AUTO) &&
            theme.palette.mode === 'light');

    const isReflow = error.code === 'EPUB_REFLOW_UNSUPPORTED';
    const surface = isLightCanvas
        ? {
              cardBg: '#ffffff',
              border: 'rgba(15, 23, 42, 0.14)',
              shadow: '0 10px 30px rgba(15, 23, 42, 0.08)',
              primary: '#0f172a',
              secondary: 'rgba(15, 23, 42, 0.72)',
              muted: 'rgba(15, 23, 42, 0.56)',
              chipBg: isReflow ? 'rgba(217, 119, 6, 0.12)' : 'rgba(220, 38, 38, 0.12)',
              chipColor: isReflow ? '#92400e' : '#991b1b',
              chipBorder: isReflow ? 'rgba(217, 119, 6, 0.35)' : 'rgba(220, 38, 38, 0.32)',
          }
        : {
              cardBg: '#161a24',
              border: 'rgba(255, 255, 255, 0.14)',
              shadow: '0 14px 36px rgba(0, 0, 0, 0.45)',
              primary: '#f8fafc',
              secondary: 'rgba(226, 232, 240, 0.78)',
              muted: 'rgba(148, 163, 184, 0.85)',
              chipBg: isReflow ? 'rgba(245, 158, 11, 0.18)' : 'rgba(248, 113, 113, 0.18)',
              chipColor: isReflow ? '#fcd34d' : '#fca5a5',
              chipBorder: isReflow ? 'rgba(245, 158, 11, 0.38)' : 'rgba(248, 113, 113, 0.38)',
          };

    const copy = epubErrorCopy(error.code, rt);
    const downloadUrl = copy.canDownload ? error.fileDownloadUrl : '';

    const handleSkipNext = () => {
        if (!nextChapter || skipping) return;
        setSkipping(true);
        const route = KomgaHostBridge.resolveBookRoute(nextChapter.mangaId, nextChapter.sourceOrder);
        if (route) {
            const nextSearchParams = new URLSearchParams(window.location.search);
            nextSearchParams.delete('page');
            const nextSearch = nextSearchParams.toString();
            ReactRouter.navigate(
                {
                    pathname: `/series/${encodeURIComponent(route.seriesId)}/book/${encodeURIComponent(route.bookId)}`,
                    search: nextSearch ? `?${nextSearch}` : '',
                },
                {
                    replace: true,
                    state: { resumeMode: ReaderResumeMode.START, updateInitialChapter: true },
                },
            );
            return;
        }
        ReaderService.navigateToChapter(
            { mangaId: nextChapter.mangaId, sourceOrder: nextChapter.sourceOrder },
            { resumeMode: ReaderResumeMode.START, updateInitialChapter: true },
        );
    };

    const handleExit = () => {
        void KomgaHostBridge.exitToPrevious(error.seriesId || undefined);
    };

    return (
        <Stack
            data-epub-error-card={error.code}
            spacing={2}
            onClick={(event) => event.stopPropagation()}
            sx={{
                width: 'min(440px, 92vw)',
                p: 3,
                borderRadius: 3,
                bgcolor: surface.cardBg,
                color: surface.primary,
                border: `1px solid ${surface.border}`,
                boxShadow: surface.shadow,
                textAlign: 'center',
                alignItems: 'center',
                pointerEvents: 'auto',
            }}
        >
            <Chip
                size="small"
                label={copy.badge}
                sx={{
                    height: 24,
                    fontSize: '0.75rem',
                    fontWeight: 600,
                    bgcolor: surface.chipBg,
                    color: surface.chipColor,
                    border: `1px solid ${surface.chipBorder}`,
                }}
            />
            <Typography variant="h6" sx={{ fontSize: '1.05rem', fontWeight: 700, lineHeight: 1.45, color: surface.primary }}>
                {copy.title}
            </Typography>
            {error.bookName && (
                <Typography variant="caption" sx={{ color: surface.muted, wordBreak: 'break-word' }}>
                    {rt('当前分卷：{bookName}', { bookName: error.bookName })}
                </Typography>
            )}
            <Typography variant="body2" sx={{ color: surface.secondary, lineHeight: 1.6 }}>
                {copy.description}
            </Typography>
            <Stack
                direction="row"
                useFlexGap
                sx={{
                    flexWrap: 'wrap',
                    justifyContent: 'center',
                    gap: 1,
                    pt: 0.5,
                    width: '100%',
                }}
            >
                {downloadUrl && (
                    <Button
                        component="a"
                        href={downloadUrl}
                        download
                        variant="contained"
                        onClick={(event) => event.stopPropagation()}
                    >
                        {rt('下载原 EPUB')}
                    </Button>
                )}
                {nextChapter && (
                    <Button
                        variant={downloadUrl ? 'outlined' : 'contained'}
                        disabled={skipping}
                        title={nextChapter.name ? rt('跳至：{name}', { name: nextChapter.name }) : undefined}
                        onClick={(event) => {
                            event.stopPropagation();
                            handleSkipNext();
                        }}
                    >
                        {skipping ? rt('正在切换…') : rt('跳过此卷，阅读下一卷')}
                    </Button>
                )}
                <Button
                    variant="outlined"
                    color="inherit"
                    onClick={(event) => {
                        event.stopPropagation();
                        handleExit();
                    }}
                    sx={{ borderColor: surface.border, color: surface.primary }}
                >
                    {rt('返回详情页')}
                </Button>
            </Stack>
            {!checkingNext && !nextChapter && (
                <Typography variant="caption" sx={{ color: surface.muted }}>
                    {rt('当前已是该系列的最后一卷。')}
                </Typography>
            )}
        </Stack>
    );
};
