package io.github.xjogger.fakekomga115.reader.model

import android.content.ComponentName
import android.content.Intent
import android.content.IntentFilter
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import androidx.core.content.FileProvider
import io.github.xjogger.fakekomga115.reader.data.ReaderApi
import io.github.xjogger.fakekomga115.reader.data.ReaderHttpError
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import kotlinx.coroutines.runBlocking
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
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
import java.util.UUID

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class EpubExportHelperTest {
    private val context get() = RuntimeEnvironment.getApplication()

    @Before
    fun clearCache() {
        resetFileProviderCache()
        File(context.cacheDir, "shared_books").deleteRecursively()
        PlatformCookieStore.clearAll()
    }

    private fun resetFileProviderCache() {
        val field = FileProvider::class.java.getDeclaredField("sCache")
        field.isAccessible = true
        (field.get(null) as? MutableMap<*, *>)?.clear()
    }

    @Test
    fun parsesContentDispositionAndSanitizesEpubFileNames() {
        assertEquals(
            "特典小説.epub",
            EpubExportHelper.resolveEpubFileName(
                """attachment; filename="____.epub"; filename*=UTF-8''%E7%89%B9%E5%85%B8%E5%B0%8F%E8%AA%AC.epub""",
                "fallback",
            ),
        )
        assertEquals(
            "Vol+01.kepub.epub",
            EpubExportHelper.resolveEpubFileName(
                """attachment; filename="fallback.epub"; filename*=UTF-8''Vol+01.kepub.epub""",
                "ignored",
            ),
        )
        assertEquals(
            "evil.epub",
            EpubExportHelper.resolveEpubFileName(
                """attachment; filename="../../evil.epub"""",
                "fallback",
            ),
        )
        assertEquals(
            "第1卷.epub",
            EpubExportHelper.resolveEpubFileName(null, "第1卷"),
        )
    }

    @Test
    fun downloadsToShareCacheBuildsFileProviderViewIntentAndChecksExternalViewers() = runBlocking {
        val origin = ServerOrigin.parse("https://manga.example.com")
        PlatformCookieStore.setCookie(origin.url, "fk115_session=s-${UUID.randomUUID()}")
        val epubBytes = "PK\u0003\u0004dummy-epub-content".toByteArray()
        val client = OkHttpClient.Builder().addInterceptor { chain ->
            val req = chain.request()
            if (req.url.encodedPath == "/api/v1/users/me") {
                Response.Builder().request(req).protocol(Protocol.HTTP_1_1).code(200).message("OK")
                    .body("""{"id":"u1"}""".toResponseBody()).build()
            } else {
                Response.Builder().request(req).protocol(Protocol.HTTP_1_1).code(200).message("OK")
                    .header("Content-Type", EpubExportHelper.EPUB_MIME_TYPE)
                    .header(
                        "Content-Disposition",
                        """attachment; filename="novel.epub"; filename*=UTF-8''%E7%89%B9%E5%85%B8%E5%B0%8F%E8%AA%AC.epub""",
                    )
                    .body(epubBytes.toResponseBody()).build()
            }
        }.build()
        val api = ReaderApi(ReaderPreferences.Session(origin, false), foregroundClient = client)
        api.identify()

        val downloaded = EpubExportHelper.downloadToShareCache(
            context, api, "/api/v1/books/b1/file", "fallback.epub",
        )
        assertEquals("特典小説.epub", downloaded.displayName)
        assertTrue(downloaded.file.isFile)
        assertEquals(epubBytes.size.toLong(), downloaded.file.length())

        val viewIntent = EpubExportHelper.createViewIntent(context, downloaded)
        assertEquals(Intent.ACTION_VIEW, viewIntent.action)
        assertEquals(EpubExportHelper.EPUB_MIME_TYPE, viewIntent.type)
        assertEquals("content", viewIntent.data?.scheme)
        assertEquals("${context.packageName}.fileprovider", viewIntent.data?.authority)
        assertTrue((viewIntent.flags and Intent.FLAG_GRANT_READ_URI_PERMISSION) != 0)
        // Ensure no credentials or server URL leak into the external Intent.
        assertFalse(viewIntent.dataString.orEmpty().contains("manga.example.com"))
        assertFalse(viewIntent.dataString.orEmpty().contains("fk115_session"))

        // Without any registered external EPUB viewer, launchExternalViewer returns false gracefully.
        assertFalse(EpubExportHelper.launchExternalViewer(context, downloaded))

        // Register a mock external reader app and verify launchExternalViewer succeeds.
        val externalViewer = ComponentName("org.koreader.launcher", "org.koreader.launcher.MainActivity")
        val shadowPm = shadowOf(context.packageManager)
        shadowPm.addActivityIfNotPresent(externalViewer)
        shadowPm.addIntentFilterForActivity(
            externalViewer,
            IntentFilter(Intent.ACTION_VIEW).apply {
                addCategory(Intent.CATEGORY_DEFAULT)
                addDataScheme("content")
                addDataType(EpubExportHelper.EPUB_MIME_TYPE)
            },
        )
        assertEquals(1, EpubExportHelper.externalViewerCount(context, viewIntent))
        assertTrue(EpubExportHelper.launchExternalViewer(context, downloaded))
        val started = shadowOf(context).nextStartedActivity
        assertNotNull(started)
        assertEquals(Intent.ACTION_VIEW, started.action)
        assertEquals(EpubExportHelper.EPUB_MIME_TYPE, started.type)
    }

    @Test
    fun deletesPartialFileIfSessionChangesMidDownload() = runBlocking {
        val origin = ServerOrigin.parse("https://manga.example.com")
        PlatformCookieStore.setCookie(origin.url, "fk115_session=user-a")
        val client = OkHttpClient.Builder().addInterceptor { chain ->
            val req = chain.request()
            if (req.url.encodedPath == "/api/v1/users/me") {
                Response.Builder().request(req).protocol(Protocol.HTTP_1_1).code(200).message("OK")
                    .body("""{"id":"user-a"}""".toResponseBody()).build()
            } else {
                // Switch account session while request is in flight.
                PlatformCookieStore.setCookie(origin.url, "fk115_session=user-b")
                Response.Builder().request(req).protocol(Protocol.HTTP_1_1).code(200).message("OK")
                    .body("epub-bytes".toResponseBody()).build()
            }
        }.build()
        val api = ReaderApi(ReaderPreferences.Session(origin, false), foregroundClient = client)
        api.identify()

        val error = runCatching {
            EpubExportHelper.downloadToShareCache(context, api, "/api/v1/books/b1/file", "novel.epub")
        }.exceptionOrNull() as? ReaderHttpError
        assertNotNull(error)
        assertEquals(409, error!!.status)
        val remaining = File(context.cacheDir, "shared_books").listFiles().orEmpty()
        assertEquals(0, remaining.size)
    }

    @Test
    fun formatsDownloadProgress() {
        assertEquals("正在下载 EPUB… 50%", EpubExportHelper.formatDownloadProgress(512, 1024))
        assertEquals("正在下载 EPUB… 2.0 MiB", EpubExportHelper.formatDownloadProgress(2L * 1024 * 1024, -1))
        assertEquals("正在下载 EPUB…", EpubExportHelper.formatDownloadProgress(0, -1))
    }
}
