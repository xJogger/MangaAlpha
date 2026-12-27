/*
 * Copyright (C) Contributors to the Suwayomi project
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// INVARIANT(§6.3, §6.6)

import type { ApolloLink } from '@apollo/client';
import {
    RawLocalStorage,
    ReaderProgressAndStorageSync,
    type KomgaBookProgressInput,
    type LocalPendingProgressRecord,
    type ProgressEntry,
    type ProgressWrite,
} from './ReaderProgressAndStorageSync.ts';
import {
    ReaderPageUrlPolicy,
    komgaFetch,
    type LowBandwidthPreferences,
    type ReaderPageURLOptions,
} from './ReaderPageUrlPolicy.ts';
import type { RemoteBookProgressSnapshot } from './ReaderProgressConflict.ts';
import {
    KomgaGraphqlShim,
    type ArchivePasswordPromptHandler,
    type ArchivePasswordPromptRequest,
    type ChapterEPUBError,
    type ChapterRecord,
    type EPUBLayout,
    type EPUBUnsupportedCode,
    type KomgaReadingDirection,
    type NextReadableChapterTarget,
    type ReadingDirectionHint,
    type SeriesAutoWebtoonPolicy,
} from './KomgaGraphqlShim.ts';

export {
    RawLocalStorage,
    type ArchivePasswordPromptRequest,
    type ChapterEPUBError,
    type EPUBLayout,
    type EPUBUnsupportedCode,
    type LowBandwidthPreferences,
    type NextReadableChapterTarget,
    type ReaderPageURLOptions,
    type ReadingDirectionHint,
    type SeriesAutoWebtoonPolicy,
};

export interface AutoWebtoonPageSample {
    pageIndex: number;
    naturalWidth: number;
    naturalHeight: number;
    totalPages: number;
}

export function shouldRecordAutoWebtoonSample(sample: AutoWebtoonPageSample): number | null {
    const { pageIndex, naturalWidth, naturalHeight, totalPages } = sample;
    if (pageIndex < 0 || pageIndex >= 5) return null;
    if (!Number.isFinite(naturalWidth) || !Number.isFinite(naturalHeight)) return null;
    if (naturalWidth < 200 || naturalHeight <= 0) return null;
    const ratio = naturalHeight / naturalWidth;
    if (ratio < 1) return null;
    if (pageIndex === 0 && totalPages >= 4 && ratio < 2.2) return null;
    return ratio;
}

export function isAutoWebtoonRatioTriggered(sampledRatios: ReadonlyMap<number, number>): boolean {
    let tallCount = 0;
    for (const ratio of sampledRatios.values()) {
        if (ratio >= 3.5) return true;
        if (ratio >= 2.5) {
            tallCount += 1;
            if (tallCount >= 2) return true;
        }
    }
    return false;
}

const READER_ENTRY_ORIGIN_KEY = 'fk115_reader_entry_origin_v1';
const WEB_READER_RETURN_KEY = 'fk115_web_reader_return_v1';

interface ReaderEntryOrigin {
    pathname: string;
    href: string;
    canGoBack: boolean;
}

function isReaderEntryPath(pathname: string): boolean {
    return (
        pathname !== '/reader' &&
        !pathname.startsWith('/reader/') &&
        pathname !== '/login' &&
        !pathname.startsWith('/login/') &&
        pathname !== '/setup' &&
        !pathname.startsWith('/setup/')
    );
}

class KomgaBridgeImpl {
    public settingsReturnPage: { pathname: string; chapterId: number; pageIndex: number } | undefined;

    private readonly progressSync: ReaderProgressAndStorageSync;

    private readonly pageUrlPolicy: ReaderPageUrlPolicy;

    private readonly graphqlShim: KomgaGraphqlShim;

    private entryOrigin: ReaderEntryOrigin | null = null;

    private exitInFlight = false;

    private pendingExit: {
        fallbackUrl: string;
        allowReplaceFallback: boolean;
        beforeunloadFired?: boolean;
        timer?: ReturnType<typeof setTimeout>;
    } | null = null;

    private returnHintWritten = false;

    private hashDepth = 0;

    constructor() {
        this.progressSync = new ReaderProgressAndStorageSync({
            canonicalizeBookId: (bookId) => this.graphqlShim.canonicalizeBookId(bookId),
            canonicalizeSeriesId: (seriesId) => this.graphqlShim.canonicalizeSeriesId(seriesId),
            getBookAliasesForCanonical: (canonicalBookId) =>
                this.graphqlShim.getBookAliasesForCanonical(canonicalBookId),
            findChapterByBookId: (bookId) => this.graphqlShim.findChapterByBookId(bookId),
            getChapterById: (chapterId) => this.graphqlShim.chaptersById.get(chapterId),
            getSeriesIdForManga: (mangaId) => this.graphqlShim.getSeriesIdForManga(mangaId),
            getMangaIdForSeries: (seriesId) => this.graphqlShim.getMangaIdForSeries(seriesId),
            getActiveContext: () => ({
                seriesId: this.graphqlShim.activeSeriesId,
                bookId: this.graphqlShim.activeBookId,
            }),
            onIdentityMismatch: () => this.pageUrlPolicy.clearWarmPage(true),
            onLivePageChanged: (chapterId, pageIndex) => this.graphqlShim.onLivePageChanged(chapterId, pageIndex),
        });

        this.pageUrlPolicy = new ReaderPageUrlPolicy({
            getCurrentUserId: () => this.progressSync.currentUserId,
            isIdentityMismatch: () => this.progressSync.identityMismatch,
            getActiveBookId: () => this.graphqlShim.activeBookId,
            ensureUserContext: () => this.progressSync.ensureUserContext(),
            userBoundHeaders: () => this.progressSync.userBoundHeaders(),
            readCoverVersion: (userId) => this.progressSync.readCoverVersion(userId),
        });

        this.graphqlShim = new KomgaGraphqlShim(this.progressSync, this.pageUrlPolicy);

        this.progressSync.cleanupLegacySeriesMapStorage();
        this.captureEntryOrigin();
        try {
            const depth = window.history?.state?.__fk115HashDepth;
            this.hashDepth = typeof depth === 'number' && Number.isSafeInteger(depth) && depth >= 0 ? depth : 0;
            this.tagHistoryDepth();
        } catch {
            // History state may be unavailable in restricted contexts.
        }
        this.pageUrlPolicy.initLowBandwidth();

        window.addEventListener('hashchange', () => this.onHashChange());
        window.addEventListener('popstate', () => this.onPopState());
        window.addEventListener('pagehide', () => {
            this.progressSync.isUnloading = true;
            this.pageUrlPolicy.clearWarmPage(true);
            if (this.pendingExit?.timer) clearTimeout(this.pendingExit.timer);
            if (!this.returnHintWritten) {
                this.writeReaderReturnHint(undefined, this.progressSync.hasUnconfirmedProgress());
            }
            this.progressSync.flushAllProgress(true, true);
        });
        window.addEventListener('beforeunload', () => {
            if (this.pendingExit) {
                this.pendingExit.beforeunloadFired = true;
                if (this.pendingExit.timer) clearTimeout(this.pendingExit.timer);
                // A synchronous confirm dialog blocks the event loop; once it is
                // dismissed, unlock shortly after unless the real unload starts.
                this.pendingExit.timer = setTimeout(() => {
                    if (!this.progressSync.isUnloading) {
                        this.pendingExit = null;
                        this.exitInFlight = false;
                    }
                }, 150);
            }
            this.progressSync.flushAllProgress(true, false);
        });
        window.addEventListener('pageshow', (e) => {
            this.progressSync.isUnloading = false;
            this.clearPendingExit();
            if (e.persisted) {
                void this.pageUrlPolicy.refreshLowBandwidth();
                void this.progressSync.refreshReaderMetadata();
            }
        });
        window.addEventListener('online', () => {
            void this.progressSync.refreshReaderMetadata().then(() => this.progressSync.flushAllProgress());
        });
        document.addEventListener('visibilitychange', () => {
            if (document.hidden) {
                this.progressSync.flushAllProgress();
            } else {
                void this.pageUrlPolicy.refreshLowBandwidth();
                void this.progressSync.refreshReaderMetadata();
            }
        });
    }

    // --- Callback properties ---

    public get onChapterListRefreshed() {
        return this.graphqlShim.onChapterListRefreshed;
    }

    public set onChapterListRefreshed(
        cb: ((mangaId: number, result: ReturnType<KomgaGraphqlShim['buildChaptersGql']>) => void) | undefined,
    ) {
        this.graphqlShim.onChapterListRefreshed = cb;
    }

    public get onReaderMetadataRefreshed() {
        return this.progressSync.onReaderMetadataRefreshed;
    }

    public set onReaderMetadataRefreshed(cb: ((globalKeys: string[], mangaIds: number[]) => void) | undefined) {
        this.progressSync.onReaderMetadataRefreshed = cb;
    }

    // --- State accessors for thin-facade compatibility ---

    public get currentUserId(): string | null {
        return this.progressSync.currentUserId;
    }

    public set currentUserId(uid: string | null) {
        this.progressSync.currentUserId = uid;
    }

    public get activeSeriesId(): string | null {
        return this.graphqlShim.activeSeriesId;
    }

    public set activeSeriesId(seriesId: string | null) {
        this.graphqlShim.activeSeriesId = seriesId;
    }

    public get activeBookId(): string | null {
        return this.graphqlShim.activeBookId;
    }

    public set activeBookId(bookId: string | null) {
        this.graphqlShim.activeBookId = bookId;
    }

    public get activeChapterId(): number | null {
        return this.graphqlShim.activeChapterId;
    }

    public set activeChapterId(chapterId: number | null) {
        this.graphqlShim.activeChapterId = chapterId;
    }

    public get chaptersById(): Map<number, ChapterRecord> {
        return this.graphqlShim.chaptersById;
    }

    public get progressWrites(): Map<string, ProgressWrite> {
        return this.progressSync.progressWrites;
    }

    public get bookServerBaselines(): Map<string, string> {
        return this.progressSync.bookServerBaselines;
    }

    public get localBookSnapshots() {
        return this.progressSync.localBookSnapshots;
    }

    public getLocalBookSnapshot(bookId: string) {
        return this.progressSync.getLocalBookSnapshot(bookId);
    }

    // --- Delegated page URL & low-bandwidth policy ---

    public subscribeLowBandwidth = (listener: () => void): (() => void) =>
        this.pageUrlPolicy.subscribeLowBandwidth(listener);

    public subscribeLowBandwidthInvalidation = (listener: () => void): (() => void) =>
        this.pageUrlPolicy.subscribeLowBandwidthInvalidation(listener);

    public getLowBandwidthPreferences = (): LowBandwidthPreferences | null =>
        this.pageUrlPolicy.getLowBandwidthPreferences();

    public isActiveBookTemporaryLowBandwidth = (): boolean =>
        this.pageUrlPolicy.isActiveBookTemporaryLowBandwidth();

    public saveLowBandwidth(value: boolean): Promise<void> {
        return this.pageUrlPolicy.saveLowBandwidth(value);
    }

    public allowLowBandwidthPrompt(bookId: string): boolean {
        return this.pageUrlPolicy.allowLowBandwidthPrompt(bookId);
    }

    public setLowBandwidthSession(bookId: string, enabled: boolean): void {
        this.pageUrlPolicy.setLowBandwidthSession(bookId, enabled);
    }

    public readerPageURL(src: string, bookId: string, options?: ReaderPageURLOptions): string {
        return this.pageUrlPolicy.readerPageURL(src, bookId, options);
    }

    public observedPageSize(bookId: string, page: number): number {
        return this.pageUrlPolicy.observedPageSize(bookId, page);
    }

    public getWarmedPage(src: string): Promise<Blob | null> | undefined {
        return this.pageUrlPolicy.getWarmedPage(src);
    }

    // --- Delegated progress & metadata sync ---

    public getLivePage(chapterId: number): number | undefined {
        return this.progressSync.getLivePage(chapterId);
    }

    public setLivePage(chapterId: number, pageIndex: number): void {
        this.progressSync.setLivePage(chapterId, pageIndex);
    }

    public recordViewportPage(chapterId: number, pageIndex: number, endReached: boolean): void {
        this.progressSync.recordViewportPage(chapterId, pageIndex, endReached);
    }

    public flushAllProgress(unloading = false, preferBeacon = false): void {
        this.progressSync.flushAllProgress(unloading, preferBeacon);
    }

    public flushAllProgressAndWait(timeoutMs = 400): Promise<boolean> {
        return this.progressSync.flushAllProgressAndWait(timeoutMs);
    }

    public getGlobalMetadata(key: string) {
        return this.progressSync.getGlobalMetadata(key);
    }

    public getGlobalMetadatas() {
        return this.progressSync.getGlobalMetadatas();
    }

    public getMangaMeta(mangaId: number) {
        return this.progressSync.getMangaMeta(mangaId);
    }

    public isAutoWebtoonDetected(mangaId: number): boolean {
        return this.progressSync.isAutoWebtoonDetected(mangaId);
    }

    public markAutoWebtoonDetected(mangaId: number): void {
        this.progressSync.markAutoWebtoonDetected(mangaId);
    }

    public refreshReaderMetadata(): Promise<void> {
        return this.progressSync.refreshReaderMetadata();
    }

    public reconcileLocalPendingProgressWithBook(
        book: KomgaBookProgressInput,
        resp?: Response,
    ): LocalPendingProgressRecord | null {
        return this.progressSync.reconcileLocalPendingProgressWithBook(book, resp);
    }

    public replayStoredProgress(): Promise<void> {
        return this.progressSync.replayStoredProgress();
    }

    public trySendProgressBeacon(bookId: string, entry: ProgressEntry): boolean {
        return this.progressSync.trySendProgressBeacon(bookId, entry);
    }

    public isIncognito(): boolean {
        return this.progressSync.incognito;
    }

    public getBookProgressTimestamp(bookId: string): string | number | null {
        return this.progressSync.getBookProgressTimestamp(bookId);
    }

    public syncProgressClock(
        remoteUpdatedAt: string,
        bookId?: string,
        snapshot?: { page?: number; completed?: boolean },
    ): void {
        this.progressSync.syncProgressClock(remoteUpdatedAt, bookId, snapshot);
    }

    public async probeRemoteBookProgress(
        bookId: string,
        signal?: AbortSignal,
    ): Promise<RemoteBookProgressSnapshot | null> {
        if (!bookId || this.progressSync.incognito || this.progressSync.identityMismatch) return null;
        const uid = await this.progressSync.ensureUserContext();
        if (!uid || this.progressSync.identityMismatch) return null;
        const canonicalBookId = this.graphqlShim.canonicalizeBookId(bookId);
        const dto = await komgaFetch<{
            readProgress?: {
                page?: number | null;
                completed?: boolean;
                readDate?: string | null;
                lastModified?: string | null;
            } | null;
        }>(
            `/api/v1/books/${encodeURIComponent(canonicalBookId)}`,
            { cache: 'no-store', headers: this.progressSync.userBoundHeaders(), signal },
            undefined,
            (resp) => this.progressSync.observeResponseClock(resp),
        );
        const rp = dto?.readProgress;
        if (!rp || !(Number(rp.page) > 0)) return null;
        const updatedAt = String(rp.lastModified || rp.readDate || '').trim();
        if (!updatedAt) return null;
        return {
            page: Math.floor(Number(rp.page)),
            completed: Boolean(rp.completed),
            updatedAt,
        };
    }

    // --- Delegated GraphQL / Komga REST shim ---

    public setPasswordPromptHandler(handler: ArchivePasswordPromptHandler | null): void {
        this.graphqlShim.setPasswordPromptHandler(handler);
    }

    public unlockBookArchive(bookId: string, password: string): Promise<void> {
        return this.graphqlShim.unlockBookArchive(bookId, password);
    }

    public getOrCreateMangaId(seriesId: string): number {
        return this.graphqlShim.getOrCreateMangaId(seriesId);
    }

    public resolveMemoryIds(seriesId: string, bookId: string): { mangaId: number; chapterSourceOrder: number } | null {
        return this.graphqlShim.resolveMemoryIds(seriesId, bookId);
    }

    public resolveCanonicalRoute(seriesId: string, bookId: string): { seriesId: string; bookId: string } | null {
        return this.graphqlShim.resolveCanonicalRoute(seriesId, bookId);
    }

    public resolveBookRoute(mangaId: number, chapterSourceOrder: number): { seriesId: string; bookId: string } | null {
        return this.graphqlShim.resolveBookRoute(mangaId, chapterSourceOrder);
    }

    public getSeriesIdForManga(mangaId: number): string | undefined {
        return this.graphqlShim.getSeriesIdForManga(mangaId);
    }

    public getBookIdForChapter(chapterId: number): string | undefined {
        return this.graphqlShim.getBookIdForChapter(chapterId);
    }

    public getActiveBookId(): string | null {
        return this.graphqlShim.activeBookId;
    }

    public getSeriesAutoWebtoonPolicy(mangaId: number): SeriesAutoWebtoonPolicy {
        return this.graphqlShim.getSeriesAutoWebtoonPolicy(mangaId);
    }

    public subscribeChapterDirection = (listener: () => void): (() => void) =>
        this.graphqlShim.subscribeChapterDirection(listener);

    public getChapterReadingDirectionHint(chapterId?: number): ReadingDirectionHint {
        return this.graphqlShim.getChapterReadingDirectionHint(chapterId);
    }

    public resolveEffectiveReadingDirection(mangaId: number, chapterId?: number): KomgaReadingDirection {
        return this.graphqlShim.resolveEffectiveReadingDirection(mangaId, chapterId);
    }

    public getChapterEPUBError(chapterId: number, rawError?: unknown): ChapterEPUBError | null {
        return this.graphqlShim.getChapterEPUBError(chapterId, rawError);
    }

    public findNextReadableChapter(chapterId: number): Promise<NextReadableChapterTarget | null> {
        return this.graphqlShim.findNextReadableChapter(chapterId);
    }

    public prepareEntry(
        seriesId: string,
        bookId: string,
        pageOneBased?: number,
        incognito = false,
    ): Promise<{ mangaId: number; sourceOrder: number; canonicalSeriesId: string; canonicalBookId: string }> {
        return this.graphqlShim.prepareEntry(seriesId, bookId, pageOneBased, incognito);
    }

    public executeOperation(operationName: string, variables: Record<string, any>): Promise<Record<string, any>> {
        return this.graphqlShim.executeOperation(operationName, variables);
    }

    public createApolloLink(): ApolloLink {
        return this.graphqlShim.createApolloLink();
    }

    // --- Entry origin, history traversal, and return-hint coordination ---

    private readStoredEntryOrigin(): ReaderEntryOrigin | null {
        try {
            const saved = JSON.parse(sessionStorage.getItem(READER_ENTRY_ORIGIN_KEY) ?? 'null') as
                | Partial<ReaderEntryOrigin>
                | null;
            if (
                saved &&
                typeof saved.pathname === 'string' &&
                saved.pathname.startsWith('/') &&
                isReaderEntryPath(saved.pathname)
            ) {
                return {
                    pathname: saved.pathname,
                    href: typeof saved.href === 'string' && saved.href.startsWith('/') ? saved.href : saved.pathname,
                    // Origins cached before canGoBack existed are treated as usable.
                    canGoBack: saved.canGoBack !== false,
                };
            }
        } catch {
            // Storage may be disabled or contain malformed data.
        }
        return null;
    }

    private persistEntryOrigin(entry: ReaderEntryOrigin): void {
        try {
            sessionStorage.setItem(READER_ENTRY_ORIGIN_KEY, JSON.stringify(entry));
        } catch {
            // Storage can be disabled; the in-memory origin still works for this document.
        }
    }

    private captureEntryOrigin(): void {
        const origin = window.location?.origin;
        const navType =
            typeof performance !== 'undefined' && typeof performance.getEntriesByType === 'function'
                ? (performance.getEntriesByType('navigation')[0] as { type?: string } | undefined)?.type
                : undefined;
        const restoring = navType === 'reload' || navType === 'back_forward';
        const stored = restoring ? this.readStoredEntryOrigin() : null;
        let entry: ReaderEntryOrigin | null = null;
        const referrer = typeof document !== 'undefined' ? document.referrer || '' : '';
        if (referrer) {
            try {
                const refUrl = new URL(referrer, origin);
                if (origin && refUrl.origin === origin && isReaderEntryPath(refUrl.pathname)) {
                    entry = {
                        pathname: refUrl.pathname,
                        href: refUrl.pathname + refUrl.search + refUrl.hash,
                        canGoBack: false,
                    };
                }
            } catch {
                // An unparsable referrer is treated as an external entry.
            }
        }
        if (entry) {
            entry.canGoBack =
                restoring && stored && this.matchesPathname(stored.pathname, entry.pathname)
                    ? stored.canGoBack
                    : (window.history?.length ?? 0) > 1;
            this.persistEntryOrigin(entry);
        } else if (restoring) {
            entry = stored;
            if (!entry) {
                try {
                    sessionStorage.removeItem(READER_ENTRY_ORIGIN_KEY);
                } catch {
                    // Nothing to clear when storage is unavailable.
                }
            }
        } else {
            try {
                sessionStorage.removeItem(READER_ENTRY_ORIGIN_KEY);
            } catch {
                // Nothing to clear when storage is unavailable.
            }
        }
        this.entryOrigin = entry;
    }

    public getEntryOrigin(): ReaderEntryOrigin | null {
        return this.entryOrigin;
    }

    private readerHistoryDepth(): number {
        const idx = window.history?.state?.idx;
        return typeof idx === 'number' && Number.isSafeInteger(idx) && idx >= 0 ? idx : 0;
    }

    private tagHistoryDepth(): void {
        try {
            const history = window.history;
            if (!history || typeof history.replaceState !== 'function') return;
            const state = history.state;
            const base = state && typeof state === 'object' && !Array.isArray(state) ? state : {};
            history.replaceState({ ...base, __fk115HashDepth: this.hashDepth }, '');
        } catch {
            // Depth tagging is only a fallback for browsers without the Navigation API.
        }
    }

    private syncHashDepthFromHistory(): void {
        const state = window.history?.state;
        const depth = state?.__fk115HashDepth;
        if (typeof depth === 'number' && Number.isSafeInteger(depth) && depth >= 0) {
            this.hashDepth = depth;
        } else if (state && typeof state.idx === 'number' && !window.location?.hash) {
            this.hashDepth = 0;
        }
    }

    private onHashChange(): void {
        this.syncHashDepthFromHistory();
        const marked = this.hashDepth;
        const state = window.history?.state;
        if (
            state &&
            typeof state.idx === 'number' &&
            !window.location?.hash &&
            typeof state.__fk115HashDepth !== 'number'
        ) {
            this.hashDepth = 0;
            this.tagHistoryDepth();
            return;
        }
        if (!state || typeof state.__fk115HashDepth !== 'number') {
            this.hashDepth = marked + 1;
            this.tagHistoryDepth();
        }
    }

    private stepsToEntryOrigin(): number {
        return this.readerHistoryDepth() + 1 + this.hashDepth;
    }

    private canGoBackToEntryOrigin(stepsBack: number): boolean {
        return (
            Boolean(this.entryOrigin) &&
            this.entryOrigin!.canGoBack !== false &&
            typeof window.history?.go === 'function' &&
            (window.history?.length ?? 0) > stepsBack
        );
    }

    private navigationIndex(): number | null {
        const navigation = (
            window as unknown as {
                navigation?: { currentEntry?: { index?: number } };
            }
        ).navigation;
        const index = navigation?.currentEntry?.index;
        return typeof index === 'number' && Number.isSafeInteger(index) && index >= 0 ? index : null;
    }

    private findEntryBackTarget(): { stepsBack: number; pathname: string } | null {
        if (!this.entryOrigin) return null;
        const navigation = (
            window as unknown as {
                navigation?: {
                    entries?: () => Array<{ url?: string | null } | null | undefined>;
                };
            }
        ).navigation;
        const index = this.navigationIndex();
        if (index === null || !navigation || typeof navigation.entries !== 'function') return null;
        let entries: Array<{ url?: string | null } | null | undefined>;
        try {
            entries = navigation.entries();
        } catch {
            return null;
        }
        const origin = window.location?.origin;
        for (let i = index - 1; i >= 0; i -= 1) {
            const candidate = entries[i];
            if (!candidate || candidate.url == null) return null;
            let url: URL;
            try {
                url = new URL(candidate.url, origin);
            } catch {
                return null;
            }
            if (origin && url.origin !== origin) return null;
            const pathname = url.pathname;
            if (pathname === '/reader' || pathname.startsWith('/reader/')) continue;
            if (!isReaderEntryPath(pathname)) return null;
            return { stepsBack: index - i, pathname };
        }
        return null;
    }

    private resolveBackTarget(): { stepsBack: number; pathname: string; viaNavigation: boolean } | null {
        if (this.navigationIndex() !== null) {
            const target = this.findEntryBackTarget();
            return target ? { ...target, viaNavigation: true } : null;
        }
        if (!this.entryOrigin) return null;
        return { stepsBack: this.stepsToEntryOrigin(), pathname: this.entryOrigin.pathname, viaNavigation: false };
    }

    private matchesPathname(a: string, b: string): boolean {
        const normalize = (value: string): string => {
            let decoded = value;
            try {
                decoded = decodeURI(value);
            } catch {
                decoded = value;
            }
            if (decoded.length > 1) decoded = decoded.replace(/\/+$/, '');
            return decoded || '/';
        };
        return normalize(a) === normalize(b);
    }

    public writeReaderReturnHint(fallbackSeriesId?: string, syncPending = false): void {
        const uid = this.progressSync.currentUserId;
        if (!uid || this.progressSync.identityMismatch) return;
        if (this.progressSync.incognito) {
            try {
                sessionStorage.removeItem(WEB_READER_RETURN_KEY);
            } catch {
                // Nothing to clear when storage is unavailable.
            }
            return;
        }
        const seriesId = fallbackSeriesId || this.graphqlShim.activeSeriesId || '';
        const bookId = this.graphqlShim.activeBookId || '';
        const activeId = this.graphqlShim.activeChapterId;
        const chapter = activeId !== null ? this.graphqlShim.chaptersById.get(activeId) : undefined;
        const hint: {
            userId: string;
            seriesId: string;
            bookId: string;
            ts: number;
            entryPathname: string;
            syncPending: boolean;
            progress?: { bookId: string; page: number; total: number; completed: boolean }[];
        } = {
            userId: uid,
            seriesId,
            bookId,
            ts: Date.now(),
            entryPathname: this.entryOrigin?.pathname || '',
            syncPending: Boolean(syncPending),
        };
        if (chapter && chapter.pageCount > 0) {
            hint.progress = [
                {
                    bookId: chapter.bookId,
                    page: chapter.lastPageRead + 1,
                    total: chapter.pageCount,
                    completed: chapter.isRead,
                },
            ];
        }
        try {
            sessionStorage.setItem(WEB_READER_RETURN_KEY, JSON.stringify(hint));
        } catch {
            // Returning without the hint still refreshes the shelf on its own.
        }
        this.returnHintWritten = true;
    }

    private startExitWatchdog(delayMs = 700): void {
        const pending = this.pendingExit;
        if (!pending) return;
        if (pending.timer) clearTimeout(pending.timer);
        pending.timer = setTimeout(() => this.onExitWatchdog(), delayMs);
    }

    private onExitWatchdog(): void {
        const pending = this.pendingExit;
        if (!pending || this.progressSync.isUnloading) return;
        const beforeunloadFired = pending.beforeunloadFired === true;
        const { fallbackUrl, allowReplaceFallback } = pending;
        this.pendingExit = null;
        this.exitInFlight = false;
        if (!beforeunloadFired && allowReplaceFallback) {
            this.replaceFallback(fallbackUrl);
        }
    }

    private replaceFallback(url: string): void {
        this.exitInFlight = true;
        try {
            window.location.replace(url);
        } catch {
            this.exitInFlight = false;
            return;
        }
        this.pendingExit = { fallbackUrl: url, allowReplaceFallback: false };
        this.startExitWatchdog(300);
    }

    private clearPendingExit(): void {
        if (this.pendingExit?.timer) clearTimeout(this.pendingExit.timer);
        this.pendingExit = null;
        this.exitInFlight = false;
        this.returnHintWritten = false;
    }

    private onPopState(): void {
        this.syncHashDepthFromHistory();
        const pending = this.pendingExit;
        if (!pending) return;
        const pathname = window.location?.pathname || '';
        if (pathname !== '/reader' && !pathname.startsWith('/reader/')) return;
        if (pending.timer) clearTimeout(pending.timer);
        this.pendingExit = null;
        this.exitInFlight = false;
        this.replaceFallback(pending.fallbackUrl);
    }

    private navigateExit(fallbackUrl: string, matchPathname?: string): void {
        const resolved = this.resolveBackTarget();
        let useHistory = false;
        if (resolved) {
            useHistory = resolved.viaNavigation || this.canGoBackToEntryOrigin(resolved.stepsBack);
            if (matchPathname !== undefined && !this.matchesPathname(resolved.pathname, matchPathname)) {
                useHistory = false;
            }
        }
        if (resolved && useHistory) {
            this.pendingExit = { fallbackUrl, allowReplaceFallback: true };
            this.startExitWatchdog();
            try {
                window.history.go(-resolved.stepsBack);
                return;
            } catch {
                if (this.pendingExit?.timer) clearTimeout(this.pendingExit.timer);
                this.pendingExit = null;
            }
        }
        this.replaceFallback(fallbackUrl);
    }

    public async exitToPrevious(fallbackSeriesId?: string): Promise<void> {
        if (this.exitInFlight) return;
        this.exitInFlight = true;
        const sid = fallbackSeriesId || this.graphqlShim.activeSeriesId || undefined;
        const timedOut = await this.progressSync.flushAllProgressAndWait(400);
        this.writeReaderReturnHint(sid, timedOut);
        this.navigateExit(sid ? `/series/${encodeURIComponent(sid)}` : '/');
    }

    public async exitToSeries(seriesId?: string): Promise<void> {
        if (this.exitInFlight) return;
        this.exitInFlight = true;
        const sid = seriesId || this.graphqlShim.activeSeriesId || undefined;
        const target = sid ? `/series/${encodeURIComponent(sid)}` : '/';
        const timedOut = await this.progressSync.flushAllProgressAndWait(400);
        this.writeReaderReturnHint(sid, timedOut);
        this.navigateExit(target, target);
    }

    public exitFromStandaloneSettings(fallbackPath: string): void {
        if (this.exitInFlight) return;
        this.exitInFlight = true;
        const target = fallbackPath || '/';
        this.navigateExit(target, target);
    }
}

export const KomgaHostBridge = new KomgaBridgeImpl();
