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

    function syncLang() {
        let rawLang = '';
        try {
            rawLang = String(localStorage.getItem(langKey) || '').trim();
        } catch {
            // Storage can be unavailable in restricted browser contexts.
        }
        const uiLang = Object.prototype.hasOwnProperty.call(langTitles, rawLang) ? rawLang : 'zh-CN';
        document.documentElement.lang = uiLang;
        if (lastLang !== uiLang) {
            lastLang = uiLang;
            const currentTitle = document.title;
            if (!currentTitle || currentTitle === langTitles['zh-CN'] || currentTitle === langTitles.en) {
                document.title = langTitles[uiLang];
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
