// SPDX-License-Identifier: Apache-2.0
package io.github.xjogger.fakekomga115.mihon

import android.content.Context
import androidx.compose.ui.graphics.Color
import io.github.xjogger.fakekomga115.shell.LocalTestHttpServer
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import kotlinx.coroutines.runBlocking
import java.util.concurrent.CopyOnWriteArrayList
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class StandardMihonThemeAndFilterTest {
    private lateinit var context: Context

    @Before
    fun setUp() {
        context = RuntimeEnvironment.getApplication()
        context.getSharedPreferences(StandardMihonPrefs.PREFS_NAME, Context.MODE_PRIVATE).edit().clear().commit()
    }

    @After
    fun tearDown() {
        context.getSharedPreferences(StandardMihonPrefs.PREFS_NAME, Context.MODE_PRIVATE).edit().clear().commit()
    }

    @Test
    fun themeResolverMapsLightDarkSystemAndPureBlackAmoledDeterministically() {
        val light = resolveMihonTheme(MihonThemeMode.LIGHT, amoledPureBlack = true, systemDark = true)
        assertFalse(light.isDark)
        assertFalse(light.isAmoled)
        assertEquals(MihonLightColorScheme.background, light.colorScheme.background)

        val darkStandard = resolveMihonTheme(MihonThemeMode.DARK, amoledPureBlack = false, systemDark = false)
        assertTrue(darkStandard.isDark)
        assertFalse(darkStandard.isAmoled)
        assertEquals(MihonDarkColorScheme.background, darkStandard.colorScheme.background)

        val darkAmoled = resolveMihonTheme(MihonThemeMode.DARK, amoledPureBlack = true, systemDark = false)
        assertTrue(darkAmoled.isDark)
        assertTrue(darkAmoled.isAmoled)
        assertEquals(Color(0xFF000000), darkAmoled.colorScheme.background)
        assertEquals(Color(0xFF000000), darkAmoled.colorScheme.surface)
        assertEquals(Color(0xFF000000), darkAmoled.colorScheme.surfaceContainerLowest)

        val systemAmoled = resolveMihonTheme(MihonThemeMode.SYSTEM, amoledPureBlack = true, systemDark = true)
        assertTrue(systemAmoled.isDark)
        assertTrue(systemAmoled.isAmoled)
        assertEquals(Color(0xFF000000), systemAmoled.colorScheme.surface)
    }

    @Test
    fun triStateFilterCyclesCorrectlyAndBuildsExactBookshelfQueryParams() {
        var filter = MihonLibraryFilterState(
            libraryId = "lib-1",
            search = "One Piece",
            authorFilter = "Oda",
            readFilter = MihonReadFilter.UNREAD,
            scrapeFilter = MihonScrapeFilter.MATCHED,
            mergeBangumi = true,
            nsfwFilter = MihonNsfwFilter.HIDE,
        )
        // Cycle Action: NONE -> INCLUDE
        filter = filter.cycleGenre("Action")
        assertEquals(MihonTriState.INCLUDE, filter.genreStates["Action"])
        // Cycle Horror: NONE -> INCLUDE -> EXCLUDE
        filter = filter.cycleGenre("Horror").cycleGenre("Horror")
        assertEquals(MihonTriState.EXCLUDE, filter.genreStates["Horror"])
        // Cycle Sci-Fi 3 times back to NONE (removed from map)
        filter = filter.cycleGenre("Sci-Fi").cycleGenre("Sci-Fi").cycleGenre("Sci-Fi")
        assertNull(filter.genreStates["Sci-Fi"])

        // Tags tri-state
        filter = filter.cycleTag("Completed").cycleTag("Oneshot").cycleTag("Oneshot")
        assertEquals(listOf("Action"), filter.includedGenres())
        assertEquals(listOf("Horror"), filter.excludedGenres())
        assertEquals(listOf("Completed"), filter.includedTags())
        assertEquals(listOf("Oneshot"), filter.excludedTags())
        assertEquals(9, filter.activeFilterCount(canViewNsfw = true))
        assertEquals(8, filter.activeFilterCount(canViewNsfw = false))

        val api = StandardMihonApi(ServerOrigin.parse("https://manga.example.com"))
        val urlAllowed = api.buildSeriesListUrl(filter, page = 2, size = 36, canViewNsfw = true)
        assertEquals("/admin/api/bookshelf/series", urlAllowed.encodedPath)
        assertEquals("lib-1", urlAllowed.queryParameter("library_id"))
        assertEquals("One Piece", urlAllowed.queryParameter("search"))
        assertEquals("Oda", urlAllowed.queryParameter("author"))
        assertEquals("UNREAD", urlAllowed.queryParameter("read_status"))
        assertEquals("matched", urlAllowed.queryParameter("scrape_status"))
        assertEquals("1", urlAllowed.queryParameter("merge_bangumi"))
        assertEquals("exclude", urlAllowed.queryParameter("nsfw"))
        assertEquals(listOf("Action"), urlAllowed.queryParameterValues("genre_all"))
        assertEquals(listOf("Horror"), urlAllowed.queryParameterValues("exclude_genre"))
        assertEquals(listOf("Completed"), urlAllowed.queryParameterValues("tag_all"))
        assertEquals(listOf("Oneshot"), urlAllowed.queryParameterValues("exclude_tag"))

        // Permission-aware fail-closed NSFW enforcement: canViewNsfw=false omits ?nsfw= even for ONLY
        val nsfwOnly = filter.copy(nsfwFilter = MihonNsfwFilter.ONLY)
        val urlDenied = api.buildSeriesListUrl(nsfwOnly, page = 0, size = 20, canViewNsfw = false)
        assertNull("Unauthorized user must never send ?nsfw= query param", urlDenied.queryParameter("nsfw"))
        assertEquals(MihonNsfwFilter.ALL, nsfwOnly.sanitizedForPermission(canViewNsfw = false).nsfwFilter)
    }

    @Test
    fun sortFieldToggleAndResetWorkCleanly() {
        var filter = MihonLibraryFilterState()
        assertEquals("lastModifiedDate,desc", filter.sortQueryParam)
        filter = filter.withSortField(MihonSeriesSortField.LAST_MODIFIED)
        assertEquals("lastModifiedDate,asc", filter.sortQueryParam)
        filter = filter.withSortField(MihonSeriesSortField.TITLE)
        assertEquals("metadata.titleSort,asc", filter.sortQueryParam)
        filter = filter.withSortField(MihonSeriesSortField.TITLE)
        assertEquals("metadata.titleSort,desc", filter.sortQueryParam)
        filter = filter.withSortField(MihonSeriesSortField.READ_DATE)
        assertEquals("readDate,desc", filter.sortQueryParam)
        filter = filter.withSortField(MihonSeriesSortField.RANDOM)
        assertEquals("random", filter.sortQueryParam)

        val reset = filter.cycleGenre("Drama").copy(authorFilter = "AuthorA").resetFilters()
        assertEquals("", reset.authorFilter)
        assertTrue(reset.genreStates.isEmpty())
        assertEquals(MihonReadFilter.ALL, reset.readFilter)
    }

    @Test
    fun prefsPersistSettingsSafFoldersAndSessionCookieLoginOnly() = runBlocking {
        PlatformCookieStore.resetMemoryForTest()
        PlatformCookieStore.init(context)
        PlatformCookieStore.clearAll()
        val prefs = StandardMihonPrefs(context)
        val updated = prefs.update {
            it.copy(
                themeMode = MihonThemeMode.DARK,
                amoledPureBlack = true,
                gridDensity = MihonGridDensity.COMPACT,
                mergeBangumi = true,
                lastLibraryId = "lib-9",
            )
        }
        assertEquals(MihonThemeMode.DARK, updated.themeMode)
        assertTrue(updated.amoledPureBlack)
        assertEquals(MihonGridDensity.COMPACT, updated.gridDensity)
        assertEquals(4, MihonGridDensity.COMPACT.columnsForWidthDp(390))
        assertEquals(6, MihonGridDensity.COMPACT.columnsForWidthDp(640))

        val folder = "content://com.android.externalstorage.documents/tree/primary%3AManga"
        prefs.addSafFolder(folder)

        val reloaded = StandardMihonPrefs(context)
        assertEquals(MihonThemeMode.DARK, reloaded.load().themeMode)
        assertTrue(reloaded.load().amoledPureBlack)
        assertEquals(listOf(folder), reloaded.load().safFolders)
        reloaded.removeSafFolder(folder)
        assertTrue(reloaded.load().safFolders.isEmpty())

        // Session-cookie single source of truth (P0-1): login persists session cookie and never sends X-API-Key.
        val seenApiKeyHeaders = CopyOnWriteArrayList<String>()
        val seenCookies = CopyOnWriteArrayList<String>()
        LocalTestHttpServer { req ->
            req.header("X-API-Key")?.let(seenApiKeyHeaders::add)
            req.header("Cookie")?.let(seenCookies::add)
            when {
                req.path == "/admin/api/auth/login" && req.method == "POST" ->
                    LocalTestHttpServer.Response(200, "OK")
                        .setHeader("Content-Type", "application/json")
                        .setHeader("Set-Cookie", "fk115_session=cookie-login-ok; Path=/; HttpOnly")
                        .body("""{"ok":true}""")
                req.path == "/admin/api/auth/status" ->
                    LocalTestHttpServer.Response(200, "OK")
                        .setHeader("Content-Type", "application/json")
                        .body("""{"claimed":true,"authenticated":true,"userId":"u-cookie","username":"reader","isAdmin":false}""")
                else -> LocalTestHttpServer.Response(404, "Not Found")
            }
        }.use { server ->
            val origin = ServerOrigin.parse(server.url())
            val api = StandardMihonApi(origin)
            val status = api.login("reader", "secret")
            assertTrue(status.authenticated)
            assertEquals("u-cookie", status.userId)
            assertTrue("Must never emit X-API-Key header", seenApiKeyHeaders.isEmpty())
            assertTrue(
                "Subsequent authStatus must authenticate via stored session cookie",
                seenCookies.any { it.contains("fk115_session=cookie-login-ok") },
            )
        }
        PlatformCookieStore.resetMemoryForTest()
    }

    @Test
    fun mihonStringsTranslateBilingually() {
        assertEquals("纯黑 AMOLED 省电深色", MihonStrings.tr("zh-CN", MihonText.PURE_BLACK_AMOLED))
        assertEquals("Pure Black AMOLED Dark", MihonStrings.tr("en", MihonText.PURE_BLACK_AMOLED))
        assertEquals("Pure Black AMOLED Dark", MihonStrings.tr("en", "纯黑 AMOLED 省电深色"))
        assertEquals("Server Admin Panel", MihonStrings.tr("en", MihonText.SERVER_ADMIN_PANEL))
        assertEquals("Page Favorites", MihonStrings.tr("en", MihonText.PAGE_FAVORITES))
        assertEquals("Ch 1-50", MihonStrings.trfFor("en", MihonText.CHAPTER_RANGE, 1, 50))
        assertEquals("1-50话", MihonStrings.trfFor("zh-CN", MihonText.CHAPTER_RANGE, 1, 50))

        val cjkRegex = Regex("[\\u4E00-\\u9FFF]")
        val fmtRegex = Regex("%(?:\\d+\\$)?[sd]")
        for (item in MihonText.entries) {
            assertTrue("${item.name} zh must be non-blank", item.zh.isNotBlank())
            assertTrue("${item.name} en must be non-blank", item.en.isNotBlank())
            assertFalse("${item.name} en must not contain CJK: ${item.en}", cjkRegex.containsMatchIn(item.en))
            val zhSpecs = fmtRegex.findAll(item.zh).map { it.value }.toList()
            val enSpecs = fmtRegex.findAll(item.en).map { it.value }.toList()
            assertEquals("${item.name} format specifiers must match between zh and en", zhSpecs, enSpecs)
        }
    }
}
