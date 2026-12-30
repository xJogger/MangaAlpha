package io.github.xjogger.fakekomga115.shell

import android.Manifest
import android.app.Application
import android.app.Notification
import android.app.NotificationManager
import android.content.Context
import android.content.Intent
import android.content.pm.PackageInfo
import android.net.Uri
import android.os.Environment
import android.os.Looper
import android.util.Base64
import android.view.ViewGroup
import android.webkit.CookieManager
import android.webkit.JavascriptInterface
import android.webkit.ServiceWorkerClient
import android.webkit.ServiceWorkerController
import android.webkit.ServiceWorkerWebSettings
import android.webkit.WebSettings
import android.webkit.WebView
import androidx.core.content.FileProvider
import io.github.xjogger.fakekomga115.MainActivity
import io.github.xjogger.fakekomga115.i18n.AppStrings
import io.github.xjogger.fakekomga115.updater.AutoUpdateChecker
import okhttp3.OkHttpClient
import org.junit.After
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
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
import org.robolectric.annotation.Implementation
import org.robolectric.annotation.Implements
import org.robolectric.shadows.ShadowEnvironment
import org.robolectric.shadows.ShadowToast
import org.robolectric.shadows.ShadowWebView
import java.io.File
import java.io.IOException
import java.nio.charset.StandardCharsets
import java.security.MessageDigest
import java.util.UUID
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class WebViewDownloadBridgeTest {
    private val app: Application get() = RuntimeEnvironment.getApplication()
    private val servers = mutableListOf<LocalTestHttpServer>()
    private val cleanupDirs = mutableListOf<File>()

    private data class SavedCommit(
        val displayName: String,
        val mimeType: String,
        val bytes: ByteArray,
        val uri: Uri?,
    )

    private class RecordingDestination(
        private val uriFactory: (Int, String) -> Uri? = { idx, _ -> Uri.parse("content://test.downloads/$idx") },
    ) : DownloadDestination {
        val commits = CopyOnWriteArrayList<SavedCommit>()
        private val onCommitListeners = CopyOnWriteArrayList<() -> Unit>()

        fun awaitCount(expected: Int, timeoutSec: Long = 5L) {
            val deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(timeoutSec)
            while (System.nanoTime() < deadline) {
                shadowOf(Looper.getMainLooper()).idle()
                if (commits.size >= expected) return
                Thread.sleep(15L)
            }
            shadowOf(Looper.getMainLooper()).idle()
            assertTrue("Expected >= $expected commits, got ${commits.size}", commits.size >= expected)
        }

        override suspend fun commit(
            context: Context,
            stagedFile: File,
            displayName: String,
            mimeType: String,
        ): SavedDownload {
            val bytes = stagedFile.readBytes()
            val idx = commits.size + 1
            val uri = uriFactory(idx, displayName)
            commits.add(SavedCommit(displayName, mimeType, bytes, uri))
            for (listener in onCommitListeners) listener()
            return SavedDownload(
                contentUri = uri,
                displayName = displayName,
                mimeType = mimeType,
                bytesWritten = bytes.size.toLong(),
            )
        }
    }

    @Before
    fun setUp() {
        AppStrings.resetForTest()
        PlatformCookieStore.clearAll()
        DiagnosticsLog.clearAndroidOnly(app)
        File(app.cacheDir, AppDownloadEngine.STAGING_DIR_NAME).deleteRecursively()
        ShadowToast.reset()
        app.getSystemService(NotificationManager::class.java)?.cancelAll()
    }

    @After
    fun tearDown() {
        for (server in servers) server.close()
        servers.clear()
        for (dir in cleanupDirs) dir.deleteRecursively()
        cleanupDirs.clear()
        PlatformCookieStore.clearAll()
        DiagnosticsLog.clearAndroidOnly(app)
        File(app.cacheDir, AppDownloadEngine.STAGING_DIR_NAME).deleteRecursively()
        AppStrings.resetForTest()
    }

    private fun startServer(handler: LocalTestHttpServer.Handler): LocalTestHttpServer =
        LocalTestHttpServer(handler).also { servers.add(it) }

    private fun stagingPartFiles(): List<File> =
        File(app.cacheDir, AppDownloadEngine.STAGING_DIR_NAME)
            .listFiles()
            ?.filter { it.isFile && it.name.endsWith(".part") }
            .orEmpty()

    private fun sha256Hex(bytes: ByteArray): String =
        MessageDigest.getInstance("SHA-256").digest(bytes).joinToString("") { "%02x".format(it) }

    private fun awaitCondition(timeoutSec: Long = 5L, predicate: () -> Boolean) {
        val deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(timeoutSec)
        while (System.nanoTime() < deadline) {
            shadowOf(Looper.getMainLooper()).idle()
            if (predicate()) return
            Thread.sleep(15L)
        }
        shadowOf(Looper.getMainLooper()).idle()
        assertTrue("Timed out waiting for condition", predicate())
    }

    @Test
    fun downloadGetSingleShotStreamsRfc5987FileAndSurvivesNavigation() {
        shadowOf(app).grantPermissions(Manifest.permission.POST_NOTIFICATIONS)
        val payload = ByteArray(128 * 1024) { ((it * 31) % 251).toByte() }
        val getHits = AtomicInteger(0)
        var capturedReq: LocalTestHttpServer.Request? = null
        val slowStarted = CountDownLatch(1)
        val releaseSlow = CountDownLatch(1)

        val server = startServer { req ->
            getHits.incrementAndGet()
            capturedReq = req
            if (req.path == "/api/v1/books/b1/file") {
                slowStarted.countDown()
                releaseSlow.await(5, TimeUnit.SECONDS)
            }
            LocalTestHttpServer.Response(200, "OK")
                .setHeader("Content-Type", "application/epub+zip")
                .setHeader(
                    "Content-Disposition",
                    """attachment; filename="book.epub"; filename*=UTF-8''%E8%BF%B7%E5%AE%AB%E9%A5%AD-%E7%AC%AC01%E5%8D%B7.epub""",
                )
                .body(payload)
        }

        val origin = ServerOrigin.parse(server.url())
        CookieManager.getInstance().setCookie(origin.url, "fk115_session=web-sess-42; Path=/")
        val dest = RecordingDestination()
        val presenter = DownloadNotificationPresenter(app, viewerChecker = { true })
        val bridge = WebViewDownloadBridge(
            context = app,
            requestStoragePermission = {},
            engine = AppDownloadEngine(httpClient = OkHttpClient(), destination = dest),
            presenter = presenter,
            requiresLegacyStoragePermission = { false },
        )
        try {
            bridge.updateSession(EndpointSession.remote(origin), "dev-std-1")
            bridge.updateCurrentPageUrl("${origin.url}/series/s1")

            assertTrue(bridge.downloadGet("/api/v1/books/b1/file", "fallback.epub"))
            assertTrue("Expected HTTP GET to start promptly", slowStarted.await(3, TimeUnit.SECONDS))

            // Navigating to another same-origin page must NOT cancel in-flight HTTP downloads.
            bridge.updateCurrentPageUrl("${origin.url}/libraries")
            releaseSlow.countDown()

            dest.awaitCount(1)
            awaitCondition { ShadowToast.getTextOfLatestToast()?.contains("迷宫饭-第01卷.epub") == true }

            assertEquals("downloadGet must perform strictly 1 HTTP GET", 1, getHits.get())
            assertEquals("迷宫饭-第01卷.epub", dest.commits[0].displayName)
            assertEquals("application/epub+zip", dest.commits[0].mimeType)
            assertEquals(sha256Hex(payload), sha256Hex(dest.commits[0].bytes))
            assertTrue(stagingPartFiles().isEmpty())

            val req = requireNotNull(capturedReq)
            assertEquals("GET", req.method)
            assertEquals("dev-std-1", req.header("X-FK115-Device-Id"))
            assertTrue(req.header("Cookie").orEmpty().contains("fk115_session=web-sess-42"))
            assertEquals("已保存到 Download/MangaAlpha/迷宫饭-第01卷.epub", ShadowToast.getTextOfLatestToast())

            // Verify completion notification has content:// + FLAG_GRANT_READ_URI_PERMISSION.
            val nm = shadowOf(app.getSystemService(NotificationManager::class.java))
            val posted = nm.allNotifications.lastOrNull()
            assertNotNull("Expected completion notification", posted)
            assertNotNull("Expected contentIntent on completion notification", posted!!.contentIntent)
            val savedIntent = shadowOf(posted.contentIntent).savedIntent
            assertEquals(Intent.ACTION_VIEW, savedIntent.action)
            assertEquals("content", savedIntent.data?.scheme)
            assertTrue((savedIntent.flags and Intent.FLAG_GRANT_READ_URI_PERMISSION) != 0)

            // Verify sanitized diagnostic log records event without leaking cookies/tokens or comic titles.
            val diag = DiagnosticsLog.buildAndroidExportText(app)
            assertTrue(diag.contains("android_download"))
            assertTrue(diag.contains("js_get"))
            assertTrue(diag.contains("ext=epub"))
            assertTrue(diag.contains("bytes=${payload.size}"))
            assertFalse("Diagnostics must never leak session cookie", diag.contains("web-sess-42"))
            assertFalse("Diagnostics must never leak comic title", diag.contains("迷宫饭"))
            assertFalse("Diagnostics must never leak volume name", diag.contains("第01卷"))
            assertFalse("Diagnostics must not log raw file= field", diag.contains("file="))
        } finally {
            bridge.cleanup()
        }
    }

    @Test
    fun downloadGetRejectsCrossOriginInvalidSchemesCrossOriginPageAndNon2xxErrors() {
        val serverHits = AtomicInteger(0)
        val evilHits = AtomicInteger(0)
        val evilServer = startServer {
            evilHits.incrementAndGet()
            LocalTestHttpServer.Response(200, "OK").body("evil")
        }
        val server = startServer { req ->
            serverHits.incrementAndGet()
            if (req.path == "/api/v1/missing") {
                LocalTestHttpServer.Response(404, "Not Found")
                    .setHeader("Content-Type", "application/json")
                    .body("""{"code":"NOT_FOUND","message":"文件已删除"}""")
            } else {
                LocalTestHttpServer.Response(500, "Internal Server Error")
                    .setHeader("Content-Type", "text/html")
                    .body("<html>Server Error</html>")
            }
        }

        val origin = ServerOrigin.parse(server.url())
        val dest = RecordingDestination()
        val bridge = WebViewDownloadBridge(
            context = app,
            requestStoragePermission = {},
            engine = AppDownloadEngine(httpClient = OkHttpClient(), destination = dest),
            presenter = DownloadNotificationPresenter(app, viewerChecker = { true }),
            requiresLegacyStoragePermission = { false },
        )
        try {
            bridge.updateSession(EndpointSession.remote(origin), "dev-1")

            // 1. Missing or cross-origin host page is rejected fail-closed.
            assertFalse(bridge.downloadGet("/api/v1/ok", "a.bin"))
            bridge.updateCurrentPageUrl("${evilServer.url()}/phish")
            assertFalse(bridge.downloadGet("/api/v1/ok", "a.bin"))
            assertEquals(0, serverHits.get())

            // 2. Valid host page, but cross-origin / invalid-scheme targets are rejected.
            bridge.updateCurrentPageUrl("${origin.url}/")
            assertFalse(bridge.downloadGet("${evilServer.url()}/steal.zip", "steal.zip"))
            assertFalse(bridge.downloadGet("//evil.example.com/steal.zip", "steal.zip"))
            assertFalse(bridge.downloadGet("javascript:alert(1)", "x.js"))
            assertFalse(bridge.downloadGet("file:///etc/passwd", "passwd"))
            assertFalse(bridge.downloadGet("content://com.example/secret", "s.bin"))
            assertFalse(bridge.downloadGet("data:text/plain;base64,SGVsbG8=", "d.txt"))
            assertFalse(bridge.downloadGet("blob:${origin.url}/uuid", "b.bin"))
            assertFalse(bridge.downloadGet("   ", "blank.bin"))
            assertEquals(0, evilHits.get())
            assertEquals(0, serverHits.get())

            // 3. Non-2xx response never commits error JSON/HTML to disk and surfaces server error toast.
            assertTrue(bridge.downloadGet("/api/v1/missing", "missing.cbz"))
            awaitCondition { !ShadowToast.getTextOfLatestToast().isNullOrBlank() && serverHits.get() == 1 }
            assertEquals(0, dest.commits.size)
            assertTrue(stagingPartFiles().isEmpty())
            assertTrue(
                "Expected server error message in toast, got '${ShadowToast.getTextOfLatestToast()}'",
                ShadowToast.getTextOfLatestToast()!!.contains("文件已删除") ||
                    ShadowToast.getTextOfLatestToast()!!.contains("不存在"),
            )

            ShadowToast.reset()
            assertTrue(bridge.downloadGet("/api/v1/boom", "boom.cbz"))
            awaitCondition { !ShadowToast.getTextOfLatestToast().isNullOrBlank() && serverHits.get() == 2 }
            assertEquals(0, dest.commits.size)
            assertTrue(stagingPartFiles().isEmpty())
        } finally {
            bridge.cleanup()
        }
    }

    @Test
    fun downloadPostStreamsSqliteWithRequiredCsrfHeadersAndExactBody() {
        val sqlitePayload = "SQLite format 3\u0000".toByteArray(StandardCharsets.UTF_8) +
            ByteArray(96 * 1024) { ((it * 13) % 251).toByte() }
        var capturedReq: LocalTestHttpServer.Request? = null
        val server = startServer { req ->
            capturedReq = req
            LocalTestHttpServer.Response(200, "OK")
                .setHeader("Content-Type", "application/vnd.sqlite3")
                .setHeader("Content-Disposition", """attachment; filename="extmeta-export.sqlite"""")
                .body(sqlitePayload)
        }
        val origin = ServerOrigin.parse(server.url())
        CookieManager.getInstance().setCookie(origin.url, "fk115_session=post-sess-99; Path=/")

        val dest = RecordingDestination()
        val bridge = WebViewDownloadBridge(
            context = app,
            requestStoragePermission = {},
            engine = AppDownloadEngine(httpClient = OkHttpClient(), destination = dest),
            presenter = DownloadNotificationPresenter(app, viewerChecker = { true }),
            requiresLegacyStoragePermission = { false },
        )
        try {
            bridge.updateSession(EndpointSession.remote(origin), "dev-post-1")
            bridge.updateCurrentPageUrl("${origin.url}/admin")

            val jsonBody = """{"libraryId":"lib-42","coverMode":"inline","coverQuality":"original"}"""
            assertTrue(bridge.downloadPost("/admin/api/metadata/export-library-source", jsonBody, "export.sqlite", "u-admin"))
            dest.awaitCount(1)

            val req = requireNotNull(capturedReq)
            assertEquals("POST", req.method)
            assertEquals("/admin/api/metadata/export-library-source", req.path)
            assertTrue(req.header("Content-Type").orEmpty().startsWith("application/json"))
            assertEquals(origin.url, req.header("Origin"))
            assertEquals("1", req.header("X-FK115-UI"))
            assertEquals("u-admin", req.header("X-FK115-User-Id"))
            assertEquals("dev-post-1", req.header("X-FK115-Device-Id"))
            assertTrue(req.header("Cookie").orEmpty().contains("fk115_session=post-sess-99"))
            assertEquals(jsonBody, String(req.body, StandardCharsets.UTF_8))

            assertEquals("extmeta-export.sqlite", dest.commits[0].displayName)
            assertEquals(sha256Hex(sqlitePayload), sha256Hex(dest.commits[0].bytes))
            assertTrue(stagingPartFiles().isEmpty())

            // Second allowlisted export path (ignoring surrounding whitespace) also succeeds.
            assertTrue(bridge.downloadPost("  /admin/api/metadata/mappings/export  ", "{}", "mappings.ndjson", "u-admin"))
            dest.awaitCount(2)
            assertEquals("/admin/api/metadata/mappings/export", requireNotNull(capturedReq).path)
        } finally {
            bridge.cleanup()
        }
    }

    @Test
    fun downloadPostRejectsNonAllowlistedSameOriginRoutesAndQueryInjection() {
        val serverHits = AtomicInteger(0)
        val server = startServer {
            serverHits.incrementAndGet()
            LocalTestHttpServer.Response(200, "OK").body("unexpected")
        }
        val origin = ServerOrigin.parse(server.url())
        val dest = RecordingDestination()
        val bridge = WebViewDownloadBridge(
            context = app,
            requestStoragePermission = {},
            engine = AppDownloadEngine(httpClient = OkHttpClient(), destination = dest),
            presenter = DownloadNotificationPresenter(app, viewerChecker = { true }),
            requiresLegacyStoragePermission = { false },
        )
        try {
            bridge.updateSession(EndpointSession.remote(origin), "dev-post-sec")
            bridge.updateCurrentPageUrl("${origin.url}/admin")

            val disallowedPaths = listOf(
                "/admin/api/users",
                "/admin/api/libraries",
                "/admin/api/extmeta/export",
                "/admin/api/metadata/export-library-source?debug=1",
                "/admin/api/metadata/mappings/export?preview=1",
                "/admin/api/metadata/export-library-source#frag",
                "/admin/api/metadata/export-library-source/",
                "/admin/api/metadata/../users",
                "${origin.url}/admin/api/metadata/export-library-source",
                "https://evil.example.com/admin/api/metadata/export-library-source",
                "",
                "   ",
            )
            for (path in disallowedPaths) {
                assertFalse("downloadPost must reject '$path'", bridge.downloadPost(path, "{}", "x.bin", "u-admin"))
            }
            assertEquals("Rejected POST routes must trigger 0 HTTP requests", 0, serverHits.get())
            assertEquals(0, dest.commits.size)
        } finally {
            bridge.cleanup()
        }
    }

    @Test
    fun diagnosticsLogNeverRecordsRealComicTitleOnSuccessFailureOrBlobAbort() {
        val payload = "cbz-bytes".toByteArray(StandardCharsets.UTF_8)
        val server = startServer { req ->
            if (req.path == "/api/v1/books/ok/file") {
                LocalTestHttpServer.Response(200, "OK")
                    .setHeader("Content-Type", "application/vnd.comicbook+zip")
                    .setHeader(
                        "Content-Disposition",
                        """attachment; filename*=UTF-8''%E7%BB%9D%E5%AF%86NSFW%E6%BC%AB%E7%94%BB.cbz""",
                    )
                    .body(payload)
            } else {
                LocalTestHttpServer.Response(404, "Not Found")
                    .setHeader("Content-Type", "application/json")
                    .body("""{"code":"NOT_FOUND","message":"不存在"}""")
            }
        }
        val origin = ServerOrigin.parse(server.url())
        val dest = RecordingDestination()
        val bridge = WebViewDownloadBridge(
            context = app,
            requestStoragePermission = {},
            engine = AppDownloadEngine(httpClient = OkHttpClient(), destination = dest),
            presenter = DownloadNotificationPresenter(app, viewerChecker = { true }),
            requiresLegacyStoragePermission = { false },
        )
        try {
            bridge.updateSession(EndpointSession.remote(origin), "dev-priv")
            bridge.updateCurrentPageUrl("${origin.url}/series/s1")

            assertTrue(bridge.downloadGet("/api/v1/books/ok/file", "绝密NSFW漫画.cbz"))
            dest.awaitCount(1)
            awaitCondition { DiagnosticsLog.buildAndroidExportText(app).contains("ext=cbz") }

            assertTrue(bridge.downloadGet("/api/v1/books/missing/file", "私密作品标题.SecretTag"))
            awaitCondition { DiagnosticsLog.buildAndroidExportText(app).contains("HTTP_404") }

            val tok = bridge.beginBlobDownload("隐藏同人志-第02话.kepub.epub", "application/epub+zip")
            assertTrue(tok.isNotEmpty())
            val oversizeB64 = Base64.encodeToString(ByteArray(WebViewDownloadBridge.MAX_BLOB_CHUNK_BYTES + 1) { 1 }, Base64.NO_WRAP)
            assertFalse(bridge.appendBlobChunk(tok, oversizeB64))

            val diag = DiagnosticsLog.buildAndroidExportText(app)
            assertTrue(diag.contains("ext=cbz"))
            assertTrue(diag.contains("ext=other"))
            assertTrue(diag.contains("ext=kepub.epub"))
            assertFalse("Diagnostics must never contain raw file= field", diag.contains("file="))
            for (secret in listOf("绝密", "NSFW", "私密", "SecretTag", "隐藏同人志")) {
                assertFalse("Diagnostics must never leak '$secret'", diag.contains(secret))
            }
        } finally {
            bridge.cleanup()
        }
    }

    @Test
    fun blobChunkProtocolAssemblesPayloadEnforces512KiBAnd64MiBLimitsAndCleansStaging() {
        shadowOf(app).grantPermissions(Manifest.permission.POST_NOTIFICATIONS)
        val origin = ServerOrigin.parse("https://manga.example.com")
        val dest = RecordingDestination()
        val bridge = WebViewDownloadBridge(
            context = app,
            requestStoragePermission = {},
            engine = AppDownloadEngine(httpClient = OkHttpClient(), destination = dest),
            presenter = DownloadNotificationPresenter(app, viewerChecker = { true }),
            requiresLegacyStoragePermission = { false },
        )
        try {
            // Cross-origin / unset page rejects beginBlobDownload.
            bridge.updateSession(EndpointSession.remote(origin), "dev-blob")
            assertEquals("", bridge.beginBlobDownload("diag.ndjson", "application/x-ndjson"))

            bridge.updateCurrentPageUrl("${origin.url}/admin")

            // 1. Multi-chunk assembly produces exact SHA-256 and deletes .part file.
            val part1 = """{"seq":1,"msg":"中文日志"}""" + "\n"
            val part2 = """{"seq":2,"msg":"second chunk"}""" + "\n"
            val expectedBytes = (part1 + part2).toByteArray(StandardCharsets.UTF_8)
            val token = bridge.beginBlobDownload("diagnostics.ndjson", "application/x-ndjson")
            assertTrue(token.isNotEmpty())
            assertEquals(1, stagingPartFiles().size)
            assertTrue(bridge.appendBlobChunk(token, Base64.encodeToString(part1.toByteArray(), Base64.NO_WRAP)))
            assertTrue(bridge.appendBlobChunk(token, Base64.encodeToString(part2.toByteArray(), Base64.NO_WRAP)))
            assertTrue(bridge.finishBlobDownload(token))
            dest.awaitCount(1)
            awaitCondition {
                ShadowToast.getTextOfLatestToast() == "已保存到 Download/MangaAlpha/diagnostics.ndjson" &&
                    stagingPartFiles().isEmpty()
            }

            assertEquals(1, dest.commits.size)
            assertEquals("diagnostics.ndjson", dest.commits[0].displayName)
            assertEquals("application/x-ndjson", dest.commits[0].mimeType)
            assertEquals(sha256Hex(expectedBytes), sha256Hex(dest.commits[0].bytes))
            assertTrue("Staged .part must be deleted after commit", stagingPartFiles().isEmpty())
            assertEquals("已保存到 Download/MangaAlpha/diagnostics.ndjson", ShadowToast.getTextOfLatestToast())
            // Repeating finish with consumed token returns false.
            assertFalse(bridge.finishBlobDownload(token))

            // 2. Single chunk > 512 KiB (524,289 bytes) is rejected and cleans .part.
            val overChunkToken = bridge.beginBlobDownload("oversize.bin", "application/octet-stream")
            assertTrue(overChunkToken.isNotEmpty())
            val overChunkB64 = Base64.encodeToString(ByteArray(WebViewDownloadBridge.MAX_BLOB_CHUNK_BYTES + 1) { 3 }, Base64.NO_WRAP)
            assertFalse(bridge.appendBlobChunk(overChunkToken, overChunkB64))
            assertTrue("Oversized chunk must delete .part immediately", stagingPartFiles().isEmpty())
            assertFalse(bridge.finishBlobDownload(overChunkToken))

            // 3. Invalid Base64 is rejected and cleans .part.
            val badB64Token = bridge.beginBlobDownload("corrupt.bin", "application/octet-stream")
            assertTrue(badB64Token.isNotEmpty())
            assertFalse(bridge.appendBlobChunk(badB64Token, "%%%invalid%%%"))
            assertTrue(stagingPartFiles().isEmpty())

            // 4. Total size > 64 MiB (128 * 512 KiB ok, +1 byte fails) aborts and cleans .part.
            val maxSizeToken = bridge.beginBlobDownload("huge.pprof", "application/octet-stream")
            assertTrue(maxSizeToken.isNotEmpty())
            val exactMaxChunkB64 = Base64.encodeToString(ByteArray(WebViewDownloadBridge.MAX_BLOB_CHUNK_BYTES) { 0x41 }, Base64.NO_WRAP)
            for (i in 0 until 128) {
                assertTrue("Chunk #$i up to 64 MiB must succeed", bridge.appendBlobChunk(maxSizeToken, exactMaxChunkB64))
            }
            val oneMoreByteB64 = Base64.encodeToString(byteArrayOf(0x42), Base64.NO_WRAP)
            assertFalse("Byte 64MiB+1 must fail", bridge.appendBlobChunk(maxSizeToken, oneMoreByteB64))
            assertTrue("64 MiB overflow must delete .part immediately", stagingPartFiles().isEmpty())
            assertFalse(bridge.finishBlobDownload(maxSizeToken))

            // 5. Concurrent blob cap (4) and explicit abort + cleanup.
            val tokens = (1..WebViewDownloadBridge.MAX_ACTIVE_BLOB_SESSIONS).map { idx ->
                bridge.beginBlobDownload("concurrent-$idx.txt", "text/plain").also { assertTrue(it.isNotEmpty()) }
            }
            assertEquals("", bridge.beginBlobDownload("fifth.txt", "text/plain"))
            assertEquals(WebViewDownloadBridge.MAX_ACTIVE_BLOB_SESSIONS, stagingPartFiles().size)

            bridge.abortBlobDownload(tokens[0])
            assertEquals(WebViewDownloadBridge.MAX_ACTIVE_BLOB_SESSIONS - 1, stagingPartFiles().size)
            assertFalse(bridge.appendBlobChunk(tokens[0], oneMoreByteB64))
        } finally {
            bridge.cleanup()
        }
        assertTrue("cleanup() must delete all remaining .part files", stagingPartFiles().isEmpty())
    }

    @Test
    fun onMainFramePageStartedAbortsOrphanBlobSessionsAndFreesAllSlots() {
        val origin = ServerOrigin.parse("https://manga.example.com")
        val dest = RecordingDestination()
        val bridge = WebViewDownloadBridge(
            context = app,
            requestStoragePermission = {},
            engine = AppDownloadEngine(httpClient = OkHttpClient(), destination = dest),
            presenter = DownloadNotificationPresenter(app, viewerChecker = { true }),
            requiresLegacyStoragePermission = { false },
        )
        try {
            bridge.updateSession(EndpointSession.remote(origin), "dev-reload")
            bridge.updateCurrentPageUrl("${origin.url}/admin")

            val tokens = (1..WebViewDownloadBridge.MAX_ACTIVE_BLOB_SESSIONS).map { idx ->
                bridge.beginBlobDownload("orphan-$idx.ndjson", "application/x-ndjson").also { assertTrue(it.isNotEmpty()) }
            }
            assertEquals("", bridge.beginBlobDownload("blocked-5th.ndjson", "application/x-ndjson"))
            assertEquals(WebViewDownloadBridge.MAX_ACTIVE_BLOB_SESSIONS, stagingPartFiles().size)

            // Full document navigation / reload (e.g. redirect to /login) must abort all orphan Blob sessions.
            bridge.onMainFramePageStarted("${origin.url}/login")
            assertTrue("onMainFramePageStarted must delete all unfinished .part files", stagingPartFiles().isEmpty())
            val tinyB64 = Base64.encodeToString("x".toByteArray(), Base64.NO_WRAP)
            for (tok in tokens) {
                assertFalse(bridge.appendBlobChunk(tok, tinyB64))
                assertFalse(bridge.finishBlobDownload(tok))
            }

            // All 4 concurrent Blob slots are freed for the new document.
            val freshTokens = (1..WebViewDownloadBridge.MAX_ACTIVE_BLOB_SESSIONS).map { idx ->
                bridge.beginBlobDownload("fresh-$idx.ndjson", "application/x-ndjson").also { assertTrue(it.isNotEmpty()) }
            }
            assertEquals(WebViewDownloadBridge.MAX_ACTIVE_BLOB_SESSIONS, freshTokens.size)
            assertEquals(WebViewDownloadBridge.MAX_ACTIVE_BLOB_SESSIONS, stagingPartFiles().size)
        } finally {
            bridge.cleanup()
        }
        assertTrue(stagingPartFiles().isEmpty())
    }

    @Test
    fun finishBlobDownloadIsNonBlockingAndInFlightDownloadsSurviveBridgeCleanup() {
        shadowOf(app).grantPermissions(Manifest.permission.POST_NOTIFICATIONS)
        val httpPayload = "http-download-survives-config-change".toByteArray(StandardCharsets.UTF_8)
        val blobPayload = "blob-commit-survives-config-change".toByteArray(StandardCharsets.UTF_8)
        val httpStarted = CountDownLatch(1)
        val releaseHttp = CountDownLatch(1)
        val blobCommitStarted = CountDownLatch(1)
        val releaseBlobCommit = CountDownLatch(1)
        val failBlobCommit = AtomicBoolean(false)
        val commits = CopyOnWriteArrayList<SavedCommit>()

        val blockingDest = object : DownloadDestination {
            override suspend fun commit(
                context: Context,
                stagedFile: File,
                displayName: String,
                mimeType: String,
            ): SavedDownload {
                val bytes = stagedFile.readBytes()
                if (displayName.endsWith(".ndjson")) {
                    blobCommitStarted.countDown()
                    releaseBlobCommit.await(5, TimeUnit.SECONDS)
                    if (failBlobCommit.get()) throw IOException("simulated media store write error")
                }
                val idx = commits.size + 1
                val uri = Uri.parse("content://test.downloads/$idx")
                commits.add(SavedCommit(displayName, mimeType, bytes, uri))
                return SavedDownload(uri, displayName, mimeType, bytes.size.toLong())
            }
        }

        val server = startServer {
            httpStarted.countDown()
            releaseHttp.await(5, TimeUnit.SECONDS)
            LocalTestHttpServer.Response(200, "OK")
                .setHeader("Content-Type", "application/pdf")
                .setHeader("Content-Disposition", """attachment; filename="book-survive.pdf"""")
                .body(httpPayload)
        }
        val origin = ServerOrigin.parse(server.url())
        val bridge = WebViewDownloadBridge(
            context = app,
            requestStoragePermission = {},
            engine = AppDownloadEngine(httpClient = OkHttpClient(), destination = blockingDest),
            presenter = DownloadNotificationPresenter(app, viewerChecker = { true }),
            requiresLegacyStoragePermission = { false },
        )
        try {
            bridge.updateSession(EndpointSession.remote(origin), "dev-async")
            bridge.updateCurrentPageUrl("${origin.url}/admin")

            // 1. Start slow HTTP download + committed Blob + unfinished orphan Blob.
            assertTrue(bridge.downloadGet("/api/v1/books/b1/file", "book-survive.pdf"))
            assertTrue("HTTP download must start promptly", httpStarted.await(3, TimeUnit.SECONDS))

            val commitToken = bridge.beginBlobDownload("async-export.ndjson", "application/x-ndjson")
            assertTrue(commitToken.isNotEmpty())
            assertTrue(bridge.appendBlobChunk(commitToken, Base64.encodeToString(blobPayload, Base64.NO_WRAP)))
            // Must return true IMMEDIATELY without blocking while blockingDest.commit() is parked on releaseBlobCommit!
            assertTrue(bridge.finishBlobDownload(commitToken))
            assertTrue("Async Blob commit must run on background IO scope", blobCommitStarted.await(3, TimeUnit.SECONDS))

            val orphanToken = bridge.beginBlobDownload("unfinished-orphan.txt", "text/plain")
            assertTrue(orphanToken.isNotEmpty())
            assertTrue(bridge.appendBlobChunk(orphanToken, Base64.encodeToString("partial".toByteArray(), Base64.NO_WRAP)))

            val nm = shadowOf(app.getSystemService(NotificationManager::class.java))
            assertTrue("Expected active progress notification before Activity recreation", nm.allNotifications.isNotEmpty())

            // 2. Simulate MainActivity.onDestroy() (dark-mode / split-screen recreation):
            //    unfinished orphan Blob is aborted, bridge refuses new work, yet active HTTP & finished Blob survive!
            bridge.cleanup()
            assertFalse(bridge.downloadGet("/api/v1/books/b2/file", "new.pdf"))
            assertEquals("", bridge.beginBlobDownload("after-cleanup.txt", "text/plain"))
            assertTrue("Active progress notification must NOT be cancelled on Activity recreation", nm.allNotifications.isNotEmpty())

            // Release both in-flight operations and verify both complete cleanly.
            releaseHttp.countDown()
            releaseBlobCommit.countDown()
            awaitCondition { commits.size == 2 && stagingPartFiles().isEmpty() }

            val byName = commits.associateBy { it.displayName }
            assertArrayEquals(httpPayload, requireNotNull(byName["book-survive.pdf"]).bytes)
            assertArrayEquals(blobPayload, requireNotNull(byName["async-export.ndjson"]).bytes)
            assertTrue("All staging .part files (including orphan) must be cleaned", stagingPartFiles().isEmpty())

            // 3. Verify async Blob commit failure cleans .part and shows failure toast without blocking caller.
            failBlobCommit.set(true)
            ShadowToast.reset()
            val bridge2 = WebViewDownloadBridge(
                context = app,
                requestStoragePermission = {},
                engine = AppDownloadEngine(httpClient = OkHttpClient(), destination = blockingDest),
                presenter = DownloadNotificationPresenter(app, viewerChecker = { true }),
                requiresLegacyStoragePermission = { false },
            )
            try {
                bridge2.updateSession(EndpointSession.remote(origin), "dev-async-2")
                bridge2.updateCurrentPageUrl("${origin.url}/admin")
                val errToken = bridge2.beginBlobDownload("fail-commit.ndjson", "application/x-ndjson")
                assertTrue(errToken.isNotEmpty())
                assertTrue(bridge2.appendBlobChunk(errToken, Base64.encodeToString("abc".toByteArray(), Base64.NO_WRAP)))
                assertTrue(bridge2.finishBlobDownload(errToken))
                awaitCondition {
                    ShadowToast.getTextOfLatestToast()?.contains("simulated media store write error") == true &&
                        stagingPartFiles().isEmpty()
                }
            } finally {
                bridge2.cleanup()
            }
        } finally {
            releaseHttp.countDown()
            releaseBlobCommit.countDown()
            bridge.cleanup()
        }
    }

    @Test
    fun downloadListenerStreamsSameOriginAndDelegatesCrossOriginWithoutLeakingCookies() {
        val evilHits = AtomicInteger(0)
        val evilServer = startServer {
            evilHits.incrementAndGet()
            LocalTestHttpServer.Response(200, "OK").body("nope")
        }
        val payload = "cbz-archive-bytes".toByteArray(StandardCharsets.UTF_8)
        var capturedCookie: String? = null
        val server = startServer { req ->
            capturedCookie = req.header("Cookie")
            LocalTestHttpServer.Response(200, "OK")
                .setHeader("Content-Type", "application/vnd.comicbook+zip")
                .body(payload)
        }

        val origin = ServerOrigin.parse(server.url())
        CookieManager.getInstance().setCookie(origin.url, "fk115_session=listener-secret; Path=/")
        val dest = RecordingDestination()
        val bridge = WebViewDownloadBridge(
            context = app,
            requestStoragePermission = {},
            engine = AppDownloadEngine(httpClient = OkHttpClient(), destination = dest),
            presenter = DownloadNotificationPresenter(app, viewerChecker = { true }),
            requiresLegacyStoragePermission = { false },
        )
        val externalFallbacks = mutableListOf<String>()
        try {
            bridge.updateSession(EndpointSession.remote(origin), "dev-listener")
            val listener = bridge.createDownloadListener { externalFallbacks.add(it) }

            // Same-origin attachment streams through AppDownloadEngine.
            listener.onDownloadStart(
                "${origin.url}/api/v1/books/b9/file",
                "UA",
                """attachment; filename*=UTF-8''%E5%8D%95%E5%86%8C.cbz""",
                "application/vnd.comicbook+zip",
                payload.size.toLong(),
            )
            dest.awaitCount(1)
            assertEquals("单册.cbz", dest.commits[0].displayName)
            assertArrayEquals(payload, dest.commits[0].bytes)
            assertTrue(capturedCookie.orEmpty().contains("fk115_session=listener-secret"))
            assertTrue(externalFallbacks.isEmpty())

            // Cross-origin URL delegates to onExternalFallback with ZERO HTTP hits from AppDownloadEngine.
            val crossUrl = "${evilServer.url()}/external.apk"
            listener.onDownloadStart(crossUrl, "UA", null, "application/vnd.android.package-archive", 100L)
            assertEquals(listOf(crossUrl), externalFallbacks)
            assertEquals("Cross-origin DownloadListener must not make OkHttp requests", 0, evilHits.get())

            // Non-HTTP schemes are safely ignored.
            listener.onDownloadStart("blob:${origin.url}/abc", "UA", null, "application/octet-stream", 10L)
            listener.onDownloadStart("javascript:alert(1)", "UA", null, "text/plain", 10L)
            assertEquals(1, externalFallbacks.size)
        } finally {
            bridge.cleanup()
        }
    }

    @Test
    @Config(sdk = [28])
    fun api28QueuesDownloadsWhenPermissionMissingResumesOnGrantAndCleansUpOnDeny() {
        val sharedExternalRoot = createTempDir("api28-ext-root").toPath()
        ShadowEnvironment.setExternalStorageDirectory(sharedExternalRoot)
        ShadowEnvironment.setExternalStoragePublicDirectory(sharedExternalRoot)
        resetFileProviderCache()

        val payload = "legacy-api28-download-payload".toByteArray(StandardCharsets.UTF_8)
        val server = startServer {
            LocalTestHttpServer.Response(200, "OK")
                .setHeader("Content-Type", "application/pdf")
                .setHeader("Content-Disposition", """attachment; filename="vol01.pdf"""")
                .body(payload)
        }
        val origin = ServerOrigin.parse(server.url())
        val permissionRequests = AtomicInteger(0)
        val bridge = WebViewDownloadBridge(
            context = app,
            requestStoragePermission = { permissionRequests.incrementAndGet() },
            engine = AppDownloadEngine(httpClient = OkHttpClient()),
            presenter = DownloadNotificationPresenter(app, viewerChecker = { true }),
        )
        try {
            bridge.updateSession(EndpointSession.remote(origin), "dev-api28")
            bridge.updateCurrentPageUrl("${origin.url}/")

            // Permission not granted yet -> queues download and triggers request once.
            assertTrue(PublicDownloadStore.requiresLegacyStoragePermission(app))
            assertTrue(bridge.downloadGet("/api/v1/books/b1/file", "vol01.pdf"))
            assertEquals(1, permissionRequests.get())

            // Deny path clears queue and displays bilingual denial toast.
            bridge.onStoragePermissionResult(false)
            shadowOf(Looper.getMainLooper()).idle()
            assertEquals("未授予存储写入权限，无法保存到 Download/MangaAlpha/", ShadowToast.getTextOfLatestToast())

            // Queue GET + Blob, then grant permission -> both commit into Download/MangaAlpha.
            assertTrue(bridge.downloadGet("/api/v1/books/b1/file", "vol01.pdf"))
            val blobToken = bridge.beginBlobDownload("notes.txt", "text/plain")
            assertTrue(blobToken.isNotEmpty())
            assertTrue(bridge.appendBlobChunk(blobToken, Base64.encodeToString("hello".toByteArray(), Base64.NO_WRAP)))
            assertTrue(bridge.finishBlobDownload(blobToken))
            assertEquals("Second queued download while dialog active must not re-prompt", 2, permissionRequests.get())

            shadowOf(app).grantPermissions(Manifest.permission.WRITE_EXTERNAL_STORAGE)
            bridge.onStoragePermissionResult(true)

            @Suppress("DEPRECATION")
            val publicDir = File(Environment.getExternalStoragePublicDirectory(Environment.DIRECTORY_DOWNLOADS), "MangaAlpha")
            val pdfFile = File(publicDir, "vol01.pdf")
            val txtFile = File(publicDir, "notes.txt")
            awaitCondition { pdfFile.isFile && txtFile.isFile && stagingPartFiles().isEmpty() }
            assertArrayEquals(payload, pdfFile.readBytes())
            assertEquals("hello", txtFile.readText())
            assertTrue(stagingPartFiles().isEmpty())
        } finally {
            bridge.cleanup()
        }
    }

    @Test
    fun notificationPresenterDegradesSilentlyWithoutPermissionHandlesNullUriAndThrottlesProgress() {
        val nm = app.getSystemService(NotificationManager::class.java)
        val shadowNm = shadowOf(nm)

        // 1. API 34 WITHOUT POST_NOTIFICATIONS: zero notifications posted, bilingual toast shown, no crash.
        val fakeClockNs = AtomicLong(1_000_000_000L)
        val presenterNoPerm = DownloadNotificationPresenter(app, clockNanos = { fakeClockNs.get() }, viewerChecker = { true })
        assertFalse(presenterNoPerm.canPostNotifications())

        val id1 = presenterNoPerm.nextDownloadId()
        presenterNoPerm.onStart(id1, "cover.jpg")
        shadowOf(Looper.getMainLooper()).idle()
        assertEquals("开始下载：cover.jpg", ShadowToast.getTextOfLatestToast())
        assertEquals(0, shadowNm.allNotifications.size)

        presenterNoPerm.onProgress(id1, "cover.jpg", 50L, 100L)
        assertEquals(0, shadowNm.allNotifications.size)

        val savedOk = SavedDownload(
            contentUri = Uri.parse("content://media/external/downloads/1"),
            displayName = "cover.jpg",
            mimeType = "image/jpeg",
            bytesWritten = 1024L,
        )
        presenterNoPerm.onCompleted(id1, savedOk)
        shadowOf(Looper.getMainLooper()).idle()
        assertEquals("已保存到 Download/MangaAlpha/cover.jpg", ShadowToast.getTextOfLatestToast())
        assertEquals(0, shadowNm.allNotifications.size)

        // Switch UI language to English and verify bilingual completion toast.
        AppStrings.setLanguage(app, "en")
        presenterNoPerm.onCompleted(presenterNoPerm.nextDownloadId(), savedOk)
        shadowOf(Looper.getMainLooper()).idle()
        assertEquals("Saved to Download/MangaAlpha/cover.jpg", ShadowToast.getTextOfLatestToast())
        AppStrings.setLanguage(app, "zh-CN")

        // 2. Grant POST_NOTIFICATIONS: silent IMPORTANCE_LOW channel, 10 Hz throttling + first/final frames.
        shadowOf(app).grantPermissions(Manifest.permission.POST_NOTIFICATIONS)
        val presenterWithPerm = DownloadNotificationPresenter(app, clockNanos = { fakeClockNs.get() }, viewerChecker = { true })
        assertTrue(presenterWithPerm.canPostNotifications())

        val id2 = presenterWithPerm.nextDownloadId()
        presenterWithPerm.onStart(id2, "archive.cbz")
        val channel = nm.getNotificationChannel(DownloadNotificationPresenter.CHANNEL_ID)
        assertNotNull(channel)
        assertEquals(NotificationManager.IMPORTANCE_LOW, channel.importance)
        assertNull(channel.sound)
        assertFalse(channel.shouldVibrate())

        // First progress frame emits immediately.
        presenterWithPerm.onProgress(id2, "archive.cbz", 100L, 1000L)
        assertEquals(10, shadowNm.getNotification(id2).extras.getInt(Notification.EXTRA_PROGRESS))
        // 30ms later (< 100ms): throttled, progress remains 10.
        fakeClockNs.addAndGet(TimeUnit.MILLISECONDS.toNanos(30L))
        presenterWithPerm.onProgress(id2, "archive.cbz", 500L, 1000L)
        assertEquals(10, shadowNm.getNotification(id2).extras.getInt(Notification.EXTRA_PROGRESS))
        // 100ms later: emits 70%.
        fakeClockNs.addAndGet(TimeUnit.MILLISECONDS.toNanos(100L))
        presenterWithPerm.onProgress(id2, "archive.cbz", 700L, 1000L)
        assertEquals(70, shadowNm.getNotification(id2).extras.getInt(Notification.EXTRA_PROGRESS))
        // Final frame 10ms later: always emitted despite throttle window!
        fakeClockNs.addAndGet(TimeUnit.MILLISECONDS.toNanos(10L))
        presenterWithPerm.onProgress(id2, "archive.cbz", 1000L, 1000L)
        assertEquals(100, shadowNm.getNotification(id2).extras.getInt(Notification.EXTRA_PROGRESS))

        // Completion notification carries content:// + FLAG_GRANT_READ_URI_PERMISSION.
        presenterWithPerm.onCompleted(id2, savedOk)
        shadowOf(Looper.getMainLooper()).idle()
        val doneNotif = shadowNm.getNotification(id2)
        assertNotNull(doneNotif?.contentIntent)
        val viewIntent = shadowOf(doneNotif.contentIntent).savedIntent
        assertEquals(Intent.ACTION_VIEW, viewIntent.action)
        assertEquals(savedOk.contentUri, viewIntent.data)
        assertEquals("image/jpeg", viewIntent.type)
        assertTrue((viewIntent.flags and Intent.FLAG_GRANT_READ_URI_PERMISSION) != 0)

        // 3. contentUri == null and file:// URI never set contentIntent and degrade gracefully to Toast.
        val idNull = presenterWithPerm.nextDownloadId()
        val savedNullUri = SavedDownload(null, "detached.epub", "application/epub+zip", 512L)
        assertNull("Must return null intent when contentUri is null", presenterWithPerm.buildViewIntent(savedNullUri))
        presenterWithPerm.onCompleted(idNull, savedNullUri)
        shadowOf(Looper.getMainLooper()).idle()
        assertNull(shadowNm.getNotification(idNull).contentIntent)
        assertEquals("已保存到 Download/MangaAlpha/detached.epub", ShadowToast.getTextOfLatestToast())

        val idFileUri = presenterWithPerm.nextDownloadId()
        val savedFileUri = SavedDownload(Uri.parse("file:///sdcard/Download/MangaAlpha/evil.jpg"), "evil.jpg", "image/jpeg", 10L)
        assertNull("Must reject file:// URI", presenterWithPerm.buildViewIntent(savedFileUri))
        presenterWithPerm.onCompleted(idFileUri, savedFileUri)
        assertNull(shadowNm.getNotification(idFileUri).contentIntent)

        // 4. Device without external viewer omits contentIntent and degrades gracefully with helpful hint & toast.
        val presenterNoViewer = DownloadNotificationPresenter(app, viewerChecker = { false })
        val idNoViewer = presenterNoViewer.nextDownloadId()
        val savedSqlite = SavedDownload(Uri.parse("content://media/external/downloads/9"), "export.sqlite", "application/vnd.sqlite3", 2048L)
        val sqliteViewIntent = presenterNoViewer.buildViewIntent(savedSqlite)
        assertNotNull(sqliteViewIntent)
        assertEquals(Intent.ACTION_VIEW, sqliteViewIntent!!.action)
        assertEquals(savedSqlite.contentUri, sqliteViewIntent.data)
        assertTrue((sqliteViewIntent.flags and Intent.FLAG_GRANT_READ_URI_PERMISSION) != 0)
        presenterNoViewer.onCompleted(idNoViewer, savedSqlite)
        shadowOf(Looper.getMainLooper()).idle()
        val noViewerNotif = shadowNm.getNotification(idNoViewer)
        assertNull(noViewerNotif.contentIntent)
        assertTrue(noViewerNotif.extras.getCharSequence(Notification.EXTRA_TEXT).toString().contains("请在文件管理器中查看"))
        assertEquals("已保存到 Download/MangaAlpha/export.sqlite", ShadowToast.getTextOfLatestToast())

        // 5. Failure cancels progress notification and shows sanitized error toast.
        val idFail = presenterWithPerm.nextDownloadId()
        presenterWithPerm.onStart(idFail, "fail.zip")
        assertNotNull(shadowNm.getNotification(idFail))
        presenterWithPerm.onFailed(idFail, DownloadHttpException(403, "当前账号没有操作权限。"))
        shadowOf(Looper.getMainLooper()).idle()
        assertNull(shadowNm.getNotification(idFail))
        assertEquals("当前账号没有操作权限。", ShadowToast.getTextOfLatestToast())
    }

    @Test
    @Config(
        sdk = [34],
        shadows = [
            ShadowDownloadBridgeWebView::class,
            ShadowDownloadBridgeServiceWorkerController::class,
        ],
    )
    fun mainActivityRegistersAllSixJsBridgeMethodsAndDownloadListenerWithoutCallingWebViewGetUrlOffMainThread() {
        AutoUpdateChecker.resetForTest(app)
        AutoUpdateChecker.setConnectedOverrideForTest(false)
        WebViewCompat.resetCacheForTesting()
        ShadowDownloadBridgeWebView.resetState()
        ShadowWebView.setCurrentWebViewPackage(PackageInfo().apply {
            packageName = "com.google.android.webview"
            versionName = "120.0.6099.144"
        })

        val server = startServer {
            LocalTestHttpServer.Response(200, "OK")
                .setHeader("Content-Type", "text/plain")
                .body("ok".toByteArray())
        }
        val prefs = AppBootstrapPrefs(app)
        prefs.useRemote(server.url())

        try {
            Robolectric.buildActivity(MainActivity::class.java).setup().use { controller ->
                val activity = controller.get()
                shadowOf(Looper.getMainLooper()).idle()

                val content = activity.findViewById<ViewGroup>(android.R.id.content)
                val frame = content.getChildAt(0) as ViewGroup
                val viewer = frame.getChildAt(0) as ViewGroup
                val webView = viewer.getChildAt(0) as WebView
                val pageUrl = "${server.url()}/?standard=1"
                webView.webViewClient.onPageStarted(webView, pageUrl, null)
                webView.webViewClient.onPageFinished(webView, pageUrl)
                shadowOf(Looper.getMainLooper()).idle()

                // Verify DownloadListener is registered on WebView.
                assertNotNull("MainActivity must attach WebView DownloadListener", shadowOf(webView).downloadListener)

                // Verify MainActivity$MangaAlphaAndroid keeps its class name and exposes all 10 @JavascriptInterface methods.
                val bridgeObj = ShadowDownloadBridgeWebView.jsInterfaces["MangaAlphaAndroid"]
                assertNotNull(bridgeObj)
                assertEquals(
                    "io.github.xjogger.fakekomga115.MainActivity\$MangaAlphaAndroid",
                    bridgeObj!!.javaClass.name,
                )
                val jsAnnotated = bridgeObj.javaClass.declaredMethods
                    .filter { it.isAnnotationPresent(JavascriptInterface::class.java) }
                    .map { it.name }
                    .toSet()
                val expectedMethods = setOf(
                    "isApp",
                    "isEinkMode",
                    "getUiLang",
                    "setUiLang",
                    "downloadGet",
                    "downloadPost",
                    "beginBlobDownload",
                    "appendBlobChunk",
                    "finishBlobDownload",
                    "abortBlobDownload",
                )
                assertTrue("Missing @JavascriptInterface methods: ${expectedMethods - jsAnnotated}", jsAnnotated.containsAll(expectedMethods))

                val downloadGetM = bridgeObj.javaClass.getMethod("downloadGet", String::class.java, String::class.java)
                    .apply { isAccessible = true }
                val downloadPostM = bridgeObj.javaClass.getMethod(
                    "downloadPost", String::class.java, String::class.java, String::class.java, String::class.java,
                ).apply { isAccessible = true }
                val beginBlobM = bridgeObj.javaClass.getMethod("beginBlobDownload", String::class.java, String::class.java)
                    .apply { isAccessible = true }
                val appendBlobM = bridgeObj.javaClass.getMethod("appendBlobChunk", String::class.java, String::class.java)
                    .apply { isAccessible = true }
                val finishBlobM = bridgeObj.javaClass.getMethod("finishBlobDownload", String::class.java)
                    .apply { isAccessible = true }
                val abortBlobM = bridgeObj.javaClass.getMethod("abortBlobDownload", String::class.java)
                    .apply { isAccessible = true }
                assertEquals(Boolean::class.javaPrimitiveType, downloadGetM.returnType)
                assertEquals(Boolean::class.javaPrimitiveType, downloadPostM.returnType)
                assertEquals(String::class.java, beginBlobM.returnType)
                assertEquals(Boolean::class.javaPrimitiveType, appendBlobM.returnType)
                assertEquals(Boolean::class.javaPrimitiveType, finishBlobM.returnType)
                assertEquals(Void.TYPE, abortBlobM.returnType)

                // Invoke bridge methods from a simulated JavaBridge background thread; ShadowDownloadBridgeWebView.getUrl()
                // throws if called off the main looper, proving @Volatile snapshots are used exclusively.
                val bgResult = arrayOfNulls<Throwable>(1)
                val bgToken = arrayOfNulls<String>(1)
                val worker = Thread {
                    try {
                        assertEquals(false, downloadGetM.invoke(bridgeObj, "https://evil.example.com/x.zip", "x.zip"))
                        assertEquals(false, downloadPostM.invoke(bridgeObj, "https://evil.example.com/x", "{}", "x.sqlite", "u1"))
                        val tok = beginBlobM.invoke(bridgeObj, "bg-test.txt", "text/plain") as String
                        bgToken[0] = tok
                        assertTrue(tok.isNotEmpty())
                        assertEquals(
                            true,
                            appendBlobM.invoke(bridgeObj, tok, Base64.encodeToString("abc".toByteArray(), Base64.NO_WRAP)),
                        )
                        abortBlobM.invoke(bridgeObj, tok)
                    } catch (t: Throwable) {
                        bgResult[0] = t
                    }
                }
                worker.start()
                worker.join(3000)
                assertNull("Background JS bridge invocation threw: ${bgResult[0]}", bgResult[0])
                assertNotEquals("", bgToken[0].orEmpty())
                assertTrue(stagingPartFiles().isEmpty())

                // Verify main-frame onPageStarted automatically aborts orphan Blob sessions and frees all slots.
                val orphanTokens = (1..WebViewDownloadBridge.MAX_ACTIVE_BLOB_SESSIONS).map { idx ->
                    (beginBlobM.invoke(bridgeObj, "page-orphan-$idx.ndjson", "application/x-ndjson") as String).also {
                        assertTrue(it.isNotEmpty())
                    }
                }
                assertEquals(WebViewDownloadBridge.MAX_ACTIVE_BLOB_SESSIONS, stagingPartFiles().size)
                webView.webViewClient.onPageStarted(webView, "${server.url()}/login", null)
                assertTrue("Main-frame onPageStarted must clean orphan .part files", stagingPartFiles().isEmpty())
                assertEquals(false, finishBlobM.invoke(bridgeObj, orphanTokens[0]))
                val recoveredToken = beginBlobM.invoke(bridgeObj, "after-reload.ndjson", "application/x-ndjson") as String
                assertTrue("Blob slot must be reusable after onPageStarted cleanup", recoveredToken.isNotEmpty())
                abortBlobM.invoke(bridgeObj, recoveredToken)
                assertTrue(stagingPartFiles().isEmpty())

                // Verify DownloadNotificationPresenter holds applicationContext rather than Activity.
                val activityPresenter = DownloadNotificationPresenter(activity)
                val appCtxField = DownloadNotificationPresenter::class.java.getDeclaredField("appContext").apply { isAccessible = true }
                assertTrue(appCtxField.get(activityPresenter) === app)
            }
        } finally {
            app.getSharedPreferences("bootstrap", Context.MODE_PRIVATE).edit().clear().commit()
            AutoUpdateChecker.resetForTest(app)
            WebViewCompat.resetCacheForTesting()
            ShadowDownloadBridgeWebView.resetState()
        }
    }

    @Implements(WebView::class)
    class ShadowDownloadBridgeWebView : ShadowWebView() {
        @Implementation
        override fun getSettings(): WebSettings {
            val settings = super.getSettings()
            val cur = settings.userAgentString
            if (cur.isNullOrEmpty() || !cur.contains("FK115Android/1")) {
                settings.userAgentString = MODERN_UA
            }
            return settings
        }

        @Implementation
        override fun addJavascriptInterface(obj: Any, interfaceName: String) {
            jsInterfaces[interfaceName] = obj
            super.addJavascriptInterface(obj, interfaceName)
        }

        @Implementation
        override fun getUrl(): String? {
            if (Looper.myLooper() != Looper.getMainLooper()) {
                throw IllegalStateException("WebView.getUrl() must not be called off the main thread")
            }
            return super.getUrl()
        }

        companion object {
            private const val MODERN_UA =
                "Mozilla/5.0 (Linux; Android 14; wv) AppleWebKit/537.36 Chrome/120.0.6099.144 Mobile Safari/537.36"
            val jsInterfaces = LinkedHashMap<String, Any>()

            fun resetState() {
                jsInterfaces.clear()
            }
        }
    }

    @Implements(ServiceWorkerController::class)
    class ShadowDownloadBridgeServiceWorkerController {
        companion object {
            @JvmStatic
            @Implementation
            @Suppress("DEPRECATION")
            fun getInstance(): ServiceWorkerController = object : ServiceWorkerController() {
                override fun setServiceWorkerClient(client: ServiceWorkerClient?) = Unit
                override fun getServiceWorkerWebSettings(): ServiceWorkerWebSettings = object : ServiceWorkerWebSettings() {
                    override fun setCacheMode(mode: Int) = Unit
                    override fun getCacheMode(): Int = 0
                    override fun setAllowContentAccess(allow: Boolean) = Unit
                    override fun getAllowContentAccess(): Boolean = false
                    override fun setAllowFileAccess(allow: Boolean) = Unit
                    override fun getAllowFileAccess(): Boolean = false
                    override fun setBlockNetworkLoads(block: Boolean) = Unit
                    override fun getBlockNetworkLoads(): Boolean = true
                }
            }
        }
    }

    private fun createTempDir(prefix: String): File =
        File(System.getProperty("java.io.tmpdir"), "$prefix-${UUID.randomUUID()}").apply {
            mkdirs()
            cleanupDirs.add(this)
        }

    private fun resetFileProviderCache() {
        val field = FileProvider::class.java.getDeclaredField("sCache")
        field.isAccessible = true
        (field.get(null) as? MutableMap<*, *>)?.clear()
    }
}
