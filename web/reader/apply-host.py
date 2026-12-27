#!/usr/bin/env python3
"""
Deterministic host adapter patcher for upstream Suwayomi-WebUI (MPL-2.0).
Adapts the Reader module to run standalone under /reader/* backed by Komga v1 REST APIs.
"""

from __future__ import annotations

import json, re, shutil, sys, tarfile, time
from pathlib import Path

OVERRIDE_FILES: dict[str, str] = {
    "vite.config.ts": "vite.config.ts",
    "SubpathUtil.ts": "src/lib/utils/SubpathUtil.ts",
    "AppThemeContext.tsx": "src/features/theme/AppThemeContext.tsx",
    "SpinnerImage.tsx": "src/base/components/SpinnerImage.tsx",
    "ReaderFilterSettings.tsx": "src/features/reader/filters/settings/ReaderFilterSettings.tsx",
    "ReaderGeneralSettings.tsx": "src/features/reader/settings/general/ReaderGeneralSettings.tsx",
    "ReaderBehaviourSettings.tsx": "src/features/reader/settings/behaviour/ReaderBehaviourSettings.tsx",
    "ReaderSettingsTabs.tsx": "src/features/reader/settings/components/ReaderSettingsTabs.tsx",
    "ReaderSettings.tsx": "src/features/reader/settings/screens/ReaderSettings.tsx",
    "ReaderNavBarDesktopActions.tsx": "src/features/reader/overlay/navigation/desktop/components/ReaderNavBarDesktopActions.tsx",
    "ReaderNavBarDesktopMetadata.tsx": "src/features/reader/overlay/navigation/desktop/components/ReaderNavBarDesktopMetadata.tsx",
    "ReaderOverlayHeaderMobile.tsx": "src/features/reader/overlay/mobile/ReaderOverlayHeaderMobile.tsx",
    "ReaderProgressBarDirectionWrapper.tsx": "src/features/reader/overlay/progress-bar/components/ReaderProgressBarDirectionWrapper.tsx",
}

PATCH_HOOK_MODULES: tuple[str, ...] = ("MangaConstantsPatch.ts", "ReaderAutoCropPatch.ts", "ReaderPageHostHook.ts", "ReaderRoutingAndThemePatch.ts", "ReaderSettingsHostPatch.tsx", "ReaderViewerHostPatch.tsx", "SpinnerImageHostHook.ts")
HOST_MODULES: tuple[str, ...] = (
    "ReaderDiagRegistry.ts", "reader-diag.d.ts", "ReaderProgressAndStorageSync.ts",
    "ReaderPageUrlPolicy.ts", "KomgaGraphqlShim.ts", "KomgaHostBridge.ts",
    "ImageSingleflight.ts", "ReaderSwipeGesture.ts", "StreamingLoadStatus.tsx",
    "LowBandwidthSetting.tsx", "ReaderFilterTypes.ts", "WebGLFilterRenderer.ts",
    "ReaderImageFilterService.ts", "MangaFilterSettings.tsx", "ReaderFilterQuickControl.tsx",
    "BubbleDetectorTypes.ts", "BubbleCoreWasm.ts", "BubbleModelAssetLoader.ts",
    "NaturalBubbleStickerEngine.ts", "BubbleDetectorWorker.ts", "BubbleDetectionService.ts",
    "BubbleGeometry.ts", "FreeLoupeGeometry.ts", "BubbleInteraction.ts",
    "ReaderBubbleMagnifier.tsx", "ReaderFreeLoupe.tsx", "ReaderBubbleSettings.tsx",
    "ReaderBubbleQuickControl.tsx", "ReaderHostI18n.ts", "ReaderHostI18nEn.ts", "useReaderHostI18n.ts",
    "ReaderProgressConflict.ts", "ReaderProgressConflictBanner.tsx", "ReaderPreloadWindow.ts", "ReaderSeriesOverrideStore.ts", "ReaderPageFavoriteControl.tsx",
)


class PatchSession:
    def __init__(self, root: Path, dry_run: bool) -> None:
        self.root, self.dry_run, self._buf, self._tar, self.anchors_checked = root, dry_run, {}, None, 0
        tar_path = self._resolve_tarball(root) if dry_run else None
        if tar_path is not None:
            self._load_tar(tar_path)

    @staticmethod
    def _resolve_tarball(root: Path) -> Path | None:
        if root.is_file() and root.name.endswith(".tar.gz"):
            return root
        if root.is_dir() and not (root / "package.json").is_file():
            build_sh = Path(__file__).resolve().parent.parent.parent / "scripts" / "build-reader.sh"
            m = re.search(r'^UPSTREAM_COMMIT="([a-f0-9]+)"$', build_sh.read_text(encoding="utf-8"), re.M) if build_sh.is_file() else None
            if m and (root / f"Suwayomi-WebUI-{m.group(1)}.tar.gz").is_file():
                return root / f"Suwayomi-WebUI-{m.group(1)}.tar.gz"
            tars = sorted(root.glob("Suwayomi-WebUI-*.tar.gz"))
            return tars[-1] if tars else None
        return None

    def _load_tar(self, tar_path: Path) -> None:
        wanted = {p for p, _ in PATCHES} | {"package.json", "index.html", "src/i18n/locales/zh-Hans.po"}
        self._tar = {}
        with tarfile.open(tar_path, "r:gz") as tf:
            for member in tf.getmembers():
                if not member.isfile():
                    continue
                rel = member.name.split("/", 1)[1] if "/" in member.name else member.name
                if rel in wanted or rel.startswith("src/i18n/locales/"):
                    f = tf.extractfile(member)
                    if f is not None:
                        self._tar[rel] = f.read().decode("utf-8")

    def read(self, rel: str) -> str:
        if rel not in self._buf:
            if self._tar is not None:
                if rel not in self._tar:
                    raise RuntimeError(f"Expected upstream file missing in archive: {rel}")
                self._buf[rel] = self._tar[rel]
            else:
                self._buf[rel] = (self.root / rel).read_text(encoding="utf-8")
        return self._buf[rel]

    def write(self, rel: str, text: str) -> None:
        self._buf[rel] = text

    def list_po_files(self) -> list[str]:
        if self._tar is not None:
            return sorted(k for k in self._tar if k.startswith("src/i18n/locales/") and k.endswith(".po"))
        return sorted(f"src/i18n/locales/{p.name}" for p in (self.root / "src/i18n/locales").glob("*.po"))

    def replace_exact(self, rel: str, old: str, new: str) -> None:
        text = self.read(rel)
        if old not in text:
            raise RuntimeError(f"Expected snippet not found in {rel}:\n{old[:180]}")
        self.anchors_checked += 1
        self._buf[rel] = text.replace(old, new, 1)

    def replace_section(self, rel: str, start: str, end: str, replacement: str) -> None:
        text = self.read(rel)
        try:
            first = text.index(start)
            last = text.index(end, first + len(start))
        except ValueError as exc:
            raise RuntimeError(f"Expected section anchors not found in {rel}: {start[:80]!r} .. {end[:80]!r}") from exc
        self.anchors_checked += 1
        self._buf[rel] = text[:first] + replacement + text[last:]

    def flush(self) -> None:
        if self.dry_run:
            return
        for rel, text in self._buf.items():
            out = self.root / rel
            out.parent.mkdir(parents=True, exist_ok=True)
            out.write_text(text, encoding="utf-8", newline="\n" if rel == "index.html" else None)


# Minimal hook-only patch table: 2-tuple = exact(old, new), 3-tuple = section(start, end, repl).
# All multi-line TS/TSX host logic lives in web/reader/host/patches/*.
PATCHES: tuple[tuple[str, tuple[tuple[str, ...], ...]], ...] = (
    ("src/i18n/index.ts", (("import { detectLocale, SELECTED_LANGUAGE_CODE_KEY } from '@/lib/ISOLanguageUtil.ts';\nimport { AppStorage } from '@/lib/storage/AppStorage.ts';", "import { detectLocale } from '@/lib/ISOLanguageUtil.ts';"), ("const DEFAULT_LOCALE = 'en';", "const DEFAULT_LOCALE = 'zh-Hans';"), ("\n    AppStorage.local.setItem(SELECTED_LANGUAGE_CODE_KEY, localeToLoad);", ""))),
    ("src/lib/ISOLanguageUtil.ts", (
        ("import { AppStorage } from '@/lib/storage/AppStorage.ts';", "import { resolveReaderSuwayomiLocale } from '@/host/ReaderHostI18n.ts';"),
        ("export const DEFAULT_LANGUAGE = 'en';\n\nexport const SELECTED_LANGUAGE_CODE_KEY = 'i18n:selected-language';", "export const DEFAULT_LANGUAGE = 'zh-Hans';\n\nexport const SELECTED_LANGUAGE_CODE_KEY = 'fk115:reader:language';"),
        ("export function detectLocale(): string {\n    const storedLanguage = AppStorage.local.getItem(SELECTED_LANGUAGE_CODE_KEY);\n    const preferredLanguages = getPreferredISOLanguageCodes();\n    const languageCodes = [storedLanguage, ...preferredLanguages];\n\n    const normalizedLanguageCodes = languageCodes\n        .filter((code) => code !== null)\n        .filter((code) => getISOLanguage(code))\n        .filter((code) => i18nResources.includes(code as (typeof i18nResources)[number]));\n\n    return normalizedLanguageCodes[0] ?? DEFAULT_LANGUAGE;\n}", "export function detectLocale(): string {\n    const s = resolveReaderSuwayomiLocale();\n    return i18nResources.includes(s as (typeof i18nResources)[number]) ? s : DEFAULT_LANGUAGE;\n}"),
    )),
    ("src/lib/dayjs/LocaleImporter.ts", (("import { DEFAULT_LANGUAGE } from '@/lib/ISOLanguageUtil.ts';", "import { resolveReaderDayJsLocale } from '@/host/ReaderHostI18n.ts';"), ("export const getDayJsLocale = (locale: string): DayJsLocale => {", "\nexport const importDayJsLocale", "export const getDayJsLocale = (_locale?: string): DayJsLocale => { const target = resolveReaderDayJsLocale(); const lower = target.toLowerCase(); const base = lower.split('-')[0]; if (DAYJS_LOCALES.includes(target as DayJsLocale)) return target as DayJsLocale; if (DAYJS_LOCALES.includes(lower as DayJsLocale)) return lower as DayJsLocale; if (DAYJS_LOCALES.includes(base as DayJsLocale)) return base as DayJsLocale; return 'zh-cn'; };\n"))),
    ("src/lib/dayjs/Setup.ts", (("import { importDayJsLocale } from '@/lib/dayjs/LocaleImporter.ts';", "import { importDayJsLocale } from '@/lib/dayjs/LocaleImporter.ts';\nimport { resolveReaderDayJsLocale } from '@/host/ReaderHostI18n.ts';"), ("importDayJsLocale(navigator.language)", "importDayJsLocale(resolveReaderDayJsLocale())"))),
    ("src/index.tsx", (
        ("import { App } from '@/App';", "import { App, preloadReaderEntry } from '@/App';"),
        ("initializeLocalization().catch(defaultPromiseErrorHandler('i18n', true));\n\nconst container = document.getElementById('root');\nconst root = createRoot(container!);\nroot.render(\n    <StrictMode>\n        <App />\n    </StrictMode>,\n);", "const container = document.getElementById('root');\nconst root = createRoot(container!);\npreloadReaderEntry();\ninitializeLocalization().catch(defaultPromiseErrorHandler('i18n', true)).finally(() => root.render(<StrictMode><App /></StrictMode>));"),
    )),
    ("src/features/theme/services/ThemeCreator.ts", (
        ("import { defaultPromiseErrorHandler } from '@/lib/DefaultPromiseErrorHandler.ts';\n", ""),
        ("import { ThemeFontLoader } from '@/features/theme/services/ThemeFontLoader.ts';\n", "import { resolveSingleColorSchemeThemeOptions } from '@/host/patches/ReaderRoutingAndThemePatch.ts';\n"),
        ("    ThemeFontLoader.load(theme).catch(defaultPromiseErrorHandler('theme::createAndSetTheme'));\n", ""),
        ("    const appColorTheme = createAppColorTheme(appTheme.muiTheme, dynamicColor, setPureBlackMode, mode);\n\n    const themeForColors = createMuiTheme({ ...appColorTheme, defaultColorScheme: mode });", "    const themeOptions = resolveSingleColorSchemeThemeOptions(createAppColorTheme(appTheme.muiTheme, dynamicColor, setPureBlackMode, mode), mode);\n    const themeForColors = createMuiTheme(themeOptions);"),
        ("        deepmerge(appColorTheme, {\n            defaultColorScheme: mode,\n            direction,", "        deepmerge(themeOptions, {\n            direction,"),
    )),
    ("src/base/AppRoute.constants.ts", (
        ("import { UrlUtil } from '@/lib/UrlUtil.ts';", "import { UrlUtil } from '@/lib/UrlUtil.ts';\nimport { resolveReaderRoutePath } from '@/host/patches/ReaderRoutingAndThemePatch.ts';"),
        ("            reader: {\n                match: 'chapter/:chapterNum',\n                path: (mangaId: MangaIdInfo['id'], chapterNum: ChapterSourceOrderInfo['sourceOrder']) =>\n                    `/manga/${mangaId}/chapter/${chapterNum}`,\n            },", "            reader: { match: 'chapter/:chapterNum', path: (mangaId: MangaIdInfo['id'], chapterNum: ChapterSourceOrderInfo['sourceOrder']) => resolveReaderRoutePath(mangaId, chapterNum) },"),
        ("    reader: {\n        match: '/manga/:mangaId/chapter/:chapterSourceOrder/*',", "    reader: {\n        match: '/series/:seriesId/book/:bookId/*',"),
        ("        path: (mangaId: MangaIdInfo['id'], chapterSourceOrder: ChapterSourceOrderInfo['sourceOrder']) =>\n            `/manga/${mangaId}/chapter/${chapterSourceOrder}`,", "        path: (mangaId: MangaIdInfo['id'], chapterSourceOrder: ChapterSourceOrderInfo['sourceOrder']) => resolveReaderRoutePath(mangaId, chapterSourceOrder),"),
    )),
    ("src/base/hooks/useBackButton.ts", (("export const READER_REGEX = /\\/manga\\/[0-9]+\\/chapter\\/[0-9]+/g;", "export const READER_REGEX = /\\/(?:series\\/[^/]+\\/book\\/[^/]+|manga\\/[0-9]+\\/chapter\\/[0-9]+)/g;"),)),
    ("src/features/authentication/AuthManager.ts", (("    private static authInitialized: boolean = false;\n\n    private static authRequired: boolean | null = null;", "    private static authInitialized: boolean = true;\n\n    private static authRequired: boolean | null = false;"),)),
    ("src/lib/requests/client/GraphQLClient.ts", (
        ("import { BaseClient } from '@/lib/requests/client/BaseClient.ts';", "import { BaseClient } from '@/lib/requests/client/BaseClient.ts';\nimport { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';\nimport { attachApolloHostCallbacks } from '@/host/patches/ReaderRoutingAndThemePatch.ts';"),
        ("        this.resetWsClient(false);\n        this.createClient();", "        this.createClient();"),
        ("    protected createClient(createWsClientLazily?: boolean) {\n        this.createWSClient(createWsClientLazily);\n        this.client = new ApolloClient({\n            cache: new InMemoryCache({ typePolicies }),\n            devtools: { enabled: true },\n            link: this.createLink(),\n        });\n    }", "    protected createClient(_createWsClientLazily?: boolean) {\n        this.client = new ApolloClient({ cache: new InMemoryCache({ typePolicies }), devtools: { enabled: false }, link: KomgaHostBridge.createApolloLink() });\n        attachApolloHostCallbacks(this.client);\n    }"),
    )),
    ("src/features/reader/Reader.types.ts", (
        ("import type { NavbarContextType } from '@/features/navigation-bar/NavigationBar.types.ts';", "import type { NavbarContextType } from '@/features/navigation-bar/NavigationBar.types.ts';\nimport type { ReaderMangaFilter } from '@/host/ReaderFilterTypes.ts';\nimport type { BubbleMagnifierSettings } from '@/host/BubbleDetectorTypes.ts';"),
        ("    shouldEnterFullscreen: boolean;\n", ""),
        ("    customFilter: ReaderCustomFilter;\n", ""),
        ("    sepia: boolean;\n    grayscale: boolean;\n    invert: boolean;\n}", "    sepia: boolean;\n    grayscale: boolean;\n    invert: boolean;\n    mangaFilter: ReaderMangaFilter;\n}"),
        ("    shouldCropBorders: boolean;\n}", "    shouldCropBorders: boolean;\n    customFilter: ReaderCustomFilter;\n    bubbleMagnifier: BubbleMagnifierSettings;\n}"),
        ("    EXIT_READER,\n}", "    EXIT_READER,\n    MAGNIFY_BUBBLE,\n}"),
    )),
    ("src/features/reader/settings/ReaderSettings.constants.tsx", (
        ("import { ScrollDirection } from '@/base/Base.types';", "import { ScrollDirection } from '@/base/Base.types';\nimport { DEFAULT_BUBBLE_SETTINGS, DEFAULT_MANGA_FILTER, HOST_DEFAULT_READER_SETTINGS_OVERRIDES } from '@/host/patches/ReaderSettingsHostPatch.tsx';"),
        ("    customFilter: undefined,\n", ""),
        ("    shouldEnterFullscreen: undefined,\n", ""),
        ("    progressBarPosition: ProgressBarPosition.AUTO,", "    progressBarPosition: ProgressBarPosition.BOTTOM,"),
        ("    readingDirection: ReadingDirection.LTR,", "    readingDirection: ReadingDirection.RTL,"),
        ("        invert: false,\n    },\n    pageGap: PAGE_GAP.default,", "        invert: false,\n        mangaFilter: DEFAULT_MANGA_FILTER,\n    },\n    pageGap: PAGE_GAP.default,"),
        ("        [ReaderHotkey.EXIT_READER]: ['c'],", "        [ReaderHotkey.EXIT_READER]: ['c'],\n        [ReaderHotkey.MAGNIFY_BUBBLE]: ['q'],"),
        ("    shouldEnterFullscreen: false,\n};", "    bubbleMagnifier: DEFAULT_BUBBLE_SETTINGS,\n    ...HOST_DEFAULT_READER_SETTINGS_OVERRIDES,\n};"),
        ("    HOTKEYS,\n}", "    HOTKEYS,\n    BUBBLE,\n}"),
        ("    [ReaderSettingTab.HOTKEYS]: {\n        id: ReaderSettingTab.HOTKEYS,\n        label: msg`Keybinds`,\n        supportsTouchDevices: false,\n    },\n};", "    [ReaderSettingTab.HOTKEYS]: { id: ReaderSettingTab.HOTKEYS, label: msg`Keybinds`, supportsTouchDevices: false },\n    [ReaderSettingTab.BUBBLE]: { id: ReaderSettingTab.BUBBLE, label: msg`Bubble`, supportsTouchDevices: true },\n};"),
    )),
    ("src/features/manga/Manga.constants.ts", (
        ("export const MANGA_TAGS_BY_MANGA_TYPE: Record<MangaType, string[]> = {", "\n};\n", "export { MANGA_TAGS_BY_MANGA_TYPE } from '@/host/patches/MangaConstantsPatch.ts';"),
        ("export { MANGA_TAGS_BY_MANGA_TYPE } from '@/host/patches/MangaConstantsPatch.ts';\n};\n", "export { MANGA_TAGS_BY_MANGA_TYPE } from '@/host/patches/MangaConstantsPatch.ts';\n"),
    )),
    ("src/features/reader/settings/ReaderSettings.utils.tsx", (
        ("import type { MangaGenreInfo, MangaSourceNameInfo } from '@/features/manga/Manga.types.ts';\nimport { Mangas } from '@/features/manga/services/Mangas.ts';", "import type { MangaGenreInfo, MangaIdInfo, MangaMetaInfo, MangaSourceNameInfo } from '@/features/manga/Manga.types.ts';\nimport { isAutoWebtoonModeHost } from '@/host/patches/ReaderSettingsHostPatch.tsx';"),
        ("export const isAutoWebtoonMode = (\n    manga: MangaGenreInfo & MangaSourceNameInfo,\n    shouldUseAutoWebtoonMode: IReaderSettings['shouldUseAutoWebtoonMode'],\n    readingMode: IReaderSettingsWithDefaultFlag['readingMode'],\n): boolean => shouldUseAutoWebtoonMode && readingMode.isDefault && Mangas.isLongStripType(manga);", "export const isAutoWebtoonMode = (manga: MangaIdInfo & MangaGenreInfo & MangaSourceNameInfo & MangaMetaInfo, shouldUseAutoWebtoonMode: IReaderSettings['shouldUseAutoWebtoonMode'], readingMode: IReaderSettingsWithDefaultFlag['readingMode']): boolean => isAutoWebtoonModeHost(manga, shouldUseAutoWebtoonMode, readingMode);"),
    )),
    ("src/features/reader/hooks/useReaderSetSettingsState.ts", (
        ("import { useEffect } from 'react';", "import { useEffect, useSyncExternalStore } from 'react';"),
        ("import { ReadingMode } from '@/features/reader/Reader.types.ts';\n", "import { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';\nimport { applyEffectiveReadingDirectionAndMode, resolveAutoReadingModeSettings } from '@/host/patches/ReaderSettingsHostPatch.tsx';\n"),
        ("import { getReaderSettingsStore } from '@/features/reader/stores/ReaderStore.ts';", "import { getReaderSettingsStore, useReaderChaptersStore } from '@/features/reader/stores/ReaderStore.ts';"),
        ("    useEffect(() => {", "    const currentChapterId = useReaderChaptersStore('currentChapter')?.id;\n    const chapterDirectionHint = useSyncExternalStore(KomgaHostBridge.subscribeChapterDirection, () => KomgaHostBridge.getChapterReadingDirectionHint(currentChapterId));\n    useEffect(() => {"),
        ("        const defaultSettingsWithAutoReadingMode = {", "\n        const profileSettings =", "        const { automaticMode, profile, defaultSettingsWithAutoReadingMode } = resolveAutoReadingModeSettings(mangaFromResponse.id, shouldUseWebtoonMode, settingsWithDefaultProfileFallback, defaultSettings, defaultSettingsMetadata);\n"),
        ("        const finalSettings = getReaderSettingsFor(mangaFromResponse, profileSettings);", "        const finalSettings = getReaderSettingsFor(mangaFromResponse, profileSettings);\n        applyEffectiveReadingDirectionAndMode(finalSettings, mangaFromResponse.id, currentChapterId, automaticMode);"),
        ("    }, [mangaResponse.data?.manga, defaultSettings]);", "    }, [mangaResponse.data?.manga, defaultSettings, currentChapterId, chapterDirectionHint]);"),
    )),
    ("src/features/reader/Reader.utils.ts", (
        ("import { defaultPromiseErrorHandler } from '@/lib/DefaultPromiseErrorHandler.ts';", "import { defaultPromiseErrorHandler } from '@/lib/DefaultPromiseErrorHandler.ts';\nimport { loadReaderPageImageSource } from '@/host/patches/ReaderRoutingAndThemePatch.ts';"),
        ("        readingMode: ReadingMode,\n    ) =>", "        readingMode: ReadingMode,\n        onPageImageLoad?: (pageIndex: number, naturalWidth: number, naturalHeight: number) => void,\n    ) =>"),
        ("        img.onload = () => {", "        img.onload = () => {\n            onPageImageLoad?.(index, img.naturalWidth, img.naturalHeight);"),
        ("        img.crossOrigin = 'anonymous';\n        img.src = url;", "        loadReaderPageImageSource(img, url);"),
    )),
    ("src/features/reader/settings/screens/GlobalReaderSettings.tsx", (("import { useAppTitle } from '@/features/navigation-bar/hooks/useAppTitle.ts';", "import { useAppTitle } from '@/features/navigation-bar/hooks/useAppTitle.ts';\nimport { ReaderSettingTab } from '@/features/reader/settings/ReaderSettings.constants.tsx';"), ("useState(0)", "useState<number>(ReaderSettingTab.BEHAVIOUR)"))),
    ("src/features/metadata/Metadata.constants.ts", (
        ("import { DEFAULT_CATEGORY_METADATA } from '@/features/category/services/CategoryMetadata.ts';", "import { DEFAULT_CATEGORY_METADATA } from '@/features/category/services/CategoryMetadata.ts';\nimport { sanitizeMangaFilter } from '@/host/ReaderFilterTypes.ts';\nimport { sanitizeBubbleSettings, type BubbleMagnifierSettings } from '@/host/BubbleDetectorTypes.ts';\nimport { convertBubbleMagnifierMeta, convertCustomFilterMeta } from '@/host/patches/ReaderSettingsHostPatch.tsx';"),
        ("    shouldEnterFullscreen: {\n        convert: convertToBoolean,\n    },\n", ""),
        ("        convert: convertToObject<ReaderCustomFilter>,", "        convert: (v: string, d: ReaderCustomFilter) => convertCustomFilterMeta(v, d, convertToObject),"),
        ("                    alpha: coerceIn(value.rgba.value.alpha, CUSTOM_FILTER.rgba.alpha.min, CUSTOM_FILTER.rgba.alpha.max),\n                },\n            },\n        }),", "                    alpha: coerceIn(value.rgba.value.alpha, CUSTOM_FILTER.rgba.alpha.min, CUSTOM_FILTER.rgba.alpha.max),\n                },\n            },\n            mangaFilter: sanitizeMangaFilter(value.mangaFilter),\n        }),"),
        ("    shouldSkipDupChapters: {\n        convert: convertToBoolean,\n    },", "    bubbleMagnifier: { convert: (v: string, d: BubbleMagnifierSettings) => convertBubbleMagnifierMeta(v, d, convertToObject), toConstrainedValue: sanitizeBubbleSettings },\n    shouldSkipDupChapters: { convert: convertToBoolean },"),
    )),
    ("src/features/reader/settings/ReaderSettingsMetadata.ts", (("    autoScroll: JSON.stringify(settings.autoScroll),\n    safeAreaInset: JSON.stringify(settings.autoScroll),\n});", "    autoScroll: JSON.stringify(settings.autoScroll),\n    bubbleMagnifier: JSON.stringify(settings.bubbleMagnifier ?? DEFAULT_READER_SETTINGS.bubbleMagnifier),\n    safeAreaInset: JSON.stringify(settings.autoScroll),\n});"),)),
    ("src/features/reader/services/ReaderService.ts", (
        ("import { useNavigate } from 'react-router-dom';\n", ""),
        ("import { ReaderExitMode, ReaderOverlayMode, ReadingDirection, ReadingMode } from '@/features/reader/Reader.types.ts';", "import { ReaderOverlayMode, ReadingDirection, ReadingMode } from '@/features/reader/Reader.types.ts';"),
        ("import {\n    DEFAULT_READER_SETTINGS,\n    GLOBAL_READER_SETTING_KEYS,\n} from '@/features/reader/settings/ReaderSettings.constants.tsx';", "import { GLOBAL_READER_SETTING_KEYS } from '@/features/reader/settings/ReaderSettings.constants.tsx';"),
        ("import { READER_REGEX, useBackButton } from '@/base/hooks/useBackButton.ts';\n", ""),
        ("import { getReaderSettings } from '@/features/reader/settings/ReaderSettingsMetadata.ts';\n", ""),
        ("import { UrlUtil } from '@/lib/UrlUtil.ts';", "import { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';\nimport { navigateToReaderChapterPreserveSearch } from '@/host/patches/ReaderRoutingAndThemePatch.ts';"),
        ("    static navigateToChapter(chapter: ChapterMangaInfo & ChapterSourceOrderInfo, state?: RouteStateReader): void {\n        ReactRouter.navigate(AppRoutes.reader.path(chapter.mangaId, chapter.sourceOrder), {\n            replace: true,\n            state,\n        });\n    }", "    static navigateToChapter(chapter: ChapterMangaInfo & ChapterSourceOrderInfo, state?: RouteStateReader): void {\n        navigateToReaderChapterPreserveSearch((to, opts) => ReactRouter.navigate(to, opts), chapter.mangaId, chapter.sourceOrder, { replace: true, state });\n    }"),
        ("    static exitFullscreen(", "    static async openReader(", "    static exitFullscreen(): void { if (document.fullscreenElement === document.documentElement && typeof document.exitFullscreen === 'function') document.exitFullscreen().catch(defaultPromiseErrorHandler('ReaderService::exitFullscreen')); }\n    static enterFullscreen(): void { if (document.fullscreenEnabled && typeof document.documentElement.requestFullscreen === 'function') document.documentElement.requestFullscreen().catch(defaultPromiseErrorHandler('ReaderService::enterFullscreen')); }\n\n"),
        ("\n\n        const shouldEnterFullscreen = await", "\n    }\n\n    static downloadAhead(", ""),
        ("        const overlayMode = useReaderSettingsStore('overlayMode');\n\n        const isAutoModeSelected", "        const overlayMode = useReaderSettingsStore('overlayMode');\n        return ReaderService.resolveOverlayMode(overlayMode, isTouchDevice);\n    }\n    static resolveOverlayMode(overlayMode: ReaderOverlayMode, isTouchDevice: boolean) {\n        const isAutoModeSelected"),
        ("    static useExit(): () => void {", "\n}\n", "    static useExit(): () => void { return useCallback(() => { const { manga } = getReaderStore(); void KomgaHostBridge.exitToPrevious(manga ? KomgaHostBridge.getSeriesIdForManga(manga.id) : undefined); }, []); }"),
    )),
    ("src/features/reader/screens/Reader.tsx", (
        ("import { useReaderResetStates }", "import { ReaderService } from '@/features/reader/services/ReaderService.ts';\nimport { resolveReaderParams } from '@/host/patches/ReaderRoutingAndThemePatch.ts';\nimport { useReaderResetStates }"),
        ("import { ReaderAutoScroll } from '@/features/reader/auto-scroll/ReaderAutoScroll.tsx';", "import { ReaderAutoScroll } from '@/features/reader/auto-scroll/ReaderAutoScroll.tsx';\nimport { ReaderBubbleMagnifier } from '@/host/ReaderBubbleMagnifier.tsx';\nimport { ReaderFreeLoupe } from '@/host/ReaderFreeLoupe.tsx';\nimport { ReaderProgressConflictBanner } from '@/host/ReaderProgressConflictBanner.tsx';"),
        ("    const { chapterSourceOrder: paramChapterSourceOrder, mangaId: paramMangaId } = useParams<{", "\n\n    const mangaResponse", "    const { mangaId, chapterSourceOrder } = resolveReaderParams(useParams());"),
        ("const { mangaChapters, initialChapter,", "const { initialChapter,"),
        ("        'mangaChapters',\n", ""),
        ("        chapterSourceOrder,\n        mangaChapters,\n", "        chapterSourceOrder,\n"),
        ("        invertColors: state.customFilter.invert,\n        applySepia: state.customFilter.sepia,\n        applyGrayscale: state.customFilter.grayscale,", "        invertColors: state.customFilter.value.invert,\n        applySepia: state.customFilter.value.sepia,\n        applyGrayscale: state.customFilter.value.grayscale,"),
        ("    useReaderResetStates();", "    useEffect(() => () => ReaderService.exitFullscreen(), []);\n    useReaderResetStates();"),
        ("        mangaResponse.loading ||\n        (chaptersResponse.loading && chaptersResponse.dataState !== 'complete') ||\n        defaultSettingsResponse.loading;", "        (mangaResponse.loading && manga?.id !== mangaId) || (chaptersResponse.loading && currentChapter?.mangaId !== mangaId);"),
        ("    if (error) {", "    if (error && (!manga || !currentChapter || !areSettingsSet)) {"),
        ("                    placeItems: 'center',\n                }}\n            >\n                <LoadingPlaceholder />", "                    placeItems: 'center', bgcolor: '#000',\n                }}\n            >\n                <LoadingPlaceholder />"),
        ("            <ReaderRGBAFilter />\n            <ReaderAutoScroll />", "            <ReaderRGBAFilter />\n            <ReaderAutoScroll />\n            <ReaderBubbleMagnifier scrollElementRef={scrollElementRef} />\n            <ReaderFreeLoupe scrollElementRef={scrollElementRef} />\n            <ReaderProgressConflictBanner />"),
    )),
    ("src/features/reader/filters/ReaderRGBAFilter.tsx", (("    } = useReaderSettingsStore((state) => state.customFilter.rgba);", "    } = useReaderSettingsStore((state) => state.customFilter.value.rgba);"),)),
    ("src/features/reader/viewer/components/ReaderTransitionPage.tsx", (
        ("import { Link } from 'react-router-dom';\n", "import { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';\nimport { getSeriesLinkHref, handleSeriesExitClick } from '@/host/patches/ReaderRoutingAndThemePatch.ts';\n"),
        ("import { useBackButton } from '@/base/hooks/useBackButton.ts';\n", "import { ReaderService } from '@/features/reader/services/ReaderService.ts';\n"),
        ("import { AppRoutes } from '@/base/AppRoute.constants.ts';\n", ""),
        ("    const manga = useReaderStore('manga');", "    const manga = useReaderStore('manga');\n    const seriesId = manga ? KomgaHostBridge.getSeriesIdForManga(manga.id) : undefined;"),
        ("            const handleBack = useBackButton();", "            const handleBack = ReaderService.useExit();"),
        ("                        <Button\n                            sx={{ flexGrow: 1 }}\n                            component={Link}\n                            onClick={(e) => {\n                                e.stopPropagation();\n                            }}\n                            variant=\"contained\"\n                            to={AppRoutes.manga.path(manga?.id ?? -1)}\n                        >", "                        <Button sx={{ flexGrow: 1 }} href={getSeriesLinkHref(seriesId)} onClick={(e) => handleSeriesExitClick(e, seriesId, true)} variant=\"contained\">"),
    )),
    ("src/features/reader/viewer/ReaderViewer.tsx", (
        ("import { useLocation } from 'react-router-dom';", "import { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';\nimport { attachReaderTouchSwipe, isSwipePagedReadingMode } from '@/host/ReaderSwipeGesture.ts';\nimport { consumeBubbleClick } from '@/host/BubbleInteraction.ts';\nimport { useReaderSettingsReturnAndResume } from '@/host/patches/ReaderViewerHostPatch.tsx';"),
        ("import type { RouteStateReader } from '@/features/reader/Reader.types.ts';\n", ""),
        ("import { STABLE_EMPTY_OBJECT } from '@/base/Base.constants.ts';\n", ""),
        ("import { coerceIn, noOp }", "import { noOp }"),
        ("    getReaderAutoScrollStore,\n    getReaderStore,", "    getReaderAutoScrollStore,\n    getReaderSettingsStore,\n    getReaderStore,"),
        ("        customFilter: state.customFilter,", "        customFilter: state.customFilter.value,"),
        ("    useEffect(() => getReaderAutoScrollStore().setScrollRef(scrollElementRef.current), []);", "    useEffect(() => getReaderAutoScrollStore().setScrollRef(scrollElementRef.current), []);\n    useEffect(() => { const scrollElement = scrollElementRef.current; return scrollElement && isSwipePagedReadingMode(readingMode) ? attachReaderTouchSwipe(scrollElement, { getReadingMode: () => getReaderSettingsStore().readingMode.value, getReadingDirection: () => getReaderSettingsStore().readingDirection.value, onSwipe: (logicalDirection) => ReaderControls.openPage(logicalDirection, 'ltr') }) : () => {}; }, [readingMode]);"),
        ("    const { resumeMode = ReaderResumeMode.START } = useLocation<RouteStateReader>().state ?? STABLE_EMPTY_OBJECT;", "    const { resumeMode, settingsReturnPage } = useReaderSettingsReturnAndResume(isCurrentChapterReady, currentChapter);"),
        ("            onClick={(e) => !isDragging && ReaderControls.handleClick(scrollElementRef.current, e)}", "            onClick={(e) => !isDragging && !consumeBubbleClick(e.nativeEvent) && ReaderControls.handleClick(scrollElementRef.current, e)}"),
        ("                return (\n                    <ReaderChapterViewer", "                const returnPageIndex = isInitialChapter && settingsReturnPage?.chapterId === chapter.id ? settingsReturnPage.pageIndex : undefined;\n                return (\n                    <ReaderChapterViewer"),
        ("lastPageRead={coerceIn(chapter.lastPageRead, 0, chapter.pageCount - 1)}", "lastPageRead={returnPageIndex ?? KomgaHostBridge.getLivePage(chapter.id) ?? chapter.lastPageRead}"),
        ("                        resumeMode={getReaderChapterViewResumeMode(", "                        resumeMode={returnPageIndex !== undefined ? ReaderResumeMode.LAST_READ : getReaderChapterViewResumeMode("),
    )),
    ("src/features/reader/services/ReaderControls.ts", (
        ("import { Chapters } from '@/features/chapter/services/Chapters.ts';", "import { Chapters } from '@/features/chapter/services/Chapters.ts';\nimport { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';"),
        ("    getReaderChapterFromCache,\n", ""),
        ("    private updateCurrentPageTimeout: NodeJS.Timeout | undefined;\n\n", ""),
        ("        const updateChapter = ReaderService.useUpdateChapter();\n", ""),
        ("            (pageIndex, debounceChapterUpdate = true, endReached = false) => {", "            (pageIndex, _debounceChapterUpdate = true, endReached = false) => {"),
        ("                const { currentChapter, chapters, previousChapter, nextChapter, visibleChapters } =", "                const { currentChapter, chapters, previousChapter, nextChapter, visibleChapters, isCurrentChapterReady } ="),
        ("                if (!currentChapter) {\n                    return;\n                }\n\n                const nextChapters", "                if (!currentChapter || !isCurrentChapterReady) return;\n                KomgaHostBridge.recordViewportPage(currentChapter.id, pageIndex, endReached);\n                const nextChapters"),
        ("\n\n                const handleCurrentPageIndexChange = ", "            },\n            [downloadAheadLimit],", "\n"),
    )),
    ("src/features/reader/hooks/useReaderSetChaptersState.ts", (
        ("    const locationState = useLocation<RouteStateReader>().state;", "    const { state: locationState, search, hash } = useLocation<RouteStateReader>();"),
        ("            navigate('', {", "            navigate({ search, hash }, {"),
        ("(newMangaChapters[newMangaChapters.length - chapterSourceOrder] ?? null)", "newMangaChapters.find((chapter) => chapter.sourceOrder === chapterSourceOrder)"),
        ("filterChapters(mangaChapters ?? newMangaChapters,", "filterChapters(newMangaChapters,"),
        ("                mangaChapters: prevState.mangaChapters ?? newMangaChapters,", "                mangaChapters: newMangaChapters,"),
        ("    mangaChapters: ReaderStateChapters['mangaChapters'],\n", ""),
    )),
    ("src/features/reader/viewer/hooks/useReaderSetPagesState.ts", (
        ("import { UrlUtil } from '@/lib/UrlUtil.ts';", "import { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';\nimport { buildChapterPageUrls } from '@/host/patches/ReaderRoutingAndThemePatch.ts';"),
        ("        const newPages = tmpPages.map((page) =>\n            UrlUtil.addParams(page, { sourceId: getReaderStore().manga?.sourceId }),\n        );", "        const newPages = buildChapterPageUrls(tmpPages, getReaderStore().manga?.sourceId);"),
        ("        setCurrentPageIndex(initialReaderPageIndex);", "        if (isCurrentChapter) KomgaHostBridge.setLivePage(pagesPayload.chapter.id, initialReaderPageIndex);\n        setCurrentPageIndex(initialReaderPageIndex);"),
    )),
    ("src/features/reader/hooks/useReaderShowSettingPreviewOnChange.ts", (("        const didReadingModeChange = JSON.stringify(readingMode) !== JSON.stringify(previousReadingMode.current);", "        if (isInitialPreview.current) { previousReadingMode.current = readingMode; previousTapZoneLayout.current = tapZoneLayout; previousTapZoneInvertMode.current = tapZoneInvertMode; isInitialPreview.current = false; return; }\n        const didReadingModeChange = JSON.stringify(readingMode) !== JSON.stringify(previousReadingMode.current);"),)),
    ("src/features/reader/viewer/ReaderChapterViewer.tsx", (
        ("import { LoadingPlaceholder } from '@/base/components/feedback/LoadingPlaceholder.tsx';", "import { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';\nimport { BookIndexProgress } from '@/host/StreamingLoadStatus.tsx';\nimport { ChapterEPUBErrorOverlay, useAutoWebtoonRatioProbe } from '@/host/patches/ReaderViewerHostPatch.tsx';"),
        ("    const onLoad = useMemo(", "    const handlePageImageLoad = useAutoWebtoonRatioProbe(chapterId, totalPages, isCurrentChapterRef);\n    const onLoad = useMemo("),
        ("                readingMode,\n            ),\n        [actualPages, readingMode],", "                readingMode,\n                handlePageImageLoad,\n            ),\n        [actualPages, readingMode, handlePageImageLoad],"),
        ("    if (pagesResponse.error) {\n        if (shouldHideChapter) {\n            return null;\n        }", "    if (pagesResponse.error) {\n        if (shouldHideChapter) return null;\n        const epubError = KomgaHostBridge.getChapterEPUBError(chapterId, pagesResponse.error);\n        if (epubError) return <ChapterEPUBErrorOverlay chapterId={chapterId} error={epubError} />;"),
        ("                <LoadingPlaceholder />", "                <BookIndexProgress bookId={KomgaHostBridge.getBookIdForChapter(chapterId)} />"),
    )),
    ("src/lib/Queue.ts", (("    isProcessing(key: string): boolean {\n        return !this.pendingKeyToFnMap.has(key);\n    }", "    isProcessing(key: string): boolean { return !this.pendingKeyToFnMap.has(key); }\n    updatePriority(key: Key, priority: QueuePriority): void { if (this.pendingKeyToPriorityMap.has(key)) this.pendingKeyToPriorityMap.set(key, priority); }"),)),
    ("src/lib/SourceAwareQueue.ts", (("    isProcessing(sourceId: string | null, key: string): boolean {\n        const queue = this.getQueueFor(sourceId);\n\n        return queue.isProcessing(key);\n    }", "    isProcessing(sourceId: string | null, key: string): boolean { return this.getQueueFor(sourceId).isProcessing(key); }\n    updatePriority(sourceId: string | null, key: string, priority: QueuePriority): void { this.getQueueFor(sourceId).updatePriority(key, priority); }"),)),
    ("src/lib/requests/RequestManager.ts", (
        ("import { AuthManager } from '@/features/authentication/AuthManager.ts';", "import { AuthManager } from '@/features/authentication/AuthManager.ts';\nimport { ImageSingleflight } from '@/host/ImageSingleflight.ts';\nimport { KomgaHostBridge } from '@/host/KomgaHostBridge.ts';\nimport { fetchImageBlobWithWarmPage } from '@/host/patches/ReaderRoutingAndThemePatch.ts';"),
        ("export type ImageRequest = { response: Promise<string>; cleanup: () => void; fromCache: boolean } & AbortableRequest;", "export type ImageRequest = { response: Promise<string>; cleanup: () => void; fromCache: boolean; updatePriority?: (priority: QueuePriority) => void } & AbortableRequest;"),
        ("    private readonly imageQueue: SourceAwareQueue;", "    private readonly imageQueue: SourceAwareQueue;\n    private readonly imageSingleflight = new ImageSingleflight();"),
        ("        let objectUrl: string = '';", "        let objectUrl: string = '';\n        let disposed = false;"),
        ("    private async fetchImageViaFetchApi(\n        url: string,\n        { priority, shouldDecode, disableCors, ignoreQueue }: ImageRequestOptions = {},\n    )", "    private async fetchImageViaFetchApi(url: string, { priority, shouldDecode, disableCors, ignoreQueue }: ImageRequestOptions = {}, warmPage?: Promise<Blob | null>)"),
        ("            () =>\n                this.restClient\n                    .fetcher(url,", "\n            priority,", "            () => fetchImageBlobWithWarmPage(url, signal, () => disposed, (u) => { objectUrl = u; }, (u, o) => this.restClient.fetcher(u, o), (u) => this.optionallyDecodeImage(u, shouldDecode, disableCors), warmPage),"),
        ("            cleanup: () => {},\n            fromCache: !!fromCache,\n        };", "            cleanup: () => {}, fromCache: !!fromCache, updatePriority: (p: QueuePriority) => this.imageQueue.updatePriority(this.getSourceIdFromUrl(url), key, p),\n        };"),
        ("            cleanup: () => URL.revokeObjectURL(objectUrl),\n            fromCache: !!fromCache,\n        };", "            cleanup: () => { disposed = true; URL.revokeObjectURL(objectUrl); }, fromCache: !!fromCache, updatePriority: (p: QueuePriority) => this.imageQueue.updatePriority(this.getSourceIdFromUrl(url), key, p),\n        };"),
        ("        if (finalOptions.useFetchApi) {\n            return this.fetchImageViaFetchApi(url, { ...finalOptions, shouldDecode });\n        }\n\n        return this.fetchImageViaTag(url, { ...finalOptions, shouldDecode });", "        return this.imageSingleflight.request(url, { priority: options.priority, shouldDecode, disableCors: finalOptions.disableCors, useFetchApi: Boolean(finalOptions.useFetchApi) }, () => { const w = KomgaHostBridge.getWarmedPage(url); return w || finalOptions.useFetchApi ? this.fetchImageViaFetchApi(url, { ...finalOptions, shouldDecode }, w) : this.fetchImageViaTag(url, { ...finalOptions, shouldDecode }); }, shouldDecode ? (u) => this.optionallyDecodeImage(u, true, finalOptions.disableCors) : undefined);"),
    )),
    ("src/features/reader/services/ReaderAutoCropService.ts", (
        ("import { useEffect, useState } from 'react';", "\nconst MAX_DETECTION_DIMENSION", "import { createReaderAutoCropHost } from '@/host/patches/ReaderAutoCropPatch.ts';\n"),
        ("const cropCache = new Map<string, string>();\nconst pendingPromises = new Map<string, ControlledPromise<string>>();\n", ""),
        ("interface LoadedImage {\n    img: HTMLImageElement;\n    cleanup: () => void;\n}\n\n", ""),
        ("const loadImage = async (imageSrc: string): Promise<LoadedImage> => {", "\n    return (isCurrentCrop ? croppedSrc : cachedUrl) ?? src;\n};", "export const { clearReaderAutoCropCache, useReaderAutoCropState, useReaderAutoCrop } = createReaderAutoCropHost({ maxCacheSize: MAX_CROP_CACHE_SIZE, getDetectionDimensions, createDownscaledImageData, detectCropBounds, scaleBoundsToOriginal, generateCroppedBlob });"),
        ("});\n    return (isCurrentCrop ? croppedSrc : cachedUrl) ?? src;\n};", "});"),
    )),
    ("src/features/reader/viewer/components/ReaderPage.tsx", (
        ("import { useReaderAutoCrop } from '@/features/reader/services/ReaderAutoCropService.ts';", "import { useReaderPageHost } from '@/host/patches/ReaderPageHostHook.ts';"),
        ("import { useReaderScrollbarStore, useReaderSettingsStore } from '@/features/reader/stores/ReaderStore.ts';", "import { useReaderScrollbarStore } from '@/features/reader/stores/ReaderStore.ts';"),
        ("                case 'rgba':\n                    return '';", "                case 'rgba':\n                case 'mangaFilter':\n                    return '';"),
        ("    const { src } = props;\n    const shouldCropBorders = useReaderSettingsStore((state) => state.shouldCropBorders.value);\n    const autoCroppedSrc = useReaderAutoCrop(src, Boolean(shouldCropBorders && (shouldLoad || isLoaded)));", "    const { src } = props;"),
        ("    const updateRef = useCallback((element: HTMLElement | null) => setRef?.(pagesIndex, element), [pagesIndex, setRef]);", "    const updateRef = useCallback((element: HTMLElement | null) => setRef?.(pagesIndex, element), [pagesIndex, setRef]);\n    const host = useReaderPageHost({ src, display, shouldLoad, isLoaded, isPrimaryPage, doublePage, priority: props.priority, customFilter, pageScaleMode, readingMode, readerWidth, shouldStretchPage, safeAreaInset, readerNavBarWidth, scrollbar, updateRef });"),
        ("            src={autoCroppedSrc ?? src}", "            src={host.baseSrc} overrideSrc={host.overrideSrc} onSourceDimensions={host.handleSourceDimensions} dataPageIndex={pageIndex} dataPageSrc={src} dataHasInvert={Boolean(customFilter.invert)} dataHasAdvancedFilter={host.advancedFilterEnabled} dataBubbleEnabled={host.bubbleEnabled} dataCustomFilter={customFilter}"),
        ("            ref={updateRef}", "            ref={host.composedImgRef}"),
        ("                backgroundColor: 'background.paper',", "                backgroundColor: 'transparent',"),
        ("                filter: getCustomFilterString(customFilter),", "                filter: host.overrideSrc ? '' : getCustomFilterString(customFilter), imageRendering: host.pixelated ? 'pixelated' : undefined,"),
        ("                userSelect: 'none',", "                userSelect: 'none', WebkitTouchCallout: 'none',"),
    )),
    ("src/features/reader/overlay/ReaderOverlay.types.ts", (("    openSettings: () => void;", "    openSettings: (tab?: number) => void;"),)),
    ("src/features/reader/overlay/ReaderOverlay.tsx", (
        ("import { useReaderOverlayStore } from '@/features/reader/stores/ReaderStore.ts';", "import { useReaderOverlayStore } from '@/features/reader/stores/ReaderStore.ts';\nimport { ReaderSettingTab } from '@/features/reader/settings/ReaderSettings.constants.tsx';"),
        ("    const [areSettingsOpen, setAreSettingsOpen] = useState(false);", "    const [areSettingsOpen, setAreSettingsOpen] = useState(false);\n    const [settingsInitialTab, setSettingsInitialTab] = useState<number>(ReaderSettingTab.LAYOUT);\n    const openSettings = useCallback((tab?: number) => { setSettingsInitialTab(tab ?? ReaderSettingTab.LAYOUT); setAreSettingsOpen(true); }, []);"),
        ("<ReaderNavBarDesktop isVisible={isVisible} openSettings={() => setAreSettingsOpen(true)} />", "<ReaderNavBarDesktop isVisible={isVisible} openSettings={openSettings} />"),
        ("                        openSettings={() => setAreSettingsOpen(true)}", "                        openSettings={openSettings}"),
        ("            <ReaderSettings isOpen={areSettingsOpen} close={() => setAreSettingsOpen(false)} />", "            <ReaderSettings isOpen={areSettingsOpen} close={() => setAreSettingsOpen(false)} initialTab={settingsInitialTab} />"),
    )),
    ("src/features/reader/overlay/navigation/mobile/ReaderBottomBarMobile.tsx", (
        ('                                <IconButton onClick={openSettings} color="inherit">', '                                <IconButton onClick={() => openSettings()} color="inherit">'),
        ("                        <ReaderBottomBarMobileQuickSettings />", "                        <ReaderBottomBarMobileQuickSettings openSettings={openSettings} />"),
    )),
    ("src/features/reader/overlay/navigation/desktop/quick-settings/ReaderNavBarDesktopQuickSettings.tsx", (
        ("import { useReaderSettingsStore } from '@/features/reader/stores/ReaderStore.ts';", "import { useReaderSettingsStore } from '@/features/reader/stores/ReaderStore.ts';\nimport { ReaderQuickControlsHost } from '@/host/patches/ReaderSettingsHostPatch.tsx';"),
        ("    const { readingMode, shouldOffsetDoubleSpreads, pageScaleMode, shouldStretchPage, readingDirection, autoScroll } =", "    const { readingMode, shouldOffsetDoubleSpreads, pageScaleMode, shouldStretchPage, readingDirection, autoScroll, customFilter, bubbleMagnifier } ="),
        ("            'autoScroll',\n        );", "            'autoScroll', 'customFilter', 'bubbleMagnifier',\n        );"),
        ("            <ReaderNavBarDesktopAutoScroll\n                autoScroll={autoScroll}\n                setAutoScroll={(...args) => ReaderService.updateSetting('autoScroll', ...args)}\n            />", "            <ReaderNavBarDesktopAutoScroll autoScroll={autoScroll} setAutoScroll={(...args) => ReaderService.updateSetting('autoScroll', ...args)} />\n            <ReaderQuickControlsHost customFilter={customFilter.value} bubbleMagnifier={bubbleMagnifier.value} openSettings={openSettings} />"),
    )),
    ("src/features/reader/overlay/navigation/mobile/quick-settings/ReaderBottomBarMobileQuickSettings.tsx", (
        ("import { DefaultSettingFootnote } from '@/features/reader/settings/components/DefaultSettingFootnote.tsx';", "import { DefaultSettingFootnote } from '@/features/reader/settings/components/DefaultSettingFootnote.tsx';\nimport type { ReaderBottomBarMobileProps } from '@/features/reader/overlay/ReaderOverlay.types.ts';\nimport { ReaderQuickControlsHost } from '@/host/patches/ReaderSettingsHostPatch.tsx';"),
        ("const BaseReaderBottomBarMobileQuickSettings = () => {", "const BaseReaderBottomBarMobileQuickSettings = ({ openSettings }: Pick<ReaderBottomBarMobileProps, 'openSettings'>) => {"),
        ("    const { readingMode, readingDirection, autoScroll } = useReaderSettingsStore(\n        'readingMode',\n        'readingDirection',\n        'autoScroll',\n    );", "    const { readingMode, readingDirection, autoScroll, customFilter, bubbleMagnifier } = useReaderSettingsStore('readingMode', 'readingDirection', 'autoScroll', 'customFilter', 'bubbleMagnifier');"),
        ("            <ReaderSettingAutoScroll\n                autoScroll={autoScroll}\n                setAutoScroll={(...args) => ReaderService.updateSetting('autoScroll', ...args)}\n            />", "            <ReaderSettingAutoScroll autoScroll={autoScroll} setAutoScroll={(...args) => ReaderService.updateSetting('autoScroll', ...args)} />\n            <ReaderQuickControlsHost customFilter={customFilter.value} bubbleMagnifier={bubbleMagnifier.value} openSettings={openSettings} />"),
    )),
    ("src/features/reader/hotkeys/settings/components/ReaderSettingHotkey.tsx", (("    [ReaderHotkey.EXIT_READER]: msg`Exit reader`,", "    [ReaderHotkey.EXIT_READER]: msg`Exit reader`,\n    [ReaderHotkey.MAGNIFY_BUBBLE]: msg`Magnify bubble`,"),)),
    ("src/features/reader/hotkeys/ReaderHotkeys.tsx", (
        ("import { ReaderControls } from '@/features/reader/services/ReaderControls.ts';", "import { ReaderControls } from '@/features/reader/services/ReaderControls.ts';\nimport { toggleBubbleAtViewportCenter } from '@/host/BubbleInteraction.ts';"),
        ("    useHotkeys(hotkeys[ReaderHotkey.EXIT_READER], exitReader, [exitReader]);", "    useHotkeys(hotkeys[ReaderHotkey.EXIT_READER], exitReader, [exitReader]);\n    useHotkeys(hotkeys[ReaderHotkey.MAGNIFY_BUBBLE], () => toggleBubbleAtViewportCenter(), {});"),
    )),
)


def copy_host_assets(reader_dir: Path, host_src_dir: Path, root: Path, dry_run: bool) -> None:
    patches_dir, ui_dir = host_src_dir / "patches", reader_dir.parent.parent / "internal/httpserver/static/ui"
    required = [
        *(host_src_dir / n for n in HOST_MODULES), *(patches_dir / n for n in OVERRIDE_FILES), *(patches_dir / n for n in PATCH_HOOK_MODULES),
        host_src_dir / "KomgaReaderApp.tsx", host_src_dir / "reader-compat-polyfill.js", host_src_dir / "reader-theme.js",
        reader_dir / "public/models/bubble_micro_unet_v2.mabm", reader_dir / "public/models/bubble_core.wasm",
        ui_dir / "mangaalpha-icon.png", ui_dir / "mangaalpha-icon-dark.png",
    ]
    for path in required:
        if not path.is_file():
            raise RuntimeError(f"Missing required host asset: {path}")
    if dry_run:
        return
    target_host, target_patches, target_models = root / "src/host", root / "src/host/patches", root / "public/models"
    target_patches.mkdir(parents=True, exist_ok=True)
    target_models.mkdir(parents=True, exist_ok=True)
    for name in HOST_MODULES:
        shutil.copy2(host_src_dir / name, target_host / name)
    for pf in sorted(p for p in patches_dir.iterdir() if p.is_file()):
        dest = (root / OVERRIDE_FILES[pf.name]) if pf.name in OVERRIDE_FILES else (target_patches / pf.name)
        dest.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(pf, dest)
    shutil.copy2(host_src_dir / "KomgaReaderApp.tsx", root / "src/App.tsx")
    for name in ("bubble_micro_unet_v2.mabm", "bubble_core.wasm"):
        shutil.copy2(reader_dir / "public/models" / name, target_models / name)
    for icon in ("mangaalpha-icon.png", "mangaalpha-icon-dark.png"):
        shutil.copyfile(ui_dir / icon, root / "public" / icon)


def patch_metadata_and_catalogs(session: PatchSession, host_src_dir: Path) -> None:
    pkg = json.loads(session.read("package.json"))
    pkg.pop("engines", None)
    pkg["scripts"]["build"] = "node --import tsx tools/scripts/setupEnvFiles.ts && tsc --noEmit && vite build"
    pkg["scripts"]["prepare"] = "node -e ''"
    session.write("package.json", json.dumps(pkg, indent=2) + "\n")
    # INVARIANT(§6.1, §6.7, §6.9): inline reader-compat-polyfill.js (< 1.8 KB) in <head> before ES modules.
    compat_polyfill = (host_src_dir / "reader-compat-polyfill.js").read_text(encoding="utf-8").strip()
    theme_script = (host_src_dir / "reader-theme.js").read_text(encoding="utf-8")
    head_style = 'html { color-scheme: light; } html[data-reader-theme="dark"] { color-scheme: dark; } html:has(#root:empty) { background: Canvas; color: CanvasText; } html[data-reader-canvas]:has(#root:empty) { background: #000; } body { margin: 0; }'
    session.replace_exact("index.html", "<html>", '<html lang="zh-CN">')
    session.replace_exact("index.html", "<title>Suwayomi</title>", "<title>阅读器 · MangaAlpha</title>")
    session.replace_exact("index.html", '<link rel="icon" type="image/png" href="/favicon-96x96.png" sizes="96x96" />\n        <link rel="icon" type="image/svg+xml" href="/favicon.svg" />\n        <link rel="shortcut icon" href="/favicon.ico" />', f'<link id="app-favicon" rel="icon" type="image/png" href="/mangaalpha-icon.png" />\n        <script>{compat_polyfill}</script>\n        <style>{head_style}</style>\n        <script>\n{theme_script}        </script>')
    html_text = session.read("index.html")
    bg_start = html_text.index("        <script>\n            const backgroundColor =")
    session.anchors_checked += 1
    session.write("index.html", html_text[:bg_start] + html_text[html_text.index("        </script>\n", bg_start) + len("        </script>\n"):])
    zh_rel = "src/i18n/locales/zh-Hans.po"
    zh_text = session.read(zh_rel)
    if 'msgid "Crop borders"' not in zh_text:
        zh_text = zh_text.rstrip() + '\n\n#: src/features/reader/settings/layout/ReaderLayoutSettings.tsx\nmsgid "Crop borders"\nmsgstr "自动裁切白边"\n'
    for old, new, tr in (("Briefly show current mode when reader is opened or mode got changed", "Show a preview when switching reading modes", "切换阅读模式时显示预览"), ("Briefly show tap zone layout preview when reader is opened or layout got changed", "Show a preview when switching tap zone layouts", "切换触控区域时显示预览")):
        s = zh_text.index(f'msgid "{old}"\n')
        zh_text = zh_text[:s] + f'msgid "{new}"\nmsgstr "{tr}"' + zh_text[zh_text.index("\n\n", s):]
        session.anchors_checked += 1
    session.write(zh_rel, zh_text)
    custom_tr = {"zh-Hans": (("Bubble", "气泡"), ("Magnify bubble", "气泡放大"), ("Works only over HTTPS or when accessing locally.", "仅在 HTTPS 或本地访问环境下生效"), ("Read in fullscreen", "全屏阅读")), "zh-Hant": (("Bubble", "氣泡"), ("Magnify bubble", "氣泡放大"), ("Works only over HTTPS or when accessing locally.", "僅在 HTTPS 或本地存取環境下生效"), ("Read in fullscreen", "全螢幕閱讀"))}
    catalogs = session.list_po_files()
    if not catalogs:
        raise SystemExit("no .po catalogs found under src/i18n/locales")
    for rel in catalogs:
        text, translations = session.read(rel), dict(custom_tr.get(Path(rel).stem, ()))
        text = text if not text or text.endswith("\n") else text + "\n"
        for msgid in ("Bubble", "Magnify bubble", "Crop borders", "Show a preview when switching reading modes", "Show a preview when switching tap zone layouts", "Works only over HTTPS or when accessing locally.", "Read in fullscreen"):
            if f'msgid "{msgid}"' not in text:
                text += f'\nmsgid "{msgid}"\nmsgstr "{translations.get(msgid, msgid)}"\n'
        session.write(rel, text)


def resolve_host_dirs(raw: Path) -> tuple[Path, Path]:
    if (raw / "host").is_dir():
        return raw, raw / "host"
    if (raw / "KomgaHostBridge.ts").is_file() and (raw.parent / "public").is_dir():
        return raw.parent, raw
    raise SystemExit(f"Invalid host_dir (expected web/reader or web/reader/host): {raw}")


def main() -> None:
    t0, args, dry_run = time.perf_counter(), sys.argv[1:], False
    if args and args[0] == "--verify-anchors-only":
        dry_run, args = True, args[1:]
    if len(args) != 2:
        raise SystemExit("Usage: apply-host.py [--verify-anchors-only] <host_dir> <suwayomi_src_root>")
    reader_dir, host_src_dir = resolve_host_dirs(Path(args[0]).resolve())
    root = Path(args[1]).resolve()
    copy_host_assets(reader_dir, host_src_dir, root, dry_run)
    session = PatchSession(root, dry_run)
    patch_metadata_and_catalogs(session, host_src_dir)
    for rel, ops in PATCHES:
        for op in ops:
            session.replace_exact(rel, op[0], op[1]) if len(op) == 2 else session.replace_section(rel, op[0], op[1], op[2])
    session.flush()
    if dry_run:
        print(f"OK: verified {session.anchors_checked} anchors across {len(PATCHES)} files in {(time.perf_counter() - t0) * 1000:.1f}ms (read-only)")


if __name__ == "__main__":
    main()
