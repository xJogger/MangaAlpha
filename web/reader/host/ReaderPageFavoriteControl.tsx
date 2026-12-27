/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import IconButton from '@mui/material/IconButton';
import Menu from '@mui/material/Menu';
import MenuItem from '@mui/material/MenuItem';
import Snackbar from '@mui/material/Snackbar';
import StarIcon from '@mui/icons-material/Star';
import StarBorderIcon from '@mui/icons-material/StarBorder';
import React, { memo, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { CustomTooltip } from '@/base/components/CustomTooltip.tsx';
import { ReadingDirection, ReadingMode } from '@/features/reader/Reader.types.ts';
import { getPage } from '@/features/reader/overlay/progress-bar/ReaderProgressBar.utils.tsx';
import { useReaderChaptersStore, useReaderPagesStore, useReaderSettingsStore } from '@/features/reader/stores/ReaderStore.ts';
import { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';
import { translateReaderApiError } from '@/host/ReaderHostI18n.ts';
import { useReaderHostI18n } from '@/host/useReaderHostI18n.ts';

export interface VisiblePageSlot {
    primary: { index: number };
    secondary?: { index: number } | null;
}

export type VisibleFavoritePages =
    | { mode: 'single'; pageNumber: number }
    | { mode: 'spread'; leftPage: number; rightPage: number };

export interface ResolveVisibleFavoritePagesParams {
    currentPageIndex: number;
    pages: ReadonlyArray<VisiblePageSlot>;
    totalPages: number;
    readingMode: unknown;
    readingDirection: unknown;
}

export interface PageFavoriteToggleResult {
    status: 'ok' | 'busy' | 'stale' | 'incognito' | 'error';
    favorited: boolean;
    pageNumber: number;
    message?: string;
}

export interface PageFavoriteControllerOptions {
    fetchImpl?: typeof fetch;
    getUserId?: () => string | null;
    isIncognito?: () => boolean;
    onChange?: (favoritedPages: ReadonlySet<number>) => void;
}

export interface ReaderPageFavoriteControlProps {
    variant: 'desktop' | 'mobile';
}

type TranslateFn = (key: string, vars?: Record<string, string | number>) => string;

function unwrapSettingValue<T>(raw: unknown): T | undefined {
    if (raw && typeof raw === 'object' && 'value' in (raw as Record<string, unknown>)) {
        return (raw as { value: T }).value;
    }
    return raw as T | undefined;
}

function clampOneBasedPage(page: number, totalPages: number): number {
    const safeMax = Math.max(1, Math.floor(Number(totalPages) || 0));
    const safeVal = Math.floor(Number(page) || 1);
    return safeVal < 1 ? 1 : safeVal > safeMax ? safeMax : safeVal;
}

/**
 * Resolves the 1-based page number(s) currently displayed in the reader viewport.
 * Aligns double-page physical left/right order with Suwayomi ReaderDoublePagedPager:
 * RTL puts the higher page on the physical left; LTR puts the lower page on the physical left.
 */
export function resolveVisibleFavoritePages(params: ResolveVisibleFavoritePagesParams): VisibleFavoritePages {
    const { currentPageIndex, pages, totalPages, readingMode, readingDirection } = params;
    const safeIndex = Math.max(0, Math.floor(Number(currentPageIndex) || 0));
    const currentSpread = Array.isArray(pages) && pages.length > 0 ? getPage(safeIndex, pages as never) : undefined;
    const primaryIndex = currentSpread?.primary?.index ?? safeIndex;
    const primaryPage = clampOneBasedPage(primaryIndex + 1, totalPages);

    const effectiveMode = unwrapSettingValue<ReadingMode>(readingMode);
    const secondary = currentSpread?.secondary;
    if (effectiveMode !== ReadingMode.DOUBLE_PAGE || !secondary || secondary.index === primaryIndex) {
        return { mode: 'single', pageNumber: primaryPage };
    }

    const secondaryPage = clampOneBasedPage(secondary.index + 1, totalPages);
    const minPage = Math.min(primaryPage, secondaryPage);
    const maxPage = Math.max(primaryPage, secondaryPage);
    const effectiveDirection = unwrapSettingValue<ReadingDirection>(readingDirection);
    return effectiveDirection === ReadingDirection.LTR
        ? { mode: 'spread', leftPage: minPage, rightPage: maxPage }
        : { mode: 'spread', leftPage: maxPage, rightPage: minPage };
}

export function isVisibleFavoriteActive(visible: VisibleFavoritePages, favoritedPages: ReadonlySet<number>): boolean {
    return visible.mode === 'spread'
        ? favoritedPages.has(visible.leftPage) || favoritedPages.has(visible.rightPage)
        : favoritedPages.has(visible.pageNumber);
}

export function buildPageFavoriteHeaders(withJsonBody: boolean, userId?: string | null): Record<string, string> {
    const headers: Record<string, string> = { 'X-FK115-UI': '1' };
    const resolvedUserId = userId !== undefined ? userId : KomgaHostBridge.currentUserId;
    if (resolvedUserId) headers['X-FK115-User-Id'] = resolvedUserId;
    if (withJsonBody) headers['Content-Type'] = 'application/json';
    return headers;
}

export function parsePageFavoritesPayload(payload: unknown): Set<number> {
    const out = new Set<number>();
    const rawList = Array.isArray(payload)
        ? payload
        : Array.isArray((payload as { items?: unknown[] } | null)?.items)
            ? (payload as { items: unknown[] }).items
            : Array.isArray((payload as { content?: unknown[] } | null)?.content)
                ? (payload as { content: unknown[] }).content
                : [];
    for (const entry of rawList) {
        const pn = Number((entry as { pageNumber?: unknown } | null)?.pageNumber);
        if (Number.isInteger(pn) && pn >= 1) out.add(pn);
    }
    return out;
}

async function extractFavoriteErrorMessage(resp: Response): Promise<string> {
    let rawMsg = '';
    let code: string | undefined;
    try {
        const body = (await resp.json()) as { code?: unknown; error?: unknown; message?: unknown } | null;
        if (typeof body?.message === 'string' && body.message.trim()) rawMsg = body.message.trim();
        if (typeof body?.code === 'string') code = body.code;
        else if (typeof body?.error === 'string') code = body.error;
    } catch {
        // Ignore malformed or empty error bodies.
    }
    return translateReaderApiError(code, rawMsg, resp.status);
}

function buildToggleRequest(
    bookId: string,
    pageNumber: number,
    wasFavorited: boolean,
    userId: string | null,
): { url: string; init: RequestInit } {
    const encoded = encodeURIComponent(bookId);
    if (wasFavorited) {
        return {
            url: `/api/v1/books/${encoded}/page-favorites/${pageNumber}`,
            init: { method: 'DELETE', credentials: 'include', headers: buildPageFavoriteHeaders(false, userId) },
        };
    }
    return {
        url: `/api/v1/books/${encoded}/page-favorites`,
        init: {
            method: 'POST',
            credentials: 'include',
            headers: buildPageFavoriteHeaders(true, userId),
            body: JSON.stringify({ pageNumber }),
        },
    };
}

export class PageFavoriteSessionController {
    private readonly fetchImpl: typeof fetch;
    private readonly getUserId: () => string | null;
    private readonly isIncognito: () => boolean;
    private readonly onChange?: (favoritedPages: ReadonlySet<number>) => void;
    private activeBookId = '';
    private loadController: AbortController | null = null;
    private favoritedPages = new Set<number>();
    private locallyMutatedPages = new Map<number, boolean>();
    private inFlightPages = new Set<string>();

    constructor(options: PageFavoriteControllerOptions = {}) {
        this.fetchImpl = options.fetchImpl ?? ((input, init) => fetch(input, init));
        this.getUserId = options.getUserId ?? (() => KomgaHostBridge.currentUserId);
        this.isIncognito = options.isIncognito ?? (() => (
            typeof KomgaHostBridge.isIncognito === 'function' ? KomgaHostBridge.isIncognito() : false
        ));
        this.onChange = options.onChange;
    }

    public getFavoritedPages(): ReadonlySet<number> {
        return this.favoritedPages;
    }

    public isPageBusy(bookId: string, pageNumber: number): boolean {
        return this.inFlightPages.has(`${bookId}:${pageNumber}`);
    }

    private emit(): void {
        this.onChange?.(new Set(this.favoritedPages));
    }

    private applyLocalMutations(baseSet: Set<number>): Set<number> {
        for (const [pg, fav] of this.locallyMutatedPages.entries()) {
            if (fav) baseSet.add(pg);
            else baseSet.delete(pg);
        }
        return baseSet;
    }

    public async loadBook(bookId: string): Promise<ReadonlySet<number>> {
        if (this.loadController) {
            this.loadController.abort();
            this.loadController = null;
        }
        this.activeBookId = bookId;
        this.favoritedPages = new Set<number>();
        this.locallyMutatedPages.clear();
        this.emit();
        if (!bookId || this.isIncognito()) return this.favoritedPages;

        const controller = new AbortController();
        this.loadController = controller;
        const url = `/api/v1/books/${encodeURIComponent(bookId)}/page-favorites`;
        try {
            const resp = await this.fetchImpl(url, {
                method: 'GET',
                credentials: 'include',
                headers: buildPageFavoriteHeaders(false, this.getUserId()),
                signal: controller.signal,
            });
            if (controller.signal.aborted || this.activeBookId !== bookId) return this.favoritedPages;
            if (resp.status === 404 || !resp.ok) {
                this.favoritedPages = this.applyLocalMutations(new Set<number>());
                this.emit();
                return this.favoritedPages;
            }
            const data: unknown = await resp.json();
            if (controller.signal.aborted || this.activeBookId !== bookId) return this.favoritedPages;
            this.favoritedPages = this.applyLocalMutations(parsePageFavoritesPayload(data));
            this.emit();
        } catch {
            if (!controller.signal.aborted && this.activeBookId === bookId) {
                this.favoritedPages = this.applyLocalMutations(new Set<number>());
                this.emit();
            }
        } finally {
            if (this.loadController === controller) this.loadController = null;
        }
        return this.favoritedPages;
    }

    public async togglePage(bookId: string, pageNumber: number): Promise<PageFavoriteToggleResult> {
        const key = `${bookId}:${pageNumber}`;
        const wasFavorited = this.favoritedPages.has(pageNumber);
        if (this.isIncognito()) return { status: 'incognito', favorited: false, pageNumber };
        if (!bookId || !Number.isInteger(pageNumber) || pageNumber < 1) {
            return { status: 'error', favorited: wasFavorited, pageNumber };
        }
        if (this.inFlightPages.has(key)) return { status: 'busy', favorited: wasFavorited, pageNumber };

        this.inFlightPages.add(key);
        const { url, init } = buildToggleRequest(bookId, pageNumber, wasFavorited, this.getUserId());
        try {
            const resp = await this.fetchImpl(url, init);
            if (!resp.ok) {
                return { status: 'error', favorited: wasFavorited, pageNumber, message: await extractFavoriteErrorMessage(resp) };
            }
            const nextFavorited = !wasFavorited;
            if (this.activeBookId !== bookId) return { status: 'stale', favorited: nextFavorited, pageNumber };
            this.locallyMutatedPages.set(pageNumber, nextFavorited);
            const nextSet = new Set(this.favoritedPages);
            if (nextFavorited) nextSet.add(pageNumber);
            else nextSet.delete(pageNumber);
            this.favoritedPages = nextSet;
            this.emit();
            return { status: 'ok', favorited: nextFavorited, pageNumber };
        } catch (err) {
            const message = err instanceof Error && err.message ? err.message : undefined;
            return { status: 'error', favorited: wasFavorited, pageNumber, message };
        } finally {
            this.inFlightPages.delete(key);
        }
    }

    public dispose(): void {
        if (this.loadController) {
            this.loadController.abort();
            this.loadController = null;
        }
        this.activeBookId = '';
        this.locallyMutatedPages.clear();
        this.inFlightPages.clear();
    }
}

function resolveFavoriteTooltipTitle(visible: VisibleFavoritePages, isActive: boolean, rt: TranslateFn): string {
    if (visible.mode === 'spread') return rt('收藏当前双页');
    return isActive ? rt('取消收藏本页') : rt('收藏本页');
}

function resolveToggleNoticeText(res: PageFavoriteToggleResult, rt: TranslateFn): string {
    if (res.status === 'ok') {
        return res.favorited
            ? rt('已收藏第 {page} 页', { page: res.pageNumber })
            : rt('已取消第 {page} 页收藏', { page: res.pageNumber });
    }
    return res.status === 'error' ? (res.message || rt('单页收藏操作失败')) : '';
}

const PageFavoriteSpreadMenu = ({
    anchorEl, leftPage, rightPage, favoritedPages, onClose, onSelectPage, rt,
}: {
    anchorEl: HTMLElement | null;
    leftPage: number;
    rightPage: number;
    favoritedPages: ReadonlySet<number>;
    onClose: () => void;
    onSelectPage: (pageNumber: number) => void;
    rt: TranslateFn;
}) => (
    <Menu anchorEl={anchorEl} open={Boolean(anchorEl)} onClose={onClose} onClick={(e) => e.stopPropagation()}>
        <MenuItem data-reader-page-favorite-side="left" onClick={() => { onClose(); onSelectPage(leftPage); }}>
            {favoritedPages.has(leftPage)
                ? rt('★ 取消左页收藏（第 {page} 页）', { page: leftPage })
                : rt('☆ 收藏左页（第 {page} 页）', { page: leftPage })}
        </MenuItem>
        <MenuItem data-reader-page-favorite-side="right" onClick={() => { onClose(); onSelectPage(rightPage); }}>
            {favoritedPages.has(rightPage)
                ? rt('★ 取消右页收藏（第 {page} 页）', { page: rightPage })
                : rt('☆ 收藏右页（第 {page} 页）', { page: rightPage })}
        </MenuItem>
    </Menu>
);

const BaseReaderPageFavoriteControl = ({ variant }: ReaderPageFavoriteControlProps) => {
    const { rt } = useReaderHostI18n();
    const currentChapter = useReaderChaptersStore('currentChapter');
    const currentPageIndex = useReaderPagesStore('currentPageIndex');
    const pages = useReaderPagesStore('pages');
    const totalPages = useReaderPagesStore('totalPages');
    const readingMode = useReaderSettingsStore('readingMode');
    const readingDirection = useReaderSettingsStore('readingDirection');

    const incognito = typeof KomgaHostBridge.isIncognito === 'function' && KomgaHostBridge.isIncognito();
    const bookId = !incognito && currentChapter?.id !== undefined ? (KomgaHostBridge.getBookIdForChapter(currentChapter.id) ?? '') : '';
    const [favoritedPages, setFavoritedPages] = useState<ReadonlySet<number>>(() => new Set<number>());
    const [menuAnchorEl, setMenuAnchorEl] = useState<HTMLElement | null>(null);
    const [notice, setNotice] = useState<string>('');

    const controllerRef = useRef<PageFavoriteSessionController | null>(null);
    if (!controllerRef.current) {
        controllerRef.current = new PageFavoriteSessionController({ onChange: (next) => setFavoritedPages(next) });
    }

    useEffect(() => {
        setMenuAnchorEl(null);
        void controllerRef.current?.loadBook(bookId);
    }, [bookId]);

    useEffect(() => () => controllerRef.current?.dispose(), []);

    const effectiveTotal = totalPages || currentChapter?.pageCount || 1;
    const visiblePages = useMemo(
        () => resolveVisibleFavoritePages({ currentPageIndex, pages, totalPages: effectiveTotal, readingMode, readingDirection }),
        [currentPageIndex, pages, effectiveTotal, readingMode, readingDirection],
    );

    useEffect(() => {
        if (visiblePages.mode !== 'spread') setMenuAnchorEl(null);
    }, [visiblePages.mode]);

    const isActive = isVisibleFavoriteActive(visiblePages, favoritedPages);
    const isSpread = visiblePages.mode === 'spread';
    const menuOpen = Boolean(menuAnchorEl) && isSpread;
    const tooltipTitle = resolveFavoriteTooltipTitle(visiblePages, isActive, rt);

    const handleTogglePage = useCallback(async (pageNumber: number) => {
        if (!bookId || !controllerRef.current) return;
        const msg = resolveToggleNoticeText(await controllerRef.current.togglePage(bookId, pageNumber), rt);
        if (msg) setNotice(msg);
    }, [bookId, rt]);

    const handleButtonClick = useCallback((e: React.MouseEvent<HTMLButtonElement>) => {
        e.stopPropagation();
        if (!bookId) return;
        if (visiblePages.mode === 'spread') {
            setMenuAnchorEl(e.currentTarget);
            return;
        }
        void handleTogglePage(visiblePages.pageNumber);
    }, [bookId, visiblePages, handleTogglePage]);

    const closeMenu = useCallback(() => setMenuAnchorEl(null), []);
    if (incognito) return null;

    return (
        <>
            <CustomTooltip title={tooltipTitle} disabled={!bookId}>
                <IconButton
                    color="inherit"
                    disabled={!bookId}
                    onClick={handleButtonClick}
                    aria-label={tooltipTitle}
                    aria-pressed={isSpread ? undefined : isActive}
                    aria-haspopup={isSpread ? 'menu' : undefined}
                    aria-expanded={isSpread ? menuOpen : undefined}
                    data-reader-page-favorite="true"
                    data-reader-page-favorite-active={isActive ? 'true' : 'false'}
                    data-reader-page-favorite-variant={variant}
                >
                    {isActive ? <StarIcon sx={{ color: 'warning.main' }} /> : <StarBorderIcon />}
                </IconButton>
            </CustomTooltip>
            {visiblePages.mode === 'spread' && (
                <PageFavoriteSpreadMenu
                    anchorEl={menuAnchorEl}
                    leftPage={visiblePages.leftPage}
                    rightPage={visiblePages.rightPage}
                    favoritedPages={favoritedPages}
                    onClose={closeMenu}
                    onSelectPage={(pn) => void handleTogglePage(pn)}
                    rt={rt}
                />
            )}
            <Snackbar
                open={Boolean(notice)}
                autoHideDuration={2200}
                onClose={() => setNotice('')}
                message={notice}
                anchorOrigin={{ vertical: 'bottom', horizontal: 'center' }}
            />
        </>
    );
};

export const ReaderPageFavoriteControl = memo(BaseReaderPageFavoriteControl);
