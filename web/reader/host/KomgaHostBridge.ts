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

type KomgaReadingDirection = 'LEFT_TO_RIGHT' | 'RIGHT_TO_LEFT' | 'VERTICAL' | 'WEBTOON' | '';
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

function normalizeReadingDirectionHint(raw: unknown): ReadingDirectionHint {
    const value = String(raw ?? '').trim().toLowerCase();
    if (value === 'rtl' || value === 'right_to_left') return 'rtl';
    if (value === 'ltr' || value === 'left_to_right') return 'ltr';
    return '';
}

function normalizeEPUBLayout(raw: unknown): EPUBLayout {
    const value = String(raw ?? '').trim().toLowerCase();
    if (value === 'unknown' || value === 'comic' || value === 'reflow' || value === 'drm') {
        return value;
    }
    return '';
}

function isEPUBUnsupportedCode(code: unknown): code is EPUBUnsupportedCode {
    return code === 'EPUB_REFLOW_UNSUPPORTED' || code === 'EPUB_DRM_UNSUPPORTED' || code === 'INVALID_EPUB';
}

interface KomgaSeriesDTO {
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

export interface SeriesAutoWebtoonPolicy {
    readingDirection: KomgaReadingDirection;
    forceWebtoon: boolean;
    suppressAutoWebtoon: boolean;
}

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

interface KomgaBookDTO {
    id: string;
    seriesId: string;
    seriesTitle?: string;
    name: string;
    number: number;
    readerSourceOrder?: number;
    fileLastModified?: string;
    sizeBytes?: number;
    media?: {
        pagesCount?: number;
    };
    metadata?: {
        title?: string;
        numberSort?: number;
    };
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

interface ChapterRecord {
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

type KomgaPage = { number: number; sizeBytes?: number };
interface BookPagesResult {
    pages: KomgaPage[];
    readingDirectionHint: ReadingDirectionHint;
}
type ClientSettings = Record<string, { value?: string }>;

interface SeriesBundle {
    mangaId: number;
    seriesId: string;
    series: KomgaSeriesDTO;
    chaptersDesc: ChapterRecord[];
}

const LEGACY_SERIES_MAP_KEY = 'fk115_reader_series_map_v2';
const LEGACY_GLOBAL_META_KEY = 'fk115_reader_global_meta_v2';
const LEGACY_SERIES_META_PREFIX = 'fk115_reader_series_meta_v2:';
const PENDING_META_KEY = 'fk115_reader_pending_meta_v1';
const PENDING_PROGRESS_PREFIX = 'fk115_reader_pending_progress_v1:';
const MAX_LOCAL_PENDING_PROGRESS = 50;
const PENDING_SERVER_BASELINE_TOLERANCE_MS = 1000;
const PENDING_SERVER_NEWER_TOLERANCE_MS = 2000;
const MAX_SAFE_DATE_MS = 8.64e15;
const PROGRESS_WRITER_PREFIX = 'fk115_reader_progress_writer_v1:';
const READER_ENTRY_ORIGIN_KEY = 'fk115_reader_entry_origin_v1';
const WEB_READER_RETURN_KEY = 'fk115_web_reader_return_v1';
const GLOBAL_META_SETTING_KEY = 'webui.reader.globalMeta';
const SERIES_META_SETTING_PREFIX = 'webui.reader.series.';

interface ReaderEntryOrigin {
    pathname: string;
    href: string;
    canGoBack: boolean;
}

function isReaderEntryPath(pathname: string): boolean {
    return pathname !== '/reader' && !pathname.startsWith('/reader/') &&
        pathname !== '/login' && !pathname.startsWith('/login/') &&
        pathname !== '/setup' && !pathname.startsWith('/setup/');
}

type MetaChanges = Record<string, string | null>;
type PendingMeta = Record<string, MetaChanges>;
type ReaderMeta = Record<string, string>;

interface ProgressEntry {
    sequence: number;
    writerId?: string;
    updatedAt?: number;
    serverBaselineUpdatedAt?: string;
    serverClockOffsetMs?: number;
    isReplay?: boolean;
    payload: { page: number; completed: boolean } | null;
}

interface LocalPendingProgressRecord {
    bookId: string;
    seriesId: string;
    page: number;
    totalPages: number;
    completed: boolean;
    writerId: string;
    sequence: number;
    updatedAt: number;
    serverBaselineUpdatedAt?: string;
    serverClockOffsetMs?: number;
    beaconQueuedAt?: number;
    deleted?: boolean;
}

interface ProgressWrite {
    pending?: ProgressEntry;
    timer?: ReturnType<typeof setTimeout>;
    inFlight?: { entry: ProgressEntry; controller: AbortController; promise: Promise<void> };
    ready: boolean;
    drainWaiters?: Set<() => void>;
}

function readStoredProgress(key: string): ProgressEntry | undefined {
    try {
        const saved = JSON.parse(sessionStorage.getItem(key) ?? 'null') as ProgressEntry | null;
        if (saved && Number.isSafeInteger(saved.sequence) && saved.sequence > 0 &&
            (saved.payload === null || (saved.payload && Number.isSafeInteger(saved.payload.page) &&
                saved.payload.page > 0 && typeof saved.payload.completed === 'boolean'))) {
            return saved;
        }
    } catch {
        // Storage may be disabled or contain malformed data.
    }
    return undefined;
}

function isValidLocalPendingRecord(raw: unknown): raw is LocalPendingProgressRecord {
    if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return false;
    const rec = raw as Partial<LocalPendingProgressRecord>;
    if (typeof rec.bookId !== 'string' || !rec.bookId) return false;
    if (typeof rec.seriesId !== 'string') return false;
    if (typeof rec.writerId !== 'string' || !/^[a-f0-9]{32}$/i.test(rec.writerId)) return false;
    if (!Number.isSafeInteger(rec.sequence) || Number(rec.sequence) <= 0) return false;
    if (typeof rec.completed !== 'boolean') return false;
    if (rec.deleted) return rec.page === 0;
    return Number.isSafeInteger(rec.page) && Number(rec.page) > 0;
}

function isSafeDateMs(ms: number): boolean {
    return Number.isFinite(ms) && ms > 0 && ms <= MAX_SAFE_DATE_MS;
}

function parseOptionalTimestampMs(raw?: string | null): number {
    if (typeof raw !== 'string') return 0;
    const trimmed = raw.trim();
    if (!trimmed) return 0;
    const ms = Date.parse(trimmed);
    return Number.isFinite(ms) ? ms : 0;
}

function parseServerProgressTimeMs(
    rp?: { lastModified?: string | null; readDate?: string | null } | null,
): number {
    const raw = rp?.lastModified || rp?.readDate || '';
    return parseOptionalTimestampMs(raw);
}

function serverProgressMatchesLocalPending(
    rp: KomgaBookDTO['readProgress'],
    pending: LocalPendingProgressRecord,
): boolean {
    if (pending.deleted) {
        return !rp || (!rp.completed && !(Number(rp.page) > 0));
    }
    return Boolean(rp && Number(rp.page || 0) === pending.page && Boolean(rp.completed) === pending.completed);
}

function isServerProgressNewerThanLocalPending(
    rp: KomgaBookDTO['readProgress'],
    pending: LocalPendingProgressRecord,
): boolean {
    const serverMs = parseServerProgressTimeMs(rp);
    if (!(serverMs > 0)) return false;
    const baselineMs = parseOptionalTimestampMs(pending.serverBaselineUpdatedAt);
    if (baselineMs > 0) {
        return serverMs > baselineMs + PENDING_SERVER_BASELINE_TOLERANCE_MS;
    }
    const pendingMs = Number(pending.updatedAt || 0);
    if (!(pendingMs > 0)) return false;
    const clockOffsetMs =
        typeof pending.serverClockOffsetMs === 'number' && Number.isFinite(pending.serverClockOffsetMs)
            ? pending.serverClockOffsetMs
            : 0;
    const adjustedUpdatedAt = pendingMs + clockOffsetMs;
    return serverMs > adjustedUpdatedAt + PENDING_SERVER_NEWER_TOLERANCE_MS;
}

function changedMetaKeys(previous: ReaderMeta, next: ReaderMeta): string[] {
    return [...new Set([...Object.keys(previous), ...Object.keys(next)])]
        .filter((key) => previous[key] !== next[key]);
}

function parseClientMeta(value: string | undefined): Record<string, string> | undefined {
    if (value === undefined) return undefined;
    try {
        const meta: unknown = JSON.parse(value);
        if (
            meta && typeof meta === 'object' && !Array.isArray(meta) &&
            Object.values(meta).every((item) => typeof item === 'string')
        ) {
            return meta as Record<string, string>;
        }
    } catch {
        // A malformed setting should not prevent applying the rest of the list.
    }
    return undefined;
}

function filterSeriesMeta<T>(meta: Record<string, T>, localOnly: boolean): Record<string, T> {
    return Object.fromEntries(Object.entries(meta).filter(([key]) => key.startsWith('fk115_') === localOnly));
}

function deleteMetaEntries(meta: Record<string, string>, changes: MetaChanges, keys?: string[], prefixes?: string[]): void {
    const matching = prefixes?.length ? Object.keys(meta).filter((key) => prefixes.some((prefix) => key.startsWith(prefix))) : [];
    for (const key of [...(keys ?? []), ...matching]) {
        delete meta[key];
        changes[key] = null;
    }
}

function applyMetaChanges(meta: Record<string, string>, changes: MetaChanges): void {
    for (const [key, value] of Object.entries(changes)) {
        if (value === null) delete meta[key];
        else meta[key] = value;
    }
}

function readJSONStorageWithLegacy<T>(key: string, legacyKey: string | null, fallback: T): T {
    try {
        const raw = localStorage.getItem(key);
        if (raw) return JSON.parse(raw) as T;
        if (legacyKey) {
            const legacyRaw = localStorage.getItem(legacyKey);
            if (legacyRaw) {
                const parsed = JSON.parse(legacyRaw) as T;
                localStorage.setItem(key, legacyRaw);
                return parsed;
            }
        }
        return fallback;
    } catch {
        return fallback;
    }
}

function writeJSONStorage(key: string, value: unknown): void {
    try {
        localStorage.setItem(key, JSON.stringify(value));
    } catch {
        // Ignore quota errors
    }
}

export interface ArchivePasswordPromptRequest {
    bookId: string;
    bookName: string;
    seriesId: string;
    seriesTitle: string;
    invalid: boolean;
}

type ArchivePasswordPromptHandler = (req: ArchivePasswordPromptRequest) => Promise<boolean>;

interface LowBandwidthPreferences {
    lowBandwidthMode: boolean | null;
    lowBandwidthPolicy: 'off' | 'default_on' | 'force_on';
    lowBandwidthEffective: boolean;
}

interface KomgaAPIError extends Error {
    code?: string;
    status?: number;
    fileDownloadUrl?: string;
}

async function komgaResponse(path: string, init?: RequestInit, expectedUser?: Promise<string>): Promise<Response> {
    const headers = new Headers(init?.headers ?? {});
    headers.set('X-FK115-UI', '1');
    if (expectedUser) headers.set('X-FK115-Reader-Boot', '1');
    if (init?.body !== undefined && !headers.has('Content-Type')) {
        headers.set('Content-Type', 'application/json');
    }
    const resp = await fetch(path, {
        ...init,
        credentials: 'same-origin',
        headers,
    });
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
        let msg = `HTTP ${resp.status}`;
        let code: string | undefined;
        let fileDownloadUrl: string | undefined;
        try {
            const errJson = await resp.json();
            if (errJson?.message) msg = errJson.message;
            if (typeof errJson?.code === 'string') code = errJson.code;
            else if (typeof errJson?.error === 'string') code = errJson.error;
            if (typeof errJson?.fileDownloadUrl === 'string' && errJson.fileDownloadUrl.trim()) {
                fileDownloadUrl = errJson.fileDownloadUrl.trim();
            }
        } catch {
            // ignore
        }
        const err = new Error(msg) as KomgaAPIError;
        err.code = code;
        err.status = resp.status;
        err.fileDownloadUrl = fileDownloadUrl;
        throw err;
    }
    return resp;
}

async function komgaFetch<T>(
    path: string,
    init?: RequestInit,
    expectedUser?: Promise<string>,
    onResponse?: (resp: Response) => void,
): Promise<T> {
    const response = await komgaResponse(path, init, expectedUser);
    onResponse?.(response);
    return response.status === 204 ? undefined as T : await response.json() as T;
}

class KomgaBridgeImpl {
    public settingsReturnPage: { pathname: string; chapterId: number; pageIndex: number } | undefined;

    private seriesToMangaId = new Map<string, number>();

    private mangaIdToSeries = new Map<number, string>();

    private nextMangaId = 1;

    private nextChapterId = 1;

    private bundles = new Map<number, SeriesBundle>();

    private chaptersById = new Map<number, ChapterRecord>();

    private bookKeyToChapterId = new Map<string, number>();

    private chaptersByMangaOrder = new Map<number, Map<number, ChapterRecord>>();

    private seriesIdAliases = new Map<string, string>();

    private bookIdAliases = new Map<string, string>();

    private progressWrites = new Map<string, ProgressWrite>();

    private progressWriter = '';

    private progressSequence = 0;

    private progressReplay?: Promise<void>;

    private replayedBooks = new Set<string>();

    private bookServerBaselines = new Map<string, string>();

    private serverClockOffsetMs: number | null = null;

    private entryPages = new Map<string, Promise<BookPagesResult>>();

    private encryptedBooks = new Set<string>();

    private bookReadingDirectionHints = new Map<string, ReadingDirectionHint>();

    private chapterDirectionListeners = new Set<() => void>();

    private chapterEPUBErrors = new Map<number, ChapterEPUBError>();

    private unsupportedEPUBBooks = new Map<string, EPUBUnsupportedCode>();

    private fullListLoads = new Map<number, Promise<SeriesBundle | undefined>>();

    private warmPage?: {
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
    };

    public onChapterListRefreshed?: (mangaId: number, result: ReturnType<KomgaBridgeImpl['buildChaptersGql']>) => void;

    private livePages = new Map<number, number>();

    private incognito = new URLSearchParams(window.location?.search).has('incognito');

    private clientSettingsLoaded = false;

    private clientSettingsSyncPromise: Promise<void> | null = null;

    // Tabs share localStorage, while each Apollo cache has its own applied settings.
    private appliedReaderMetadata = new Map<string, ReaderMeta>();

    public onReaderMetadataRefreshed?: (globalKeys: string[], mangaIds: number[]) => void;

    private currentUserId: string | null = null;

    private userContextPromise: Promise<string> | null = null;

    private passwordPromptHandler: ArchivePasswordPromptHandler | null = null;

    private inFlightBookPrompts = new Map<string, Promise<boolean>>();

    private passwordPromptQueue: Promise<void> = Promise.resolve();

    public setPasswordPromptHandler(handler: ArchivePasswordPromptHandler | null): void {
        this.passwordPromptHandler = handler;
    }

    private requestArchivePasswordUnlock(req: ArchivePasswordPromptRequest): Promise<boolean> {
        const existing = this.inFlightBookPrompts.get(req.bookId);
        if (existing) {
            return existing;
        }
        const task = new Promise<boolean>((resolve) => {
            this.passwordPromptQueue = this.passwordPromptQueue.then(async () => {
                const handler = this.passwordPromptHandler;
                if (!handler) {
                    resolve(false);
                    return;
                }
                try {
                    const unlocked = await handler(req);
                    resolve(unlocked);
                } catch {
                    resolve(false);
                }
            });
        }).finally(() => {
            if (this.inFlightBookPrompts.get(req.bookId) === task) {
                this.inFlightBookPrompts.delete(req.bookId);
            }
        });
        this.inFlightBookPrompts.set(req.bookId, task);
        return task;
    }

    public async unlockBookArchive(bookId: string, password: string): Promise<void> {
        await komgaFetch<{ ok: boolean; pageCount: number }>(
            `/admin/api/books/${encodeURIComponent(bookId)}/unlock`,
            {
                method: 'POST',
                headers: this.userBoundHeaders(),
                body: JSON.stringify({ password }),
            },
        );
    }

    private globalMetaKey(): string {
        return this.currentUserId ? `${LEGACY_GLOBAL_META_KEY}:u:${this.currentUserId}` : '';
    }

    private seriesMetaKey(seriesId: string): string {
        return this.currentUserId ? `${LEGACY_SERIES_META_PREFIX}u:${this.currentUserId}:${seriesId}` : '';
    }

    private isPrimaryAdmin(): boolean {
        return this.currentUserId === 'admin';
    }

    private identityMismatch = false;

    private entryOrigin: ReaderEntryOrigin | null = null;

    private activeSeriesId: string | null = null;

    private activeBookId: string | null = null;

    private activeChapterId: number | null = null;

    private exitInFlight = false;

    private pendingExit: {
        fallbackUrl: string;
        allowReplaceFallback: boolean;
        beforeunloadFired?: boolean;
        timer?: ReturnType<typeof setTimeout>;
    } | null = null;

    private isUnloading = false;

    private returnHintWritten = false;

    private hashDepth = 0;

    private cleanupLegacySeriesMapStorage(): void {
        try {
            if (typeof localStorage === 'undefined' || typeof localStorage.removeItem !== 'function') return;
            localStorage.removeItem(LEGACY_SERIES_MAP_KEY);
            if (typeof localStorage.key === 'function' && typeof localStorage.length === 'number') {
                const prefix = `${LEGACY_SERIES_MAP_KEY}:`;
                const staleKeys: string[] = [];
                for (let i = 0; i < localStorage.length; i += 1) {
                    const key = localStorage.key(i);
                    if (key && key.startsWith(prefix)) staleKeys.push(key);
                }
                for (const key of staleKeys) {
                    localStorage.removeItem(key);
                }
            }
        } catch {
            // Storage may be unavailable in restricted contexts.
        }
    }

    private async ensureUserContext(): Promise<string> {
        if (this.currentUserId) {
            return this.currentUserId;
        }
        if (!this.userContextPromise) {
            this.userContextPromise = komgaFetch<{ id?: string }>('/api/v2/users/me')
                .then((me) => {
                    const uid = me?.id ? String(me.id).trim() : '';
                    if (!uid) {
                        this.userContextPromise = null;
                        return '';
                    }
                    this.currentUserId = uid;
                    if (!this.incognito) {
                        this.loadProgressWriter();
                        this.progressReplay = this.replayStoredProgress();
                    }
                    return uid;
                })
                .catch(() => {
                    // Do NOT fall back to 'admin' on transient lookup failure; allow retry. INVARIANT(§6.3)
                    this.userContextPromise = null;
                    return '';
                });
        }
        return this.userContextPromise;
    }

    private cancelAllPendingProgress(): void {
        this.progressWrites.forEach(({ timer, inFlight }) => {
            clearTimeout(timer);
            inFlight?.controller.abort();
        });
        this.progressWrites.clear();
    }

    private async revalidateUserContext(): Promise<void> {
        if (!this.currentUserId || this.identityMismatch) return;
        try {
            const me = await komgaFetch<{ id?: string }>('/api/v2/users/me');
            const uid = me?.id ? String(me.id).trim() : '';
            if (uid && uid !== this.currentUserId) {
                this.identityMismatch = true;
                this.clearWarmPage(true);
                this.cancelAllPendingProgress();
                window.location.reload();
            }
        } catch {
            // Session expired or transient network error; do not flush stale progress. INVARIANT(§6.3)
        }
    }

    private userBoundHeaders(): Record<string, string> {
        return this.currentUserId ? { 'X-FK115-User-Id': this.currentUserId } : {};
    }

    private lowBandwidthPreferences: LowBandwidthPreferences | null = null;
    private lowBandwidthRevision = 0;
    private lowBandwidthSaving = false;
    private lowBandwidthInitPromise: Promise<void> = Promise.resolve();
    private lowBandwidthListeners = new Set<() => void>();
    private lowBandwidthInvalidationListeners = new Set<() => void>();
    private lowBandwidthSession = new Map<string, 'enabled' | 'dismissed'>();
    private pageSizes = new Map<string, Map<number, number>>();
    private averagePageSizes = new Map<string, number>();

    public subscribeLowBandwidth = (listener: () => void): (() => void) => {
        this.lowBandwidthListeners.add(listener);
        return () => { this.lowBandwidthListeners.delete(listener); };
    };

    public subscribeLowBandwidthInvalidation = (listener: () => void): (() => void) => {
        this.lowBandwidthInvalidationListeners.add(listener);
        return () => { this.lowBandwidthInvalidationListeners.delete(listener); };
    };

    public getLowBandwidthPreferences = () => this.lowBandwidthPreferences;

    public isActiveBookTemporaryLowBandwidth = (): boolean =>
        Boolean(this.activeBookId && this.lowBandwidthSession.get(this.activeBookId) === 'enabled');

    private isEffectiveLowBandwidth(bookId: string): boolean {
        if (this.lowBandwidthSession.get(bookId) === 'enabled') return true;
        return Boolean(this.lowBandwidthPreferences?.lowBandwidthEffective);
    }

    private locationOrigin(): string {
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

    private applyLowBandwidthPreferences(preferences: LowBandwidthPreferences, forceInvalidate = false) {
        const hadPrevious = this.lowBandwidthPreferences !== null;
        const effectiveChanged = hadPrevious &&
            this.lowBandwidthPreferences!.lowBandwidthEffective !== preferences.lowBandwidthEffective;
        const initialEnabled = !hadPrevious && preferences.lowBandwidthEffective;
        if (effectiveChanged || forceInvalidate) {
            this.lowBandwidthRevision++;
            this.clearWarmPage(true);
        }
        this.lowBandwidthPreferences = preferences;
        this.lowBandwidthListeners.forEach((listener) => listener());
        if (effectiveChanged || forceInvalidate || initialEnabled) {
            this.notifyLowBandwidthInvalidation();
        }
    }

    private async refreshLowBandwidth() {
        if (this.lowBandwidthSaving || this.identityMismatch) return;
        const previous = this.lowBandwidthPreferences;
        try {
            const { preferences, user } = await komgaFetch<{ preferences?: LowBandwidthPreferences; user?: { id?: string } }>(
                '/admin/api/me',
            );
            const userId = await this.ensureUserContext();
            if (!userId || this.identityMismatch || user?.id !== userId) return;
            if (preferences && !this.lowBandwidthSaving && this.lowBandwidthPreferences === previous) {
                this.applyLowBandwidthPreferences(preferences);
            }
        } catch {
            // Individual image requests still use the server-side account policy.
        }
    }

    public async saveLowBandwidth(value: boolean) {
        if (this.lowBandwidthSaving) return;
        this.lowBandwidthSaving = true;
        try {
            const id = await this.ensureUserContext();
            if (!id || this.identityMismatch) throw new Error('请重新打开阅读器后再试');
            const { preferences } = await komgaFetch<{ preferences: LowBandwidthPreferences }>(
                '/admin/api/me/preferences', {
                    method: 'PUT',
                    headers: this.userBoundHeaders(),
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
        return !this.identityMismatch && this.lowBandwidthPreferences?.lowBandwidthEffective === false &&
            !this.lowBandwidthSession.has(bookId);
    }

    public setLowBandwidthSession(bookId: string, enabled: boolean) {
        if (!this.allowLowBandwidthPrompt(bookId)) return;
        this.lowBandwidthSession.set(bookId, enabled ? 'enabled' : 'dismissed');
        if (enabled) {
            this.clearWarmPage(true);
        }
        this.lowBandwidthListeners.forEach((listener) => listener());
        if (enabled) {
            this.notifyLowBandwidthInvalidation();
        }
    }

    public readerPageURL(src: string, bookId: string): string {
        const url = new URL(src, this.locationOrigin());
        if (this.currentUserId) {
            url.searchParams.set('u', this.currentUserId);
        }
        if (this.isEffectiveLowBandwidth(bookId)) {
            url.searchParams.set('low_bw', '1');
        } else {
            url.searchParams.delete('low_bw');
        }
        url.searchParams.delete('reader_bw_revision');
        return url.href;
    }

    public observedPageSize(bookId: string, page: number): number {
        const size = this.pageSizes.get(bookId)?.get(page);
        if (size) return size;
        return this.averagePageSizes.get(bookId) ?? 0;
    }

    private readStoredEntryOrigin(): ReaderEntryOrigin | null {
        try {
            const saved = JSON.parse(sessionStorage.getItem(READER_ENTRY_ORIGIN_KEY) ?? 'null') as
                Partial<ReaderEntryOrigin> | null;
            if (saved && typeof saved.pathname === 'string' && saved.pathname.startsWith('/') &&
                isReaderEntryPath(saved.pathname)) {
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
        const navType = typeof performance !== 'undefined' && typeof performance.getEntriesByType === 'function'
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
            // A brand-new tab opened from a shelf page starts with history.length 1.
            // Remember that, so a later in-reader navigation to settings cannot make
            // the reader believe a real shelf page sits in front of it.
            entry.canGoBack = restoring && stored && this.matchesPathname(stored.pathname, entry.pathname)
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
            // A fresh navigation without a referrer (for example a URL pasted into the
            // address bar) must never inherit the previous tab's stale origin. INVARIANT(§6.3, §6.6)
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
            // Returning via browser Back to a React Router entry without our hash tag
            // lands back on the base reader document with zero open hash fragments.
            this.hashDepth = 0;
        }
    }

    private onHashChange(): void {
        this.syncHashDepthFromHistory();
        const marked = this.hashDepth;
        const state = window.history?.state;
        if (state && typeof state.idx === 'number' && !window.location?.hash && typeof state.__fk115HashDepth !== 'number') {
            this.hashDepth = 0;
            this.tagHistoryDepth();
            return;
        }
        // An entry we have not tagged yet is a new same-document push (for example a
        // chapter anchor or a settings sheet): account for it as one more step back.
        if (!state || typeof state.__fk115HashDepth !== 'number') {
            this.hashDepth = marked + 1;
            this.tagHistoryDepth();
        }
    }

    private stepsToEntryOrigin(): number {
        return this.readerHistoryDepth() + 1 + this.hashDepth;
    }

    private canGoBackToEntryOrigin(stepsBack: number): boolean {
        return Boolean(this.entryOrigin) && this.entryOrigin!.canGoBack !== false &&
            typeof window.history?.go === 'function' && (window.history?.length ?? 0) > stepsBack;
    }

    private navigationIndex(): number | null {
        const navigation = (window as unknown as {
            navigation?: { currentEntry?: { index?: number } };
        }).navigation;
        const index = navigation?.currentEntry?.index;
        return typeof index === 'number' && Number.isSafeInteger(index) && index >= 0 ? index : null;
    }

    private findEntryBackTarget(): { stepsBack: number; pathname: string } | null {
        if (!this.entryOrigin) return null;
        const navigation = (window as unknown as {
            navigation?: {
                entries?: () => Array<{ url?: string | null } | null | undefined>;
            };
        }).navigation;
        const index = this.navigationIndex();
        if (index === null || !navigation || typeof navigation.entries !== 'function') return null;
        let entries: Array<{ url?: string | null } | null | undefined>;
        try {
            entries = navigation.entries();
        } catch {
            return null;
        }
        const origin = window.location?.origin;
        for (let i = index - 1; i >= 0; i--) {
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
            // Skip every reader entry, including #hash chapter/settings snapshots, so
            // a single traversal lands on the real shelf page behind them.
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
        if (!this.currentUserId || this.identityMismatch) return;
        if (this.incognito) {
            // Incognito readers must not leak the book, series or page into session storage. INVARIANT(§6.3)
            try {
                sessionStorage.removeItem(WEB_READER_RETURN_KEY);
            } catch {
                // Nothing to clear when storage is unavailable.
            }
            return;
        }
        const seriesId = fallbackSeriesId || this.activeSeriesId || '';
        const bookId = this.activeBookId || '';
        const chapter = this.activeChapterId !== null ? this.chaptersById.get(this.activeChapterId) : undefined;
        const hint: {
            userId: string;
            seriesId: string;
            bookId: string;
            ts: number;
            entryPathname: string;
            syncPending: boolean;
            progress?: { bookId: string; page: number; total: number; completed: boolean }[];
        } = {
            userId: this.currentUserId,
            seriesId,
            bookId,
            ts: Date.now(),
            entryPathname: this.entryOrigin?.pathname || '',
            syncPending: Boolean(syncPending),
        };
        if (chapter && chapter.pageCount > 0) {
            hint.progress = [{
                bookId: chapter.bookId,
                page: chapter.lastPageRead + 1,
                total: chapter.pageCount,
                completed: chapter.isRead,
            }];
        }
        try {
            sessionStorage.setItem(WEB_READER_RETURN_KEY, JSON.stringify(hint));
        } catch {
            // Returning without the hint still refreshes the shelf on its own.
        }
        this.returnHintWritten = true;
    }

    private notifyProgressDrained(write: ProgressWrite): void {
        const waiters = write.drainWaiters;
        write.drainWaiters = undefined;
        if (!waiters) return;
        waiters.forEach((resolve) => {
            try {
                resolve();
            } catch {
                // A broken waiter must never interrupt the progress queue.
            }
        });
    }

    private hasUnconfirmedProgress(): boolean {
        for (const write of this.progressWrites.values()) {
            if (write.inFlight || write.pending !== undefined) return true;
        }
        return false;
    }

    public async flushAllProgressAndWait(timeoutMs = 400): Promise<boolean> {
        this.flushAllProgress(false);
        const registrations: Array<{ write: ProgressWrite; resolve: () => void }> = [];
        const waits: Promise<void>[] = [];
        this.progressWrites.forEach((write) => {
            if (!write.inFlight && (!write.pending || !write.ready)) return;
            waits.push(new Promise<void>((resolve) => {
                const wrapped = () => resolve();
                if (!write.drainWaiters) write.drainWaiters = new Set();
                write.drainWaiters.add(wrapped);
                registrations.push({ write, resolve: wrapped });
            }));
        });
        if (waits.length === 0) return this.hasUnconfirmedProgress();
        let timer: ReturnType<typeof setTimeout> | undefined;
        const timedOut = await Promise.race([
            Promise.allSettled(waits).then(() => false),
            new Promise<boolean>((resolve) => {
                timer = setTimeout(() => resolve(true), timeoutMs);
            }),
        ]);
        if (timer) clearTimeout(timer);
        if (timedOut) {
            registrations.forEach(({ write, resolve }) => {
                write.drainWaiters?.delete(resolve);
            });
        }
        return timedOut || this.hasUnconfirmedProgress();
    }

    private startExitWatchdog(delayMs = 700): void {
        const pending = this.pendingExit;
        if (!pending) return;
        if (pending.timer) clearTimeout(pending.timer);
        pending.timer = setTimeout(() => this.onExitWatchdog(), delayMs);
    }

    private onExitWatchdog(): void {
        const pending = this.pendingExit;
        if (!pending || this.isUnloading) return;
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
        // A replace can still be cancelled by beforeunload; keep a watchdog that
        // only unlocks in that case instead of retrying forever.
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
        // The traversal only consumed in-document #hash entries and never left the
        // reader. Drop the pending state and replace straight to the shelf instead. INVARIANT(§6.6)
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
        const sid = fallbackSeriesId || this.activeSeriesId || undefined;
        const timedOut = await this.flushAllProgressAndWait(400);
        this.writeReaderReturnHint(sid, timedOut);
        this.navigateExit(sid ? `/series/${encodeURIComponent(sid)}` : '/');
    }

    public async exitToSeries(seriesId?: string): Promise<void> {
        if (this.exitInFlight) return;
        this.exitInFlight = true;
        const sid = seriesId || this.activeSeriesId || undefined;
        const target = sid ? `/series/${encodeURIComponent(sid)}` : '/';
        const timedOut = await this.flushAllProgressAndWait(400);
        this.writeReaderReturnHint(sid, timedOut);
        this.navigateExit(target, target);
    }

    public exitFromStandaloneSettings(fallbackPath: string): void {
        if (this.exitInFlight) return;
        this.exitInFlight = true;
        const target = fallbackPath || '/';
        this.navigateExit(target, target);
    }

    constructor() {
        this.cleanupLegacySeriesMapStorage();
        this.captureEntryOrigin();
        try {
            const depth = window.history?.state?.__fk115HashDepth;
            this.hashDepth = typeof depth === 'number' && Number.isSafeInteger(depth) && depth >= 0 ? depth : 0;
            this.tagHistoryDepth();
        } catch {
            // History state may be unavailable in restricted contexts.
        }
        this.lowBandwidthInitPromise = this.refreshLowBandwidth();
        window.addEventListener('hashchange', () => this.onHashChange());
        window.addEventListener('popstate', () => this.onPopState());
        window.addEventListener('pagehide', () => {
            this.isUnloading = true;
            this.clearWarmPage(true);
            if (this.pendingExit?.timer) clearTimeout(this.pendingExit.timer);
            if (!this.returnHintWritten) this.writeReaderReturnHint(undefined, this.hasUnconfirmedProgress());
            this.flushAllProgress(true, true);
        });
        window.addEventListener('beforeunload', () => {
            if (this.pendingExit) {
                this.pendingExit.beforeunloadFired = true;
                if (this.pendingExit.timer) clearTimeout(this.pendingExit.timer);
                // A synchronous confirm dialog blocks the event loop; once it is
                // dismissed, unlock shortly after unless the real unload starts.
                this.pendingExit.timer = setTimeout(() => {
                    if (!this.isUnloading) {
                        this.pendingExit = null;
                        this.exitInFlight = false;
                    }
                }, 150);
            }
            this.flushAllProgress(true, false);
        });
        window.addEventListener('pageshow', (e) => {
            this.isUnloading = false;
            this.clearPendingExit();
            if (e.persisted) {
                void this.refreshLowBandwidth();
                void this.refreshReaderMetadata();
            }
        });
        window.addEventListener('online', () => {
            void this.refreshReaderMetadata().then(() => this.flushAllProgress());
        });
        document.addEventListener('visibilitychange', () => {
            if (document.hidden) {
                this.flushAllProgress();
            } else {
                void this.refreshLowBandwidth();
                void this.refreshReaderMetadata();
            }
        });
    }

    // Transient in-memory seriesId <-> mangaId map only; never persist fk115_reader_series_map_v2 to localStorage. INVARIANT(§6.6)
    private getOrCreateMangaId(seriesId: string): number {
        const existing = this.seriesToMangaId.get(seriesId);
        if (existing !== undefined) return existing;
        const assigned = this.nextMangaId++;
        this.seriesToMangaId.set(seriesId, assigned);
        this.mangaIdToSeries.set(assigned, seriesId);
        return assigned;
    }

    private canonicalizeSeriesId(seriesId: string): string {
        return this.seriesIdAliases.get(seriesId) ?? seriesId;
    }

    private canonicalizeBookId(bookId: string): string {
        return this.bookIdAliases.get(bookId) ?? bookId;
    }

    public resolveMemoryIds(seriesId: string, bookId: string): { mangaId: number; chapterSourceOrder: number } | null {
        if (!seriesId || !bookId) return null;
        const canonicalSeriesId = this.canonicalizeSeriesId(seriesId);
        const canonicalBookId = this.canonicalizeBookId(bookId);
        const chapterId = this.bookKeyToChapterId.get(`${canonicalSeriesId}::${canonicalBookId}`);
        if (chapterId === undefined) return null;
        const chapter = this.chaptersById.get(chapterId);
        if (!chapter) return null;
        return {
            mangaId: chapter.mangaId,
            chapterSourceOrder: chapter.sourceOrder,
        };
    }

    public resolveCanonicalRoute(seriesId: string, bookId: string): { seriesId: string; bookId: string } | null {
        if (!seriesId || !bookId) return null;
        const canonicalSeriesId = this.canonicalizeSeriesId(seriesId);
        const canonicalBookId = this.canonicalizeBookId(bookId);
        const chapterId = this.bookKeyToChapterId.get(`${canonicalSeriesId}::${canonicalBookId}`);
        if (chapterId === undefined) return null;
        const chapter = this.chaptersById.get(chapterId);
        if (!chapter) return null;
        const bundle = this.bundles.get(chapter.mangaId);
        if (!bundle || !bundle.chaptersDesc.some((c) => c.bookId === chapter.bookId)) return null;
        return {
            seriesId: chapter.seriesId,
            bookId: chapter.bookId,
        };
    }

    public resolveBookRoute(mangaId: number, chapterSourceOrder: number): { seriesId: string; bookId: string } | null {
        if (!Number.isSafeInteger(mangaId) || !Number.isSafeInteger(chapterSourceOrder)) return null;
        const chapter = this.chaptersByMangaOrder.get(mangaId)?.get(chapterSourceOrder);
        if (!chapter) return null;
        return {
            seriesId: chapter.seriesId,
            bookId: chapter.bookId,
        };
    }

    public getSeriesIdForManga(mangaId: number): string | undefined {
        return this.mangaIdToSeries.get(mangaId);
    }

    public getBookIdForChapter(chapterId: number): string | undefined {
        return this.chaptersById.get(chapterId)?.bookId;
    }

    public getActiveBookId(): string | null {
        return this.activeBookId;
    }

    public getSeriesAutoWebtoonPolicy(mangaId: number): SeriesAutoWebtoonPolicy {
        const series = this.bundles.get(mangaId)?.series;
        const raw = String(series?.metadata?.readingDirection ?? '').trim().toUpperCase();
        const dir = raw === 'RIGHT_TO_LEFT' || raw === 'LEFT_TO_RIGHT' || raw === 'VERTICAL' || raw === 'WEBTOON'
            ? raw : '';
        return {
            readingDirection: dir,
            forceWebtoon: dir === 'WEBTOON',
            suppressAutoWebtoon: dir === 'RIGHT_TO_LEFT' || dir === 'LEFT_TO_RIGHT' || dir === 'VERTICAL',
        };
    }

    public subscribeChapterDirection = (listener: () => void): (() => void) => {
        this.chapterDirectionListeners.add(listener);
        return () => { this.chapterDirectionListeners.delete(listener); };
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
        if (changed) {
            this.notifyChapterDirectionListeners();
        }
    }

    public getChapterReadingDirectionHint(chapterId?: number): ReadingDirectionHint {
        const targetId = chapterId ?? this.activeChapterId ?? undefined;
        if (targetId === undefined) return '';
        const chap = this.chaptersById.get(targetId);
        if (!chap) return '';
        return chap.readingDirectionHint || this.bookReadingDirectionHints.get(chap.bookId) || '';
    }

    public resolveEffectiveReadingDirection(mangaId: number, chapterId?: number): KomgaReadingDirection {
        const bundle = this.bundles.get(mangaId);
        const meta = bundle?.series?.metadata;
        const rawSeriesDir = String(meta?.readingDirection ?? '').trim().toUpperCase();
        const seriesDir: KomgaReadingDirection =
            rawSeriesDir === 'RIGHT_TO_LEFT' || rawSeriesDir === 'LEFT_TO_RIGHT' ||
            rawSeriesDir === 'VERTICAL' || rawSeriesDir === 'WEBTOON'
                ? rawSeriesDir
                : '';
        if (meta?.readingDirectionLock && (seriesDir === 'LEFT_TO_RIGHT' || seriesDir === 'RIGHT_TO_LEFT')) {
            return seriesDir;
        }
        const hint = this.getChapterReadingDirectionHint(chapterId);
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
                const fileDownloadUrl = apiErr.fileDownloadUrl || chap?.fileDownloadUrl ||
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
        return chap.epubLayout === 'reflow' || chap.epubLayout === 'drm' ||
            this.chapterEPUBErrors.has(chap.chapterId) ||
            this.unsupportedEPUBBooks.has(chap.bookId);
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
            const after = bundle.chaptersDesc
                .filter((c) => c.sourceOrder > chap.sourceOrder)
                .sort((a, b) => a.sourceOrder - b.sourceOrder);
            return after.find((c) => !this.isKnownUnsupportedChapter(c));
        };

        let bundle = this.bundles.get(chap.mangaId);
        const localCandidate = pickFromBundle(bundle);
        if (localCandidate) {
            return toTarget(localCandidate);
        }

        let cursorBookId = chap.bookId;
        const visited = new Set<string>([cursorBookId]);
        let nextBook: KomgaBookDTO | undefined;
        for (let hop = 0; hop < 20; hop += 1) {
            let candidate: KomgaBookDTO | undefined;
            try {
                candidate = await komgaFetch<KomgaBookDTO>(
                    `/api/v1/books/${encodeURIComponent(cursorBookId)}/next`,
                    { headers: this.userBoundHeaders() },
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
            const mergedDesc = [...synthesized.chaptersDesc, ...bundle.chaptersDesc]
                .sort((a, b) => b.sourceOrder - a.sourceOrder);
            const merged: SeriesBundle = { ...bundle, chaptersDesc: mergedDesc };
            const orderMap = new Map<number, ChapterRecord>();
            for (const rec of mergedDesc) {
                orderMap.set(rec.sourceOrder, rec);
            }
            this.chaptersByMangaOrder.set(bundle.mangaId, orderMap);
            this.bundles.set(bundle.mangaId, merged);
            this.onChapterListRefreshed?.(merged.mangaId, this.buildChaptersGql(merged));
            const added = merged.chaptersDesc.find((c) => c.bookId === nextBook!.id);
            if (added) return toTarget(added);
        }
        return null;
    }

    public isAutoWebtoonDetected(mangaId: number): boolean {
        const seriesId = this.mangaIdToSeries.get(mangaId);
        if (!seriesId) return false;
        return this.readSeriesMeta(seriesId).fk115_autoWebtoonDetected === '1';
    }

    public markAutoWebtoonDetected(mangaId: number): void {
        if (this.identityMismatch || !this.currentUserId) return;
        const seriesId = this.mangaIdToSeries.get(mangaId);
        if (!seriesId) return;
        const storageKey = this.seriesMetaKey(seriesId);
        if (!storageKey) return;
        const metaMap = this.readSeriesMeta(seriesId);
        if (metaMap.fk115_autoWebtoonDetected === '1') return;
        this.applyReaderMeta(storageKey, { ...metaMap, fk115_autoWebtoonDetected: '1' });
    }

    private pendingMetaKey(): string {
        return `${PENDING_META_KEY}:u:${this.currentUserId}`;
    }

    private readPendingMeta(): PendingMeta {
        return readJSONStorageWithLegacy<PendingMeta>(this.pendingMetaKey(), null, {});
    }

    private async refreshReaderMetadata(): Promise<void> {
        await this.revalidateUserContext();
        await this.ensureClientSettingsSynced(true);
    }

    private async ensureClientSettingsSynced(refresh = false): Promise<void> {
        if (this.identityMismatch) return;
        if (this.clientSettingsSyncPromise) return this.clientSettingsSyncPromise;
        if (this.clientSettingsLoaded && !refresh) return;
        this.clientSettingsSyncPromise = this.loadAndFlushClientSettings();
        try {
            return await this.clientSettingsSyncPromise;
        } finally {
            this.clientSettingsSyncPromise = null;
        }
    }

    private async loadAndFlushClientSettings(): Promise<void> {
        try {
            const remote = await komgaFetch<ClientSettings>(
                '/api/v1/client-settings/user/list',
                { cache: 'no-store' },
                this.ensureUserContext(),
            );
            if (this.identityMismatch) return;
            const headers = this.userBoundHeaders();

            const pending = this.readPendingMeta();
            const globalMeta = parseClientMeta(remote?.[GLOBAL_META_SETTING_KEY]?.value) ?? {};
            applyMetaChanges(globalMeta, pending[GLOBAL_META_SETTING_KEY] ?? {});
            const globalKeys = this.applyReaderMeta(this.globalMetaKey(), globalMeta);
            const mangaIds: number[] = [];

            // Include cached series that were removed entirely on another device.
            const prefix = this.seriesMetaKey('');
            const seriesKeys = new Set([...Object.keys(remote ?? {}), ...Object.keys(pending)]);
            for (const key of this.appliedReaderMetadata.keys()) {
                if (key.startsWith(prefix)) {
                    seriesKeys.add(SERIES_META_SETTING_PREFIX + key.slice(prefix.length));
                }
            }
            for (let i = 0; i < localStorage.length; i += 1) {
                const key = localStorage.key(i);
                if (key?.startsWith(prefix)) seriesKeys.add(SERIES_META_SETTING_PREFIX + key.slice(prefix.length));
            }
            for (const key of seriesKeys) {
                if (!key.startsWith(SERIES_META_SETTING_PREFIX)) continue;
                const sid = key.slice(SERIES_META_SETTING_PREFIX.length);
                if (!sid) continue;
                const storageKey = this.seriesMetaKey(sid);
                const local = readJSONStorageWithLegacy<Record<string, string>>(
                    storageKey,
                    this.isPrimaryAdmin() ? `${LEGACY_SERIES_META_PREFIX}${sid}` : null,
                    {},
                );
                const meta = filterSeriesMeta(parseClientMeta(remote[key]?.value) ?? {}, false);
                applyMetaChanges(meta, pending[key] ?? {});
                const changedKeys = this.applyReaderMeta(storageKey, { ...meta, ...filterSeriesMeta(local, true) });
                const mangaId = this.seriesToMangaId.get(sid);
                if (changedKeys.length > 0 && mangaId !== undefined) {
                    mangaIds.push(mangaId);
                }
            }
            this.clientSettingsLoaded = true;
            if (globalKeys.length > 0 || mangaIds.length > 0) {
                this.onReaderMetadataRefreshed?.(globalKeys, mangaIds);
            }

            await Promise.all(Object.entries(pending).map(async ([key, changes]) => {
                try {
                    await komgaFetch('/api/v1/client-settings/user', {
                        method: 'PATCH',
                        headers,
                        keepalive: true,
                        body: JSON.stringify({ [key]: { changes } }),
                    });
                    this.acknowledgeMetaChanges(key, changes);
                } catch {
                    // Keep the field changes for the next foreground sync or edit.
                }
            }));
        } catch {
            // The last local view and unsent edits stay usable offline.
        }
    }

    private readReaderMeta(storageKey: string, legacyKey: string | null = null): ReaderMeta {
        if (!storageKey) {
            return {};
        }
        const applied = this.appliedReaderMetadata.get(storageKey);
        if (applied) {
            return applied;
        }
        const local = readJSONStorageWithLegacy<ReaderMeta>(storageKey, legacyKey, {});
        this.appliedReaderMetadata.set(storageKey, local);
        return local;
    }

    private applyReaderMeta(storageKey: string, meta: ReaderMeta): string[] {
        const changedKeys = changedMetaKeys(this.readReaderMeta(storageKey), meta);
        if (changedKeys.length > 0) {
            this.appliedReaderMetadata.set(storageKey, meta);
        }
        const stored = readJSONStorageWithLegacy<ReaderMeta | undefined>(storageKey, null, undefined);
        if (!stored || changedMetaKeys(stored, meta).length > 0) {
            writeJSONStorage(storageKey, meta);
        }
        return changedKeys;
    }

    private readGlobalMeta(): ReaderMeta {
        return this.readReaderMeta(this.globalMetaKey(), this.isPrimaryAdmin() ? LEGACY_GLOBAL_META_KEY : null);
    }

    private readSeriesMeta(seriesId: string): ReaderMeta {
        return this.readReaderMeta(
            this.seriesMetaKey(seriesId),
            this.isPrimaryAdmin() ? `${LEGACY_SERIES_META_PREFIX}${seriesId}` : null,
        );
    }

    public getGlobalMetadata(key: string) {
        const meta = this.readGlobalMeta();
        return {
            meta: Object.prototype.hasOwnProperty.call(meta, key)
                ? { __typename: 'GlobalMetaType', key, value: meta[key] }
                : null,
        };
    }

    public getGlobalMetadatas() {
        const nodes = Object.entries(this.readGlobalMeta()).map(([key, value]) => ({
            __typename: 'GlobalMetaType', key, value,
        }));
        return {
            metas: {
                __typename: 'GlobalMetaNodeList',
                nodes,
                pageInfo: {
                    __typename: 'PageInfo',
                    endCursor: null,
                    hasNextPage: false,
                    hasPreviousPage: false,
                    startCursor: null,
                },
                totalCount: nodes.length,
            },
        };
    }

    public getMangaMeta(mangaId: number) {
        const seriesId = this.mangaIdToSeries.get(mangaId) ?? String(mangaId);
        return Object.entries(this.readSeriesMeta(seriesId)).map(([key, value]) => ({
            __typename: 'MangaMetaType', mangaId, key, value,
        }));
    }

    private acknowledgeMetaChanges(key: string, sent: MetaChanges): void {
        const pending = this.readPendingMeta();
        const current = pending[key];
        if (!current) return;
        for (const [field, value] of Object.entries(sent)) {
            if (current[field] === value) delete current[field];
        }
        if (Object.keys(current).length === 0) delete pending[key];
        writeJSONStorage(this.pendingMetaKey(), pending);
    }

    private async syncClientSettings(edits: PendingMeta): Promise<void> {
        if (!this.currentUserId || this.identityMismatch || Object.keys(edits).length === 0) return;
        const pending = this.readPendingMeta();
        for (const [key, changes] of Object.entries(edits)) {
            pending[key] = { ...pending[key], ...changes };
        }
        writeJSONStorage(this.pendingMetaKey(), pending);
        await this.clientSettingsSyncPromise;
        // If an earlier request was in flight, it may already have sent these edits.
        if (Object.keys(this.readPendingMeta()).length > 0) await this.ensureClientSettingsSynced(true);
    }

    private async fetchBookPages(bookId: string, init?: RequestInit, expectedUser?: Promise<string>): Promise<BookPagesResult> {
        const resp = await komgaResponse(`/api/v1/books/${encodeURIComponent(bookId)}/pages`, init, expectedUser);
        const readingDirectionHint = normalizeReadingDirectionHint(resp.headers.get('X-FK115-Reading-Direction'));
        const pages = await resp.json() as KomgaPage[];
        this.unsupportedEPUBBooks.delete(bookId);
        if (readingDirectionHint) {
            this.recordBookReadingDirectionHint(bookId, readingDirectionHint);
        }
        return { pages, readingDirectionHint };
    }

    public async prepareEntry(
        seriesId: string,
        bookId: string,
        pageOneBased?: number,
        incognito = false,
    ): Promise<{ mangaId: number; sourceOrder: number; canonicalSeriesId: string; canonicalBookId: string }> {
        if (incognito && !this.incognito) {
            this.flushAllProgress();
            this.incognito = true;
        }
        const user = this.ensureUserContext();
        const settings = this.ensureClientSettingsSynced();
        const seriesPath = `/api/v1/series/${encodeURIComponent(seriesId)}`;
        const bookPath = `/api/v1/books/${encodeURIComponent(bookId)}`;
        const seriesRequest = komgaFetch<KomgaSeriesDTO>(seriesPath, undefined, user);
        const bookRequest = komgaResponse(bookPath, undefined, user).then(async (resp) => {
            this.observeResponseClock(resp);
            const headerDir = normalizeReadingDirectionHint(resp.headers.get('X-FK115-Reading-Direction'));
            const dto = await resp.json() as KomgaBookDTO;
            if (dto.id && dto.id !== bookId) {
                this.bookIdAliases.set(bookId, dto.id);
            }
            if (dto.seriesId && dto.seriesId !== seriesId) {
                this.seriesIdAliases.set(seriesId, dto.seriesId);
            }
            this.recordBookReadingDirectionHint(dto.id || bookId, dto.readingDirectionHint || headerDir);
            this.recordBookServerBaseline(dto, resp);
            this.reconcileLocalPendingProgressWithBook(dto, resp);
            return dto;
        });
        const pages = this.fetchBookPages(bookId, undefined, user);
        this.entryPages.set(bookId, pages);
        // The viewer handles an encrypted archive or unsupported EPUB once mounted.
        void pages.catch(() => {});
        this.clearWarmPage(true);
        if (pageOneBased !== undefined && Number.isSafeInteger(pageOneBased) && pageOneBased >= 1 &&
            !this.encryptedBooks.has(bookId) && !this.unsupportedEPUBBooks.has(bookId)) {
            this.warmInitialPage(bookId, bookPath, pageOneBased, user);
        }

        const [series, initialBook] = await Promise.all([
            seriesRequest, bookRequest, settings, this.lowBandwidthInitPromise,
        ]);
        const canonicalSeriesId = series?.id || seriesId;
        const initialCanonicalBookId = initialBook?.id || bookId;
        // Validate against canonical response IDs so legacy/lowercase entry URLs resolve seamlessly. INVARIANT(§6.6)
        if (this.identityMismatch || !canonicalSeriesId || !initialCanonicalBookId || initialBook.seriesId !== canonicalSeriesId) {
            throw new Error('未找到该系列下的漫画卷');
        }
        await this.progressReplay;
        const canonicalBookPath = `/api/v1/books/${encodeURIComponent(initialCanonicalBookId)}`;
        const resolvedBook = (this.replayedBooks.has(initialCanonicalBookId) || this.replayedBooks.has(bookId))
            ? await komgaFetch<KomgaBookDTO>(
                canonicalBookPath,
                { headers: { ...this.userBoundHeaders(), 'X-FK115-Reader-Boot': '1' } },
                undefined,
                (resp) => this.observeResponseClock(resp),
            )
            : initialBook;
        const canonicalBookId = resolvedBook?.id || initialCanonicalBookId;
        if (canonicalSeriesId !== seriesId) {
            this.seriesIdAliases.set(seriesId, canonicalSeriesId);
        }
        if (canonicalBookId !== bookId) {
            this.bookIdAliases.set(bookId, canonicalBookId);
            if (this.entryPages.get(bookId) === pages) {
                this.entryPages.delete(bookId);
            }
            this.entryPages.set(canonicalBookId, pages);
            if (this.warmPage && this.warmPage.bookId === bookId) {
                this.warmPage.bookId = canonicalBookId;
                this.warmPage.pathname = `/api/v1/books/${encodeURIComponent(canonicalBookId)}/pages/${this.warmPage.page}`;
            }
            const legacyHint = this.bookReadingDirectionHints.get(bookId);
            if (legacyHint) {
                this.recordBookReadingDirectionHint(canonicalBookId, legacyHint);
            }
        }
        const mangaId = this.getOrCreateMangaId(canonicalSeriesId);
        const resolvedOrder = typeof resolvedBook.readerSourceOrder === 'number' && resolvedBook.readerSourceOrder >= 1
            ? resolvedBook.readerSourceOrder
            : initialBook.readerSourceOrder;
        const order = Math.max(1, resolvedOrder ?? 1);
        const bundle = this.buildSeriesBundle(series, [resolvedBook], order);
        const found = bundle.chaptersDesc.find((chapter) => chapter.bookId === canonicalBookId)!;
        const bookChanged = this.activeBookId !== canonicalBookId;
        this.activeSeriesId = canonicalSeriesId;
        this.activeBookId = canonicalBookId;
        this.activeChapterId = found.chapterId;
        if (bookChanged && this.lowBandwidthSession.size > 0) {
            this.lowBandwidthListeners.forEach((listener) => listener());
        }
        if (pageOneBased !== undefined && Number.isSafeInteger(pageOneBased) && pageOneBased >= 1) {
            found.lastPageRead = pageOneBased - 1;
            this.livePages.delete(found.chapterId);
        }

        if ((series.booksCount ?? 2) > 1) {
            void this.prefetchAdjacentAndChapters(bundle, resolvedBook, order, pages, user);
        }
        return {
            mangaId,
            sourceOrder: found.sourceOrder,
            canonicalSeriesId,
            canonicalBookId,
        };
    }

    private async prefetchAdjacentAndChapters(
        seededBundle: SeriesBundle,
        initialBook: KomgaBookDTO,
        order: number,
        pages: Promise<BookPagesResult>,
        user: Promise<string>,
    ): Promise<void> {
        // Defer non-first-paint neighbor lookups until /pages settles so opening a
        // volume never contends with the page index or initial image on HTTP/1.1. INVARIANT(§6.3)
        await pages.catch(() => undefined);
        if (this.identityMismatch || this.bundles.get(seededBundle.mangaId) !== seededBundle) {
            return;
        }
        const bookPath = `/api/v1/books/${encodeURIComponent(initialBook.id)}`;
        const neighbor = (direction: 'previous' | 'next') =>
            komgaFetch<KomgaBookDTO>(`${bookPath}/${direction}`, undefined, user, (resp) => this.observeResponseClock(resp)).catch(() => undefined);
        const [rawPrevious, rawNext] = await Promise.all([neighbor('previous'), neighbor('next')]);
        if (this.identityMismatch || this.bundles.get(seededBundle.mangaId) !== seededBundle) {
            return;
        }
        await this.progressReplay;
        if (this.identityMismatch || this.bundles.get(seededBundle.mangaId) !== seededBundle) {
            return;
        }
        const refreshIfReplayed = async (book: KomgaBookDTO | undefined): Promise<KomgaBookDTO | undefined> => {
            if (!book || book.seriesId !== seededBundle.seriesId) return undefined;
            if (!this.replayedBooks.has(book.id)) return book;
            try {
                return await komgaFetch<KomgaBookDTO>(`/api/v1/books/${encodeURIComponent(book.id)}`, {
                    headers: this.userBoundHeaders(),
                }, undefined, (resp) => this.observeResponseClock(resp));
            } catch {
                return book;
            }
        };
        const [previous, next] = await Promise.all([
            refreshIfReplayed(rawPrevious),
            refreshIfReplayed(rawNext),
        ]);
        if (this.identityMismatch || this.bundles.get(seededBundle.mangaId) !== seededBundle) {
            return;
        }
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
        if (seededBundle.series.booksCount > books.length) {
            await this.loadFullChapterList(activeBundle);
        }
    }

    private clearWarmPage(abortInFlight = true): void {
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

    private warmInitialPage(bookId: string, bookPath: string, page: number, user: Promise<string>): void {
        this.clearWarmPage(true);
        const pathname = `${bookPath}/pages/${page}`;
        const url = new URL(this.readerPageURL(pathname, bookId), this.locationOrigin());
        const userId = url.searchParams.get('u');
        const lowBandwidth = url.searchParams.get('low_bw');
        const deferredAccountPolicy =
            this.lowBandwidthPreferences === null && this.lowBandwidthSession.get(bookId) !== 'enabled';
        url.searchParams.set('updateProgress', 'false');
        const controller = new AbortController();
        const warm: NonNullable<KomgaBridgeImpl['warmPage']> = {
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

    private scheduleWarmPageRelease(warm: NonNullable<KomgaBridgeImpl['warmPage']>, delayMs = 2000): void {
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
        if (!warm || this.identityMismatch || warm.revision !== this.lowBandwidthRevision) return undefined;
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

    private ensureFullChapterList(mangaId: number): Promise<SeriesBundle | undefined> {
        const existingBundle = this.bundles.get(mangaId);
        if (!existingBundle) return Promise.resolve(undefined);
        if (existingBundle.chaptersDesc.length >= (existingBundle.series.booksCount ?? 0) &&
            existingBundle.chaptersDesc.length > 1) {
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
                    { headers: this.userBoundHeaders() },
                    undefined,
                    (resp) => this.observeResponseClock(resp),
                );
                const latest = this.bundles.get(mangaId);
                if (this.identityMismatch || !latest || !content.length) return latest;
                const full = this.buildSeriesBundle(latest.series, content, 1, latest);
                this.onChapterListRefreshed?.(full.mangaId, this.buildChaptersGql(full));
                return full;
            } catch {
                // The seeded reader and adjacent volumes remain available.
                return this.bundles.get(mangaId);
            }
        })().finally(() => {
            if (this.fullListLoads.get(mangaId) === task) {
                this.fullListLoads.delete(mangaId);
            }
        });
        this.fullListLoads.set(mangaId, task);
        return task;
    }

    private async loadFullChapterList(bundle: SeriesBundle): Promise<void> {
        if (this.identityMismatch || this.bundles.get(bundle.mangaId) !== bundle) return;
        await this.ensureFullChapterList(bundle.mangaId);
    }

    private async loadSeriesBundle(seriesId: string): Promise<SeriesBundle> {
        await this.progressReplay;
        const path = `/api/v1/series/${encodeURIComponent(seriesId)}`;
        const headers = this.userBoundHeaders();
        const [series, { content = [] }] = await Promise.all([
            komgaFetch<KomgaSeriesDTO>(path, { headers }, undefined, (resp) => this.observeResponseClock(resp)),
            komgaFetch<{ content?: KomgaBookDTO[] }>(`${path}/books?unpaged=true&sort=metadata.numberSort,asc`, { headers }, undefined, (resp) => this.observeResponseClock(resp)),
        ]);
        return this.buildSeriesBundle(series, content);
    }

    private buildSeriesBundle(
        series: KomgaSeriesDTO, booksAsc: KomgaBookDTO[], firstOrder = 1, seed?: SeriesBundle,
    ): SeriesBundle {
        const seriesId = series.id;
        const mangaId = this.getOrCreateMangaId(seriesId);
        const seedChapters = new Map(seed?.chaptersDesc.map((chapter) => [chapter.bookId, chapter]));
        const chaptersAsc: ChapterRecord[] = booksAsc.map((b, idx) => {
            const existing = seedChapters.get(b.id);
            const resolvedHint = this.bookReadingDirectionHints.get(b.id) || normalizeReadingDirectionHint(b.readingDirectionHint);
            const resolvedLayout = normalizeEPUBLayout(b.epubLayout);
            const resolvedDownloadUrl = typeof b.fileDownloadUrl === 'string' ? b.fileDownloadUrl.trim() : '';
            const pendingLocal = this.reconcileLocalPendingProgressWithBook(b);
            if (existing) {
                const nextOrder = firstOrder + idx;
                existing.sourceOrder = nextOrder;
                existing.chapterNumber = nextOrder;
                if (resolvedLayout && (existing.epubLayout === '' || existing.epubLayout === 'unknown')) {
                    existing.epubLayout = resolvedLayout;
                }
                if (resolvedHint && !existing.readingDirectionHint) {
                    existing.readingDirectionHint = resolvedHint;
                }
                if (resolvedDownloadUrl && !existing.fileDownloadUrl) {
                    existing.fileDownloadUrl = resolvedDownloadUrl;
                }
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
                if (pendingLocal.deleted) {
                    isRead = false;
                    lastPageRead = 0;
                } else {
                    isRead = Boolean(pendingLocal.completed);
                    lastPageRead = pendingLocal.page > 0 ? Math.max(0, pendingLocal.page - 1) : 0;
                }
            }
            const modifiedMs = b.fileLastModified ? Date.parse(b.fileLastModified) : Date.now();
            const rec: ChapterRecord = {
                chapterId,
                mangaId,
                seriesId,
                bookId: b.id,
                sourceOrder,
                chapterNumber: sourceOrder,
                name: b.metadata?.title || b.name,
                uploadDate: String(Number.isNaN(modifiedMs) ? Date.now() : modifiedMs),
                pageCount: b.media?.pagesCount ?? 0,
                sizeBytes: b.sizeBytes ?? 0,
                isRead,
                lastPageRead,
                isBookmarked: false,
                epubLayout: resolvedLayout,
                readingDirectionHint: resolvedHint,
                fileDownloadUrl: resolvedDownloadUrl,
            };
            this.chaptersById.set(chapterId, rec);
            if (resolvedHint) this.bookReadingDirectionHints.set(b.id, resolvedHint);
            if (rec.pageCount > 0) this.averagePageSizes.set(rec.bookId, rec.sizeBytes / rec.pageCount);
            return rec;
        });

        const chaptersDesc = [...chaptersAsc].reverse();
        const bundle: SeriesBundle = {
            mangaId,
            seriesId,
            series,
            chaptersDesc,
        };
        let orderMap = this.chaptersByMangaOrder.get(mangaId);
        if (!orderMap) {
            orderMap = new Map<number, ChapterRecord>();
            this.chaptersByMangaOrder.set(mangaId, orderMap);
        } else {
            orderMap.clear();
        }
        for (const rec of chaptersAsc) {
            orderMap.set(rec.sourceOrder, rec);
        }
        this.bundles.set(mangaId, bundle);
        return bundle;
    }

    private async ensureBundleByMangaId(mangaId: number): Promise<SeriesBundle> {
        const existing = this.bundles.get(mangaId);
        if (existing) return existing;
        const seriesId = this.mangaIdToSeries.get(mangaId);
        if (!seriesId) {
            throw new Error('未找到对应的漫画系列上下文，请从书架重新打开');
        }
        return this.loadSeriesBundle(seriesId);
    }

    public getLivePage(chapterId: number): number | undefined {
        return this.livePages.get(chapterId);
    }

    public setLivePage(chapterId: number, pageIndex: number): void {
        this.livePages.set(chapterId, pageIndex);
        const chapter = this.chaptersById.get(chapterId);
        if (chapter) {
            const bookChanged = this.activeBookId !== chapter.bookId;
            this.activeSeriesId = chapter.seriesId;
            this.activeBookId = chapter.bookId;
            this.activeChapterId = chapter.chapterId;
            if (this.warmPage) {
                if (this.warmPage.bookId !== chapter.bookId) {
                    this.clearWarmPage(true);
                } else if (this.warmPage.page !== pageIndex + 1) {
                    this.scheduleWarmPageRelease(this.warmPage, 1500);
                }
            }
            if (bookChanged && this.lowBandwidthSession.size > 0) {
                this.lowBandwidthListeners.forEach((listener) => listener());
            }
        }
    }

    public recordViewportPage(chapterId: number, pageIndex: number, endReached: boolean): void {
        const chapter = this.chaptersById.get(chapterId);
        if (!chapter?.pageCount || pageIndex < 0 || pageIndex >= chapter.pageCount) {
            return;
        }

        this.setLivePage(chapterId, pageIndex);
        if (this.incognito || this.identityMismatch || !this.currentUserId) {
            return;
        }

        const lastPageRead = endReached ? chapter.pageCount - 1 : pageIndex;
        const completed = chapter.isRead || lastPageRead === chapter.pageCount - 1;
        if (chapter.lastPageRead === lastPageRead && chapter.isRead === completed) {
            return;
        }

        chapter.lastPageRead = lastPageRead;
        chapter.isRead = completed;
        this.queueProgressWrite(chapter.bookId, { page: lastPageRead + 1, completed }, completed);
    }

    private pendingProgressPrefix(): string {
        return PENDING_PROGRESS_PREFIX + encodeURIComponent(this.currentUserId ?? '') + ':';
    }

    private pendingProgressKey(bookId: string): string {
        return this.pendingProgressPrefix() + encodeURIComponent(bookId);
    }

    private progressWriterKey(): string {
        return PROGRESS_WRITER_PREFIX + encodeURIComponent(this.currentUserId ?? '');
    }

    private loadProgressWriter(): void {
        try {
            const saved = JSON.parse(sessionStorage.getItem(this.progressWriterKey()) ?? 'null');
            if (typeof saved?.id === 'string' && /^[a-f0-9]{32}$/.test(saved.id)
                && Number.isSafeInteger(saved.sequence) && saved.sequence >= 0) {
                this.progressWriter = saved.id;
                this.progressSequence = saved.sequence;
                return;
            }
        } catch {
            // A tab can still write progress when session storage is unavailable.
        }
        this.progressWriter = Array.from(crypto.getRandomValues(new Uint8Array(16)),
            (byte) => byte.toString(16).padStart(2, '0')).join('');
    }

    private localPendingProgressKey(userId = this.currentUserId ?? ''): string {
        return userId ? PENDING_PROGRESS_PREFIX + encodeURIComponent(userId) : '';
    }

    private findChapterByBookId(bookId: string): ChapterRecord | undefined {
        for (const rec of this.chaptersById.values()) {
            if (rec.bookId === bookId) return rec;
        }
        return undefined;
    }

    private getProgressWriterId(): string {
        if (!this.progressWriter && !this.incognito && !this.identityMismatch && this.currentUserId) {
            this.loadProgressWriter();
        }
        return this.progressWriter;
    }

    private readLocalPendingProgressMap(userId = this.currentUserId ?? ''): Record<string, LocalPendingProgressRecord> {
        if (this.incognito || !userId || typeof localStorage === 'undefined' ||
            typeof localStorage.getItem !== 'function') {
            return {};
        }
        const key = this.localPendingProgressKey(userId);
        if (!key) return {};
        try {
            const raw = localStorage.getItem(key);
            if (!raw) return {};
            const parsed: unknown = JSON.parse(raw);
            if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return {};
            const out: Record<string, LocalPendingProgressRecord> = {};
            for (const [bookId, value] of Object.entries(parsed as Record<string, unknown>)) {
                if (isValidLocalPendingRecord(value) && value.bookId === bookId) {
                    out[bookId] = { ...value, writerId: value.writerId.toLowerCase() };
                }
            }
            return out;
        } catch {
            return {};
        }
    }

    private writeLocalPendingProgressMap(
        map: Record<string, LocalPendingProgressRecord>,
        userId = this.currentUserId ?? '',
    ): void {
        if (this.incognito || !userId || typeof localStorage === 'undefined') return;
        const key = this.localPendingProgressKey(userId);
        if (!key) return;
        const entries = Object.entries(map);
        if (entries.length === 0) {
            try {
                if (typeof localStorage.removeItem === 'function') localStorage.removeItem(key);
                else if (typeof localStorage.setItem === 'function') localStorage.setItem(key, '{}');
            } catch {
                // Ignore storage errors.
            }
            return;
        }
        let nextMap = map;
        if (entries.length > MAX_LOCAL_PENDING_PROGRESS) {
            entries.sort(([, a], [, b]) => {
                const timeDiff = Number(b.updatedAt || 0) - Number(a.updatedAt || 0);
                return timeDiff !== 0 ? timeDiff : Number(b.sequence || 0) - Number(a.sequence || 0);
            });
            nextMap = Object.fromEntries(entries.slice(0, MAX_LOCAL_PENDING_PROGRESS));
        }
        try {
            if (typeof localStorage.setItem === 'function') {
                localStorage.setItem(key, JSON.stringify(nextMap));
            }
        } catch {
            // Ignore quota/storage errors.
        }
    }

    private observeResponseClock(resp: Response): void {
        const rawUpdatedAt = resp.headers?.get('X-FK115-Progress-Updated-At');
        const rawDate = resp.headers?.get('Date');
        const serverMs = parseOptionalTimestampMs(rawUpdatedAt) || parseOptionalTimestampMs(rawDate);
        if (serverMs > 0) {
            this.serverClockOffsetMs = Math.round(serverMs - Date.now());
        }
    }

    private updateBookServerBaseline(bookId: string, rawTimestamp?: string | null): void {
        if (!bookId || typeof rawTimestamp !== 'string') return;
        const trimmed = rawTimestamp.trim();
        const nextMs = parseOptionalTimestampMs(trimmed);
        if (!(nextMs > 0)) return;
        const existingMs = parseOptionalTimestampMs(this.bookServerBaselines.get(bookId));
        if (!(existingMs > 0) || nextMs >= existingMs) {
            this.bookServerBaselines.set(bookId, trimmed);
        }
    }

    private resolveProgressClockOffsetMs(entry?: ProgressEntry): number {
        if (typeof entry?.serverClockOffsetMs === 'number' && Number.isFinite(entry.serverClockOffsetMs)) {
            return Math.round(entry.serverClockOffsetMs);
        }
        if (this.serverClockOffsetMs !== null && Number.isFinite(this.serverClockOffsetMs)) {
            return Math.round(this.serverClockOffsetMs);
        }
        return 0;
    }

    private formatCalibratedClientUpdatedAt(entry: ProgressEntry): string | undefined {
        const rawUpdatedAt = Number(entry.updatedAt);
        if (!(rawUpdatedAt > 0) || !Number.isFinite(rawUpdatedAt)) return undefined;
        const calibratedMs = rawUpdatedAt + this.resolveProgressClockOffsetMs(entry);
        if (!isSafeDateMs(calibratedMs)) return undefined;
        return new Date(calibratedMs).toISOString();
    }

    private recordBookServerBaseline(book: KomgaBookDTO, resp?: Response): void {
        if (!book?.id) return;
        if (book.readProgress) {
            const raw = book.readProgress.lastModified || book.readProgress.readDate || '';
            this.updateBookServerBaseline(book.id, raw);
            return;
        }
        const dateMs = parseOptionalTimestampMs(resp?.headers?.get('Date'));
        if (isSafeDateMs(dateMs)) {
            this.updateBookServerBaseline(book.id, new Date(dateMs).toISOString());
            return;
        }
        if (
            !this.bookServerBaselines.has(book.id) &&
            this.serverClockOffsetMs !== null &&
            Number.isFinite(this.serverClockOffsetMs)
        ) {
            const estimatedMs = Date.now() + this.serverClockOffsetMs;
            if (isSafeDateMs(estimatedMs)) {
                this.updateBookServerBaseline(book.id, new Date(estimatedMs).toISOString());
            }
        }
    }

    private advanceBookServerBaselineFromResponse(bookId: string, resp: Response, isReplay: boolean): void {
        if (resp.headers?.get('X-FK115-Progress-Stale')?.trim() === '1') {
            return;
        }
        const headerUpdatedAt = resp.headers?.get('X-FK115-Progress-Updated-At');
        if (parseOptionalTimestampMs(headerUpdatedAt) > 0) {
            this.updateBookServerBaseline(bookId, headerUpdatedAt);
            return;
        }
        if (isReplay) return;
        const dateMs = parseOptionalTimestampMs(resp.headers?.get('Date'));
        if (isSafeDateMs(dateMs)) {
            this.updateBookServerBaseline(bookId, new Date(dateMs).toISOString());
            return;
        }
        if (this.serverClockOffsetMs !== null && Number.isFinite(this.serverClockOffsetMs)) {
            const estimatedMs = Date.now() + this.serverClockOffsetMs;
            if (isSafeDateMs(estimatedMs)) {
                this.updateBookServerBaseline(bookId, new Date(estimatedMs).toISOString());
            }
        }
    }

    private resolvePendingServerMetadata(
        bookId: string,
        entry?: ProgressEntry,
        existing?: LocalPendingProgressRecord,
    ): { serverBaselineUpdatedAt?: string; serverClockOffsetMs?: number } {
        const rawBaseline =
            entry?.serverBaselineUpdatedAt ||
            this.bookServerBaselines.get(bookId) ||
            existing?.serverBaselineUpdatedAt ||
            '';
        const serverBaselineUpdatedAt = parseOptionalTimestampMs(rawBaseline) > 0 ? rawBaseline.trim() : undefined;
        let serverClockOffsetMs: number | undefined;
        if (typeof entry?.serverClockOffsetMs === 'number' && Number.isFinite(entry.serverClockOffsetMs)) {
            serverClockOffsetMs = Math.round(entry.serverClockOffsetMs);
        } else if (this.serverClockOffsetMs !== null && Number.isFinite(this.serverClockOffsetMs)) {
            serverClockOffsetMs = Math.round(this.serverClockOffsetMs);
        } else if (typeof existing?.serverClockOffsetMs === 'number' && Number.isFinite(existing.serverClockOffsetMs)) {
            serverClockOffsetMs = Math.round(existing.serverClockOffsetMs);
        }
        return {
            ...(serverBaselineUpdatedAt ? { serverBaselineUpdatedAt } : {}),
            ...(serverClockOffsetMs !== undefined ? { serverClockOffsetMs } : {}),
        };
    }

    private saveLocalPendingProgress(bookId: string, entry: ProgressEntry): void {
        if (this.incognito || this.identityMismatch || !this.currentUserId) return;
        const writerId = (entry.writerId || this.getProgressWriterId()).toLowerCase();
        if (!/^[a-f0-9]{32}$/.test(writerId)) return;
        const canonicalBookId = this.canonicalizeBookId(bookId);
        const chapter = this.findChapterByBookId(canonicalBookId);
        const map = this.readLocalPendingProgressMap(this.currentUserId);
        const existing = map[canonicalBookId] ?? (canonicalBookId !== bookId ? map[bookId] : undefined);
        if (existing && existing.writerId === writerId && existing.sequence > entry.sequence) {
            return;
        }
        const rawSeriesId = chapter?.seriesId || (canonicalBookId === this.activeBookId ? this.activeSeriesId || '' : '') || existing?.seriesId || '';
        const canonicalSeriesId = this.canonicalizeSeriesId(rawSeriesId);
        const totalPages = chapter?.pageCount || existing?.totalPages || 0;
        const updatedAt = entry.isReplay && Number(entry.updatedAt) > 0 ? Number(entry.updatedAt) : Date.now();
        const serverMeta = this.resolvePendingServerMetadata(canonicalBookId, entry, existing);
        if (canonicalBookId !== bookId && map[bookId]) {
            delete map[bookId];
        }
        map[canonicalBookId] = {
            bookId: canonicalBookId,
            seriesId: canonicalSeriesId,
            page: entry.payload ? entry.payload.page : 0,
            totalPages,
            completed: entry.payload ? Boolean(entry.payload.completed) : false,
            writerId,
            sequence: entry.sequence,
            updatedAt,
            ...serverMeta,
            ...(entry.payload === null ? { deleted: true } : {}),
        };
        this.writeLocalPendingProgressMap(map, this.currentUserId);
    }

    private markLocalPendingProgressBeaconQueued(bookId: string, entry: ProgressEntry, writerId: string): void {
        if (this.incognito || this.identityMismatch || !this.currentUserId) return;
        const normalizedWriter = writerId.toLowerCase();
        if (!/^[a-f0-9]{32}$/.test(normalizedWriter)) return;
        const canonicalBookId = this.canonicalizeBookId(bookId);
        const map = this.readLocalPendingProgressMap(this.currentUserId);
        const existing = map[canonicalBookId] ?? (canonicalBookId !== bookId ? map[bookId] : undefined);
        if (existing && existing.writerId.toLowerCase() === normalizedWriter && existing.sequence > entry.sequence) {
            return;
        }
        const now = Date.now();
        const serverMeta = this.resolvePendingServerMetadata(canonicalBookId, entry, existing);
        const chapter = this.findChapterByBookId(canonicalBookId);
        const rawSeriesId = chapter?.seriesId || (canonicalBookId === this.activeBookId ? this.activeSeriesId || '' : '') || existing?.seriesId || '';
        const canonicalSeriesId = this.canonicalizeSeriesId(rawSeriesId);
        if (canonicalBookId !== bookId && map[bookId]) {
            delete map[bookId];
        }
        if (existing && existing.writerId.toLowerCase() === normalizedWriter) {
            map[canonicalBookId] = {
                ...existing,
                bookId: canonicalBookId,
                seriesId: canonicalSeriesId,
                ...serverMeta,
                updatedAt: Number(existing.updatedAt) > 0 ? existing.updatedAt : now,
                beaconQueuedAt: now,
            };
            this.writeLocalPendingProgressMap(map, this.currentUserId);
            return;
        }
        const totalPages = chapter?.pageCount || existing?.totalPages || 0;
        map[canonicalBookId] = {
            bookId: canonicalBookId,
            seriesId: canonicalSeriesId,
            page: entry.payload ? entry.payload.page : 0,
            totalPages,
            completed: entry.payload ? Boolean(entry.payload.completed) : false,
            writerId: normalizedWriter,
            sequence: entry.sequence,
            updatedAt: now,
            ...serverMeta,
            beaconQueuedAt: now,
            ...(entry.payload === null ? { deleted: true } : {}),
        };
        this.writeLocalPendingProgressMap(map, this.currentUserId);
    }

    private reconcileLocalPendingProgressWithBook(book: KomgaBookDTO, resp?: Response): LocalPendingProgressRecord | null {
        if (!book?.id) return null;
        const canonicalBookId = book.id;
        const canonicalSeriesId = book.seriesId || '';
        this.recordBookServerBaseline(book, resp);
        if (this.incognito || !this.currentUserId) return null;
        const map = this.readLocalPendingProgressMap(this.currentUserId);
        let pendingKey = canonicalBookId;
        let pending = map[canonicalBookId];
        if (!pending) {
            for (const [alias, target] of this.bookIdAliases.entries()) {
                if (target === canonicalBookId && map[alias]) {
                    pendingKey = alias;
                    pending = map[alias];
                    break;
                }
            }
        }
        if (!pending) return null;
        if (
            serverProgressMatchesLocalPending(book.readProgress, pending) ||
            isServerProgressNewerThanLocalPending(book.readProgress, pending)
        ) {
            this.removeLocalPendingProgress(pendingKey, pending.writerId, pending.sequence);
            const write = this.progressWrites.get(canonicalBookId) ?? this.progressWrites.get(pendingKey);
            if (
                write &&
                !write.inFlight &&
                write.pending &&
                (write.pending.writerId || '').toLowerCase() === pending.writerId.toLowerCase() &&
                write.pending.sequence <= pending.sequence
            ) {
                clearTimeout(write.timer);
                write.pending = undefined;
                write.ready = false;
                this.progressWrites.delete(canonicalBookId);
                if (pendingKey !== canonicalBookId) this.progressWrites.delete(pendingKey);
                this.notifyProgressDrained(write);
            }
            return null;
        }
        if (pendingKey !== canonicalBookId || (canonicalSeriesId && pending.seriesId !== canonicalSeriesId)) {
            const migrated: LocalPendingProgressRecord = {
                ...pending,
                bookId: canonicalBookId,
                seriesId: canonicalSeriesId || this.canonicalizeSeriesId(pending.seriesId),
            };
            delete map[pendingKey];
            map[canonicalBookId] = migrated;
            this.writeLocalPendingProgressMap(map, this.currentUserId);
            return migrated;
        }
        return pending;
    }

    private removeLocalPendingProgress(bookId: string, writerId: string, sequence: number): void {
        if (this.incognito || !this.currentUserId) return;
        const normalizedWriter = writerId.toLowerCase();
        const canonicalBookId = this.canonicalizeBookId(bookId);
        const map = this.readLocalPendingProgressMap(this.currentUserId);
        const keysToCheck = new Set<string>([bookId, canonicalBookId]);
        for (const [alias, target] of this.bookIdAliases.entries()) {
            if (target === canonicalBookId) keysToCheck.add(alias);
        }
        let changed = false;
        for (const key of keysToCheck) {
            const existing = map[key];
            if (!existing) continue;
            if (existing.writerId.toLowerCase() !== normalizedWriter || existing.sequence > sequence) {
                continue;
            }
            delete map[key];
            changed = true;
        }
        if (changed) {
            this.writeLocalPendingProgressMap(map, this.currentUserId);
        }
    }

    private clearLegacySessionPendingProgress(bookId?: string): void {
        try {
            if (typeof sessionStorage === 'undefined' || typeof sessionStorage.removeItem !== 'function') return;
            if (bookId !== undefined) {
                sessionStorage.removeItem(this.pendingProgressKey(bookId));
                return;
            }
            const prefix = this.pendingProgressPrefix();
            for (const key of Object.keys(sessionStorage)) {
                if (key.startsWith(prefix)) sessionStorage.removeItem(key);
            }
        } catch {
            // Storage may be unavailable.
        }
    }

    private async replayStoredProgress(): Promise<void> {
        if (this.incognito || this.identityMismatch || !this.currentUserId) return;
        const prefix = this.pendingProgressPrefix();
        const replay: Promise<void>[] = [];
        const localMap = this.readLocalPendingProgressMap(this.currentUserId);
        let migratedLegacy = false;
        const writerId = this.getProgressWriterId();
        try {
            if (typeof sessionStorage !== 'undefined') {
                for (const key of Object.keys(sessionStorage)) {
                    if (!key.startsWith(prefix)) continue;
                    const legacyEntry = readStoredProgress(key);
                    const bookId = decodeURIComponent(key.slice(prefix.length));
                    if (legacyEntry && writerId && (!localMap[bookId] || localMap[bookId].sequence < legacyEntry.sequence)) {
                        localMap[bookId] = {
                            bookId,
                            seriesId: this.findChapterByBookId(bookId)?.seriesId || '',
                            page: legacyEntry.payload ? legacyEntry.payload.page : 0,
                            totalPages: this.findChapterByBookId(bookId)?.pageCount || 0,
                            completed: legacyEntry.payload ? Boolean(legacyEntry.payload.completed) : false,
                            writerId,
                            sequence: legacyEntry.sequence,
                            updatedAt: Date.now(),
                            ...(legacyEntry.payload === null ? { deleted: true } : {}),
                        };
                        migratedLegacy = true;
                    }
                    if (typeof sessionStorage.removeItem === 'function') sessionStorage.removeItem(key);
                }
            }
        } catch {
            // Progress can continue without access to session storage.
        }
        if (migratedLegacy) {
            this.writeLocalPendingProgressMap(localMap, this.currentUserId);
        }
        for (const [bookId, rec] of Object.entries(localMap)) {
            const entry: ProgressEntry = {
                sequence: rec.sequence,
                writerId: rec.writerId,
                updatedAt: rec.updatedAt,
                ...(rec.serverBaselineUpdatedAt ? { serverBaselineUpdatedAt: rec.serverBaselineUpdatedAt } : {}),
                ...(typeof rec.serverClockOffsetMs === 'number' && Number.isFinite(rec.serverClockOffsetMs)
                    ? { serverClockOffsetMs: rec.serverClockOffsetMs }
                    : {}),
                isReplay: true,
                payload: rec.deleted ? null : { page: rec.page, completed: rec.completed },
            };
            if (rec.writerId === this.progressWriter) {
                this.progressSequence = Math.max(this.progressSequence, entry.sequence);
            }
            this.replayedBooks.add(bookId);
            this.progressWrites.set(bookId, { pending: entry, ready: true });
            replay.push(this.sendProgressWrite(bookId));
        }
        await Promise.all(replay);
    }

    private queueProgressWrite(bookId: string, payload: ProgressEntry['payload'], flush: boolean): void {
        if (this.incognito || this.identityMismatch || !this.currentUserId) {
            return;
        }

        const canonicalBookId = this.canonicalizeBookId(bookId);
        const writerId = this.getProgressWriterId();
        const write = this.progressWrites.get(canonicalBookId) ?? { ready: false };
        this.progressWrites.set(canonicalBookId, write);
        this.progressSequence = Math.max(Date.now(), this.progressSequence + 1);
        try {
            sessionStorage.setItem(this.progressWriterKey(), JSON.stringify({
                id: writerId,
                sequence: this.progressSequence,
            }));
        } catch {
            // Keep ordering writes within the current document.
        }
        const baseline = this.bookServerBaselines.get(canonicalBookId);
        write.pending = {
            sequence: this.progressSequence,
            writerId,
            updatedAt: Date.now(),
            ...(baseline ? { serverBaselineUpdatedAt: baseline } : {}),
            ...(this.serverClockOffsetMs !== null && Number.isFinite(this.serverClockOffsetMs)
                ? { serverClockOffsetMs: this.serverClockOffsetMs }
                : {}),
            payload,
        };
        clearTimeout(write.timer);

        if (flush || write.ready || document.hidden) {
            // A flush stays ready while an older request is in flight.
            write.ready = true;
            void this.sendProgressWrite(canonicalBookId);
        } else {
            write.timer = setTimeout(() => {
                write.ready = true;
                void this.sendProgressWrite(canonicalBookId);
            }, 350);
        }
    }

    private async sendProgressWrite(bookId: string, unloading = false): Promise<void> {
        const write = this.progressWrites.get(bookId);
        if (!write || write.inFlight || !write.ready || write.pending === undefined ||
            this.identityMismatch || this.incognito || !this.currentUserId) {
            return;
        }

        const entry = write.pending;
        const writerId = (entry.writerId || this.getProgressWriterId()).toLowerCase();
        entry.writerId = writerId;
        entry.updatedAt = entry.updatedAt || Date.now();
        const { payload } = entry;
        const controller = new AbortController();
        let settle: () => void = () => {};
        const promise = new Promise<void>((resolve) => {
            settle = resolve;
        });
        const request = { entry, controller, promise };
        write.pending = undefined;
        write.ready = false;
        write.inFlight = request;

        // Pre-write to per-user localStorage BEFORE issuing PATCH/DELETE so a failed
        // keepalive after tab close or native Back still survives for main-site replay.
        this.saveLocalPendingProgress(bookId, entry);

        try {
            const detachAbortSignal = unloading || this.isUnloading;
            const headers: Record<string, string> = {
                ...this.userBoundHeaders(),
                'X-FK115-Progress-Order': `${writerId}:${entry.sequence}`,
            };
            const rawBaseline = entry.serverBaselineUpdatedAt || (!entry.isReplay ? this.bookServerBaselines.get(bookId) : '') || '';
            if (parseOptionalTimestampMs(rawBaseline) > 0) {
                headers['X-FK115-Progress-Baseline-Updated-At'] = String(rawBaseline).trim();
            }
            const calibratedClientUpdatedAt = this.formatCalibratedClientUpdatedAt(entry);
            if (calibratedClientUpdatedAt) {
                headers['X-FK115-Progress-Client-Updated-At'] = calibratedClientUpdatedAt;
            }
            const resp = await komgaResponse(`/api/v1/books/${encodeURIComponent(bookId)}/read-progress`, {
                method: payload === null ? 'DELETE' : 'PATCH',
                headers,
                body: payload === null ? undefined : JSON.stringify(payload),
                keepalive: true,
                signal: detachAbortSignal ? undefined : controller.signal,
            });
            this.observeResponseClock(resp);
            this.advanceBookServerBaselineFromResponse(bookId, resp, Boolean(entry.isReplay));
            this.removeLocalPendingProgress(bookId, writerId, entry.sequence);
            this.clearLegacySessionPendingProgress(bookId);
        } catch (err) {
            const apiErr = err as KomgaAPIError;
            if (apiErr?.status === 404 || apiErr?.status === 400) {
                this.removeLocalPendingProgress(bookId, writerId, entry.sequence);
                this.clearLegacySessionPendingProgress(bookId);
            } else if (write.inFlight === request && !write.pending) {
                // Retry on reconnect or the next flush unless a newer position has already replaced it.
                write.pending = entry;
            }
        }
        if (write.inFlight === request && this.progressWrites.get(bookId) === write) {
            write.inFlight = undefined;
            if (!write.pending) {
                this.progressWrites.delete(bookId);
                this.notifyProgressDrained(write);
            } else if (write.ready) {
                // Stay registered until the queued, newer position is confirmed too;
                // otherwise an exit can read the previous page from the server.
                void this.sendProgressWrite(bookId);
            } else {
                // The queued write needs a reconnect/timer; do not hold the exit for it.
                this.notifyProgressDrained(write);
            }
        }
        settle();
    }

    private buildProgressBeaconUrl(bookId: string): string {
        const uid = this.currentUserId || '';
        const pathname = typeof window !== 'undefined' && window.location ? window.location.pathname || '' : '';
        const readerIdx = pathname.indexOf('/reader/');
        const prefix = readerIdx > 0 ? pathname.slice(0, readerIdx) : '';
        return `${prefix}/api/v1/books/${encodeURIComponent(bookId)}/read-progress/beacon?u=${encodeURIComponent(uid)}`;
    }

    private trySendProgressBeacon(bookId: string, entry: ProgressEntry): boolean {
        if (this.incognito || this.identityMismatch || !this.currentUserId) return false;
        if (!entry.payload) return false;
        if (typeof navigator === 'undefined' || typeof navigator.sendBeacon !== 'function') return false;
        if (typeof Blob === 'undefined') return false;
        const writerId = (entry.writerId || this.getProgressWriterId()).toLowerCase();
        if (!/^[a-f0-9]{32}$/.test(writerId)) return false;
        const beaconUrl = this.buildProgressBeaconUrl(bookId);
        const rawBaseline = entry.serverBaselineUpdatedAt || (!entry.isReplay ? this.bookServerBaselines.get(bookId) : '') || '';
        const baselineUpdatedAt = parseOptionalTimestampMs(rawBaseline) > 0 ? String(rawBaseline).trim() : undefined;
        const clientUpdatedAt = this.formatCalibratedClientUpdatedAt(entry);
        const body = JSON.stringify({
            page: entry.payload.page,
            completed: entry.payload.completed,
            writerId,
            sequence: entry.sequence,
            ...(baselineUpdatedAt ? { baselineUpdatedAt } : {}),
            ...(clientUpdatedAt ? { clientUpdatedAt } : {}),
        });
        try {
            const queued = navigator.sendBeacon(beaconUrl, new Blob([body], { type: 'application/json' }));
            if (queued) {
                this.markLocalPendingProgressBeaconQueued(bookId, entry, writerId);
                this.clearLegacySessionPendingProgress(bookId);
            }
            return queued;
        } catch {
            return false;
        }
    }

    public flushAllProgress(unloading = false, preferBeacon = false): void {
        if (this.incognito || this.identityMismatch || !this.currentUserId) {
            this.cancelAllPendingProgress();
            return;
        }
        for (const [bookId, write] of this.progressWrites) {
            clearTimeout(write.timer);
            const latest = write.pending ?? write.inFlight?.entry;
            if (latest) {
                this.saveLocalPendingProgress(bookId, latest);
            }
            if (unloading && preferBeacon && latest && latest.payload !== null) {
                if (this.trySendProgressBeacon(bookId, latest)) {
                    if (write.pending) {
                        write.pending = undefined;
                        write.ready = false;
                    }
                    if (write.inFlight) {
                        const superseded = write.inFlight;
                        write.inFlight = undefined;
                        if (superseded.entry.sequence < latest.sequence) {
                            superseded.controller.abort();
                        }
                    }
                    this.progressWrites.delete(bookId);
                    this.notifyProgressDrained(write);
                    continue;
                }
            }
            if (unloading) {
                if (write.pending && write.inFlight) {
                    const superseded = write.inFlight;
                    write.inFlight = undefined;
                    superseded.controller.abort();
                }
            }
            if (write.pending !== undefined) {
                write.ready = true;
                void this.sendProgressWrite(bookId, unloading);
            }
        }
    }

    private readCoverVersion(userId: string): string {
        if (!userId || typeof localStorage === 'undefined' || typeof localStorage.getItem !== 'function') {
            return '';
        }
        try {
            const raw = localStorage.getItem(`fk115_cover_ver_${userId}`);
            return raw ? raw.trim() : '';
        } catch {
            return '';
        }
    }

    private buildSeriesThumbnailUrl(seriesId: string): string {
        const base = `/api/v1/series/${encodeURIComponent(seriesId)}/thumbnail`;
        if (!this.currentUserId) return `${base}?placeholder=1`;
        const uid = encodeURIComponent(this.currentUserId);
        const ver = this.readCoverVersion(this.currentUserId);
        return ver
            ? `${base}?u=${uid}&v=${encodeURIComponent(ver)}&defer=1&placeholder=1`
            : `${base}?u=${uid}&defer=1&placeholder=1`;
    }

    private buildMangaGql(bundle: SeriesBundle) {
        const s = bundle.series;
        const metaNodes = this.getMangaMeta(bundle.mangaId);
        const authors = (s.booksMetadata?.authors ?? []).map((a) => a.name).join(', ');
        const unreadCount = s.booksUnreadCount ?? bundle.chaptersDesc.filter((c) => !c.isRead).length;
        const genreSet = new Set<string>();
        [...(s.metadata?.genres ?? []), ...(s.metadata?.tags ?? [])].forEach((tag) => {
            const trimmed = typeof tag === 'string' ? tag.trim() : '';
            if (trimmed) genreSet.add(trimmed);
        });
        const mergedGenres = Array.from(genreSet);
        return {
            __typename: 'MangaType',
            id: bundle.mangaId,
            title: s.metadata?.title || s.name,
            thumbnailUrl: this.buildSeriesThumbnailUrl(bundle.seriesId),
            thumbnailUrlLastFetched: 0,
            inLibrary: true,
            initialized: true,
            sourceId: 'komga-local',
            genre: mergedGenres,
            status: s.metadata?.status || 'ONGOING',
            author: authors,
            artist: authors,
            description: s.metadata?.summary ?? '',
            unreadCount,
            downloadCount: s.booksCount,
            bookmarkCount: 0,
            hasDuplicateChapters: false,
            lastFetchedAt: '0',
            inLibraryAt: '0',
            firstUnreadChapter: null,
            lastReadChapter: null,
            latestReadChapter: null,
            latestFetchedChapter: null,
            latestUploadedChapter: null,
            highestNumberedChapter: null,
            source: {
                __typename: 'SourceType',
                id: 'komga-local',
                name: 'fake-komga-115',
                displayName: 'MangaAlpha',
                lang: 'zh',
                iconUrl: '',
            },
            meta: metaNodes,
            chapters: {
                __typename: 'ChapterNodeList',
                totalCount: s.booksCount,
            },
            trackRecords: {
                __typename: 'TrackRecordNodeList',
                totalCount: 0,
                nodes: [],
            },
        };
    }

    private buildChapterGql(c: ChapterRecord) {
        return {
            __typename: 'ChapterType',
            id: c.chapterId,
            name: c.name,
            mangaId: c.mangaId,
            scanlator: '',
            realUrl: `/series/${encodeURIComponent(c.seriesId)}`,
            sourceOrder: c.sourceOrder,
            chapterNumber: c.chapterNumber,
            isRead: c.isRead,
            isDownloaded: true,
            isBookmarked: c.isBookmarked,
            uploadDate: c.uploadDate,
            fetchedAt: c.uploadDate,
            lastReadAt: '0',
            lastPageRead: c.lastPageRead,
            pageCount: c.pageCount,
        };
    }

    private buildChaptersGql(bundle: SeriesBundle) {
        const nodes = bundle.chaptersDesc.map((c) => this.buildChapterGql(c));
        return {
            chapters: {
                __typename: 'ChapterNodeList',
                nodes,
                pageInfo: {
                    __typename: 'PageInfo',
                    endCursor: null,
                    hasNextPage: false,
                    hasPreviousPage: false,
                    startCursor: null,
                },
                totalCount: nodes.length,
            },
        };
    }

    private async executeOperation(operationName: string, variables: Record<string, any>): Promise<Record<string, any>> {
        await this.ensureUserContext();
        switch (operationName) {
            case 'GET_GLOBAL_METADATAS': {
                await this.ensureClientSettingsSynced();
                return this.getGlobalMetadatas();
            }

            case 'GET_GLOBAL_METADATA': {
                await this.ensureClientSettingsSynced();
                return this.getGlobalMetadata(String(variables?.key ?? ''));
            }

            case 'UPDATE_GLOBAL_METADATA': {
                await this.ensureClientSettingsSynced();
                const gKey = this.globalMetaKey();
                const globalMap = { ...this.readGlobalMeta() };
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
                    this.applyReaderMeta(gKey, globalMap);
                    if (Object.keys(changes).length > 0) {
                        await this.syncClientSettings({ [GLOBAL_META_SETTING_KEY]: changes });
                    }
                }

                const { metas: { nodes } } = this.getGlobalMetadatas();
                return {
                    ...(variables?.hasPreUpdateDeletions ? { preUpdateDeletedMeta: { __typename: 'DeleteGlobalMetasPayload', metas: nodes } } : {}),
                    ...(variables?.hasUpdates ? { updatedMeta: { __typename: 'SetGlobalMetasPayload', metas: nodes } } : {}),
                    ...(variables?.hasPostUpdateDeletions ? { postUpdateDeletedMeta: { __typename: 'DeleteGlobalMetasPayload', metas: nodes } } : {}),
                    ...(variables?.isMigration ? { migrationMeta: { __typename: 'SetGlobalMetasPayload', metas: nodes } } : {}),
                };
            }

            case 'GET_SERVER_SETTINGS': {
                return {
                    settings: {
                        __typename: 'SettingsType',
                        ip: '127.0.0.1',
                        port: 25600,
                        socksProxyEnabled: false,
                        socksProxyVersion: 5,
                        socksProxyHost: '',
                        socksProxyPort: '',
                        socksProxyUsername: '',
                        socksProxyPassword: '',
                        webUIFlavor: 'WebUI',
                        initialOpenInBrowserEnabled: false,
                        webUIInterface: 'BROWSER',
                        electronPath: '',
                        webUIChannel: 'STABLE',
                        webUIUpdateCheckInterval: 0,
                        downloadAsCbz: false,
                        downloadsPath: '',
                        autoDownloadNewChapters: false,
                        excludeEntryWithUnreadChapters: false,
                        autoDownloadNewChaptersLimit: 0,
                        autoDownloadIgnoreReUploads: false,
                        downloadConversions: [],
                        serveConversions: [],
                        maxSourcesInParallel: 1,
                        excludeUnreadChapters: false,
                        excludeNotStarted: false,
                        excludeCompleted: false,
                        globalUpdateInterval: 0,
                        updateMangas: false,
                        authMode: 'NONE',
                        authPassword: '',
                        authUsername: '',
                        jwtAudience: '',
                        jwtTokenExpiry: '0',
                        jwtRefreshExpiry: '0',
                        debugLogsEnabled: false,
                        systemTrayEnabled: false,
                        maxLogFileSize: '',
                        maxLogFiles: 0,
                        maxLogFolderSize: '',
                        backupPath: '',
                        backupTime: '',
                        backupInterval: 0,
                        backupTTL: 0,
                        autoBackupIncludeCategories: false,
                        autoBackupIncludeChapters: false,
                        autoBackupIncludeClientData: false,
                        autoBackupIncludeHistory: false,
                        autoBackupIncludeManga: false,
                        autoBackupIncludeServerSettings: false,
                        autoBackupIncludeTracking: false,
                        localSourcePath: '',
                        flareSolverrEnabled: false,
                        flareSolverrUrl: '',
                        flareSolverrTimeout: 0,
                        flareSolverrSessionName: '',
                        flareSolverrSessionTtl: 0,
                        flareSolverrAsResponseFallback: false,
                        opdsUseBinaryFileSizes: false,
                        opdsItemsPerPage: 50,
                        opdsEnablePageReadProgress: true,
                        opdsMarkAsReadOnDownload: false,
                        opdsShowOnlyUnreadChapters: false,
                        opdsShowOnlyDownloadedChapters: false,
                        opdsChapterSortOrder: 'ASC',
                        opdsCbzMimetype: 'ONE',
                        opdsSkipChapterMetadataFeed: false,
                        koreaderSyncChecksumMethod: 'BINARY',
                        koreaderSyncStrategyBackward: 'DISABLED',
                        koreaderSyncStrategyForward: 'DISABLED',
                        koreaderSyncPercentageTolerance: 0,
                        databaseType: 'H2',
                        databaseUrl: '',
                        databaseUsername: '',
                        databasePassword: '',
                        databaseSchema: '',
                        useHikariConnectionPool: false,
                        hikariMaxPoolSize: 0,
                        kcefEnabled: false,
                        syncDataCategories: false,
                        syncDataChapters: false,
                        syncDataHistory: false,
                        syncDataManga: false,
                        syncDataTracking: false,
                        syncInterval: 0,
                        syncYomiApiKey: '',
                        syncYomiEnabled: false,
                        syncYomiHost: '',
                    },
                };
            }

            case 'GET_MANGA_READER':
            case 'GET_MANGA_SCREEN':
            case 'GET_MANGA_META': {
                await this.ensureClientSettingsSynced();
                const mangaId = Number(variables?.id);
                const bundle = await this.ensureBundleByMangaId(mangaId);
                return {
                    manga: this.buildMangaGql(bundle),
                };
            }

            case 'UPDATE_MANGA_METADATA': {
                await this.ensureClientSettingsSynced();
                const updatedByManga = new Map<number, { meta: Record<string, string>; changes: MetaChanges }>();
                const getUpdate = (mangaId: number) => {
                    const existing = updatedByManga.get(mangaId);
                    if (existing) return existing;
                    const seriesId = this.mangaIdToSeries.get(mangaId) ?? String(mangaId);
                    const meta = { ...this.readSeriesMeta(seriesId) };
                    const update = { meta, changes: Object.create(null) as MetaChanges };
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
                for (const [mangaId, { meta, changes }] of updatedByManga) {
                    const seriesId = this.mangaIdToSeries.get(mangaId) ?? String(mangaId);
                    const storageKey = this.seriesMetaKey(seriesId);
                    if (storageKey) {
                        this.applyReaderMeta(storageKey, meta);
                        const remoteChanges = filterSeriesMeta(changes, false);
                        if (Object.keys(remoteChanges).length > 0) edits[SERIES_META_SETTING_PREFIX + seriesId] = remoteChanges;
                    }
                }
                await this.syncClientSettings(edits);

                const collectNodes = (ids: number[]) => ids.flatMap((id) => this.getMangaMeta(id));
                return {
                    ...(variables?.hasPreUpdateDeletions ? { preUpdateDeletedMeta: { __typename: 'DeleteMangaMetasPayload', metas: collectNodes(preDeletedIds) } } : {}),
                    ...(variables?.hasUpdates ? { updatedMeta: { __typename: 'SetMangaMetasPayload', metas: collectNodes(updatedIds) } } : {}),
                    ...(variables?.hasPostUpdateDeletions ? { postUpdateDeletedMeta: { __typename: 'DeleteMangaMetasPayload', metas: collectNodes(postDeletedIds) } } : {}),
                    ...(variables?.isMigration ? { migrationMeta: { __typename: 'SetMangaMetasPayload', metas: collectNodes(migrationIds) } } : {}),
                };
            }

            case 'GET_CHAPTERS_READER':
            case 'GET_CHAPTERS_MANGA': {
                const mangaId = Number(variables?.condition?.mangaId ?? variables?.mangaId);
                const bundle = await this.ensureBundleByMangaId(mangaId);
                return this.buildChaptersGql(bundle);
            }

            case 'GET_CHAPTER_PAGES_FETCH': {
                const chapterId = Number(variables?.input?.chapterId);
                const chap = this.chaptersById.get(chapterId);
                if (!chap) {
                    throw new Error(`未找到章节缓存 (#${chapterId})`);
                }
                if (this.warmPage && this.warmPage.bookId !== chap.bookId) {
                    this.clearWarmPage(true);
                }
                this.chapterEPUBErrors.delete(chap.chapterId);
                const bundle = this.bundles.get(chap.mangaId);
                let pending = this.entryPages.get(chap.bookId);
                this.entryPages.delete(chap.bookId);
                let komgaPages: KomgaPage[] | null = null;
                while (komgaPages === null) {
                    try {
                        const request = pending ?? this.fetchBookPages(
                            chap.bookId,
                            { headers: this.userBoundHeaders() },
                        );
                        pending = undefined;
                        const result = await request;
                        komgaPages = result.pages;
                        if (result.readingDirectionHint) {
                            this.recordBookReadingDirectionHint(chap.bookId, result.readingDirectionHint);
                        }
                    } catch (err) {
                        const apiErr = err as KomgaAPIError;
                        if (apiErr?.status === 422 && isEPUBUnsupportedCode(apiErr.code)) {
                            const fileDownloadUrl = apiErr.fileDownloadUrl || chap.fileDownloadUrl ||
                                `/api/v1/books/${encodeURIComponent(chap.bookId)}/file`;
                            if (apiErr.code === 'EPUB_REFLOW_UNSUPPORTED') chap.epubLayout = 'reflow';
                            else if (apiErr.code === 'EPUB_DRM_UNSUPPORTED') chap.epubLayout = 'drm';
                            if (fileDownloadUrl) chap.fileDownloadUrl = fileDownloadUrl;
                            if (this.warmPage?.bookId === chap.bookId) {
                                this.clearWarmPage(true);
                            }
                            this.unsupportedEPUBBooks.set(chap.bookId, apiErr.code);
                            this.chapterEPUBErrors.set(chap.chapterId, {
                                code: apiErr.code,
                                bookId: chap.bookId,
                                seriesId: chap.seriesId,
                                bookName: chap.name,
                                message: apiErr.message || '',
                                fileDownloadUrl,
                            });
                            throw err;
                        }
                        const isPwErr =
                            apiErr?.code === 'ARCHIVE_PASSWORD_REQUIRED' ||
                            apiErr?.code === 'ARCHIVE_PASSWORD_INVALID';
                        if (!isPwErr || !this.passwordPromptHandler) {
                            throw err;
                        }
                        this.encryptedBooks.add(chap.bookId);
                        if (this.warmPage?.bookId === chap.bookId) {
                            this.clearWarmPage(true);
                        }
                        const seriesTitle =
                            bundle?.series.metadata?.title?.trim() || bundle?.series.name || '';
                        // If another chapter's password dialog is currently open, wait for it first
                        // and retry /pages in case same-folder auto-retry already unlocked this book.
                        if (this.inFlightBookPrompts.size > 0 && !this.inFlightBookPrompts.has(chap.bookId)) {
                            await this.passwordPromptQueue;
                            continue;
                        }
                        const unlocked = await this.requestArchivePasswordUnlock({
                            bookId: chap.bookId,
                            bookName: chap.name,
                            seriesId: chap.seriesId,
                            seriesTitle,
                            invalid: apiErr.code === 'ARCHIVE_PASSWORD_INVALID',
                        });
                        if (!unlocked) {
                            throw new Error('已取消输入压缩包密码');
                        }
                    }
                }
                await this.lowBandwidthInitPromise;
                const count = komgaPages.length;
                chap.pageCount = count;
                if (count > 0) this.averagePageSizes.set(chap.bookId, chap.sizeBytes / count);
                this.pageSizes.set(chap.bookId, new Map(komgaPages.map((p) => [p.number, p.sizeBytes ?? 0])));
                const pages = komgaPages.map((p) => {
                    const path = `/api/v1/books/${encodeURIComponent(chap.bookId)}/pages/${p.number}`;
                    if (!this.currentUserId && !this.incognito) return path;
                    const url = new URL(path, this.locationOrigin());
                    if (this.currentUserId) {
                        url.searchParams.set('u', this.currentUserId);
                    }
                    if (this.incognito) {
                        url.searchParams.set('updateProgress', 'false');
                    }
                    return url.pathname + url.search;
                });
                return {
                    fetchChapterPages: {
                        __typename: 'FetchChapterPagesPayload',
                        chapter: {
                            __typename: 'ChapterType',
                            id: chap.chapterId,
                            pageCount: count,
                            isDownloaded: true,
                            manga: {
                                __typename: 'MangaType',
                                id: chap.mangaId,
                                downloadCount: bundle?.chaptersDesc.length ?? 1,
                            },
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
                        if (typeof patch.isRead === 'boolean') {
                            c.isRead = patch.isRead;
                        }
                        if (typeof patch.isBookmarked === 'boolean') {
                            c.isBookmarked = patch.isBookmarked;
                        }

                        if (patch.isRead === true) {
                            const finalPage = c.pageCount > 0 ? c.pageCount : c.lastPageRead + 1;
                            this.queueProgressWrite(c.bookId, { page: finalPage, completed: true }, true);
                        } else if (resetProgress) {
                            this.livePages.delete(c.chapterId);
                            this.queueProgressWrite(c.bookId, null, true);
                        } else if (typeof patch.lastPageRead === 'number') {
                            this.queueProgressWrite(c.bookId, { page: c.lastPageRead + 1, completed: c.isRead }, c.isRead);
                        }

                        const bundle = this.bundles.get(c.mangaId);
                        const unreadCount = bundle ? bundle.chaptersDesc.filter((x) => !x.isRead).length : 0;
                        return {
                            __typename: 'ChapterType',
                            id: c.chapterId,
                            isBookmarked: c.isBookmarked,
                            isRead: c.isRead,
                            lastReadAt: String(Math.floor(Date.now() / 1000)),
                            lastPageRead: c.lastPageRead,
                            manga: {
                                __typename: 'MangaType',
                                id: c.mangaId,
                                unreadCount,
                                bookmarkCount: 0,
                                lastReadChapter: { __typename: 'ChapterType', id: c.chapterId },
                                latestReadChapter: { __typename: 'ChapterType', id: c.chapterId },
                                firstUnreadChapter: null,
                            },
                        };
                    });

                if (isPlural) {
                    return {
                        updateChapters: {
                            __typename: 'UpdateChaptersPayload',
                            chapters: updatedChapters,
                        },
                    };
                }
                return {
                    updateChapter: {
                        __typename: 'UpdateChapterPayload',
                        chapter: updatedChapters[0] ?? null,
                    },
                };
            }

            default:
                return {};
        }
    }

    public createApolloLink(): ApolloLink {
        return new ApolloLink((operation) =>
            from(
                this.executeOperation(operation.operationName ?? '', operation.variables ?? {}).then((data) => ({
                    data,
                })),
            ),
        );
    }
}

export const KomgaHostBridge = new KomgaBridgeImpl();
