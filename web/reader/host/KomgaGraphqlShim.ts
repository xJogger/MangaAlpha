/*
 * Copyright (C) Contributors to the Suwayomi project
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import { ApolloLink } from '@apollo/client';
import { from } from 'rxjs';
import {
    GLOBAL_META_SETTING_KEY,
    SERIES_META_SETTING_PREFIX,
    deleteMetaEntries,
    filterSeriesMeta,
    type MetaChanges,
    type PendingMeta,
    type ReaderProgressAndStorageSync,
} from './ReaderProgressAndStorageSync.ts';
import {
    komgaFetch,
    komgaResponse,
    translateBridgeMessage,
    type KomgaAPIError,
    type ReaderPageUrlPolicy,
} from './ReaderPageUrlPolicy.ts';
import {
    WEBUI_SYSTEM_DEFAULT_META,
    areOverrideValuesEqual,
    buildWebUISystemDefaultMeta,
    pruneSeriesOverridesAgainstDefaults,
} from './ReaderSeriesOverrideStore.ts';
import { isLongStripSeriesGenres } from './patches/MangaConstantsPatch.ts';

export type KomgaReadingDirection = 'LEFT_TO_RIGHT' | 'RIGHT_TO_LEFT' | 'VERTICAL' | 'WEBTOON' | '';
export type ReadingDirectionHint = 'rtl' | 'ltr' | '';
export type EPUBLayout = '' | 'unknown' | 'comic' | 'reflow' | 'drm';
export type EPUBUnsupportedCode = 'EPUB_REFLOW_UNSUPPORTED' | 'EPUB_DRM_UNSUPPORTED' | 'INVALID_EPUB';

export interface ChapterEPUBError {
    code: EPUBUnsupportedCode;
    bookId: string;
    seriesId: string;
    bookName: string;
    message: string;
    fileDownloadUrl: string;
}

export interface NextReadableChapterTarget {
    chapterId: number;
    mangaId: number;
    sourceOrder: number;
    bookId: string;
    name: string;
}

export interface SeriesAutoWebtoonPolicy {
    readingDirection: KomgaReadingDirection;
    forceWebtoon: boolean;
    suppressAutoWebtoon: boolean;
}

export interface ArchivePasswordPromptRequest {
    bookId: string;
    bookName: string;
    seriesId: string;
    seriesTitle: string;
    invalid: boolean;
}

export type ArchivePasswordPromptHandler = (req: ArchivePasswordPromptRequest) => Promise<boolean>;

export interface KomgaSeriesDTO {
    id: string;
    name: string;
    booksCount: number;
    booksUnreadCount?: number;
    metadata?: {
        title?: string;
        summary?: string;
        status?: string;
        readingDirection?: KomgaReadingDirection;
        readingDirectionLock?: boolean;
        genres?: string[];
        tags?: string[];
        publisher?: string;
    };
    booksMetadata?: {
        authors?: { name: string; role: string }[];
    };
}

export interface KomgaBookDTO {
    id: string;
    seriesId: string;
    seriesTitle?: string;
    name: string;
    number: number;
    readerSourceOrder?: number;
    fileLastModified?: string;
    sizeBytes?: number;
    media?: { pagesCount?: number };
    metadata?: { title?: string; numberSort?: number };
    readProgress?: {
        page?: number | null;
        completed?: boolean;
        readDate?: string | null;
        lastModified?: string | null;
    } | null;
    epubLayout?: string;
    epubModeOverride?: string;
    readingDirectionHint?: string;
    fileDownloadUrl?: string;
}

export interface ChapterRecord {
    chapterId: number;
    mangaId: number;
    seriesId: string;
    bookId: string;
    sourceOrder: number;
    chapterNumber: number;
    name: string;
    uploadDate: string;
    pageCount: number;
    sizeBytes: number;
    isRead: boolean;
    lastPageRead: number;
    isBookmarked: boolean;
    epubLayout: EPUBLayout;
    readingDirectionHint: ReadingDirectionHint;
    fileDownloadUrl: string;
}

export type KomgaPage = { number: number; sizeBytes?: number };
export interface BookPagesResult {
    pages: KomgaPage[];
    readingDirectionHint: ReadingDirectionHint;
}
export interface SeriesBundle {
    mangaId: number;
    seriesId: string;
    series: KomgaSeriesDTO;
    chaptersDesc: ChapterRecord[];
}

export function normalizeReadingDirectionHint(raw: unknown): ReadingDirectionHint {
    const value = String(raw ?? '').trim().toLowerCase();
    if (value === 'rtl' || value === 'right_to_left') return 'rtl';
    if (value === 'ltr' || value === 'left_to_right') return 'ltr';
    return '';
}

export function normalizeEPUBLayout(raw: unknown): EPUBLayout {
    const value = String(raw ?? '').trim().toLowerCase();
    if (value === 'unknown' || value === 'comic' || value === 'reflow' || value === 'drm') return value;
    return '';
}

export function isEPUBUnsupportedCode(code: unknown): code is EPUBUnsupportedCode {
    return code === 'EPUB_REFLOW_UNSUPPORTED' || code === 'EPUB_DRM_UNSUPPORTED' || code === 'INVALID_EPUB';
}

const STATIC_SERVER_SETTINGS = {
    __typename: 'SettingsType',
    ip: '127.0.0.1', port: 25600,
    socksProxyEnabled: false, socksProxyVersion: 5, socksProxyHost: '', socksProxyPort: '', socksProxyUsername: '', socksProxyPassword: '',
    webUIFlavor: 'WebUI', initialOpenInBrowserEnabled: false, webUIInterface: 'BROWSER', electronPath: '', webUIChannel: 'STABLE', webUIUpdateCheckInterval: 0,
    downloadAsCbz: false, downloadsPath: '', autoDownloadNewChapters: false, excludeEntryWithUnreadChapters: false,
    autoDownloadNewChaptersLimit: 0, autoDownloadIgnoreReUploads: false, downloadConversions: [], serveConversions: [], maxSourcesInParallel: 1,
    excludeUnreadChapters: false, excludeNotStarted: false, excludeCompleted: false, globalUpdateInterval: 0, updateMangas: false,
    authMode: 'NONE', authPassword: '', authUsername: '', jwtAudience: '', jwtTokenExpiry: '0', jwtRefreshExpiry: '0',
    debugLogsEnabled: false, systemTrayEnabled: false, maxLogFileSize: '', maxLogFiles: 0, maxLogFolderSize: '',
    backupPath: '', backupTime: '', backupInterval: 0, backupTTL: 0,
    autoBackupIncludeCategories: false, autoBackupIncludeChapters: false, autoBackupIncludeClientData: false,
    autoBackupIncludeHistory: false, autoBackupIncludeManga: false, autoBackupIncludeServerSettings: false, autoBackupIncludeTracking: false,
    localSourcePath: '', flareSolverrEnabled: false, flareSolverrUrl: '', flareSolverrTimeout: 0,
    flareSolverrSessionName: '', flareSolverrSessionTtl: 0, flareSolverrAsResponseFallback: false,
    opdsUseBinaryFileSizes: false, opdsItemsPerPage: 50, opdsEnablePageReadProgress: true, opdsMarkAsReadOnDownload: false,
    opdsShowOnlyUnreadChapters: false, opdsShowOnlyDownloadedChapters: false, opdsChapterSortOrder: 'ASC',
    opdsCbzMimetype: 'ONE', opdsSkipChapterMetadataFeed: false,
    koreaderSyncChecksumMethod: 'BINARY', koreaderSyncStrategyBackward: 'DISABLED',
    koreaderSyncStrategyForward: 'DISABLED', koreaderSyncPercentageTolerance: 0,
    databaseType: 'H2', databaseUrl: '', databaseUsername: '', databasePassword: '', databaseSchema: '',
    useHikariConnectionPool: false, hikariMaxPoolSize: 0, kcefEnabled: false,
    syncDataCategories: false, syncDataChapters: false, syncDataHistory: false, syncDataManga: false,
    syncDataTracking: false, syncInterval: 0, syncYomiApiKey: '', syncYomiEnabled: false, syncYomiHost: '',
};

export class KomgaGraphqlShim {
    public activeSeriesId: string | null = null;
    public activeBookId: string | null = null;
    public activeChapterId: number | null = null;
    public chaptersById = new Map<number, ChapterRecord>();
    public onChapterListRefreshed?: (
        mangaId: number,
        result: ReturnType<KomgaGraphqlShim['buildChaptersGql']>,
    ) => void;

    private seriesToMangaId = new Map<string, number>();
    private mangaIdToSeries = new Map<number, string>();
    private nextMangaId = 1;
    private nextChapterId = 1;
    private bundles = new Map<number, SeriesBundle>();
    private bookKeyToChapterId = new Map<string, number>();
    private chaptersByMangaOrder = new Map<number, Map<number, ChapterRecord>>();
    private seriesIdAliases = new Map<string, string>();
    private bookIdAliases = new Map<string, string>();
    private entryPages = new Map<string, Promise<BookPagesResult>>();
    private encryptedBooks = new Set<string>();
    private bookReadingDirectionHints = new Map<string, ReadingDirectionHint>();
    private chapterDirectionListeners = new Set<() => void>();
    private chapterEPUBErrors = new Map<number, ChapterEPUBError>();
    private unsupportedEPUBBooks = new Map<string, EPUBUnsupportedCode>();
    private fullListLoads = new Map<number, Promise<SeriesBundle | undefined>>();
    private passwordPromptHandler: ArchivePasswordPromptHandler | null = null;
    private inFlightBookPrompts = new Map<string, Promise<boolean>>();
    private passwordPromptQueue: Promise<void> = Promise.resolve();
    private readonly progressSync: ReaderProgressAndStorageSync;
    private readonly pageUrlPolicy: ReaderPageUrlPolicy;

    constructor(progressSync: ReaderProgressAndStorageSync, pageUrlPolicy: ReaderPageUrlPolicy) {
        this.progressSync = progressSync;
        this.pageUrlPolicy = pageUrlPolicy;
    }

    public setPasswordPromptHandler(handler: ArchivePasswordPromptHandler | null): void {
        this.passwordPromptHandler = handler;
    }

    private requestArchivePasswordUnlock(req: ArchivePasswordPromptRequest): Promise<boolean> {
        const existing = this.inFlightBookPrompts.get(req.bookId);
        if (existing) return existing;
        const task = new Promise<boolean>((resolve) => {
            this.passwordPromptQueue = this.passwordPromptQueue.then(async () => {
                const handler = this.passwordPromptHandler;
                if (!handler) {
                    resolve(false);
                    return;
                }
                try {
                    resolve(await handler(req));
                } catch {
                    resolve(false);
                }
            });
        }).finally(() => {
            if (this.inFlightBookPrompts.get(req.bookId) === task) this.inFlightBookPrompts.delete(req.bookId);
        });
        this.inFlightBookPrompts.set(req.bookId, task);
        return task;
    }

    public async unlockBookArchive(bookId: string, password: string): Promise<void> {
        await komgaFetch<{ ok: boolean; pageCount: number }>(
            `/admin/api/books/${encodeURIComponent(bookId)}/unlock`,
            {
                method: 'POST',
                headers: this.progressSync.userBoundHeaders(),
                body: JSON.stringify({ password }),
            },
        );
    }

    // Transient in-memory seriesId <-> mangaId map only; never persists to localStorage.
    public getOrCreateMangaId(seriesId: string): number {
        const existing = this.seriesToMangaId.get(seriesId);
        if (existing !== undefined) return existing;
        const assigned = this.nextMangaId++;
        this.seriesToMangaId.set(seriesId, assigned);
        this.mangaIdToSeries.set(assigned, seriesId);
        return assigned;
    }

    public getMangaIdForSeries(seriesId: string): number | undefined {
        return this.seriesToMangaId.get(seriesId);
    }

    public canonicalizeSeriesId(seriesId: string): string {
        return this.seriesIdAliases.get(seriesId) ?? seriesId;
    }

    public canonicalizeBookId(bookId: string): string {
        return this.bookIdAliases.get(bookId) ?? bookId;
    }

    public getBookAliasesForCanonical(canonicalBookId: string): string[] {
        const aliases: string[] = [];
        for (const [alias, target] of this.bookIdAliases.entries()) {
            if (target === canonicalBookId) aliases.push(alias);
        }
        return aliases;
    }

    public findChapterByBookId(bookId: string): ChapterRecord | undefined {
        for (const rec of this.chaptersById.values()) {
            if (rec.bookId === bookId) return rec;
        }
        return undefined;
    }

    public resolveMemoryIds(seriesId: string, bookId: string): { mangaId: number; chapterSourceOrder: number } | null {
        if (!seriesId || !bookId) return null;
        const chapterId = this.bookKeyToChapterId.get(
            `${this.canonicalizeSeriesId(seriesId)}::${this.canonicalizeBookId(bookId)}`,
        );
        if (chapterId === undefined) return null;
        const chapter = this.chaptersById.get(chapterId);
        return chapter ? { mangaId: chapter.mangaId, chapterSourceOrder: chapter.sourceOrder } : null;
    }

    public resolveCanonicalRoute(seriesId: string, bookId: string): { seriesId: string; bookId: string } | null {
        if (!seriesId || !bookId) return null;
        const chapterId = this.bookKeyToChapterId.get(
            `${this.canonicalizeSeriesId(seriesId)}::${this.canonicalizeBookId(bookId)}`,
        );
        if (chapterId === undefined) return null;
        const chapter = this.chaptersById.get(chapterId);
        if (!chapter) return null;
        const bundle = this.bundles.get(chapter.mangaId);
        if (!bundle || !bundle.chaptersDesc.some((c) => c.bookId === chapter.bookId)) return null;
        return { seriesId: chapter.seriesId, bookId: chapter.bookId };
    }

    public resolveBookRoute(mangaId: number, chapterSourceOrder: number): { seriesId: string; bookId: string } | null {
        if (!Number.isSafeInteger(mangaId) || !Number.isSafeInteger(chapterSourceOrder)) return null;
        const chapter = this.chaptersByMangaOrder.get(mangaId)?.get(chapterSourceOrder);
        return chapter ? { seriesId: chapter.seriesId, bookId: chapter.bookId } : null;
    }

    public getSeriesIdForManga(mangaId: number): string | undefined {
        return this.mangaIdToSeries.get(mangaId);
    }

    public getBookIdForChapter(chapterId: number): string | undefined {
        return this.chaptersById.get(chapterId)?.bookId;
    }

    public getSeriesAutoWebtoonPolicy(mangaId: number): SeriesAutoWebtoonPolicy {
        const series = this.bundles.get(mangaId)?.series;
        const raw = String(series?.metadata?.readingDirection ?? '').trim().toUpperCase();
        const dir =
            raw === 'RIGHT_TO_LEFT' || raw === 'LEFT_TO_RIGHT' || raw === 'VERTICAL' || raw === 'WEBTOON' ? raw : '';
        return {
            readingDirection: dir,
            forceWebtoon: dir === 'WEBTOON',
            suppressAutoWebtoon: dir === 'RIGHT_TO_LEFT' || dir === 'LEFT_TO_RIGHT' || dir === 'VERTICAL',
        };
    }

    public subscribeChapterDirection = (listener: () => void): (() => void) => {
        this.chapterDirectionListeners.add(listener);
        return () => {
            this.chapterDirectionListeners.delete(listener);
        };
    };

    private notifyChapterDirectionListeners(): void {
        this.chapterDirectionListeners.forEach((listener) => listener());
    }

    private recordBookReadingDirectionHint(bookId: string, rawHint: unknown): void {
        const hint = normalizeReadingDirectionHint(rawHint);
        if (!bookId || !hint) return;
        let changed = this.bookReadingDirectionHints.get(bookId) !== hint;
        this.bookReadingDirectionHints.set(bookId, hint);
        for (const chap of this.chaptersById.values()) {
            if (chap.bookId === bookId && chap.readingDirectionHint !== hint) {
                chap.readingDirectionHint = hint;
                changed = true;
            }
        }
        if (changed) this.notifyChapterDirectionListeners();
    }

    public getChapterReadingDirectionHint(chapterId?: number): ReadingDirectionHint {
        const targetId = chapterId ?? this.activeChapterId ?? undefined;
        if (targetId === undefined) return '';
        const chap = this.chaptersById.get(targetId);
        if (!chap) return '';
        return chap.readingDirectionHint || this.bookReadingDirectionHints.get(chap.bookId) || '';
    }

    public resolveEffectiveReadingDirection(mangaId: number, chapterId?: number): KomgaReadingDirection {
        const meta = this.bundles.get(mangaId)?.series?.metadata;
        const rawSeriesDir = String(meta?.readingDirection ?? '').trim().toUpperCase();
        const seriesDir: KomgaReadingDirection =
            rawSeriesDir === 'RIGHT_TO_LEFT' ||
            rawSeriesDir === 'LEFT_TO_RIGHT' ||
            rawSeriesDir === 'VERTICAL' ||
            rawSeriesDir === 'WEBTOON'
                ? rawSeriesDir
                : '';
        if (meta?.readingDirectionLock && (seriesDir === 'LEFT_TO_RIGHT' || seriesDir === 'RIGHT_TO_LEFT')) {
            return seriesDir;
        }
        const targetChapId = chapterId ?? this.activeChapterId ?? undefined;
        const targetChap = targetChapId !== undefined ? this.chaptersById.get(targetChapId) : undefined;
        const hint = targetChap && targetChap.mangaId === mangaId ? this.getChapterReadingDirectionHint(targetChapId) : '';
        if (hint === 'rtl') return 'RIGHT_TO_LEFT';
        if (hint === 'ltr') return 'LEFT_TO_RIGHT';
        return seriesDir;
    }

    public getChapterEPUBError(chapterId: number, rawError?: unknown): ChapterEPUBError | null {
        const stored = this.chapterEPUBErrors.get(chapterId);
        if (stored) return stored;
        const candidates = [
            rawError,
            (rawError as { networkError?: unknown } | undefined)?.networkError,
            (rawError as { cause?: unknown } | undefined)?.cause,
        ];
        for (const candidate of candidates) {
            const apiErr = candidate as KomgaAPIError | undefined;
            if (apiErr && isEPUBUnsupportedCode(apiErr.code)) {
                const chap = this.chaptersById.get(chapterId);
                const bookId = chap?.bookId || this.activeBookId || '';
                const fileDownloadUrl =
                    apiErr.fileDownloadUrl ||
                    chap?.fileDownloadUrl ||
                    (bookId ? `/api/v1/books/${encodeURIComponent(bookId)}/file` : '');
                return {
                    code: apiErr.code,
                    bookId,
                    seriesId: chap?.seriesId || this.activeSeriesId || '',
                    bookName: chap?.name || '',
                    message: apiErr.message || '',
                    fileDownloadUrl,
                };
            }
        }
        return null;
    }

    private isKnownUnsupportedChapter(chap: ChapterRecord): boolean {
        return (
            chap.epubLayout === 'reflow' ||
            chap.epubLayout === 'drm' ||
            this.chapterEPUBErrors.has(chap.chapterId) ||
            this.unsupportedEPUBBooks.has(chap.bookId)
        );
    }

    public async findNextReadableChapter(chapterId: number): Promise<NextReadableChapterTarget | null> {
        const chap = this.chaptersById.get(chapterId);
        if (!chap) return null;
        const toTarget = (c: ChapterRecord): NextReadableChapterTarget => ({
            chapterId: c.chapterId,
            mangaId: c.mangaId,
            sourceOrder: c.sourceOrder,
            bookId: c.bookId,
            name: c.name,
        });
        const pickFromBundle = (bundle: SeriesBundle | undefined): ChapterRecord | undefined => {
            if (!bundle) return undefined;
            return bundle.chaptersDesc
                .filter((c) => c.sourceOrder > chap.sourceOrder)
                .sort((a, b) => a.sourceOrder - b.sourceOrder)
                .find((c) => !this.isKnownUnsupportedChapter(c));
        };

        let bundle = this.bundles.get(chap.mangaId);
        const localCandidate = pickFromBundle(bundle);
        if (localCandidate) return toTarget(localCandidate);

        let cursorBookId = chap.bookId;
        const visited = new Set<string>([cursorBookId]);
        let nextBook: KomgaBookDTO | undefined;
        for (let hop = 0; hop < 20; hop += 1) {
            let candidate: KomgaBookDTO | undefined;
            try {
                candidate = await komgaFetch<KomgaBookDTO>(
                    `/api/v1/books/${encodeURIComponent(cursorBookId)}/next`,
                    { headers: this.progressSync.userBoundHeaders() },
                );
            } catch {
                break;
            }
            if (!candidate || !candidate.id || visited.has(candidate.id)) break;
            visited.add(candidate.id);
            const layout = normalizeEPUBLayout(candidate.epubLayout);
            if (layout === 'reflow' || layout === 'drm' || this.unsupportedEPUBBooks.has(candidate.id)) {
                cursorBookId = candidate.id;
                continue;
            }
            nextBook = candidate;
            break;
        }
        if (!nextBook) return null;

        bundle = await this.ensureFullChapterList(chap.mangaId);
        const matched = bundle?.chaptersDesc.find((c) => c.bookId === nextBook!.id);
        if (matched) return toTarget(matched);
        const fallback = pickFromBundle(bundle);
        if (fallback) return toTarget(fallback);

        if (bundle) {
            const maxOrder = bundle.chaptersDesc.reduce((max, c) => Math.max(max, c.sourceOrder), chap.sourceOrder);
            const synthesized = this.buildSeriesBundle(bundle.series, [nextBook], maxOrder + 1, bundle);
            const mergedDesc = [...synthesized.chaptersDesc, ...bundle.chaptersDesc].sort(
                (a, b) => b.sourceOrder - a.sourceOrder,
            );
            const merged: SeriesBundle = { ...bundle, chaptersDesc: mergedDesc };
            const orderMap = new Map<number, ChapterRecord>();
            for (const rec of mergedDesc) orderMap.set(rec.sourceOrder, rec);
            this.chaptersByMangaOrder.set(bundle.mangaId, orderMap);
            this.bundles.set(bundle.mangaId, merged);
            this.onChapterListRefreshed?.(merged.mangaId, this.buildChaptersGql(merged));
            const added = merged.chaptersDesc.find((c) => c.bookId === nextBook!.id);
            if (added) return toTarget(added);
        }
        return null;
    }

    public onLivePageChanged(chapterId: number, pageIndex: number): void {
        const chapter = this.chaptersById.get(chapterId);
        if (!chapter) return;
        const bookChanged = this.activeBookId !== chapter.bookId;
        this.activeSeriesId = chapter.seriesId;
        this.activeBookId = chapter.bookId;
        this.activeChapterId = chapter.chapterId;
        this.pageUrlPolicy.handleLivePageWarmRelease(chapter.bookId, pageIndex);
        if (bookChanged && this.pageUrlPolicy.hasSessionOverrides()) {
            this.pageUrlPolicy.notifyLowBandwidthListeners();
        }
    }

    private async fetchBookPages(
        bookId: string,
        init?: RequestInit,
        expectedUser?: Promise<string>,
    ): Promise<BookPagesResult> {
        const resp = await komgaResponse(`/api/v1/books/${encodeURIComponent(bookId)}/pages`, init, expectedUser);
        const readingDirectionHint = normalizeReadingDirectionHint(resp.headers.get('X-FK115-Reading-Direction'));
        const pages = (await resp.json()) as KomgaPage[];
        this.unsupportedEPUBBooks.delete(bookId);
        if (readingDirectionHint) this.recordBookReadingDirectionHint(bookId, readingDirectionHint);
        return { pages, readingDirectionHint };
    }

    public async prepareEntry(
        seriesId: string,
        bookId: string,
        pageOneBased?: number,
        incognito = false,
    ): Promise<{ mangaId: number; sourceOrder: number; canonicalSeriesId: string; canonicalBookId: string }> {
        if (incognito && !this.progressSync.incognito) {
            this.progressSync.flushAllProgress();
            this.progressSync.incognito = true;
        }
        const user = this.progressSync.ensureUserContext();
        const settings = this.progressSync.ensureClientSettingsSynced();
        const seriesPath = `/api/v1/series/${encodeURIComponent(seriesId)}`;
        const bookPath = `/api/v1/books/${encodeURIComponent(bookId)}`;
        const seriesRequest = komgaFetch<KomgaSeriesDTO>(seriesPath, undefined, user);
        const bookRequest = komgaResponse(bookPath, undefined, user).then(async (resp) => {
            this.progressSync.observeResponseClock(resp);
            const headerDir = normalizeReadingDirectionHint(resp.headers.get('X-FK115-Reading-Direction'));
            const dto = (await resp.json()) as KomgaBookDTO;
            if (dto.id && dto.id !== bookId) this.bookIdAliases.set(bookId, dto.id);
            if (dto.seriesId && dto.seriesId !== seriesId) this.seriesIdAliases.set(seriesId, dto.seriesId);
            this.recordBookReadingDirectionHint(dto.id || bookId, dto.readingDirectionHint || headerDir);
            this.progressSync.capturePreOpenBookSnapshot(bookId, dto, resp, pageOneBased);
            this.progressSync.recordBookServerBaseline(dto, resp);
            this.progressSync.reconcileLocalPendingProgressWithBook(dto, resp);
            return dto;
        });
        const pages = this.fetchBookPages(bookId, undefined, user);
        this.entryPages.set(bookId, pages);
        void pages.catch(() => {});
        this.pageUrlPolicy.clearWarmPage(true);
        if (
            pageOneBased !== undefined && Number.isSafeInteger(pageOneBased) && pageOneBased >= 1 &&
            !this.encryptedBooks.has(bookId) && !this.unsupportedEPUBBooks.has(bookId)
        ) {
            this.pageUrlPolicy.warmInitialPage(bookId, bookPath, pageOneBased, user);
        }

        const [series, initialBook] = await Promise.all([
            seriesRequest, bookRequest, settings, this.pageUrlPolicy.lowBandwidthInitPromise,
        ]);
        const canonicalSeriesId = series?.id || seriesId;
        const initialCanonicalBookId = initialBook?.id || bookId;
        if (
            this.progressSync.identityMismatch || !canonicalSeriesId ||
            !initialCanonicalBookId || initialBook.seriesId !== canonicalSeriesId
        ) {
            throw new Error(translateBridgeMessage('未找到该系列下的漫画卷'));
        }
        await this.progressSync.progressReplay;
        const canonicalBookPath = `/api/v1/books/${encodeURIComponent(initialCanonicalBookId)}`;
        const resolvedBook =
            this.progressSync.replayedBooks.has(initialCanonicalBookId) || this.progressSync.replayedBooks.has(bookId)
                ? await komgaFetch<KomgaBookDTO>(
                      canonicalBookPath,
                      { headers: { ...this.progressSync.userBoundHeaders(), 'X-FK115-Reader-Boot': '1' } },
                      undefined,
                      (resp) => this.progressSync.observeResponseClock(resp),
                  )
                : initialBook;
        const canonicalBookId = resolvedBook?.id || initialCanonicalBookId;
        if (canonicalSeriesId !== seriesId) this.seriesIdAliases.set(seriesId, canonicalSeriesId);
        if (canonicalBookId !== bookId) {
            this.bookIdAliases.set(bookId, canonicalBookId);
            if (this.entryPages.get(bookId) === pages) this.entryPages.delete(bookId);
            this.entryPages.set(canonicalBookId, pages);
            this.pageUrlPolicy.rekeyWarmPage(bookId, canonicalBookId);
            const legacyHint = this.bookReadingDirectionHints.get(bookId);
            if (legacyHint) this.recordBookReadingDirectionHint(canonicalBookId, legacyHint);
        }
        const mangaId = this.getOrCreateMangaId(canonicalSeriesId);
        const resolvedOrder =
            typeof resolvedBook.readerSourceOrder === 'number' && resolvedBook.readerSourceOrder >= 1
                ? resolvedBook.readerSourceOrder
                : initialBook.readerSourceOrder;
        const order = Math.max(1, resolvedOrder ?? 1);
        const bundle = this.buildSeriesBundle(series, [resolvedBook], order);
        const found = bundle.chaptersDesc.find((chapter) => chapter.bookId === canonicalBookId)!;
        const bookChanged = this.activeBookId !== canonicalBookId;
        this.activeSeriesId = canonicalSeriesId;
        this.activeBookId = canonicalBookId;
        this.activeChapterId = found.chapterId;
        if (bookChanged && this.pageUrlPolicy.hasSessionOverrides()) {
            this.pageUrlPolicy.notifyLowBandwidthListeners();
        }
        if (pageOneBased !== undefined && Number.isSafeInteger(pageOneBased) && pageOneBased >= 1) {
            found.lastPageRead = pageOneBased - 1;
            this.progressSync.livePages.delete(found.chapterId);
        }
        if ((series.booksCount ?? 2) > 1) {
            void this.prefetchAdjacentAndChapters(bundle, resolvedBook, order, pages, user);
        }
        return { mangaId, sourceOrder: found.sourceOrder, canonicalSeriesId, canonicalBookId };
    }

    private async prefetchAdjacentAndChapters(
        seededBundle: SeriesBundle,
        initialBook: KomgaBookDTO,
        order: number,
        pages: Promise<BookPagesResult>,
        user: Promise<string>,
    ): Promise<void> {
        // Defer non-first-paint neighbor lookups until /pages settles so opening a
        // volume never contends with the page index or initial image on HTTP/1.1.
        await pages.catch(() => undefined);
        if (this.progressSync.identityMismatch || this.bundles.get(seededBundle.mangaId) !== seededBundle) return;
        const bookPath = `/api/v1/books/${encodeURIComponent(initialBook.id)}`;
        const neighbor = (direction: 'previous' | 'next') =>
            komgaFetch<KomgaBookDTO>(`${bookPath}/${direction}`, undefined, user, (resp) =>
                this.progressSync.observeResponseClock(resp),
            ).catch(() => undefined);
        const [rawPrevious, rawNext] = await Promise.all([neighbor('previous'), neighbor('next')]);
        if (this.progressSync.identityMismatch || this.bundles.get(seededBundle.mangaId) !== seededBundle) return;
        await this.progressSync.progressReplay;
        if (this.progressSync.identityMismatch || this.bundles.get(seededBundle.mangaId) !== seededBundle) return;
        const refreshIfReplayed = async (book: KomgaBookDTO | undefined): Promise<KomgaBookDTO | undefined> => {
            if (!book || book.seriesId !== seededBundle.seriesId) return undefined;
            if (!this.progressSync.replayedBooks.has(book.id)) return book;
            try {
                return await komgaFetch<KomgaBookDTO>(
                    `/api/v1/books/${encodeURIComponent(book.id)}`,
                    { headers: this.progressSync.userBoundHeaders() },
                    undefined,
                    (resp) => this.progressSync.observeResponseClock(resp),
                );
            } catch {
                return book;
            }
        };
        const [previous, next] = await Promise.all([refreshIfReplayed(rawPrevious), refreshIfReplayed(rawNext)]);
        if (this.progressSync.identityMismatch || this.bundles.get(seededBundle.mangaId) !== seededBundle) return;
        const books = [previous, initialBook, next].filter(
            (book): book is KomgaBookDTO => Boolean(book && book.seriesId === seededBundle.seriesId),
        );
        let activeBundle = seededBundle;
        if (books.length > 1) {
            const startIndex = books.findIndex((book) => book.id === initialBook.id);
            const firstOrder = Math.max(1, order - Math.max(0, startIndex));
            activeBundle = this.buildSeriesBundle(seededBundle.series, books, firstOrder, seededBundle);
            this.onChapterListRefreshed?.(activeBundle.mangaId, this.buildChaptersGql(activeBundle));
        }
        if (seededBundle.series.booksCount > books.length) await this.loadFullChapterList(activeBundle);
    }

    private ensureFullChapterList(mangaId: number): Promise<SeriesBundle | undefined> {
        const existingBundle = this.bundles.get(mangaId);
        if (!existingBundle) return Promise.resolve(undefined);
        if (existingBundle.chaptersDesc.length >= (existingBundle.series.booksCount ?? 0) && existingBundle.chaptersDesc.length > 1) {
            return Promise.resolve(existingBundle);
        }
        const inFlight = this.fullListLoads.get(mangaId);
        if (inFlight) return inFlight;
        const task = (async (): Promise<SeriesBundle | undefined> => {
            try {
                const current = this.bundles.get(mangaId);
                if (!current) return undefined;
                const { content = [] } = await komgaFetch<{ content?: KomgaBookDTO[] }>(
                    `/api/v1/series/${encodeURIComponent(current.seriesId)}/books?unpaged=true&sort=metadata.numberSort,asc`,
                    { headers: this.progressSync.userBoundHeaders() },
                    undefined,
                    (resp) => this.progressSync.observeResponseClock(resp),
                );
                const latest = this.bundles.get(mangaId);
                if (this.progressSync.identityMismatch || !latest || !content.length) return latest;
                const full = this.buildSeriesBundle(latest.series, content, 1, latest);
                this.onChapterListRefreshed?.(full.mangaId, this.buildChaptersGql(full));
                return full;
            } catch {
                return this.bundles.get(mangaId);
            }
        })().finally(() => {
            if (this.fullListLoads.get(mangaId) === task) this.fullListLoads.delete(mangaId);
        });
        this.fullListLoads.set(mangaId, task);
        return task;
    }

    private async loadFullChapterList(bundle: SeriesBundle): Promise<void> {
        if (this.progressSync.identityMismatch || this.bundles.get(bundle.mangaId) !== bundle) return;
        await this.ensureFullChapterList(bundle.mangaId);
    }

    private async loadSeriesBundle(seriesId: string): Promise<SeriesBundle> {
        await this.progressSync.progressReplay;
        const path = `/api/v1/series/${encodeURIComponent(seriesId)}`;
        const headers = this.progressSync.userBoundHeaders();
        const [series, { content = [] }] = await Promise.all([
            komgaFetch<KomgaSeriesDTO>(path, { headers }, undefined, (resp) =>
                this.progressSync.observeResponseClock(resp),
            ),
            komgaFetch<{ content?: KomgaBookDTO[] }>(
                `${path}/books?unpaged=true&sort=metadata.numberSort,asc`,
                { headers },
                undefined,
                (resp) => this.progressSync.observeResponseClock(resp),
            ),
        ]);
        return this.buildSeriesBundle(series, content);
    }

    private buildSeriesBundle(
        series: KomgaSeriesDTO,
        booksAsc: KomgaBookDTO[],
        firstOrder = 1,
        seed?: SeriesBundle,
    ): SeriesBundle {
        const seriesId = series.id;
        const mangaId = this.getOrCreateMangaId(seriesId);
        const seedChapters = new Map(seed?.chaptersDesc.map((chapter) => [chapter.bookId, chapter]));
        const chaptersAsc: ChapterRecord[] = booksAsc.map((b, idx) => {
            const existing = seedChapters.get(b.id);
            const resolvedHint =
                this.bookReadingDirectionHints.get(b.id) || normalizeReadingDirectionHint(b.readingDirectionHint);
            const resolvedLayout = normalizeEPUBLayout(b.epubLayout);
            const resolvedDownloadUrl = typeof b.fileDownloadUrl === 'string' ? b.fileDownloadUrl.trim() : '';
            const pendingLocal = this.progressSync.reconcileLocalPendingProgressWithBook(b);
            if (existing) {
                const nextOrder = firstOrder + idx;
                existing.sourceOrder = nextOrder;
                existing.chapterNumber = nextOrder;
                if (resolvedLayout && (existing.epubLayout === '' || existing.epubLayout === 'unknown')) {
                    existing.epubLayout = resolvedLayout;
                }
                if (resolvedHint && !existing.readingDirectionHint) existing.readingDirectionHint = resolvedHint;
                if (resolvedDownloadUrl && !existing.fileDownloadUrl) existing.fileDownloadUrl = resolvedDownloadUrl;
                return existing;
            }
            const sourceOrder = firstOrder + idx;
            const bookKey = `${seriesId}::${b.id}`;
            let chapterId = this.bookKeyToChapterId.get(bookKey);
            if (chapterId === undefined) {
                chapterId = this.nextChapterId++;
                this.bookKeyToChapterId.set(bookKey, chapterId);
            }
            const rp = b.readProgress;
            let isRead = Boolean(rp?.completed);
            let lastPageRead = rp?.page && rp.page > 0 ? Math.max(0, rp.page - 1) : 0;
            if (pendingLocal) {
                isRead = pendingLocal.deleted ? false : Boolean(pendingLocal.completed);
                lastPageRead = pendingLocal.deleted ? 0 : pendingLocal.page > 0 ? Math.max(0, pendingLocal.page - 1) : 0;
            }
            const modifiedMs = b.fileLastModified ? Date.parse(b.fileLastModified) : Date.now();
            const rec: ChapterRecord = {
                chapterId, mangaId, seriesId, bookId: b.id, sourceOrder, chapterNumber: sourceOrder,
                name: b.metadata?.title || b.name,
                uploadDate: String(Number.isNaN(modifiedMs) ? Date.now() : modifiedMs),
                pageCount: b.media?.pagesCount ?? 0,
                sizeBytes: b.sizeBytes ?? 0,
                isRead, lastPageRead, isBookmarked: false,
                epubLayout: resolvedLayout, readingDirectionHint: resolvedHint, fileDownloadUrl: resolvedDownloadUrl,
            };
            this.chaptersById.set(chapterId, rec);
            if (resolvedHint) this.bookReadingDirectionHints.set(b.id, resolvedHint);
            if (rec.pageCount > 0) this.pageUrlPolicy.setBookAveragePageSize(rec.bookId, rec.sizeBytes / rec.pageCount);
            return rec;
        });

        const chaptersDesc = [...chaptersAsc].reverse();
        const bundle: SeriesBundle = { mangaId, seriesId, series, chaptersDesc };
        let orderMap = this.chaptersByMangaOrder.get(mangaId);
        if (!orderMap) {
            orderMap = new Map<number, ChapterRecord>();
            this.chaptersByMangaOrder.set(mangaId, orderMap);
        } else {
            orderMap.clear();
        }
        for (const rec of chaptersAsc) orderMap.set(rec.sourceOrder, rec);
        this.bundles.set(mangaId, bundle);
        return bundle;
    }

    private async ensureBundleByMangaId(mangaId: number): Promise<SeriesBundle> {
        const existing = this.bundles.get(mangaId);
        if (existing) return existing;
        const seriesId = this.mangaIdToSeries.get(mangaId);
        if (!seriesId) throw new Error(translateBridgeMessage('未找到对应的漫画系列上下文，请从书架重新打开'));
        return this.loadSeriesBundle(seriesId);
    }

    private buildMangaGql(bundle: SeriesBundle) {
        const s = bundle.series;
        const metaNodes = this.progressSync.getMangaMeta(bundle.mangaId);
        const authors = (s.booksMetadata?.authors ?? []).map((a) => a.name).join(', ');
        const unreadCount = s.booksUnreadCount ?? bundle.chaptersDesc.filter((c) => !c.isRead).length;
        const genreSet = new Set<string>();
        [...(s.metadata?.genres ?? []), ...(s.metadata?.tags ?? [])].forEach((tag) => {
            const trimmed = typeof tag === 'string' ? tag.trim() : '';
            if (trimmed) genreSet.add(trimmed);
        });
        return {
            __typename: 'MangaType',
            id: bundle.mangaId,
            title: s.metadata?.title || s.name,
            thumbnailUrl: this.pageUrlPolicy.buildSeriesThumbnailUrl(bundle.seriesId),
            thumbnailUrlLastFetched: 0, inLibrary: true, initialized: true, sourceId: 'komga-local',
            genre: Array.from(genreSet),
            status: s.metadata?.status || 'ONGOING',
            author: authors, artist: authors, description: s.metadata?.summary ?? '',
            unreadCount, downloadCount: s.booksCount, bookmarkCount: 0, hasDuplicateChapters: false,
            lastFetchedAt: '0', inLibraryAt: '0',
            firstUnreadChapter: null, lastReadChapter: null, latestReadChapter: null,
            latestFetchedChapter: null, latestUploadedChapter: null, highestNumberedChapter: null,
            source: {
                __typename: 'SourceType', id: 'komga-local', name: 'fake-komga-115',
                displayName: 'MangaAlpha', lang: 'zh', iconUrl: '',
            },
            meta: metaNodes,
            chapters: { __typename: 'ChapterNodeList', totalCount: s.booksCount },
            trackRecords: { __typename: 'TrackRecordNodeList', totalCount: 0, nodes: [] },
        };
    }

    private buildChapterGql(c: ChapterRecord) {
        return {
            __typename: 'ChapterType',
            id: c.chapterId, name: c.name, mangaId: c.mangaId, scanlator: '',
            realUrl: `/series/${encodeURIComponent(c.seriesId)}`,
            sourceOrder: c.sourceOrder, chapterNumber: c.chapterNumber,
            isRead: c.isRead, isDownloaded: true, isBookmarked: c.isBookmarked,
            uploadDate: c.uploadDate, fetchedAt: c.uploadDate, lastReadAt: '0',
            lastPageRead: c.lastPageRead, pageCount: c.pageCount,
        };
    }

    public buildChaptersGql(bundle: SeriesBundle) {
        const nodes = bundle.chaptersDesc.map((c) => this.buildChapterGql(c));
        return {
            chapters: {
                __typename: 'ChapterNodeList',
                nodes,
                pageInfo: { __typename: 'PageInfo', endCursor: null, hasNextPage: false, hasPreviousPage: false, startCursor: null },
                totalCount: nodes.length,
            },
        };
    }

    public async executeOperation(
        operationName: string,
        variables: Record<string, any>,
    ): Promise<Record<string, any>> {
        await this.progressSync.ensureUserContext();
        switch (operationName) {
            case 'GET_GLOBAL_METADATAS': {
                await this.progressSync.ensureClientSettingsSynced();
                return this.progressSync.getGlobalMetadatas();
            }

            case 'GET_GLOBAL_METADATA': {
                await this.progressSync.ensureClientSettingsSynced();
                return this.progressSync.getGlobalMetadata(String(variables?.key ?? ''));
            }

            case 'UPDATE_GLOBAL_METADATA': {
                await this.progressSync.ensureClientSettingsSynced();
                const gKey = this.progressSync.globalMetaKey();
                const globalMap = { ...this.progressSync.readGlobalMeta() };
                const changes: MetaChanges = Object.create(null);
                const applyDeletes = (input?: { keys?: string[]; prefixes?: string[] }) => {
                    deleteMetaEntries(globalMap, changes, input?.keys, input?.prefixes);
                };
                const applySets = (metas?: { key: string; value: string }[]) => {
                    (metas ?? []).forEach((m) => {
                        globalMap[m.key] = m.value;
                        changes[m.key] = m.value;
                    });
                };
                if (variables?.hasPreUpdateDeletions) applyDeletes(variables.preUpdateDeleteInput);
                if (variables?.hasUpdates) applySets(variables.updateInput?.metas);
                if (variables?.hasPostUpdateDeletions) applyDeletes(variables.postUpdateDeleteInput);
                if (variables?.isMigration) applySets(variables.migrateInput?.metas);
                if (gKey) {
                    this.progressSync.applyReaderMeta(gKey, globalMap);
                    if (Object.keys(changes).length > 0) {
                        await this.progressSync.syncClientSettings({ [GLOBAL_META_SETTING_KEY]: changes });
                    }
                }
                const { metas: { nodes } } = this.progressSync.getGlobalMetadatas();
                return {
                    ...(variables?.hasPreUpdateDeletions ? { preUpdateDeletedMeta: { __typename: 'DeleteGlobalMetasPayload', metas: nodes } } : {}),
                    ...(variables?.hasUpdates ? { updatedMeta: { __typename: 'SetGlobalMetasPayload', metas: nodes } } : {}),
                    ...(variables?.hasPostUpdateDeletions ? { postUpdateDeletedMeta: { __typename: 'DeleteGlobalMetasPayload', metas: nodes } } : {}),
                    ...(variables?.isMigration ? { migrationMeta: { __typename: 'SetGlobalMetasPayload', metas: nodes } } : {}),
                };
            }

            case 'GET_SERVER_SETTINGS':
                return { settings: STATIC_SERVER_SETTINGS };

            case 'GET_MANGA_READER':
            case 'GET_MANGA_SCREEN':
            case 'GET_MANGA_META': {
                await this.progressSync.ensureClientSettingsSynced();
                const bundle = await this.ensureBundleByMangaId(Number(variables?.id));
                return { manga: this.buildMangaGql(bundle) };
            }

            case 'UPDATE_MANGA_METADATA': {
                await this.progressSync.ensureClientSettingsSynced();
                const updatedByManga = new Map<number, { meta: Record<string, string>; changes: MetaChanges }>();
                const getUpdate = (mangaId: number) => {
                    const existing = updatedByManga.get(mangaId);
                    if (existing) return existing;
                    const seriesId = this.mangaIdToSeries.get(mangaId) ?? String(mangaId);
                    const update = { meta: { ...this.progressSync.readSeriesMeta(seriesId) }, changes: Object.create(null) as MetaChanges };
                    updatedByManga.set(mangaId, update);
                    return update;
                };
                const applySets = (mangaId: number, metas?: { key: string; value: string }[]) => {
                    const { meta, changes } = getUpdate(mangaId);
                    (metas ?? []).forEach((m) => {
                        meta[m.key] = m.value;
                        changes[m.key] = m.value;
                    });
                };
                const handleDeleteInput = (input: any): number[] => {
                    const ids: number[] = [];
                    if (Array.isArray(input?.items)) {
                        input.items.forEach((item: { mangaIds?: number[]; keys?: string[]; prefixes?: string[] }) => {
                            (item.mangaIds ?? []).forEach((mid) => {
                                const id = Number(mid);
                                const { meta, changes } = getUpdate(id);
                                deleteMetaEntries(meta, changes, item.keys, item.prefixes);
                                ids.push(id);
                            });
                        });
                    } else if (input?.mangaId !== undefined) {
                        const id = Number(input.mangaId);
                        const { meta, changes } = getUpdate(id);
                        deleteMetaEntries(meta, changes, input.keys, input.prefixes);
                        ids.push(id);
                    }
                    return ids;
                };
                const handleSetInput = (input: any): number[] => {
                    const ids: number[] = [];
                    if (Array.isArray(input?.items)) {
                        input.items.forEach((item: { mangaIds?: number[]; metas?: { key: string; value: string }[] }) => {
                            (item.mangaIds ?? []).forEach((mid) => {
                                const id = Number(mid);
                                applySets(id, item.metas);
                                ids.push(id);
                            });
                        });
                    } else if (Array.isArray(input?.metas) && input.metas.length > 0) {
                        const id = Number(input.metas[0].mangaId);
                        applySets(id, input.metas);
                        ids.push(id);
                    }
                    return ids;
                };
                const preDeletedIds = variables?.hasPreUpdateDeletions ? handleDeleteInput(variables.preUpdateDeleteInput) : [];
                const updatedIds = variables?.hasUpdates ? handleSetInput(variables.updateInput) : [];
                const postDeletedIds = variables?.hasPostUpdateDeletions ? handleDeleteInput(variables.postUpdateDeleteInput) : [];
                const migrationIds = variables?.isMigration ? handleSetInput(variables.migrateInput) : [];

                const edits: PendingMeta = {};
                const emptyRemoteKeys: string[] = [];
                const globalMeta = this.progressSync.readGlobalMeta();
                // Use module-load-frozen system defaults (matching ReaderSettings.constants.tsx)
                // so resizing the viewport across 900px never drifts pruning baselines.
                const systemDefaults =
                    typeof WEBUI_SYSTEM_DEFAULT_META === 'object' && WEBUI_SYSTEM_DEFAULT_META
                        ? WEBUI_SYSTEM_DEFAULT_META
                        : typeof buildWebUISystemDefaultMeta === 'function'
                          ? buildWebUISystemDefaultMeta()
                          : undefined;
                const hasExplicitGlobalPageScaleMode = Object.keys(globalMeta).some(
                    (key) => key.split('_').slice(-1)[0] === 'pageScaleMode',
                );
                for (const [mangaId, { meta, changes }] of updatedByManga) {
                    const seriesId = this.mangaIdToSeries.get(mangaId) ?? String(mangaId);
                    const storageKey = this.progressSync.seriesMetaKey(seriesId);
                    if (storageKey) {
                        let effectiveMeta = meta;
                        if (typeof pruneSeriesOverridesAgainstDefaults === 'function') {
                            // Compute series-effective defaults strictly isomorphic with
                            // useReaderSetSettingsState.ts + ReaderSettingsHostPatch.tsx:
                            // 1) automaticMode (WEBTOON / auto-webtoon / long-strip / VERTICAL),
                            // 2) active reading-mode profile + WEBTOON implicit WIDTH scale mode,
                            // 3) effective readingDirection (series metadata / EPUB chapter hint).
                            const effectiveGlobal: Record<string, string> = { ...globalMeta };
                            const autoPolicy = this.getSeriesAutoWebtoonPolicy(mangaId);
                            const seriesMeta = this.bundles.get(mangaId)?.series?.metadata;
                            const seriesGenres = [
                                ...(seriesMeta?.genres ?? []),
                                ...(seriesMeta?.tags ?? []),
                            ];
                            const shouldUseAutoWebtoon = globalMeta.webUI_shouldUseAutoWebtoonMode !== 'false';
                            const shouldUseWebtoonMode =
                                !autoPolicy.suppressAutoWebtoon &&
                                (autoPolicy.forceWebtoon ||
                                    (shouldUseAutoWebtoon &&
                                        (this.progressSync.isAutoWebtoonDetected(mangaId) ||
                                            meta.fk115_autoWebtoonDetected === '1' ||
                                            isLongStripSeriesGenres(seriesGenres))));
                            const automaticMode = shouldUseWebtoonMode
                                ? '4'
                                : autoPolicy.readingDirection === 'VERTICAL'
                                  ? '2'
                                  : undefined;
                            const defaultReadingMode =
                                automaticMode ??
                                (Object.prototype.hasOwnProperty.call(globalMeta, 'webUI_readingMode')
                                    ? globalMeta.webUI_readingMode
                                    : systemDefaults?.webUI_readingMode);
                            const hasExplicitReadingModeOverride =
                                Object.prototype.hasOwnProperty.call(meta, 'webUI_readingMode') &&
                                (defaultReadingMode === undefined ||
                                    !areOverrideValuesEqual(meta.webUI_readingMode, defaultReadingMode));
                            const activeProfile = hasExplicitReadingModeOverride
                                ? meta.webUI_readingMode
                                : defaultReadingMode;
                            if (activeProfile !== undefined) {
                                const profilePrefix = `webUI_${activeProfile}_`;
                                for (const [gKey, gVal] of Object.entries(globalMeta)) {
                                    if (gKey.startsWith(profilePrefix)) {
                                        effectiveGlobal[`webUI_${gKey.slice(profilePrefix.length)}`] = gVal;
                                    }
                                }
                                if (activeProfile === '4' && !hasExplicitGlobalPageScaleMode) {
                                    effectiveGlobal.webUI_pageScaleMode = '0';
                                }
                            }
                            if (automaticMode !== undefined) {
                                effectiveGlobal.webUI_readingMode = automaticMode;
                            }
                            const activeChapterForManga =
                                this.activeChapterId !== null &&
                                this.chaptersById.get(this.activeChapterId)?.mangaId === mangaId
                                    ? this.activeChapterId
                                    : undefined;
                            const effectiveDir = this.resolveEffectiveReadingDirection(mangaId, activeChapterForManga);
                            if (effectiveDir === 'LEFT_TO_RIGHT') {
                                effectiveGlobal.webUI_readingDirection = '0';
                            } else if (effectiveDir === 'RIGHT_TO_LEFT') {
                                effectiveGlobal.webUI_readingDirection = '1';
                            }
                            const pruned = pruneSeriesOverridesAgainstDefaults(
                                meta,
                                effectiveGlobal,
                                systemDefaults,
                                (key) => key.startsWith('webUI_'),
                            );
                            effectiveMeta = pruned.meta;
                            for (const prunedKey of pruned.prunedKeys) {
                                changes[prunedKey] = null;
                            }
                        }
                        this.progressSync.applyReaderMeta(storageKey, effectiveMeta);
                        const remoteEffective = filterSeriesMeta(effectiveMeta, false);
                        const remoteChanges = filterSeriesMeta(changes, false);
                        if (Object.keys(remoteChanges).length > 0) {
                            const remoteKey = SERIES_META_SETTING_PREFIX + seriesId;
                            edits[remoteKey] = remoteChanges;
                            if (Object.keys(remoteEffective).length === 0) {
                                emptyRemoteKeys.push(remoteKey);
                            }
                        }
                    }
                }
                await this.progressSync.syncClientSettings(edits);
                if (emptyRemoteKeys.length > 0) {
                    await this.progressSync.deleteRemoteClientSettings(emptyRemoteKeys);
                }

                const collectNodes = (ids: number[]) => ids.flatMap((id) => this.progressSync.getMangaMeta(id));
                return {
                    ...(variables?.hasPreUpdateDeletions ? { preUpdateDeletedMeta: { __typename: 'DeleteMangaMetasPayload', metas: collectNodes(preDeletedIds) } } : {}),
                    ...(variables?.hasUpdates ? { updatedMeta: { __typename: 'SetMangaMetasPayload', metas: collectNodes(updatedIds) } } : {}),
                    ...(variables?.hasPostUpdateDeletions ? { postUpdateDeletedMeta: { __typename: 'DeleteMangaMetasPayload', metas: collectNodes(postDeletedIds) } } : {}),
                    ...(variables?.isMigration ? { migrationMeta: { __typename: 'SetMangaMetasPayload', metas: collectNodes(migrationIds) } } : {}),
                };
            }

            case 'GET_CHAPTERS_READER':
            case 'GET_CHAPTERS_MANGA': {
                const bundle = await this.ensureBundleByMangaId(Number(variables?.condition?.mangaId ?? variables?.mangaId));
                return this.buildChaptersGql(bundle);
            }

            case 'GET_CHAPTER_PAGES_FETCH': {
                const chapterId = Number(variables?.input?.chapterId);
                const chap = this.chaptersById.get(chapterId);
                if (!chap) throw new Error(translateBridgeMessage('未找到章节缓存 (#{chapterId})', { chapterId }));
                this.pageUrlPolicy.clearWarmPageIfDifferentBook(chap.bookId);
                this.chapterEPUBErrors.delete(chap.chapterId);
                const bundle = this.bundles.get(chap.mangaId);
                let pending = this.entryPages.get(chap.bookId);
                this.entryPages.delete(chap.bookId);
                let komgaPages: KomgaPage[] | null = null;
                while (komgaPages === null) {
                    try {
                        const request = pending ?? this.fetchBookPages(chap.bookId, { headers: this.progressSync.userBoundHeaders() });
                        pending = undefined;
                        const result = await request;
                        komgaPages = result.pages;
                        if (result.readingDirectionHint) this.recordBookReadingDirectionHint(chap.bookId, result.readingDirectionHint);
                    } catch (err) {
                        const apiErr = err as KomgaAPIError;
                        if (apiErr?.status === 422 && isEPUBUnsupportedCode(apiErr.code)) {
                            const fileDownloadUrl =
                                apiErr.fileDownloadUrl || chap.fileDownloadUrl || `/api/v1/books/${encodeURIComponent(chap.bookId)}/file`;
                            if (apiErr.code === 'EPUB_REFLOW_UNSUPPORTED') chap.epubLayout = 'reflow';
                            else if (apiErr.code === 'EPUB_DRM_UNSUPPORTED') chap.epubLayout = 'drm';
                            if (fileDownloadUrl) chap.fileDownloadUrl = fileDownloadUrl;
                            this.pageUrlPolicy.clearWarmPageForBook(chap.bookId);
                            this.unsupportedEPUBBooks.set(chap.bookId, apiErr.code);
                            this.chapterEPUBErrors.set(chap.chapterId, {
                                code: apiErr.code, bookId: chap.bookId, seriesId: chap.seriesId,
                                bookName: chap.name, message: apiErr.message || '', fileDownloadUrl,
                            });
                            throw err;
                        }
                        const isPwErr =
                            apiErr?.code === 'ARCHIVE_PASSWORD_REQUIRED' || apiErr?.code === 'ARCHIVE_PASSWORD_INVALID';
                        if (!isPwErr || !this.passwordPromptHandler) throw err;
                        this.encryptedBooks.add(chap.bookId);
                        this.pageUrlPolicy.clearWarmPageForBook(chap.bookId);
                        const seriesTitle = bundle?.series.metadata?.title?.trim() || bundle?.series.name || '';
                        if (this.inFlightBookPrompts.size > 0 && !this.inFlightBookPrompts.has(chap.bookId)) {
                            await this.passwordPromptQueue;
                            continue;
                        }
                        const unlocked = await this.requestArchivePasswordUnlock({
                            bookId: chap.bookId, bookName: chap.name, seriesId: chap.seriesId,
                            seriesTitle, invalid: apiErr.code === 'ARCHIVE_PASSWORD_INVALID',
                        });
                        if (!unlocked) throw new Error(translateBridgeMessage('已取消输入压缩包密码'));
                    }
                }
                await this.pageUrlPolicy.lowBandwidthInitPromise;
                const count = komgaPages.length;
                chap.pageCount = count;
                if (count > 0) this.pageUrlPolicy.setBookAveragePageSize(chap.bookId, chap.sizeBytes / count);
                this.pageUrlPolicy.setBookPageSizes(chap.bookId, new Map(komgaPages.map((p) => [p.number, p.sizeBytes ?? 0])));
                const pages = komgaPages.map((p) =>
                    this.pageUrlPolicy.buildChapterPageUrl(chap.bookId, p.number, this.progressSync.incognito),
                );
                return {
                    fetchChapterPages: {
                        __typename: 'FetchChapterPagesPayload',
                        chapter: {
                            __typename: 'ChapterType', id: chap.chapterId, pageCount: count, isDownloaded: true,
                            manga: { __typename: 'MangaType', id: chap.mangaId, downloadCount: bundle?.chaptersDesc.length ?? 1 },
                        },
                        pages,
                    },
                };
            }

            case 'UPDATE_CHAPTER':
            case 'UPDATE_CHAPTERS': {
                const isPlural = operationName === 'UPDATE_CHAPTERS';
                const ids: number[] = isPlural
                    ? (variables?.input?.ids ?? []).map(Number)
                    : [Number(variables?.input?.id)];
                const patch = variables?.input?.patch ?? {};
                const resetProgress = patch.isRead === false && patch.lastPageRead === undefined;
                const updatedChapters = ids
                    .map((id) => this.chaptersById.get(id))
                    .filter((c): c is ChapterRecord => Boolean(c))
                    .map((c) => {
                        if (resetProgress || typeof patch.lastPageRead === 'number') {
                            c.lastPageRead = resetProgress ? 0 : Math.max(0, patch.lastPageRead);
                        }
                        if (typeof patch.isRead === 'boolean') c.isRead = patch.isRead;
                        if (typeof patch.isBookmarked === 'boolean') c.isBookmarked = patch.isBookmarked;

                        if (patch.isRead === true) {
                            const finalPage = c.pageCount > 0 ? c.pageCount : c.lastPageRead + 1;
                            this.progressSync.queueProgressWrite(c.bookId, { page: finalPage, completed: true }, true);
                        } else if (resetProgress) {
                            this.progressSync.livePages.delete(c.chapterId);
                            this.progressSync.queueProgressWrite(c.bookId, null, true);
                        } else if (typeof patch.lastPageRead === 'number') {
                            this.progressSync.queueProgressWrite(c.bookId, { page: c.lastPageRead + 1, completed: c.isRead }, c.isRead);
                        }

                        const bundle = this.bundles.get(c.mangaId);
                        const unreadCount = bundle ? bundle.chaptersDesc.filter((x) => !x.isRead).length : 0;
                        return {
                            __typename: 'ChapterType', id: c.chapterId, isBookmarked: c.isBookmarked,
                            isRead: c.isRead, lastReadAt: String(Math.floor(Date.now() / 1000)), lastPageRead: c.lastPageRead,
                            manga: {
                                __typename: 'MangaType', id: c.mangaId, unreadCount, bookmarkCount: 0,
                                lastReadChapter: { __typename: 'ChapterType', id: c.chapterId },
                                latestReadChapter: { __typename: 'ChapterType', id: c.chapterId },
                                firstUnreadChapter: null,
                            },
                        };
                    });
                return isPlural
                    ? { updateChapters: { __typename: 'UpdateChaptersPayload', chapters: updatedChapters } }
                    : { updateChapter: { __typename: 'UpdateChapterPayload', chapter: updatedChapters[0] ?? null } };
            }

            default:
                return {};
        }
    }

    public createApolloLink(): ApolloLink {
        return new ApolloLink((operation) =>
            from(this.executeOperation(operation.operationName ?? '', operation.variables ?? {}).then((data) => ({ data }))),
        );
    }
}
