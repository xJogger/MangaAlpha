/*
 * Copyright (C) Contributors to the Suwayomi project
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// INVARIANT(§3.7, §6.3, §6.6)

import { komgaFetch, komgaResponse, type KomgaAPIError } from './ReaderPageUrlPolicy.ts';
import {
    LocalBookSnapshotStore,
    MonotonicProgressClock,
    compareSubsecondTimestamps,
    formatSubsecondTimestampISO,
    resolveBookProgressTimestamp,
    resolvePreOpenBookSnapshot,
    type LocalBookSnapshot,
} from './ReaderProgressConflict.ts';
import { SeriesOverrideStore } from './ReaderSeriesOverrideStore.ts';

export const THEME_MODE_STORAGE_KEY = 'fk115_theme_mode';
export const UI_LANG_STORAGE_KEY = 'fk115_ui_lang';
export const LEGACY_SERIES_MAP_KEY = 'fk115_reader_series_map_v2';
export const LEGACY_GLOBAL_META_KEY = 'fk115_reader_global_meta_v2';
export const LEGACY_SERIES_META_PREFIX = 'fk115_reader_series_meta_v2:';
export const PENDING_META_KEY = 'fk115_reader_pending_meta_v1';
export const PENDING_PROGRESS_PREFIX = 'fk115_reader_pending_progress_v1:';
export const PROGRESS_WRITER_PREFIX = 'fk115_reader_progress_writer_v1:';
export const GLOBAL_META_SETTING_KEY = 'webui.reader.globalMeta';
export const SERIES_META_SETTING_PREFIX = 'webui.reader.series.';

const MAX_LOCAL_PENDING_PROGRESS = 50;
const PENDING_SERVER_BASELINE_TOLERANCE_MS = 1000;
const PENDING_SERVER_NEWER_TOLERANCE_MS = 2000;
const MAX_SAFE_DATE_MS = 8.64e15;

function getRawLocalStorageBackend(): Storage | null {
    try { if (typeof window !== 'undefined' && window.localStorage) return window.localStorage; } catch {}
    try { if (typeof localStorage !== 'undefined' && localStorage) return localStorage; } catch {}
    return null;
}

/**
 * Direct `window.localStorage` facade that never parses raw strings as JSON or
 * auto-deletes unprefixed keys (bypassing upstream Suwayomi `AppStorage.local`
 * cleanup behavior for shared shelf keys such as `fk115_theme_mode`,
 * `fk115_ui_lang`, and `fk115_reader_pending_progress_v1:*`).
 */
export const RawLocalStorage = {
    get(key: string): string | null {
        const store = getRawLocalStorageBackend();
        try { return store && typeof store.getItem === 'function' ? store.getItem(key) : null; } catch { return null; }
    },
    set(key: string, value: string): boolean {
        const store = getRawLocalStorageBackend();
        try {
            if (!store || typeof store.setItem !== 'function') return false;
            store.setItem(key, String(value));
            return true;
        } catch { return false; }
    },
    remove(key: string): boolean {
        const store = getRawLocalStorageBackend();
        try {
            if (!store || typeof store.removeItem !== 'function') return false;
            store.removeItem(key);
            return true;
        } catch { return false; }
    },
    keysWithPrefix(prefix: string): string[] {
        const store = getRawLocalStorageBackend();
        if (!store) return [];
        const matched: string[] = [];
        try {
            if (typeof store.key !== 'function' || typeof store.length !== 'number') return [];
            for (let i = 0; i < store.length; i += 1) {
                const key = store.key(i);
                if (key && key.startsWith(prefix)) matched.push(key);
            }
        } catch { return []; }
        return matched;
    },
    getItem(key: string): string | null { return RawLocalStorage.get(key); },
    setItem(key: string, value: string): boolean { return RawLocalStorage.set(key, value); },
    removeItem(key: string): boolean { return RawLocalStorage.remove(key); },
    readJSON<T>(key: string, fallback: T): T {
        const raw = RawLocalStorage.get(key);
        if (raw === null || raw === '') return fallback;
        try { return JSON.parse(raw) as T; } catch { return fallback; }
    },
    writeJSON(key: string, value: unknown): boolean {
        try { return RawLocalStorage.set(key, JSON.stringify(value)); } catch { return false; }
    },
};

export type ClientSettings = Record<string, { value?: string }>;
export type MetaChanges = Record<string, string | null>;
export type PendingMeta = Record<string, MetaChanges>;
export type ReaderMeta = Record<string, string>;

export interface ProgressEntry {
    sequence: number; writerId?: string; updatedAt?: number; updatedAtSubMsNanos?: number;
    serverBaselineUpdatedAt?: string; serverClockOffsetMs?: number; isReplay?: boolean;
    payload: { page: number; completed: boolean } | null;
}

export interface LocalPendingProgressRecord {
    bookId: string; seriesId: string; page: number; totalPages: number; completed: boolean;
    writerId: string; sequence: number; updatedAt: number; updatedAtSubMsNanos?: number;
    serverBaselineUpdatedAt?: string; serverClockOffsetMs?: number; beaconQueuedAt?: number; deleted?: boolean;
}

export interface ProgressWrite {
    pending?: ProgressEntry; timer?: ReturnType<typeof setTimeout>;
    inFlight?: { entry: ProgressEntry; controller: AbortController; promise: Promise<void> };
    ready: boolean; drainWaiters?: Set<() => void>;
}

export interface KomgaReadProgressLike { page?: number | null; completed?: boolean; readDate?: string | null; lastModified?: string | null; }
export interface KomgaBookProgressInput { id: string; seriesId: string; readProgress?: KomgaReadProgressLike | null; }
export interface ProgressChapterLookup { chapterId: number; seriesId: string; bookId: string; pageCount: number; lastPageRead: number; isRead: boolean; }

export interface ProgressSyncHooks {
    canonicalizeBookId: (bookId: string) => string;
    canonicalizeSeriesId: (seriesId: string) => string;
    getBookAliasesForCanonical: (canonicalBookId: string) => string[];
    findChapterByBookId: (bookId: string) => ProgressChapterLookup | undefined;
    getChapterById: (chapterId: number) => ProgressChapterLookup | undefined;
    getSeriesIdForManga: (mangaId: number) => string | undefined;
    getMangaIdForSeries: (seriesId: string) => number | undefined;
    getActiveContext: () => { seriesId: string | null; bookId: string | null };
    onIdentityMismatch: () => void;
    onLivePageChanged: (chapterId: number, pageIndex: number) => void;
}

function readStoredProgress(key: string): ProgressEntry | undefined {
    try {
        const saved = JSON.parse(sessionStorage.getItem(key) ?? 'null') as ProgressEntry | null;
        if (
            saved && Number.isSafeInteger(saved.sequence) && saved.sequence > 0 &&
            (saved.payload === null ||
                (saved.payload && Number.isSafeInteger(saved.payload.page) &&
                    saved.payload.page > 0 && typeof saved.payload.completed === 'boolean'))
        ) {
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
    if (typeof rec.bookId !== 'string' || !rec.bookId || typeof rec.seriesId !== 'string') return false;
    if (typeof rec.writerId !== 'string' || !/^[a-f0-9]{32}$/i.test(rec.writerId)) return false;
    if (!Number.isSafeInteger(rec.sequence) || Number(rec.sequence) <= 0) return false;
    if (typeof rec.completed !== 'boolean') return false;
    if (rec.deleted) return rec.page === 0;
    return Number.isSafeInteger(rec.page) && Number(rec.page) > 0;
}

export function isSafeDateMs(ms: number): boolean { return Number.isFinite(ms) && ms > 0 && ms <= MAX_SAFE_DATE_MS; }

export function parseOptionalTimestampMs(raw?: string | null): number {
    if (typeof raw !== 'string') return 0;
    const trimmed = raw.trim();
    const ms = trimmed ? Date.parse(trimmed) : 0;
    return Number.isFinite(ms) ? ms : 0;
}

function parseServerProgressTimeMs(rp?: { lastModified?: string | null; readDate?: string | null } | null): number {
    return parseOptionalTimestampMs(rp?.lastModified || rp?.readDate || '');
}

function serverProgressMatchesLocalPending(rp: KomgaReadProgressLike | null | undefined, pending: LocalPendingProgressRecord): boolean {
    if (pending.deleted) return !rp || (!rp.completed && !(Number(rp.page) > 0));
    return Boolean(rp && Number(rp.page || 0) === pending.page && Boolean(rp.completed) === pending.completed);
}

function isServerProgressNewerThanLocalPending(rp: KomgaReadProgressLike | null | undefined, pending: LocalPendingProgressRecord): boolean {
    const serverMs = parseServerProgressTimeMs(rp);
    if (!(serverMs > 0)) return false;
    const baselineMs = parseOptionalTimestampMs(pending.serverBaselineUpdatedAt);
    if (baselineMs > 0) return serverMs > baselineMs + PENDING_SERVER_BASELINE_TOLERANCE_MS;
    const pendingMs = Number(pending.updatedAt || 0);
    if (!(pendingMs > 0)) return false;
    const clockOffsetMs = typeof pending.serverClockOffsetMs === 'number' && Number.isFinite(pending.serverClockOffsetMs) ? pending.serverClockOffsetMs : 0;
    return serverMs > pendingMs + clockOffsetMs + PENDING_SERVER_NEWER_TOLERANCE_MS;
}

export function changedMetaKeys(previous: ReaderMeta, next: ReaderMeta): string[] {
    return [...new Set([...Object.keys(previous), ...Object.keys(next)])].filter((key) => previous[key] !== next[key]);
}

export function parseClientMeta(value: string | undefined): Record<string, string> | undefined {
    if (value === undefined) return undefined;
    try {
        const meta: unknown = JSON.parse(value);
        if (meta && typeof meta === 'object' && !Array.isArray(meta) && Object.values(meta).every((item) => typeof item === 'string')) return meta as Record<string, string>;
    } catch { /* ignore malformed setting */ }
    return undefined;
}

export function filterSeriesMeta<T>(meta: Record<string, T>, localOnly: boolean): Record<string, T> {
    return Object.fromEntries(Object.entries(meta).filter(([key]) => key.startsWith('fk115_') === localOnly));
}

export function deleteMetaEntries(meta: Record<string, string>, changes: MetaChanges, keys?: string[], prefixes?: string[]): void {
    const matching = prefixes?.length ? Object.keys(meta).filter((key) => prefixes.some((prefix) => key.startsWith(prefix))) : [];
    for (const key of [...(keys ?? []), ...matching]) { delete meta[key]; changes[key] = null; }
}

export function applyMetaChanges(meta: Record<string, string>, changes: MetaChanges): void {
    for (const [key, value] of Object.entries(changes)) {
        if (value === null) delete meta[key];
        else meta[key] = value;
    }
}

function readJSONStorageWithLegacy<T>(key: string, legacyKey: string | null, fallback: T): T {
    try {
        const raw = RawLocalStorage.get(key);
        if (raw) return JSON.parse(raw) as T;
        if (legacyKey) {
            const legacyRaw = RawLocalStorage.get(legacyKey);
            if (legacyRaw) { const parsed = JSON.parse(legacyRaw) as T; RawLocalStorage.set(key, legacyRaw); return parsed; }
        }
        return fallback;
    } catch { return fallback; }
}

export class ReaderProgressAndStorageSync {
    public currentUserId: string | null = null;
    public identityMismatch = false;
    public incognito = new URLSearchParams(window.location?.search).has('incognito');
    public isUnloading = false;
    public progressWrites = new Map<string, ProgressWrite>();
    public bookServerBaselines = new Map<string, string>();
    public localBookSnapshots = new Map<string, LocalBookSnapshot>();
    public replayedBooks = new Set<string>();
    public progressReplay?: Promise<void>;
    public livePages = new Map<number, number>();
    public onReaderMetadataRefreshed?: (globalKeys: string[], mangaIds: number[]) => void;

    private userContextPromise: Promise<string> | null = null;
    private progressWriter = '';
    private progressSequence = 0;
    private serverClockOffsetMs: number | null = null;
    private clientSettingsLoaded = false;
    private clientSettingsSyncPromise: Promise<void> | null = null;
    // Tabs share localStorage, while each Apollo cache has its own applied settings.
    private appliedReaderMetadata = new Map<string, ReaderMeta>();
    private preOpenBookSnapshots = new Map<string, LocalBookSnapshot | null>();
    private localBookSnapshotStore: LocalBookSnapshotStore | null = null;
    private localBookSnapshotStoreUser = '';
    private readonly progressClock =
        typeof MonotonicProgressClock === 'function' ? new MonotonicProgressClock() : null;
    private seriesOverrideStore: SeriesOverrideStore | null = null;
    private seriesOverrideStoreUser = '';
    private readonly hooks: ProgressSyncHooks;

    constructor(hooks: ProgressSyncHooks) {
        this.hooks = hooks;
    }

    public cleanupLegacySeriesMapStorage(): void {
        RawLocalStorage.remove(LEGACY_SERIES_MAP_KEY);
        for (const key of RawLocalStorage.keysWithPrefix(`${LEGACY_SERIES_MAP_KEY}:`)) {
            RawLocalStorage.remove(key);
        }
    }

    public async ensureUserContext(): Promise<string> {
        if (this.currentUserId) return this.currentUserId;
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
                    // Do not fall back to a hardcoded user on transient lookup failure; allow retry.
                    this.userContextPromise = null;
                    return '';
                });
        }
        return this.userContextPromise;
    }

    public async revalidateUserContext(): Promise<void> {
        if (!this.currentUserId || this.identityMismatch) return;
        try {
            const me = await komgaFetch<{ id?: string }>('/api/v2/users/me');
            const uid = me?.id ? String(me.id).trim() : '';
            if (uid && uid !== this.currentUserId) {
                this.identityMismatch = true;
                this.hooks.onIdentityMismatch();
                this.cancelAllPendingProgress();
                window.location.reload();
            }
        } catch {
            // Session expired or transient network error; do not flush stale progress.
        }
    }

    public userBoundHeaders(): Record<string, string> { return this.currentUserId ? { 'X-FK115-User-Id': this.currentUserId } : {}; }
    public isPrimaryAdmin(): boolean { return this.currentUserId === 'admin'; }
    public readCoverVersion(userId: string): string { const raw = userId ? RawLocalStorage.get(`fk115_cover_ver_${userId}`) : null; return raw ? raw.trim() : ''; }
    public globalMetaKey(): string { return this.currentUserId ? `${LEGACY_GLOBAL_META_KEY}:u:${this.currentUserId}` : ''; }
    public seriesMetaKey(seriesId: string): string { return this.currentUserId ? `${LEGACY_SERIES_META_PREFIX}u:${this.currentUserId}:${seriesId}` : ''; }
    private pendingMetaKey(): string { return `${PENDING_META_KEY}:u:${this.currentUserId}`; }
    private readPendingMeta(): PendingMeta { return readJSONStorageWithLegacy<PendingMeta>(this.pendingMetaKey(), null, {}); }
    public async refreshReaderMetadata(): Promise<void> { await this.revalidateUserContext(); await this.ensureClientSettingsSynced(true); }

    public async ensureClientSettingsSynced(refresh = false): Promise<void> {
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
                if (key.startsWith(prefix)) seriesKeys.add(SERIES_META_SETTING_PREFIX + key.slice(prefix.length));
            }
            for (const key of RawLocalStorage.keysWithPrefix(prefix)) {
                seriesKeys.add(SERIES_META_SETTING_PREFIX + key.slice(prefix.length));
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
                const changedKeys = this.applyReaderMeta(
                    storageKey,
                    { ...meta, ...filterSeriesMeta(local, true) },
                    { preserveMru: true, deferEvict: true },
                );
                const mangaId = this.hooks.getMangaIdForSeries(sid);
                if (changedKeys.length > 0 && mangaId !== undefined) mangaIds.push(mangaId);
            }
            const evictedSeriesIds = this.getSeriesOverrideStore()?.trimToLimit() ?? [];
            if (evictedSeriesIds.length > 0) {
                void this.deleteRemoteClientSettings(evictedSeriesIds.map((sid) => SERIES_META_SETTING_PREFIX + sid));
            }
            this.clientSettingsLoaded = true;
            if (globalKeys.length > 0 || mangaIds.length > 0) this.onReaderMetadataRefreshed?.(globalKeys, mangaIds);

            await Promise.all(
                Object.entries(pending).map(async ([key, changes]) => {
                    try {
                        await komgaFetch('/api/v1/client-settings/user', {
                            method: 'PATCH', headers, keepalive: true, body: JSON.stringify({ [key]: { changes } }),
                        });
                        this.acknowledgeMetaChanges(key, changes);
                    } catch {
                        // Keep the field changes for the next foreground sync or edit.
                    }
                }),
            );
        } catch {
            // The last local view and unsent edits stay usable offline.
        }
    }

    public async deleteRemoteClientSettings(keys: string[]): Promise<void> {
        if (!this.currentUserId || this.identityMismatch || keys.length === 0) return;
        const unique = Array.from(new Set(keys.filter((k) => typeof k === 'string' && k.length > 0)));
        if (unique.length === 0) return;
        try {
            await komgaResponse('/api/v1/client-settings/user', {
                method: 'DELETE',
                headers: this.userBoundHeaders(),
                keepalive: true,
                body: JSON.stringify(unique),
            });
        } catch {
            // Best-effort remote cleanup; never blocks local reader mutations.
        }
    }

    public readReaderMeta(storageKey: string, legacyKey: string | null = null): ReaderMeta {
        if (!storageKey) return {};
        const applied = this.appliedReaderMetadata.get(storageKey);
        if (applied) return applied;
        const local = readJSONStorageWithLegacy<ReaderMeta>(storageKey, legacyKey, {});
        this.appliedReaderMetadata.set(storageKey, local);
        return local;
    }

    private getSeriesOverrideStore(): SeriesOverrideStore | null {
        if (typeof SeriesOverrideStore !== 'function' || !this.currentUserId) return null;
        if (!this.seriesOverrideStore || this.seriesOverrideStoreUser !== this.currentUserId) {
            this.seriesOverrideStoreUser = this.currentUserId;
            this.seriesOverrideStore = new SeriesOverrideStore({
                storage: RawLocalStorage,
                userId: this.currentUserId,
                onEvict: (_sid, key) => { this.appliedReaderMetadata.delete(key); },
            });
        }
        return this.seriesOverrideStore;
    }

    public applyReaderMeta(
        storageKey: string,
        meta: ReaderMeta,
        options?: { preserveMru?: boolean; deferEvict?: boolean },
    ): string[] {
        const changedKeys = changedMetaKeys(this.readReaderMeta(storageKey), meta);
        const seriesStore = this.getSeriesOverrideStore();
        const seriesId = seriesStore?.extractSeriesId(storageKey) ?? null;
        if (seriesId && seriesStore) {
            if (Object.keys(meta).length === 0) {
                this.appliedReaderMetadata.delete(storageKey);
                seriesStore.remove(seriesId);
            } else {
                if (changedKeys.length > 0) this.appliedReaderMetadata.set(storageKey, meta);
                const writeRes = seriesStore.write(seriesId, meta, {}, {
                    preserveMru: options?.preserveMru,
                    deferEvict: options?.deferEvict,
                });
                if (!options?.deferEvict && writeRes.evictedSeriesIds.length > 0) {
                    void this.deleteRemoteClientSettings(
                        writeRes.evictedSeriesIds.map((sid) => SERIES_META_SETTING_PREFIX + sid),
                    );
                }
            }
            return changedKeys;
        }
        if (changedKeys.length > 0) this.appliedReaderMetadata.set(storageKey, meta);
        const stored = readJSONStorageWithLegacy<ReaderMeta | undefined>(storageKey, null, undefined);
        if (!stored || changedMetaKeys(stored, meta).length > 0) RawLocalStorage.writeJSON(storageKey, meta);
        return changedKeys;
    }

    public readGlobalMeta(): ReaderMeta {
        return this.readReaderMeta(this.globalMetaKey(), this.isPrimaryAdmin() ? LEGACY_GLOBAL_META_KEY : null);
    }

    public readSeriesMeta(seriesId: string): ReaderMeta {
        const meta = this.readReaderMeta(
            this.seriesMetaKey(seriesId),
            this.isPrimaryAdmin() ? `${LEGACY_SERIES_META_PREFIX}${seriesId}` : null,
        );
        if (Object.keys(meta).length > 0) {
            const evicted = this.getSeriesOverrideStore()?.touch(seriesId) ?? [];
            if (evicted.length > 0) {
                void this.deleteRemoteClientSettings(evicted.map((sid) => SERIES_META_SETTING_PREFIX + sid));
            }
        }
        return meta;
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
        const nodes = Object.entries(this.readGlobalMeta()).map(([key, value]) => ({ __typename: 'GlobalMetaType', key, value }));
        return {
            metas: {
                __typename: 'GlobalMetaNodeList',
                nodes,
                pageInfo: { __typename: 'PageInfo', endCursor: null, hasNextPage: false, hasPreviousPage: false, startCursor: null },
                totalCount: nodes.length,
            },
        };
    }

    public getMangaMeta(mangaId: number) {
        const seriesId = this.hooks.getSeriesIdForManga(mangaId) ?? String(mangaId);
        return Object.entries(this.readSeriesMeta(seriesId)).map(([key, value]) => ({ __typename: 'MangaMetaType', mangaId, key, value }));
    }

    public isAutoWebtoonDetected(mangaId: number): boolean {
        const seriesId = this.hooks.getSeriesIdForManga(mangaId);
        return seriesId ? this.readSeriesMeta(seriesId).fk115_autoWebtoonDetected === '1' : false;
    }

    public markAutoWebtoonDetected(mangaId: number): void {
        if (this.identityMismatch || !this.currentUserId) return;
        const seriesId = this.hooks.getSeriesIdForManga(mangaId);
        if (!seriesId) return;
        const storageKey = this.seriesMetaKey(seriesId);
        if (!storageKey) return;
        const metaMap = this.readSeriesMeta(seriesId);
        if (metaMap.fk115_autoWebtoonDetected === '1') return;
        this.applyReaderMeta(storageKey, { ...metaMap, fk115_autoWebtoonDetected: '1' });
    }

    private acknowledgeMetaChanges(key: string, sent: MetaChanges): void {
        const pending = this.readPendingMeta();
        const current = pending[key];
        if (!current) return;
        for (const [field, value] of Object.entries(sent)) {
            if (current[field] === value) delete current[field];
        }
        if (Object.keys(current).length === 0) delete pending[key];
        RawLocalStorage.writeJSON(this.pendingMetaKey(), pending);
    }

    public async syncClientSettings(edits: PendingMeta): Promise<void> {
        if (!this.currentUserId || this.identityMismatch || Object.keys(edits).length === 0) return;
        const pending = this.readPendingMeta();
        for (const [key, changes] of Object.entries(edits)) {
            pending[key] = { ...pending[key], ...changes };
        }
        RawLocalStorage.writeJSON(this.pendingMetaKey(), pending);
        await this.clientSettingsSyncPromise;
        // If an earlier request was in flight, it may already have sent these edits.
        if (Object.keys(this.readPendingMeta()).length > 0) await this.ensureClientSettingsSynced(true);
    }

    public getLivePage(chapterId: number): number | undefined { return this.livePages.get(chapterId); }
    public setLivePage(chapterId: number, pageIndex: number): void { this.livePages.set(chapterId, pageIndex); this.hooks.onLivePageChanged(chapterId, pageIndex); }

    public recordViewportPage(chapterId: number, pageIndex: number, endReached: boolean): void {
        const chapter = this.hooks.getChapterById(chapterId);
        if (!chapter?.pageCount || pageIndex < 0 || pageIndex >= chapter.pageCount) return;

        this.setLivePage(chapterId, pageIndex);
        if (this.incognito || this.identityMismatch || !this.currentUserId) return;

        const lastPageRead = endReached ? chapter.pageCount - 1 : pageIndex;
        const completed = chapter.isRead || lastPageRead === chapter.pageCount - 1;
        if (chapter.lastPageRead === lastPageRead && chapter.isRead === completed) return;

        chapter.lastPageRead = lastPageRead;
        chapter.isRead = completed;
        this.queueProgressWrite(chapter.bookId, { page: lastPageRead + 1, completed }, completed);
    }

    public cancelAllPendingProgress(): void {
        this.progressWrites.forEach(({ timer, inFlight }) => {
            clearTimeout(timer);
            inFlight?.controller.abort();
        });
        this.progressWrites.clear();
    }

    public notifyProgressDrained(write: ProgressWrite): void {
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

    public hasUnconfirmedProgress(): boolean {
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
            waits.push(
                new Promise<void>((resolve) => {
                    const wrapped = () => resolve();
                    if (!write.drainWaiters) write.drainWaiters = new Set();
                    write.drainWaiters.add(wrapped);
                    registrations.push({ write, resolve: wrapped });
                }),
            );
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
            registrations.forEach(({ write, resolve }) => write.drainWaiters?.delete(resolve));
        }
        return timedOut || this.hasUnconfirmedProgress();
    }

    private pendingProgressPrefix(): string { return PENDING_PROGRESS_PREFIX + encodeURIComponent(this.currentUserId ?? '') + ':'; }
    private pendingProgressKey(bookId: string): string { return this.pendingProgressPrefix() + encodeURIComponent(bookId); }
    private progressWriterKey(): string { return PROGRESS_WRITER_PREFIX + encodeURIComponent(this.currentUserId ?? ''); }

    private loadProgressWriter(): void {
        try {
            const saved = JSON.parse(sessionStorage.getItem(this.progressWriterKey()) ?? 'null');
            if (
                typeof saved?.id === 'string' &&
                /^[a-f0-9]{32}$/.test(saved.id) &&
                Number.isSafeInteger(saved.sequence) &&
                saved.sequence >= 0
            ) {
                this.progressWriter = saved.id;
                this.progressSequence = saved.sequence;
                return;
            }
        } catch {
            // A tab can still write progress when session storage is unavailable.
        }
        this.progressWriter = Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) =>
            byte.toString(16).padStart(2, '0'),
        ).join('');
    }

    private localPendingProgressKey(userId = this.currentUserId ?? ''): string { return userId ? PENDING_PROGRESS_PREFIX + encodeURIComponent(userId) : ''; }
    private getProgressWriterId(): string {
        if (!this.progressWriter && !this.incognito && !this.identityMismatch && this.currentUserId) this.loadProgressWriter();
        return this.progressWriter;
    }

    private readLocalPendingProgressMap(
        userId = this.currentUserId ?? '',
    ): Record<string, LocalPendingProgressRecord> {
        if (this.incognito || !userId) return {};
        const key = this.localPendingProgressKey(userId);
        if (!key) return {};
        const raw = RawLocalStorage.get(key);
        if (!raw) return {};
        try {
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
        if (this.incognito || !userId) return;
        const key = this.localPendingProgressKey(userId);
        if (!key) return;
        const entries = Object.entries(map);
        if (entries.length === 0) {
            if (!RawLocalStorage.remove(key)) RawLocalStorage.set(key, '{}');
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
        RawLocalStorage.writeJSON(key, nextMap);
    }

    public observeResponseClock(resp: Response): void {
        const serverMs =
            parseOptionalTimestampMs(resp.headers?.get('X-FK115-Progress-Updated-At')) ||
            parseOptionalTimestampMs(resp.headers?.get('Date'));
        if (serverMs > 0) this.serverClockOffsetMs = Math.round(serverMs - Date.now());
    }

    private updateBookServerBaseline(bookId: string, rawTimestamp?: string | null): void {
        if (!bookId || typeof rawTimestamp !== 'string') return;
        const trimmed = rawTimestamp.trim();
        const nextMs = parseOptionalTimestampMs(trimmed);
        if (!(nextMs > 0)) return;
        const existing = this.bookServerBaselines.get(bookId);
        const shouldAdvance = typeof compareSubsecondTimestamps === 'function'
            ? !existing || compareSubsecondTimestamps(trimmed, existing) >= 0
            : !(parseOptionalTimestampMs(existing) > 0) || nextMs >= parseOptionalTimestampMs(existing);
        if (shouldAdvance) this.bookServerBaselines.set(bookId, trimmed);
    }

    private getLocalBookSnapshotStore(): LocalBookSnapshotStore | null {
        if (typeof LocalBookSnapshotStore !== 'function' || !this.currentUserId) return null;
        if (!this.localBookSnapshotStore || this.localBookSnapshotStoreUser !== this.currentUserId) {
            this.localBookSnapshotStoreUser = this.currentUserId;
            this.localBookSnapshotStore = new LocalBookSnapshotStore(RawLocalStorage, this.currentUserId);
            this.localBookSnapshots.clear();
            for (const [id, snap] of Object.entries(this.localBookSnapshotStore.readAll())) {
                this.localBookSnapshots.set(id, snap);
            }
        }
        return this.localBookSnapshotStore;
    }

    public getLocalBookSnapshot(bookId: string): LocalBookSnapshot | null {
        const canonical = this.hooks.canonicalizeBookId(bookId);
        const store = this.getLocalBookSnapshotStore();
        const hit = this.localBookSnapshots.get(canonical) ?? store?.get(canonical) ?? (bookId !== canonical ? (this.localBookSnapshots.get(bookId) ?? store?.get(bookId)) : null);
        if (hit) this.localBookSnapshots.set(canonical, hit);
        return hit ?? null;
    }

    public recordLocalBookSnapshot(bookId: string, page: number, updatedAt: string, completed = false): void {
        if (this.incognito || this.identityMismatch || !bookId) return;
        const canonical = this.hooks.canonicalizeBookId(bookId);
        const trimmed = typeof updatedAt === 'string' ? updatedAt.trim() : '';
        if (page < 1 || !(parseOptionalTimestampMs(trimmed) > 0)) return;
        const snap: LocalBookSnapshot = { page: Math.floor(page), completed: Boolean(completed), updatedAt: trimmed };
        this.localBookSnapshots.set(canonical, snap);
        this.getLocalBookSnapshotStore()?.set(canonical, snap);
    }

    public capturePreOpenBookSnapshot(rawBookId: string, book: KomgaBookProgressInput, resp?: Response, pageOneBased?: number): void {
        if (typeof resolvePreOpenBookSnapshot !== 'function') return;
        const canonical = book?.id || this.hooks.canonicalizeBookId(rawBookId);
        if (!canonical) return;
        const prior = this.getLocalBookSnapshot(canonical) ?? (rawBookId !== canonical ? this.getLocalBookSnapshot(rawBookId) : null);
        const pendingMap = this.readLocalPendingProgressMap();
        const pending = pendingMap[canonical] ?? (rawBookId !== canonical ? pendingMap[rawBookId] : undefined);
        const resolved = resolvePreOpenBookSnapshot(prior, pending, book?.readProgress, resp?.headers?.get('Date'), pageOneBased);
        this.preOpenBookSnapshots.set(canonical, resolved.preOpen);
        if (resolved.seedLocal) this.recordLocalBookSnapshot(canonical, resolved.seedLocal.page, resolved.seedLocal.updatedAt, Boolean(resolved.seedLocal.completed));
    }

    public syncProgressClock(
        remoteUpdatedAt: string,
        bookId?: string,
        snapshot?: { page?: number; completed?: boolean },
    ): void {
        const trimmed = typeof remoteUpdatedAt === 'string' ? remoteUpdatedAt.trim() : '';
        if (!trimmed) return;
        this.progressClock?.observe(trimmed);
        if (!bookId) return;
        const canonical = this.hooks.canonicalizeBookId(bookId);
        this.updateBookServerBaseline(canonical, trimmed);
        const isNewer = (next: string, prev?: string | null) =>
            !prev || (typeof compareSubsecondTimestamps === 'function' ? compareSubsecondTimestamps(next, prev) > 0 : parseOptionalTimestampMs(next) > parseOptionalTimestampMs(prev));
        const isAtLeastAsNew = (next: string, prev?: string | null) =>
            !prev || (typeof compareSubsecondTimestamps === 'function' ? compareSubsecondTimestamps(next, prev) >= 0 : parseOptionalTimestampMs(next) >= parseOptionalTimestampMs(prev));
        const pendingWrite = this.progressWrites.get(canonical);
        if (pendingWrite?.pending && !pendingWrite.pending.isReplay) {
            if (isNewer(trimmed, pendingWrite.pending.serverBaselineUpdatedAt)) pendingWrite.pending.serverBaselineUpdatedAt = trimmed;
            const tick = this.progressClock?.next();
            if (tick) {
                pendingWrite.pending.updatedAt = tick.ms;
                pendingWrite.pending.updatedAtSubMsNanos = tick.subMsNanos > 0 ? tick.subMsNanos : undefined;
            }
        }
        const explicitPage =
            typeof snapshot?.page === 'number' && Number.isFinite(snapshot.page) && snapshot.page >= 1
                ? Math.floor(snapshot.page)
                : undefined;
        const chap = this.hooks.findChapterByBookId(canonical);
        const liveIdx = chap ? this.livePages.get(chap.chapterId) : undefined;
        const livePage = typeof liveIdx === 'number' && Number.isFinite(liveIdx) && liveIdx >= 0 ? Math.floor(liveIdx) + 1 : undefined;
        const existingSnap = this.preOpenBookSnapshots.get(canonical) ?? this.getLocalBookSnapshot(canonical);
        if (explicitPage !== undefined) {
            const nextUpdatedAt = existingSnap && !isAtLeastAsNew(trimmed, existingSnap.updatedAt) ? existingSnap.updatedAt : trimmed;
            const nextCompleted = typeof snapshot?.completed === 'boolean' ? snapshot.completed : Boolean(existingSnap?.completed);
            const updated: LocalBookSnapshot = { page: explicitPage, completed: nextCompleted, updatedAt: nextUpdatedAt };
            if (this.preOpenBookSnapshots.has(canonical)) this.preOpenBookSnapshots.set(canonical, updated);
            this.recordLocalBookSnapshot(canonical, updated.page, updated.updatedAt, Boolean(updated.completed));
        } else if (existingSnap && isNewer(trimmed, existingSnap.updatedAt)) {
            const updated: LocalBookSnapshot = { ...existingSnap, page: livePage ?? existingSnap.page, updatedAt: trimmed };
            if (this.preOpenBookSnapshots.has(canonical)) this.preOpenBookSnapshots.set(canonical, updated);
            this.recordLocalBookSnapshot(canonical, updated.page, updated.updatedAt, Boolean(updated.completed));
        } else if (this.preOpenBookSnapshots.has(canonical) && this.preOpenBookSnapshots.get(canonical) === null) {
            this.preOpenBookSnapshots.set(canonical, { page: livePage ?? 1, completed: false, updatedAt: trimmed });
        }
    }

    public getBookProgressTimestamp(bookId: string): string | number | null {
        const canonical = this.hooks.canonicalizeBookId(bookId);
        const pending = this.readLocalPendingProgressMap()[canonical];
        const pendingTs = pending && Number(pending.updatedAt) > 0 ? pending.updatedAt : null;
        if (typeof resolveBookProgressTimestamp === 'function') {
            return resolveBookProgressTimestamp(
                this.preOpenBookSnapshots.has(canonical),
                this.preOpenBookSnapshots.get(canonical),
                this.getLocalBookSnapshot(canonical),
                pendingTs,
                this.bookServerBaselines.get(canonical) ?? null,
            );
        }
        return this.bookServerBaselines.get(canonical) ?? pendingTs;
    }

    private resolveProgressClockOffsetMs(entry?: ProgressEntry): number {
        if (typeof entry?.serverClockOffsetMs === 'number' && Number.isFinite(entry.serverClockOffsetMs)) return Math.round(entry.serverClockOffsetMs);
        if (this.serverClockOffsetMs !== null && Number.isFinite(this.serverClockOffsetMs)) return Math.round(this.serverClockOffsetMs);
        return 0;
    }

    private formatCalibratedClientUpdatedAt(entry: ProgressEntry): string | undefined {
        const rawUpdatedAt = Number(entry.updatedAt);
        if (!(rawUpdatedAt > 0) || !Number.isFinite(rawUpdatedAt)) return undefined;
        const calibratedMs = rawUpdatedAt + this.resolveProgressClockOffsetMs(entry);
        if (!isSafeDateMs(calibratedMs)) return undefined;
        const subMsNanos = typeof entry.updatedAtSubMsNanos === 'number' && entry.updatedAtSubMsNanos > 0 ? Math.floor(entry.updatedAtSubMsNanos) : 0;
        if (subMsNanos > 0 && typeof formatSubsecondTimestampISO === 'function') return formatSubsecondTimestampISO({ ms: calibratedMs, subMsNanos });
        return new Date(calibratedMs).toISOString();
    }

    private applyEstimatedBaselineFromResponse(bookId: string, resp?: Response, onlyIfMissing = false): void {
        const dateMs = parseOptionalTimestampMs(resp?.headers?.get('Date'));
        if (isSafeDateMs(dateMs)) {
            this.updateBookServerBaseline(bookId, new Date(dateMs).toISOString());
            return;
        }
        if (
            (!onlyIfMissing || !this.bookServerBaselines.has(bookId)) &&
            this.serverClockOffsetMs !== null &&
            Number.isFinite(this.serverClockOffsetMs)
        ) {
            const estimatedMs = Date.now() + this.serverClockOffsetMs;
            if (isSafeDateMs(estimatedMs)) this.updateBookServerBaseline(bookId, new Date(estimatedMs).toISOString());
        }
    }

    public recordBookServerBaseline(book: KomgaBookProgressInput, resp?: Response): void {
        if (!book?.id) return;
        if (book.readProgress) {
            this.updateBookServerBaseline(book.id, book.readProgress.lastModified || book.readProgress.readDate || '');
            return;
        }
        this.applyEstimatedBaselineFromResponse(book.id, resp, true);
    }

    private advanceBookServerBaselineFromResponse(bookId: string, resp: Response, isReplay: boolean): void {
        if (resp.headers?.get('X-FK115-Progress-Stale')?.trim() === '1') return;
        const headerUpdatedAt = resp.headers?.get('X-FK115-Progress-Updated-At');
        if (parseOptionalTimestampMs(headerUpdatedAt) > 0) {
            this.updateBookServerBaseline(bookId, headerUpdatedAt);
            return;
        }
        if (!isReplay) this.applyEstimatedBaselineFromResponse(bookId, resp, false);
    }

    private resolvePendingServerMetadata(
        bookId: string, entry?: ProgressEntry, existing?: LocalPendingProgressRecord,
    ): { serverBaselineUpdatedAt?: string; serverClockOffsetMs?: number } {
        const rawBaseline = entry?.serverBaselineUpdatedAt || this.bookServerBaselines.get(bookId) || existing?.serverBaselineUpdatedAt || '';
        const serverBaselineUpdatedAt = parseOptionalTimestampMs(rawBaseline) > 0 ? rawBaseline.trim() : undefined;
        let serverClockOffsetMs: number | undefined;
        if (typeof entry?.serverClockOffsetMs === 'number' && Number.isFinite(entry.serverClockOffsetMs)) serverClockOffsetMs = Math.round(entry.serverClockOffsetMs);
        else if (this.serverClockOffsetMs !== null && Number.isFinite(this.serverClockOffsetMs)) serverClockOffsetMs = Math.round(this.serverClockOffsetMs);
        else if (typeof existing?.serverClockOffsetMs === 'number' && Number.isFinite(existing.serverClockOffsetMs)) serverClockOffsetMs = Math.round(existing.serverClockOffsetMs);
        return { ...(serverBaselineUpdatedAt ? { serverBaselineUpdatedAt } : {}), ...(serverClockOffsetMs !== undefined ? { serverClockOffsetMs } : {}) };
    }

    private resolvePendingBookContext(canonicalBookId: string, existing?: LocalPendingProgressRecord) {
        const chapter = this.hooks.findChapterByBookId(canonicalBookId);
        const active = this.hooks.getActiveContext();
        const rawSeriesId = chapter?.seriesId || (canonicalBookId === active.bookId ? active.seriesId || '' : '') || existing?.seriesId || '';
        return { canonicalSeriesId: this.hooks.canonicalizeSeriesId(rawSeriesId), totalPages: chapter?.pageCount || existing?.totalPages || 0 };
    }

    private buildLocalPendingRecord(
        canonicalBookId: string, entry: ProgressEntry, writerId: string, updatedAt: number, existing?: LocalPendingProgressRecord,
    ): LocalPendingProgressRecord {
        const { canonicalSeriesId, totalPages } = this.resolvePendingBookContext(canonicalBookId, existing);
        const serverMeta = this.resolvePendingServerMetadata(canonicalBookId, entry, existing);
        return {
            bookId: canonicalBookId, seriesId: canonicalSeriesId, page: entry.payload ? entry.payload.page : 0,
            totalPages, completed: entry.payload ? Boolean(entry.payload.completed) : false, writerId, sequence: entry.sequence, updatedAt,
            ...(entry.updatedAtSubMsNanos && entry.updatedAtSubMsNanos > 0 ? { updatedAtSubMsNanos: Math.floor(entry.updatedAtSubMsNanos) } : {}),
            ...serverMeta, ...(entry.payload === null ? { deleted: true } : {}),
        };
    }

    private saveLocalPendingProgress(bookId: string, entry: ProgressEntry): void {
        if (this.incognito || this.identityMismatch || !this.currentUserId) return;
        const writerId = (entry.writerId || this.getProgressWriterId()).toLowerCase();
        if (!/^[a-f0-9]{32}$/.test(writerId)) return;
        const canonicalBookId = this.hooks.canonicalizeBookId(bookId);
        const map = this.readLocalPendingProgressMap(this.currentUserId);
        const existing = map[canonicalBookId] ?? (canonicalBookId !== bookId ? map[bookId] : undefined);
        if (existing && existing.writerId === writerId && existing.sequence > entry.sequence) return;
        const updatedAt = Number(entry.updatedAt) > 0 ? Number(entry.updatedAt) : Date.now();
        if (canonicalBookId !== bookId && map[bookId]) delete map[bookId];
        map[canonicalBookId] = this.buildLocalPendingRecord(canonicalBookId, entry, writerId, updatedAt, existing);
        this.writeLocalPendingProgressMap(map, this.currentUserId);
    }

    private markLocalPendingProgressBeaconQueued(bookId: string, entry: ProgressEntry, writerId: string): void {
        if (this.incognito || this.identityMismatch || !this.currentUserId) return;
        const normalizedWriter = writerId.toLowerCase();
        if (!/^[a-f0-9]{32}$/.test(normalizedWriter)) return;
        const canonicalBookId = this.hooks.canonicalizeBookId(bookId);
        const map = this.readLocalPendingProgressMap(this.currentUserId);
        const existing = map[canonicalBookId] ?? (canonicalBookId !== bookId ? map[bookId] : undefined);
        if (existing && existing.writerId.toLowerCase() === normalizedWriter && existing.sequence > entry.sequence) return;
        const now = Date.now();
        if (canonicalBookId !== bookId && map[bookId]) delete map[bookId];
        if (existing && existing.writerId.toLowerCase() === normalizedWriter) {
            const { canonicalSeriesId } = this.resolvePendingBookContext(canonicalBookId, existing);
            const serverMeta = this.resolvePendingServerMetadata(canonicalBookId, entry, existing);
            map[canonicalBookId] = {
                ...existing,
                bookId: canonicalBookId,
                seriesId: canonicalSeriesId,
                ...serverMeta,
                updatedAt: Number(existing.updatedAt) > 0 ? existing.updatedAt : now,
                beaconQueuedAt: now,
            };
        } else {
            map[canonicalBookId] = {
                ...this.buildLocalPendingRecord(canonicalBookId, entry, normalizedWriter, now, existing),
                beaconQueuedAt: now,
            };
        }
        this.writeLocalPendingProgressMap(map, this.currentUserId);
    }

    public reconcileLocalPendingProgressWithBook(
        book: KomgaBookProgressInput,
        resp?: Response,
    ): LocalPendingProgressRecord | null {
        if (!book?.id) return null;
        const canonicalBookId = book.id;
        const canonicalSeriesId = book.seriesId || '';
        this.recordBookServerBaseline(book, resp);
        if (this.incognito || !this.currentUserId) return null;
        const map = this.readLocalPendingProgressMap(this.currentUserId);
        let pendingKey = canonicalBookId;
        let pending = map[canonicalBookId];
        if (!pending) {
            for (const alias of this.hooks.getBookAliasesForCanonical(canonicalBookId)) {
                if (map[alias]) {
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
                write && !write.inFlight && write.pending &&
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
                seriesId: canonicalSeriesId || this.hooks.canonicalizeSeriesId(pending.seriesId),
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
        const canonicalBookId = this.hooks.canonicalizeBookId(bookId);
        const map = this.readLocalPendingProgressMap(this.currentUserId);
        const keysToCheck = new Set<string>([bookId, canonicalBookId, ...this.hooks.getBookAliasesForCanonical(canonicalBookId)]);
        let changed = false;
        for (const key of keysToCheck) {
            const existing = map[key];
            if (!existing || existing.writerId.toLowerCase() !== normalizedWriter || existing.sequence > sequence) {
                continue;
            }
            delete map[key];
            changed = true;
        }
        if (changed) this.writeLocalPendingProgressMap(map, this.currentUserId);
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

    public async replayStoredProgress(): Promise<void> {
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
                        const chapter = this.hooks.findChapterByBookId(bookId);
                        localMap[bookId] = {
                            bookId,
                            seriesId: chapter?.seriesId || '',
                            page: legacyEntry.payload ? legacyEntry.payload.page : 0,
                            totalPages: chapter?.pageCount || 0,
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
        if (migratedLegacy) this.writeLocalPendingProgressMap(localMap, this.currentUserId);
        for (const [bookId, rec] of Object.entries(localMap)) {
            const entry: ProgressEntry = {
                sequence: rec.sequence,
                writerId: rec.writerId,
                updatedAt: rec.updatedAt,
                ...(rec.updatedAtSubMsNanos && rec.updatedAtSubMsNanos > 0 ? { updatedAtSubMsNanos: rec.updatedAtSubMsNanos } : {}),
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

    public queueProgressWrite(bookId: string, payload: ProgressEntry['payload'], flush: boolean): void {
        if (this.incognito || this.identityMismatch || !this.currentUserId) return;
        const canonicalBookId = this.hooks.canonicalizeBookId(bookId);
        const writerId = this.getProgressWriterId();
        const write = this.progressWrites.get(canonicalBookId) ?? { ready: false };
        this.progressWrites.set(canonicalBookId, write);
        this.progressSequence = Math.max(Date.now(), this.progressSequence + 1);
        try {
            sessionStorage.setItem(this.progressWriterKey(), JSON.stringify({ id: writerId, sequence: this.progressSequence }));
        } catch {
            // Keep ordering writes within the current document.
        }
        const baseline = this.bookServerBaselines.get(canonicalBookId);
        const tick = this.progressClock ? this.progressClock.next() : { ms: Date.now(), subMsNanos: 0, iso: new Date().toISOString() };
        write.pending = {
            sequence: this.progressSequence,
            writerId,
            updatedAt: tick.ms,
            ...(tick.subMsNanos > 0 ? { updatedAtSubMsNanos: tick.subMsNanos } : {}),
            ...(baseline ? { serverBaselineUpdatedAt: baseline } : {}),
            ...(this.serverClockOffsetMs !== null && Number.isFinite(this.serverClockOffsetMs)
                ? { serverClockOffsetMs: this.serverClockOffsetMs }
                : {}),
            payload,
        };
        if (payload !== null) {
            const snapTs = this.formatCalibratedClientUpdatedAt(write.pending) ?? tick.iso;
            this.recordLocalBookSnapshot(canonicalBookId, payload.page, snapTs, Boolean(payload.completed));
        } else {
            this.localBookSnapshots.delete(canonicalBookId);
            this.getLocalBookSnapshotStore()?.remove(canonicalBookId);
        }
        this.preOpenBookSnapshots.delete(canonicalBookId);
        clearTimeout(write.timer);

        if (flush || write.ready || document.hidden) {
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
        if (
            !write || write.inFlight || !write.ready || write.pending === undefined ||
            this.identityMismatch || this.incognito || !this.currentUserId
        ) {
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

        // Pre-write to per-user localStorage before issuing PATCH/DELETE so a failed
        // keepalive after tab close or native Back still survives for main-site replay.
        this.saveLocalPendingProgress(bookId, entry);

        try {
            const detachAbortSignal = unloading || this.isUnloading;
            const headers: Record<string, string> = {
                ...this.userBoundHeaders(),
                'X-FK115-Progress-Order': `${writerId}:${entry.sequence}`,
            };
            const rawBaseline =
                entry.serverBaselineUpdatedAt || (!entry.isReplay ? this.bookServerBaselines.get(bookId) : '') || '';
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
            if (payload !== null && resp.headers?.get('X-FK115-Progress-Stale')?.trim() !== '1') {
                const confirmedTs = resp.headers?.get('X-FK115-Progress-Updated-At');
                if (parseOptionalTimestampMs(confirmedTs) > 0) this.recordLocalBookSnapshot(bookId, payload.page, confirmedTs!, Boolean(payload.completed));
            }
            this.removeLocalPendingProgress(bookId, writerId, entry.sequence);
            this.clearLegacySessionPendingProgress(bookId);
        } catch (err) {
            const apiErr = err as KomgaAPIError;
            if (apiErr?.status === 404 || apiErr?.status === 400) {
                this.removeLocalPendingProgress(bookId, writerId, entry.sequence);
                this.clearLegacySessionPendingProgress(bookId);
            } else if (write.inFlight === request && !write.pending) {
                write.pending = entry;
            }
        }
        if (write.inFlight === request && this.progressWrites.get(bookId) === write) {
            write.inFlight = undefined;
            if (!write.pending) {
                this.progressWrites.delete(bookId);
                this.notifyProgressDrained(write);
            } else if (write.ready) {
                void this.sendProgressWrite(bookId);
            } else {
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

    public trySendProgressBeacon(bookId: string, entry: ProgressEntry): boolean {
        if (this.incognito || this.identityMismatch || !this.currentUserId || !entry.payload) return false;
        if (typeof navigator === 'undefined' || typeof navigator.sendBeacon !== 'function') return false;
        if (typeof Blob === 'undefined') return false;
        const writerId = (entry.writerId || this.getProgressWriterId()).toLowerCase();
        if (!/^[a-f0-9]{32}$/.test(writerId)) return false;
        const beaconUrl = this.buildProgressBeaconUrl(bookId);
        const rawBaseline =
            entry.serverBaselineUpdatedAt || (!entry.isReplay ? this.bookServerBaselines.get(bookId) : '') || '';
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
            if (latest) this.saveLocalPendingProgress(bookId, latest);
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
            if (unloading && write.pending && write.inFlight) {
                const superseded = write.inFlight;
                write.inFlight = undefined;
                superseded.controller.abort();
            }
            if (write.pending !== undefined) {
                write.ready = true;
                void this.sendProgressWrite(bookId, unloading);
            }
        }
    }
}
