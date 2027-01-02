package io.github.xjogger.fakekomga115.offline

import android.content.Context
import io.github.xjogger.fakekomga115.shell.EndpointSession
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import kotlinx.coroutines.runBlocking
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import java.io.File
import java.util.Collections
import java.util.concurrent.atomic.AtomicLong

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35])
class OfflineDownloadManagerAndServiceTest {
    @get:Rule
    val tempFolder = TemporaryFolder()

    private val origin = ServerOrigin.parse("https://offline.example.com")
    private val endpoint = EndpointSession.remote(origin)
    private val scope = OfflineScopeKey.from(origin, "user-offline-1")
    private val jpegStub = byteArrayOf(0xFF.toByte(), 0xD8.toByte(), 0xFF.toByte(), 0xE0.toByte(), 0, 16, 0x4A, 0x46, 0x49, 0x46)

    @Before
    fun setUp() {
        OfflineDownloadManager.resetInstanceForTest()
        val app = RuntimeEnvironment.getApplication()
        app.getSharedPreferences(OfflinePrefs.PREFS_NAME, Context.MODE_PRIVATE).edit().clear().commit()
        PlatformCookieStore.setCookie(origin.url, "fk115_session=offline-test-token")
    }

    @After
    fun tearDown() {
        OfflineDownloadManager.resetInstanceForTest()
    }

    @Test
    fun downloadsComicPagesResumesExistingPagesAndHonorsQualityWithoutEinkParam() = runBlocking {
        val store = OfflineComicStore(
            rootDir = File(tempFolder.root, "sandbox"),
            freeSpaceProvider = { 4L * 1024L * 1024L * 1024L },
        )
        val prefs = OfflinePrefs(RuntimeEnvironment.getApplication())
        prefs.save(OfflineSettings(qualityMode = OfflineQualityMode.DATA_SAVER_1280, wifiOnly = true))

        // Pre-populate page 1 to prove resumable skip.
        val p1 = store.createPagePartFile(scope.scopeHash, "book-resume", 1).apply { writeBytes(jpegStub) }
        store.commitPagePartFile(scope.scopeHash, "book-resume", 1, "jpg", p1)

        val seenUrls = Collections.synchronizedList(mutableListOf<String>())
        val client = mockHttpClient { path, query ->
            seenUrls.add(if (query.isNullOrEmpty()) path else "$path?$query")
            when {
                path == "/api/v1/books/book-resume/pages" ->
                    200 to ("""[{"number":1,"width":800,"height":1200},{"number":2,"width":800,"height":1200},{"number":3,"width":800,"height":1200}]""".toByteArray() to "application/json")
                path.startsWith("/api/v1/books/book-resume/pages/") ->
                    200 to (jpegStub to "image/jpeg")
                path.endsWith("/thumbnail") ->
                    200 to (jpegStub to "image/jpeg")
                else -> 404 to (ByteArray(0) to "text/plain")
            }
        }

        val manager = OfflineDownloadManager(
            store = store,
            prefs = prefs,
            httpClientProvider = { client },
            networkStateProvider = { OfflineNetworkState.UNMETERED_WIFI },
            sleepFn = {},
        )

        manager.enqueueBooks(
            scope = scope,
            endpoint = endpoint,
            requests = listOf(
                OfflineDownloadRequest("book-resume", "s-1", "Series A", "Vol 1", pagesCountHint = 3),
            ),
            startService = false,
        )
        manager.awaitIdleForTest()

        val manifest = store.readManifest(scope.scopeHash, "book-resume")
        assertNotNull(manifest)
        assertEquals(OfflineDownloadStatus.COMPLETED, manifest!!.status)
        assertEquals(3, manifest.totalPages)
        assertEquals(3, manifest.downloadedPages)
        assertEquals(OfflineQualityMode.DATA_SAVER_1280, manifest.qualityMode)
        assertTrue(store.isBookReadyOffline(scope.scopeHash, "book-resume"))

        // Page 1 was already complete on disk -> MUST NOT be fetched again!
        assertFalse(seenUrls.any { it.contains("/pages/1?") })
        assertTrue(seenUrls.any { it == "/api/v1/books/book-resume/pages/2?updateProgress=false&low_bw=1" })
        assertTrue(seenUrls.any { it == "/api/v1/books/book-resume/pages/3?updateProgress=false&low_bw=1" })
        assertTrue("No offline page request may contain eink=1", seenUrls.none { it.contains("eink=") })
    }

    @Test
    fun wifiOnlyPausesOnCellularAndAutoResumesOnWifiWithoutResumingUserPaused() = runBlocking {
        val store = OfflineComicStore(
            rootDir = File(tempFolder.root, "sandbox-wifi"),
            freeSpaceProvider = { 4L * 1024L * 1024L * 1024L },
        )
        val prefs = OfflinePrefs(RuntimeEnvironment.getApplication())
        prefs.save(OfflineSettings(wifiOnly = true))

        var netState = OfflineNetworkState.METERED
        val client = mockHttpClient { path, _ ->
            when {
                path == "/api/v1/books/b-wifi/pages" ->
                    200 to ("""[{"number":1,"width":600,"height":900}]""".toByteArray() to "application/json")
                path == "/api/v1/books/b-wifi/pages/1" ->
                    200 to (jpegStub to "image/jpeg")
                else -> 404 to (ByteArray(0) to "text/plain")
            }
        }

        val manager = OfflineDownloadManager(
            store = store,
            prefs = prefs,
            httpClientProvider = { client },
            networkStateProvider = { netState },
            sleepFn = {},
        )

        manager.enqueueBooks(
            scope = scope,
            endpoint = endpoint,
            requests = listOf(
                OfflineDownloadRequest("b-wifi", "s-1", "Series", "Vol Wifi"),
                OfflineDownloadRequest("b-user", "s-1", "Series", "Vol User"),
            ),
            startService = false,
        )
        assertEquals(OfflineDownloadStatus.PAUSED, store.readManifest(scope.scopeHash, "b-wifi")?.status)
        assertEquals(OfflinePauseReason.WIFI_ONLY, store.readManifest(scope.scopeHash, "b-wifi")?.pauseReason)

        // Explicitly mark second book user-paused so Wi-Fi recovery leaves it paused.
        manager.pauseBook(scope.scopeHash, "b-user", OfflinePauseReason.USER)
        assertEquals(OfflinePauseReason.USER, store.readManifest(scope.scopeHash, "b-user")?.pauseReason)

        // Switch back to Wi-Fi -> auto-resumes WIFI_ONLY book only.
        netState = OfflineNetworkState.UNMETERED_WIFI
        manager.onNetworkStateChanged(OfflineNetworkState.UNMETERED_WIFI, startService = false)
        manager.awaitIdleForTest()

        assertEquals(OfflineDownloadStatus.COMPLETED, store.readManifest(scope.scopeHash, "b-wifi")?.status)
        assertEquals(OfflineDownloadStatus.PAUSED, store.readManifest(scope.scopeHash, "b-user")?.status)
        assertEquals(OfflinePauseReason.USER, store.readManifest(scope.scopeHash, "b-user")?.pauseReason)
    }

    @Test
    fun lowStorageFloorPausesQueueBeforeWriting() = runBlocking {
        val store = OfflineComicStore(
            rootDir = File(tempFolder.root, "sandbox-low"),
            freeSpaceProvider = { 100L * 1024L * 1024L }, // 100 MiB < 512 MiB default floor
        )
        val prefs = OfflinePrefs(RuntimeEnvironment.getApplication())
        prefs.save(OfflineSettings(minFreeStorageMb = 512, wifiOnly = false))

        val manager = OfflineDownloadManager(
            store = store,
            prefs = prefs,
            httpClientProvider = { mockHttpClient { _, _ -> error("Must not hit network when low storage") } },
            networkStateProvider = { OfflineNetworkState.UNMETERED_WIFI },
            sleepFn = {},
        )

        manager.enqueueBooks(
            scope = scope,
            endpoint = endpoint,
            requests = listOf(OfflineDownloadRequest("b-low", "s-1", "Series", "Vol Low")),
            startService = false,
        )
        val manifest = store.readManifest(scope.scopeHash, "b-low")
        assertEquals(OfflineDownloadStatus.PAUSED, manifest?.status)
        assertEquals(OfflinePauseReason.LOW_STORAGE, manifest?.pauseReason)
    }

    @Test
    fun progressThrottleCapsAt10HzAndAlwaysEmitsFirstAndTerminalFrames() = runBlocking {
        val store = OfflineComicStore(
            rootDir = File(tempFolder.root, "sandbox-throttle"),
            freeSpaceProvider = { 4L * 1024L * 1024L * 1024L },
        )
        val prefs = OfflinePrefs(RuntimeEnvironment.getApplication())
        prefs.save(OfflineSettings(wifiOnly = false))

        // 15 pages downloaded within 15ms total synthetic clock (1ms per page).
        val fakeClockNs = AtomicLong(1_000_000_000L)
        val frames = Collections.synchronizedList(mutableListOf<OfflineQueueSnapshot>())
        val pagesJson = (1..15).joinToString(prefix = "[", postfix = "]") { """{"number":$it,"width":400,"height":600}""" }
        val client = mockHttpClient { path, _ ->
            fakeClockNs.addAndGet(1_000_000L) // +1ms per request (< 100ms throttle window)
            when {
                path == "/api/v1/books/b-fast/pages" -> 200 to (pagesJson.toByteArray() to "application/json")
                path.startsWith("/api/v1/books/b-fast/pages/") -> 200 to (jpegStub to "image/jpeg")
                else -> 404 to (ByteArray(0) to "text/plain")
            }
        }

        val manager = OfflineDownloadManager(
            store = store,
            prefs = prefs,
            httpClientProvider = { client },
            networkStateProvider = { OfflineNetworkState.UNMETERED_WIFI },
            clockNanos = { fakeClockNs.get() },
            sleepFn = {},
            pageConcurrency = 1,
            onFrameEmitted = { frames.add(it) },
        )

        manager.enqueueBooks(
            scope = scope,
            endpoint = endpoint,
            requests = listOf(OfflineDownloadRequest("b-fast", "s-1", "Series", "Fast 15p")),
            startService = false,
        )
        manager.awaitIdleForTest()

        // First frame (queued/start) + terminal frame (completed) MUST be emitted, while
        // the 15 rapid per-page ticks within 15ms are throttled well below 15 frames!
        assertTrue("Expected throttled frame count (< 8), got ${frames.size}", frames.size < 8)
        assertTrue("Expected at least first and terminal frames", frames.size >= 2)
        val first = frames.first().manifestByBookId("b-fast")
        val last = frames.last().manifestByBookId("b-fast")
        assertNotNull(first)
        assertNotNull(last)
        assertEquals(OfflineDownloadStatus.QUEUED, first!!.status)
        assertEquals(OfflineDownloadStatus.COMPLETED, last!!.status)
        assertEquals(15, last.downloadedPages)
    }

    @Test
    fun epub422ReflowAutomaticallyDownloadsBookEpubIntoPrivateSandbox() = runBlocking {
        val store = OfflineComicStore(
            rootDir = File(tempFolder.root, "sandbox-epub"),
            freeSpaceProvider = { 4L * 1024L * 1024L * 1024L },
        )
        val prefs = OfflinePrefs(RuntimeEnvironment.getApplication())
        prefs.save(OfflineSettings(wifiOnly = false))
        val epubBytes = "PK\u0003\u0004fake-epub-content".toByteArray()

        val client = mockHttpClient { path, _ ->
            when (path) {
                "/api/v1/books/b-epub/pages" ->
                    422 to ("""{"code":"EPUB_REFLOW_UNSUPPORTED","message":"reflow epub"}""".toByteArray() to "application/json")
                "/api/v1/books/b-epub/file" ->
                    200 to (epubBytes to "application/epub+zip")
                else -> 404 to (ByteArray(0) to "text/plain")
            }
        }
        val manager = OfflineDownloadManager(
            store = store,
            prefs = prefs,
            httpClientProvider = { client },
            networkStateProvider = { OfflineNetworkState.UNMETERED_WIFI },
            sleepFn = {},
        )

        manager.enqueueBooks(
            scope = scope,
            endpoint = endpoint,
            requests = listOf(OfflineDownloadRequest("b-epub", "s-1", "Light Novel", "Vol 1")),
            startService = false,
        )
        manager.awaitIdleForTest()

        val manifest = store.readManifest(scope.scopeHash, "b-epub")
        assertEquals(OfflineMediaKind.EPUB_REFLOW, manifest?.mediaKind)
        assertEquals(OfflineDownloadStatus.COMPLETED, manifest?.status)
        assertTrue(store.isBookReadyOffline(scope.scopeHash, "b-epub"))
        assertEquals(epubBytes.size.toLong(), store.epubFile(scope.scopeHash, "b-epub").length())
    }

    @Test
    fun android15ServiceOnTimeoutGracefullyPausesWithFgsTimeoutAndStopsSelf() {
        val app = RuntimeEnvironment.getApplication()
        val manager = OfflineDownloadManager.getInstance(app)
        val manifest = OfflineBookManifest(
            scopeHash = scope.scopeHash,
            serverOrigin = scope.serverOrigin,
            userId = scope.userId,
            bookId = "b-timeout",
            seriesId = "s-1",
            seriesTitle = "Series",
            bookTitle = "Vol Timeout",
            status = OfflineDownloadStatus.DOWNLOADING,
            totalPages = 20,
            downloadedPages = 5,
            updatedAtMs = 1_700_000_000_000L,
        )
        manager.store.writeManifest(manifest)
        manager.bindScope(scope, endpoint)

        val controller = Robolectric.buildService(OfflineDownloadService::class.java).create()
        val service = controller.get()
        service.onTimeout(1, android.content.pm.ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC)

        val persisted = manager.store.readManifest(scope.scopeHash, "b-timeout")
        assertEquals(OfflineDownloadStatus.PAUSED, persisted?.status)
        assertEquals(OfflinePauseReason.FGS_TIMEOUT, persisted?.pauseReason)
        assertTrue("Service must call stopSelf after onTimeout", shadowOf(service).isStoppedBySelf)
        controller.destroy()
    }

    @Test
    fun autoDeleteCompletedDeletesVolumeOnlyWhenEnabledAndCompleted() {
        val store = OfflineComicStore(File(tempFolder.root, "sandbox-autodel"))
        val prefs = OfflinePrefs(RuntimeEnvironment.getApplication())
        val manager = OfflineDownloadManager(store = store, prefs = prefs, sleepFn = {})

        val completedBook = OfflineBookManifest(
            scopeHash = scope.scopeHash,
            serverOrigin = scope.serverOrigin,
            userId = scope.userId,
            bookId = "b-done",
            seriesId = "s-1",
            seriesTitle = "Series",
            bookTitle = "Vol Done",
            status = OfflineDownloadStatus.COMPLETED,
            totalPages = 10,
            downloadedPages = 10,
            updatedAtMs = 1000L,
        )
        store.writeManifest(completedBook)

        // Default autoDeleteCompleted = false -> must retain.
        assertFalse(manager.onBookReadingSessionClosed(scope.scopeHash, "b-done", readCompleted = true))
        assertNotNull(store.readManifest(scope.scopeHash, "b-done"))

        // Enable autoDeleteCompleted -> still retains if not completed.
        manager.setAutoDeleteCompleted(true)
        assertFalse(manager.onBookReadingSessionClosed(scope.scopeHash, "b-done", readCompleted = false))
        assertNotNull(store.readManifest(scope.scopeHash, "b-done"))

        // Completed + enabled -> deletes offline volume cleanly.
        assertTrue(manager.onBookReadingSessionClosed(scope.scopeHash, "b-done", readCompleted = true))
        assertNull(store.readManifest(scope.scopeHash, "b-done"))
    }

    private fun mockHttpClient(
        handler: (path: String, query: String?) -> Pair<Int, Pair<ByteArray, String>>,
    ): OkHttpClient = OkHttpClient.Builder()
        .addInterceptor { chain ->
            val req = chain.request()
            val (code, payload) = handler(req.url.encodedPath, req.url.encodedQuery)
            Response.Builder()
                .request(req)
                .protocol(Protocol.HTTP_1_1)
                .code(code)
                .message("HTTP $code")
                .body(payload.first.toResponseBody(payload.second.toMediaType()))
                .build()
        }
        .build()
}
