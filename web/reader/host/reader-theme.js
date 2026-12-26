/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// INVARIANT(§6.16)
// Inlined in the document head so theme and UI language are synced before first paint.
(() => {
    const themeKey = 'fk115_theme_mode';
    const langKey = 'fk115_ui_lang';
    const langTitles = {
        'zh-CN': '阅读器 · MangaAlpha',
        en: 'Reader · MangaAlpha',
    };
    const darkScheme = window.matchMedia?.('(prefers-color-scheme: dark)');
    const { dataset } = document.documentElement;
    const favicon = document.getElementById('app-favicon');
    if (/^\/reader\/(?:manga\/[^/]+\/chapter\/|series\/[^/]+\/book\/)/.test(window.location.pathname)) {
        dataset.readerCanvas = '';
    }

    function syncTheme() {
        let savedMode;
        try {
            savedMode = localStorage.getItem(themeKey);
        } catch {
            // Storage can be unavailable in restricted browser contexts.
        }
        const mode = savedMode === 'light' || savedMode === 'dark' ? savedMode : 'system';
        const dark = mode === 'dark' || (mode === 'system' && darkScheme?.matches);
        dataset.readerTheme = dark ? 'dark' : 'light';
        if (favicon) {
            favicon.href = dark ? '/reader/mangaalpha-icon-dark.png' : '/reader/mangaalpha-icon.png';
        }

        if (dataset.readerThemeMode !== mode) {
            dataset.readerThemeMode = mode;
            window.dispatchEvent(new Event('reader-theme-change'));
        }
    }

    let lastLang = '';
    const validLangRe = /^[a-zA-Z]{2,3}(?:-[a-zA-Z0-9]{2,8})*$/;

    function syncLang() {
        let rawLang = '';
        try {
            let nativeLang = '';
            if (window.MangaAlphaAndroid && typeof window.MangaAlphaAndroid.getUiLang === 'function') {
                nativeLang = String(window.MangaAlphaAndroid.getUiLang() || '').trim();
            } else if (window.FK115AndroidBridge && typeof window.FK115AndroidBridge.getAppLanguage === 'function') {
                nativeLang = String(window.FK115AndroidBridge.getAppLanguage() || '').trim();
            }
            if (validLangRe.test(nativeLang)) rawLang = nativeLang;
        } catch {
            // Ignore restricted bridge contexts.
        }
        if (!rawLang) {
            try {
                rawLang = String(localStorage.getItem(langKey) || '').trim();
            } catch {
                // Storage can be unavailable in restricted browser contexts.
            }
        }
        const uiLang = validLangRe.test(rawLang) ? rawLang : 'zh-CN';
        document.documentElement.lang = uiLang;
        if (lastLang !== uiLang) {
            lastLang = uiLang;
            const currentTitle = document.title;
            const isDefaultTitle = !currentTitle || Object.keys(langTitles).some((code) => currentTitle === langTitles[code]);
            if (isDefaultTitle) {
                const nextTitle = Object.prototype.hasOwnProperty.call(langTitles, uiLang)
                    ? langTitles[uiLang]
                    : langTitles['zh-CN'];
                if (nextTitle) document.title = nextTitle;
            }
            window.dispatchEvent(new Event('reader-lang-change'));
        }
    }

    syncTheme();
    syncLang();
    darkScheme?.addEventListener('change', syncTheme);
    window.addEventListener('storage', (event) => {
        if (event.key === themeKey || event.key === null) syncTheme();
        if (event.key === langKey || event.key === null) syncLang();
    });
    window.addEventListener('pageshow', () => {
        syncTheme();
        syncLang();
    });
})();
