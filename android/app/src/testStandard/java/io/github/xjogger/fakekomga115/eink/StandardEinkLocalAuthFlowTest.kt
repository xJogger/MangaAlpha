package io.github.xjogger.fakekomga115.eink

import android.app.Application
import android.content.Context
import android.os.Looper
import androidx.compose.runtime.snapshots.Snapshot
import androidx.compose.ui.test.ExperimentalTestApi
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createEmptyComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performScrollTo
import io.github.xjogger.fakekomga115.EinkBookshelfActivity
import io.github.xjogger.fakekomga115.SettingsActivity
import io.github.xjogger.fakekomga115.mihon.StandardMihonActivity
import io.github.xjogger.fakekomga115.shell.AppBootstrapPrefs
import io.github.xjogger.fakekomga115.shell.EndpointSession
import io.github.xjogger.fakekomga115.shell.LocalTestHttpServer
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.shell.ServerHttp
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import io.github.xjogger.fakekomga115.updater.AutoUpdateChecker
import kotlinx.coroutines.test.StandardTestDispatcher
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import java.io.File
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34], qualifiers = "zh-rCN-w600dp-h800dp-notnight-mdpi")
class StandardEinkLocalAuthFlowTest {
    private val testDispatcher = StandardTestDispatcher()

    @OptIn(ExperimentalTestApi::class)
    @get:Rule
    val compose = createEmptyComposeRule(effectContext = testDispatcher)

    private val app: Application get() = RuntimeEnvironment.getApplication()
    private lateinit var server: LocalTestHttpServer
    private lateinit var origin: ServerOrigin

    private val claimed = AtomicBoolean(true)
    private val authenticated = AtomicBoolean(true)
    private val recordedRequests = CopyOnWriteArrayList<String>()

    @Before
    fun setUp() {
        PlatformCookieStore.resetMemoryForTest()
        PlatformCookieStore.init(app)
        PlatformCookieStore.clearAll()
        AutoUpdateChecker.resetForTest(app)
        AutoUpdateChecker.setConnectedOverrideForTest(false)
        app.getSharedPreferences("bootstrap", Context.MODE_PRIVATE).edit().clear().commit()
        app.getSharedPreferences(EinkShelfPrefs.PREFS_NAME, Context.MODE_PRIVATE).edit().clear().commit()
        File(app.cacheDir, EinkCoverLoader.COVER_CACHE_DIR_NAME).deleteRecursively()

        claimed.set(true)
        authenticated.set(true)
        recordedRequests.clear()

        server = LocalTestHttpServer { req ->
            recordedRequests.add("${req.method} ${req.path}")
            val cookie = req.header("Cookie").orEmpty()
            // Mimic Go loopbackGuard: every request must carry fk115_mobile_guard or receive 404.
            if (!cookie.contains("${ServerHttp.GUARD}=$GUARD_TOKEN")) {
                return@LocalTestHttpServer LocalTestHttpServer.Response(404, "Not Found")
                    .setHeader("Content-Type", "text/plain")
                    .body("missing guard")
            }
            when {
                req.path == "/admin/api/auth/status" -> json(
                    200,
                    """{"claimed":${claimed.get()},"authenticated":${authenticated.get()},"userId":"admin","username":"admin","isAdmin":true,"version":"4.10.0"}""",
                )
                req.path == "/admin/api/auth/login" && req.method == "POST" -> {
                    authenticated.set(true)
                    json(200, """{"userId":"admin","username":"admin","isAdmin":true}""")
                        .addHeader("Set-Cookie", "fk115_session=local-relogin-tok; Path=/; HttpOnly")
                }
                req.path == "/admin/api/auth/logout" && req.method == "POST" -> {
                    authenticated.set(false)
                    LocalTestHttpServer.Response(204, "No Content")
                        .addHeader("Set-Cookie", "fk115_session=; Path=/; Max-Age=0")
                }
                req.path == "/admin/api/me/devices/register" && req.method == "POST" ->
                    LocalTestHttpServer.Response(204, "No Content")
                req.path == "/admin/api/bookshelf/series" -> json(
                    200,
                    """{"content":[{"id":"s-1","libraryId":"lib-1","name":"本地测试漫","booksCount":3,"booksReadCount":0,"metadata":{"title":"本地测试漫"}}],"totalElements":1,"totalPages":1,"number":0,"size":6}""",
                )
                else -> json(404, """{"error":"NOT_FOUND"}""")
            }
        }
        origin = ServerOrigin.parse(server.url())
        AppBootstrapPrefs(app).useLocal(true)
    }

    @After
    fun tearDown() {
        server.close()
        PlatformCookieStore.clearAll()
        AutoUpdateChecker.resetForTest(app)
        Snapshot.sendApplyNotifications()
        testDispatcher.scheduler.runCurrent()
        shadowOf(Looper.getMainLooper()).idle()
        testDispatcher.scheduler.runCurrent()
        compose.waitForIdle()
    }

    @Test
    fun unclaimedLocalServerShowsEscapeButtonsAndConnectRetryPreservesModeLocal() {
        claimed.set(false)
        authenticated.set(false)

        Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
            val activity = controller.get()
            invokeLocalSnapshot(activity, EinkLocalServerSnapshot(true, origin.url, "已就绪", GUARD_TOKEN))

            waitUntil {
                val st = stageOf(activity)
                st is EinkAppStage.ServerSetup && st.unclaimedHintUrl == origin.url
            }

            compose.onNodeWithText("本机书库尚未初始化管理员").assertIsDisplayed()
            compose.onNodeWithText("返回标准彩色模式").performScrollTo().assertIsDisplayed()
            compose.onNodeWithText("打开手机端设置").performScrollTo().assertIsDisplayed()

            // Re-probing via "连接检测" must never overwrite Mode.LOCAL with useEinkRemote.
            val reqBeforeRetry = recordedRequests.size
            compose.onNodeWithText("连接检测").performScrollTo().performClick()
            waitUntil {
                recordedRequests.size > reqBeforeRetry &&
                    !authBusyOf(activity) &&
                    stageOf(activity) is EinkAppStage.ServerSetup
            }
            val prefs = AppBootstrapPrefs(app)
            assertEquals(AppBootstrapPrefs.Mode.LOCAL, prefs.mode())
            assertTrue(prefs.isEinkMode())
            assertEquals("", prefs.remoteUrl())

            // Escape button: open phone settings without finishing activity.
            compose.onNodeWithText("打开手机端设置").performScrollTo().performClick()
            drainComposeAndMainLooper()
            val settingsIntent = shadowOf(activity).nextStartedActivity
            assertNotNull(settingsIntent)
            assertEquals(SettingsActivity::class.java.name, settingsIntent.component?.className)
            assertFalse(activity.isFinishing)

            // Escape button: return to standard color mode preserving Mode.LOCAL.
            compose.onNodeWithText("返回标准彩色模式").performScrollTo().performClick()
            drainComposeAndMainLooper()
            assertEquals(AppBootstrapPrefs.Mode.LOCAL, prefs.mode())
            assertFalse(prefs.isEinkMode())
            val mainIntent = shadowOf(activity).nextStartedActivity
            assertNotNull(mainIntent)
            assertEquals(StandardMihonActivity::class.java.name, mainIntent.component?.className)
            assertTrue(activity.isFinishing)
        }
    }

    @Test
    fun localLoginHidesSwitchServerBackExitsAndLogoutReinjectsGuardCookie() {
        PlatformCookieStore.setCookie(origin.url, "fk115_session=initial-local-sess; Path=/; HttpOnly")

        Robolectric.buildActivity(EinkBookshelfActivity::class.java).setup().use { controller ->
            val activity = controller.get()
            invokeLocalSnapshot(activity, EinkLocalServerSnapshot(true, origin.url, "已就绪", GUARD_TOKEN))

            waitUntil { stageOf(activity) == EinkAppStage.Shelf }

            // Explicit logout clears session cookie but immediately re-injects fk115_mobile_guard.
            invokePrivate(activity, "handleLogout")
            waitUntil { stageOf(activity) is EinkAppStage.Login }

            val localEndpoint = EndpointSession.localEmbedded(origin)
            val cookiesAfterLogout = ServerHttp.cookies(localEndpoint, origin.url + "/admin/api/auth/login")
            assertTrue(
                "Logout in LOCAL mode must preserve fk115_mobile_guard; got=$cookiesAfterLogout",
                cookiesAfterLogout.contains("${ServerHttp.GUARD}=$GUARD_TOKEN"),
            )
            assertFalse(
                "Logout must clear fk115_session; got=$cookiesAfterLogout",
                cookiesAfterLogout.contains("fk115_session="),
            )

            // Local login UI hides "换服务器" and renders standard-mode escape controls.
            compose.onAllNodesWithText("换服务器").assertCountEquals(0)
            compose.onNodeWithText("返回标准彩色模式").performScrollTo().assertIsDisplayed()
            compose.onNodeWithText("打开手机端设置").performScrollTo().assertIsDisplayed()

            // Back action on LOCAL Login returns false (exits activity) instead of navigating to ServerSetup.
            val backConsumed = invokePrivate(activity, "handleBackAction") as Boolean
            assertFalse("Back on LOCAL Login must return false", backConsumed)
            assertTrue("Stage must stay Login rather than ServerSetup", stageOf(activity) is EinkAppStage.Login)

            // Re-login succeeds against the strict loopbackGuard server (no 404).
            invokePrivate(
                activity,
                "handleLoginRequest",
                arrayOf(String::class.java, String::class.java),
                "admin",
                "secret-pass",
            )
            waitUntil { stageOf(activity) == EinkAppStage.Shelf }

            // Defensive check: handleSwitchServer in LOCAL mode keeps Mode.LOCAL, keeps guard cookie,
            // and routes to Login instead of ServerSetup.
            invokePrivate(activity, "handleSwitchServer")
            waitUntil { stageOf(activity) is EinkAppStage.Login }

            val prefs = AppBootstrapPrefs(app)
            assertEquals(AppBootstrapPrefs.Mode.LOCAL, prefs.mode())
            assertTrue(prefs.isEinkMode())
            val cookiesAfterSwitch = ServerHttp.cookies(localEndpoint, origin.url + "/admin/api/auth/login")
            assertTrue(
                "handleSwitchServer in LOCAL mode must retain fk115_mobile_guard; got=$cookiesAfterSwitch",
                cookiesAfterSwitch.contains("${ServerHttp.GUARD}=$GUARD_TOKEN"),
            )
        }
    }

    private fun invokeLocalSnapshot(activity: EinkBookshelfActivity, snap: EinkLocalServerSnapshot) {
        invokePrivate(
            activity,
            "handleLocalServerSnapshot",
            arrayOf(EinkLocalServerSnapshot::class.java),
            snap,
        )
    }

    private fun stageOf(activity: EinkBookshelfActivity): EinkAppStage =
        invokePrivate(activity, "getStage") as EinkAppStage

    private fun authBusyOf(activity: EinkBookshelfActivity): Boolean =
        invokePrivate(activity, "getAuthBusy") as Boolean

    private fun invokePrivate(
        target: Any,
        name: String,
        paramTypes: Array<Class<*>> = emptyArray(),
        vararg args: Any?,
    ): Any? {
        val method = target.javaClass.getDeclaredMethod(name, *paramTypes)
        method.isAccessible = true
        return method.invoke(target, *args)
    }

    private fun drainComposeAndMainLooper() {
        repeat(3) {
            Snapshot.sendApplyNotifications()
            testDispatcher.scheduler.runCurrent()
            shadowOf(Looper.getMainLooper()).idleFor(25, TimeUnit.MILLISECONDS)
            testDispatcher.scheduler.runCurrent()
            compose.waitForIdle()
        }
    }

    private fun waitUntil(timeoutSeconds: Long = 10L, condition: () -> Boolean) {
        val deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(timeoutSeconds)
        val looper = shadowOf(Looper.getMainLooper())
        while (System.nanoTime() < deadline) {
            Snapshot.sendApplyNotifications()
            testDispatcher.scheduler.runCurrent()
            looper.idleFor(25, TimeUnit.MILLISECONDS)
            testDispatcher.scheduler.runCurrent()
            compose.waitForIdle()
            if (condition()) return
            Thread.sleep(20)
        }
        drainComposeAndMainLooper()
        assertTrue("Condition not satisfied within ${timeoutSeconds}s", condition())
    }

    private fun json(status: Int, body: String): LocalTestHttpServer.Response =
        LocalTestHttpServer.Response(status, if (status == 200) "OK" else "Error")
            .setHeader("Content-Type", "application/json; charset=utf-8")
            .body(body)

    private companion object {
        const val GUARD_TOKEN = "local-guard-tok-4100"
    }
}
