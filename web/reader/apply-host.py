#!/usr/bin/env python3
"""
Deterministic host adapter patcher for upstream Suwayomi-WebUI (MPL-2.0).
Adapts the Reader module to run standalone under /reader/* backed by Komga v1 REST APIs.
"""

from __future__ import annotations

import json
import shutil
import sys
from pathlib import Path


def replace_exact(path: Path, old: str, new: str) -> None:
    text = path.read_text(encoding="utf-8")
    if old not in text:
        raise RuntimeError(f"Expected snippet not found in {path}:\n{old[:180]}")
    path.write_text(text.replace(old, new, 1), encoding="utf-8")


def replace_section(path: Path, start: str, end: str, replacement: str = "") -> None:
    text = path.read_text(encoding="utf-8")
    first = text.index(start)
    last = text.index(end, first + len(start))
    path.write_text(text[:first] + replacement + text[last:], encoding="utf-8")


def main() -> None:
    if len(sys.argv) != 3:
        raise SystemExit("Usage: apply-host.py <host_dir> <suwayomi_src_root>")

    host_dir = Path(sys.argv[1]).resolve()
    root = Path(sys.argv[2]).resolve()

    # 1. Copy host adapter modules
    target_host_dir = root / "src" / "host"
    target_host_dir.mkdir(parents=True, exist_ok=True)
    shutil.copy2(host_dir / "host" / "KomgaHostBridge.ts", target_host_dir / "KomgaHostBridge.ts")
    shutil.copy2(host_dir / "host" / "ImageSingleflight.ts", target_host_dir / "ImageSingleflight.ts")
    shutil.copy2(host_dir / "host" / "ReaderSwipeGesture.ts", target_host_dir / "ReaderSwipeGesture.ts")
    shutil.copy2(host_dir / "host" / "StreamingLoadStatus.tsx", target_host_dir / "StreamingLoadStatus.tsx")
    shutil.copy2(host_dir / "host" / "LowBandwidthSetting.tsx", target_host_dir / "LowBandwidthSetting.tsx")
    shutil.copy2(host_dir / "host" / "ReaderFilterTypes.ts", target_host_dir / "ReaderFilterTypes.ts")
    shutil.copy2(host_dir / "host" / "WebGLFilterRenderer.ts", target_host_dir / "WebGLFilterRenderer.ts")
    shutil.copy2(host_dir / "host" / "ReaderImageFilterService.ts", target_host_dir / "ReaderImageFilterService.ts")
    shutil.copy2(host_dir / "host" / "MangaFilterSettings.tsx", target_host_dir / "MangaFilterSettings.tsx")
    shutil.copy2(host_dir / "host" / "ReaderFilterQuickControl.tsx", target_host_dir / "ReaderFilterQuickControl.tsx")
    shutil.copy2(host_dir / "host" / "BubbleDetectorTypes.ts", target_host_dir / "BubbleDetectorTypes.ts")
    shutil.copy2(host_dir / "host" / "BubbleCoreWasm.ts", target_host_dir / "BubbleCoreWasm.ts")
    shutil.copy2(host_dir / "host" / "BubbleModelAssetLoader.ts", target_host_dir / "BubbleModelAssetLoader.ts")
    shutil.copy2(host_dir / "host" / "NaturalBubbleStickerEngine.ts", target_host_dir / "NaturalBubbleStickerEngine.ts")
    shutil.copy2(host_dir / "host" / "BubbleDetectorWorker.ts", target_host_dir / "BubbleDetectorWorker.ts")
    shutil.copy2(host_dir / "host" / "BubbleDetectionService.ts", target_host_dir / "BubbleDetectionService.ts")
    shutil.copy2(host_dir / "host" / "BubbleGeometry.ts", target_host_dir / "BubbleGeometry.ts")
    shutil.copy2(host_dir / "host" / "FreeLoupeGeometry.ts", target_host_dir / "FreeLoupeGeometry.ts")
    shutil.copy2(host_dir / "host" / "BubbleInteraction.ts", target_host_dir / "BubbleInteraction.ts")
    shutil.copy2(host_dir / "host" / "ReaderBubbleMagnifier.tsx", target_host_dir / "ReaderBubbleMagnifier.tsx")
    shutil.copy2(host_dir / "host" / "ReaderFreeLoupe.tsx", target_host_dir / "ReaderFreeLoupe.tsx")
    shutil.copy2(host_dir / "host" / "ReaderBubbleSettings.tsx", target_host_dir / "ReaderBubbleSettings.tsx")
    shutil.copy2(host_dir / "host" / "ReaderBubbleQuickControl.tsx", target_host_dir / "ReaderBubbleQuickControl.tsx")
    shutil.copy2(host_dir / "host" / "KomgaReaderApp.tsx", root / "src" / "App.tsx")
    target_models_dir = root / "public" / "models"
    target_models_dir.mkdir(parents=True, exist_ok=True)
    shutil.copy2(
        host_dir / "public" / "models" / "bubble_micro_unet_v2.mabm",
        target_models_dir / "bubble_micro_unet_v2.mabm",
    )
    shutil.copy2(
        host_dir / "public" / "models" / "bubble_core.wasm",
        target_models_dir / "bubble_core.wasm",
    )

    # 2. Relax Node engine constraint & simplify build script in package.json
    pkg_path = root / "package.json"
    pkg = json.loads(pkg_path.read_text(encoding="utf-8"))
    pkg.pop("engines", None)
    pkg["scripts"]["build"] = "node --import tsx tools/scripts/setupEnvFiles.ts && tsc --noEmit && vite build"
    pkg["scripts"]["prepare"] = "node -e ''"
    pkg_path.write_text(json.dumps(pkg, indent=2) + "\n", encoding="utf-8")

    # 3. Configure Vite for /reader/ subpath without ServiceWorker (PWA)
    vite_cfg = root / "vite.config.ts"
    vite_cfg.write_text(
        """/*
 * Copyright (C) Contributors to the Suwayomi project
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import path from 'path';
import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react-swc';
import { lingui } from '@lingui/vite-plugin';
import 'dotenv/config';

export default defineConfig(() => ({
    base: '/reader/',
    build: {
        outDir: 'build',
        sourcemap: false,
        target: ['es2022', 'chrome95', 'safari15.4'],
    },
    resolve: {
        tsconfigPaths: true,
        alias: {
            '@': path.resolve(import.meta.dirname, './src'),
        },
    },
    optimizeDeps: {
        include: ['@mui/material/Tooltip'],
    },
    plugins: [
        react({
            plugins: [['@lingui/swc-plugin', {}]],
        }),
        lingui({
            failOnCompileError: true,
        }),
    ],
}));
""",
        encoding="utf-8",
    )

    # 4. Set the first-paint theme before the reader bundle loads.
    idx_html = root / "index.html"
    html_text = idx_html.read_text(encoding="utf-8")
    html_text = html_text.replace('<html>', '<html lang="zh-CN">')
    html_text = html_text.replace("<title>Suwayomi</title>", "<title>阅读器 · MangaAlpha</title>")
    ui_dir = host_dir.parent.parent / "internal" / "httpserver" / "static" / "ui"
    shutil.copyfile(ui_dir / "mangaalpha-icon.png", root / "public" / "mangaalpha-icon.png")
    shutil.copyfile(ui_dir / "mangaalpha-icon-dark.png", root / "public" / "mangaalpha-icon-dark.png")
    upstream_tab_icons = (
        '<link rel="icon" type="image/png" href="/favicon-96x96.png" sizes="96x96" />\n'
        '        <link rel="icon" type="image/svg+xml" href="/favicon.svg" />\n'
        '        <link rel="shortcut icon" href="/favicon.ico" />'
    )
    if upstream_tab_icons not in html_text:
        raise RuntimeError(f"Expected tab icons not found in {idx_html}")
    # INVARIANT(§6.1, §6.7, §6.9)
    # Inline reader-compat-polyfill.js (< 1.8 KB) directly in <head> before ES modules so
    # older Chromium WebViews execute cleanly and all 11 host bubble modules stay woven in sync.
    compat_polyfill = (host_dir / "host" / "reader-compat-polyfill.js").read_text(encoding="utf-8").strip()
    theme_script = (host_dir / "host" / "reader-theme.js").read_text(encoding="utf-8")
    html_text = html_text.replace(
        upstream_tab_icons,
        f"""<link id="app-favicon" rel="icon" type="image/png" href="/mangaalpha-icon.png" />
        <script>{compat_polyfill}</script>
        <style>
            html {{ color-scheme: light; }}
            html[data-reader-theme="dark"] {{ color-scheme: dark; }}
            html:has(#root:empty) {{ background: Canvas; color: CanvasText; }}
            html[data-reader-canvas]:has(#root:empty) {{ background: #000; }}
            body {{ margin: 0; }}
        </style>
        <script>
{theme_script}        </script>""",
        1,
    )
    background_script_start = html_text.index("        <script>\n            const backgroundColor =")
    background_script_end = html_text.index("        </script>\n", background_script_start) + len("        </script>\n")
    html_text = html_text[:background_script_start] + html_text[background_script_end:]
    idx_html.write_text(html_text, encoding="utf-8", newline="\n")

    # 4b. Default localization to Simplified Chinese (zh-Hans) and await catalog before initial render
    i18n_ts = root / "src" / "i18n" / "index.ts"
    replace_exact(
        i18n_ts,
        "const DEFAULT_LOCALE = 'en';",
        "const DEFAULT_LOCALE = 'zh-Hans';",
    )

    iso_lang_ts = root / "src" / "lib" / "ISOLanguageUtil.ts"
    replace_exact(
        iso_lang_ts,
        "export const DEFAULT_LANGUAGE = 'en';\n\nexport const SELECTED_LANGUAGE_CODE_KEY = 'i18n:selected-language';",
        "export const DEFAULT_LANGUAGE = 'zh-Hans';\n\nexport const SELECTED_LANGUAGE_CODE_KEY = 'fk115:reader:language';",
    )
    replace_exact(
        iso_lang_ts,
        """export function detectLocale(): string {
    const storedLanguage = AppStorage.local.getItem(SELECTED_LANGUAGE_CODE_KEY);
    const preferredLanguages = getPreferredISOLanguageCodes();
    const languageCodes = [storedLanguage, ...preferredLanguages];

    const normalizedLanguageCodes = languageCodes
        .filter((code) => code !== null)
        .filter((code) => getISOLanguage(code))
        .filter((code) => i18nResources.includes(code as (typeof i18nResources)[number]));

    return normalizedLanguageCodes[0] ?? DEFAULT_LANGUAGE;
}""",
        """export function detectLocale(): string {
    const storedLanguage = AppStorage.local.getItem(SELECTED_LANGUAGE_CODE_KEY);
    if (storedLanguage && i18nResources.includes(storedLanguage as (typeof i18nResources)[number])) {
        return storedLanguage;
    }
    return DEFAULT_LANGUAGE;
}""",
    )

    locale_importer_ts = root / "src" / "lib" / "dayjs" / "LocaleImporter.ts"
    replace_exact(
        locale_importer_ts,
        "import { DEFAULT_LANGUAGE } from '@/lib/ISOLanguageUtil.ts';\n",
        "",
    )
    replace_exact(
        locale_importer_ts,
        "    return DEFAULT_LANGUAGE;",
        "    return 'zh-cn';",
    )

    entry_tsx = root / "src" / "index.tsx"
    replace_exact(entry_tsx, "import { App } from '@/App';", "import { App, preloadReaderEntry } from '@/App';")
    replace_exact(
        entry_tsx,
        """initializeLocalization().catch(defaultPromiseErrorHandler('i18n', true));

const container = document.getElementById('root');
const root = createRoot(container!);
root.render(
    <StrictMode>
        <App />
    </StrictMode>,
);""",
        """const container = document.getElementById('root');
const root = createRoot(container!);
preloadReaderEntry();
initializeLocalization()
    .catch(defaultPromiseErrorHandler('i18n', true))
    .finally(() => {
        root.render(
            <StrictMode>
                <App />
            </StrictMode>,
        );
    });""",
    )

    # The embedded reader uses the browser's local font fallbacks.
    theme_creator = root / "src" / "features" / "theme" / "services" / "ThemeCreator.ts"
    for line in (
        "import { defaultPromiseErrorHandler } from '@/lib/DefaultPromiseErrorHandler.ts';",
        "import { ThemeFontLoader } from '@/features/theme/services/ThemeFontLoader.ts';",
        "    ThemeFontLoader.load(theme).catch(defaultPromiseErrorHandler('theme::createAndSetTheme'));",
    ):
        replace_exact(theme_creator, line + "\n", "")
    replace_exact(
        theme_creator,
        """    const appColorTheme = createAppColorTheme(appTheme.muiTheme, dynamicColor, setPureBlackMode, mode);

    const themeForColors = createMuiTheme({ ...appColorTheme, defaultColorScheme: mode });""",
        """    // Pass one resolved palette to MUI so its own stored color scheme cannot override the bookshelf.
    const { colorSchemes, ...baseTheme } = createAppColorTheme(
        appTheme.muiTheme, dynamicColor, setPureBlackMode, mode,
    );
    const colorScheme = colorSchemes?.[mode];
    const palette = { ...(typeof colorScheme === 'object' ? colorScheme.palette : undefined), mode };
    const themeOptions = { ...baseTheme, cssVariables: false as const, palette };
    const themeForColors = createMuiTheme(themeOptions);""",
    )
    replace_exact(
        theme_creator,
        "        deepmerge(appColorTheme, {\n            defaultColorScheme: mode,\n            direction,",
        "        deepmerge(themeOptions, {\n            direction,",
    )

    theme_context = root / "src" / "features" / "theme" / "AppThemeContext.tsx"
    replace_exact(
        theme_context,
        "useLayoutEffect, useMemo, useRef, useState } from 'react';",
        "useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from 'react';",
    )
    for line in (
        "import { MUI_THEME_MODE_KEY } from '@/lib/mui/MUI.constants.ts';",
        "import { AppStorage } from '@/lib/storage/AppStorage.ts';",
        "    const actualThemeMode = areMetadataServerSettingsReady ? themeMode : localThemeMode;",
    ):
        replace_exact(theme_context, line + "\n", "")
    replace_exact(
        theme_context,
        "export const AppThemeContextProvider =",
        """const subscribeToShelfTheme = (onChange: () => void) => {
    window.addEventListener('reader-theme-change', onChange);
    return () => window.removeEventListener('reader-theme-change', onChange);
};

const getShelfThemeMode = () => {
    const { readerThemeMode } = document.documentElement.dataset;
    return readerThemeMode === ThemeMode.LIGHT || readerThemeMode === ThemeMode.DARK
        ? readerThemeMode
        : ThemeMode.SYSTEM;
};

export const AppThemeContextProvider =""",
    )
    replace_exact(
        theme_context,
        "settings: { appTheme: serverAppTheme, themeMode, shouldUsePureBlackMode, customThemes, locale },",
        "settings: { appTheme: serverAppTheme, shouldUsePureBlackMode, customThemes, locale },",
    )
    replace_exact(
        theme_context,
        "    const [localThemeMode, setLocalThemeMode] = useLocalStorage(MUI_THEME_MODE_KEY, themeMode);",
        "    const themeMode = useSyncExternalStore(subscribeToShelfTheme, getShelfThemeMode);",
    )
    replace_exact(
        theme_context,
        "createUpdateMetadataServerSettings<'appTheme' | 'themeMode' | 'shouldUsePureBlackMode'>",
        "createUpdateMetadataServerSettings<'appTheme' | 'shouldUsePureBlackMode'>",
    )
    replace_exact(
        theme_context,
        "                setThemeMode: (value) => updateSetting('themeMode', value),",
        "                setThemeMode: () => {},",
    )
    replace_exact(theme_context, "                actualThemeMode as ThemeMode,", "                themeMode,")
    replace_exact(theme_context, "            actualThemeMode,", "            themeMode,")
    replace_exact(
        theme_context,
        """
        if (themeMode !== localThemeMode) {
            setLocalThemeMode(themeMode);
        }
    }, [serverAppTheme, localAppTheme, themeMode, localThemeMode]);""",
        """    }, [serverAppTheme, localAppTheme]);""",
    )
    replace_exact(
        theme_context,
        """        // The set background color is not necessary anymore, since the theme has been loaded
        document.documentElement.style.backgroundColor = '';
        const themeBackgroundColor = theme.palette.background.default;

        AppStorage.local.setItem('theme_background', themeBackgroundColor);""",
        "        const themeBackgroundColor = theme.palette.background.default;",
    )

    progress_bar_theme = (
        root / "src/features/reader/overlay/progress-bar/components/ReaderProgressBarDirectionWrapper.tsx"
    )
    replace_exact(
        progress_bar_theme,
        "import { ThemeProvider } from '@mui/material/styles';",
        "import { ThemeProvider, useTheme } from '@mui/material/styles';",
    )
    for line in (
        "import { useMetadataServerSettings } from '@/features/settings/services/ServerSettingsMetadata.ts';",
        "import { getTheme } from '@/features/theme/services/AppThemes.ts';",
        "import { createTheme } from '@/features/theme/services/ThemeCreator.ts';",
    ):
        replace_exact(progress_bar_theme, line + "\n", "")
    replace_exact(
        progress_bar_theme,
        """    const {
        settings: { customThemes, appTheme, themeMode, shouldUsePureBlackMode },
    } = useMetadataServerSettings();

    const readerTheme = useMemo(
        () => createTheme(themeMode, getTheme(appTheme, customThemes), shouldUsePureBlackMode, direction),
        [themeMode, appTheme, customThemes, shouldUsePureBlackMode, direction],
    );""",
        """    const theme = useTheme();
    const readerTheme = useMemo(() => ({ ...theme, direction }), [theme, direction]);""",
    )

    # 5. SubpathUtil: Router basename = '/reader', API base URL = root origin (no '/reader' suffix)
    subpath_ts = root / "src" / "lib" / "utils" / "SubpathUtil.ts"
    subpath_ts.write_text(
        """/*
 * Copyright (C) Contributors to the Suwayomi project
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

export class SubpathUtil {
    public static getSubpath(): string {
        return '/reader';
    }

    public static getRouterBasename(): string | undefined {
        return '/reader';
    }

    public static maybeAddAsSuffix(serverUrl: string): string {
        return serverUrl;
    }

    public static getPathname(): string {
        const p = window.location.pathname;
        return p.startsWith('/reader') ? p.slice('/reader'.length) || '/' : p;
    }
}
""",
        encoding="utf-8",
    )

    # 5b. Route single-source throat (W1): resolve canonical /series/:seriesId/book/:bookId paths via KomgaHostBridge
    app_routes_ts = root / "src" / "base" / "AppRoute.constants.ts"
    replace_exact(
        app_routes_ts,
        "import { UrlUtil } from '@/lib/UrlUtil.ts';",
        "import { UrlUtil } from '@/lib/UrlUtil.ts';\nimport { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';",
    )
    replace_exact(
        app_routes_ts,
        """            reader: {
                match: 'chapter/:chapterNum',
                path: (mangaId: MangaIdInfo['id'], chapterNum: ChapterSourceOrderInfo['sourceOrder']) =>
                    `/manga/${mangaId}/chapter/${chapterNum}`,
            },""",
        """            reader: {
                match: 'chapter/:chapterNum',
                path: (mangaId: MangaIdInfo['id'], chapterNum: ChapterSourceOrderInfo['sourceOrder']) => {
                    const route = KomgaHostBridge.resolveBookRoute(mangaId, chapterNum);
                    if (route) {
                        return `/series/${encodeURIComponent(route.seriesId)}/book/${encodeURIComponent(route.bookId)}`;
                    }
                    return `/manga/${mangaId}/chapter/${chapterNum}`;
                },
            },""",
    )
    replace_exact(
        app_routes_ts,
        """    reader: {
        match: '/manga/:mangaId/chapter/:chapterSourceOrder/*',
        path: (mangaId: MangaIdInfo['id'], chapterSourceOrder: ChapterSourceOrderInfo['sourceOrder']) =>
            `/manga/${mangaId}/chapter/${chapterSourceOrder}`,
        state: (state: RouteStateReader) => ({ ...state }),
    },""",
        """    reader: {
        match: '/series/:seriesId/book/:bookId/*',
        path: (mangaId: MangaIdInfo['id'], chapterSourceOrder: ChapterSourceOrderInfo['sourceOrder']) => {
            const route = KomgaHostBridge.resolveBookRoute(mangaId, chapterSourceOrder);
            if (route) {
                return `/series/${encodeURIComponent(route.seriesId)}/book/${encodeURIComponent(route.bookId)}`;
            }
            return `/manga/${mangaId}/chapter/${chapterSourceOrder}`;
        },
        state: (state: RouteStateReader) => ({ ...state }),
    },""",
    )

    use_back_button_ts = root / "src" / "base" / "hooks" / "useBackButton.ts"
    replace_exact(
        use_back_button_ts,
        "export const READER_REGEX = /\\/manga\\/[0-9]+\\/chapter\\/[0-9]+/g;",
        "export const READER_REGEX = /\\/(?:series\\/[^/]+\\/book\\/[^/]+|manga\\/[0-9]+\\/chapter\\/[0-9]+)/g;",
    )

    # 6. AuthManager: session cookie auth is handled by fake-komga-115 HTTP middleware
    auth_ts = root / "src" / "features" / "authentication" / "AuthManager.ts"
    replace_exact(
        auth_ts,
        "    private static authInitialized: boolean = false;\n\n    private static authRequired: boolean | null = null;",
        "    private static authInitialized: boolean = true;\n\n    private static authRequired: boolean | null = false;",
    )

    # 7. GraphQLClient: route all Apollo operations through in-process KomgaHostBridge link (zero WebSocket)
    gql_client = root / "src" / "lib" / "requests" / "client" / "GraphQLClient.ts"
    replace_exact(
        gql_client,
        "import { BaseClient } from '@/lib/requests/client/BaseClient.ts';",
        """import { BaseClient } from '@/lib/requests/client/BaseClient.ts';
import { GET_GLOBAL_METADATA, GET_GLOBAL_METADATAS } from '@/lib/graphql/metadata/GlobalMetadataQuery.ts';
import { GET_MANGA_META } from '@/lib/graphql/manga/MangaQuery.ts';
import { GET_CHAPTERS_READER } from '@/lib/graphql/chapter/ChapterQuery.ts';
import { ChapterOrderBy, SortOrder } from '@/lib/graphql/generated/graphql-base.types.ts';
import { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';""",
    )
    replace_exact(
        gql_client,
        """    override reset(): void {
        super.reset();

        this.client.clearStore();
        this.client.stop();

        this.resetWsClient(false);
        this.createClient();
    }""",
        """    override reset(): void {
        super.reset();

        this.client.clearStore();
        this.client.stop();

        this.createClient();
    }""",
    )
    replace_exact(
        gql_client,
        """    protected createClient(createWsClientLazily?: boolean) {
        this.createWSClient(createWsClientLazily);
        this.client = new ApolloClient({
            cache: new InMemoryCache({ typePolicies }),
            devtools: { enabled: true },
            link: this.createLink(),
        });
    }""",
        """    protected createClient(_createWsClientLazily?: boolean) {
        this.client = new ApolloClient({
            cache: new InMemoryCache({ typePolicies }),
            devtools: { enabled: false },
            link: KomgaHostBridge.createApolloLink(),
        });
        const { cache } = this.client;
        KomgaHostBridge.onChapterListRefreshed = (mangaId, data) => {
            cache.writeQuery({
                query: GET_CHAPTERS_READER,
                variables: { condition: { mangaId }, order: [{ by: ChapterOrderBy.SourceOrder, byType: SortOrder.Desc }] },
                data,
            });
        };
        KomgaHostBridge.onReaderMetadataRefreshed = (globalKeys, mangaIds) => {
            cache.batch({
                update: () => {
                    if (globalKeys.length) {
                        cache.writeQuery({ query: GET_GLOBAL_METADATAS, data: KomgaHostBridge.getGlobalMetadatas() });
                    }
                    for (const key of globalKeys) {
                        cache.writeQuery({
                            query: GET_GLOBAL_METADATA,
                            variables: { key },
                            data: KomgaHostBridge.getGlobalMetadata(key),
                        });
                    }
                    for (const id of mangaIds) {
                        cache.writeQuery({
                            query: GET_MANGA_META,
                            variables: { id },
                            data: { manga: { __typename: 'MangaType', id, meta: KomgaHostBridge.getMangaMeta(id) } },
                        });
                    }
                },
            });
        };
    }""",
    )

    # 8. Manga-friendly reader defaults (RTL, Double-page on wide screens, Single-page on mobile, Black canvas)
    reader_consts = root / "src" / "features" / "reader" / "settings" / "ReaderSettings.constants.tsx"
    replace_exact(
        reader_consts,
        "    progressBarPosition: ProgressBarPosition.AUTO,",
        "    progressBarPosition: ProgressBarPosition.BOTTOM,",
    )
    replace_exact(
        reader_consts,
        """    pageScaleMode: ReaderPageScaleMode.ORIGINAL,
    shouldStretchPage: false,
    shouldOffsetDoubleSpreads: false,
    shouldSkipDupChapters: true,
    shouldSkipFilteredChapters: false,
    shouldShowPageNumber: true,
    isStaticNav: false,
    readingDirection: ReadingDirection.LTR,
    readingMode: ReadingMode.SINGLE_PAGE,
    exitMode: ReaderExitMode.PREVIOUS,
    backgroundColor: ReaderBackgroundColor.THEME,""",
        """    pageScaleMode:
        typeof window !== 'undefined' && window.innerWidth >= 900
            ? ReaderPageScaleMode.SCREEN
            : ReaderPageScaleMode.WIDTH,
    shouldStretchPage: false,
    shouldOffsetDoubleSpreads: false,
    shouldSkipDupChapters: true,
    shouldSkipFilteredChapters: false,
    shouldShowPageNumber: true,
    isStaticNav: false,
    readingDirection: ReadingDirection.RTL,
    readingMode:
        typeof window !== 'undefined' && window.innerWidth >= 900
            ? ReadingMode.DOUBLE_PAGE
            : ReadingMode.SINGLE_PAGE,
    exitMode: ReaderExitMode.MANGA,
    backgroundColor: ReaderBackgroundColor.BLACK,""",
    )
    replace_exact(
        reader_consts,
        """    shouldShowReadingModePreview: true,
    shouldShowTapZoneLayoutPreview: true,""",
        """    shouldShowReadingModePreview: false,
    shouldShowTapZoneLayoutPreview: false,""",
    )
    replace_exact(
        reader_consts,
        "    shouldCropBorders: false,",
        "    shouldCropBorders: typeof window !== 'undefined' && window.innerWidth < 900,",
    )

    # 8a0. Narrow tag table so generic Manhwa/Manhua/韩漫/国漫/만화/漫画 tags don't trigger webtoon mode
    manga_consts = root / "src" / "features" / "manga" / "Manga.constants.ts"
    replace_exact(
        manga_consts,
        """export const MANGA_TAGS_BY_MANGA_TYPE: Record<MangaType, string[]> = {
    [MangaType.MANGA]: ['Manga', 'מנגה', '만화', '漫画', 'مانجا', 'مانگا', 'Mangá', 'Манга', 'மங்கா-', 'Truyện Nhật'],
    [MangaType.COMIC]: ['Còmic', 'Comic', 'BD', 'קומיקס', 'Komik', '코믹', 'Quadrinho', '美漫'],
    [MangaType.WEBTOON]: [
        'Webtoon',
        'וובטון',
        '웹툰',
        '网漫',
        '網路漫畫',
        'Tira llarga',
        'Long Strip',
        'Long strip',
        'רצועה ארוכה',
        '롱스트립',
        '条漫',
        'ويب تون (Webtoon)',
        'وبتون',
        'Webtoon‏',
        'ウェブトゥーン',
        'Веб-комикс',
        'வெப்டூன்-',
        'Вебтун',
        'Cuộn dọc',
        '條漫',
    ],
    [MangaType.MANHWA]: [
        'Manhwa',
        'מנהווה',
        '만화',
        '韩漫',
        'Tira llarga',
        'Long Strip',
        'Long strip',
        'רצועה ארוכה',
        '롱스트립',
        '条漫',
        'مانهوا',
        'מנגה קוראנית (Manhwa)',
        '韓国マンガ',
        'Манхва',
        'மன்அ்வா',
        'Truyện Hàn',
        '韓漫',
    ],
    [MangaType.MANHUA]: [
        'Manhua',
        'מנהואה',
        '만화',
        '国漫',
        'Tira llarga',
        'Long Strip',
        'Long strip',
        'רצועה ארוכה',
        '롱스트립',
        '条漫',
        'مانها',
        'מנגה סינית (Manhua)',
        '漫画',
        'Маньхуа',
        'மன்உவா',
        'Truyện Trung',
        '國漫',
    ],
};""",
        """export const MANGA_TAGS_BY_MANGA_TYPE: Record<MangaType, string[]> = {
    [MangaType.MANGA]: ['Manga', 'מנגה', '만화', '漫画', 'مانجا', 'مانگا', 'Mangá', 'Манга', 'மங்கா-', 'Truyện Nhật'],
    [MangaType.COMIC]: ['Còmic', 'Comic', 'BD', 'קומיקס', 'Komik', '코믹', 'Quadrinho', '美漫'],
    [MangaType.WEBTOON]: [
        'Webtoon',
        'webtoon',
        'Webtoons',
        'וובטון',
        '웹툰',
        'Tira llarga',
        'Long Strip',
        'Long strip',
        'long strip',
        'LongStrip',
        'רצועה ארוכה',
        '롱스트립',
        '条漫',
        '條漫',
        '长图',
        '長圖',
        '竖屏',
        '豎屏',
        '竖版',
        '豎版',
        'Vertical',
        'ويب تون (Webtoon)',
        'وبتون',
        'Webtoon‏',
        'ウェブトゥーン',
        'Веб-комикс',
        'வெப்டூன்-',
        'Вебтун',
        'Cuộn dọc',
    ],
    [MangaType.MANHWA]: [
        'Tira llarga',
        'Long Strip',
        'Long strip',
        'long strip',
        'רצועה ארוכה',
        '롱스트립',
        '条漫',
        '條漫',
    ],
    [MangaType.MANHUA]: [
        'Tira llarga',
        'Long Strip',
        'Long strip',
        'long strip',
        'רצועה ארוכה',
        '롱스트립',
        '条漫',
        '條漫',
    ],
};""",
    )

    # 8a0b. Respect series direction and persisted aspect-ratio detection in isAutoWebtoonMode.
    reader_settings_utils = root / "src" / "features" / "reader" / "settings" / "ReaderSettings.utils.tsx"
    replace_exact(
        reader_settings_utils,
        "import type { MangaGenreInfo, MangaSourceNameInfo } from '@/features/manga/Manga.types.ts';\nimport { Mangas } from '@/features/manga/services/Mangas.ts';",
        "import type { MangaGenreInfo, MangaIdInfo, MangaMetaInfo, MangaSourceNameInfo } from '@/features/manga/Manga.types.ts';\nimport { Mangas } from '@/features/manga/services/Mangas.ts';\nimport { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';",
    )
    replace_exact(
        reader_settings_utils,
        """export const isAutoWebtoonMode = (
    manga: MangaGenreInfo & MangaSourceNameInfo,
    shouldUseAutoWebtoonMode: IReaderSettings['shouldUseAutoWebtoonMode'],
    readingMode: IReaderSettingsWithDefaultFlag['readingMode'],
): boolean => shouldUseAutoWebtoonMode && readingMode.isDefault && Mangas.isLongStripType(manga);""",
        """export const isAutoWebtoonMode = (
    manga: MangaIdInfo & MangaGenreInfo & MangaSourceNameInfo & MangaMetaInfo,
    shouldUseAutoWebtoonMode: IReaderSettings['shouldUseAutoWebtoonMode'],
    readingMode: IReaderSettingsWithDefaultFlag['readingMode'],
): boolean => {
    if (!readingMode.isDefault) {
        return false;
    }
    const policy = KomgaHostBridge.getSeriesAutoWebtoonPolicy(manga.id);
    if (policy.suppressAutoWebtoon) {
        return false;
    }
    if (policy.forceWebtoon) {
        return true;
    }
    if (!shouldUseAutoWebtoonMode) {
        return false;
    }
    const detectedByRatio =
        KomgaHostBridge.isAutoWebtoonDetected(manga.id) ||
        Boolean(manga.meta?.some((meta) => meta.key === 'fk115_autoWebtoonDetected' && meta.value === '1'));
    return detectedByRatio || Mangas.isLongStripType(manga);
};""",
    )

    # 8a0b2. Select the reading mode and profile, with per-manga settings taking precedence.
    set_settings_hook = root / "src" / "features" / "reader" / "hooks" / "useReaderSetSettingsState.ts"
    replace_exact(
        set_settings_hook,
        "import { useEffect } from 'react';",
        "import { useEffect, useSyncExternalStore } from 'react';",
    )
    replace_exact(
        set_settings_hook,
        "import { ReadingMode } from '@/features/reader/Reader.types.ts';",
        "import { ReaderPageScaleMode, ReadingDirection, ReadingMode } from '@/features/reader/Reader.types.ts';\n"
        "import { extractOriginalKey } from '@/features/metadata/Metadata.utils.ts';\n"
        "import { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';",
    )
    replace_exact(
        set_settings_hook,
        "import { getReaderSettingsStore } from '@/features/reader/stores/ReaderStore.ts';",
        "import { getReaderSettingsStore, useReaderChaptersStore } from '@/features/reader/stores/ReaderStore.ts';",
    )
    replace_exact(
        set_settings_hook,
        "    useEffect(() => {",
        """    const currentChapterId = useReaderChaptersStore('currentChapter')?.id;
    const chapterDirectionHint = useSyncExternalStore(
        KomgaHostBridge.subscribeChapterDirection,
        () => KomgaHostBridge.getChapterReadingDirectionHint(currentChapterId),
    );

    useEffect(() => {""",
    )
    replace_exact(
        set_settings_hook,
        """        const defaultSettingsWithAutoReadingMode = {
            ...defaultSettings,
            readingMode: shouldUseWebtoonMode ? ReadingMode.WEBTOON : defaultSettings.readingMode,
        };

        const profile = shouldUseWebtoonMode
            ? ReadingMode.WEBTOON
            : settingsWithDefaultProfileFallback.readingMode.value;""",
        """        const { readingDirection } = KomgaHostBridge.getSeriesAutoWebtoonPolicy(mangaFromResponse.id);
        const automaticMode = shouldUseWebtoonMode
            ? ReadingMode.WEBTOON
            : settingsWithDefaultProfileFallback.readingMode.isDefault && readingDirection === 'VERTICAL'
              ? ReadingMode.CONTINUOUS_VERTICAL
              : undefined;
        const profile = automaticMode ?? settingsWithDefaultProfileFallback.readingMode.value;
        const hasExplicitGlobalPageScaleMode = Boolean(
            defaultSettingsMetadata &&
                Object.keys(defaultSettingsMetadata).some((key) => extractOriginalKey(key) === 'pageScaleMode'),
        );
        const defaultSettingsWithAutoReadingMode = {
            ...defaultSettings,
            readingMode: automaticMode ?? defaultSettings.readingMode,
            ...(profile === ReadingMode.WEBTOON && !hasExplicitGlobalPageScaleMode
                ? { pageScaleMode: ReaderPageScaleMode.WIDTH }
                : {}),
        };""",
    )
    replace_exact(
        set_settings_hook,
        "        const finalSettings = getReaderSettingsFor(mangaFromResponse, profileSettings);",
        """        const finalSettings = getReaderSettingsFor(mangaFromResponse, profileSettings);
        const effectiveReadingDirection = KomgaHostBridge.resolveEffectiveReadingDirection(
            mangaFromResponse.id,
            currentChapterId,
        );
        if (automaticMode !== undefined) {
            finalSettings.readingMode.value = automaticMode;
        }
        if (finalSettings.readingDirection.isDefault) {
            if (effectiveReadingDirection === 'LEFT_TO_RIGHT') {
                finalSettings.readingDirection.value = ReadingDirection.LTR;
            } else if (effectiveReadingDirection === 'RIGHT_TO_LEFT') {
                finalSettings.readingDirection.value = ReadingDirection.RTL;
            }
        }""",
    )
    replace_exact(
        set_settings_hook,
        "    }, [mangaResponse.data?.manga, defaultSettings]);",
        "    }, [mangaResponse.data?.manga, defaultSettings, currentChapterId, chapterDirectionHint]);",
    )

    # 8a0c. Expose naturalWidth/naturalHeight callback on page image load for aspect-ratio webtoon detection
    reader_utils = root / "src" / "features" / "reader" / "Reader.utils.ts"
    replace_exact(
        reader_utils,
        """export const createUpdateReaderPageLoadState =
    (
        actualPages: ReaderStatePages['pages'],
        setPagesToSpreadState: React.Dispatch<React.SetStateAction<ReaderPageSpreadState[]>>,
        setPageLoadStates: ReaderStatePages['setPageLoadStates'],
        setPageBackgroundColors: ReaderStatePages['setPageBackgroundColor'],
        readingMode: ReadingMode,
    ) =>
    (pagesIndex: number, url: string, isPrimary: boolean = true) => {
        if (pagesIndex > actualPages.length - 1) {
            return;
        }

        const page = actualPages[pagesIndex];
        const { index } = isPrimary ? page.primary : page.secondary!;

        const img = new Image();
        img.onload = () => {""",
        """export const createUpdateReaderPageLoadState =
    (
        actualPages: ReaderStatePages['pages'],
        setPagesToSpreadState: React.Dispatch<React.SetStateAction<ReaderPageSpreadState[]>>,
        setPageLoadStates: ReaderStatePages['setPageLoadStates'],
        setPageBackgroundColors: ReaderStatePages['setPageBackgroundColor'],
        readingMode: ReadingMode,
        onPageImageLoad?: (pageIndex: number, naturalWidth: number, naturalHeight: number) => void,
    ) =>
    (pagesIndex: number, url: string, isPrimary: boolean = true) => {
        if (pagesIndex > actualPages.length - 1) {
            return;
        }

        const page = actualPages[pagesIndex];
        const { index } = isPrimary ? page.primary : page.secondary!;

        const img = new Image();
        img.onload = () => {
            onPageImageLoad?.(index, img.naturalWidth, img.naturalHeight);""",
    )

    replace_exact(
        reader_utils,
        "import { defaultPromiseErrorHandler } from '@/lib/DefaultPromiseErrorHandler.ts';",
        """import { defaultPromiseErrorHandler } from '@/lib/DefaultPromiseErrorHandler.ts';
import { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';
import { parseKomgaPageUrl } from '@/host/StreamingLoadStatus.tsx';""",
    )
    replace_exact(
        reader_utils,
        """        img.crossOrigin = 'anonymous';
        img.src = url;""",
        """        img.crossOrigin = 'anonymous';
        const parsedPage = parseKomgaPageUrl(url);
        const requestUrl = parsedPage ? KomgaHostBridge.readerPageURL(url, parsedPage.bookId) : url;
        const warmPage = KomgaHostBridge.getWarmedPage(requestUrl);
        if (warmPage) {
            void warmPage.then((blob) => {
                if (!blob) {
                    img.src = requestUrl;
                    return;
                }
                const objectUrl = URL.createObjectURL(blob);
                const cleanup = () => URL.revokeObjectURL(objectUrl);
                img.addEventListener('load', cleanup, { once: true });
                img.addEventListener('error', cleanup, { once: true });
                img.src = objectUrl;
            });
        } else {
            img.src = requestUrl;
        }""",
    )

    # 8a. Fill missing Simplified Chinese translation for upstream auto-crop setting
    zh_po = root / "src" / "i18n" / "locales" / "zh-Hans.po"
    zh_text = zh_po.read_text(encoding="utf-8")
    if 'msgid "Crop borders"' not in zh_text:
        zh_po.write_text(
            zh_text.rstrip()
            + '\n\n#: src/features/reader/settings/layout/ReaderLayoutSettings.tsx\n'
            + 'msgid "Crop borders"\n'
            + 'msgstr "自动裁切白边"\n',
            encoding="utf-8",
        )

    # Open the upstream global settings on the Behaviour tab, and expose them from the reader dialog.
    settings_screens = root / "src" / "features" / "reader" / "settings" / "screens"
    global_settings = settings_screens / "GlobalReaderSettings.tsx"
    replace_exact(
        global_settings,
        "import { useAppTitle } from '@/features/navigation-bar/hooks/useAppTitle.ts';",
        """import { useAppTitle } from '@/features/navigation-bar/hooks/useAppTitle.ts';
import { ReaderSettingTab } from '@/features/reader/settings/ReaderSettings.constants.tsx';""",
    )
    replace_exact(global_settings, "useState(0)", "useState<number>(ReaderSettingTab.BEHAVIOUR)")

    manga_settings = settings_screens / "ReaderSettings.tsx"
    replace_exact(
        manga_settings,
        "import Dialog from '@mui/material/Dialog';",
        """import Button from '@mui/material/Button';
import Dialog from '@mui/material/Dialog';
import DialogActions from '@mui/material/DialogActions';
import { useLocation, useNavigate } from 'react-router-dom';
import { AppRoutes } from '@/base/AppRoute.constants.ts';
import { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';""",
    )
    replace_exact(
        manga_settings,
        "import { useReaderSettingsStore } from '@/features/reader/stores/ReaderStore.ts';",
        """import {
    getReaderChaptersStore,
    getReaderPagesStore,
    useReaderSettingsStore,
} from '@/features/reader/stores/ReaderStore.ts';""",
    )
    replace_exact(
        manga_settings,
        "    const settings = useReaderSettingsStore((state) => state);",
        """    const settings = useReaderSettingsStore((state) => state);
    const { pathname } = useLocation();
    const navigate = useNavigate();

    const openGlobalSettings = () => {
        const { currentChapter } = getReaderChaptersStore();
        if (currentChapter) {
            KomgaHostBridge.settingsReturnPage = {
                pathname,
                chapterId: currentChapter.id,
                pageIndex: getReaderPagesStore().currentPageIndex,
            };
        }
        close();
        navigate(AppRoutes.settings.children.reader.path, { state: { fromReader: true } });
    };""",
    )
    replace_exact(
        manga_settings,
        "            </DialogContent>",
        """            </DialogContent>
            <DialogActions sx={{ borderTop: 1, borderColor: 'divider', px: 2 }}>
                <Button variant="outlined" onClick={openGlobalSettings}>全局阅读器设置</Button>
            </DialogActions>""",
    )

    behaviour_settings = root / "src" / "features" / "reader" / "settings" / "behaviour" / "ReaderBehaviourSettings.tsx"
    replace_exact(behaviour_settings, "import Box from '@mui/material/Box';", """import Box from '@mui/material/Box';
import Button from '@mui/material/Button';""")
    replace_exact(
        behaviour_settings,
        "import { ReaderSettingExitMode } from '@/features/reader/settings/behaviour/components/ReaderSettingExitMode.tsx';\n",
        "",
    )
    replace_exact(
        behaviour_settings,
        "import Stack from '@mui/material/Stack';",
        "import Stack from '@mui/material/Stack';\nimport { LowBandwidthSetting } from '@/host/LowBandwidthSetting.tsx';",
    )
    replace_exact(
        behaviour_settings,
        "        <Stack sx={{ gap: 2 }}>",
        "        <Stack sx={{ gap: 2 }}>\n            <LowBandwidthSetting />",
    )
    replace_section(behaviour_settings, "            <ReaderSettingExitMode\n", "            <ReaderSettingScrollAmount\n")
    replace_section(
        behaviour_settings,
        "            <CheckboxInput\n                label={t`Skip duplicate chapters`}",
        "            {(isOffsetDoubleSpreadPagesEditable",
    )
    replace_section(
        behaviour_settings,
        "            <CheckboxInput\n                label={t`Inform about missing chapters on chapter transition`}",
        "            <CheckboxInput\n                label={t`Keep screen on`}",
    )
    replace_exact(
        behaviour_settings,
        "                label={t`Keep screen on`}",
        """                primaryText={t`Keep screen on`}
                secondaryText={t`Works only over HTTPS or when accessing locally.`}""",
    )
    for old, new, translation in (
        (
            "Briefly show current mode when reader is opened or mode got changed",
            "Show a preview when switching reading modes",
            "切换阅读模式时显示预览",
        ),
        (
            "Briefly show tap zone layout preview when reader is opened or layout got changed",
            "Show a preview when switching tap zone layouts",
            "切换触控区域时显示预览",
        ),
    ):
        replace_exact(behaviour_settings, f't`{old}`', f't`{new}`')
        zh_content = zh_po.read_text(encoding="utf-8")
        old_entry = zh_content.index(f'msgid "{old}"\n')
        old_entry_end = zh_content.index("\n\n", old_entry)
        replace_exact(
            zh_po,
            zh_content[old_entry:old_entry_end],
            f'msgid "{new}"\nmsgstr "{translation}"',
        )
    with zh_po.open("a", encoding="utf-8") as messages:
        messages.write(
            '\nmsgid "Works only over HTTPS or when accessing locally."\n'
            'msgstr "仅在 HTTPS 或本地访问环境下生效"\n'
            '\nmsgid "Read in fullscreen"\n'
            'msgstr "全屏阅读"\n'
        )
    replace_exact(
        behaviour_settings,
        """            {(isOffsetDoubleSpreadPagesEditable(settings.readingMode.value) || !isDefaultable) && (
                <CheckboxInput
                    label={t`Offset double spreads`}
                    checked={settings.shouldOffsetDoubleSpreads.value}
                    onChange={(_, checked) => updateSetting('shouldOffsetDoubleSpreads', checked)}
                />
            )}""",
        """            <Stack direction="row" sx={{ flexWrap: 'wrap', alignItems: 'center', gap: 1 }}>
                <CheckboxInput
                    primaryText={isDefaultable ? t`Offset double spreads` : '默认调整双页错位'}
                    secondaryText={isDefaultable
                        ? (settings.shouldOffsetDoubleSpreads.isDefault ? '跟随全局' : '本漫画单独设置')
                        : undefined}
                    checked={settings.shouldOffsetDoubleSpreads.value}
                    disabled={isDefaultable && !isOffsetDoubleSpreadPagesEditable(settings.readingMode.value)}
                    onChange={(_, checked) => updateSetting('shouldOffsetDoubleSpreads', checked)}
                />
                {isDefaultable && !settings.shouldOffsetDoubleSpreads.isDefault && (
                    <Button size="small" onClick={() => onDefault?.('shouldOffsetDoubleSpreads')}>
                        恢复跟随全局
                    </Button>
                )}
            </Stack>""",
    )

    reader_settings_tabs = root / "src/features/reader/settings/components/ReaderSettingsTabs.tsx"
    replace_exact(reader_settings_tabs, "import { withPropsFrom } from '@/base/hoc/withPropsFrom.tsx';\n", "")
    replace_exact(reader_settings_tabs, "const BaseReaderSettingsTabs = (", "export const ReaderSettingsTabs = (")
    replace_exact(reader_settings_tabs, "    mode: overlayMode,\n", "")
    replace_exact(
        reader_settings_tabs,
        "}: Pick<ReturnType<typeof ReaderService.useOverlayMode>, 'mode'> & {",
        "}: {",
    )
    replace_exact(
        reader_settings_tabs,
        "    const isTouchDevice = MediaQuery.useIsTouchDevice();",
        """    const isTouchDevice = MediaQuery.useIsTouchDevice();
    const { mode: overlayMode } = ReaderService.resolveOverlayMode(settings.overlayMode, isTouchDevice);""",
    )
    replace_exact(
        reader_settings_tabs,
        "                        ...applyStyles(!!areDefaultSettings, { zIndex: 2 }),",
        """                        ...applyStyles(!!areDefaultSettings, {
                            zIndex: 2,
                            bgcolor: 'background.paper',
                            color: 'text.primary',
                        }),""",
    )
    replace_exact(
        reader_settings_tabs,
        "            <Box sx={{ p: areDefaultSettings ? undefined : 2 }}>",
        """            <Box sx={areDefaultSettings ? { bgcolor: 'background.default', color: 'text.primary' } : { p: 2 }}>""",
    )
    replace_exact(
        reader_settings_tabs,
        """                                    <ReaderGeneralSettings
                                        overlayMode={overlayMode}
                                        settings={settings}
                                        updateSetting={(...args) => updateSetting(...args)}
                                        // @ts-expect-error - TS2322: Type boolean is not assignable to type true
                                        isDefaultable={!areDefaultSettings}""",
        """                                    <ReaderGeneralSettings
                                        overlayMode={overlayMode}
                                        settings={settings}
                                        updateSetting={(...args) => updateSetting(...args)}
                                        isGlobalPage={!!areDefaultSettings}""",
    )
    replace_exact(
        reader_settings_tabs,
        "\nexport const ReaderSettingsTabs = withPropsFrom(BaseReaderSettingsTabs, [ReaderService.useOverlayMode], ['mode']);\n",
        "",
    )

    # Fullscreen follows the browser state and ends when the reading route unmounts.
    general_settings = root / "src/features/reader/settings/general/ReaderGeneralSettings.tsx"
    replace_exact(general_settings, "import Stack", "import { useSyncExternalStore } from 'react';\nimport Stack")
    replace_exact(
        general_settings,
        "export const ReaderGeneralSettings = (",
        """const subscribeToFullscreen = (onChange: () => void) => {
    document.addEventListener('fullscreenchange', onChange);
    return () => document.removeEventListener('fullscreenchange', onChange);
};

const isFullscreen = () => document.fullscreenElement === document.documentElement;

const ReaderFullscreenSetting = () => {
    const { t } = useLingui();
    const checked = useSyncExternalStore(subscribeToFullscreen, isFullscreen);
    const supported =
        document.fullscreenEnabled &&
        typeof document.documentElement.requestFullscreen === 'function' &&
        typeof document.exitFullscreen === 'function';

    return (
        <CheckboxInput
            label={t`Read in fullscreen`}
            checked={checked}
            disabled={!supported}
            onChange={(_, enable) => {
                if (enable) ReaderService.enterFullscreen();
                else ReaderService.exitFullscreen();
            }}
        />
    );
};

export const ReaderGeneralSettings = (""",
    )
    replace_exact(
        general_settings,
        "    onDefault,\n}: Pick<IReaderSettings, 'overlayMode'> & ReaderSettingsTypeProps)",
        """    onDefault,
    isGlobalPage,
}: Pick<IReaderSettings, 'overlayMode'> &
    Pick<ReaderSettingsTypeProps, 'settings' | 'updateSetting' | 'onDefault'> & { isGlobalPage: boolean })""",
    )
    replace_section(
        general_settings,
        "            <CheckboxInput\n                label={t`Fullscreen`}",
        "            <ReaderSettingSafeAreaInset",
        "            {!isGlobalPage && <ReaderFullscreenSetting />}\n",
    )
    for path, line in (
        (root / "src/features/reader/Reader.types.ts", "    shouldEnterFullscreen: boolean;"),
        (reader_consts, "    shouldEnterFullscreen: undefined,"),
        (reader_consts, "    shouldEnterFullscreen: false,"),
    ):
        replace_exact(path, line + "\n", "")
    replace_exact(
        root / "src/features/metadata/Metadata.constants.ts",
        "    shouldEnterFullscreen: {\n        convert: convertToBoolean,\n    },\n",
        "",
    )

    reader_service = root / "src/features/reader/services/ReaderService.ts"
    replace_exact(
        reader_service,
        """import {
    DEFAULT_READER_SETTINGS,
    GLOBAL_READER_SETTING_KEYS,
} from '@/features/reader/settings/ReaderSettings.constants.tsx';""",
        "import { GLOBAL_READER_SETTING_KEYS } from '@/features/reader/settings/ReaderSettings.constants.tsx';",
    )
    for line in (
        "import { READER_REGEX, useBackButton } from '@/base/hooks/useBackButton.ts';",
        "import { getReaderSettings } from '@/features/reader/settings/ReaderSettingsMetadata.ts';",
    ):
        replace_exact(reader_service, line + "\n", "")
    replace_section(
        reader_service,
        "    static exitFullscreen(",
        "    static async openReader(",
        """    static exitFullscreen(): void {
        if (document.fullscreenElement === document.documentElement && typeof document.exitFullscreen === 'function') {
            document.exitFullscreen().catch(defaultPromiseErrorHandler('ReaderService::exitFullscreen'));
        }
    }

    static enterFullscreen(): void {
        const root = document.documentElement;
        if (document.fullscreenEnabled && typeof root.requestFullscreen === 'function') {
            root.requestFullscreen().catch(defaultPromiseErrorHandler('ReaderService::enterFullscreen'));
        }
    }

""",
    )
    replace_section(
        reader_service,
        "\n\n        const shouldEnterFullscreen = await",
        "\n    }\n\n    static downloadAhead(",
    )
    replace_exact(
        reader_service,
        """        const overlayMode = useReaderSettingsStore('overlayMode');

        const isAutoModeSelected""",
        """        const overlayMode = useReaderSettingsStore('overlayMode');
        return ReaderService.resolveOverlayMode(overlayMode, isTouchDevice);
    }

    static resolveOverlayMode(overlayMode: ReaderOverlayMode, isTouchDevice: boolean) {
        const isAutoModeSelected""",
    )

    reader_screen = root / "src" / "features" / "reader" / "screens" / "Reader.tsx"
    replace_exact(
        reader_screen,
        "import { useReaderResetStates }",
        "import { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';\nimport { ReaderService } from '@/features/reader/services/ReaderService.ts';\nimport { useReaderResetStates }",
    )
    replace_exact(
        reader_screen,
        """    const { chapterSourceOrder: paramChapterSourceOrder, mangaId: paramMangaId } = useParams<{
        chapterSourceOrder: string;
        mangaId: string;
    }>();
    const chapterSourceOrder = Number(paramChapterSourceOrder);
    const mangaId = Number(paramMangaId);""",
        """    const {
        seriesId: paramSeriesId,
        bookId: paramBookId,
        chapterSourceOrder: paramChapterSourceOrder,
        mangaId: paramMangaId,
    } = useParams<{
        seriesId?: string;
        bookId?: string;
        chapterSourceOrder?: string;
        mangaId?: string;
    }>();
    const resolvedMemoryIds =
        paramSeriesId && paramBookId ? KomgaHostBridge.resolveMemoryIds(paramSeriesId, paramBookId) : null;
    const chapterSourceOrder = resolvedMemoryIds
        ? resolvedMemoryIds.chapterSourceOrder
        : Number(paramChapterSourceOrder);
    const mangaId = resolvedMemoryIds ? resolvedMemoryIds.mangaId : Number(paramMangaId);""",
    )
    replace_exact(
        reader_screen,
        "    useReaderResetStates();",
        "    useEffect(() => () => ReaderService.exitFullscreen(), []);\n    useReaderResetStates();",
    )
    replace_exact(
        reader_screen,
        """        mangaResponse.loading ||
        (chaptersResponse.loading && chaptersResponse.dataState !== 'complete') ||
        defaultSettingsResponse.loading;""",
        """        (mangaResponse.loading && manga?.id !== mangaId) ||
        (chaptersResponse.loading && currentChapter?.mangaId !== mangaId);""",
    )
    replace_exact(reader_screen, "    if (error) {", "    if (error && (!manga || !currentChapter || !areSettingsSet)) {")

    # Keep only toolbar actions backed by the MangaAlpha host.
    reader_overlay = root / "src/features/reader/overlay"
    desktop_actions = reader_overlay / "navigation/desktop/components/ReaderNavBarDesktopActions.tsx"
    mobile_header = reader_overlay / "mobile/ReaderOverlayHeaderMobile.tsx"
    for toolbar in (desktop_actions, mobile_header):
        for line in (
            "import { ReaderLibraryButton } from '@/features/reader/overlay/navigation/components/ReaderLibraryButton.tsx';",
            "import { ReaderBookmarkButton } from '@/features/reader/overlay/navigation/components/ReaderBookmarkButton.tsx';",
            "import { requestManager } from '@/lib/requests/RequestManager.ts';",
        ):
            replace_exact(toolbar, line + "\n", "")

    for line in (
        "import DownloadIcon from '@mui/icons-material/Download';",
        "import DeleteIcon from '@mui/icons-material/Delete';",
        "import { Chapters } from '@/features/chapter/services/Chapters.ts';",
        "import { DownloadStateIndicatorCircular } from '@/base/components/downloads/DownloadStateIndicatorCircular.tsx';",
        "import type { ChapterDownloadInfo, ChapterIdInfo } from '@/features/chapter/Chapter.types.ts';",
        "import { IconWebView } from '@/assets/icons/IconWebView.tsx';",
        "            <ReaderLibraryButton />",
        "            <ReaderBookmarkButton id={id} isBookmarked={isBookmarked} />",
        "            <DownloadButton id={id} isDownloaded={isDownloaded} />",
    ):
        replace_exact(desktop_actions, line + "\n", "")
    replace_exact(desktop_actions, "import { CHAPTER_ACTION_TO_TRANSLATION, FALLBACK_CHAPTER }", "import { FALLBACK_CHAPTER }")
    replace_section(desktop_actions, "const DownloadButton = ", "export const ReaderNavBarDesktopActions =")
    replace_section(
        desktop_actions,
        "    const { id, name, isDownloaded, isBookmarked, realUrl }",
        "\n    const { t } = useLingui();",
        "    const { name, realUrl } = useReaderChaptersStore('currentChapter') ?? FALLBACK_CHAPTER;\n",
    )
    replace_section(
        desktop_actions,
        "            <CustomTooltip title={t`Open in WebView`}",
        "            <ShareGuard>",
    )

    replace_exact(
        mobile_header,
        "    const { id: chapterId, name, realUrl, isBookmarked }",
        "    const { name, realUrl }",
    )
    replace_exact(
        mobile_header,
        "                <ReaderLibraryButton />\n"
        "                <ReaderBookmarkButton id={chapterId} isBookmarked={isBookmarked} />\n",
        "",
    )
    replace_section(
        mobile_header,
        """                    <MenuItem
                        component={Link}
                        disabled={!realUrl}
                        href={realUrl ? requestManager.getWebviewUrl(realUrl) : ''}""",
        "                    <ShareGuard>",
    )
    replace_section(
        mobile_header,
        "                    <ShareGuard>\n",
        "                    <ShareGuard>\n",
    )
    for toolbar in (desktop_actions, mobile_header):
        replace_exact(
            toolbar,
            "url: realUrl ?? undefined,",
            "url: realUrl ? new URL(realUrl, window.location.origin).href : undefined,",
        )

    # Returning from settings remounts the reader. Resume from the page shown before leaving.
    reader_viewer = root / "src" / "features" / "reader" / "viewer" / "ReaderViewer.tsx"
    replace_exact(
        reader_viewer,
        "import { useLocation } from 'react-router-dom';",
        """import { useLocation, useNavigate, useParams } from 'react-router-dom';
import { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';
import { attachReaderTouchSwipe, isSwipePagedReadingMode } from '@/host/ReaderSwipeGesture.ts';""",
    )
    replace_exact(
        reader_viewer,
        """    getReaderAutoScrollStore,
    getReaderStore,""",
        """    getReaderAutoScrollStore,
    getReaderSettingsStore,
    getReaderStore,""",
    )
    replace_exact(
        reader_viewer,
        "    useEffect(() => getReaderAutoScrollStore().setScrollRef(scrollElementRef.current), []);",
        """    useEffect(() => getReaderAutoScrollStore().setScrollRef(scrollElementRef.current), []);

    useEffect(() => {
        const scrollElement = scrollElementRef.current;
        if (!scrollElement || !isSwipePagedReadingMode(readingMode)) {
            return () => {};
        }

        return attachReaderTouchSwipe(scrollElement, {
            getReadingMode: () => getReaderSettingsStore().readingMode.value,
            getReadingDirection: () => getReaderSettingsStore().readingDirection.value,
            onSwipe: (logicalDirection) => {
                ReaderControls.openPage(logicalDirection, 'ltr');
            },
        });
    }, [readingMode]);""",
    )
    replace_exact(
        reader_viewer,
        "    const { resumeMode = ReaderResumeMode.START } = useLocation<RouteStateReader>().state ?? STABLE_EMPTY_OBJECT;",
        """    const { pathname, search, hash, state } = useLocation<RouteStateReader>();
    const { seriesId, bookId, chapterSourceOrder, mangaId } = useParams<{
        seriesId?: string;
        bookId?: string;
        chapterSourceOrder?: string;
        mangaId?: string;
    }>();
    const navigate = useNavigate();
    const { resumeMode = ReaderResumeMode.LAST_READ } = state ?? STABLE_EMPTY_OBJECT;
    const [settingsReturnPage] = useState(() => {
        const page = KomgaHostBridge.settingsReturnPage;
        return page?.pathname === pathname ? page : undefined;
    });

    useEffect(() => {
        const resolvedIds = seriesId && bookId ? KomgaHostBridge.resolveMemoryIds(seriesId, bookId) : null;
        const routeMangaId = resolvedIds ? resolvedIds.mangaId : Number(mangaId);
        const routeChapterOrder = resolvedIds ? resolvedIds.chapterSourceOrder : Number(chapterSourceOrder);
        if (
            isCurrentChapterReady &&
            currentChapter &&
            currentChapter.mangaId === routeMangaId &&
            currentChapter.sourceOrder === routeChapterOrder &&
            resumeMode === ReaderResumeMode.START
        ) {
            navigate({ pathname, search, hash }, {
                replace: true,
                state: { ...state, resumeMode: ReaderResumeMode.LAST_READ },
            });
        }
    }, [isCurrentChapterReady, currentChapter, seriesId, bookId, chapterSourceOrder, mangaId, resumeMode, navigate, pathname, search, hash, state]);

    useEffect(() => {
        if (settingsReturnPage && settingsReturnPage === KomgaHostBridge.settingsReturnPage) {
            KomgaHostBridge.settingsReturnPage = undefined;
        }
    }, [settingsReturnPage]);""",
    )
    replace_exact(
        reader_viewer,
        "                return (\n                    <ReaderChapterViewer",
        """                const returnPageIndex = isInitialChapter && settingsReturnPage?.chapterId === chapter.id
                    ? settingsReturnPage.pageIndex
                    : undefined;

                return (
                    <ReaderChapterViewer""",
    )
    replace_exact(
        reader_viewer,
        "lastPageRead={coerceIn(chapter.lastPageRead, 0, chapter.pageCount - 1)}",
        "lastPageRead={returnPageIndex ?? KomgaHostBridge.getLivePage(chapter.id) ?? chapter.lastPageRead}",
    )
    replace_exact(reader_viewer, "import { coerceIn, noOp }", "import { noOp }")
    replace_exact(
        reader_viewer,
        "                        resumeMode={getReaderChapterViewResumeMode(",
        "                        resumeMode={returnPageIndex !== undefined ? ReaderResumeMode.LAST_READ : getReaderChapterViewResumeMode(",
    )

    reader_controls = root / "src/features/reader/services/ReaderControls.ts"
    replace_exact(
        reader_controls,
        "import { Chapters } from '@/features/chapter/services/Chapters.ts';",
        """import { Chapters } from '@/features/chapter/services/Chapters.ts';
import { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';""",
    )
    replace_exact(reader_controls, "    getReaderChapterFromCache,\n", "")
    replace_exact(reader_controls, "    private updateCurrentPageTimeout: NodeJS.Timeout | undefined;\n\n", "")
    replace_exact(reader_controls, "        const updateChapter = ReaderService.useUpdateChapter();\n", "")
    replace_exact(
        reader_controls,
        "            (pageIndex, debounceChapterUpdate = true, endReached = false) => {",
        "            (pageIndex, _debounceChapterUpdate = true, endReached = false) => {",
    )
    replace_exact(
        reader_controls,
        """                const { currentChapter, chapters, previousChapter, nextChapter, visibleChapters } =
                    getReaderChaptersStore();""",
        """                const { currentChapter, chapters, previousChapter, nextChapter, visibleChapters, isCurrentChapterReady } =
                    getReaderChaptersStore();""",
    )
    replace_exact(
        reader_controls,
        """                if (!currentChapter) {
                    return;
                }

                const nextChapters""",
        """                if (!currentChapter || !isCurrentChapterReady) {
                    return;
                }

                KomgaHostBridge.recordViewportPage(currentChapter.id, pageIndex, endReached);

                const nextChapters""",
    )
    replace_section(
        reader_controls,
        "\n\n                const handleCurrentPageIndexChange = ",
        "            },\n            [downloadAheadLimit],",
        "\n",
    )

    chapters_state = root / "src/features/reader/hooks/useReaderSetChaptersState.ts"
    replace_exact(
        chapters_state,
        "    const locationState = useLocation<RouteStateReader>().state;",
        "    const { state: locationState, search, hash } = useLocation<RouteStateReader>();",
    )
    replace_exact(chapters_state, "            navigate('', {", "            navigate({ search, hash }, {")

    replace_exact(
        chapters_state,
        "(newMangaChapters[newMangaChapters.length - chapterSourceOrder] ?? null)",
        "newMangaChapters.find((chapter) => chapter.sourceOrder === chapterSourceOrder)",
    )
    replace_exact(chapters_state, "filterChapters(mangaChapters ?? newMangaChapters,", "filterChapters(newMangaChapters,")
    replace_exact(chapters_state, "                mangaChapters: prevState.mangaChapters ?? newMangaChapters,", "                mangaChapters: newMangaChapters,")
    replace_exact(chapters_state, "    mangaChapters: ReaderStateChapters['mangaChapters'],\n", "")
    reader_screen = root / "src/features/reader/screens/Reader.tsx"
    replace_exact(reader_screen, "const { mangaChapters, initialChapter,", "const { initialChapter,")
    replace_exact(reader_screen, "        'mangaChapters',\n", "")
    replace_exact(reader_screen, "        chapterSourceOrder,\n        mangaChapters,\n", "        chapterSourceOrder,\n")

    pages_state = root / "src/features/reader/viewer/hooks/useReaderSetPagesState.ts"
    replace_exact(
        pages_state,
        "import { UrlUtil } from '@/lib/UrlUtil.ts';",
        "import { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';",
    )
    replace_exact(
        pages_state,
        """        const newPages = tmpPages.map((page) =>
            UrlUtil.addParams(page, { sourceId: getReaderStore().manga?.sourceId }),
        );""",
        """        const sourceId = getReaderStore().manga?.sourceId;
        const newPages = tmpPages.map((page) => {
            const url = new URL(page, window.location.origin);
            if (sourceId) url.searchParams.set('sourceId', sourceId);
            return url.pathname + url.search;
        });""",
    )
    replace_exact(
        pages_state,
        "        setCurrentPageIndex(initialReaderPageIndex);",
        """        if (isCurrentChapter) {
            KomgaHostBridge.setLivePage(pagesPayload.chapter.id, initialReaderPageIndex);
        }
        setCurrentPageIndex(initialReaderPageIndex);""",
    )

    # 8b. Never auto-pop tap-zone overlay or reading-mode toast on initial reader open
    preview_hook = root / "src" / "features" / "reader" / "hooks" / "useReaderShowSettingPreviewOnChange.ts"
    replace_exact(
        preview_hook,
        """        if (isLoading || error || !areSettingsSet) {
            return;
        }

        const didReadingModeChange = JSON.stringify(readingMode) !== JSON.stringify(previousReadingMode.current);""",
        """        if (isLoading || error || !areSettingsSet) {
            return;
        }

        if (isInitialPreview.current) {
            previousReadingMode.current = readingMode;
            previousTapZoneLayout.current = tapZoneLayout;
            previousTapZoneInvertMode.current = tapZoneInvertMode;
            isInitialPreview.current = false;
            return;
        }

        const didReadingModeChange = JSON.stringify(readingMode) !== JSON.stringify(previousReadingMode.current);""",
    )

    # 9. ReaderService.useExit: return cleanly to /series/{seriesId} on fake-komga-115 Bookshelf
    replace_exact(
        reader_service,
        "        ReactRouter.navigate(AppRoutes.reader.path(chapter.mangaId, chapter.sourceOrder), {\n            replace: true,",
        """        const nextSearchParams = new URLSearchParams(window.location.search);
        nextSearchParams.delete('page');
        const nextSearch = nextSearchParams.toString();
        ReactRouter.navigate({
            pathname: AppRoutes.reader.path(chapter.mangaId, chapter.sourceOrder),
            search: nextSearch ? `?${nextSearch}` : '',
        }, {
            replace: true,""",
    )
    replace_exact(
        reader_service,
        "import { useNavigate } from 'react-router-dom';\n",
        "",
    )
    replace_exact(
        reader_service,
        "import { ReaderExitMode, ReaderOverlayMode, ReadingDirection, ReadingMode } from '@/features/reader/Reader.types.ts';",
        "import { ReaderOverlayMode, ReadingDirection, ReadingMode } from '@/features/reader/Reader.types.ts';",
    )
    replace_exact(
        reader_service,
        "import { UrlUtil } from '@/lib/UrlUtil.ts';",
        "import { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';",
    )
    replace_exact(
        reader_service,
        """    static useExit(): () => void {
        const exitMode = useReaderSettingsStore('exitMode');
        const handleBack = useBackButton();
        const navigate = useNavigate();

        const openMangaPage = useCallback(() => {
            const { manga } = getReaderStore();

            if (!manga) {
                return () => {};
            }

            return navigate(AppRoutes.manga.path(manga.id));
        }, []);

        switch (exitMode) {
            case ReaderExitMode.PREVIOUS:
                return handleBack;
            case ReaderExitMode.MANGA:
                return openMangaPage;
            default:
                throw new Error(`Unexpected "exitMode" (${exitMode})`);
        }
    }""",
        """    static useExit(): () => void {
        return useCallback(() => {
            const { manga } = getReaderStore();
            const seriesId = manga ? KomgaHostBridge.getSeriesIdForManga(manga.id) : undefined;
            void KomgaHostBridge.exitToPrevious(seriesId);
        }, []);
    }""",
    )

    # 9b. Route every in-reader exit/title/link through the history-aware host bridge.
    desktop_metadata = reader_overlay / "navigation/desktop/components/ReaderNavBarDesktopMetadata.tsx"
    replace_exact(
        desktop_metadata,
        "import { Link as RouterLink } from 'react-router-dom';\n",
        "import { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';\n",
    )
    replace_exact(desktop_metadata, "import { AppRoutes } from '@/base/AppRoute.constants.ts';\n", "")
    replace_exact(
        desktop_metadata,
        "    }) => (\n        <Stack>",
        """    }) => {
        const seriesId = KomgaHostBridge.getSeriesIdForManga(mangaId);
        const seriesHref = seriesId ? `/series/${encodeURIComponent(seriesId)}` : '/';
        return (
        <Stack>""",
    )
    replace_exact(
        desktop_metadata,
        "        </Stack>\n    ),\n);",
        "        </Stack>\n        );\n    },\n);",
    )
    replace_exact(
        desktop_metadata,
        """                    <Link
                        component={RouterLink}
                        to={AppRoutes.manga.path(mangaId)}
                        sx={{ textDecoration: 'none', color: 'inherit' }}
                    >
                        {mangaTitle}
                    </Link>""",
        """                    <Link
                        href={seriesHref}
                        onClick={(e) => {
                            if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
                            e.preventDefault();
                            void KomgaHostBridge.exitToSeries(seriesId);
                        }}
                        sx={{ textDecoration: 'none', color: 'inherit' }}
                    >
                        {mangaTitle}
                    </Link>""",
    )

    replace_exact(
        mobile_header,
        "import { Link as RouterLink } from 'react-router-dom';\n",
        "import { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';\n",
    )
    replace_exact(mobile_header, "import { AppRoutes } from '@/base/AppRoute.constants.ts';\n", "")
    replace_exact(
        mobile_header,
        "    const { id: mangaId, title } = manga ?? DEFAULT_MANGA;",
        """    const { id: mangaId, title } = manga ?? DEFAULT_MANGA;
    const seriesId = KomgaHostBridge.getSeriesIdForManga(mangaId);
    const seriesHref = seriesId ? `/series/${encodeURIComponent(seriesId)}` : '/';""",
    )
    replace_exact(
        mobile_header,
        """                                    <Link
                                        component={RouterLink}
                                        to={AppRoutes.manga.path(mangaId)}
                                        sx={{ textDecoration: 'none', color: 'inherit' }}
                                    >
                                        {title}
                                    </Link>""",
        """                                    <Link
                                        href={seriesHref}
                                        onClick={(e) => {
                                            if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
                                            e.preventDefault();
                                            void KomgaHostBridge.exitToSeries(seriesId);
                                        }}
                                        sx={{ textDecoration: 'none', color: 'inherit' }}
                                    >
                                        {title}
                                    </Link>""",
    )

    transition_page = root / "src/features/reader/viewer/components/ReaderTransitionPage.tsx"
    replace_exact(
        transition_page,
        "import { Link } from 'react-router-dom';\n",
        "import { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';\n",
    )
    replace_exact(
        transition_page,
        "import { useBackButton } from '@/base/hooks/useBackButton.ts';\n",
        "import { ReaderService } from '@/features/reader/services/ReaderService.ts';\n",
    )
    replace_exact(transition_page, "import { AppRoutes } from '@/base/AppRoute.constants.ts';\n", "")
    replace_exact(
        transition_page,
        "    const manga = useReaderStore('manga');",
        """    const manga = useReaderStore('manga');
    const seriesId = manga ? KomgaHostBridge.getSeriesIdForManga(manga.id) : undefined;
    const seriesHref = seriesId ? `/series/${encodeURIComponent(seriesId)}` : '/';""",
    )
    replace_exact(
        transition_page,
        "            const handleBack = useBackButton();",
        "            const handleBack = ReaderService.useExit();",
    )
    replace_exact(
        transition_page,
        """                        <Button
                            sx={{ flexGrow: 1 }}
                            component={Link}
                            onClick={(e) => {
                                e.stopPropagation();
                            }}
                            variant="contained"
                            to={AppRoutes.manga.path(manga?.id ?? -1)}
                        >
                            {t`Exit to manga page`}
                        </Button>""",
        """                        <Button
                            sx={{ flexGrow: 1 }}
                            href={seriesHref}
                            onClick={(e) => {
                                e.stopPropagation();
                                if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
                                e.preventDefault();
                                void KomgaHostBridge.exitToSeries(seriesId);
                            }}
                            variant="contained"
                        >
                            {t`Exit to manga page`}
                        </Button>""",
    )

    # 10. Streaming loading progress indicators & auto-webtoon front-5-page aspect-ratio probe
    chapter_viewer = root / "src" / "features" / "reader" / "viewer" / "ReaderChapterViewer.tsx"
    replace_exact(
        chapter_viewer,
        "import { LoadingPlaceholder } from '@/base/components/feedback/LoadingPlaceholder.tsx';",
        "import { MANGA_META_FIELDS } from '@/lib/graphql/manga/MangaFragments.ts';\nimport { KomgaHostBridge, isAutoWebtoonRatioTriggered, shouldRecordAutoWebtoonSample } from '@/host/KomgaHostBridge.ts';\nimport { BookIndexProgress, EPUBUnsupportedCard } from '@/host/StreamingLoadStatus.tsx';",
    )
    replace_exact(
        chapter_viewer,
        "import { getReaderChaptersStore, getReaderPagesStore } from '@/features/reader/stores/ReaderStore.ts';",
        "import { getReaderChaptersStore, getReaderPagesStore, getReaderSettingsStore, getReaderStore } from '@/features/reader/stores/ReaderStore.ts';",
    )
    replace_exact(
        chapter_viewer,
        """    const onLoad = useMemo(
        () =>
            createUpdateReaderPageLoadState(
                actualPages,
                (value) => {
                    if (isCurrentChapterRef.current) {
                        getReaderPagesStore().setPageSpreadStates(value);
                    }

                    setPagesToSpreadState(value);
                },
                (value) => {
                    if (isCurrentChapterRef.current) {
                        getReaderPagesStore().setPageLoadStates(value);
                    }

                    setPageLoadStates(value);
                },
                (value) => {
                    if (isCurrentChapterRef.current) {
                        getReaderPagesStore().setPageBackgroundColor(value);
                    }

                    setPageBackgroundColors(value);
                },
                readingMode,
            ),
        [actualPages, readingMode],
    );""",
        """    const sampledWebtoonRatiosRef = useRef<Map<number, number>>(new Map());
    const autoWebtoonAppliedRef = useRef<boolean>(false);

    useEffect(() => {
        sampledWebtoonRatiosRef.current.clear();
        autoWebtoonAppliedRef.current = false;
    }, [chapterId]);

    const handlePageImageLoad = useCallback(
        (pageIndex: number, naturalWidth: number, naturalHeight: number) => {
            if (!isCurrentChapterRef.current || autoWebtoonAppliedRef.current) {
                return;
            }
            const { manga } = getReaderStore();
            const settings = getReaderSettingsStore();
            if (!manga || !settings.shouldUseAutoWebtoonMode || !settings.readingMode.isDefault) {
                return;
            }
            if (settings.readingMode.value === ReadingMode.WEBTOON) {
                return;
            }
            if (KomgaHostBridge.getSeriesAutoWebtoonPolicy(manga.id).suppressAutoWebtoon) {
                return;
            }
            const ratio = shouldRecordAutoWebtoonSample({
                pageIndex,
                naturalWidth,
                naturalHeight,
                totalPages,
            });
            if (ratio === null) {
                return;
            }
            sampledWebtoonRatiosRef.current.set(pageIndex, ratio);
            if (!isAutoWebtoonRatioTriggered(sampledWebtoonRatiosRef.current)) {
                return;
            }
            autoWebtoonAppliedRef.current = true;
            KomgaHostBridge.markAutoWebtoonDetected(manga.id);
            const { cache } = requestManager.graphQLClient.client;
            const cacheId = cache.identify({ __typename: 'MangaType', id: manga.id });
            if (cacheId) {
                const existingMeta = manga.meta ?? [];
                const nextMeta = [
                    ...existingMeta.filter((meta) => meta.key !== 'fk115_autoWebtoonDetected'),
                    {
                        __typename: 'MangaMetaType' as const,
                        mangaId: manga.id,
                        key: 'fk115_autoWebtoonDetected',
                        value: '1',
                    },
                ];
                cache.modify({
                    id: cacheId,
                    fields: {
                        meta() {
                            return nextMeta.map((meta) =>
                                cache.writeFragment({
                                    fragment: MANGA_META_FIELDS,
                                    data: {
                                        __typename: 'MangaMetaType',
                                        mangaId: manga.id,
                                        key: meta.key,
                                        value: meta.value,
                                    },
                                }),
                            );
                        },
                    },
                });
            }
        },
        [totalPages],
    );

    const onLoad = useMemo(
        () =>
            createUpdateReaderPageLoadState(
                actualPages,
                (value) => {
                    if (isCurrentChapterRef.current) {
                        getReaderPagesStore().setPageSpreadStates(value);
                    }

                    setPagesToSpreadState(value);
                },
                (value) => {
                    if (isCurrentChapterRef.current) {
                        getReaderPagesStore().setPageLoadStates(value);
                    }

                    setPageLoadStates(value);
                },
                (value) => {
                    if (isCurrentChapterRef.current) {
                        getReaderPagesStore().setPageBackgroundColor(value);
                    }

                    setPageBackgroundColors(value);
                },
                readingMode,
                handlePageImageLoad,
            ),
        [actualPages, readingMode, handlePageImageLoad],
    );""",
    )
    replace_exact(
        chapter_viewer,
        """    if (pagesResponse.error) {
        if (shouldHideChapter) {
            return null;
        }

        return (
            <Box
                sx={{
                    minHeight: '100%',
                    minWidth: '100%',
                    display: 'grid',
                    placeItems: 'center',
                    position: 'relative',
                }}
            >
                <EmptyViewAbsoluteCentered
                    message={t`Unable to load data`}
                    messageExtra={getErrorMessage(pagesResponse.error)}
                    retry={() => {
                        doFetchPages();
                    }}
                />
            </Box>
        );
    }""",
        """    if (pagesResponse.error) {
        if (shouldHideChapter) {
            return null;
        }

        const epubError = KomgaHostBridge.getChapterEPUBError(chapterId, pagesResponse.error);
        if (epubError) {
            return (
                <Box
                    sx={{
                        minHeight: '100dvh',
                        width: '100%',
                        minWidth: '100%',
                        display: 'grid',
                        placeItems: 'center',
                        position: 'relative',
                        p: 2,
                        boxSizing: 'border-box',
                    }}
                >
                    <EPUBUnsupportedCard chapterId={chapterId} error={epubError} />
                </Box>
            );
        }

        return (
            <Box
                sx={{
                    minHeight: '100%',
                    minWidth: '100%',
                    display: 'grid',
                    placeItems: 'center',
                    position: 'relative',
                }}
            >
                <EmptyViewAbsoluteCentered
                    message={t`Unable to load data`}
                    messageExtra={getErrorMessage(pagesResponse.error)}
                    retry={() => {
                        doFetchPages();
                    }}
                />
            </Box>
        );
    }""",
    )
    replace_exact(
        chapter_viewer,
        "                <LoadingPlaceholder />",
        "                <BookIndexProgress bookId={KomgaHostBridge.getBookIdForChapter(chapterId)} />",
    )

    request_manager = root / "src/lib/requests/RequestManager.ts"
    replace_exact(
        request_manager,
        "import { AuthManager } from '@/features/authentication/AuthManager.ts';",
        """import { AuthManager } from '@/features/authentication/AuthManager.ts';
import { ImageSingleflight } from '@/host/ImageSingleflight.ts';
import { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';""",
    )
    replace_exact(
        request_manager,
        "    private readonly imageQueue: SourceAwareQueue;",
        """    private readonly imageQueue: SourceAwareQueue;

    private readonly imageSingleflight = new ImageSingleflight();""",
    )
    replace_exact(
        request_manager,
        """    private async fetchImageViaFetchApi(
        url: string,
        { priority, shouldDecode, disableCors, ignoreQueue }: ImageRequestOptions = {},
    )""",
        """    private async fetchImageViaFetchApi(
        url: string,
        { priority, shouldDecode, disableCors, ignoreQueue }: ImageRequestOptions = {},
        warmPage?: Promise<Blob | null>,
    )""",
    )
    replace_exact(
        request_manager,
        """            () =>
                this.restClient
                    .fetcher(url, {
                        checkResponseIsJson: false,
                        config: {
                            signal,
                            priority: 'low',
                        },
                    })
                    .then((data) => data.blob())
                    .then((data) => URL.createObjectURL(data))
                    .then(async (imageUrl) => {
                        objectUrl = imageUrl;

                        await this.optionallyDecodeImage(imageUrl, shouldDecode, disableCors);

                        return imageUrl;
                    }),""",
        """            async () => {
                const warmed = warmPage && await warmPage;
                signal.throwIfAborted();
                const blob = warmed ?? await this.restClient.fetcher(url, {
                    checkResponseIsJson: false,
                    config: { signal, priority: 'low' },
                }).then((data) => data.blob());
                signal.throwIfAborted();
                if (!blob) throw new Error('Missing image response');
                if (disposed) throw new DOMException('Image request disposed', 'AbortError');
                objectUrl = URL.createObjectURL(blob);
                return this.optionallyDecodeImage(objectUrl, shouldDecode, disableCors);
            },""",
    )
    replace_exact(
        request_manager,
        """        if (finalOptions.useFetchApi) {
            return this.fetchImageViaFetchApi(url, { ...finalOptions, shouldDecode });
        }

        return this.fetchImageViaTag(url, { ...finalOptions, shouldDecode });""",
        """        return this.imageSingleflight.request(
            url,
            {
                priority: options.priority,
                shouldDecode,
                disableCors: finalOptions.disableCors,
                useFetchApi: Boolean(finalOptions.useFetchApi),
            },
            () => {
                const warmPage = KomgaHostBridge.getWarmedPage(url);
                if (warmPage || finalOptions.useFetchApi) {
                    return this.fetchImageViaFetchApi(url, { ...finalOptions, shouldDecode }, warmPage);
                }

                return this.fetchImageViaTag(url, { ...finalOptions, shouldDecode });
            },
            shouldDecode
                ? (resolvedUrl) => this.optionallyDecodeImage(resolvedUrl, true, finalOptions.disableCors)
                : undefined,
        );""",
    )

    replace_exact(
        request_manager,
        "        let objectUrl: string = '';",
        "        let objectUrl: string = '';\n        let disposed = false;",
    )
    replace_exact(
        request_manager,
        "            cleanup: () => URL.revokeObjectURL(objectUrl),",
        """            cleanup: () => {
                disposed = true;
                URL.revokeObjectURL(objectUrl);
            },""",
    )

    spinner_img = root / "src" / "base" / "components" / "SpinnerImage.tsx"
    replace_exact(
        spinner_img,
        "import CircularProgress from '@mui/material/CircularProgress';",
        "import { PageLoadProgress, useReaderPageURL } from '@/host/StreamingLoadStatus.tsx';",
    )
    replace_exact(
        spinner_img,
        "{isVisible && !!isLoading && <CircularProgress thickness={5} />}",
        "{isVisible && !!isLoading && <PageLoadProgress src={src} small={small} />}",
    )

    replace_exact(
        spinner_img,
        """    retryKeyPrefix?: string;

    ref?: Ref<HTMLImageElement | HTMLDivElement | null>;""",
        """    retryKeyPrefix?: string;
    overrideSrc?: string;
    onSourceDimensions?: (src: string, width: number, height: number) => void;

    ref?: Ref<HTMLImageElement | HTMLDivElement | null>;""",
    )
    replace_exact(spinner_img, "        src,\n        alt,", "        src: originalSrc,\n        alt,")
    replace_exact(
        spinner_img,
        "        priority,\n        retryKeyPrefix,",
        "        priority,\n        retryKeyPrefix,\n        overrideSrc,\n        onSourceDimensions,",
    )
    replace_exact(
        spinner_img,
        "    const [imageSourceUrl, setImageSourceUrl] = useState<string>();",
        """    const [resolvedImage, setResolvedImage] = useState<{ src: string; url: string }>();
    const imageSourceUrl = resolvedImage?.src === src ? resolvedImage.url : undefined;""",
    )
    replace_exact(
        spinner_img,
        "                setImageSourceUrl(image);",
        "                setResolvedImage({ src, url: image });",
    )
    replace_exact(
        spinner_img,
        "                    src={imageSourceUrl}",
        """                    src={overrideSrc ?? imageSourceUrl}
                    onLoad={(event) => {
                        if (!overrideSrc && imageSourceUrl && event.currentTarget.naturalWidth > 0) {
                            onSourceDimensions?.(
                                src,
                                event.currentTarget.naturalWidth,
                                event.currentTarget.naturalHeight,
                            );
                        }
                    }}""",
    )
    replace_exact(
        spinner_img,
        "    const { t } = useLingui();",
        "    const { t } = useLingui();\n    const src = useReaderPageURL(originalSrc);",
    )
    replace_exact(
        spinner_img,
        """            imageRequest.cleanup();
            imageRequest.abortRequest(new Error('Component was unmounted'));""",
        """            void imageRequest.response.catch(() => {});
            imageRequest.cleanup();
            imageRequest.abortRequest(new DOMException('Component was unmounted', 'AbortError'));""",
    )
    replace_exact(
        spinner_img,
        "                    abortRequest();\n                }",
        "                    abortRequest();\n                    return;\n                }",
    )
    replace_exact(
        spinner_img,
        "                const image = await imageRequest.response;\n",
        "                const image = await imageRequest.response;\n                if (isAborted) return;\n",
    )
    replace_exact(
        spinner_img,
        "            } catch (e) {\n                const wasAborted",
        "            } catch (e) {\n                if (isAborted) return;\n                const wasAborted",
    )

    # 11. Keep reader loading screens & page placeholders consistent with pure black canvas
    reader_screen = root / "src" / "features" / "reader" / "screens" / "Reader.tsx"
    replace_exact(
        reader_screen,
        """            <Box
                sx={{
                    height: '100dvh',
                    width: '100dvw',
                    display: 'grid',
                    placeItems: 'center',
                }}
            >
                <LoadingPlaceholder />
            </Box>""",
        """            <Box
                sx={{
                    height: '100dvh',
                    width: '100dvw',
                    display: 'grid',
                    placeItems: 'center',
                    bgcolor: '#000',
                }}
            >
                <LoadingPlaceholder />
            </Box>""",
    )

    reader_page = root / "src" / "features" / "reader" / "viewer" / "components" / "ReaderPage.tsx"
    replace_exact(
        reader_page,
        "import { useReaderAutoCrop } from '@/features/reader/services/ReaderAutoCropService.ts';",
        """import { useReaderAutoCrop } from '@/features/reader/services/ReaderAutoCropService.ts';
import { useReaderPageURL } from '@/host/StreamingLoadStatus.tsx';""",
    )
    replace_exact(
        reader_page,
        """    const { src } = props;
    const shouldCropBorders = useReaderSettingsStore((state) => state.shouldCropBorders.value);
    const autoCroppedSrc = useReaderAutoCrop(src, Boolean(shouldCropBorders && (shouldLoad || isLoaded)));""",
        """    const { src } = props;
    const resolvedSrc = useReaderPageURL(src);
    const shouldCropBorders = useReaderSettingsStore((state) => state.shouldCropBorders.value);
    const autoCroppedSrc = useReaderAutoCrop(
        resolvedSrc,
        Boolean(shouldCropBorders && (shouldLoad || isLoaded)),
        props.priority,
    );""",
    )
    replace_exact(
        reader_page,
        "            src={autoCroppedSrc ?? src}",
        "            src={autoCroppedSrc ?? resolvedSrc}",
    )
    replace_exact(
        reader_page,
        """            spinnerStyle={{
                backgroundColor: 'background.paper',""",
        """            spinnerStyle={{
                backgroundColor: 'transparent',""",
    )

    # 11b. Make auto-crop abortable, reference-counted, priority-aware, and cache-invalidated on low-bandwidth changes
    auto_crop = root / "src" / "features" / "reader" / "services" / "ReaderAutoCropService.ts"
    replace_exact(
        auto_crop,
        """import { useEffect, useState } from 'react';
import { usePrevious } from '@mantine/hooks';
import { requestManager } from '@/lib/requests/RequestManager.ts';
import { ControlledPromise } from '@/lib/ControlledPromise.ts';
import { defaultPromiseErrorHandler } from '@/lib/DefaultPromiseErrorHandler.ts';""",
        """import { useEffect, useRef, useState, useSyncExternalStore } from 'react';
import { usePrevious } from '@mantine/hooks';
import type { QueuePriority } from '@/lib/Queue.ts';
import { requestManager } from '@/lib/requests/RequestManager.ts';
import { ControlledPromise } from '@/lib/ControlledPromise.ts';
import { defaultPromiseErrorHandler } from '@/lib/DefaultPromiseErrorHandler.ts';
import { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';""",
    )
    replace_exact(
        auto_crop,
        """const cropCache = new Map<string, string>();
const pendingPromises = new Map<string, ControlledPromise<string>>();""",
        """interface PendingCrop {
    controlled: ControlledPromise<string>;
    subscribers: number;
    controller: AbortController;
    aborted: boolean;
    priority?: QueuePriority;
    updatePriority?: (priority: QueuePriority) => void;
}

interface CropSubscription {
    promise: Promise<string>;
    cancel: () => void;
    updatePriority: (priority: QueuePriority) => void;
}

const cropCache = new Map<string, string>();
const pendingCrops = new Map<string, PendingCrop>();
let cropCacheGeneration = 0;
const cropCacheListeners = new Set<() => void>();

const subscribeCropCache = (listener: () => void): (() => void) => {
    cropCacheListeners.add(listener);
    return () => {
        cropCacheListeners.delete(listener);
    };
};

const getCropCacheGeneration = (): number => cropCacheGeneration;""",
    )
    replace_exact(
        auto_crop,
        """const loadImage = async (imageSrc: string): Promise<LoadedImage> => {
    const imageRequest = await requestManager.requestImage(imageSrc);

    let resolvedUrl: string;
    try {
        resolvedUrl = await imageRequest.response;
    } catch (error) {
        imageRequest.cleanup();
        throw error;
    }

    const img = new Image();
    if (!resolvedUrl.startsWith('blob:') && !resolvedUrl.startsWith('data:')) {
        img.crossOrigin = 'anonymous';
    }

    try {
        await new Promise<void>((resolve, reject) => {
            if (img.complete && img.naturalWidth > 0) {
                resolve();
                return;
            }
            img.onload = () => resolve();
            img.onerror = () => reject(new Error('Failed to load image for cropping'));
            img.src = resolvedUrl;
            if (img.complete && img.naturalWidth > 0) {
                resolve();
            }
        });
    } catch (error) {
        imageRequest.cleanup();
        throw error;
    }

    return {
        img,
        cleanup: () => {
            imageRequest.cleanup();
            img.src = '';
        },
    };
};""",
        """const loadImage = async (
    imageSrc: string,
    signal: AbortSignal,
    priority?: QueuePriority,
    onRequestCreated?: (updatePriority: ((nextPriority: QueuePriority) => void) | undefined) => void,
): Promise<LoadedImage> => {
    if (signal.aborted) {
        throw new DOMException('Reader auto crop aborted', 'AbortError');
    }

    const imageRequest = await requestManager.requestImage(imageSrc, { priority });
    onRequestCreated?.(imageRequest.updatePriority);

    const abortImageRequest = () => {
        void imageRequest.response.catch(() => {});
        imageRequest.cleanup();
        imageRequest.abortRequest(new DOMException('Reader auto crop aborted', 'AbortError'));
    };

    if (signal.aborted) {
        abortImageRequest();
        throw new DOMException('Reader auto crop aborted', 'AbortError');
    }

    signal.addEventListener('abort', abortImageRequest, { once: true });

    let resolvedUrl: string;
    try {
        resolvedUrl = await imageRequest.response;
    } catch (error) {
        signal.removeEventListener('abort', abortImageRequest);
        imageRequest.cleanup();
        throw error;
    }

    if (signal.aborted) {
        signal.removeEventListener('abort', abortImageRequest);
        imageRequest.cleanup();
        throw new DOMException('Reader auto crop aborted', 'AbortError');
    }

    const img = new Image();
    if (!resolvedUrl.startsWith('blob:') && !resolvedUrl.startsWith('data:')) {
        img.crossOrigin = 'anonymous';
    }

    try {
        await new Promise<void>((resolve, reject) => {
            const onAbort = () => {
                img.onload = null;
                img.onerror = null;
                img.src = '';
                reject(new DOMException('Reader auto crop aborted', 'AbortError'));
            };
            const finish = (cb: () => void) => {
                signal.removeEventListener('abort', onAbort);
                cb();
            };
            if (signal.aborted) {
                onAbort();
                return;
            }
            signal.addEventListener('abort', onAbort, { once: true });
            if (img.complete && img.naturalWidth > 0) {
                finish(resolve);
                return;
            }
            img.onload = () => finish(resolve);
            img.onerror = () => finish(() => reject(new Error('Failed to load image for cropping')));
            img.src = resolvedUrl;
            if (img.complete && img.naturalWidth > 0) {
                finish(resolve);
            }
        });
    } catch (error) {
        signal.removeEventListener('abort', abortImageRequest);
        imageRequest.cleanup();
        throw error;
    }

    signal.removeEventListener('abort', abortImageRequest);

    return {
        img,
        cleanup: () => {
            imageRequest.cleanup();
            img.src = '';
        },
    };
};""",
    )
    replace_exact(
        auto_crop,
        """export const clearReaderAutoCropCache = (): void => {
    cropCache.forEach((url, src) => {
        const isBlobUrl = url !== src && url.startsWith('blob:');
        if (isBlobUrl) {
            URL.revokeObjectURL(url);
        }
    });
    cropCache.clear();

    pendingPromises.forEach((controlled) => {
        controlled.reject(new Error('Reader auto crop cache cleared'));
    });
    pendingPromises.clear();
};

const cropPageBorders = async (imageSrc: string): Promise<string> => {
    if (cropCache.has(imageSrc)) {
        return cropCache.get(imageSrc)!;
    }

    if (pendingPromises.has(imageSrc)) {
        return pendingPromises.get(imageSrc)!.promise;
    }

    const controlled = new ControlledPromise<string>();
    pendingPromises.set(imageSrc, controlled);

    (async () => {
        let loadedImage: LoadedImage | null = null;
        const isStillActive = () => pendingPromises.get(imageSrc) === controlled;
        const resolveWithFallback = () => {
            if (isStillActive()) {
                setCropCache(imageSrc, imageSrc);
                controlled.resolve(imageSrc);
            }
        };

        try {
            loadedImage = await loadImage(imageSrc);
            const { img } = loadedImage;
            const { naturalWidth: origWidth, naturalHeight: origHeight } = img;

            const MIN_IMAGE_DIMENSION = 50;
            const isImageTooSmall =
                !origWidth || !origHeight || origWidth < MIN_IMAGE_DIMENSION || origHeight < MIN_IMAGE_DIMENSION;
            if (isImageTooSmall) {
                resolveWithFallback();
                return;
            }

            const { width: detectWidth, height: detectHeight } = getDetectionDimensions(origWidth, origHeight);
            const imageData = createDownscaledImageData(img, detectWidth, detectHeight);

            if (!imageData) {
                resolveWithFallback();
                return;
            }

            const bounds = detectCropBounds(imageData, detectWidth, detectHeight);
            if (!bounds) {
                resolveWithFallback();
                return;
            }

            const scaledBounds = scaleBoundsToOriginal(bounds, detectWidth, detectHeight, origWidth, origHeight);
            if (!scaledBounds) {
                resolveWithFallback();
                return;
            }

            const blob = await generateCroppedBlob(img, scaledBounds);
            if (!blob) {
                resolveWithFallback();
                return;
            }

            if (!isStillActive()) {
                return;
            }

            const croppedUrl = URL.createObjectURL(blob);
            setCropCache(imageSrc, croppedUrl);
            controlled.resolve(croppedUrl);
        } catch {
            resolveWithFallback();
        } finally {
            loadedImage?.cleanup();
            if (isStillActive()) {
                pendingPromises.delete(imageSrc);
            }
        }
    })().catch(defaultPromiseErrorHandler('ReaderAutoCropService::cropPageBorders'));

    return controlled.promise;
};

export const useReaderAutoCrop = (src: string | undefined, enabled: boolean): string | undefined => {
    const prevSrc = usePrevious(src);
    const cachedUrl = src && enabled ? cropCache.get(src) : undefined;
    const [croppedSrc, setCroppedSrc] = useState<string | undefined>(cachedUrl);

    useEffect(() => {
        if (!src || !enabled) {
            setCroppedSrc(undefined);
            return;
        }

        const cached = cropCache.get(src);
        if (cached) {
            setCroppedSrc(cached);
            return;
        }

        let isSubscribed = true;
        cropPageBorders(src)
            .then((croppedUrl) => {
                if (isSubscribed) {
                    setCroppedSrc(croppedUrl);
                }
            })
            .catch(() => {
                // Ignore cancellations or failures
            });

        return () => {
            isSubscribed = false;
        };
    }, [src, enabled]);

    if (!src || !enabled) {
        return src;
    }

    const isCurrentCrop = prevSrc === undefined || prevSrc === src;
    return (isCurrentCrop ? croppedSrc : cachedUrl) ?? src;
};""",
        """export const clearReaderAutoCropCache = (): void => {
    cropCache.forEach((url, src) => {
        const isBlobUrl = url !== src && url.startsWith('blob:');
        if (isBlobUrl) {
            URL.revokeObjectURL(url);
        }
    });
    cropCache.clear();

    pendingCrops.forEach((pending) => {
        pending.aborted = true;
        pending.controller.abort();
        pending.controlled.reject(new DOMException('Reader auto crop cache cleared', 'AbortError'));
    });
    pendingCrops.clear();

    cropCacheGeneration += 1;
    cropCacheListeners.forEach((listener) => listener());
};

KomgaHostBridge.subscribeLowBandwidthInvalidation(() => {
    clearReaderAutoCropCache();
});

const subscribeCropPageBorders = (imageSrc: string, priority?: QueuePriority): CropSubscription => {
    if (cropCache.has(imageSrc)) {
        return {
            promise: Promise.resolve(cropCache.get(imageSrc)!),
            cancel: () => {},
            updatePriority: () => {},
        };
    }

    let pending = pendingCrops.get(imageSrc);
    if (pending && !pending.aborted) {
        pending.subscribers += 1;
        if (priority !== undefined && (pending.priority === undefined || priority > pending.priority)) {
            pending.priority = priority;
            pending.updatePriority?.(priority);
        }
    } else {
        const controlled = new ControlledPromise<string>();
        controlled.promise.catch(() => {});
        const controller = new AbortController();
        const created: PendingCrop = {
            controlled,
            subscribers: 1,
            controller,
            aborted: false,
            priority,
        };
        pendingCrops.set(imageSrc, created);
        pending = created;

        (async () => {
            let loadedImage: LoadedImage | null = null;
            const isStillActive = () =>
                pendingCrops.get(imageSrc) === created && !created.aborted && !controller.signal.aborted;
            const resolveWithFallback = () => {
                if (isStillActive()) {
                    setCropCache(imageSrc, imageSrc);
                    controlled.resolve(imageSrc);
                }
            };

            try {
                loadedImage = await loadImage(
                    imageSrc,
                    controller.signal,
                    created.priority,
                    (updatePriority) => {
                        created.updatePriority = updatePriority;
                        if (created.priority !== undefined) {
                            updatePriority?.(created.priority);
                        }
                    },
                );
                if (!isStillActive()) {
                    return;
                }
                const { img } = loadedImage;
                const { naturalWidth: origWidth, naturalHeight: origHeight } = img;

                const MIN_IMAGE_DIMENSION = 50;
                const isImageTooSmall =
                    !origWidth || !origHeight || origWidth < MIN_IMAGE_DIMENSION || origHeight < MIN_IMAGE_DIMENSION;
                if (isImageTooSmall) {
                    resolveWithFallback();
                    return;
                }

                const { width: detectWidth, height: detectHeight } = getDetectionDimensions(origWidth, origHeight);
                const imageData = createDownscaledImageData(img, detectWidth, detectHeight);

                if (!imageData) {
                    resolveWithFallback();
                    return;
                }

                const bounds = detectCropBounds(imageData, detectWidth, detectHeight);
                if (!bounds) {
                    resolveWithFallback();
                    return;
                }

                const scaledBounds = scaleBoundsToOriginal(bounds, detectWidth, detectHeight, origWidth, origHeight);
                if (!scaledBounds) {
                    resolveWithFallback();
                    return;
                }

                const blob = await generateCroppedBlob(img, scaledBounds);
                if (!blob) {
                    resolveWithFallback();
                    return;
                }

                if (!isStillActive()) {
                    return;
                }

                const croppedUrl = URL.createObjectURL(blob);
                setCropCache(imageSrc, croppedUrl);
                controlled.resolve(croppedUrl);
            } catch (error) {
                if (!isStillActive()) {
                    controlled.reject(error);
                } else {
                    resolveWithFallback();
                }
            } finally {
                loadedImage?.cleanup();
                if (pendingCrops.get(imageSrc) === created) {
                    pendingCrops.delete(imageSrc);
                }
            }
        })().catch(defaultPromiseErrorHandler('ReaderAutoCropService::cropPageBorders'));
    }

    const target = pending;
    let cancelled = false;
    return {
        promise: target.controlled.promise,
        cancel: () => {
            if (cancelled) return;
            cancelled = true;
            target.subscribers = Math.max(0, target.subscribers - 1);
            if (target.subscribers === 0 && pendingCrops.get(imageSrc) === target && !target.aborted) {
                target.aborted = true;
                pendingCrops.delete(imageSrc);
                target.controller.abort();
                target.controlled.reject(new DOMException('Reader auto crop cancelled', 'AbortError'));
            }
        },
        updatePriority: (nextPriority: QueuePriority) => {
            if (cancelled || target.aborted) return;
            target.priority = nextPriority;
            target.updatePriority?.(nextPriority);
        },
    };
};

export const useReaderAutoCrop = (
    src: string | undefined,
    enabled: boolean,
    priority?: QueuePriority,
): string | undefined => {
    const generation = useSyncExternalStore(subscribeCropCache, getCropCacheGeneration);
    const prevSrc = usePrevious(src);
    const cachedUrl = src && enabled ? cropCache.get(src) : undefined;
    const [cropState, setCropState] = useState<{ src: string; url: string; generation: number } | undefined>(() =>
        src && cachedUrl ? { src, url: cachedUrl, generation } : undefined,
    );
    const activeSubRef = useRef<CropSubscription | null>(null);
    const latestPriorityRef = useRef(priority);
    latestPriorityRef.current = priority;

    useEffect(() => {
        if (!src || !enabled) {
            setCropState(undefined);
            return () => {};
        }

        const cached = cropCache.get(src);
        if (cached) {
            setCropState({ src, url: cached, generation });
            return () => {};
        }

        let isSubscribed = true;
        const subscription = subscribeCropPageBorders(src, latestPriorityRef.current);
        activeSubRef.current = subscription;
        subscription.promise
            .then((croppedUrl) => {
                if (activeSubRef.current === subscription) {
                    activeSubRef.current = null;
                }
                if (isSubscribed) {
                    setCropState({ src, url: croppedUrl, generation });
                }
            })
            .catch(() => {
                if (activeSubRef.current === subscription) {
                    activeSubRef.current = null;
                }
                // Ignore cancellations or failures
            });

        return () => {
            isSubscribed = false;
            if (activeSubRef.current === subscription) {
                activeSubRef.current = null;
            }
            subscription.cancel();
        };
    }, [src, enabled, generation]);

    useEffect(() => {
        if (priority !== undefined) {
            activeSubRef.current?.updatePriority(priority);
        }
    }, [priority]);

    if (!src || !enabled) {
        return src;
    }

    const isCurrentCrop =
        cropState !== undefined &&
        cropState.src === src &&
        cropState.generation === generation &&
        (prevSrc === undefined || prevSrc === src);
    return (isCurrentCrop ? cropState.url : cachedUrl) ?? src;
};""",
    )

    # 12. Reprioritize queued images when the visible page changes.
    queue_ts = root / "src" / "lib" / "Queue.ts"
    replace_exact(
        queue_ts,
        """    isProcessing(key: string): boolean {
        return !this.pendingKeyToFnMap.has(key);
    }""",
        """    isProcessing(key: string): boolean {
        return !this.pendingKeyToFnMap.has(key);
    }

    updatePriority(key: Key, priority: QueuePriority): void {
        if (this.pendingKeyToPriorityMap.has(key)) {
            this.pendingKeyToPriorityMap.set(key, priority);
        }
    }""",
    )

    source_queue_ts = root / "src" / "lib" / "SourceAwareQueue.ts"
    replace_exact(
        source_queue_ts,
        """    isProcessing(sourceId: string | null, key: string): boolean {
        const queue = this.getQueueFor(sourceId);

        return queue.isProcessing(key);
    }""",
        """    isProcessing(sourceId: string | null, key: string): boolean {
        const queue = this.getQueueFor(sourceId);

        return queue.isProcessing(key);
    }

    updatePriority(sourceId: string | null, key: string, priority: QueuePriority): void {
        this.getQueueFor(sourceId).updatePriority(key, priority);
    }""",
    )

    replace_exact(
        request_manager,
        "export type ImageRequest = { response: Promise<string>; cleanup: () => void; fromCache: boolean } & AbortableRequest;",
        """export type ImageRequest = {
    response: Promise<string>;
    cleanup: () => void;
    fromCache: boolean;
    updatePriority?: (priority: QueuePriority) => void;
} & AbortableRequest;""",
    )
    replace_exact(
        request_manager,
        """            cleanup: () => {},
            fromCache: !!fromCache,
        };""",
        """            cleanup: () => {},
            fromCache: !!fromCache,
            updatePriority: (nextPriority: QueuePriority) =>
                this.imageQueue.updatePriority(this.getSourceIdFromUrl(url), key, nextPriority),
        };""",
    )
    replace_exact(
        request_manager,
        """                URL.revokeObjectURL(objectUrl);
            },
            fromCache: !!fromCache,
        };""",
        """                URL.revokeObjectURL(objectUrl);
            },
            fromCache: !!fromCache,
            updatePriority: (nextPriority: QueuePriority) =>
                this.imageQueue.updatePriority(this.getSourceIdFromUrl(url), key, nextPriority),
        };""",
    )

    replace_exact(
        spinner_img,
        "    const loadingIndicatorRef = useRef<HTMLDivElement | null>(null);",
        """    const loadingIndicatorRef = useRef<HTMLDivElement | null>(null);
    const activeImageRequestRef = useRef<ImageRequest | null>(null);
    const latestPriorityRef = useRef(priority);
    latestPriorityRef.current = priority;""",
    )
    replace_exact(
        spinner_img,
        """                imageRequest = await requestManager.requestImage(src, {
                    priority,""",
        """                imageRequest = await requestManager.requestImage(src, {
                    priority: latestPriorityRef.current,""",
    )
    replace_exact(
        spinner_img,
        """                if (!imageRequest.fromCache) {
                    updateImageState(true);
                }

                const image = await imageRequest.response;
                if (isAborted) return;""",
        """                activeImageRequestRef.current = imageRequest;
                if (latestPriorityRef.current !== undefined) {
                    imageRequest.updatePriority?.(latestPriorityRef.current);
                }
                if (!imageRequest.fromCache) {
                    updateImageState(true);
                }

                const image = await imageRequest.response;
                if (activeImageRequestRef.current === imageRequest) {
                    activeImageRequestRef.current = null;
                }
                if (isAborted) return;""",
    )
    replace_exact(
        spinner_img,
        """            } catch (e) {
                if (isAborted) return;""",
        """            } catch (e) {
                if (activeImageRequestRef.current === imageRequest) {
                    activeImageRequestRef.current = null;
                }
                if (isAborted) return;""",
    )
    replace_exact(
        spinner_img,
        """        return () => {
            abortRequest();
        };
    }, [src, imgLoadRetryKey, retryKeyPrefix, showMissingImageIcon, shouldLoad]);""",
        """        return () => {
            if (activeImageRequestRef.current === imageRequest) {
                activeImageRequestRef.current = null;
            }
            abortRequest();
        };
    }, [src, imgLoadRetryKey, retryKeyPrefix, showMissingImageIcon, shouldLoad]);

    useEffect(() => {
        if (priority !== undefined) {
            activeImageRequestRef.current?.updatePriority?.(priority);
        }
    }, [priority]);""",
    )
    # 13. Manga anti-moire / advanced image filters (host modules copied in step 1)
    # 13a. Reader setting types: move "customFilter" from global to per-series scope and add "mangaFilter".
    reader_types = root / "src" / "features" / "reader" / "Reader.types.ts"
    replace_exact(
        reader_types,
        "import type { NavbarContextType } from '@/features/navigation-bar/NavigationBar.types.ts';",
        """import type { NavbarContextType } from '@/features/navigation-bar/NavigationBar.types.ts';
import type { ReaderMangaFilter } from '@/host/ReaderFilterTypes.ts';""",
    )
    replace_exact(
        reader_types,
        """    sepia: boolean;
    grayscale: boolean;
    invert: boolean;
}""",
        """    sepia: boolean;
    grayscale: boolean;
    invert: boolean;
    mangaFilter: ReaderMangaFilter;
}""",
    )
    replace_exact(reader_types, "    customFilter: ReaderCustomFilter;\n", "")
    replace_exact(
        reader_types,
        """    shouldCropBorders: boolean;
}""",
        """    shouldCropBorders: boolean;
    customFilter: ReaderCustomFilter;
}""",
    )

    # 13b. Defaults: custom filter is no longer a global-only setting.
    reader_consts = root / "src/features/reader/settings/ReaderSettings.constants.tsx"
    replace_exact(
        reader_consts,
        "import { ScrollDirection } from '@/base/Base.types';",
        """import { ScrollDirection } from '@/base/Base.types';
import { DEFAULT_MANGA_FILTER } from '@/host/ReaderFilterTypes.ts';""",
    )
    replace_exact(reader_consts, "    customFilter: undefined,\n", "")
    replace_exact(
        reader_consts,
        """        sepia: false,
        grayscale: false,
        invert: false,
    },
    pageGap: PAGE_GAP.default,""",
        """        sepia: false,
        grayscale: false,
        invert: false,
        mangaFilter: DEFAULT_MANGA_FILTER,
    },
    pageGap: PAGE_GAP.default,""",
    )

    # 13c. Metadata conversion and constraints for mangaFilter + legacy records.
    metadata_consts = root / "src/features/metadata/Metadata.constants.ts"
    replace_exact(
        metadata_consts,
        "import { DEFAULT_CATEGORY_METADATA } from '@/features/category/services/CategoryMetadata.ts';",
        """import { DEFAULT_CATEGORY_METADATA } from '@/features/category/services/CategoryMetadata.ts';
import { sanitizeMangaFilter } from '@/host/ReaderFilterTypes.ts';""",
    )
    replace_exact(
        metadata_consts,
        "        convert: convertToObject<ReaderCustomFilter>,",
        """        convert: (value: string, defaultValue: ReaderCustomFilter): ReaderCustomFilter => {
            const merged = convertToObject<ReaderCustomFilter>(value, defaultValue);
            return {
                ...merged,
                mangaFilter: sanitizeMangaFilter(merged.mangaFilter),
            };
        },""",
    )
    replace_exact(
        metadata_consts,
        """                    alpha: coerceIn(value.rgba.value.alpha, CUSTOM_FILTER.rgba.alpha.min, CUSTOM_FILTER.rgba.alpha.max),
                },
            },
        }),""",
        """                    alpha: coerceIn(value.rgba.value.alpha, CUSTOM_FILTER.rgba.alpha.min, CUSTOM_FILTER.rgba.alpha.max),
                },
            },
            mangaFilter: sanitizeMangaFilter(value.mangaFilter),
        }),""",
    )

    # 13d. Unwrap the per-series `{value,isDefault}` customFilter wrapper.
    reader_screen = root / "src" / "features" / "reader" / "screens" / "Reader.tsx"
    replace_exact(
        reader_screen,
        """        invertColors: state.customFilter.invert,
        applySepia: state.customFilter.sepia,
        applyGrayscale: state.customFilter.grayscale,""",
        """        invertColors: state.customFilter.value.invert,
        applySepia: state.customFilter.value.sepia,
        applyGrayscale: state.customFilter.value.grayscale,""",
    )
    replace_exact(
        root / "src/features/reader/filters/ReaderRGBAFilter.tsx",
        "    } = useReaderSettingsStore((state) => state.customFilter.rgba);",
        "    } = useReaderSettingsStore((state) => state.customFilter.value.rgba);",
    )
    replace_exact(
        root / "src/features/reader/viewer/ReaderViewer.tsx",
        "        customFilter: state.customFilter,",
        "        customFilter: state.customFilter.value,",
    )

    # 13e. Auto crop service exposes whether a crop is still in flight so filters wait for the cropped pixels.
    auto_crop = root / "src" / "features" / "reader" / "services" / "ReaderAutoCropService.ts"
    replace_exact(
        auto_crop,
        """export const useReaderAutoCrop = (
    src: string | undefined,
    enabled: boolean,
    priority?: QueuePriority,
): string | undefined => {""",
        """export const useReaderAutoCropState = (
    src: string | undefined,
    enabled: boolean,
    priority?: QueuePriority,
): { src: string | undefined; pending: boolean } => {""",
    )
    replace_exact(
        auto_crop,
        """    if (!src || !enabled) {
        return src;
    }

    const isCurrentCrop =
        cropState !== undefined &&
        cropState.src === src &&
        cropState.generation === generation &&
        (prevSrc === undefined || prevSrc === src);
    return (isCurrentCrop ? cropState.url : cachedUrl) ?? src;
};""",
        """    if (!src || !enabled) {
        return { src, pending: false };
    }

    const isCurrentCrop =
        cropState !== undefined &&
        cropState.src === src &&
        cropState.generation === generation &&
        (prevSrc === undefined || prevSrc === src);
    const resolvedCropSrc = (isCurrentCrop ? cropState.url : cachedUrl) ?? src;
    return { src: resolvedCropSrc, pending: !cachedUrl && !isCurrentCrop };
};

export const useReaderAutoCrop = (
    src: string | undefined,
    enabled: boolean,
    priority?: QueuePriority,
): string | undefined => useReaderAutoCropState(src, enabled, priority).src;""",
    )

    # 13f. ReaderPage: measure the original page, bake advanced filters, and keep CSS filters for the fast path.
    reader_page = root / "src" / "features" / "reader" / "viewer" / "components" / "ReaderPage.tsx"
    replace_exact(reader_page, "import { memo, useCallback } from 'react';", "import { memo, useCallback, useEffect, useMemo, useRef, useState } from 'react';")
    replace_exact(
        reader_page,
        """import { useReaderAutoCrop } from '@/features/reader/services/ReaderAutoCropService.ts';
import { useReaderPageURL } from '@/host/StreamingLoadStatus.tsx';""",
        """import { useReaderAutoCropState } from '@/features/reader/services/ReaderAutoCropService.ts';
import { useReaderPageURL } from '@/host/StreamingLoadStatus.tsx';
import { computeTargetFilterSize, measureSafeAreaInsets, useReaderFilterViewport, useReaderImageFilter } from '@/host/ReaderImageFilterService.ts';
import { hasActiveAdvancedFilter, sanitizeMangaFilter, shouldBypassBakedFilterForPinchZoom } from '@/host/ReaderFilterTypes.ts';""",
    )
    replace_exact(
        reader_page,
        """                case 'rgba':
                    return '';""",
        """                case 'rgba':
                case 'mangaFilter':
                    return '';""",
    )
    replace_exact(
        reader_page,
        """    const { src } = props;
    const resolvedSrc = useReaderPageURL(src);
    const shouldCropBorders = useReaderSettingsStore((state) => state.shouldCropBorders.value);
    const autoCroppedSrc = useReaderAutoCrop(
        resolvedSrc,
        Boolean(shouldCropBorders && (shouldLoad || isLoaded)),
        props.priority,
    );""",
        """    const { src } = props;
    const resolvedSrc = useReaderPageURL(src);
    const shouldCropBorders = useReaderSettingsStore((state) => state.shouldCropBorders.value);
    const bubbleEnabled = useReaderSettingsStore((state) => Boolean(state.bubbleMagnifier?.value?.enabled));
    const { src: autoCroppedSrc, pending: autoCropPending } = useReaderAutoCropState(
        resolvedSrc,
        Boolean(shouldCropBorders && (shouldLoad || isLoaded)),
        props.priority,
    );
    const baseSrc = autoCroppedSrc ?? resolvedSrc;
    const mangaFilter = sanitizeMangaFilter(customFilter.mangaFilter);
    const advancedFilterEnabled = hasActiveAdvancedFilter(mangaFilter);
    const [sourceSize, setSourceSize] = useState<{ src: string; width: number; height: number }>();
    const imgElementRef = useRef<HTMLImageElement | null>(null);""",
    )
    replace_exact(
        reader_page,
        """    const isTabletWidth = MediaQuery.useIsTabletWidth();
    const scrollbar = useReaderScrollbarStore((state) => state);""",
        """    const isTabletWidth = MediaQuery.useIsTabletWidth();
    const scrollbar = useReaderScrollbarStore((state) => state);
    const viewport = useReaderFilterViewport();
    const safeAreaOffsets = useMemo(
        () => measureSafeAreaInsets(safeAreaInset),
        [
            safeAreaInset.top,
            safeAreaInset.right,
            safeAreaInset.bottom,
            safeAreaInset.left,
            viewport.width,
            viewport.height,
        ],
    );
    const horizontalOffset = (scrollbar?.ySize ?? 0) + safeAreaOffsets.horizontal;
    const verticalOffset = (scrollbar?.xSize ?? 0) + safeAreaOffsets.vertical;""",
    )
    replace_exact(
        reader_page,
        "    const updateRef = useCallback((element: HTMLElement | null) => setRef?.(pagesIndex, element), [pagesIndex, setRef]);",
        """    const updateRef = useCallback(
        (element: HTMLElement | null) => setRef?.(pagesIndex, element),
        [pagesIndex, setRef],
    );
    const composedImgRef = useCallback(
        (element: HTMLElement | null) => {
            imgElementRef.current = element instanceof HTMLImageElement ? element : null;
            updateRef(element);
        },
        [updateRef],
    );

    const handleSourceDimensions = useCallback((loadedSrc: string, width: number, height: number) => {
        setSourceSize((prev) =>
            prev?.src === loadedSrc && prev.width === width && prev.height === height
                ? prev
                : { src: loadedSrc, width, height },
        );
    }, []);

    const measuredSource = sourceSize?.src === baseSrc ? sourceSize : undefined;
    const target = measuredSource
        ? computeTargetFilterSize(
              measuredSource.width,
              measuredSource.height,
              pageScaleMode,
              readingMode,
              doublePage,
              readerWidth,
              shouldStretchPage,
              readerNavBarWidth,
              0,
              { width: viewport.width, height: viewport.height },
              viewport.devicePixelRatio,
              {
                  antiMoireEnabled: mangaFilter.antiMoire.enabled,
                  dotKeep: mangaFilter.antiMoire.dotKeep,
                  horizontalOffset,
                  verticalOffset,
              },
          )
        : undefined;
    const filterResult = useReaderImageFilter({
        src: baseSrc,
        customFilter,
        targetWidth: target?.width ?? 1,
        targetHeight: target?.height ?? 1,
        enabled: Boolean(target),
        priority: (props.priority ?? 0) + (display || isPrimaryPage ? 100 : 0),
        autoCropPending,
    });
    const advancedActive = Boolean(target && filterResult.advancedActive);
    const pinchZoomBypass = shouldBypassBakedFilterForPinchZoom(
        viewport.pinchZoomed,
        mangaFilter,
        measuredSource?.width,
        target?.width,
    );
    const overrideSrc = advancedActive && !pinchZoomBypass ? filterResult.bakedSrc : undefined;

    useEffect(() => {
        const image = imgElementRef.current;
        if (!advancedFilterEnabled || !isLoaded || !image || overrideSrc) {
            return;
        }
        if (sourceSize?.src === baseSrc || !image.complete || !image.currentSrc) {
            return;
        }
        const { naturalWidth: width, naturalHeight: height } = image;
        if (width > 0 && height > 0) {
            setSourceSize({ src: baseSrc, width, height });
        }
    }, [advancedFilterEnabled, baseSrc, isLoaded, overrideSrc, sourceSize]);

    const pixelated =
        Boolean(overrideSrc) &&
        mangaFilter.antiMoire.dotKeep &&
        Math.abs((target?.width ?? 0) - (measuredSource?.width ?? 0)) <= 8 &&
        Math.abs((target?.height ?? 0) - (measuredSource?.height ?? 0)) <= 8;""",
    )
    replace_exact(
        reader_page,
        "            src={autoCroppedSrc ?? resolvedSrc}",
        "            src={baseSrc}\n            overrideSrc={overrideSrc}\n            onSourceDimensions={handleSourceDimensions}",
    )
    replace_exact(reader_page, "            ref={updateRef}", "            ref={composedImgRef}")
    replace_exact(
        reader_page,
        "                filter: getCustomFilterString(customFilter),",
        """                filter: overrideSrc ? '' : getCustomFilterString(customFilter),
                imageRendering: pixelated ? 'pixelated' : undefined,""",
    )

    # 13g. Filter settings pane: advanced controls plus the existing basic CSS controls, scoped per series.
    filter_settings = root / "src/features/reader/filters/settings/ReaderFilterSettings.tsx"
    filter_settings.write_text(
        """/*
 * Copyright (C) Contributors to the Suwayomi project
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

import Divider from '@mui/material/Divider';
import Stack from '@mui/material/Stack';
import { ReaderSettingBrightness } from '@/features/reader/filters/settings/components/ReaderSettingBrightness.tsx';
import { ReaderSettingContrast } from '@/features/reader/filters/settings/components/ReaderSettingContrast.tsx';
import { ReaderSettingSaturate } from '@/features/reader/filters/settings/components/ReaderSettingSaturate.tsx';
import { ReaderSettingHue } from '@/features/reader/filters/settings/components/ReaderSettingHue.tsx';
import { ReaderSettingRGBA } from '@/features/reader/filters/settings/components/ReaderSettingRGBA.tsx';
import { ReaderSettingSepia } from '@/features/reader/filters/settings/components/ReaderSettingSepia.tsx';
import { ReaderSettingGrayscale } from '@/features/reader/filters/settings/components/ReaderSettingGrayscale.tsx';
import { ReaderSettingInvert } from '@/features/reader/filters/settings/components/ReaderSettingInvert.tsx';
import type { ReaderSettingsTypeProps } from '@/features/reader/Reader.types.ts';
import { DEFAULT_READER_SETTINGS } from '@/features/reader/settings/ReaderSettings.constants.tsx';
import { MangaFilterSettings } from '@/host/MangaFilterSettings.tsx';
import { ResetButton } from '@/base/components/buttons/ResetButton.tsx';

export const ReaderFilterSettings = ({
    settings: { customFilter: customFilterSetting },
    updateSetting,
    onDefault,
    setTransparent,
    isDefaultable,
}: ReaderSettingsTypeProps) => {
    const customFilter = customFilterSetting.value;
    const update = (value: any, commit?: boolean) => {
        updateSetting('customFilter', value, commit);
        setTransparent?.(commit === undefined ? false : !commit);
    };
    const isGlobalDefault = !isDefaultable;
    const reset = isGlobalDefault
        ? () => updateSetting('customFilter', DEFAULT_READER_SETTINGS.customFilter, true, true)
        : () => onDefault?.('customFilter');

    return (
        <Stack sx={{ gap: 2 }}>
            <MangaFilterSettings
                customFilter={customFilter}
                update={update}
                isGlobalDefault={isGlobalDefault}
                isDefault={customFilterSetting.isDefault}
                onFollowGlobal={onDefault ? () => onDefault('customFilter') : undefined}
                onMakeGlobal={() => updateSetting('customFilter', customFilter, true, true)}
            />
            <Divider />
            <ReaderSettingBrightness
                brightness={customFilter.brightness}
                updateSetting={(key, value, commit) =>
                    update(
                        {
                            ...customFilter,
                            [key]: value,
                        },
                        commit,
                    )
                }
            />
            <ReaderSettingContrast
                contrast={customFilter.contrast}
                updateSetting={(key, value, commit) =>
                    update(
                        {
                            ...customFilter,
                            [key]: value,
                        },
                        commit,
                    )
                }
            />
            <ReaderSettingSaturate
                saturate={customFilter.saturate}
                updateSetting={(key, value, commit) =>
                    update(
                        {
                            ...customFilter,
                            [key]: value,
                        },
                        commit,
                    )
                }
            />
            <ReaderSettingHue
                hue={customFilter.hue}
                updateSetting={(key, value, commit) =>
                    update(
                        {
                            ...customFilter,
                            [key]: value,
                        },
                        commit,
                    )
                }
            />
            <ReaderSettingRGBA
                rgba={customFilter.rgba}
                updateSetting={(key, value, commit) =>
                    update(
                        {
                            ...customFilter,
                            [key]: value,
                        },
                        commit,
                    )
                }
            />
            <ReaderSettingSepia
                sepia={customFilter.sepia}
                updateSetting={(value) =>
                    update({
                        ...customFilter,
                        sepia: value,
                    })
                }
            />
            <ReaderSettingGrayscale
                grayscale={customFilter.grayscale}
                updateSetting={(value) =>
                    update({
                        ...customFilter,
                        grayscale: value,
                    })
                }
            />
            <ReaderSettingInvert
                invert={customFilter.invert}
                updateSetting={(value) =>
                    update({
                        ...customFilter,
                        invert: value,
                    })
                }
            />
            <Stack sx={{ alignItems: 'end' }}>
                <ResetButton onClick={reset} variant="outlined" />
            </Stack>
        </Stack>
    );
};
""",
        encoding="utf-8",
    )

    # 13h. The filter tab is defaultable per series, including on the global defaults screen.
    replace_exact(
        root / "src/features/reader/settings/components/ReaderSettingsTabs.tsx",
        """                                    <ReaderFilterSettings
                                        settings={settings}
                                        updateSetting={(...args) => updateSetting(...args)}
                                        isDefaultable""",
        """                                    <ReaderFilterSettings
                                        settings={settings}
                                        updateSetting={(...args) => updateSetting(...args)}
                                        // @ts-expect-error - TS2322: Type boolean is not assignable to type true
                                        isDefaultable={!areDefaultSettings}""",
    )

    # 13i. Allow the overlay to open the settings dialog on a specific tab (quick filter entry point).
    replace_exact(
        root / "src/features/reader/overlay/ReaderOverlay.types.ts",
        "    openSettings: () => void;",
        "    openSettings: (tab?: number) => void;",
    )
    reader_overlay_screen = root / "src/features/reader/overlay/ReaderOverlay.tsx"
    replace_exact(
        reader_overlay_screen,
        "import { useReaderOverlayStore } from '@/features/reader/stores/ReaderStore.ts';",
        """import { useReaderOverlayStore } from '@/features/reader/stores/ReaderStore.ts';
import { ReaderSettingTab } from '@/features/reader/settings/ReaderSettings.constants.tsx';""",
    )
    replace_exact(
        reader_overlay_screen,
        "    const [areSettingsOpen, setAreSettingsOpen] = useState(false);",
        """    const [areSettingsOpen, setAreSettingsOpen] = useState(false);
    const [settingsInitialTab, setSettingsInitialTab] = useState<number>(ReaderSettingTab.LAYOUT);

    const openSettings = useCallback((tab?: number) => {
        setSettingsInitialTab(tab ?? ReaderSettingTab.LAYOUT);
        setAreSettingsOpen(true);
    }, []);""",
    )
    replace_exact(reader_overlay_screen, "<ReaderNavBarDesktop isVisible={isVisible} openSettings={() => setAreSettingsOpen(true)} />", "<ReaderNavBarDesktop isVisible={isVisible} openSettings={openSettings} />")
    replace_exact(
        reader_overlay_screen,
        """                    <ReaderBottomBarMobile
                        openSettings={() => setAreSettingsOpen(true)}
                        isVisible={isVisible}
                        topOffset={mobileHeaderHeight}
                    />""",
        """                    <ReaderBottomBarMobile
                        openSettings={openSettings}
                        isVisible={isVisible}
                        topOffset={mobileHeaderHeight}
                    />""",
    )
    replace_exact(
        reader_overlay_screen,
        "            <ReaderSettings isOpen={areSettingsOpen} close={() => setAreSettingsOpen(false)} />",
        "            <ReaderSettings isOpen={areSettingsOpen} close={() => setAreSettingsOpen(false)} initialTab={settingsInitialTab} />",
    )

    reader_settings_dialog = root / "src/features/reader/settings/screens/ReaderSettings.tsx"
    replace_exact(reader_settings_dialog, "import { useState } from 'react';", "import { useEffect, useState } from 'react';")
    replace_exact(
        reader_settings_dialog,
        "export const ReaderSettings = ({ isOpen, close }: { isOpen: boolean; close: () => void }) => {",
        """export const ReaderSettings = ({
    isOpen,
    close,
    initialTab,
}: {
    isOpen: boolean;
    close: () => void;
    initialTab?: number;
}) => {""",
    )
    replace_exact(
        reader_settings_dialog,
        "    const [activeTab, setActiveTab] = useState(0);",
        """    const [activeTab, setActiveTab] = useState(initialTab ?? 0);
    useEffect(() => {
        if (isOpen) {
            setActiveTab(initialTab ?? 0);
        }
    }, [isOpen, initialTab]);""",
    )

    mobile_bottom_bar = root / "src/features/reader/overlay/navigation/mobile/ReaderBottomBarMobile.tsx"
    replace_exact(
        mobile_bottom_bar,
        """                            <CustomTooltip title={t`Settings`}>
                                <IconButton onClick={openSettings} color="inherit">""",
        """                            <CustomTooltip title={t`Settings`}>
                                <IconButton onClick={() => openSettings()} color="inherit">""",
    )
    replace_exact(
        mobile_bottom_bar,
        "                        <ReaderBottomBarMobileQuickSettings />",
        "                        <ReaderBottomBarMobileQuickSettings openSettings={openSettings} />",
    )

    desktop_quick = root / "src/features/reader/overlay/navigation/desktop/quick-settings/ReaderNavBarDesktopQuickSettings.tsx"
    replace_exact(
        desktop_quick,
        "import { useReaderSettingsStore } from '@/features/reader/stores/ReaderStore.ts';",
        """import { useReaderSettingsStore } from '@/features/reader/stores/ReaderStore.ts';
import { ReaderSettingTab } from '@/features/reader/settings/ReaderSettings.constants.tsx';
import { ReaderFilterQuickControl } from '@/host/ReaderFilterQuickControl.tsx';""",
    )
    replace_exact(
        desktop_quick,
        "    const { readingMode, shouldOffsetDoubleSpreads, pageScaleMode, shouldStretchPage, readingDirection, autoScroll } =\n        useReaderSettingsStore(",
        "    const { readingMode, shouldOffsetDoubleSpreads, pageScaleMode, shouldStretchPage, readingDirection, autoScroll, customFilter } =\n        useReaderSettingsStore(",
    )
    replace_exact(
        desktop_quick,
        "            'autoScroll',\n        );",
        "            'autoScroll',\n            'customFilter',\n        );",
    )
    replace_exact(
        desktop_quick,
        """            <ReaderNavBarDesktopAutoScroll
                autoScroll={autoScroll}
                setAutoScroll={(...args) => ReaderService.updateSetting('autoScroll', ...args)}
            />""",
        """            <ReaderNavBarDesktopAutoScroll
                autoScroll={autoScroll}
                setAutoScroll={(...args) => ReaderService.updateSetting('autoScroll', ...args)}
            />
            <ReaderFilterQuickControl
                customFilter={customFilter.value}
                update={(value, commit) => ReaderService.updateSetting('customFilter', value, commit)}
                openFilters={() => openSettings(ReaderSettingTab.FILTER)}
            />""",
    )

    mobile_quick = root / "src/features/reader/overlay/navigation/mobile/quick-settings/ReaderBottomBarMobileQuickSettings.tsx"
    replace_exact(
        mobile_quick,
        "import { DefaultSettingFootnote } from '@/features/reader/settings/components/DefaultSettingFootnote.tsx';",
        """import { DefaultSettingFootnote } from '@/features/reader/settings/components/DefaultSettingFootnote.tsx';
import type { ReaderBottomBarMobileProps } from '@/features/reader/overlay/ReaderOverlay.types.ts';
import { ReaderSettingTab } from '@/features/reader/settings/ReaderSettings.constants.tsx';
import { ReaderFilterQuickControl } from '@/host/ReaderFilterQuickControl.tsx';""",
    )
    replace_exact(
        mobile_quick,
        "const BaseReaderBottomBarMobileQuickSettings = () => {",
        "const BaseReaderBottomBarMobileQuickSettings = ({ openSettings }: Pick<ReaderBottomBarMobileProps, 'openSettings'>) => {",
    )
    replace_exact(
        mobile_quick,
        "    const { readingMode, readingDirection, autoScroll } = useReaderSettingsStore(\n        'readingMode',\n        'readingDirection',\n        'autoScroll',\n    );",
        "    const { readingMode, readingDirection, autoScroll, customFilter } = useReaderSettingsStore(\n        'readingMode',\n        'readingDirection',\n        'autoScroll',\n        'customFilter',\n    );",
    )
    replace_exact(
        mobile_quick,
        """            <ReaderSettingAutoScroll
                autoScroll={autoScroll}
                setAutoScroll={(...args) => ReaderService.updateSetting('autoScroll', ...args)}
            />""",
        """            <ReaderSettingAutoScroll
                autoScroll={autoScroll}
                setAutoScroll={(...args) => ReaderService.updateSetting('autoScroll', ...args)}
            />
            <ReaderFilterQuickControl
                customFilter={customFilter.value}
                update={(value, commit) => ReaderService.updateSetting('customFilter', value, commit)}
                openFilters={() => openSettings(ReaderSettingTab.FILTER)}
            />""",
    )


    # 14. Optional speech-bubble magnifier (host modules copied in step 1).
    # 14a. Per-series settings type and a dedicated hotkey.
    replace_exact(
        reader_types,
        "import type { ReaderMangaFilter } from '@/host/ReaderFilterTypes.ts';",
        """import type { ReaderMangaFilter } from '@/host/ReaderFilterTypes.ts';
import type { BubbleMagnifierSettings } from '@/host/BubbleDetectorTypes.ts';""",
    )
    replace_exact(
        reader_types,
        """    shouldCropBorders: boolean;
    customFilter: ReaderCustomFilter;
}""",
        """    shouldCropBorders: boolean;
    customFilter: ReaderCustomFilter;
    bubbleMagnifier: BubbleMagnifierSettings;
}""",
    )
    replace_exact(
        reader_types,
        """    EXIT_READER,
}""",
        """    EXIT_READER,
    MAGNIFY_BUBBLE,
}""",
    )

    # 14b. Defaults, tab, and default hotkey.
    replace_exact(
        reader_consts,
        "import { DEFAULT_MANGA_FILTER } from '@/host/ReaderFilterTypes.ts';",
        """import { DEFAULT_MANGA_FILTER } from '@/host/ReaderFilterTypes.ts';
import { DEFAULT_BUBBLE_SETTINGS } from '@/host/BubbleDetectorTypes.ts';""",
    )
    replace_exact(
        reader_consts,
        "    pageGap: PAGE_GAP.default,",
        """    bubbleMagnifier: DEFAULT_BUBBLE_SETTINGS,
    pageGap: PAGE_GAP.default,""",
    )
    replace_exact(
        reader_consts,
        "        [ReaderHotkey.EXIT_READER]: ['c'],",
        """        [ReaderHotkey.EXIT_READER]: ['c'],
        [ReaderHotkey.MAGNIFY_BUBBLE]: ['q'],""",
    )
    replace_exact(
        reader_consts,
        """    HOTKEYS,
}""",
        """    HOTKEYS,
    BUBBLE,
}""",
    )
    replace_exact(
        reader_consts,
        """    [ReaderSettingTab.HOTKEYS]: {
        id: ReaderSettingTab.HOTKEYS,
        label: msg`Keybinds`,
        supportsTouchDevices: false,
    },
};""",
        """    [ReaderSettingTab.HOTKEYS]: {
        id: ReaderSettingTab.HOTKEYS,
        label: msg`Keybinds`,
        supportsTouchDevices: false,
    },
    [ReaderSettingTab.BUBBLE]: {
        id: ReaderSettingTab.BUBBLE,
        label: msg`Bubble`,
        supportsTouchDevices: true,
    },
};""",
    )

    # 14c. Metadata conversion must know the object field or reads crash.
    #      Registers the bubbleMagnifier entry in APP_METADATA
    #      (src/features/metadata/Metadata.constants.ts) and keeps
    #      convertSettingsToMetadata (ReaderSettingsMetadata.ts) in sync.
    replace_exact(
        metadata_consts,
        "import { sanitizeMangaFilter } from '@/host/ReaderFilterTypes.ts';",
        """import { sanitizeMangaFilter } from '@/host/ReaderFilterTypes.ts';
import {
    DEFAULT_BUBBLE_SETTINGS,
    sanitizeBubbleSettings,
    type BubbleMagnifierSettings,
} from '@/host/BubbleDetectorTypes.ts';""",
    )
    replace_exact(
        metadata_consts,
        """    shouldSkipDupChapters: {
        convert: convertToBoolean,
    },""",
        """    bubbleMagnifier: {
        convert: (value: string, defaultValue: BubbleMagnifierSettings): BubbleMagnifierSettings => {
            let parsed: unknown = undefined;
            try {
                parsed = JSON.parse(value);
            } catch {
                parsed = convertToObject<BubbleMagnifierSettings>(value, defaultValue);
            }
            if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
                return sanitizeBubbleSettings(defaultValue ?? DEFAULT_BUBBLE_SETTINGS);
            }
            const raw = parsed as Record<string, unknown>;
            const hasExplicitMode =
                typeof raw.magnifierMode === 'string' || typeof raw.mode === 'string';
            const base = sanitizeBubbleSettings(defaultValue ?? DEFAULT_BUBBLE_SETTINGS);
            const merged = hasExplicitMode
                ? { ...base, ...raw }
                : { ...base, ...raw, magnifierMode: undefined, mode: undefined };
            return sanitizeBubbleSettings(merged);
        },
        toConstrainedValue: (value: BubbleMagnifierSettings): BubbleMagnifierSettings =>
            sanitizeBubbleSettings(value),
    },
    shouldSkipDupChapters: {
        convert: convertToBoolean,
    },""",
    )
    replace_exact(
        root / "src/features/reader/settings/ReaderSettingsMetadata.ts",
        """    autoScroll: JSON.stringify(settings.autoScroll),
    safeAreaInset: JSON.stringify(settings.autoScroll),
});""",
        """    autoScroll: JSON.stringify(settings.autoScroll),
    bubbleMagnifier: JSON.stringify(settings.bubbleMagnifier ?? DEFAULT_READER_SETTINGS.bubbleMagnifier),
    safeAreaInset: JSON.stringify(settings.autoScroll),
});""",
    )

    # 14d. Settings tab and hotkey title.
    replace_exact(
        root / "src/features/reader/settings/components/ReaderSettingsTabs.tsx",
        "import { ReaderHotkeysSettings } from '@/features/reader/hotkeys/settings/ReaderHotkeysSettings.tsx';",
        """import { ReaderHotkeysSettings } from '@/features/reader/hotkeys/settings/ReaderHotkeysSettings.tsx';
import { ReaderBubbleSettings } from '@/host/ReaderBubbleSettings.tsx';""",
    )
    replace_exact(
        root / "src/features/reader/settings/components/ReaderSettingsTabs.tsx",
        """                        default:
                            throw new Error(`Unexpected "ReaderSettingTab" (${id})`);""",
        """                        case ReaderSettingTab.BUBBLE:
                            return (
                                <TabPanel
                                    key={id}
                                    index={id}
                                    currentIndex={activeTab}
                                    sx={{ p: areDefaultSettings ? 2 : undefined }}
                                >
                                    <ReaderBubbleSettings
                                        settings={settings}
                                        updateSetting={(...args) => updateSetting(...args)}
                                        // @ts-expect-error - TS2322: Type boolean is not assignable to type true
                                        isDefaultable={!areDefaultSettings}
                                        onDefault={(...args) => deleteSetting?.(...args)}
                                    />
                                </TabPanel>
                            );
                        default:
                            throw new Error(`Unexpected "ReaderSettingTab" (${id})`);""",
    )
    replace_exact(
        root / "src/features/reader/hotkeys/settings/components/ReaderSettingHotkey.tsx",
        "    [ReaderHotkey.EXIT_READER]: msg`Exit reader`,",
        """    [ReaderHotkey.EXIT_READER]: msg`Exit reader`,
    [ReaderHotkey.MAGNIFY_BUBBLE]: msg`Magnify bubble`,""",
    )
    replace_exact(
        root / "src/features/reader/hotkeys/ReaderHotkeys.tsx",
        "import { ReaderControls } from '@/features/reader/services/ReaderControls.ts';",
        """import { ReaderControls } from '@/features/reader/services/ReaderControls.ts';
import { toggleBubbleAtViewportCenter } from '@/host/BubbleInteraction.ts';""",
    )
    replace_exact(
        root / "src/features/reader/hotkeys/ReaderHotkeys.tsx",
        "    useHotkeys(hotkeys[ReaderHotkey.EXIT_READER], exitReader, [exitReader]);",
        """    useHotkeys(hotkeys[ReaderHotkey.EXIT_READER], exitReader, [exitReader]);
    useHotkeys(hotkeys[ReaderHotkey.MAGNIFY_BUBBLE], () => toggleBubbleAtViewportCenter(), {});""",
    )

    # 14e. Click predicate, page identity, and the Reader.tsx mount point.
    replace_exact(
        root / "src/features/reader/viewer/ReaderViewer.tsx",
        "import { attachReaderTouchSwipe, isSwipePagedReadingMode } from '@/host/ReaderSwipeGesture.ts';",
        """import { attachReaderTouchSwipe, isSwipePagedReadingMode } from '@/host/ReaderSwipeGesture.ts';
import { consumeBubbleClick } from '@/host/BubbleInteraction.ts';""",
    )
    replace_exact(
        root / "src/features/reader/viewer/ReaderViewer.tsx",
        "            onClick={(e) => !isDragging && ReaderControls.handleClick(scrollElementRef.current, e)}",
        """            onClick={(e) =>
                !isDragging &&
                !consumeBubbleClick(e.nativeEvent) &&
                ReaderControls.handleClick(scrollElementRef.current, e)
            }""",
    )
    replace_exact(
        reader_screen,
        "import { ReaderAutoScroll } from '@/features/reader/auto-scroll/ReaderAutoScroll.tsx';",
        """import { ReaderAutoScroll } from '@/features/reader/auto-scroll/ReaderAutoScroll.tsx';
import { ReaderBubbleMagnifier } from '@/host/ReaderBubbleMagnifier.tsx';
import { ReaderFreeLoupe } from '@/host/ReaderFreeLoupe.tsx';""",
    )
    replace_exact(
        reader_screen,
        """            <ReaderRGBAFilter />
            <ReaderAutoScroll />""",
        """            <ReaderRGBAFilter />
            <ReaderAutoScroll />
            <ReaderBubbleMagnifier scrollElementRef={scrollElementRef} />
            <ReaderFreeLoupe scrollElementRef={scrollElementRef} />""",
    )
    replace_exact(
        reader_page,
        "            src={baseSrc}",
        """            src={baseSrc}
            dataPageIndex={pageIndex}
            dataPageSrc={src}
            dataHasInvert={Boolean(customFilter.invert)}
            dataHasAdvancedFilter={advancedFilterEnabled}
            dataBubbleEnabled={bubbleEnabled}
            dataCustomFilter={customFilter}""",
    )
    replace_exact(
        reader_page,
        "                userSelect: 'none',",
        """                userSelect: 'none',
                WebkitTouchCallout: 'none',""",
    )

    # 14f. Page <img> identity attributes & Rev44-P1-2 unfiltered blob registry used by hit-testing/caching/cutout.
    spinner_img = root / "src" / "base" / "components" / "SpinnerImage.tsx"
    replace_exact(
        spinner_img,
        "import { PageLoadProgress, useReaderPageURL } from '@/host/StreamingLoadStatus.tsx';",
        """import { PageLoadProgress, useReaderPageURL } from '@/host/StreamingLoadStatus.tsx';
import {
    canUseBubbleMagnifier,
    clearUnfilteredPageSource,
    isBubbleMagnifierEnabled,
    registerUnfilteredPageSource,
    subscribeBubbleMagnifierEnabled,
} from '@/host/BubbleDetectionService.ts';
import type { ReaderCustomFilterLike } from '@/host/ReaderFilterTypes.ts';""",
    )
    replace_exact(
        spinner_img,
        """    overrideSrc?: string;
    onSourceDimensions?: (src: string, width: number, height: number) => void;""",
        """    overrideSrc?: string;
    onSourceDimensions?: (src: string, width: number, height: number) => void;
    dataPageIndex?: number;
    dataPageSrc?: string;
    dataHasInvert?: boolean;
    dataHasAdvancedFilter?: boolean;
    dataBubbleEnabled?: boolean;
    dataCustomFilter?: ReaderCustomFilterLike;""",
    )
    replace_exact(
        spinner_img,
        """        overrideSrc,
        onSourceDimensions,
    } = props;""",
        """        overrideSrc,
        onSourceDimensions,
        dataPageIndex,
        dataPageSrc,
        dataHasInvert,
        dataHasAdvancedFilter,
        dataBubbleEnabled,
        dataCustomFilter,
    } = props;""",
    )
    replace_exact(
        spinner_img,
        "    const loadingIndicatorRef = useRef<HTMLDivElement | null>(null);",
        """    const loadingIndicatorRef = useRef<HTMLDivElement | null>(null);
    const imgNodeRef = useRef<HTMLImageElement | null>(null);
    const unfilteredDimsRef = useRef<{ url: string; width: number; height: number } | null>(null);
    const unfilteredBitmapRef = useRef<{ url: string; bitmap: ImageBitmap } | null>(null);
    const latestImageSourceUrlRef = useRef<string | undefined>(undefined);
    const [bubbleEnabledViaBus, setBubbleEnabledViaBus] = useState<boolean>(() => isBubbleMagnifierEnabled());
    const [bubbleBusForcedOff, setBubbleBusForcedOff] = useState<boolean>(() => !canUseBubbleMagnifier());
    const bubbleEnabled =
        canUseBubbleMagnifier() &&
        !bubbleBusForcedOff &&
        Boolean(dataBubbleEnabled ?? bubbleEnabledViaBus);
    const bubbleEnabledRef = useRef<boolean>(bubbleEnabled);
    bubbleEnabledRef.current = bubbleEnabled;

    const releaseUnfilteredBitmap = useCallback(() => {
        const current = unfilteredBitmapRef.current;
        unfilteredBitmapRef.current = null;
        if (current) {
            try {
                current.bitmap.close();
            } catch {
                // Ignore already-closed bitmap.
            }
        }
    }, []);

    const setImgNode = useCallback(
        (node: HTMLImageElement | null) => {
            const prev = imgNodeRef.current;
            if (prev && prev !== node) {
                clearUnfilteredPageSource(prev);
            }
            imgNodeRef.current = node;
            if (typeof ref === 'function') {
                ref(node);
            } else if (ref && typeof ref === 'object') {
                (ref as { current: HTMLImageElement | HTMLDivElement | null }).current = node;
            }
        },
        [ref],
    );""",
    )
    replace_exact(
        spinner_img,
        """    return (
        <>""",
        """    latestImageSourceUrlRef.current = imageSourceUrl;

    useEffect(() => {
        if (!dataPageSrc) return () => {};
        return subscribeBubbleMagnifierEnabled((enabled) => {
            setBubbleEnabledViaBus(enabled);
            setBubbleBusForcedOff(!enabled);
            if (!enabled) {
                bubbleEnabledRef.current = false;
                releaseUnfilteredBitmap();
                if (imgNodeRef.current) {
                    clearUnfilteredPageSource(imgNodeRef.current);
                }
            }
        });
    }, [dataPageSrc, releaseUnfilteredBitmap]);

    const publishUnfilteredMeta = useCallback(
        (node: HTMLImageElement | null) => {
            if (!node || !bubbleEnabled || !dataPageSrc || !imageSourceUrl) {
                if (node) clearUnfilteredPageSource(node);
                return;
            }
            const dims =
                unfilteredDimsRef.current?.url === imageSourceUrl
                    ? unfilteredDimsRef.current
                    : { url: imageSourceUrl, width: node.naturalWidth || 0, height: node.naturalHeight || 0 };
            const bitmap =
                unfilteredBitmapRef.current?.url === imageSourceUrl ? unfilteredBitmapRef.current.bitmap : null;
            registerUnfilteredPageSource(node, {
                unfilteredSrc: imageSourceUrl,
                unfilteredBitmap: bitmap,
                naturalWidth: dims.width,
                naturalHeight: dims.height,
                hasBakedOverride: Boolean(overrideSrc),
                hasInvert: Boolean(dataHasInvert),
                customFilter: dataCustomFilter ?? null,
            });
        },
        [bubbleEnabled, dataCustomFilter, dataHasInvert, dataPageSrc, imageSourceUrl, overrideSrc],
    );

    const captureUnfilteredBitmap = useCallback(
        (target: HTMLImageElement) => {
            if (
                !bubbleEnabled ||
                !bubbleEnabledRef.current ||
                !dataPageSrc ||
                !dataHasAdvancedFilter ||
                overrideSrc ||
                !imageSourceUrl ||
                !target.complete ||
                !(target.naturalWidth > 0) ||
                !(target.naturalHeight > 0) ||
                typeof createImageBitmap !== 'function'
            ) {
                return;
            }
            if (unfilteredBitmapRef.current?.url === imageSourceUrl) return;
            const urlAtStart = imageSourceUrl;
            void createImageBitmap(target)
                .then((bmp) => {
                    if (
                        !bubbleEnabledRef.current ||
                        imgNodeRef.current !== target ||
                        latestImageSourceUrlRef.current !== urlAtStart
                    ) {
                        try {
                            bmp.close();
                        } catch {
                            // Ignore close errors.
                        }
                        return;
                    }
                    releaseUnfilteredBitmap();
                    unfilteredBitmapRef.current = { url: urlAtStart, bitmap: bmp };
                    publishUnfilteredMeta(target);
                })
                .catch(() => {});
        },
        [
            bubbleEnabled,
            dataHasAdvancedFilter,
            dataPageSrc,
            imageSourceUrl,
            overrideSrc,
            publishUnfilteredMeta,
            releaseUnfilteredBitmap,
        ],
    );

    useEffect(() => {
        if (!bubbleEnabled || !dataHasAdvancedFilter || !dataPageSrc || !imageSourceUrl) {
            releaseUnfilteredBitmap();
        } else if (unfilteredBitmapRef.current && unfilteredBitmapRef.current.url !== imageSourceUrl) {
            releaseUnfilteredBitmap();
        }
        const node = imgNodeRef.current;
        if (!bubbleEnabled) {
            if (node) clearUnfilteredPageSource(node);
            return () => {
                if (node) clearUnfilteredPageSource(node);
            };
        }
        if (node && dataHasAdvancedFilter && !overrideSrc && node.complete && node.naturalWidth > 0) {
            captureUnfilteredBitmap(node);
        }
        publishUnfilteredMeta(node);
        return () => {
            if (node) clearUnfilteredPageSource(node);
        };
    }, [
        bubbleEnabled,
        captureUnfilteredBitmap,
        dataHasAdvancedFilter,
        dataPageSrc,
        imageSourceUrl,
        overrideSrc,
        publishUnfilteredMeta,
        releaseUnfilteredBitmap,
    ]);

    useEffect(() => () => releaseUnfilteredBitmap(), [releaseUnfilteredBitmap]);

    return (
        <>""",
    )
    replace_exact(
        spinner_img,
        """                    ref={ref}
                    crossOrigin={disableCors ? undefined : 'anonymous'}
                    src={overrideSrc ?? imageSourceUrl}
                    onLoad={(event) => {
                        if (!overrideSrc && imageSourceUrl && event.currentTarget.naturalWidth > 0) {
                            onSourceDimensions?.(
                                src,
                                event.currentTarget.naturalWidth,
                                event.currentTarget.naturalHeight,
                            );
                        }
                    }}""",
        """                    ref={setImgNode}
                    crossOrigin={disableCors ? undefined : 'anonymous'}
                    src={overrideSrc ?? imageSourceUrl}
                    onLoad={(event) => {
                        const target = event.currentTarget;
                        if (!overrideSrc && imageSourceUrl && target.naturalWidth > 0) {
                            unfilteredDimsRef.current = {
                                url: imageSourceUrl,
                                width: target.naturalWidth,
                                height: target.naturalHeight,
                            };
                            onSourceDimensions?.(
                                src,
                                target.naturalWidth,
                                target.naturalHeight,
                            );
                            captureUnfilteredBitmap(target);
                        }
                        publishUnfilteredMeta(target);
                    }}""",
    )
    replace_exact(
        spinner_img,
        """                    alt={alt}
                    draggable={false}""",
        """                    data-reader-page-image={dataPageSrc ? 'true' : undefined}
                    data-reader-page-index={dataPageIndex}
                    data-reader-page-src={dataPageSrc}
                    data-reader-has-invert={dataPageSrc ? (dataHasInvert ? 'true' : 'false') : undefined}
                    alt={alt}
                    draggable={false}""",
    )

    # 14g. Quick toggles in desktop/mobile reader navigation.
    replace_exact(
        desktop_quick,
        "import { ReaderFilterQuickControl } from '@/host/ReaderFilterQuickControl.tsx';",
        """import { ReaderFilterQuickControl } from '@/host/ReaderFilterQuickControl.tsx';
import { ReaderBubbleQuickControl } from '@/host/ReaderBubbleQuickControl.tsx';""",
    )
    replace_exact(
        desktop_quick,
        "    const { readingMode, shouldOffsetDoubleSpreads, pageScaleMode, shouldStretchPage, readingDirection, autoScroll, customFilter } =\n        useReaderSettingsStore(",
        "    const { readingMode, shouldOffsetDoubleSpreads, pageScaleMode, shouldStretchPage, readingDirection, autoScroll, customFilter, bubbleMagnifier } =\n        useReaderSettingsStore(",
    )
    replace_exact(
        desktop_quick,
        "            'customFilter',\n        );",
        "            'customFilter',\n            'bubbleMagnifier',\n        );",
    )
    replace_exact(
        desktop_quick,
        """            <ReaderFilterQuickControl
                customFilter={customFilter.value}
                update={(value, commit) => ReaderService.updateSetting('customFilter', value, commit)}
                openFilters={() => openSettings(ReaderSettingTab.FILTER)}
            />""",
        """            <ReaderFilterQuickControl
                customFilter={customFilter.value}
                update={(value, commit) => ReaderService.updateSetting('customFilter', value, commit)}
                openFilters={() => openSettings(ReaderSettingTab.FILTER)}
            />
            <ReaderBubbleQuickControl
                bubbleMagnifier={bubbleMagnifier.value}
                update={(value, commit) => ReaderService.updateSetting('bubbleMagnifier', value, commit)}
                openSettings={() => openSettings(ReaderSettingTab.BUBBLE)}
            />""",
    )
    replace_exact(
        mobile_quick,
        "import { ReaderFilterQuickControl } from '@/host/ReaderFilterQuickControl.tsx';",
        """import { ReaderFilterQuickControl } from '@/host/ReaderFilterQuickControl.tsx';
import { ReaderBubbleQuickControl } from '@/host/ReaderBubbleQuickControl.tsx';""",
    )
    replace_exact(
        mobile_quick,
        "    const { readingMode, readingDirection, autoScroll, customFilter } = useReaderSettingsStore(\n        'readingMode',\n        'readingDirection',\n        'autoScroll',\n        'customFilter',\n    );",
        "    const { readingMode, readingDirection, autoScroll, customFilter, bubbleMagnifier } = useReaderSettingsStore(\n        'readingMode',\n        'readingDirection',\n        'autoScroll',\n        'customFilter',\n        'bubbleMagnifier',\n    );",
    )
    replace_exact(
        mobile_quick,
        """            <ReaderFilterQuickControl
                customFilter={customFilter.value}
                update={(value, commit) => ReaderService.updateSetting('customFilter', value, commit)}
                openFilters={() => openSettings(ReaderSettingTab.FILTER)}
            />""",
        """            <ReaderFilterQuickControl
                customFilter={customFilter.value}
                update={(value, commit) => ReaderService.updateSetting('customFilter', value, commit)}
                openFilters={() => openSettings(ReaderSettingTab.FILTER)}
            />
            <ReaderBubbleQuickControl
                bubbleMagnifier={bubbleMagnifier.value}
                update={(value, commit) => ReaderService.updateSetting('bubbleMagnifier', value, commit)}
                openSettings={() => openSettings(ReaderSettingTab.BUBBLE)}
            />""",
    )
    replace_exact(
        reader_settings_dialog,
        "            hideBackdrop={activeTab === ReaderSettingTab.FILTER}",
        "            hideBackdrop={activeTab === ReaderSettingTab.FILTER || activeTab === ReaderSettingTab.BUBBLE}",
    )

    # 14h. Short catalog entries for the new tab and hotkey across every locale.
    # Lingui's production build replaces msg`...` with a six-character hash, so a
    # catalog without these msgids (notably en.po) renders as a raw hash instead
    # of falling back to the English source text. Seed translations where known
    # and an identity msgstr everywhere else.
    bubble_catalog = {
        "zh-Hans": (("Bubble", "气泡"), ("Magnify bubble", "气泡放大")),
        "zh-Hant": (("Bubble", "氣泡"), ("Magnify bubble", "氣泡放大")),
    }
    locales_dir = root / "src" / "i18n" / "locales"
    catalogs = sorted(locales_dir.glob("*.po"))
    if not catalogs:
        raise SystemExit(f"no .po catalogs found under {locales_dir}")
    for catalog in catalogs:
        catalog_text = catalog.read_text(encoding="utf-8")
        if catalog_text and not catalog_text.endswith("\n"):
            catalog_text += "\n"
        translations = dict(bubble_catalog.get(catalog.stem, ()))
        for msgid in ("Bubble", "Magnify bubble"):
            marker = f'msgid "{msgid}"'
            if marker not in catalog_text:
                msgstr = translations.get(msgid, msgid)
                catalog_text += f'\n{marker}\nmsgstr "{msgstr}"\n'
        catalog.write_text(catalog_text, encoding="utf-8")


if __name__ == "__main__":
    main()
