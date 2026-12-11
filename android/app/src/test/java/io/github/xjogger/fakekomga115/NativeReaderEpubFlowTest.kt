package io.github.xjogger.fakekomga115

import android.app.Activity
import android.content.ComponentName
import android.content.Intent
import android.content.IntentFilter
import android.os.Looper
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createEmptyComposeRule
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.core.content.FileProvider
import io.github.xjogger.fakekomga115.reader.data.ReaderApi
import io.github.xjogger.fakekomga115.reader.model.EpubExportHelper
import io.github.xjogger.fakekomga115.reader.model.ReadingMode
import io.github.xjogger.fakekomga115.reader.viewer.ViewerSpec
import io.github.xjogger.fakekomga115.shell.LocalTestHttpServer
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import io.github.xjogger.fakekomga115.shell.ServerHttp
import io.github.xjogger.fakekomga115.shell.ServerOrigin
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
import java.util.Collections
import java.util.UUID
import java.util.concurrent.TimeUnit

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34], qualifiers = "zh-rCN-w393dp-h820dp-notnight-mdpi")
class NativeReaderEpubFlowTest {
    @get:Rule
    val compose = createEmptyComposeRule()

    private lateinit var server: LocalTestHttpServer
    private lateinit var origin: ServerOrigin
    private val requestedPaths = Collections.synchronizedList(mutableListOf<String>())
    private val settingsPatches = Collections.synchronizedList(mutableListOf<String>())

    @Before
    fun setUp() {
        resetFileProviderCache()
        ServerHttp.init(RuntimeEnvironment.getApplication())
        PlatformCookieStore.clearAll()
        requestedPaths.clear()
        settingsPatches.clear()
        server = LocalTestHttpServer { req ->
            requestedPaths += "${req.method} ${req.path}"
            when {
                req.path == "/api/v1/users/me" -> json(200, """{"id":"reader-1","roles":["USER"]}""")
                req.path == "/api/v1/series/s1" -> json(
                    200,
                    """{"id":"s1","name":"测试漫画","metadata":{"title":"测试漫画","readingDirection":"","readingDirectionLock":false}}""",
                ).setHeader("X-FK115-Reading-Direction-Explicit", "1")
                req.path == "/api/v1/client-settings/user/list" -> json(200, """{}""")
                req.path == "/api/v1/client-settings/user" && req.method == "PATCH" -> {
                    settingsPatches += String(req.body, Charsets.UTF_8)
                    LocalTestHttpServer.Response(204, "No Content")
                }
                req.path == "/admin/api/me" -> json(404, """{"error":"NOT_FOUND"}""")
                req.path == "/api/v1/books/epub-reflow" -> json(
                    200,
                    """{
                        "id":"epub-reflow",
                        "seriesId":"s1",
                        "name":"特典小説.epub",
                        "epubLayout":"unknown",
                        "readingDirectionHint":"",
                        "fileDownloadUrl":"/api/v1/books/epub-reflow/file",
                        "metadata":{"title":"特典小説","number":"2"}
                    }""",
                )
                req.path == "/api/v1/books/epub-reflow/pages" -> json(
                    422,
                    """{
                        "error":"EPUB_REFLOW_UNSUPPORTED",
                        "code":"EPUB_REFLOW_UNSUPPORTED",
                        "message":"reflowable epub unsupported",
                        "fileDownloadUrl":"/api/v1/books/epub-reflow/file"
                    }""",
                )
                req.path == "/api/v1/books/epub-reflow/file" -> LocalTestHttpServer.Response(200, "OK")
                    .setHeader("Content-Type", EpubExportHelper.EPUB_MIME_TYPE)
                    .setHeader(
                        "Content-Disposition",
                        """attachment; filename="bonus.epub"; filename*=UTF-8''%E7%89%B9%E5%85%B8%E5%B0%8F%E8%AA%AC.epub""",
                    )
                    .body("PK\u0003\u0004mock-epub-content")
                req.path == "/api/v1/books/epub-reflow/next" -> json(
                    200,
                    """{
                        "id":"epub-next-drm",
                        "seriesId":"s1",
                        "name":"Vol03.epub",
                        "epubLayout":"drm",
                        "fileDownloadUrl":"/api/v1/books/epub-next-drm/file",
                        "metadata":{"title":"第三卷（DRM）","number":"3"}
                    }""",
                )
                req.path == "/api/v1/books/epub-next-drm" -> json(
                    200,
                    """{
                        "id":"epub-next-drm",
                        "seriesId":"s1",
                        "name":"Vol03.epub",
                        "epubLayout":"drm",
                        "fileDownloadUrl":"/api/v1/books/epub-next-drm/file",
                        "metadata":{"title":"第三卷（DRM）","number":"3"}
                    }""",
                )
                req.path == "/api/v1/books/epub-next-drm/pages" -> json(
                    422,
                    """{
                        "error":"EPUB_DRM_UNSUPPORTED",
                        "code":"EPUB_DRM_UNSUPPORTED",
                        "message":"drm epub unsupported",
                        "fileDownloadUrl":"/api/v1/books/epub-next-drm/file"
                    }""",
                )
                req.path == "/api/v1/books/epub-next-drm/next" -> json(404, """{"error":"NOT_FOUND"}""")
                req.path == "/api/v1/books/cold-comic-ltr" -> json(
                    200,
                    """{
                        "id":"cold-comic-ltr",
                        "seriesId":"s1",
                        "name":"Vol01.epub",
                        "epubLayout":"unknown",
                        "readingDirectionHint":"",
                        "fileDownloadUrl":"/api/v1/books/cold-comic-ltr/file",
                        "metadata":{"title":"第一卷","number":"1"}
                    }""",
                )
                req.path == "/api/v1/books/cold-comic-ltr/pages" -> json(
                    200,
                    """[{"number":1,"fileName":"01.jpg","mediaType":"image/jpeg","sizeBytes":128}]""",
                ).setHeader(ReaderApi.READING_DIRECTION_HEADER, "ltr")
                req.path == "/api/v1/books/cold-comic-ltr/next" -> json(
                    200,
                    """{
                        "id":"cold-comic-rtl",
                        "seriesId":"s1",
                        "name":"Vol02.epub",
                        "epubLayout":"unknown",
                        "readingDirectionHint":"",
                        "fileDownloadUrl":"/api/v1/books/cold-comic-rtl/file",
                        "metadata":{"title":"第二卷","number":"2"}
                    }""",
                )
                req.path == "/api/v1/books/cold-comic-rtl" -> json(
                    200,
                    """{
                        "id":"cold-comic-rtl",
                        "seriesId":"s1",
                        "name":"Vol02.epub",
                        "epubLayout":"unknown",
                        "readingDirectionHint":"",
                        "fileDownloadUrl":"/api/v1/books/cold-comic-rtl/file",
                        "metadata":{"title":"第二卷","number":"2"}
                    }""",
                )
                req.path == "/api/v1/books/cold-comic-rtl/pages" -> json(
                    200,
                    """[{"number":1,"fileName":"01.jpg","mediaType":"image/jpeg","sizeBytes":128}]""",
                ).setHeader(ReaderApi.READING_DIRECTION_HEADER, "rtl")
                req.path.startsWith("/api/v1/books/") && req.path.endsWith("/load-status") ->
                    json(200, """{"bookId":"cold-comic-ltr","stage":"idle","active":false}""")
                else -> json(404, """{"error":"NOT_FOUND"}""")
            }
        }
        origin = ServerOrigin.parse(server.url())
        PlatformCookieStore.setCookie(origin.url, "fk115_session=sess-${UUID.randomUUID()}")
    }

    @After
    fun tearDown() {
        server.close()
        shadowOf(Looper.getMainLooper()).idle()
        resetFileProviderCache()
    }

    private fun resetFileProviderCache() {
        val field = FileProvider::class.java.getDeclaredField("sCache")
        field.isAccessible = true
        (field.get(null) as? MutableMap<*, *>)?.clear()
    }

    @Test
    fun reflowEpubShowsFriendlyCardSupportsSkipToNextAndReturnsRefreshSignal() {
        val intent = launchIntent("epub-reflow")
        Robolectric.buildActivity(NativeReaderActivity::class.java, intent).use { controller ->
            val activity = controller.setup().get()
            waitUntil { nodeExists("跳过此卷，阅读下一卷") }

            compose.onNodeWithText("文字排版型 EPUB").assertIsDisplayed()
            compose.onNodeWithText(
                "该文件为重排文字版电子书，不支持按漫画页面阅读。可下载原 EPUB 文件使用电子书阅读器打开，或通过 Kobo 无线同步阅读。",
            ).assertIsDisplayed()
            compose.onNodeWithText("下载 / 外部打开 EPUB").assertIsDisplayed()
            compose.onNodeWithText("返回详情页").assertIsDisplayed()

            // Register an external EPUB reader and verify clicking download/open fetches the file and fires ACTION_VIEW.
            val app = RuntimeEnvironment.getApplication()
            val externalViewer = ComponentName("org.koreader.launcher", "org.koreader.launcher.MainActivity")
            val shadowPm = shadowOf(app.packageManager)
            shadowPm.addActivityIfNotPresent(externalViewer)
            shadowPm.addIntentFilterForActivity(
                externalViewer,
                IntentFilter(Intent.ACTION_VIEW).apply {
                    addCategory(Intent.CATEGORY_DEFAULT)
                    addDataScheme("content")
                    addDataType(EpubExportHelper.EPUB_MIME_TYPE)
                },
            )
            compose.onNodeWithText("下载 / 外部打开 EPUB").performClick()
            waitUntil { shadowOf(activity).peekNextStartedActivity() != null }
            val launched = shadowOf(activity).nextStartedActivity
            assertEquals(Intent.ACTION_VIEW, launched.action)
            assertEquals(EpubExportHelper.EPUB_MIME_TYPE, launched.type)
            assertEquals("content", launched.data?.scheme)
            assertTrue(requestedPaths.contains("GET /api/v1/books/epub-reflow/file"))

            // Click skip button to advance past the bonus novel to the next volume.
            compose.onNodeWithText("跳过此卷，阅读下一卷").performClick()
            waitUntil { nodeExists("受 DRM 保护的 EPUB") }
            compose.onNodeWithText("受 DRM 保护的 EPUB").assertIsDisplayed()
            compose.onNodeWithText("该 EPUB 文件包含 DRM 加密保护，暂不支持解析阅读。").assertIsDisplayed()
            assertTrue(requestedPaths.contains("GET /api/v1/books/epub-next-drm/pages"))

            // Click return button and verify RESULT_OK carries the refresh signal for WebView detail badges.
            compose.onNodeWithText("返回详情页").performClick()
            waitUntil { activity.isFinishing }
            val shadow = shadowOf(activity)
            assertEquals(Activity.RESULT_OK, shadow.resultCode)
            val result = shadow.resultIntent
            assertNotNull(result)
            assertTrue(result.getBooleanExtra("refresh", false))
            assertEquals("epub-next-drm", result.getStringExtra("bookId"))
            assertEquals("reader-1", result.getStringExtra("userId"))
        }
    }

    @Test
    fun coldComicEpubAppliesPagesReadingDirectionHeaderAndUpdatesAcrossNextVolumeWithoutPollutingSeriesSettings() {
        val intent = launchIntent("cold-comic-ltr")
        Robolectric.buildActivity(NativeReaderActivity::class.java, intent).use { controller ->
            val activity = controller.setup().get()
            waitUntil { viewerSpecOf(activity) != null }
            val firstSpec = viewerSpecOf(activity)
            assertNotNull(firstSpec)
            assertEquals(ReadingMode.LEFT_TO_RIGHT, firstSpec!!.effectiveMode)
            assertTrue("Applying book direction hint must not persist series overrides", settingsPatches.isEmpty())

            // Advance to next volume whose /pages response header declares RTL.
            activity.transition(forward = true)
            waitUntil {
                requestedPaths.contains("GET /api/v1/books/cold-comic-rtl/pages") &&
                    viewerSpecOf(activity)?.effectiveMode == ReadingMode.RIGHT_TO_LEFT
            }
            assertEquals(ReadingMode.RIGHT_TO_LEFT, viewerSpecOf(activity)?.effectiveMode)
            assertTrue("Advancing to next EPUB must not persist series overrides", settingsPatches.isEmpty())

            activity.finish()
            waitUntil { activity.isFinishing }
            val shadow = shadowOf(activity)
            assertEquals(Activity.RESULT_OK, shadow.resultCode)
            assertTrue(shadow.resultIntent.getBooleanExtra("refresh", false))
            assertFalse(shadow.resultIntent.hasExtra("progress"))
        }
    }

    private fun launchIntent(bookId: String): Intent {
        val session = ReaderPreferences.Session(origin, false)
        return Intent(RuntimeEnvironment.getApplication(), NativeReaderActivity::class.java)
            .putExtra("origin", origin.url)
            .putExtra("local", false)
            .putExtra("sessionKey", session.key)
            .putExtra("seriesId", "s1")
            .putExtra("bookId", bookId)
            .putExtra("page", 1)
            .putExtra("incognito", false)
            .putExtra("einkMode", false)
    }

    private fun viewerSpecOf(activity: NativeReaderActivity): ViewerSpec? {
        val method = NativeReaderActivity::class.java.getDeclaredMethod("getViewerSpec")
        method.isAccessible = true
        return method.invoke(activity) as? ViewerSpec
    }

    private fun nodeExists(text: String): Boolean =
        runCatching { compose.onNodeWithText(text).fetchSemanticsNode(); true }.getOrDefault(false)

    private fun waitUntil(timeoutSeconds: Long = 8, condition: () -> Boolean) {
        val deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(timeoutSeconds)
        val looper = shadowOf(Looper.getMainLooper())
        while (System.nanoTime() < deadline) {
            looper.idleFor(25, TimeUnit.MILLISECONDS)
            compose.waitForIdle()
            if (condition()) return
            Thread.sleep(20)
        }
        assertTrue("Condition was not satisfied within ${timeoutSeconds}s", condition())
    }

    private fun json(status: Int, body: String): LocalTestHttpServer.Response =
        LocalTestHttpServer.Response(status, if (status == 200) "OK" else "Error")
            .setHeader("Content-Type", "application/json; charset=utf-8")
            .body(body)
}
