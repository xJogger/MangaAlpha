'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');
const {
  repo,
  readerBrowser,
  readerNavHarness,
} = require('./helpers/reader-settings-test-helpers.cjs');

const readerApp = fs.readFileSync(path.join(repo, 'web/reader/host/KomgaReaderApp.tsx'), 'utf8');
const themeBootstrap = fs.readFileSync(path.join(repo, 'web/reader/host/reader-theme.js'), 'utf8');
const readerDist = path.join(repo, 'internal/httpserver/static/reader_dist');
const buildScript = fs.readFileSync(path.join(repo, 'scripts/build-reader.sh'), 'utf8');
const upstreamCommit = buildScript.match(/^UPSTREAM_COMMIT="([a-f0-9]+)"$/m)[1];
const readerBuild = path.join(
  process.env.FK115_READER_CACHE_DIR || path.join(repo, '.cache/suwayomi-webui'),
  `work-${upstreamCommit}`,
);
const builtReaderOnly = fs.existsSync(path.join(readerDist, 'index.html')) && fs.existsSync(readerBuild)
  ? false
  : 'requires bash scripts/build-reader.sh';

// ---------------------------------------------------------------------------
// 1. Reader Theme, Global Settings Surfaces, Built Toolbars & Bundle Hygiene
// ---------------------------------------------------------------------------

test('reader theme follows the bookshelf preference and responds to system and storage changes', () => {
  const script = new vm.Script(themeBootstrap);

  function openPage(pathname, preference, prefersDark) {
    const window = new EventTarget();
    window.location = { pathname };
    const media = Object.assign(new EventTarget(), { matches: prefersDark });
    window.matchMedia = (query) => {
      assert.equal(query, '(prefers-color-scheme: dark)');
      return media;
    };
    const dataset = {};
    const favicon = {};
    const document = {
      documentElement: { dataset },
      getElementById: (id) => {
        assert.equal(id, 'app-favicon');
        return favicon;
      },
    };
    const localStorage = {
      getItem: (key) => {
        assert.equal(key, 'fk115_theme_mode');
        return preference;
      },
    };
    const modeChanges = [];
    window.addEventListener('reader-theme-change', () => modeChanges.push(dataset.readerThemeMode));
    script.runInNewContext({ window, document, localStorage, Event });

    return {
      dataset,
      favicon,
      modeChanges,
      setColorScheme(dark) {
        media.matches = dark;
        media.dispatchEvent(new Event('change'));
      },
      setPreference(value, key = 'fk115_theme_mode') {
        preference = value;
        window.dispatchEvent(Object.assign(new Event('storage'), { key }));
      },
    };
  }

  const settingsPath = '/reader/settings/reader';
  const page = openPage(settingsPath, 'light', true);
  assert.deepEqual(page.dataset, { readerThemeMode: 'light', readerTheme: 'light' });
  assert.equal(page.favicon.href, '/reader/mangaalpha-icon.png');
  page.setPreference('dark', 'unrelated');
  assert.equal(page.dataset.readerThemeMode, 'light');
  page.setPreference('dark');
  page.setColorScheme(false);
  assert.deepEqual(page.dataset, { readerThemeMode: 'dark', readerTheme: 'dark' });
  assert.equal(page.favicon.href, '/reader/mangaalpha-icon-dark.png');
  page.setPreference('auto');
  assert.deepEqual(page.dataset, { readerThemeMode: 'system', readerTheme: 'light' });
  page.setColorScheme(true);
  assert.deepEqual(page.dataset, { readerThemeMode: 'system', readerTheme: 'dark' });
  page.setPreference(null, null);
  assert.deepEqual(page.modeChanges, ['light', 'dark', 'system']);
  assert.deepEqual(openPage(settingsPath, null, false).dataset, { readerThemeMode: 'system', readerTheme: 'light' });
  assert.equal(openPage('/reader/series/example/book/volume', 'light', false).dataset.readerCanvas, '');
  assert.equal(openPage('/reader/manga/1/chapter/1', 'light', false).dataset.readerCanvas, '');
});

test('global reader settings use themed surfaces and return to the originating page', () => {
  const page = readerApp.slice(
    readerApp.indexOf('const GlobalReaderSettingsPage'),
    readerApp.indexOf('const KomgaSeriesBookReader'),
  );
  assert.match(readerApp, /path=\{AppRoutes\.settings\.children\.reader\.path\} element=\{<GlobalReaderSettingsPage \/>\}/);
  assert.match(readerApp, /bgcolor: isSettingsPage \? 'background\.default' : '#000'/);
  assert.match(page, /<Box component="main"[^>]*minHeight: '100dvh'[^>]*width: '100%'[^>]*bgcolor: 'background\.default', color: 'text\.primary'/);
  assert.match(page, /bgcolor: 'background\.paper', color: 'text\.primary'/);
  assert.equal((page.match(/<Button color="inherit"/g) || []).length, 2);
  assert.match(page, /const fromReader = state\?\.fromReader === true/);
  assert.match(page, /const fromAccount = searchParams\.get\('from'\) === 'account'/);
  assert.match(page, /\{fromReader \? \([\s\S]+?onClick=\{\(\) => navigate\(-1\)\}[\s\S]+?返回阅读[\s\S]+?\) : \([\s\S]+?href=\{fromAccount \? '\/account' : '\/'\}/);
  assert.match(page, /\{fromAccount \? '返回账号设置' : '返回书架'\}/);
});

test('built settings share the reader theme and reserve fullscreen for the reading dialog', { skip: builtReaderOnly }, () => {
  const read = (file) => fs.readFileSync(path.join(readerBuild, 'src/features', file), 'utf8');
  const settings = (file) => read(`reader/settings/${file}`);
  const theme = read('theme/AppThemeContext.tsx');
  assert.match(theme, /const themeMode = useSyncExternalStore\(subscribeToShelfTheme, getShelfThemeMode\)/);
  assert.match(theme, /createAndSetTheme\(\s+themeMode,/);
  assert.match(theme, /MediaQuery\.listenToSystemThemeChange\(setSystemThemeMode\)/);
  const themeCreator = read('theme/services/ThemeCreator.ts');
  const routingThemePatch = fs.readFileSync(path.join(readerBuild, 'src/host/patches/ReaderRoutingAndThemePatch.ts'), 'utf8');
  assert.match(themeCreator, /resolveSingleColorSchemeThemeOptions\(createAppColorTheme/);
  assert.match(routingThemePatch, /const \{ colorSchemes, \.\.\.baseTheme \} = appColorTheme/);
  assert.match(routingThemePatch, /const palette = \{ .* mode \}/);
  assert.match(themeCreator, /deepmerge\(themeOptions, \{/);
  const tabs = settings('components/ReaderSettingsTabs.tsx');
  assert.match(tabs, /resolveOverlayMode\(settings\.overlayMode, isTouchDevice\)/);
  assert.match(tabs, /<ReaderGeneralSettings\s+overlayMode=\{overlayMode\}/);
  assert.match(tabs, /isGlobalPage=\{!!areDefaultSettings\}/);
  assert.match(tabs, /bgcolor: 'background\.paper',\s+color: 'text\.primary'/);
  assert.match(tabs, /bgcolor: 'background\.default', color: 'text\.primary'/);
  assert.match(settings('screens/GlobalReaderSettings.tsx'), /<ReaderSettingsTabs[\s\S]+?areDefaultSettings/);

  const behavior = settings('behaviour/ReaderBehaviourSettings.tsx');
  assert.doesNotMatch(behavior, /ReaderSettingExitMode|settings\.(?:exitMode|shouldInformAboutScanlatorChange|shouldSkipDupChapters|shouldSkipFilteredChapters|shouldInformAboutMissingChapter)\b/);
  assert.match(behavior, /Show a preview when switching reading modes/);
  assert.match(behavior, /Show a preview when switching tap zone layouts/);
  assert.match(behavior, /Works only over HTTPS or when accessing locally/);
  const general = settings('general/ReaderGeneralSettings.tsx');
  assert.match(general, /\{!isGlobalPage && <ReaderFullscreenSetting \/>\}/);
  assert.match(general, /fullscreenchange/);
  assert.match(general, /typeof document\.documentElement\.requestFullscreen === 'function'/);
  assert.doesNotMatch(general, /updateSetting\('shouldEnterFullscreen'/);
  assert.doesNotMatch(read('reader/services/ReaderService.ts'), /shouldEnterFullscreen/);
  assert.match(read('reader/screens/Reader.tsx'), /useEffect\(\(\) => \(\) => ReaderService\.exitFullscreen\(\), \[\]\)/);

  const constants = settings('ReaderSettings.constants.tsx');
  assert.match(constants, /\bprogressBarPosition:\s*ProgressBarPosition\.BOTTOM,/);
  assert.match(constants, /\breadingDirection:\s*ReadingDirection\.RTL,/);
  const progressPosSetting = read('reader/overlay/progress-bar/settings/components/ReaderSettingProgressBarPosition.tsx');
  assert.match(progressPosSetting, /ProgressBarPosition\.AUTO/);
  assert.match(progressPosSetting, /ProgressBarPosition\.BOTTOM/);
  assert.match(progressPosSetting, /ProgressBarPosition\.LEFT/);
  assert.match(progressPosSetting, /ProgressBarPosition\.RIGHT/);

  const readerTypes = read('reader/Reader.types.ts');
  assert.match(readerTypes, /enum ReadingDirection \{\s*LTR,\s*RTL,\s*\}/);
  assert.match(readerTypes, /enum ReadingMode \{\s*SINGLE_PAGE,\s*DOUBLE_PAGE,\s*CONTINUOUS_VERTICAL,\s*CONTINUOUS_HORIZONTAL,\s*WEBTOON,\s*\}/);
  const viewer = read('reader/viewer/ReaderViewer.tsx');
  assert.match(viewer, /attachReaderTouchSwipe\(scrollElement,/);
  assert.match(viewer, /isSwipePagedReadingMode\(readingMode\)/);
  assert.match(viewer, /ReaderControls\.openPage\(logicalDirection,\s*'ltr'\)/);
});

test('built reader toolbars retain one share action and the works-page link on each layout', { skip: builtReaderOnly }, () => {
  const overlay = path.join(readerBuild, 'src/features/reader/overlay');
  const desktop = fs.readFileSync(path.join(overlay, 'navigation/desktop/components/ReaderNavBarDesktopActions.tsx'), 'utf8');
  const mobile = fs.readFileSync(path.join(overlay, 'mobile/ReaderOverlayHeaderMobile.tsx'), 'utf8');
  for (const toolbar of [desktop, mobile]) {
    assert.doesNotMatch(toolbar, /DownloadButton|DeleteIcon|ReaderLibraryButton|ReaderBookmarkButton|Open in WebView|getWebviewUrl/);
    assert.equal(toolbar.match(/t`Share`/g)?.length, 1);
    assert.equal(toolbar.match(/t`Open in browser`/g)?.length, 1);
    assert.match(toolbar, /href=\{realUrl \?\? ''\}/);
    assert.match(toolbar, /new URL\(realUrl, window\.location\.origin\)\.href/);
  }
  assert.match(desktop, /Retry errored pages/);
});

test('reader bundle boots with the correct canvas and ships without external font or CDN assets', { skip: builtReaderOnly }, () => {
  const index = fs.readFileSync(path.join(readerDist, 'index.html'), 'utf8');
  assert.ok(index.includes(themeBootstrap.trim()));
  assert.match(index, /html\[data-reader-theme="dark"\]\s*\{ color-scheme: dark; \}/);
  assert.match(index, /html:has\(#root:empty\)\s*\{ background: Canvas; color: CanvasText; \}/);
  assert.match(index, /html\[data-reader-canvas\]:has\(#root:empty\)\s*\{ background: #000; \}/);
  assert.doesNotMatch(index, /theme_background|<(?:link|script)\b[^>]*(?:href|src)=["'](?:https?:)?\/\//i);

  const assets = path.join(readerDist, 'assets');
  const files = fs.readdirSync(assets);
  assert.ok(files.some((file) => file.endsWith('.js')));
  const chineseCatalog = files.find((file) => /^zh-Hans-.*\.js$/.test(file));
  assert.ok(chineseCatalog);
  const translations = fs.readFileSync(path.join(assets, chineseCatalog), 'utf8');
  for (const text of [
    '切换阅读模式时显示预览',
    '切换触控区域时显示预览',
    '仅在 HTTPS 或本地访问环境下生效',
    '全屏阅读',
  ]) {
    assert.ok(translations.includes(text), text);
  }
  for (const file of files.filter((name) => /\.(?:css|js)$/.test(name))) {
    const content = fs.readFileSync(path.join(assets, file), 'utf8');
    assert.doesNotMatch(content, /fonts\.(?:googleapis|gstatic)\.com|(?:cdn\.jsdelivr\.net|cdnjs\.cloudflare\.com|unpkg\.com)\//i, file);
    if (file.endsWith('.css')) assert.doesNotMatch(content, /url\(\s*(['"]?)(?:https?:)?\/\//i, file);
  }
});

// ---------------------------------------------------------------------------
// 2. Reading Direction Controls, EPUB Hints & Swipe / Progress Bar Defaults
// ---------------------------------------------------------------------------

test('series reading directions distinguish vertical from webtoon and suppress inference for explicit paged directions', async () => {
  const { openReader, server } = readerBrowser();
  const { bridge } = openReader();
  for (const [direction, force, suppress] of [
    ['', false, false],
    ['LEFT_TO_RIGHT', false, true],
    ['RIGHT_TO_LEFT', false, true],
    ['VERTICAL', false, true],
    ['WEBTOON', true, false],
  ]) {
    server.seriesMetadata = { readingDirection: direction, readingDirectionLock: false, tags: ['long strip'] };
    const { mangaId } = await bridge.prepareEntry('example', 'book');
    const policy = bridge.getSeriesAutoWebtoonPolicy(mangaId);
    assert.equal(policy.readingDirection, direction);
    assert.equal(policy.forceWebtoon, force, direction);
    assert.equal(policy.suppressAutoWebtoon, suppress, direction);
  }
});

test('reader patch defaults progressBarPosition to BOTTOM and integrates touch swipe handler', () => {
  const applyHost = fs.readFileSync(path.join(repo, 'web/reader/apply-host.py'), 'utf8');
  assert.match(applyHost, /"    progressBarPosition: ProgressBarPosition\.AUTO,"/);
  assert.match(applyHost, /"    progressBarPosition: ProgressBarPosition\.BOTTOM,"/);
  assert.match(applyHost, /ReaderSwipeGesture\.ts/);
  assert.match(applyHost, /ReaderControls\.openPage\(logicalDirection,\s*'ltr'\)/);
});

test('EPUB 422 errors are captured cleanly, warmInitialPage settles on 422, and skip-next jumps past consecutive reflow volumes', async () => {
  const hHeaders = { 'X-FK115-User-Id': 'reader' };
  const books = {
    B1: { id: 'B1', seriesId: 'S1', name: 'Vol 01.cbz', readerSourceOrder: 1, epubLayout: '', media: { pagesCount: 10 }, metadata: { title: 'Vol 01' } },
    B2: { id: 'B2', seriesId: 'S1', name: 'Vol 02 小说.epub', readerSourceOrder: 2, epubLayout: 'unknown', fileDownloadUrl: '/api/v1/books/B2/file', media: { pagesCount: 0 }, metadata: { title: 'Vol 02 小说' } },
    B3: { id: 'B3', seriesId: 'S1', name: 'Vol 03 番外.epub', readerSourceOrder: 3, epubLayout: 'reflow', fileDownloadUrl: '/api/v1/books/B3/file', media: { pagesCount: 0 }, metadata: { title: 'Vol 03 番外' } },
    B4: { id: 'B4', seriesId: 'S1', name: 'Vol 04.cbz', readerSourceOrder: 4, epubLayout: '', media: { pagesCount: 18 }, metadata: { title: 'Vol 04' } },
  };
  const nextMap = { B1: books.B2, B2: books.B3, B3: books.B4 };
  const h = readerNavHarness({
    referrer: 'https://alpha.test/series/S1',
    historyLength: 2,
    fetch: async (url) => {
      if (url === '/api/v2/users/me') return Response.json({ id: 'reader' }, { headers: hHeaders });
      if (url === '/api/v1/client-settings/user/list') return Response.json({}, { headers: hHeaders });
      if (url === '/api/v1/series/S1') return Response.json({ id: 'S1', name: 'Mixed', booksCount: 4, metadata: { title: 'Mixed' } }, { headers: hHeaders });
      if (url.startsWith('/api/v1/series/S1/books?')) return Response.json({ content: Object.values(books) }, { headers: hHeaders });
      const bookMatch = url.match(/^\/api\/v1\/books\/([^/?]+)$/);
      if (bookMatch && books[bookMatch[1]]) return Response.json(books[bookMatch[1]], { headers: hHeaders });
      const nextMatch = url.match(/^\/api\/v1\/books\/([^/?]+)\/next$/);
      if (nextMatch) {
        return nextMap[nextMatch[1]]
          ? Response.json(nextMap[nextMatch[1]], { headers: hHeaders })
          : new Response(null, { status: 404, headers: hHeaders });
      }
      if (url === '/api/v1/books/B2/pages' || url.startsWith('/api/v1/books/B2/pages/1')) {
        return Response.json({
          error: 'EPUB_REFLOW_UNSUPPORTED',
          code: 'EPUB_REFLOW_UNSUPPORTED',
          message: 'reflow epub unsupported',
          fileDownloadUrl: '/api/v1/books/B2/file',
        }, { status: 422, headers: hHeaders });
      }
      return new Response(null, { status: 404, headers: hHeaders });
    },
  });

  const { mangaId } = await h.bridge.prepareEntry('S1', 'B2', 1, false);
  const { chapters } = await h.bridge.executeOperation('GET_CHAPTERS_READER', { mangaId });
  const b2Chapter = chapters.nodes.find((c) => c.sourceOrder === 2);
  assert.ok(b2Chapter);

  await assert.rejects(
    h.bridge.executeOperation('GET_CHAPTER_PAGES_FETCH', { input: { chapterId: b2Chapter.id } }),
    (err) => err.status === 422 && err.code === 'EPUB_REFLOW_UNSUPPORTED',
  );
  const epubErr = h.bridge.getChapterEPUBError(b2Chapter.id);
  assert.deepEqual({ ...epubErr }, {
    code: 'EPUB_REFLOW_UNSUPPORTED',
    bookId: 'B2',
    seriesId: 'S1',
    bookName: 'Vol 02 小说',
    message: 'reflow epub unsupported',
    fileDownloadUrl: '/api/v1/books/B2/file',
  });
  assert.equal(h.bridge.getWarmedPage('/api/v1/books/B2/pages/1'), undefined, 'warmInitialPage cleared after 422');

  const nextTarget = await h.bridge.findNextReadableChapter(b2Chapter.id);
  assert.ok(nextTarget);
  assert.equal(nextTarget.bookId, 'B4', 'skips consecutive reflow B3 and lands on comic B4');
  assert.equal(nextTarget.sourceOrder, 4);
});

test('EPUB per-volume readingDirectionHint respects series lock priority and updates reactively on cold /pages header without persisting series override', async () => {
  const hHeaders = { 'X-FK115-User-Id': 'reader' };
  let seriesMeta = { readingDirection: '', readingDirectionLock: false };
  const h = readerNavHarness({
    referrer: 'https://alpha.test/series/S1',
    historyLength: 2,
    fetch: async (url, init) => {
      if (url === '/api/v2/users/me') return Response.json({ id: 'reader' }, { headers: hHeaders });
      if (url === '/api/v1/client-settings/user/list') return Response.json({}, { headers: hHeaders });
      if (url === '/api/v1/series/S1') return Response.json({ id: 'S1', name: 'EPUB Series', booksCount: 2, metadata: seriesMeta }, { headers: hHeaders });
      if (url.startsWith('/api/v1/series/S1/books?')) {
        return Response.json({
          content: [
            { id: 'B1', seriesId: 'S1', name: 'Vol 1.epub', readerSourceOrder: 1, epubLayout: 'unknown', readingDirectionHint: '' },
            { id: 'B2', seriesId: 'S1', name: 'Vol 2.epub', readerSourceOrder: 2, epubLayout: 'comic', readingDirectionHint: 'ltr' },
          ],
        }, { headers: hHeaders });
      }
      if (url === '/api/v1/books/B1') {
        return Response.json({ id: 'B1', seriesId: 'S1', name: 'Vol 1.epub', readerSourceOrder: 1, epubLayout: 'unknown', readingDirectionHint: '' }, { headers: hHeaders });
      }
      if (url === '/api/v1/books/B1/pages') {
        return Response.json([{ number: 1 }, { number: 2 }], {
          headers: { ...hHeaders, 'X-FK115-Reading-Direction': 'rtl' },
        });
      }
      if (url === '/api/v1/books/B1/next') {
        return Response.json({ id: 'B2', seriesId: 'S1', name: 'Vol 2.epub', readerSourceOrder: 2, epubLayout: 'comic', readingDirectionHint: 'ltr' }, { headers: hHeaders });
      }
      if (url === '/api/v1/client-settings/user') {
        assert.fail(`unexpected client-settings write: ${init?.method}`);
      }
      return new Response(null, { status: 404, headers: hHeaders });
    },
  });

  let notifications = 0;
  const unsub = h.bridge.subscribeChapterDirection(() => { notifications += 1; });
  const { mangaId } = await h.bridge.prepareEntry('S1', 'B1', 1, false);
  await new Promise((r) => setTimeout(r, 30));
  const { chapters } = await h.bridge.executeOperation('GET_CHAPTERS_READER', { mangaId });
  const c1 = chapters.nodes.find((c) => c.sourceOrder === 1);
  const c2 = chapters.nodes.find((c) => c.sourceOrder === 2);
  await h.bridge.executeOperation('GET_CHAPTER_PAGES_FETCH', { input: { chapterId: c1.id } });

  assert.ok(notifications >= 1, 'cold /pages header notifies direction subscribers');
  assert.equal(h.bridge.getChapterReadingDirectionHint(c1.id), 'rtl');
  assert.equal(h.bridge.resolveEffectiveReadingDirection(mangaId, c1.id), 'RIGHT_TO_LEFT');
  assert.equal(h.bridge.resolveEffectiveReadingDirection(mangaId, c2.id), 'LEFT_TO_RIGHT');

  // Locked series metadata direction beats volume hint
  seriesMeta = { readingDirection: 'LEFT_TO_RIGHT', readingDirectionLock: true };
  await h.bridge.prepareEntry('S1', 'B1', 1, false);
  assert.equal(h.bridge.resolveEffectiveReadingDirection(mangaId, c1.id), 'LEFT_TO_RIGHT');
  unsub();
});

test('built reader integrates EPUBUnsupportedCard and reactive per-chapter reading direction', { skip: builtReaderOnly }, () => {
  const viewer = fs.readFileSync(path.join(readerBuild, 'src/features/reader/viewer/ReaderChapterViewer.tsx'), 'utf8');
  const viewerPatch = fs.readFileSync(path.join(readerBuild, 'src/host/patches/ReaderViewerHostPatch.tsx'), 'utf8');
  assert.match(viewer, /ChapterEPUBErrorOverlay/);
  assert.match(viewerPatch, /EPUBUnsupportedCard/);
  assert.match(viewer, /KomgaHostBridge\.getChapterEPUBError\(chapterId, pagesResponse\.error\)/);
  const settingsHook = fs.readFileSync(path.join(readerBuild, 'src/features/reader/hooks/useReaderSetSettingsState.ts'), 'utf8');
  const settingsPatch = fs.readFileSync(path.join(readerBuild, 'src/host/patches/ReaderSettingsHostPatch.tsx'), 'utf8');
  assert.match(settingsHook, /KomgaHostBridge\.subscribeChapterDirection/);
  assert.match(settingsPatch, /KomgaHostBridge\.resolveEffectiveReadingDirection/);
});

// ---------------------------------------------------------------------------
// 3. Reader Exit Navigation Stack, #hash Recovery & Canonical Route Mapping
// ---------------------------------------------------------------------------

test('reader exit returns to the entry origin with a single history go', async () => {
  for (const origin of ['/series/S1', '/eink/series/S1', '/', '/history', '/book/B1']) {
    const exitPrevious = readerNavHarness({
      referrer: `https://alpha.test${origin}`,
      historyLength: 3,
    });
    exitPrevious.bridge.currentUserId = 'reader';
    exitPrevious.bridge.activeSeriesId = 'S1';
    await exitPrevious.bridge.exitToPrevious('S1');
    assert.deepEqual(exitPrevious.historyCalls, [-1], origin);
    assert.deepEqual(exitPrevious.replaced, [], origin);
    assert.deepEqual(exitPrevious.assigned, [], origin);
  }

  const sameSeries = readerNavHarness({ referrer: 'https://alpha.test/series/S1', historyLength: 3 });
  sameSeries.bridge.currentUserId = 'reader';
  await sameSeries.bridge.exitToSeries('S1');
  assert.deepEqual(sameSeries.historyCalls, [-1]);
  assert.deepEqual(sameSeries.replaced, []);

  for (const origin of ['/eink/series/S1', '/', '/history', '/book/B1']) {
    const otherEntry = readerNavHarness({ referrer: `https://alpha.test${origin}`, historyLength: 3 });
    otherEntry.bridge.currentUserId = 'reader';
    await otherEntry.bridge.exitToSeries('S1');
    assert.deepEqual(otherEntry.historyCalls, [], origin);
    assert.deepEqual(otherEntry.replaced, ['/series/S1'], origin);
    assert.deepEqual(otherEntry.assigned, [], origin);
  }
});

test('reader exit falls back to replace for new tabs, direct entries and external referrers', async () => {
  const newTab = readerNavHarness({ referrer: 'https://alpha.test/series/S1', historyLength: 1 });
  newTab.bridge.currentUserId = 'reader';
  await newTab.bridge.exitToPrevious('S1');
  assert.deepEqual(newTab.historyCalls, []);
  assert.deepEqual(newTab.replaced, ['/series/S1']);

  for (const referrer of ['', 'https://other.example/x']) {
    const direct = readerNavHarness({
      referrer,
      historyLength: 3,
      storedEntry: { pathname: '/series/OLD', href: '/series/OLD' },
    });
    direct.bridge.currentUserId = 'reader';
    assert.equal(direct.bridge.getEntryOrigin(), null);
    assert.equal(direct.storage.has('fk115_reader_entry_origin_v1'), false);
    await direct.bridge.exitToPrevious('S1');
    assert.deepEqual(direct.historyCalls, []);
    assert.deepEqual(direct.replaced, ['/series/S1']);
  }
});

test('reader reload restores the stored entry origin and nested reader routes step back twice', async () => {
  const reload = readerNavHarness({
    navType: 'reload',
    historyLength: 3,
    storedEntry: { pathname: '/series/S1', href: '/series/S1?page=2' },
  });
  reload.bridge.currentUserId = 'reader';
  const restoredOrigin = reload.bridge.getEntryOrigin();
  assert.equal(restoredOrigin.pathname, '/series/S1');
  assert.equal(restoredOrigin.href, '/series/S1?page=2');
  await reload.bridge.exitToPrevious('S1');
  assert.deepEqual(reload.historyCalls, [-1]);

  const nested = readerNavHarness({
    referrer: 'https://alpha.test/series/S1',
    historyLength: 4,
    historyState: { idx: 1 },
  });
  nested.bridge.currentUserId = 'reader';
  await nested.bridge.exitToPrevious('S1');
  assert.deepEqual(nested.historyCalls, [-2]);
  assert.deepEqual(nested.replaced, []);
});

test('reader exit ignores repeated clicks until pageshow unlocks it', async () => {
  const harness = readerNavHarness({ referrer: 'https://alpha.test/series/S1', historyLength: 3 });
  harness.bridge.currentUserId = 'reader';
  const first = harness.bridge.exitToPrevious('S1');
  const second = harness.bridge.exitToPrevious('S1');
  await Promise.all([first, second]);
  assert.deepEqual(harness.historyCalls, [-1]);
  harness.window.dispatchEvent(Object.assign(new Event('pageshow'), { persisted: true }));
  await harness.bridge.exitToPrevious('S1');
  assert.deepEqual(harness.historyCalls, [-1, -1]);
});

test('reader exit skips #hash reader entries through the Navigation API', async () => {
  const navigation = {
    currentEntry: { index: 2, url: 'https://alpha.test/reader/series/S1/book/B1#page-3' },
    entries: () => ([
      { url: 'https://alpha.test/series/S1' },
      { url: 'https://alpha.test/reader/series/S1/book/B1#page-2' },
      { url: 'https://alpha.test/reader/series/S1/book/B1#page-3' },
    ]),
  };
  const harness = readerNavHarness({
    referrer: 'https://alpha.test/series/S1',
    historyLength: 3,
    navigation,
    hash: '#page-3',
  });
  harness.bridge.currentUserId = 'reader';
  await harness.bridge.exitToPrevious('S1');
  assert.deepEqual(harness.historyCalls, [-2]);
  assert.deepEqual(harness.replaced, []);
});

test('reader exit replaces when the Navigation API target is cross-origin, login or setup', async () => {
  for (const blocked of [
    'https://other.example/series/S1',
    'https://alpha.test/login',
    'https://alpha.test/setup',
  ]) {
    const navigation = {
      currentEntry: { index: 2, url: 'https://alpha.test/reader/series/S1/book/B1' },
      entries: () => ([
        { url: blocked },
        { url: 'https://alpha.test/reader/series/S1/book/B1' },
        { url: 'https://alpha.test/reader/series/S1/book/B1' },
      ]),
    };
    const harness = readerNavHarness({
      referrer: 'https://alpha.test/series/S1',
      historyLength: 3,
      navigation,
    });
    harness.bridge.currentUserId = 'reader';
    await harness.bridge.exitToPrevious('S1');
    assert.deepEqual(harness.historyCalls, [], blocked);
    assert.deepEqual(harness.replaced, ['/series/S1'], blocked);
  }
});

test('reader exit from a new-tab stack top replaces without a permanent lock', async () => {
  const navigation = {
    currentEntry: { index: 0, url: 'https://alpha.test/reader/settings/reader' },
    entries: () => ([{ url: 'https://alpha.test/reader/settings/reader' }]),
  };
  const harness = readerNavHarness({
    referrer: 'https://alpha.test/series/S1',
    pathname: '/reader/settings/reader',
    historyLength: 2,
    navigation,
  });
  harness.bridge.currentUserId = 'reader';
  await harness.bridge.exitToPrevious('S1');
  assert.deepEqual(harness.historyCalls, []);
  assert.deepEqual(harness.replaced, ['/series/S1']);
  await new Promise((resolve) => setTimeout(resolve, 350));
  await harness.bridge.exitToPrevious('S1');
  assert.deepEqual(harness.replaced, ['/series/S1', '/series/S1'], 'the exit unlocks once the replace settles');
});

test('reader exit downgrades to replace when history.go only pops same-document #hash entries', async () => {
  const harness = readerNavHarness({
    referrer: 'https://alpha.test/series/S1',
    historyLength: 3,
  });
  harness.bridge.currentUserId = 'reader';
  // Simulate a fragment navigation: a fresh same-document entry carries no state.
  harness.history.state = null;
  harness.window.dispatchEvent(new Event('hashchange'));
  await harness.bridge.exitToPrevious('S1');
  assert.deepEqual(harness.historyCalls, [-2], 'the #hash step is included in the traversal');
  assert.deepEqual(harness.replaced, []);
  harness.window.dispatchEvent(new Event('popstate'));
  assert.deepEqual(harness.replaced, ['/series/S1'], 'still on /reader after the pop, so replace instead');
  assert.deepEqual(harness.assigned, []);
  await new Promise((resolve) => setTimeout(resolve, 350));
  await harness.bridge.exitToPrevious('S1');
  assert.deepEqual(harness.historyCalls, [-2, -2], 'the downgrade must not lock future exits');
});

test('reader exit unlocks after a cancelled beforeunload instead of navigating twice', async () => {
  const harness = readerNavHarness({ referrer: 'https://alpha.test/series/S1', historyLength: 3 });
  harness.bridge.currentUserId = 'reader';
  await harness.bridge.exitToPrevious('S1');
  assert.deepEqual(harness.historyCalls, [-1]);
  harness.window.dispatchEvent(new Event('beforeunload'));
  await new Promise((resolve) => setTimeout(resolve, 200));
  assert.deepEqual(harness.replaced, [], 'a user-cancelled unload never force-navigates');
  await harness.bridge.exitToPrevious('S1');
  assert.deepEqual(harness.historyCalls, [-1, -1]);
});

test('standalone settings exit reuses the entry history only for the matching page', () => {
  const fromAccount = readerNavHarness({ referrer: 'https://alpha.test/account', historyLength: 2 });
  fromAccount.bridge.currentUserId = 'reader';
  fromAccount.bridge.exitFromStandaloneSettings('/account');
  assert.deepEqual(fromAccount.historyCalls, [-1]);
  assert.deepEqual(fromAccount.replaced, []);

  const direct = readerNavHarness({ historyLength: 1 });
  direct.bridge.currentUserId = 'reader';
  direct.bridge.exitFromStandaloneSettings('/account');
  assert.deepEqual(direct.historyCalls, []);
  assert.deepEqual(direct.replaced, ['/account']);
});

test('reader source avoids assign-based exits and patches every upstream exit surface', () => {
  const applyHost = fs.readFileSync(path.join(repo, 'web/reader/apply-host.py'), 'utf8');
  const routingPatch = fs.readFileSync(path.join(repo, 'web/reader/host/patches/ReaderRoutingAndThemePatch.ts'), 'utf8');
  assert.doesNotMatch(readerApp, /window\.location\.assign\(/);
  assert.doesNotMatch(applyHost, /window\.location\.assign\(/);
  assert.doesNotMatch(routingPatch, /window\.location\.assign\(/);
  assert.match(applyHost, /ReaderNavBarDesktopMetadata\.tsx/);
  assert.match(applyHost, /ReaderOverlayHeaderMobile\.tsx/);
  assert.match(applyHost, /ReaderTransitionPage\.tsx/);
  assert.match(applyHost, /const handleBack = ReaderService\.useExit\(\);/);
  assert.match(applyHost, /void KomgaHostBridge\.exitToPrevious\(/);
  assert.match(routingPatch, /void KomgaHostBridge\.exitToSeries\(seriesId\);/);
});

test('returning manually from #hash to an untagged React Router entry resets hashDepth', async () => {
  const harness = readerNavHarness({
    historyState: { idx: 0 },
    historyLength: 3,
    referrer: 'https://alpha.test/series/S1',
  });
  harness.window.location.hash = '#panel';
  harness.window.history.state = null;
  harness.window.dispatchEvent(new Event('hashchange'));

  harness.window.location.hash = '';
  harness.window.history.state = { idx: 0 };
  harness.window.dispatchEvent(new Event('hashchange'));
  harness.window.dispatchEvent(new Event('popstate'));

  await harness.bridge.exitToPrevious('S1');
  assert.deepEqual(harness.historyCalls, [-1]);
  assert.deepEqual(harness.replaced, []);
});

test('reader bridge keeps series map strictly in memory, cleans legacy localStorage keys, and canonicalizes legacy long IDs', async () => {
  const hHeaders = { 'X-FK115-User-Id': 'reader' };
  const canonicalSid = '0TSIDSERIES01';
  const canonicalBid = '0TSIDBOOK0001';
  const legacySid = 'legacy_series_long_id';
  const legacyBid = 'legacy_book_long_id';
  const h = readerNavHarness({
    pathname: `/reader/series/${legacySid}/book/${legacyBid}`,
    localStorageEntries: [
      ['fk115_reader_series_map_v2', JSON.stringify({ legacy: 99 })],
      ['fk115_reader_series_map_v2:u:reader', JSON.stringify({ legacy: 42 })],
    ],
    fetch: async (url, init) => {
      if (url === '/api/v2/users/me') return Response.json({ id: 'reader' }, { headers: hHeaders });
      if (url === '/api/v1/client-settings/user/list') return Response.json({}, { headers: hHeaders });
      if (url === `/api/v1/series/${legacySid}`) {
        return Response.json({ id: canonicalSid, name: 'Canonical Series', booksCount: 1, metadata: { title: 'Canonical Series' } }, { headers: hHeaders });
      }
      if (url === `/api/v1/books/${legacyBid}`) {
        return Response.json({
          id: canonicalBid,
          seriesId: canonicalSid,
          name: 'Vol 01',
          readerSourceOrder: 2,
          media: { pagesCount: 10 },
          metadata: { title: 'Vol 01' },
        }, { headers: hHeaders });
      }
      if (url === `/api/v1/books/${legacyBid}/pages`) {
        return Response.json([{ number: 1 }, { number: 2 }, { number: 3 }], { headers: hHeaders });
      }
      if (url.startsWith(`/api/v1/books/${legacyBid}/pages/3`)) {
        return new Response(new Blob(['img']), { status: 200, headers: hHeaders });
      }
      if (url === `/api/v1/books/${canonicalBid}/read-progress` && init?.method === 'PATCH') {
        return new Response(null, { status: 503, headers: hHeaders });
      }
      return new Response(null, { status: 404, headers: hHeaders });
    },
  });

  // Constructor immediately cleans up legacy persisted series map keys.
  assert.equal(h.localStorageStore.has('fk115_reader_series_map_v2'), false);
  assert.equal(h.localStorageStore.has('fk115_reader_series_map_v2:u:reader'), false);

  const entry = await h.bridge.prepareEntry(legacySid, legacyBid, 3, false);
  assert.equal(entry.canonicalSeriesId, canonicalSid);
  assert.equal(entry.canonicalBookId, canonicalBid);
  assert.equal(entry.sourceOrder, 2);
  assert.ok(entry.mangaId > 0);

  // Zero fk115_reader_series_map_v2 persistence after prepareEntry.
  for (const key of h.localStorageStore.keys()) {
    assert.equal(key.startsWith('fk115_reader_series_map_v2'), false, `unexpected persisted series map key: ${key}`);
  }

  // O(1) bidirectional memory route helpers resolve both canonical and legacy aliases.
  assert.deepEqual({ ...h.bridge.resolveMemoryIds(canonicalSid, canonicalBid) }, {
    mangaId: entry.mangaId,
    chapterSourceOrder: 2,
  });
  assert.deepEqual({ ...h.bridge.resolveMemoryIds(legacySid, legacyBid) }, {
    mangaId: entry.mangaId,
    chapterSourceOrder: 2,
  });
  assert.deepEqual({ ...h.bridge.resolveBookRoute(entry.mangaId, 2) }, {
    seriesId: canonicalSid,
    bookId: canonicalBid,
  });
  assert.equal(h.bridge.resolveBookRoute(9999, 1), null);
  assert.equal(h.bridge.resolveMemoryIds('missing', 'missing'), null);

  // entryPages and warmPage are aligned to canonicalBookId.
  const warmed = h.bridge.getWarmedPage(`/api/v1/books/${canonicalBid}/pages/3`);
  assert.ok(warmed, 'warmPage pathname must align to canonicalBookId');
  const pagesPayload = await h.bridge.executeOperation('GET_CHAPTER_PAGES_FETCH', {
    input: { chapterId: h.bridge.activeChapterId },
  });
  assert.equal(pagesPayload.fetchChapterPages.pages.length, 3);
  assert.equal(
    h.fetchUrls.filter((u) => u.endsWith('/pages')).length,
    1,
    'entryPages re-keying must prevent duplicate /pages fetch on legacy entry ID',
  );

  // Pending progress in localStorage is keyed strictly by canonicalBookId with canonicalSeriesId.
  h.bridge.recordViewportPage(h.bridge.activeChapterId, 1, false);
  h.bridge.flushAllProgress(false);
  await new Promise((r) => setTimeout(r, 20));
  const pendingMap = JSON.parse(h.localStorageStore.get('fk115_reader_pending_progress_v1:reader') || '{}');
  assert.equal(Object.keys(pendingMap).includes(legacyBid), false);
  assert.equal(pendingMap[canonicalBid]?.bookId, canonicalBid);
  assert.equal(pendingMap[canonicalBid]?.seriesId, canonicalSid);
  assert.equal(pendingMap[canonicalBid]?.page, 2);
});

test('reader bridge preserves readerSourceOrder across replayedBooks refetch, rebuilds sourceOrder/orderMap without collision, and canonical route never jumps B1 back to B2', async () => {
  const hHeaders = { 'X-FK115-User-Id': 'reader' };
  const sid = '0TSIDSERIES99';
  const b1 = '0TSIDBOOK0001';
  const b2 = '0TSIDBOOK0002';
  const b3 = '0TSIDBOOK0003';
  const bookFetches = [];
  const makeBook = (id, title, extra = {}) => ({
    id,
    seriesId: sid,
    name: title,
    media: { pagesCount: 12 },
    metadata: { title },
    ...extra,
  });

  // Case 1: Enter B2 with pending offline progress; replay triggers second GET /api/v1/books/B2.
  // Even if the second response omits readerSourceOrder, boot header is forwarded and initialBook.readerSourceOrder is preserved.
  const h1 = readerNavHarness({
    pathname: `/reader/series/${sid}/book/${b2}`,
    localStorageEntries: [
      ['fk115_reader_pending_progress_v1:reader', JSON.stringify({
        [b2]: {
          bookId: b2,
          seriesId: sid,
          page: 4,
          totalPages: 12,
          completed: false,
          writerId: 'a'.repeat(32),
          sequence: 1,
          updatedAt: Date.now() - 5000,
        },
      })],
    ],
    fetch: async (url, init) => {
      if (url === '/api/v2/users/me') return Response.json({ id: 'reader' }, { headers: hHeaders });
      if (url === '/api/v1/client-settings/user/list') return Response.json({}, { headers: hHeaders });
      if (url === `/api/v1/series/${sid}`) {
        return Response.json({ id: sid, name: 'Multi Vol', booksCount: 3, metadata: { title: 'Multi Vol' } }, { headers: hHeaders });
      }
      if (url === `/api/v1/books/${b2}`) {
        const bootHeader = init?.headers instanceof Headers
          ? init.headers.get('X-FK115-Reader-Boot')
          : init?.headers?.['X-FK115-Reader-Boot'];
        bookFetches.push({ call: bookFetches.length + 1, bootHeader });
        if (bookFetches.length === 1) {
          return Response.json(makeBook(b2, 'Vol 02', { readerSourceOrder: 2 }), { headers: hHeaders });
        }
        // Deliberately omit readerSourceOrder on the replayed refetch to prove fallback to initialBook.readerSourceOrder.
        return Response.json(makeBook(b2, 'Vol 02', { readProgress: { page: 4, completed: false } }), { headers: hHeaders });
      }
      if (url === `/api/v1/books/${b2}/read-progress` && init?.method === 'PATCH') {
        return new Response(null, { status: 204, headers: hHeaders });
      }
      if (url === `/api/v1/books/${b2}/pages`) return Response.json([{ number: 1 }, { number: 2 }], { headers: hHeaders });
      if (url === `/api/v1/books/${b2}/previous`) return Response.json(makeBook(b1, 'Vol 01'), { headers: hHeaders });
      if (url === `/api/v1/books/${b2}/next`) return Response.json(makeBook(b3, 'Vol 03'), { headers: hHeaders });
      if (url.startsWith(`/api/v1/series/${sid}/books?`)) {
        return Response.json({
          content: [makeBook(b1, 'Vol 01'), makeBook(b2, 'Vol 02'), makeBook(b3, 'Vol 03')],
        }, { headers: hHeaders });
      }
      return new Response(null, { status: 404, headers: hHeaders });
    },
  });

  const entry1 = await h1.bridge.prepareEntry(sid, b2, undefined, false);
  await new Promise((r) => setTimeout(r, 30));
  assert.equal(bookFetches.length, 2, 'replayed book must trigger second GET');
  assert.equal(bookFetches[1].bootHeader, '1', 'replayed refetch must forward X-FK115-Reader-Boot: 1');
  assert.equal(entry1.sourceOrder, 2, 'entry order must stay 2 even if replayed refetch omits readerSourceOrder');
  assert.deepEqual({ ...h1.bridge.resolveMemoryIds(sid, b1) }, { mangaId: entry1.mangaId, chapterSourceOrder: 1 });
  assert.deepEqual({ ...h1.bridge.resolveMemoryIds(sid, b2) }, { mangaId: entry1.mangaId, chapterSourceOrder: 2 });
  assert.deepEqual({ ...h1.bridge.resolveMemoryIds(sid, b3) }, { mangaId: entry1.mangaId, chapterSourceOrder: 3 });
  assert.deepEqual({ ...h1.bridge.resolveBookRoute(entry1.mangaId, 1) }, { seriesId: sid, bookId: b1 });
  assert.deepEqual({ ...h1.bridge.resolveBookRoute(entry1.mangaId, 2) }, { seriesId: sid, bookId: b2 });
  assert.deepEqual({ ...h1.bridge.resolveBookRoute(entry1.mangaId, 3) }, { seriesId: sid, bookId: b3 });
  assert.deepEqual({ ...h1.bridge.resolveCanonicalRoute(sid, b1) }, { seriesId: sid, bookId: b1 });
  assert.deepEqual({ ...h1.bridge.resolveCanonicalRoute(sid, b2) }, { seriesId: sid, bookId: b2 });

  // Case 2: Even if initialBook completely lacked readerSourceOrder (seeding B2 at sourceOrder=1),
  // merging [B1, B2, B3] updates existing.sourceOrder to 2 and clears stale orderMap entries.
  const h2 = readerNavHarness({
    pathname: `/reader/series/${sid}/book/${b2}`,
    fetch: async (url) => {
      if (url === '/api/v2/users/me') return Response.json({ id: 'reader' }, { headers: hHeaders });
      if (url === '/api/v1/client-settings/user/list') return Response.json({}, { headers: hHeaders });
      if (url === `/api/v1/series/${sid}`) {
        return Response.json({ id: sid, name: 'Multi Vol', booksCount: 2, metadata: { title: 'Multi Vol' } }, { headers: hHeaders });
      }
      if (url === `/api/v1/books/${b2}`) return Response.json(makeBook(b2, 'Vol 02'), { headers: hHeaders });
      if (url === `/api/v1/books/${b2}/pages`) return Response.json([{ number: 1 }], { headers: hHeaders });
      if (url === `/api/v1/books/${b2}/previous`) return Response.json(makeBook(b1, 'Vol 01'), { headers: hHeaders });
      if (url === `/api/v1/books/${b2}/next`) return new Response(null, { status: 404, headers: hHeaders });
      return new Response(null, { status: 404, headers: hHeaders });
    },
  });

  const entry2 = await h2.bridge.prepareEntry(sid, b2, undefined, false);
  await new Promise((r) => setTimeout(r, 30));
  assert.deepEqual({ ...h2.bridge.resolveMemoryIds(sid, b1) }, { mangaId: entry2.mangaId, chapterSourceOrder: 1 });
  assert.deepEqual({ ...h2.bridge.resolveMemoryIds(sid, b2) }, { mangaId: entry2.mangaId, chapterSourceOrder: 2 });
  assert.deepEqual({ ...h2.bridge.resolveBookRoute(entry2.mangaId, 1) }, { seriesId: sid, bookId: b1 });
  assert.deepEqual({ ...h2.bridge.resolveBookRoute(entry2.mangaId, 2) }, { seriesId: sid, bookId: b2 });
  assert.deepEqual({ ...h2.bridge.resolveCanonicalRoute(sid, b1) }, { seriesId: sid, bookId: b1 });

  // Verify KomgaSeriesBookReader validates canonical route by seriesId/bookId aliases, never via resolveBookRoute(order).
  const gateStart = readerApp.indexOf('const KomgaSeriesBookReader');
  const gateEnd = readerApp.indexOf('const LegacyMangaChapterRedirect');
  assert.ok(gateStart >= 0 && gateEnd > gateStart);
  const gateBody = readerApp.slice(gateStart, gateEnd);
  assert.equal(gateBody.includes('KomgaHostBridge.resolveCanonicalRoute('), true);
  assert.equal(gateBody.includes('KomgaHostBridge.resolveBookRoute('), false);
});

test('built reader mounts canonical /series/:seriesId/book/:bookId routes without Number(id) NaN parsing', { skip: builtReaderOnly }, () => {
  assert.equal(readerApp.includes('KomgaEntryRedirect'), false);
  assert.match(readerApp, /path="\/series\/:seriesId\/book\/:bookId\/\*" element=\{<KomgaSeriesBookReader \/>\}/);
  assert.match(readerApp, /path="\/manga\/:mangaId\/chapter\/:chapterSourceOrder\/\*" element=\{<LegacyMangaChapterRedirect \/>\}/);
  assert.match(readerApp, /data-legacy-reader-route-card="true"/);

  const appRoutes = fs.readFileSync(path.join(readerBuild, 'src/base/AppRoute.constants.ts'), 'utf8');
  const routingPatch = fs.readFileSync(path.join(readerBuild, 'src/host/patches/ReaderRoutingAndThemePatch.ts'), 'utf8');
  const viewerPatch = fs.readFileSync(path.join(readerBuild, 'src/host/patches/ReaderViewerHostPatch.tsx'), 'utf8');
  assert.match(appRoutes, /match:\s*'\/series\/:seriesId\/book\/:bookId\/\*'/);
  assert.match(appRoutes, /resolveReaderRoutePath\(/);
  assert.match(routingPatch, /KomgaHostBridge\.resolveBookRoute\(/);

  const backHook = fs.readFileSync(path.join(readerBuild, 'src/base/hooks/useBackButton.ts'), 'utf8');
  assert.match(backHook, /series\\\/\[\^\/\]\+\\\/book\\\/\[\^\/\]\+/);

  const readerScreen = fs.readFileSync(path.join(readerBuild, 'src/features/reader/screens/Reader.tsx'), 'utf8');
  assert.match(readerScreen, /resolveReaderParams\(/);
  assert.match(routingPatch, /KomgaHostBridge\.resolveMemoryIds\(/);

  const readerViewer = fs.readFileSync(path.join(readerBuild, 'src/features/reader/viewer/ReaderViewer.tsx'), 'utf8');
  assert.match(readerViewer, /useReaderSettingsReturnAndResume\(/);
  assert.match(viewerPatch, /resolveReaderParams\(/);
});
