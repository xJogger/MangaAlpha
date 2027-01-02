// SPDX-License-Identifier: Apache-2.0
package io.github.xjogger.fakekomga115.mihon

import android.content.Context
import android.os.Looper
import android.webkit.CookieManager
import io.github.xjogger.fakekomga115.EinkBookshelfActivity
import io.github.xjogger.fakekomga115.NativeReaderActivity
import io.github.xjogger.fakekomga115.offline.OfflineBookManifest
import io.github.xjogger.fakekomga115.offline.OfflineComicStore
import io.github.xjogger.fakekomga115.offline.OfflineDownloadStatus
import io.github.xjogger.fakekomga115.offline.OfflineScopeKey
import io.github.xjogger.fakekomga115.shell.AppBootstrapPrefs
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.shell.ServerHttp
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import java.io.File
import java.util.regex.Pattern

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class StandardMihonOfflineAndSsoTest {
    private lateinit var context: Context

    @Before
    fun setUp() {
        context = RuntimeEnvironment.getApplication()
        PlatformCookieStore.resetMemoryForTest()
        PlatformCookieStore.init(context)
        PlatformCookieStore.clearAll()
        context.getSharedPreferences("bootstrap", Context.MODE_PRIVATE).edit().clear().commit()
    }

    @After
    fun tearDown() {
        PlatformCookieStore.resetMemoryForTest()
        context.getSharedPreferences("bootstrap", Context.MODE_PRIVATE).edit().clear().commit()
    }

    @Test
    fun offlineReaderIntentEnablesOfflineModeAndStandardAiBubblePipeline() {
        val origin = ServerOrigin.parse("https://manga.example.com")
        val scope = OfflineScopeKey.from(origin, "user-42", isLocal = false)
        val tmpRoot = File(context.cacheDir, "test-offline-mihon-${System.nanoTime()}")
        try {
            val store = OfflineComicStore(tmpRoot)
            val manifest = OfflineBookManifest(
                scopeHash = scope.scopeHash,
                serverOrigin = scope.serverOrigin,
                userId = scope.userId,
                bookId = "vc-007",
                seriesId = "s-99",
                seriesTitle = "Offline Test",
                bookTitle = "Chapter 7",
                totalPages = 20,
                downloadedPages = 20,
                status = OfflineDownloadStatus.COMPLETED,
                lastReadPage = 11,
                parentBookId = "b-pack-99",
            )
            store.writeManifest(manifest)
            assertEquals(1, store.listManifests(scope.scopeHash).size)

            val intent = StandardMihonLaunchHelpers.buildOfflineReaderIntent(context, scope, manifest, origin)
            assertEquals(NativeReaderActivity::class.java.name, intent.component?.className)
            assertTrue("Must set offlineMode=true for airplane-mode reading", intent.getBooleanExtra("offlineMode", false))
            assertFalse("Standard offline reader must keep einkMode=false for AI bubble & filters", intent.getBooleanExtra("einkMode", true))
            assertEquals("user-42", intent.getStringExtra("offlineUserId"))
            assertEquals("s-99", intent.getStringExtra("seriesId"))
            assertEquals("vc-007", intent.getStringExtra("bookId"))
            assertEquals(11, intent.getIntExtra("page", 0))
            assertEquals(origin.url, intent.getStringExtra("origin"))
        } finally {
            tmpRoot.deleteRecursively()
        }
    }

    @Test
    fun adminWebViewPathAllowlistCookieSyncAndEs5ThemeSyncScript() {
        assertEquals("/admin", AdminWebViewActivity.resolveAllowedTargetPath("/admin"))
        assertEquals("/admin/users", AdminWebViewActivity.resolveAllowedTargetPath("/admin/users"))
        assertEquals("/account", AdminWebViewActivity.resolveAllowedTargetPath("/account"))
        assertEquals("/account?tab=kobo", AdminWebViewActivity.resolveAllowedTargetPath("/account?tab=kobo"))
        assertEquals("/setup", AdminWebViewActivity.resolveAllowedTargetPath("/setup"))
        // Disallowed / traversal / protocol-relative targets clamp safely to /admin
        assertEquals("/admin", AdminWebViewActivity.resolveAllowedTargetPath("//evil.example.com/admin"))
        assertEquals("/admin", AdminWebViewActivity.resolveAllowedTargetPath("/admin/../etc/passwd"))
        assertEquals("/admin", AdminWebViewActivity.resolveAllowedTargetPath("https://evil.example.com"))
        assertEquals("/admin", AdminWebViewActivity.resolveAllowedTargetPath("/reader/book/123"))

        // Remote mode cookie sync copies session cookie and strips fk115_mobile_guard
        val remoteUrl = "https://manga.example.com"
        PlatformCookieStore.setCookie(remoteUrl, "fk115_session=sso-tok-1; Path=/; HttpOnly")
        PlatformCookieStore.setCookie(remoteUrl, "${ServerHttp.GUARD}=forged-guard; Path=/; HttpOnly")
        CookieManager.getInstance().removeAllCookies(null)
        shadowOf(Looper.getMainLooper()).idle()

        AdminWebViewActivity.syncCookiesToWebView(remoteUrl, isLocal = false, guardToken = null)
        shadowOf(Looper.getMainLooper()).idle()
        val cmRemote = CookieManager.getInstance().getCookie(remoteUrl).orEmpty()
        assertTrue("Remote AdminWebView must sync session cookie", cmRemote.contains("fk115_session=sso-tok-1"))
        assertFalse("Remote AdminWebView must strip fk115_mobile_guard", cmRemote.contains(ServerHttp.GUARD))

        // Local mode syncs fk115_mobile_guard into CookieManager + mirror
        val localUrl = "http://127.0.0.1:25609"
        AdminWebViewActivity.syncCookiesToWebView(localUrl, isLocal = true, guardToken = "local-guard-xyz")
        shadowOf(Looper.getMainLooper()).idle()
        val cmLocal = CookieManager.getInstance().getCookie(localUrl).orEmpty()
        assertTrue("Local AdminWebView must sync fk115_mobile_guard", cmLocal.contains("${ServerHttp.GUARD}=local-guard-xyz"))

        // Theme & language sync script remains pure ES5 and JSON-escapes safely
        val script = AdminWebViewActivity.buildThemeAndLanguageSyncScript("en", isDark = true)
        assertTrue(script.contains("fk115_ui_lang"))
        assertTrue(script.contains("fk115_theme_mode"))
        assertTrue(script.contains("\"dark\""))
        assertTrue(script.contains("\"en\""))
        val es6Pattern = Pattern.compile("\\b(?:const|let)\\s|=>|\\?\\.|\\?\\?")
        assertFalse("Admin WebView sync script must stay pure ES5", es6Pattern.matcher(script).find())
    }

    @Test
    fun fourTabNavigationLockedAndEinkModeSwitchPreservesServerMode() {
        assertEquals(
            listOf(MihonBottomTab.HOME, MihonBottomTab.LIBRARY, MihonBottomTab.FAVORITES, MihonBottomTab.SETTINGS),
            MihonBottomTab.entries,
        )
        assertEquals(
            listOf(
                MihonFavoritesSubTab.COLLECTIONS,
                MihonFavoritesSubTab.READLISTS,
                MihonFavoritesSubTab.PAGE_FAVORITES,
                MihonFavoritesSubTab.DOWNLOADS,
            ),
            MihonFavoritesSubTab.entries,
        )

        val prefs = AppBootstrapPrefs(context)
        prefs.useRemote("https://manga.example.com")
        assertFalse(prefs.isEinkMode())

        val einkIntent = StandardMihonLaunchHelpers.prepareEinkSwitchIntent(context)
        assertEquals(EinkBookshelfActivity::class.java.name, einkIntent.component?.className)
        assertTrue("Switching to E-Ink mode must persist einkMode=true", prefs.isEinkMode())
        assertEquals(AppBootstrapPrefs.Mode.REMOTE, prefs.mode())
        assertEquals("https://manga.example.com", prefs.remoteUrl())
    }

    @Test
    fun coverUrlBuilderEnforcesCanonicalDeferAndZeroCacheBusting() {
        val origin = ServerOrigin.parse("https://manga.example.com")
        val seriesUrl = buildStandardCoverUrl(origin, MihonCoverResource.SERIES, "s-1", userId = "u-1")
        assertEquals("https://manga.example.com/api/v1/series/s-1/thumbnail?defer=1&placeholder=0&u=u-1", seriesUrl)
        assertFalse(seriesUrl.contains("_r="))

        val colUrl = buildStandardCoverUrl(origin, MihonCoverResource.COLLECTIONS, "c-1", userId = "u-1")
        assertEquals("https://manga.example.com/api/v1/collections/c-1/thumbnail?placeholder=0&u=u-1", colUrl)

        val versionedUrl = buildStandardCoverUrl(
            origin, MihonCoverResource.SERIES, "s-1", userId = "u-1", version = "2027-01-02T10:00:00Z",
        )
        assertTrue(versionedUrl.contains("v=2027-01-02T10%3A00%3A00Z"))
        val keyV1 = StandardMihonCoverLoader.diskKeyFor(origin, MihonCoverResource.SERIES, "s-1", "u-1", "v1")
        val keyV2 = StandardMihonCoverLoader.diskKeyFor(origin, MihonCoverResource.SERIES, "s-1", "u-1", "v2")
        assertTrue("Cover disk key must vary with version stamp", keyV1 != keyV2)

        val adminIntent = AdminWebViewActivity.createIntent(
            context, origin, isLocal = false, targetPath = AdminWebViewActivity.PATH_ACCOUNT,
            pendingSafUri = "content://ignored-in-remote",
        )
        assertNotNull(adminIntent.component)
        assertEquals(AdminWebViewActivity::class.java.name, adminIntent.component?.className)
        assertEquals("/account", adminIntent.getStringExtra(AdminWebViewActivity.EXTRA_TARGET_PATH))
        assertEquals(null, adminIntent.getStringExtra(AdminWebViewActivity.EXTRA_PENDING_SAF_URI))

        val localSafIntent = AdminWebViewActivity.createIntent(
            context, ServerOrigin.parse("http://127.0.0.1:25600"), isLocal = true,
            targetPath = "${AdminWebViewActivity.PATH_ADMIN}?tab=libraries",
            pendingSafUri = "content://com.android.externalstorage.documents/tree/primary%3AManga",
        )
        assertEquals("/admin?tab=libraries", localSafIntent.getStringExtra(AdminWebViewActivity.EXTRA_TARGET_PATH))
        assertEquals(
            "content://com.android.externalstorage.documents/tree/primary%3AManga",
            localSafIntent.getStringExtra(AdminWebViewActivity.EXTRA_PENDING_SAF_URI),
        )

        // Same-origin bridge URL check & pure ES5 pending SAF dispatch script (P2-10)
        assertTrue(AdminWebViewActivity.isSameOriginBridgeUrl(origin, "https://manga.example.com/admin"))
        assertFalse(AdminWebViewActivity.isSameOriginBridgeUrl(origin, "https://evil.example.com/admin"))
        assertFalse(AdminWebViewActivity.isSameOriginBridgeUrl(origin, null))
        assertFalse(AdminWebViewActivity.isSameOriginBridgeUrl(null, "https://manga.example.com/admin"))

        val safScript = AdminWebViewActivity.buildPendingSafDispatchScript("content://tree/primary%3AComics")
        assertTrue(safScript.contains("fk115-folder"))
        assertTrue(safScript.contains("nl-local-path"))
        assertTrue(safScript.contains("nl-provider"))
        assertTrue(safScript.contains("lib-create-open-btn"))
        val es6Pattern = Pattern.compile("\\b(?:const|let)\\s|=>|\\?\\.|\\?\\?")
        assertFalse("Pending SAF dispatch script must stay pure ES5", es6Pattern.matcher(safScript).find())
    }
}
