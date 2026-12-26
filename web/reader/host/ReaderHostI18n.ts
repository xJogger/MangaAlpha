/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// INVARIANT(§6.16)

import { RawLocalStorage, UI_LANG_STORAGE_KEY } from './ReaderProgressAndStorageSync.ts';
import { READER_HOST_EN_DICT, READER_HOST_EN_ERROR_CODES } from './ReaderHostI18nEn.ts';

export interface ReaderLocaleEntry {
    code: string;
    autonym: string;
    suwayomiCatalogCode: string;
    fallbackCode: string;
    dayjsLocale?: string;
    pageTitle?: string;
    isSourceLocale?: boolean;
    getDict: () => Record<string, string>;
    errorCodes?: Record<string, string>;
}

type ReaderHostWindow = Window & {
    MangaAlphaAndroid?: { getUiLang?: () => string };
    FK115AndroidBridge?: { getAppLanguage?: () => string };
    __MA_SET_LANG__?: (code: string) => string;
    __fk115SetUiLangFromNative?: (code: string) => string;
};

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
        isSourceLocale: true,
        getDict: () => EMPTY_DICT,
    },
    en: {
        code: 'en',
        autonym: 'English',
        suwayomiCatalogCode: 'en',
        fallbackCode: 'zh-CN',
        dayjsLocale: 'en',
        pageTitle: 'Reader · MangaAlpha',
        isSourceLocale: false,
        getDict: () => READER_HOST_EN_DICT,
        errorCodes: READER_HOST_EN_ERROR_CODES,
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
        isSourceLocale: Boolean(entry.isSourceLocale),
        getDict: typeof entry.getDict === 'function' ? entry.getDict : () => EMPTY_DICT,
        errorCodes: entry.errorCodes && typeof entry.errorCodes === 'object' ? entry.errorCodes : undefined,
    };
    READER_LOCALE_REGISTRY[code] = normalized;
    dictCache.delete(code);
    return normalized;
}

export function listReaderLocales(): ReaderLocaleEntry[] {
    return Object.keys(READER_LOCALE_REGISTRY).map((code) => READER_LOCALE_REGISTRY[code]);
}

function readNativeReaderUiLang(): string {
    if (typeof window === 'undefined') return '';
    const hostWin = window as ReaderHostWindow;
    try {
        if (hostWin.MangaAlphaAndroid && typeof hostWin.MangaAlphaAndroid.getUiLang === 'function') {
            const raw = hostWin.MangaAlphaAndroid.getUiLang();
            if (isSupportedReaderLocale(raw)) return raw.trim();
        }
    } catch {
        // Ignore restricted bridge contexts.
    }
    try {
        if (hostWin.FK115AndroidBridge && typeof hostWin.FK115AndroidBridge.getAppLanguage === 'function') {
            const raw = hostWin.FK115AndroidBridge.getAppLanguage();
            if (isSupportedReaderLocale(raw)) return raw.trim();
        }
    } catch {
        // Ignore restricted bridge contexts.
    }
    return '';
}

// Always read shared shelf language key directly via RawLocalStorage (never AppStorage.local,
// which auto-deletes unprefixed non-JSON strings). Prefer Android native host bridge when present;
// deterministic default is 'zh-CN'.
export function resolveReaderUiLang(): string {
    const nativeLang = readNativeReaderUiLang();
    if (nativeLang) {
        if (RawLocalStorage.get(UI_LANG_STORAGE_KEY) !== nativeLang) {
            RawLocalStorage.set(UI_LANG_STORAGE_KEY, nativeLang);
        }
        return nativeLang;
    }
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
            if (typeof document.title === 'string') {
                const entry = READER_LOCALE_REGISTRY[lang] ?? READER_LOCALE_REGISTRY[DEFAULT_READER_UI_LANG];
                const isDefaultTitle =
                    !document.title ||
                    listReaderLocales().some((item) => item.pageTitle && item.pageTitle === document.title);
                if (isDefaultTitle && entry?.pageTitle) {
                    document.title = entry.pageTitle;
                }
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
    const handleChange = () => {
        syncReaderDocumentLang();
        onChange();
    };
    window.addEventListener('storage', handleStorage);
    window.addEventListener('reader-lang-change', handleChange);
    window.addEventListener('pageshow', handleChange);
    return () => {
        window.removeEventListener('storage', handleStorage);
        window.removeEventListener('reader-lang-change', handleChange);
        window.removeEventListener('pageshow', handleChange);
    };
}

// Native-to-web push hook inside /reader/*: updates local storage + <html lang> and notifies
// subscribers without ever echoing back to native setUiLang (prevents recursion loops).
function applyReaderUiLangFromNative(code: string): string {
    const next = isSupportedReaderLocale(code) ? code.trim() : DEFAULT_READER_UI_LANG;
    RawLocalStorage.set(UI_LANG_STORAGE_KEY, next);
    syncReaderDocumentLang(next);
    if (typeof window !== 'undefined' && typeof window.dispatchEvent === 'function') {
        try {
            const ev = typeof Event === 'function' ? new Event('reader-lang-change') : ({ type: 'reader-lang-change' } as Event);
            window.dispatchEvent(ev);
        } catch {
            // Ignore restricted event environments.
        }
    }
    return next;
}

if (typeof window !== 'undefined') {
    const hostWin = window as ReaderHostWindow;
    hostWin.__fk115SetUiLangFromNative = applyReaderUiLangFromNative;
    hostWin.__MA_SET_LANG__ = hostWin.__fk115SetUiLangFromNative;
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

const READER_CJK_RE = /[\u3400-\u9fff\uf900-\ufaff]/;
const READER_ERROR_CODE_RE = /^[A-Z][A-Z0-9_]{1,63}$/;

export function translateReaderApiError(
    code?: string | null,
    rawMessage?: string | null,
    status?: number,
    uiLang?: string,
): string {
    const lang = isSupportedReaderLocale(uiLang) ? uiLang.trim() : resolveReaderUiLang();
    const entry = READER_LOCALE_REGISTRY[lang] ?? READER_LOCALE_REGISTRY[DEFAULT_READER_UI_LANG];
    const normCode = typeof code === 'string' ? code.trim() : '';
    const raw = typeof rawMessage === 'string' ? rawMessage.trim() : '';
    const hasStatus = typeof status === 'number' && Number.isFinite(status) && status > 0;

    if (normCode) {
        const primaryCodes = entry?.errorCodes;
        if (primaryCodes && Object.prototype.hasOwnProperty.call(primaryCodes, normCode) && primaryCodes[normCode]) {
            return primaryCodes[normCode];
        }
        if (entry?.fallbackCode && entry.fallbackCode !== lang) {
            const fbEntry = READER_LOCALE_REGISTRY[entry.fallbackCode];
            const fbCodes = fbEntry?.errorCodes;
            if (fbCodes && Object.prototype.hasOwnProperty.call(fbCodes, normCode) && fbCodes[normCode]) {
                return fbCodes[normCode];
            }
        }
    }

    if (entry?.isSourceLocale) {
        if (raw) return raw;
        if (hasStatus) return `HTTP ${status}`;
        return normCode;
    }

    if (raw) {
        const translated = rt(raw, undefined, lang);
        if (translated !== raw) {
            return translated;
        }
        if (!READER_CJK_RE.test(raw) && !READER_ERROR_CODE_RE.test(raw)) {
            return raw;
        }
    }

    if (hasStatus) {
        return `HTTP ${status}`;
    }
    if (raw && !READER_CJK_RE.test(raw)) {
        return raw;
    }
    return normCode || rt('请求失败', undefined, lang);
}
