/*
 * Copyright (C) Contributors to the Suwayomi project
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// INVARIANT(§3.2, §5.14)

import { rt, translateReaderApiError } from './ReaderHostI18n.ts';

export function translateBridgeMessage(key: string, vars?: Record<string, string | number>): string {
    if (typeof rt === 'function') {
        return rt(key, vars);
    }
    if (!vars) return key;
    return key.replace(/\{([a-zA-Z0-9_]+)\}/g, (match, name) =>
        Object.prototype.hasOwnProperty.call(vars, name) && vars[name] !== undefined && vars[name] !== null
            ? String(vars[name])
            : match,
    );
}

export interface KomgaAPIError extends Error {
    code?: string;
    status?: number;
    fileDownloadUrl?: string;
}

export async function komgaResponse(
    path: string,
    init?: RequestInit,
    expectedUser?: Promise<string>,
): Promise<Response> {
    const headers = new Headers(init?.headers ?? {});
    headers.set('X-FK115-UI', '1');
    if (expectedUser) headers.set('X-FK115-Reader-Boot', '1');
    if (init?.body !== undefined && !headers.has('Content-Type')) {
        headers.set('Content-Type', 'application/json');
    }
    const resp = await fetch(path, { ...init, credentials: 'same-origin', headers });
    if (resp.status === 401) {
        const redirect = encodeURIComponent(window.location.pathname + window.location.search);
        window.location.assign(`/login?redirect=${redirect}`);
        throw new Error('Authentication required');
    }
    if (expectedUser) {
        const userId = await expectedUser;
        if (!userId || resp.headers.get('X-FK115-User-Id') !== userId) {
            throw new Error('Active session user changed; please reload.');
        }
    }
    if (!resp.ok) {
        let rawMsg = '';
        let code: string | undefined;
        let fileDownloadUrl: string | undefined;
        try {
            const errJson = await resp.json();
            if (typeof errJson?.message === 'string' && errJson.message.trim()) rawMsg = errJson.message.trim();
            if (typeof errJson?.code === 'string') code = errJson.code;
            else if (typeof errJson?.error === 'string') code = errJson.error;
            if (typeof errJson?.fileDownloadUrl === 'string' && errJson.fileDownloadUrl.trim()) {
                fileDownloadUrl = errJson.fileDownloadUrl.trim();
            }
        } catch {
            // ignore
        }
        const msg =
            typeof translateReaderApiError === 'function'
                ? translateReaderApiError(code, rawMsg, resp.status)
                : rawMsg || `HTTP ${resp.status}`;
        const err = new Error(msg) as KomgaAPIError;
        err.code = code;
        err.status = resp.status;
        err.fileDownloadUrl = fileDownloadUrl;
        throw err;
    }
    return resp;
}

export async function komgaFetch<T>(
    path: string,
    init?: RequestInit,
    expectedUser?: Promise<string>,
    onResponse?: (resp: Response) => void,
): Promise<T> {
    const response = await komgaResponse(path, init, expectedUser);
    onResponse?.(response);
    return response.status === 204 ? (undefined as T) : ((await response.json()) as T);
}

export interface LowBandwidthPreferences {
    lowBandwidthMode: boolean | null;
    lowBandwidthPolicy: 'off' | 'default_on' | 'force_on';
    lowBandwidthEffective: boolean;
}

export interface ReaderPageURLOptions {
    eink?: boolean;
}

export interface PageUrlPolicyContext {
    getCurrentUserId: () => string | null;
    isIdentityMismatch: () => boolean;
    getActiveBookId: () => string | null;
    ensureUserContext: () => Promise<string>;
    userBoundHeaders: () => Record<string, string>;
    readCoverVersion: (userId: string) => string;
}

interface WarmPageEntry {
    bookId: string;
    page: number;
    pathname: string;
    userId: string | null;
    lowBandwidth: string | null;
    deferredAccountPolicy: boolean;
    revision: number;
    controller: AbortController;
    timeoutTimer?: ReturnType<typeof setTimeout>;
    releaseTimer?: ReturnType<typeof setTimeout>;
    response: Promise<Blob | null>;
}

export class ReaderPageUrlPolicy {
    public lowBandwidthInitPromise: Promise<void> = Promise.resolve();

    private lowBandwidthPreferences: LowBandwidthPreferences | null = null;

    private lowBandwidthRevision = 0;

    private lowBandwidthSaving = false;

    private lowBandwidthListeners = new Set<() => void>();

    private lowBandwidthInvalidationListeners = new Set<() => void>();

    private lowBandwidthSession = new Map<string, 'enabled' | 'dismissed'>();

    private pageSizes = new Map<string, Map<number, number>>();

    private averagePageSizes = new Map<string, number>();

    private warmPage?: WarmPageEntry;

    private readonly ctx: PageUrlPolicyContext;

    constructor(ctx: PageUrlPolicyContext) {
        this.ctx = ctx;
    }

    public initLowBandwidth(): void {
        this.lowBandwidthInitPromise = this.refreshLowBandwidth();
    }

    public subscribeLowBandwidth = (listener: () => void): (() => void) => {
        this.lowBandwidthListeners.add(listener);
        return () => {
            this.lowBandwidthListeners.delete(listener);
        };
    };

    public subscribeLowBandwidthInvalidation = (listener: () => void): (() => void) => {
        this.lowBandwidthInvalidationListeners.add(listener);
        return () => {
            this.lowBandwidthInvalidationListeners.delete(listener);
        };
    };

    public notifyLowBandwidthListeners(): void {
        this.lowBandwidthListeners.forEach((listener) => listener());
    }

    public hasSessionOverrides(): boolean {
        return this.lowBandwidthSession.size > 0;
    }

    public getLowBandwidthPreferences = (): LowBandwidthPreferences | null => this.lowBandwidthPreferences;

    public isActiveBookTemporaryLowBandwidth = (): boolean => {
        const activeBookId = this.ctx.getActiveBookId();
        return Boolean(activeBookId && this.lowBandwidthSession.get(activeBookId) === 'enabled');
    };

    public isEffectiveLowBandwidth(bookId: string): boolean {
        if (this.lowBandwidthSession.get(bookId) === 'enabled') return true;
        return Boolean(this.lowBandwidthPreferences?.lowBandwidthEffective);
    }

    public locationOrigin(): string {
        return window.location?.origin || 'http://localhost';
    }

    private notifyLowBandwidthInvalidation(): void {
        this.lowBandwidthInvalidationListeners.forEach((listener) => {
            try {
                listener();
            } catch {
                // Keep bridge state and remaining subscribers unaffected.
            }
        });
    }

    private applyLowBandwidthPreferences(preferences: LowBandwidthPreferences, forceInvalidate = false): void {
        const hadPrevious = this.lowBandwidthPreferences !== null;
        const effectiveChanged =
            hadPrevious && this.lowBandwidthPreferences!.lowBandwidthEffective !== preferences.lowBandwidthEffective;
        const initialEnabled = !hadPrevious && preferences.lowBandwidthEffective;
        if (effectiveChanged || forceInvalidate) {
            this.lowBandwidthRevision += 1;
            this.clearWarmPage(true);
        }
        this.lowBandwidthPreferences = preferences;
        this.notifyLowBandwidthListeners();
        if (effectiveChanged || forceInvalidate || initialEnabled) {
            this.notifyLowBandwidthInvalidation();
        }
    }

    public async refreshLowBandwidth(): Promise<void> {
        if (this.lowBandwidthSaving || this.ctx.isIdentityMismatch()) return;
        const previous = this.lowBandwidthPreferences;
        try {
            const { preferences, user } = await komgaFetch<{
                preferences?: LowBandwidthPreferences;
                user?: { id?: string };
            }>('/admin/api/me');
            const userId = await this.ctx.ensureUserContext();
            if (!userId || this.ctx.isIdentityMismatch() || user?.id !== userId) return;
            if (preferences && !this.lowBandwidthSaving && this.lowBandwidthPreferences === previous) {
                this.applyLowBandwidthPreferences(preferences);
            }
        } catch {
            // Individual image requests still use the server-side account policy.
        }
    }

    public async saveLowBandwidth(value: boolean): Promise<void> {
        if (this.lowBandwidthSaving) return;
        this.lowBandwidthSaving = true;
        try {
            const id = await this.ctx.ensureUserContext();
            if (!id || this.ctx.isIdentityMismatch()) throw new Error(translateBridgeMessage('请重新打开阅读器后再试'));
            const { preferences } = await komgaFetch<{ preferences: LowBandwidthPreferences }>(
                '/admin/api/me/preferences',
                {
                    method: 'PUT',
                    headers: this.ctx.userBoundHeaders(),
                    body: JSON.stringify({ lowBandwidthMode: value }),
                },
            );
            let clearedSessionOverride = false;
            if (!value) {
                for (const [bookId, state] of this.lowBandwidthSession.entries()) {
                    if (state === 'enabled') {
                        this.lowBandwidthSession.delete(bookId);
                        clearedSessionOverride = true;
                    }
                }
            }
            this.applyLowBandwidthPreferences(preferences, clearedSessionOverride);
        } finally {
            this.lowBandwidthSaving = false;
        }
    }

    public allowLowBandwidthPrompt(bookId: string): boolean {
        return (
            !this.ctx.isIdentityMismatch() &&
            this.lowBandwidthPreferences?.lowBandwidthEffective === false &&
            !this.lowBandwidthSession.has(bookId)
        );
    }

    public setLowBandwidthSession(bookId: string, enabled: boolean): void {
        if (!this.allowLowBandwidthPrompt(bookId)) return;
        this.lowBandwidthSession.set(bookId, enabled ? 'enabled' : 'dismissed');
        if (enabled) {
            this.clearWarmPage(true);
        }
        this.notifyLowBandwidthListeners();
        if (enabled) {
            this.notifyLowBandwidthInvalidation();
        }
    }

    public readerPageURL(src: string, bookId: string, options?: ReaderPageURLOptions): string {
        const url = new URL(src, this.locationOrigin());
        const userId = this.ctx.getCurrentUserId();
        if (userId) {
            url.searchParams.set('u', userId);
        }
        if (this.isEffectiveLowBandwidth(bookId)) {
            url.searchParams.set('low_bw', '1');
        } else {
            url.searchParams.delete('low_bw');
        }
        if (options?.eink === true) {
            url.searchParams.set('eink', '1');
        } else if (options?.eink === false) {
            url.searchParams.delete('eink');
        }
        url.searchParams.delete('reader_bw_revision');
        return url.href;
    }

    public buildChapterPageUrl(bookId: string, pageNumber: number, incognito: boolean): string {
        const path = `/api/v1/books/${encodeURIComponent(bookId)}/pages/${pageNumber}`;
        const userId = this.ctx.getCurrentUserId();
        if (!userId && !incognito) return path;
        const url = new URL(path, this.locationOrigin());
        if (userId) {
            url.searchParams.set('u', userId);
        }
        if (incognito) {
            url.searchParams.set('updateProgress', 'false');
        }
        return url.pathname + url.search;
    }

    public buildSeriesThumbnailUrl(seriesId: string): string {
        const base = `/api/v1/series/${encodeURIComponent(seriesId)}/thumbnail`;
        const currentUserId = this.ctx.getCurrentUserId();
        if (!currentUserId) return `${base}?placeholder=1`;
        const uid = encodeURIComponent(currentUserId);
        const ver = this.ctx.readCoverVersion(currentUserId);
        return ver
            ? `${base}?u=${uid}&v=${encodeURIComponent(ver)}&defer=1&placeholder=1`
            : `${base}?u=${uid}&defer=1&placeholder=1`;
    }

    public setBookAveragePageSize(bookId: string, avgBytes: number): void {
        this.averagePageSizes.set(bookId, avgBytes);
    }

    public setBookPageSizes(bookId: string, sizes: Map<number, number>): void {
        this.pageSizes.set(bookId, sizes);
    }

    public observedPageSize(bookId: string, page: number): number {
        const size = this.pageSizes.get(bookId)?.get(page);
        if (size) return size;
        return this.averagePageSizes.get(bookId) ?? 0;
    }

    public clearWarmPage(abortInFlight = true): void {
        const warm = this.warmPage;
        if (!warm) return;
        this.warmPage = undefined;
        if (warm.timeoutTimer !== undefined) clearTimeout(warm.timeoutTimer);
        if (warm.releaseTimer !== undefined) clearTimeout(warm.releaseTimer);
        if (abortInFlight) {
            try {
                warm.controller.abort();
            } catch {
                // Ignore abort errors on already-settled requests.
            }
        }
    }

    public clearWarmPageForBook(bookId: string): void {
        if (this.warmPage?.bookId === bookId) {
            this.clearWarmPage(true);
        }
    }

    public clearWarmPageIfDifferentBook(bookId: string): void {
        if (this.warmPage && this.warmPage.bookId !== bookId) {
            this.clearWarmPage(true);
        }
    }

    public rekeyWarmPage(oldBookId: string, canonicalBookId: string): void {
        if (this.warmPage && this.warmPage.bookId === oldBookId) {
            this.warmPage.bookId = canonicalBookId;
            this.warmPage.pathname = `/api/v1/books/${encodeURIComponent(canonicalBookId)}/pages/${this.warmPage.page}`;
        }
    }

    public handleLivePageWarmRelease(bookId: string, pageIndex: number): void {
        if (!this.warmPage) return;
        if (this.warmPage.bookId !== bookId) {
            this.clearWarmPage(true);
        } else if (this.warmPage.page !== pageIndex + 1) {
            this.scheduleWarmPageRelease(this.warmPage, 1500);
        }
    }

    public warmInitialPage(bookId: string, bookPath: string, page: number, user: Promise<string>): void {
        this.clearWarmPage(true);
        const pathname = `${bookPath}/pages/${page}`;
        const url = new URL(this.readerPageURL(pathname, bookId), this.locationOrigin());
        const userId = url.searchParams.get('u');
        const lowBandwidth = url.searchParams.get('low_bw');
        const deferredAccountPolicy =
            this.lowBandwidthPreferences === null && this.lowBandwidthSession.get(bookId) !== 'enabled';
        url.searchParams.set('updateProgress', 'false');
        const controller = new AbortController();
        const warm: WarmPageEntry = {
            bookId,
            page,
            pathname,
            userId,
            lowBandwidth,
            deferredAccountPolicy,
            revision: this.lowBandwidthRevision,
            controller,
            response: Promise.resolve(null),
        };
        warm.response = komgaResponse(url.pathname + url.search, { signal: controller.signal }, user)
            .then((res) => res.blob())
            .catch(() => {
                if (this.warmPage === warm) this.clearWarmPage(false);
                return null;
            })
            .finally(() => {
                if (warm.timeoutTimer !== undefined) {
                    clearTimeout(warm.timeoutTimer);
                    warm.timeoutTimer = undefined;
                }
            });
        this.warmPage = warm;
        warm.timeoutTimer = setTimeout(() => {
            if (this.warmPage === warm) this.clearWarmPage(true);
        }, 30_000);
        (warm.timeoutTimer as unknown as { unref?: () => void })?.unref?.();
    }

    private scheduleWarmPageRelease(warm: WarmPageEntry, delayMs = 2000): void {
        if (warm.releaseTimer !== undefined) return;
        void warm.response.finally(() => {
            if (this.warmPage !== warm || warm.releaseTimer !== undefined) return;
            warm.releaseTimer = setTimeout(() => {
                if (this.warmPage === warm) this.clearWarmPage(false);
            }, delayMs);
            (warm.releaseTimer as unknown as { unref?: () => void })?.unref?.();
        });
    }

    public getWarmedPage(src: string): Promise<Blob | null> | undefined {
        const warm = this.warmPage;
        if (!warm || this.ctx.isIdentityMismatch() || warm.revision !== this.lowBandwidthRevision) return undefined;
        const origin = this.locationOrigin();
        const url = new URL(src, origin);
        if (url.origin !== origin || url.pathname !== warm.pathname) return undefined;
        if (warm.userId !== null && url.searchParams.get('u') !== warm.userId) return undefined;
        const reqLowBw = url.searchParams.get('low_bw');
        if (warm.deferredAccountPolicy) {
            if (this.lowBandwidthSession.get(warm.bookId) === 'enabled') return undefined;
            const effectiveLowBw = this.lowBandwidthPreferences?.lowBandwidthEffective ? '1' : null;
            if (reqLowBw !== effectiveLowBw) return undefined;
        } else if (reqLowBw !== warm.lowBandwidth) {
            return undefined;
        }
        this.scheduleWarmPageRelease(warm, 2000);
        return warm.response;
    }
}
