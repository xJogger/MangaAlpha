package io.github.xjogger.fakekomga115.offline

import android.content.Context
import android.content.Intent
import io.github.xjogger.fakekomga115.shell.EndpointSession
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import kotlinx.coroutines.runBlocking
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import okio.Buffer
import okio.BufferedSource
import okio.Source
import okio.Timeout
import okio.buffer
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
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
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
        manager.bindScope(scope, endpoint, startService = false)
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
    fun autoDeleteCompletedDeletesVolumeOnlyWhenEnabledAndManifestReadCompleted() {
        val store = OfflineComicStore(File(tempFolder.root, "sandbox-autodel"))
        val prefs = OfflinePrefs(RuntimeEnvironment.getApplication())
        val manager = OfflineDownloadManager(store = store, prefs = prefs, sleepFn = {})

        val unreadManifest = OfflineBookManifest(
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
            readCompleted = false,
            updatedAtMs = 1000L,
        )
        store.writeManifest(unreadManifest)

        // Default autoDeleteCompleted = false -> must retain.
        assertFalse(manager.onBookReadingSessionClosed(scope.scopeHash, "b-done", readCompleted = true))
        assertNotNull(store.readManifest(scope.scopeHash, "b-done"))

        // Enable autoDeleteCompleted -> still retains when manifest.readCompleted is false (e.g. incognito).
        manager.setAutoDeleteCompleted(true)
        assertFalse(manager.onBookReadingSessionClosed(scope.scopeHash, "b-done", readCompleted = true))
        assertNotNull(store.readManifest(scope.scopeHash, "b-done"))

        // Mark persisted manifest readCompleted = true -> retains if caller passes readCompleted = false.
        store.updateReadingProgress(scope.scopeHash, "b-done", page = 10, completed = true)
        assertFalse(manager.onBookReadingSessionClosed(scope.scopeHash, "b-done", readCompleted = false))
        assertNotNull(store.readManifest(scope.scopeHash, "b-done"))

        // Enabled + persisted readCompleted == true + caller readCompleted == true -> deletes cleanly.
        assertTrue(manager.onBookReadingSessionClosed(scope.scopeHash, "b-done", readCompleted = true))
        assertNull(store.readManifest(scope.scopeHash, "b-done"))
    }

    @Test
    fun unbindScopePausesAndPreventsAccountBFromExecutingAccountAQueue() = runBlocking {
        val store = OfflineComicStore(
            rootDir = File(tempFolder.root, "sandbox-unbind"),
            freeSpaceProvider = { 4L * 1024L * 1024L * 1024L },
        )
        val prefs = OfflinePrefs(RuntimeEnvironment.getApplication())
        prefs.save(OfflineSettings(wifiOnly = false))
        val scopeA = OfflineScopeKey.from(origin, "user-A")
        val scopeB = OfflineScopeKey.from(origin, "user-B")
        val seenBookHeaders = Collections.synchronizedList(mutableListOf<Pair<String, String>>())

        val client = OkHttpClient.Builder().addInterceptor { chain ->
            val req = chain.request()
            seenBookHeaders.add(req.url.encodedPath to req.header("X-FK115-User-Id").orEmpty())
            val body = when {
                req.url.encodedPath.endsWith("/pages") -> """[{"number":1,"width":400,"height":600}]""".toByteArray()
                req.url.encodedPath.contains("/pages/") -> jpegStub
                else -> ByteArray(0)
            }
            val mime = if (req.url.encodedPath.endsWith("/pages")) "application/json" else "image/jpeg"
            Response.Builder()
                .request(req)
                .protocol(Protocol.HTTP_1_1)
                .code(200)
                .message("OK")
                .body(body.toResponseBody(mime.toMediaType()))
                .build()
        }.build()

        var netState = OfflineNetworkState.DISCONNECTED
        val manager = OfflineDownloadManager(
            store = store,
            prefs = prefs,
            httpClientProvider = { client },
            networkStateProvider = { netState },
            sleepFn = {},
        )

        // User A enqueues a book while disconnected, then logs out -> unbindScope.
        manager.enqueueBooks(scopeA, endpoint, listOf(OfflineDownloadRequest("book-a", "s-a", "SA", "Vol A")), startService = false)
        manager.unbindScope(scopeA.scopeHash)
        assertEquals("", manager.currentScopeHash())
        assertEquals(OfflineDownloadStatus.PAUSED, store.readManifest(scopeA.scopeHash, "book-a")?.status)

        // User B logs in online and enqueues book-b -> User A's book MUST NEVER be requested!
        netState = OfflineNetworkState.UNMETERED_WIFI
        manager.enqueueBooks(scopeB, endpoint, listOf(OfflineDownloadRequest("book-b", "s-b", "SB", "Vol B")), startService = false)
        manager.awaitIdleForTest()

        assertEquals(OfflineDownloadStatus.COMPLETED, store.readManifest(scopeB.scopeHash, "book-b")?.status)
        assertEquals(OfflineDownloadStatus.PAUSED, store.readManifest(scopeA.scopeHash, "book-a")?.status)
        assertTrue("No requests for user-A may fire after unbindScope", seenBookHeaders.none { it.second == "user-A" })
        assertTrue("No requests for book-a may fire after unbindScope", seenBookHeaders.none { it.first.contains("book-a") })
    }

    @Test
    fun midDownloadLowStorageCascadesPauseToRemainingQueuedBooksAndResumeAllWakesOrphanQueued() = runBlocking {
        val freeBytes = AtomicLong(4L * 1024L * 1024L * 1024L)
        val store = OfflineComicStore(
            rootDir = File(tempFolder.root, "sandbox-cascade"),
            freeSpaceProvider = { freeBytes.get() },
        )
        val prefs = OfflinePrefs(RuntimeEnvironment.getApplication())
        prefs.save(OfflineSettings(minFreeStorageMb = 512, wifiOnly = false))

        val pagesFetched = AtomicInteger(0)
        val client = mockHttpClient { path, _ ->
            when {
                path == "/api/v1/books/b-1/pages" ->
                    200 to ("""[{"number":1,"width":400,"height":600},{"number":2,"width":400,"height":600},{"number":3,"width":400,"height":600},{"number":4,"width":400,"height":600},{"number":5,"width":400,"height":600}]""".toByteArray() to "application/json")
                path.startsWith("/api/v1/books/b-1/pages/") -> {
                    if (pagesFetched.incrementAndGet() >= 2) {
                        freeBytes.set(100L * 1024L * 1024L) // Drop below 512 MiB floor mid-book!
                    }
                    200 to (jpegStub to "image/jpeg")
                }
                path == "/api/v1/books/b-2/pages" ->
                    200 to ("""[{"number":1,"width":400,"height":600}]""".toByteArray() to "application/json")
                path.startsWith("/api/v1/books/b-2/pages/") ->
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
            pageConcurrency = 1,
        )

        manager.enqueueBooks(
            scope = scope,
            endpoint = endpoint,
            requests = listOf(
                OfflineDownloadRequest("b-1", "s-1", "Series", "Vol 1", bookNumberSort = 1.0),
                OfflineDownloadRequest("b-2", "s-1", "Series", "Vol 2", bookNumberSort = 2.0),
            ),
            startService = false,
        )
        manager.awaitIdleForTest()

        // BOTH b-1 and b-2 must be PAUSED(LOW_STORAGE) with 0 lingering QUEUED books!
        assertEquals(OfflineDownloadStatus.PAUSED, store.readManifest(scope.scopeHash, "b-1")?.status)
        assertEquals(OfflinePauseReason.LOW_STORAGE, store.readManifest(scope.scopeHash, "b-1")?.pauseReason)
        assertEquals(OfflineDownloadStatus.PAUSED, store.readManifest(scope.scopeHash, "b-2")?.status)
        assertEquals(OfflinePauseReason.LOW_STORAGE, store.readManifest(scope.scopeHash, "b-2")?.pauseReason)
        assertEquals(0, manager.queueState.value.queuedCount)

        // Simulate orphaned QUEUED book left on disk + free space restored -> resumeAll wakes worker!
        freeBytes.set(4L * 1024L * 1024L * 1024L)
        store.deleteBook(scope.scopeHash, "b-1")
        store.updateManifestIfExists(scope.scopeHash, "b-2") {
            it.copy(status = OfflineDownloadStatus.QUEUED, pauseReason = OfflinePauseReason.NONE)
        }
        manager.resumeAll(scope, endpoint, startService = false)
        manager.awaitIdleForTest()
        assertEquals(OfflineDownloadStatus.COMPLETED, store.readManifest(scope.scopeHash, "b-2")?.status)
    }

    @Test
    fun bindScopeNormalizesOrphanDownloadingAfterProcessRestart() {
        val store = OfflineComicStore(File(tempFolder.root, "sandbox-orphan"))
        val prefs = OfflinePrefs(RuntimeEnvironment.getApplication())
        store.writeManifest(
            OfflineBookManifest(
                scopeHash = scope.scopeHash,
                serverOrigin = scope.serverOrigin,
                userId = scope.userId,
                bookId = "b-orphan",
                seriesId = "s-1",
                seriesTitle = "Series",
                bookTitle = "Orphan Vol",
                status = OfflineDownloadStatus.DOWNLOADING,
                updatedAtMs = 1000L,
            ),
        )
        val manager = OfflineDownloadManager(store = store, prefs = prefs, sleepFn = {})
        // Binding without endpoint (e.g., cold offline shelf) normalizes DOWNLOADING -> PAUSED(USER).
        manager.bindScope(scope, endpoint = null, startService = false)
        val normalized = store.readManifest(scope.scopeHash, "b-orphan")
        assertEquals(OfflineDownloadStatus.PAUSED, normalized?.status)
        assertEquals(OfflinePauseReason.USER, normalized?.pauseReason)

        // Binding with endpoint under wifiOnly + METERED normalizes orphan DOWNLOADING -> PAUSED(WIFI_ONLY).
        store.writeManifest(normalized!!.copy(status = OfflineDownloadStatus.DOWNLOADING, pauseReason = OfflinePauseReason.NONE))
        prefs.save(OfflineSettings(wifiOnly = true))
        val meteredManager = OfflineDownloadManager(
            store = store,
            prefs = prefs,
            networkStateProvider = { OfflineNetworkState.METERED },
            sleepFn = {},
        )
        meteredManager.bindScope(scope, endpoint = endpoint, startService = false)
        assertEquals(OfflineDownloadStatus.PAUSED, store.readManifest(scope.scopeHash, "b-orphan")?.status)
        assertEquals(OfflinePauseReason.WIFI_ONLY, store.readManifest(scope.scopeHash, "b-orphan")?.pauseReason)
    }

    @Test
    fun processNetworkMonitorDistinguishesWifiOnlyVsNetworkLostAndSetWifiOnlyResumesOnCellular() = runBlocking {
        val store = OfflineComicStore(
            rootDir = File(tempFolder.root, "sandbox-netmon"),
            freeSpaceProvider = { 4L * 1024L * 1024L * 1024L },
        )
        val prefs = OfflinePrefs(RuntimeEnvironment.getApplication())
        prefs.save(OfflineSettings(wifiOnly = false))

        val monitorActive = AtomicBoolean(false)
        val hook = object : OfflineNetworkMonitorHook {
            override fun setMonitoring(active: Boolean) {
                monitorActive.set(active)
            }
        }
        var netState = OfflineNetworkState.DISCONNECTED
        val client = mockHttpClient { path, _ ->
            when {
                path.endsWith("/pages") -> 200 to ("""[{"number":1,"width":400,"height":600}]""".toByteArray() to "application/json")
                path.contains("/pages/") -> 200 to (jpegStub to "image/jpeg")
                else -> 404 to (ByteArray(0) to "text/plain")
            }
        }
        val manager = OfflineDownloadManager(
            store = store,
            prefs = prefs,
            httpClientProvider = { client },
            networkStateProvider = { netState },
            networkMonitorHook = hook,
            sleepFn = {},
        )

        // 1. wifiOnly=false + DISCONNECTED -> PAUSED(NETWORK_LOST), process monitor registered.
        manager.enqueueBooks(scope, endpoint, listOf(OfflineDownloadRequest("b-cell", "s-1", "S", "Vol Cell")), startService = false)
        assertEquals(OfflinePauseReason.NETWORK_LOST, store.readManifest(scope.scopeHash, "b-cell")?.pauseReason)
        assertTrue("Process-level network monitor must be active while awaiting reconnect", monitorActive.get())

        // Reconnect to METERED cellular -> NETWORK_LOST auto-resumes!
        netState = OfflineNetworkState.METERED
        manager.onNetworkStateChanged(OfflineNetworkState.METERED, startService = false)
        manager.awaitIdleForTest()
        assertEquals(OfflineDownloadStatus.COMPLETED, store.readManifest(scope.scopeHash, "b-cell")?.status)
        assertFalse("Process-level network monitor must unregister once queue settles", monitorActive.get())

        // 2. wifiOnly=true + METERED -> PAUSED(WIFI_ONLY); turning wifiOnly=false auto-resumes immediately!
        manager.setWifiOnly(true, startService = false)
        manager.enqueueBooks(scope, endpoint, listOf(OfflineDownloadRequest("b-toggle", "s-1", "S", "Vol Toggle")), startService = false)
        assertEquals(OfflinePauseReason.WIFI_ONLY, store.readManifest(scope.scopeHash, "b-toggle")?.pauseReason)
        assertTrue(monitorActive.get())

        manager.setWifiOnly(false, startService = false)
        manager.awaitIdleForTest()
        assertEquals(OfflineDownloadStatus.COMPLETED, store.readManifest(scope.scopeHash, "b-toggle")?.status)
        assertFalse(monitorActive.get())
    }

    @Test
    fun streamingEpubPrecheckAndMidStreamFloorPreventWritingPastStorageLimit() = runBlocking {
        val freeBytes = AtomicLong(600L * 1024L * 1024L) // 600 MiB free vs 512 MiB floor -> 88 MiB headroom
        val store = OfflineComicStore(
            rootDir = File(tempFolder.root, "sandbox-epub-floor"),
            freeSpaceProvider = { freeBytes.get() },
        )
        val prefs = OfflinePrefs(RuntimeEnvironment.getApplication())
        prefs.save(OfflineSettings(minFreeStorageMb = 512, wifiOnly = false))

        // Case 1: Content-Length = 200 MiB > 88 MiB headroom -> paused BEFORE streaming!
        val precheckClient = OkHttpClient.Builder().addInterceptor { chain ->
            val req = chain.request()
            val body = object : okhttp3.ResponseBody() {
                override fun contentType() = "application/epub+zip".toMediaType()
                override fun contentLength() = 200L * 1024L * 1024L
                override fun source(): BufferedSource = Buffer()
            }
            Response.Builder().request(req).protocol(Protocol.HTTP_1_1).code(200).message("OK").body(body).build()
        }.build()

        val manager1 = OfflineDownloadManager(
            store = store,
            prefs = prefs,
            httpClientProvider = { precheckClient },
            networkStateProvider = { OfflineNetworkState.UNMETERED_WIFI },
            sleepFn = {},
        )
        manager1.enqueueBooks(
            scope, endpoint,
            listOf(OfflineDownloadRequest("epub-big", "s-1", "Novel", "Big", mediaKind = OfflineMediaKind.EPUB_REFLOW)),
            startService = false,
        )
        manager1.awaitIdleForTest()
        assertEquals(OfflinePauseReason.LOW_STORAGE, store.readManifest(scope.scopeHash, "epub-big")?.pauseReason)
        assertFalse(File(store.bookDir(scope.scopeHash, "epub-big"), "${OfflineComicStore.EPUB_FILE_NAME}.part").exists())

        // Case 2: Unknown Content-Length (-1) drops below floor after 9 MiB -> mid-stream 8 MiB check pauses & deletes .part!
        freeBytes.set(600L * 1024L * 1024L)
        val streamClient = OkHttpClient.Builder().addInterceptor { chain ->
            val req = chain.request()
            val chunkedBody = object : okhttp3.ResponseBody() {
                override fun contentType() = "application/epub+zip".toMediaType()
                override fun contentLength() = -1L
                override fun source(): BufferedSource = object : Source {
                    private var emitted = 0L
                    override fun read(sink: Buffer, byteCount: Long): Long {
                        if (emitted >= 12L * 1024L * 1024L) return -1L
                        val n = minOf(byteCount, 64L * 1024L)
                        sink.write(ByteArray(n.toInt()))
                        emitted += n
                        if (emitted >= 8L * 1024L * 1024L) {
                            freeBytes.set(400L * 1024L * 1024L) // Drop below 512 MiB floor mid-stream
                        }
                        return n
                    }
                    override fun timeout(): Timeout = Timeout.NONE
                    override fun close() {}
                }.buffer()
            }
            Response.Builder().request(req).protocol(Protocol.HTTP_1_1).code(200).message("OK").body(chunkedBody).build()
        }.build()

        val manager2 = OfflineDownloadManager(
            store = store,
            prefs = prefs,
            httpClientProvider = { streamClient },
            networkStateProvider = { OfflineNetworkState.UNMETERED_WIFI },
            sleepFn = {},
        )
        manager2.enqueueBooks(
            scope, endpoint,
            listOf(OfflineDownloadRequest("epub-chunked", "s-1", "Novel", "Chunked", mediaKind = OfflineMediaKind.EPUB_REFLOW)),
            startService = false,
        )
        manager2.awaitIdleForTest()
        assertEquals(OfflinePauseReason.LOW_STORAGE, store.readManifest(scope.scopeHash, "epub-chunked")?.pauseReason)
        assertFalse(File(store.bookDir(scope.scopeHash, "epub-chunked"), "${OfflineComicStore.EPUB_FILE_NAME}.part").exists())
    }

    @Test
    fun serviceDoesNotStopBeforeStartCommandAndCancelAllDeletesOnlyIncompleteBooks() {
        val app = RuntimeEnvironment.getApplication()
        val manager = OfflineDownloadManager.getInstance(app)
        manager.store.writeManifest(
            OfflineBookManifest(
                scopeHash = scope.scopeHash, serverOrigin = scope.serverOrigin, userId = scope.userId,
                bookId = "b-completed", seriesId = "s-1", seriesTitle = "S", bookTitle = "Done",
                status = OfflineDownloadStatus.COMPLETED, totalPages = 1, downloadedPages = 1, updatedAtMs = 1000L,
            ),
        )
        manager.store.writeManifest(
            OfflineBookManifest(
                scopeHash = scope.scopeHash, serverOrigin = scope.serverOrigin, userId = scope.userId,
                bookId = "b-paused", seriesId = "s-1", seriesTitle = "S", bookTitle = "Paused",
                status = OfflineDownloadStatus.PAUSED, pauseReason = OfflinePauseReason.USER, updatedAtMs = 1000L,
            ),
        )
        manager.bindScope(scope, endpoint, startService = false)

        val controller = Robolectric.buildService(OfflineDownloadService::class.java).create()
        val service = controller.get()
        // onCreate() must NOT prematurely stopSelf() before onStartCommand() runs.
        assertFalse("Service must wait for onStartCommand before stopping", shadowOf(service).isStoppedBySelf)

        // ACTION_CANCEL_ALL promotes safely and deletes incomplete entries while keeping COMPLETED books.
        service.onStartCommand(Intent(app, OfflineDownloadService::class.java).setAction(OfflineDownloadService.ACTION_CANCEL_ALL), 0, 1)
        assertTrue(shadowOf(service).isStoppedBySelf)
        assertNotNull(manager.store.readManifest(scope.scopeHash, "b-completed"))
        assertNull(manager.store.readManifest(scope.scopeHash, "b-paused"))
        controller.destroy()
    }

    @Test
    fun syncRemoteBookReadStatesUpdatesOfflineManifestsWhileSkippingPendingBooks() = runBlocking {
        val store = OfflineComicStore(File(tempFolder.root, "sandbox-sync-read"))
        val prefs = OfflinePrefs(RuntimeEnvironment.getApplication())
        val manager = OfflineDownloadManager(store = store, prefs = prefs, sleepFn = {})
        val b1 = OfflineBookManifest(
            scopeHash = scope.scopeHash, serverOrigin = scope.serverOrigin, userId = scope.userId,
            bookId = "b-remote-read", seriesId = "s-1", seriesTitle = "S", bookTitle = "V1",
            status = OfflineDownloadStatus.COMPLETED, totalPages = 20, downloadedPages = 20,
            lastReadPage = 2, readCompleted = false, updatedAtMs = 1000L,
        )
        val b2 = b1.copy(bookId = "b-local-pending", bookTitle = "V2", lastReadPage = 15, readCompleted = true)
        store.writeManifest(b1)
        store.writeManifest(b2)
        manager.bindScope(scope, endpoint, startService = false)

        manager.syncRemoteBookReadStates(
            scopeHash = scope.scopeHash,
            states = listOf(
                OfflineRemoteBookReadState("b-remote-read", lastReadPage = 20, readCompleted = true),
                OfflineRemoteBookReadState("b-local-pending", lastReadPage = 3, readCompleted = false),
            ),
            skipBookIds = setOf("b-local-pending"),
        )
        // Wait briefly for IO coroutine to flush.
        val deadline = System.currentTimeMillis() + 3_000L
        while (store.readManifest(scope.scopeHash, "b-remote-read")?.readCompleted != true && System.currentTimeMillis() < deadline) {
            Thread.sleep(20)
        }
        assertTrue(store.readManifest(scope.scopeHash, "b-remote-read")?.readCompleted == true)
        assertEquals(20, store.readManifest(scope.scopeHash, "b-remote-read")?.lastReadPage)
        // Pending local book must NOT be downgraded by stale server state.
        assertTrue(store.readManifest(scope.scopeHash, "b-local-pending")?.readCompleted == true)
        assertEquals(15, store.readManifest(scope.scopeHash, "b-local-pending")?.lastReadPage)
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
