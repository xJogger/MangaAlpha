/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// CH-18: Monotonic sub-second progress clock & non-blocking cross-device
// progress conflict controller (single background probe, strict timestamp
// ordering, narrow-enum state machine, zero infinite retry).
// INVARIANT(§3.7)

const MAX_SAFE_DATE_MS = 8.64e15;
const SUB_MS_NANOS_PER_MS = 1_000_000;
const MONOTONIC_SUB_MS_STEP_NANOS = 1_000; // 1 microsecond per same-ms / rollback tick

const ISO_SUBSECOND_RE =
    /^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.(\d+))?(Z|[+-]\d{2}:?\d{2})$/i;

export interface SubsecondTimestamp {
    /** Integer UTC epoch milliseconds. */
    ms: number;
    /** Sub-millisecond nanoseconds in [0, 999_999]. */
    subMsNanos: number;
}

export interface MonotonicTick extends SubsecondTimestamp {
    iso: string;
}

export function isValidSafeDateMs(ms: number): boolean {
    return Number.isFinite(ms) && ms > 0 && ms <= MAX_SAFE_DATE_MS;
}

function normalizeSubsecond(ms: number, subMsNanos: number): SubsecondTimestamp | null {
    if (!Number.isFinite(ms) || !Number.isFinite(subMsNanos)) return null;
    let wholeMs = Math.floor(ms);
    let nanos = Math.floor(subMsNanos);
    if (nanos >= SUB_MS_NANOS_PER_MS || nanos < 0) {
        const carry = Math.floor(nanos / SUB_MS_NANOS_PER_MS);
        wholeMs += carry;
        nanos -= carry * SUB_MS_NANOS_PER_MS;
    }
    if (!isValidSafeDateMs(wholeMs)) return null;
    return { ms: wholeMs, subMsNanos: nanos };
}

export function parseSubsecondTimestamp(
    raw: string | number | SubsecondTimestamp | null | undefined,
): SubsecondTimestamp | null {
    if (raw === null || raw === undefined) return null;
    if (typeof raw === 'object') {
        return normalizeSubsecond(raw.ms, raw.subMsNanos);
    }
    if (typeof raw === 'number') {
        if (!Number.isFinite(raw) || raw <= 0 || raw > MAX_SAFE_DATE_MS) return null;
        const wholeMs = Math.floor(raw);
        const fracNanos = Math.round((raw - wholeMs) * SUB_MS_NANOS_PER_MS);
        return normalizeSubsecond(wholeMs, fracNanos);
    }
    if (typeof raw !== 'string') return null;
    const trimmed = raw.trim();
    if (!trimmed) return null;

    const match = ISO_SUBSECOND_RE.exec(trimmed);
    if (match) {
        const basePart = match[1];
        const rawFrac = match[2] ?? '';
        const tzPart = match[3];
        const paddedFrac = rawFrac.padEnd(9, '0').slice(0, 9);
        const msFrac = paddedFrac.slice(0, 3);
        const subMsNanos = Number(paddedFrac.slice(3, 9));
        const ms = Date.parse(`${basePart}.${msFrac}${tzPart}`);
        return normalizeSubsecond(ms, subMsNanos);
    }

    const fallbackMs = Date.parse(trimmed);
    return normalizeSubsecond(fallbackMs, 0);
}

export function formatSubsecondTimestampISO(ts: SubsecondTimestamp | null | undefined): string | undefined {
    if (!ts) return undefined;
    const norm = normalizeSubsecond(ts.ms, ts.subMsNanos);
    if (!norm) return undefined;
    const baseIso = new Date(norm.ms).toISOString();
    if (norm.subMsNanos === 0) return baseIso;
    const subDigits = String(norm.subMsNanos).padStart(6, '0').replace(/0+$/, '');
    return baseIso.replace(/Z$/, `${subDigits}Z`);
}

export function compareSubsecondTimestamps(
    a: string | number | SubsecondTimestamp | null | undefined,
    b: string | number | SubsecondTimestamp | null | undefined,
): -1 | 0 | 1 {
    const parsedA = parseSubsecondTimestamp(a);
    const parsedB = parseSubsecondTimestamp(b);
    if (!parsedA && !parsedB) return 0;
    if (!parsedA) return -1;
    if (!parsedB) return 1;
    if (parsedA.ms !== parsedB.ms) return parsedA.ms < parsedB.ms ? -1 : 1;
    if (parsedA.subMsNanos !== parsedB.subMsNanos) {
        return parsedA.subMsNanos < parsedB.subMsNanos ? -1 : 1;
    }
    return 0;
}

/**
 * Strictly monotonic sub-second timestamp generator.
 * Guarantees every successive tick is strictly greater than the previous tick
 * even within the same millisecond or across wall-clock rollbacks.
 */
export class MonotonicProgressClock {
    private lastMs = 0;

    private lastSubMsNanos = 0;

    private readonly nowMsFn: () => number;

    constructor(nowMsFn: () => number = () => Date.now()) {
        this.nowMsFn = nowMsFn;
    }

    public current(): SubsecondTimestamp | null {
        if (!isValidSafeDateMs(this.lastMs)) return null;
        return { ms: this.lastMs, subMsNanos: this.lastSubMsNanos };
    }

    public observe(raw: string | number | SubsecondTimestamp | null | undefined): SubsecondTimestamp | null {
        const parsed = parseSubsecondTimestamp(raw);
        if (!parsed) return this.current();
        if (compareSubsecondTimestamps(parsed, this.current()) > 0) {
            this.lastMs = parsed.ms;
            this.lastSubMsNanos = parsed.subMsNanos;
        }
        return this.current();
    }

    public next(nowMs?: number): MonotonicTick {
        const rawWall = typeof nowMs === 'number' && Number.isFinite(nowMs) ? nowMs : this.nowMsFn();
        const wallMs = Math.max(1, Math.floor(rawWall));
        if (wallMs > this.lastMs) {
            this.lastMs = wallMs;
            this.lastSubMsNanos = 0;
        } else {
            const baseMs = this.lastMs > 0 ? this.lastMs : wallMs;
            const advanced = normalizeSubsecond(baseMs, this.lastSubMsNanos + MONOTONIC_SUB_MS_STEP_NANOS);
            if (advanced) {
                this.lastMs = advanced.ms;
                this.lastSubMsNanos = advanced.subMsNanos;
            } else {
                this.lastMs = Math.min(MAX_SAFE_DATE_MS, baseMs);
                this.lastSubMsNanos = SUB_MS_NANOS_PER_MS - 1;
            }
        }
        const iso = formatSubsecondTimestampISO({ ms: this.lastMs, subMsNanos: this.lastSubMsNanos })
            ?? new Date(this.lastMs).toISOString();
        return { ms: this.lastMs, subMsNanos: this.lastSubMsNanos, iso };
    }
}

export type ProgressConflictPhase =
    | 'idle'
    | 'probing'
    | 'clean'
    | 'conflict'
    | 'jumped'
    | 'dismissed'
    | 'failed';

export interface RemoteBookProgressSnapshot {
    /** 1-based page number from the remote server. */
    page: number;
    completed: boolean;
    /** RFC3339 / RFC3339Nano timestamp (lastModified or readDate). */
    updatedAt: string;
}

export interface ProgressConflictInfo {
    bookId: string;
    localPage: number;
    remotePage: number;
    remoteCompleted: boolean;
    remoteUpdatedAt: string;
}

export interface ProgressConflictState {
    phase: ProgressConflictPhase;
    bookId: string;
    localPage: number;
    probeAttempts: number;
    conflict: ProgressConflictInfo | null;
}

export interface EnterBookConflictProbeParams {
    bookId: string;
    /** 1-based page immediately rendered on local zero-wait open. */
    localPage: number;
    totalPages?: number;
    localUpdatedAt?: string | number | SubsecondTimestamp | null;
    probe: (signal: AbortSignal) => Promise<RemoteBookProgressSnapshot | null>;
}

export const LOCAL_BOOK_SNAPSHOT_LIMIT = 256;
export const LOCAL_BOOK_SNAPSHOTS_PREFIX = 'fk115_reader_book_snapshots_v1:u:';

export interface LocalBookSnapshot {
    /** 1-based page number last opened/read locally on this browser. */
    page: number;
    completed?: boolean;
    /** RFC3339 / RFC3339Nano timestamp of the local snapshot. */
    updatedAt: string;
}

export interface LocalBookSnapshotStorageAdapter {
    get(key: string): string | null;
    set(key: string, value: string): boolean;
    remove(key: string): boolean;
}

/**
 * Per-user MRU-bounded store of local per-book reading snapshots, physically
 * separated from `bookServerBaselines` so `prepareEntry` server hydration
 * never self-pollutes CH-18 conflict detection.
 */
export class LocalBookSnapshotStore {
    private readonly storage: LocalBookSnapshotStorageAdapter;

    private readonly storageKey: string;

    private readonly maxEntries: number;

    constructor(
        storage: LocalBookSnapshotStorageAdapter,
        userId: string,
        maxEntries = LOCAL_BOOK_SNAPSHOT_LIMIT,
    ) {
        this.storage = storage;
        const cleanUser = String(userId || '').trim();
        this.storageKey = cleanUser ? `${LOCAL_BOOK_SNAPSHOTS_PREFIX}${encodeURIComponent(cleanUser)}` : '';
        this.maxEntries = Math.max(1, Math.floor(Number.isFinite(maxEntries) ? maxEntries : LOCAL_BOOK_SNAPSHOT_LIMIT));
    }

    public readAll(): Record<string, LocalBookSnapshot> {
        if (!this.storageKey) return {};
        const raw = this.storage.get(this.storageKey);
        if (!raw) return {};
        try {
            const parsed: unknown = JSON.parse(raw);
            if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return {};
            const out: Record<string, LocalBookSnapshot> = {};
            for (const [bookId, val] of Object.entries(parsed as Record<string, unknown>)) {
                if (!bookId || !val || typeof val !== 'object' || Array.isArray(val)) continue;
                const rec = val as Partial<LocalBookSnapshot>;
                if (!Number.isSafeInteger(rec.page) || Number(rec.page) < 1) continue;
                if (typeof rec.updatedAt !== 'string' || !parseSubsecondTimestamp(rec.updatedAt)) continue;
                out[bookId] = {
                    page: Number(rec.page),
                    ...(typeof rec.completed === 'boolean' ? { completed: rec.completed } : {}),
                    updatedAt: rec.updatedAt.trim(),
                };
            }
            return out;
        } catch {
            return {};
        }
    }

    private persistAll(map: Record<string, LocalBookSnapshot>): void {
        if (!this.storageKey) return;
        const entries = Object.entries(map);
        if (entries.length === 0) {
            this.storage.remove(this.storageKey);
            return;
        }
        const trimmed = entries.length > this.maxEntries ? Object.fromEntries(entries.slice(-this.maxEntries)) : map;
        try {
            this.storage.set(this.storageKey, JSON.stringify(trimmed));
        } catch {
            // Ignore restricted storage quota errors.
        }
    }

    public get(bookId: string): LocalBookSnapshot | null {
        if (!bookId || !this.storageKey) return null;
        const map = this.readAll();
        return Object.prototype.hasOwnProperty.call(map, bookId) ? map[bookId] : null;
    }

    public set(bookId: string, snapshot: LocalBookSnapshot): LocalBookSnapshot | null {
        if (!bookId || !this.storageKey) return null;
        const page = Math.floor(Number(snapshot.page) || 0);
        const updatedAt = typeof snapshot.updatedAt === 'string' ? snapshot.updatedAt.trim() : '';
        if (page < 1 || !parseSubsecondTimestamp(updatedAt)) return null;
        const map = this.readAll();
        // Delete before re-inserting so Object.entries preserves MRU order (newest at tail).
        delete map[bookId];
        const next: LocalBookSnapshot = {
            page,
            ...(typeof snapshot.completed === 'boolean' ? { completed: snapshot.completed } : {}),
            updatedAt,
        };
        map[bookId] = next;
        this.persistAll(map);
        return next;
    }

    public remove(bookId: string): void {
        if (!bookId || !this.storageKey) return;
        const map = this.readAll();
        if (!Object.prototype.hasOwnProperty.call(map, bookId)) return;
        delete map[bookId];
        this.persistAll(map);
    }
}

export interface PendingProgressSnapshotInput {
    page: number;
    completed?: boolean;
    updatedAt: number;
    updatedAtSubMsNanos?: number;
    serverClockOffsetMs?: number;
    deleted?: boolean;
}

export interface RemoteProgressLike {
    page?: number | null;
    completed?: boolean;
    readDate?: string | null;
    lastModified?: string | null;
}

/**
 * Resolves the pre-open local baseline snapshot for a book BEFORE `prepareEntry`
 * updates `bookServerBaselines` with the remote response. Prevents self-pollution
 * where comparing the freshly overwritten remote timestamp against itself always
 * evaluates to `clean`.
 */
export function resolvePreOpenBookSnapshot(
    priorSnapshot: LocalBookSnapshot | null,
    pending: PendingProgressSnapshotInput | null | undefined,
    remoteProgress: RemoteProgressLike | null | undefined,
    responseDateHeader?: string | null,
    pageOneBased?: number,
): { preOpen: LocalBookSnapshot | null; seedLocal?: LocalBookSnapshot } {
    let pendingSnap: LocalBookSnapshot | null = null;
    if (pending && !pending.deleted && pending.page >= 1 && Number(pending.updatedAt) > 0) {
        const offset =
            typeof pending.serverClockOffsetMs === 'number' && Number.isFinite(pending.serverClockOffsetMs)
                ? Math.round(pending.serverClockOffsetMs)
                : 0;
        const iso = formatSubsecondTimestampISO({
            ms: Number(pending.updatedAt) + offset,
            subMsNanos: pending.updatedAtSubMsNanos && pending.updatedAtSubMsNanos > 0
                ? Math.floor(pending.updatedAtSubMsNanos)
                : 0,
        });
        if (iso) {
            pendingSnap = { page: pending.page, completed: Boolean(pending.completed), updatedAt: iso };
        }
    }

    const effectivePrior =
        priorSnapshot && pendingSnap
            ? compareSubsecondTimestamps(pendingSnap.updatedAt, priorSnapshot.updatedAt) > 0
                ? pendingSnap
                : priorSnapshot
            : (priorSnapshot ?? pendingSnap);
    if (effectivePrior) {
        return { preOpen: effectivePrior };
    }

    const remotePage = remoteProgress && Number(remoteProgress.page) > 0 ? Math.floor(Number(remoteProgress.page)) : 0;
    const remoteTs = String(remoteProgress?.lastModified || remoteProgress?.readDate || '').trim();
    if (pageOneBased !== undefined && remotePage > 0 && remotePage !== pageOneBased) {
        return { preOpen: null };
    }
    if (remotePage > 0 && parseSubsecondTimestamp(remoteTs)) {
        const seeded: LocalBookSnapshot = {
            page: remotePage,
            completed: Boolean(remoteProgress?.completed),
            updatedAt: remoteTs,
        };
        return { preOpen: seeded, seedLocal: seeded };
    }
    const dateMs = typeof responseDateHeader === 'string' && responseDateHeader.trim()
        ? Date.parse(responseDateHeader.trim())
        : 0;
    if (isValidSafeDateMs(dateMs)) {
        return {
            preOpen: {
                page: pageOneBased && pageOneBased >= 1 ? pageOneBased : 1,
                completed: false,
                updatedAt: new Date(dateMs).toISOString(),
            },
        };
    }
    return { preOpen: null };
}

/**
 * Selects the local baseline timestamp used by CH-18 conflict probes, ensuring
 * an entry's captured pre-open snapshot (or persisted local snapshot) takes strict
 * precedence over `bookServerBaselines`.
 */
export function resolveBookProgressTimestamp(
    hasPreOpen: boolean,
    preOpen: LocalBookSnapshot | null | undefined,
    localSnap: LocalBookSnapshot | null | undefined,
    pendingTs: number | null,
    serverBaseline: string | null,
): string | number | null {
    const pickNewer = (base: string | null, pending: number | null): string | number | null => {
        if (base && pending) {
            return compareSubsecondTimestamps(pending, base) > 0 ? pending : base;
        }
        return base ?? pending;
    };
    if (hasPreOpen) {
        return pickNewer(preOpen?.updatedAt ?? null, pendingTs);
    }
    if (localSnap?.updatedAt) {
        return pickNewer(localSnap.updatedAt, pendingTs);
    }
    return pickNewer(serverBaseline, pendingTs);
}

export interface ProgressConflictControllerOptions {
    clock?: MonotonicProgressClock;
    onChange?: (state: ProgressConflictState) => void;
    onRemoteBaselineSync?: (
        remoteUpdatedAt: string,
        bookId: string,
        snapshot?: { page?: number; completed?: boolean },
    ) => void;
}

/**
 * Pure state machine governing CH-18 cross-device progress conflict detection:
 * - Zero-wait local open: sets initial state synchronously without awaiting probe.
 * - Single background probe per book entry (fails silently, zero retry loops).
 * - Raises conflict ONLY when remote timestamp is strictly newer AND page differs.
 * - Auto-dismisses on local page turn or explicit dismiss without blocking saves.
 */
export class ProgressConflictController {
    public readonly clock: MonotonicProgressClock;

    private readonly onChange?: (state: ProgressConflictState) => void;

    private readonly onRemoteBaselineSync?: (
        remoteUpdatedAt: string,
        bookId: string,
        snapshot?: { page?: number; completed?: boolean },
    ) => void;

    private state: ProgressConflictState = {
        phase: 'idle',
        bookId: '',
        localPage: 1,
        probeAttempts: 0,
        conflict: null,
    };

    private activeAbort: AbortController | null = null;

    private entryGeneration = 0;

    private totalPages = 0;

    private allowDismissedBaselineSync = true;

    constructor(options: ProgressConflictControllerOptions = {}) {
        this.clock = options.clock ?? new MonotonicProgressClock();
        this.onChange = options.onChange;
        this.onRemoteBaselineSync = options.onRemoteBaselineSync;
    }

    public getState(): ProgressConflictState {
        return {
            ...this.state,
            conflict: this.state.conflict ? { ...this.state.conflict } : null,
        };
    }

    private emit(next: ProgressConflictState): ProgressConflictState {
        this.state = next;
        const snapshot = this.getState();
        this.onChange?.(snapshot);
        return snapshot;
    }

    private abortActiveProbe(): void {
        if (this.activeAbort) {
            try {
                this.activeAbort.abort();
            } catch {
                // Ignore already-aborted controllers.
            }
            this.activeAbort = null;
        }
    }

    public enterBook(params: EnterBookConflictProbeParams): Promise<ProgressConflictState> {
        const bookId = String(params.bookId || '').trim();
        const localPage = Math.max(1, Math.floor(Number(params.localPage) || 1));
        if (!bookId) {
            this.entryGeneration += 1;
            this.abortActiveProbe();
            this.allowDismissedBaselineSync = true;
            return Promise.resolve(
                this.emit({ phase: 'idle', bookId: '', localPage: 1, probeAttempts: 0, conflict: null }),
            );
        }

        // Enforce at most 1 background probe per active book entry.
        if (this.state.bookId === bookId && this.state.probeAttempts >= 1) {
            return Promise.resolve(this.getState());
        }

        this.abortActiveProbe();
        const generation = ++this.entryGeneration;
        this.totalPages = Math.max(0, Math.floor(Number(params.totalPages) || 0));
        this.allowDismissedBaselineSync = true;
        if (params.localUpdatedAt !== undefined && params.localUpdatedAt !== null) {
            this.clock.observe(params.localUpdatedAt);
        }
        const localBaseline = parseSubsecondTimestamp(params.localUpdatedAt ?? null);
        const controller = new AbortController();
        this.activeAbort = controller;

        // Synchronous zero-wait open state before starting background probe.
        this.emit({
            phase: 'probing',
            bookId,
            localPage,
            probeAttempts: 1,
            conflict: null,
        });

        let probePromise: Promise<RemoteBookProgressSnapshot | null>;
        try {
            probePromise = Promise.resolve(params.probe(controller.signal));
        } catch {
            if (this.entryGeneration === generation && this.state.phase === 'probing') {
                this.activeAbort = null;
                return Promise.resolve(this.emit({ ...this.state, phase: 'failed', conflict: null }));
            }
            return Promise.resolve(this.getState());
        }

        return probePromise.then(
            (remote) => {
                if (this.entryGeneration !== generation) {
                    return this.getState();
                }
                if (this.activeAbort === controller) this.activeAbort = null;
                if (controller.signal.aborted || this.state.phase !== 'probing') {
                    // If the user already turned pages locally or dismissed before this probe
                    // resolved for the same book entry, advance the confirmed remote baseline
                    // so subsequent local saves are never rejected as stale by server §3.7 CAS.
                    if (
                        !controller.signal.aborted &&
                        this.state.phase === 'dismissed' &&
                        this.allowDismissedBaselineSync &&
                        remote &&
                        parseSubsecondTimestamp(remote.updatedAt)
                    ) {
                        const remoteTs = remote.updatedAt.trim();
                        this.clock.observe(remoteTs);
                        this.onRemoteBaselineSync?.(remoteTs, bookId);
                    }
                    return this.getState();
                }
                if (!remote || !Number.isFinite(remote.page) || remote.page < 1) {
                    return this.emit({ ...this.state, phase: 'clean', conflict: null });
                }
                const parsedRemoteTs = parseSubsecondTimestamp(remote.updatedAt);
                if (!parsedRemoteTs) {
                    return this.emit({ ...this.state, phase: 'clean', conflict: null });
                }

                const rawRemotePage = Math.floor(remote.page);
                const remotePage = this.totalPages > 0
                    ? Math.min(this.totalPages, Math.max(1, rawRemotePage))
                    : rawRemotePage;

                const strictlyNewer = localBaseline
                    ? compareSubsecondTimestamps(parsedRemoteTs, localBaseline) > 0
                    : true;

                if (!strictlyNewer) {
                    return this.emit({ ...this.state, phase: 'clean', conflict: null });
                }

                if (remotePage === this.state.localPage) {
                    // Same page with strictly newer remote timestamp: no banner needed,
                    // but still advance the confirmed remote baseline so local saves pass §3.7 CAS.
                    const remoteTs = remote.updatedAt.trim();
                    this.clock.observe(remoteTs);
                    this.onRemoteBaselineSync?.(remoteTs, bookId, {
                        page: remotePage,
                        completed: Boolean(remote.completed),
                    });
                    return this.emit({ ...this.state, phase: 'clean', conflict: null });
                }

                return this.emit({
                    ...this.state,
                    phase: 'conflict',
                    conflict: {
                        bookId,
                        localPage: this.state.localPage,
                        remotePage,
                        remoteCompleted: Boolean(remote.completed),
                        remoteUpdatedAt: remote.updatedAt.trim(),
                    },
                });
            },
            () => {
                if (this.entryGeneration !== generation) return this.getState();
                if (this.activeAbort === controller) this.activeAbort = null;
                if (this.state.phase !== 'probing') return this.getState();
                // Silent terminal failure for this entry; never retry in a loop.
                return this.emit({ ...this.state, phase: 'failed', conflict: null });
            },
        );
    }

    public onLocalPageTurn(newLocalPage: number): MonotonicTick {
        const nextPage = Math.max(1, Math.floor(Number(newLocalPage) || 1));
        if (this.state.phase === 'conflict' && this.state.conflict) {
            const conflict = this.state.conflict;
            this.clock.observe(conflict.remoteUpdatedAt);
            this.onRemoteBaselineSync?.(conflict.remoteUpdatedAt, conflict.bookId);
        }
        const tick = this.clock.next();
        if (this.state.phase === 'conflict' || this.state.phase === 'probing') {
            // Keep an in-flight same-book probe running so its late response advances
            // the confirmed server baseline without surfacing the banner (aligned with Android).
            this.emit({
                ...this.state,
                localPage: nextPage,
                phase: 'dismissed',
                conflict: null,
            });
        } else {
            this.state = { ...this.state, localPage: nextPage };
        }
        return tick;
    }

    public dismiss(options?: { syncBaseline?: boolean }): ProgressConflictInfo | null {
        if (this.state.phase === 'conflict' || this.state.phase === 'probing') {
            const dismissed = this.state.phase === 'conflict' && this.state.conflict
                ? { ...this.state.conflict }
                : null;
            if (options?.syncBaseline === false) {
                this.allowDismissedBaselineSync = false;
            } else if (dismissed) {
                this.clock.observe(dismissed.remoteUpdatedAt);
                this.onRemoteBaselineSync?.(dismissed.remoteUpdatedAt, dismissed.bookId);
            }
            // Do not abort an in-flight same-book probe; only book switches or dispose() abort it.
            this.emit({
                ...this.state,
                phase: 'dismissed',
                conflict: null,
            });
            return dismissed;
        }
        return null;
    }

    public acceptJump(): ProgressConflictInfo | null {
        if (this.state.phase !== 'conflict' || !this.state.conflict) return null;
        const accepted = { ...this.state.conflict };
        this.clock.observe(accepted.remoteUpdatedAt);
        this.onRemoteBaselineSync?.(accepted.remoteUpdatedAt, accepted.bookId, {
            page: accepted.remotePage,
            completed: accepted.remoteCompleted,
        });
        this.emit({
            ...this.state,
            localPage: accepted.remotePage,
            phase: 'jumped',
            conflict: null,
        });
        return accepted;
    }

    public dispose(): void {
        this.entryGeneration += 1;
        this.abortActiveProbe();
    }
}
