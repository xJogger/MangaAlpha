/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// INVARIANT(§6.16)

import { RawLocalStorage, UI_LANG_STORAGE_KEY } from './ReaderProgressAndStorageSync.ts';
import { READER_HOST_EN_DICT } from './ReaderHostI18nEn.ts';

export interface ReaderLocaleEntry {
    code: string;
    autonym: string;
    suwayomiCatalogCode: string;
    fallbackCode: string;
    dayjsLocale?: string;
    pageTitle?: string;
    getDict: () => Record<string, string>;
}

export const DEFAULT_READER_UI_LANG = 'zh-CN';
export const DEFAULT_SUWAYOMI_CATALOG_LOCALE = 'zh-Hans';
export const DEFAULT_READER_DAYJS_LOCALE = 'zh-cn';

const EMPTY_DICT: Record<string, string> = {};

export const READER_LOCALE_REGISTRY: Record<string, ReaderLocaleEntry> = {
    'zh-CN': {
        code: 'zh-CN',
        autonym: '简体中文',
        suwayomiCatalogCode: 'zh-Hans',
        fallbackCode: 'zh-CN',
        dayjsLocale: 'zh-cn',
        pageTitle: '阅读器 · MangaAlpha',
        getDict: () => EMPTY_DICT,
    },
    en: {
        code: 'en',
        autonym: 'English',
        suwayomiCatalogCode: 'en',
        fallbackCode: 'zh-CN',
        dayjsLocale: 'en',
        pageTitle: 'Reader · MangaAlpha',
        getDict: () => READER_HOST_EN_DICT,
    },
};

const dictCache = new Map<string, Record<string, string>>();

export function isSupportedReaderLocale(code: string | null | undefined): code is string {
    if (typeof code !== 'string') return false;
    const trimmed = code.trim();
    return Boolean(trimmed && Object.prototype.hasOwnProperty.call(READER_LOCALE_REGISTRY, trimmed));
}

export function registerReaderLocale(entry: ReaderLocaleEntry): ReaderLocaleEntry {
    const code = typeof entry?.code === 'string' ? entry.code.trim() : '';
    if (!code) {
        throw new Error('registerReaderLocale requires a non-empty locale code');
    }
    const normalized: ReaderLocaleEntry = {
        code,
        autonym: String(entry.autonym || code).trim() || code,
        suwayomiCatalogCode: String(entry.suwayomiCatalogCode || DEFAULT_SUWAYOMI_CATALOG_LOCALE).trim() || DEFAULT_SUWAYOMI_CATALOG_LOCALE,
        fallbackCode: String(entry.fallbackCode || DEFAULT_READER_UI_LANG).trim() || DEFAULT_READER_UI_LANG,
        dayjsLocale: entry.dayjsLocale ? String(entry.dayjsLocale).trim() : undefined,
        pageTitle: entry.pageTitle ? String(entry.pageTitle).trim() : undefined,
        getDict: typeof entry.getDict === 'function' ? entry.getDict : () => EMPTY_DICT,
    };
    READER_LOCALE_REGISTRY[code] = normalized;
    dictCache.delete(code);
    return normalized;
}

export function listReaderLocales(): ReaderLocaleEntry[] {
    return Object.keys(READER_LOCALE_REGISTRY).map((code) => READER_LOCALE_REGISTRY[code]);
}

// Always read shared shelf language key directly via RawLocalStorage (never AppStorage.local,
// which auto-deletes unprefixed non-JSON strings). Deterministic default is 'zh-CN'.
export function resolveReaderUiLang(): string {
    const stored = RawLocalStorage.get(UI_LANG_STORAGE_KEY);
    if (isSupportedReaderLocale(stored)) {
        return stored.trim();
    }
    return DEFAULT_READER_UI_LANG;
}

export function syncReaderDocumentLang(uiLang?: string): string {
    const lang = isSupportedReaderLocale(uiLang) ? uiLang.trim() : resolveReaderUiLang();
    try {
        if (typeof document !== 'undefined' && document.documentElement) {
            document.documentElement.lang = lang;
            if (document.documentElement.dataset) {
                document.documentElement.dataset.readerUiLang = lang;
            }
        }
    } catch {
        // Ignore restricted document environments.
    }
    return lang;
}

export function resolveReaderSuwayomiLocale(uiLang?: string): string {
    const lang = syncReaderDocumentLang(uiLang);
    const entry = READER_LOCALE_REGISTRY[lang] ?? READER_LOCALE_REGISTRY[DEFAULT_READER_UI_LANG];
    return entry?.suwayomiCatalogCode || DEFAULT_SUWAYOMI_CATALOG_LOCALE;
}

export function resolveReaderDayJsLocale(uiLang?: string): string {
    const lang = isSupportedReaderLocale(uiLang) ? uiLang.trim() : resolveReaderUiLang();
    const entry = READER_LOCALE_REGISTRY[lang] ?? READER_LOCALE_REGISTRY[DEFAULT_READER_UI_LANG];
    return entry?.dayjsLocale || DEFAULT_READER_DAYJS_LOCALE;
}

export function subscribeReaderUiLang(onChange: () => void): () => void {
    if (typeof window === 'undefined' || typeof window.addEventListener !== 'function') {
        return () => {};
    }
    const handleStorage = (event: StorageEvent) => {
        if (!event.key || event.key === UI_LANG_STORAGE_KEY) {
            syncReaderDocumentLang();
            onChange();
        }
    };
    const handleCustom = () => {
        syncReaderDocumentLang();
        onChange();
    };
    window.addEventListener('storage', handleStorage);
    window.addEventListener('reader-lang-change', handleCustom);
    return () => {
        window.removeEventListener('storage', handleStorage);
        window.removeEventListener('reader-lang-change', handleCustom);
    };
}

function loadDict(code: string): Record<string, string> {
    const cached = dictCache.get(code);
    if (cached) return cached;
    const entry = READER_LOCALE_REGISTRY[code];
    let dict: Record<string, string> = EMPTY_DICT;
    if (entry && typeof entry.getDict === 'function') {
        try {
            const loaded = entry.getDict();
            if (loaded && typeof loaded === 'object') dict = loaded;
        } catch {
            dict = EMPTY_DICT;
        }
    }
    dictCache.set(code, dict);
    return dict;
}

export function rt(key: string, vars?: Record<string, string | number>, uiLang?: string): string {
    const lang = isSupportedReaderLocale(uiLang) ? uiLang.trim() : resolveReaderUiLang();
    const entry = READER_LOCALE_REGISTRY[lang];
    const primaryDict = loadDict(lang);
    let text = Object.prototype.hasOwnProperty.call(primaryDict, key) ? primaryDict[key] : undefined;
    if (text === undefined && entry?.fallbackCode && entry.fallbackCode !== lang) {
        const fbDict = loadDict(entry.fallbackCode);
        if (Object.prototype.hasOwnProperty.call(fbDict, key)) {
            text = fbDict[key];
        }
    }
    let out = text !== undefined ? text : key;
    if (vars && typeof vars === 'object') {
        out = out.replace(/\{([a-zA-Z0-9_]+)\}/g, (match, name) => (
            Object.prototype.hasOwnProperty.call(vars, name) && vars[name] !== undefined && vars[name] !== null
                ? String(vars[name])
                : match
        ));
    }
    return out;
}
