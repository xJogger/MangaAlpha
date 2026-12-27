/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// KM-8#8: Per-series reader override governance — physically deletes keys when
// reverted to global defaults (and removes empty series objects altogether) and
// enforces a bounded MRU capacity cap to prevent localStorage bloat.
// INVARIANT(§6.6)

import { DEFAULT_MANGA_FILTER } from './ReaderFilterTypes.ts';
import { DEFAULT_BUBBLE_SETTINGS } from './BubbleDetectorTypes.ts';

export const SERIES_OVERRIDE_MRU_LIMIT = 256;
export const SERIES_OVERRIDE_MRU_PREFIX = 'fk115_reader_series_meta_mru_v1:u:';
export const SERIES_OVERRIDE_STORAGE_PREFIX = 'fk115_reader_series_meta_v2:';

const DEFAULT_CUSTOM_FILTER_META_OBJ = Object.freeze({
    brightness: Object.freeze({ value: 100, enabled: false }),
    contrast: Object.freeze({ value: 100, enabled: false }),
    saturate: Object.freeze({ value: 100, enabled: false }),
    hue: Object.freeze({ value: 0, enabled: false }),
    rgba: Object.freeze({
        value: Object.freeze({ red: 0, green: 0, blue: 0, alpha: 0, blendMode: 'normal' }),
        enabled: false,
    }),
    sepia: false,
    grayscale: false,
    invert: false,
    mangaFilter: DEFAULT_MANGA_FILTER,
});

// Captured once at module load to match DEFAULT_READER_SETTINGS / HOST_DEFAULT_READER_SETTINGS_OVERRIDES
// so resizing the viewport across 900px never drifts pruning baselines from active reader defaults.
const INITIAL_VIEWPORT_WIDTH: number | undefined =
    typeof window !== 'undefined' && typeof window.innerWidth === 'number' && Number.isFinite(window.innerWidth)
        ? window.innerWidth
        : undefined;

/**
 * Builds serialized `webUI_*` per-series system defaults aligned 1:1 with
 * `DEFAULT_READER_SETTINGS` in `ReaderSettings.constants.tsx` plus
 * `HOST_DEFAULT_READER_SETTINGS_OVERRIDES`. Defaults to the module-load
 * viewport width so window resizes never cause baseline drift.
 */
export function buildWebUISystemDefaultMeta(viewportWidth: number | undefined = INITIAL_VIEWPORT_WIDTH): OverrideMap {
    const width = typeof viewportWidth === 'number' && Number.isFinite(viewportWidth) ? viewportWidth : undefined;
    const isWide = typeof width === 'number' && width >= 900;
    const isNarrow = typeof width === 'number' && width < 900;
    return {
        webUI_tapZoneLayout: '3',
        webUI_tapZoneInvertMode: JSON.stringify({ vertical: false, horizontal: false }),
        webUI_pageScaleMode: isWide ? '2' : '0',
        webUI_shouldStretchPage: 'false',
        webUI_shouldOffsetDoubleSpreads: 'false',
        webUI_readingDirection: '1',
        webUI_readingMode: isWide ? '1' : '0',
        webUI_pageGap: '5',
        webUI_readerWidth: JSON.stringify({ value: 50, enabled: false }),
        webUI_shouldCropBorders: isNarrow ? 'true' : 'false',
        webUI_customFilter: JSON.stringify(DEFAULT_CUSTOM_FILTER_META_OBJ),
        webUI_bubbleMagnifier: JSON.stringify(DEFAULT_BUBBLE_SETTINGS),
    };
}

export const WEBUI_SYSTEM_DEFAULT_META: OverrideMap = Object.freeze(buildWebUISystemDefaultMeta(INITIAL_VIEWPORT_WIDTH));

export interface SeriesOverrideStorageAdapter {
    get(key: string): string | null;
    set(key: string, value: string): boolean;
    remove(key: string): boolean;
    keysWithPrefix(prefix: string): string[];
}

export type OverrideMap = Record<string, string>;

export interface PruneSeriesOverridesResult {
    meta: OverrideMap;
    prunedKeys: string[];
    isEmpty: boolean;
}

export interface SeriesOverrideWriteResult {
    stored: boolean;
    removedSeries: boolean;
    prunedKeys: string[];
    evictedSeriesIds: string[];
    meta: OverrideMap;
}

function isPlainObject(value: unknown): value is Record<string, unknown> {
    return Boolean(value && typeof value === 'object' && !Array.isArray(value));
}

function deepJsonEqual(a: unknown, b: unknown): boolean {
    if (Object.is(a, b)) return true;
    if (Array.isArray(a) && Array.isArray(b)) {
        if (a.length !== b.length) return false;
        for (let i = 0; i < a.length; i += 1) {
            if (!deepJsonEqual(a[i], b[i])) return false;
        }
        return true;
    }
    if (isPlainObject(a) && isPlainObject(b)) {
        const keysA = Object.keys(a);
        const keysB = Object.keys(b);
        if (keysA.length !== keysB.length) return false;
        for (const key of keysA) {
            if (!Object.prototype.hasOwnProperty.call(b, key)) return false;
            if (!deepJsonEqual(a[key], b[key])) return false;
        }
        return true;
    }
    return false;
}

/**
 * Compares two serialized metadata strings for semantic equality, handling
 * key-order-independent JSON objects (e.g. customFilter / bubbleMagnifier).
 */
export function areOverrideValuesEqual(a: string, b: string): boolean {
    if (a === b) return true;
    try {
        const parsedA: unknown = JSON.parse(a);
        const parsedB: unknown = JSON.parse(b);
        return deepJsonEqual(parsedA, parsedB);
    } catch {
        return false;
    }
}

/**
 * Removes every per-series override key whose value equals the effective global
 * (or fallback system) default. Keys rejected by `keyFilter` are preserved untouched.
 */
export function pruneSeriesOverridesAgainstDefaults(
    seriesMeta: OverrideMap,
    globalMeta: OverrideMap,
    systemDefaults?: OverrideMap,
    keyFilter?: (key: string) => boolean,
): PruneSeriesOverridesResult {
    const cleaned: OverrideMap = {};
    const prunedKeys: string[] = [];

    for (const [key, value] of Object.entries(seriesMeta)) {
        const eligible = keyFilter ? keyFilter(key) : true;
        if (eligible) {
            let effectiveDefault: string | undefined;
            if (Object.prototype.hasOwnProperty.call(globalMeta, key)) {
                effectiveDefault = globalMeta[key];
            } else if (systemDefaults && Object.prototype.hasOwnProperty.call(systemDefaults, key)) {
                effectiveDefault = systemDefaults[key];
            }
            if (effectiveDefault !== undefined && areOverrideValuesEqual(value, effectiveDefault)) {
                prunedKeys.push(key);
                continue;
            }
        }
        cleaned[key] = value;
    }

    return {
        meta: cleaned,
        prunedKeys,
        isEmpty: Object.keys(cleaned).length === 0,
    };
}

export interface SeriesOverrideStoreOptions {
    storage: SeriesOverrideStorageAdapter;
    userId: string;
    maxEntries?: number;
    storageKeyPrefix?: string;
    mruKeyPrefix?: string;
    onEvict?: (seriesId: string, storageKey: string) => void;
}

export class SeriesOverrideStore {
    private readonly storage: SeriesOverrideStorageAdapter;

    private readonly userId: string;

    private readonly maxEntries: number;

    private readonly seriesPrefix: string;

    private readonly mruKey: string;

    private readonly onEvict?: (seriesId: string, storageKey: string) => void;

    constructor(options: SeriesOverrideStoreOptions) {
        this.storage = options.storage;
        this.userId = String(options.userId || '').trim();
        const rawMax = options.maxEntries ?? SERIES_OVERRIDE_MRU_LIMIT;
        this.maxEntries = Math.max(1, Math.floor(Number.isFinite(rawMax) ? rawMax : SERIES_OVERRIDE_MRU_LIMIT));
        const baseSeriesPrefix = options.storageKeyPrefix ?? SERIES_OVERRIDE_STORAGE_PREFIX;
        const baseMruPrefix = options.mruKeyPrefix ?? SERIES_OVERRIDE_MRU_PREFIX;
        this.seriesPrefix = this.userId ? `${baseSeriesPrefix}u:${this.userId}:` : '';
        this.mruKey = this.userId ? `${baseMruPrefix}${this.userId}` : '';
        this.onEvict = options.onEvict;
    }

    public seriesStorageKey(seriesId: string): string {
        return this.seriesPrefix && seriesId ? `${this.seriesPrefix}${seriesId}` : '';
    }

    public extractSeriesId(storageKey: string): string | null {
        if (!this.seriesPrefix || !storageKey.startsWith(this.seriesPrefix)) return null;
        const sid = storageKey.slice(this.seriesPrefix.length);
        return sid || null;
    }

    public getMruOrder(): string[] {
        if (!this.mruKey) return [];
        const raw = this.storage.get(this.mruKey);
        if (!raw) return [];
        try {
            const parsed: unknown = JSON.parse(raw);
            if (!Array.isArray(parsed)) return [];
            const seen = new Set<string>();
            const out: string[] = [];
            for (const item of parsed) {
                if (typeof item !== 'string' || !item || seen.has(item)) continue;
                seen.add(item);
                out.push(item);
            }
            return out;
        } catch {
            return [];
        }
    }

    private persistMruOrder(order: string[]): void {
        if (!this.mruKey) return;
        if (order.length === 0) {
            this.storage.remove(this.mruKey);
            return;
        }
        try {
            this.storage.set(this.mruKey, JSON.stringify(order));
        } catch {
            // Ignore restricted storage quota errors.
        }
    }

    private reconcileMruWithStorage(): string[] {
        const storedKeys = this.seriesPrefix ? this.storage.keysWithPrefix(this.seriesPrefix) : [];
        const existingSet = new Set<string>();
        for (const key of storedKeys) {
            const sid = this.extractSeriesId(key);
            if (sid) existingSet.add(sid);
        }
        const tracked = this.getMruOrder().filter((sid) => existingSet.has(sid));
        const trackedSet = new Set(tracked);
        const untracked: string[] = [];
        for (const sid of existingSet) {
            if (!trackedSet.has(sid)) untracked.push(sid);
        }
        // Place pre-existing untracked keys at the oldest end so newest writes survive first.
        return [...untracked, ...tracked];
    }

    public touch(seriesId: string): string[] {
        if (!this.seriesPrefix || !seriesId) return [];
        const key = this.seriesStorageKey(seriesId);
        if (!this.storage.get(key)) return [];
        const order = this.reconcileMruWithStorage().filter((id) => id !== seriesId);
        order.push(seriesId);
        const evicted = this.evictOverflow(order, seriesId);
        this.persistMruOrder(order);
        return evicted;
    }

    public read(seriesId: string, options: { touchMru?: boolean } = {}): OverrideMap {
        const key = this.seriesStorageKey(seriesId);
        if (!key) return {};
        const raw = this.storage.get(key);
        if (!raw) return {};
        try {
            const parsed: unknown = JSON.parse(raw);
            if (!isPlainObject(parsed)) return {};
            const out: OverrideMap = {};
            for (const [k, v] of Object.entries(parsed)) {
                if (typeof v === 'string') out[k] = v;
            }
            if (Object.keys(out).length === 0) {
                this.remove(seriesId);
                return {};
            }
            if (options.touchMru !== false) {
                this.touch(seriesId);
            }
            return out;
        } catch {
            return {};
        }
    }

    public remove(seriesId: string): void {
        const key = this.seriesStorageKey(seriesId);
        if (!key) return;
        this.storage.remove(key);
        const order = this.getMruOrder().filter((id) => id !== seriesId);
        this.persistMruOrder(order);
    }

    public write(
        seriesId: string,
        nextMeta: OverrideMap,
        globalMeta: OverrideMap = {},
        options: {
            systemDefaults?: OverrideMap;
            keyFilter?: (key: string) => boolean;
            preserveMru?: boolean;
            deferEvict?: boolean;
        } = {},
    ): SeriesOverrideWriteResult {
        const key = this.seriesStorageKey(seriesId);
        const pruned = pruneSeriesOverridesAgainstDefaults(
            nextMeta,
            globalMeta,
            options.systemDefaults,
            options.keyFilter,
        );
        if (!key) {
            return {
                stored: false,
                removedSeries: false,
                prunedKeys: pruned.prunedKeys,
                evictedSeriesIds: [],
                meta: pruned.meta,
            };
        }

        if (pruned.isEmpty) {
            this.remove(seriesId);
            return {
                stored: false,
                removedSeries: true,
                prunedKeys: pruned.prunedKeys,
                evictedSeriesIds: [],
                meta: {},
            };
        }

        try {
            this.storage.set(key, JSON.stringify(pruned.meta));
        } catch {
            // Keep MRU consistent even if storage write rejects.
        }
        if (options.preserveMru) {
            if (options.deferEvict) {
                return {
                    stored: true,
                    removedSeries: false,
                    prunedKeys: pruned.prunedKeys,
                    evictedSeriesIds: [],
                    meta: pruned.meta,
                };
            }
            const evictedSeriesIds = this.trimToLimit();
            return {
                stored: true,
                removedSeries: false,
                prunedKeys: pruned.prunedKeys,
                evictedSeriesIds,
                meta: pruned.meta,
            };
        }
        const order = this.reconcileMruWithStorage().filter((id) => id !== seriesId);
        order.push(seriesId);
        const evictedSeriesIds = options.deferEvict ? [] : this.evictOverflow(order, seriesId);
        this.persistMruOrder(order);

        return {
            stored: true,
            removedSeries: false,
            prunedKeys: pruned.prunedKeys,
            evictedSeriesIds,
            meta: pruned.meta,
        };
    }

    /**
     * Reconciles storage keys against the preserved local MRU order (keeping
     * tracked entries in exact original order at the newest end and untracked
     * remote entries at the oldest end) and evicts overflow past `maxEntries`.
     */
    public trimToLimit(): string[] {
        if (!this.seriesPrefix) return [];
        const order = this.reconcileMruWithStorage();
        const evicted = this.evictOverflow(order, '');
        this.persistMruOrder(order);
        return evicted;
    }

    private evictOverflow(order: string[], protectedSeriesId: string): string[] {
        const evicted: string[] = [];
        while (order.length > this.maxEntries) {
            const idx = order.findIndex((id) => id !== protectedSeriesId);
            if (idx < 0) break;
            const [victim] = order.splice(idx, 1);
            const victimKey = this.seriesStorageKey(victim);
            this.storage.remove(victimKey);
            this.onEvict?.(victim, victimKey);
            evicted.push(victim);
        }
        return evicted;
    }
}
