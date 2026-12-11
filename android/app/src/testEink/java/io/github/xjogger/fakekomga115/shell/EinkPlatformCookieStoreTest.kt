package io.github.xjogger.fakekomga115.shell

import android.app.Activity
import android.content.Context
import android.os.Build
import android.provider.Settings
import io.github.xjogger.fakekomga115.BuildConfig
import io.github.xjogger.fakekomga115.EinkBookshelfActivity
import io.github.xjogger.fakekomga115.eink.EinkGridDensity
import io.github.xjogger.fakekomga115.eink.EinkShelfPrefs
import io.github.xjogger.fakekomga115.eink.EinkTextScale
import io.github.xjogger.fakekomga115.updater.UpdateInstaller
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import java.io.File

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [23])
class EinkPlatformCookieStoreTest {
    private val app: Context get() = RuntimeEnvironment.getApplication()

    @Before
    fun setUp() {
        PlatformCookieStore.resetMemoryForTest()
        PlatformCookieStore.init(app)
        PlatformCookieStore.clearAll()
    }

    @After
    fun tearDown() {
        PlatformCookieStore.clearAll()
    }

    @Test
    fun worksInMemoryWithoutInitAndPersistsSessionCookiesAcrossLmkRestart() {
        // Pure in-memory mode (before init) must not throw.
        PlatformCookieStore.resetMemoryForTest()
        PlatformCookieStore.setCookie("https://nas.example.com", "fk115_session=mem-1; Path=/")
        assertEquals("fk115_session=mem-1", PlatformCookieStore.getCookieHeader("https://nas.example.com/api/v1/users/me"))
        PlatformCookieStore.clearAll()
        assertNull(PlatformCookieStore.getCookieHeader("https://nas.example.com/api/v1/users/me"))

        // Persistent mode across simulated LMK process restart.
        PlatformCookieStore.init(app)
        PlatformCookieStore.setCookie(
            "https://nas.example.com/api/v1/login",
            "fk115_session=session-survives-lmk; Path=/; HttpOnly; Secure",
        )
        assertEquals(
            "fk115_session=session-survives-lmk",
            PlatformCookieStore.getCookieHeader("https://nas.example.com/api/v1/users/me"),
        )
        // Secure cookie must not be sent over plain HTTP.
        assertNull(PlatformCookieStore.getCookieHeader("http://nas.example.com/api/v1/users/me"))

        // Simulate process death & re-init from SharedPreferences.
        PlatformCookieStore.resetMemoryForTest()
        PlatformCookieStore.init(app)
        assertEquals(
            "fk115_session=session-survives-lmk",
            PlatformCookieStore.getCookieHeader("https://nas.example.com/api/v1/series"),
        )

        // Max-Age=0 deletes cookie and persists removal.
        PlatformCookieStore.setCookie("https://nas.example.com", "fk115_session=; Path=/; Max-Age=0")
        assertNull(PlatformCookieStore.getCookieHeader("https://nas.example.com/api/v1/series"))
        PlatformCookieStore.resetMemoryForTest()
        PlatformCookieStore.init(app)
        assertNull(PlatformCookieStore.getCookieHeader("https://nas.example.com/api/v1/series"))
    }

    @Test
    fun clearOriginIsolatesOtherHosts() {
        val originA = ServerOrigin.parse("https://alpha.example.com")
        val originB = ServerOrigin.parse("https://beta.example.com")
        PlatformCookieStore.setCookie(originA.url, "fk115_session=a-token; Path=/")
        PlatformCookieStore.setCookie(originB.url, "fk115_session=b-token; Path=/")

        PlatformCookieStore.clearOrigin(originA)
        assertNull(PlatformCookieStore.getCookieHeader(originA.url + "/"))
        assertEquals("fk115_session=b-token", PlatformCookieStore.getCookieHeader(originB.url + "/"))
    }

    @Test
    fun einkShelfPrefsRoundTripAndPerOriginIdentity() {
        val originA = "https://alpha.example.com:25600"
        val originB = "https://beta.example.com"
        val saved = EinkShelfPrefs(
            gridDensity = EinkGridDensity.COMPACT,
            textScale = EinkTextScale.EXTRA_LARGE,
            volumeKeysPageTurn = false,
            invertVolumeKeys = true,
            autoFullRefreshEveryPages = 8,
            mergeBangumi = true,
            pinnedUserId = "u-1",
            pinnedUsername = "alice",
        )
        EinkShelfPrefs.save(app, saved, originA)
        EinkShelfPrefs.savePinnedIdentity(app, originB, "u-2", "bob")

        val loadedA = EinkShelfPrefs.load(app, originA)
        assertEquals(EinkGridDensity.COMPACT, loadedA.gridDensity)
        assertEquals(EinkTextScale.EXTRA_LARGE, loadedA.textScale)
        assertFalse(loadedA.volumeKeysPageTurn)
        assertTrue(loadedA.invertVolumeKeys)
        assertEquals(8, loadedA.autoFullRefreshEveryPages)
        assertTrue(loadedA.mergeBangumi)
        assertEquals("u-1", loadedA.pinnedUserId)
        assertEquals("alice", loadedA.pinnedUsername)

        val loadedB = EinkShelfPrefs.load(app, originB)
        assertEquals("u-2", loadedB.pinnedUserId)
        assertEquals("bob", loadedB.pinnedUsername)

        EinkShelfPrefs.clearPinnedIdentity(app, originA)
        assertEquals("", EinkShelfPrefs.load(app, originA).pinnedUserId)
        assertEquals("u-2", EinkShelfPrefs.load(app, originB).pinnedUserId)
    }

    @Test
    fun einkEditionBuildConfigAndActivityLaunchOnApi23() {
        assertEquals(Build.VERSION_CODES.M, Build.VERSION.SDK_INT)
        assertTrue(BuildConfig.IS_EINK_EDITION)
        assertEquals("mangaalpha-eink.apk", BuildConfig.UPDATER_APK_ASSET)
        Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
            val activity = controller.get()
            assertNotNull(activity)
        }
    }

    @Test
    fun api23UpdateInstallerForcesSystemSessionOnEink() {
        assertEquals(Build.VERSION_CODES.M, Build.VERSION.SDK_INT)
        val updatesDir = File(app.cacheDir, UpdateInstaller.UPDATES_DIR_NAME).apply { mkdirs() }
        val apk = File(updatesDir, "test-eink-api23.apk").apply { writeText("apk") }
        try {
            assertFalse(UpdateInstaller.hasThirdPartyInstaller(app))
            assertFalse(UpdateInstaller.shouldSkipUnknownSourcesPrecheck(app))
            val plan = UpdateInstaller.resolveRoute(app, apk)
            assertEquals(UpdateInstaller.RouteAction.SYSTEM_SESSION, plan.action)

            Robolectric.buildActivity(Activity::class.java).setup().use { controller ->
                val activity = controller.get()
                UpdateInstaller.openInstallPermissionSettings(activity)
                val started = shadowOf(activity).nextStartedActivity
                assertNotNull(started)
                assertEquals(Settings.ACTION_SECURITY_SETTINGS, started.action)
            }
        } finally {
            apk.delete()
        }
    }
}
