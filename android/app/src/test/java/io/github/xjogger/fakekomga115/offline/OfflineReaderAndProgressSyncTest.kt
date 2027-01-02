package io.github.xjogger.fakekomga115.offline

import android.content.Context
import android.content.Intent
import android.graphics.Bitmap
import android.os.Looper
import io.github.xjogger.fakekomga115.NativeReaderActivity
import io.github.xjogger.fakekomga115.reader.controller.ReaderBookLoader
import io.github.xjogger.fakekomga115.reader.controller.ReaderSettingsAndFilterController
import io.github.xjogger.fakekomga115.reader.data.EpubUnsupportedCode
import io.github.xjogger.fakekomga115.reader.data.OfflineReaderAdapter
import io.github.xjogger.fakekomga115.reader.data.ProgressInstant
import io.github.xjogger.fakekomga115.reader.data.ReaderApi
import io.github.xjogger.fakekomga115.reader.data.ReaderBook
import io.github.xjogger.fakekomga115.reader.data.ReaderHttpError
import io.github.xjogger.fakekomga115.reader.data.ReaderPageStore
import io.github.xjogger.fakekomga115.reader.data.ReaderProgress
import io.github.xjogger.fakekomga115.reader.data.ReaderProgressReplayer
import io.github.xjogger.fakekomga115.reader.data.SharedPreferencesProgressQueueStore
import io.github.xjogger.fakekomga115.reader.data.progressOriginKey
import io.github.xjogger.fakekomga115.reader.model.ReadingMode
import io.github.xjogger.fakekomga115.shell.PlatformCookieStore
import io.github.xjogger.fakekomga115.shell.ReaderPreferences
import io.github.xjogger.fakekomga115.shell.ServerOrigin
import kotlinx.coroutines.runBlocking
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import java.io.ByteArrayOutputStream
import java.io.File
import java.io.IOException
import java.util.concurrent.atomic.AtomicInteger

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class OfflineReaderAndProgressSyncTest {
    @get:Rule
    val tempFolder = TemporaryFolder()

    @Test
    fun airplaneModeOfflineReaderServesPagesCachedOnlyAndSiblingsWithZeroNetwork() = runBlocking {
        val store = OfflineComicStore(File(tempFolder.root, "offline-reader"))
        val origin = ServerOrigin.parse("https://airplane.example.com")
        val scope = OfflineScopeKey.from(origin, "u-flight")
        val pngBytes = encodeTinyPng(64, 96)

        // Seed 2 completed offline comic volumes in the same series.
        seedCompletedComic(store, scope, "s-1", "vc-1", "Chapter 1", 1.0, listOf(pngBytes, pngBytes))
        seedCompletedComic(store, scope, "s-1", "vc-2", "Chapter 2", 2.0, listOf(pngBytes))

        val dataSource = OfflinePageDataSource(store, scope)
        val loaded = OfflineReaderAdapter.loadBook(dataSource, "vc-1")
        assertNotNull(loaded)
        assertEquals("vc-1", loaded!!.book.id)
        assertEquals("s-1", loaded.book.seriesId)
        assertEquals(2, loaded.pagesResponse.pages.size)
        assertEquals(ReadingMode.RIGHT_TO_LEFT, loaded.pagesResponse.readingDirectionHint)
        assertEquals("local", loaded.loadStatus.provider)

        // Offline sibling lookup walks Chapter 1 <-> Chapter 2 with zero network.
        val next = OfflineReaderAdapter.findSibling(dataSource, loaded.book, forward = true)
        assertEquals("vc-2", next?.id)
        val prev = OfflineReaderAdapter.findSibling(dataSource, next!!, forward = false)
        assertEquals("vc-1", prev?.id)

        // ReaderPageStore serves open(), openWithOffload(), openCachedOnly() (AI bubbles / free loupe!),
        // hasCached(), and size() directly from local files with ZERO HTTP fetches.
        val networkCalls = AtomicInteger(0)
        val pageStore = ReaderPageStore.forOfflineTest(
            cacheDir = File(tempFolder.root, "page-cache").apply { mkdirs() },
            offlinePageProvider = { bookId, pageNum -> dataSource.resolvePageFile(bookId, pageNum) },
            fetchPage = { _, _, _ ->
                networkCalls.incrementAndGet()
                throw IOException("Network unavailable in airplane mode")
            },
        )
        try {
            val page1 = loaded.pagesResponse.pages[0]
            assertTrue(pageStore.hasCached(loaded.book, page1))

            // 1. Display stream (openWithOffload)
            pageStore.openWithOffload(loaded.book, page1, offloadRequest = null).use { opened ->
                val bytes = opened.stream.readBytes()
                assertEquals(pngBytes.size, bytes.size)
                // Duplicator also works zero-network.
                opened.duplicate()!!.use { dup ->
                    assertEquals(pngBytes.size, dup.stream.readBytes().size)
                }
            }

            // 2. Side-channel AI bubble & free loupe lookup (openCachedOnly)
            pageStore.openCachedOnly(loaded.book, page1)!!.use { cachedStream ->
                assertEquals(pngBytes.size, cachedStream.readBytes().size)
            }

            // 3. Dimension probing works offline
            val size = pageStore.size(loaded.book, page1)
            assertEquals(64, size.width)
            assertEquals(96, size.height)

            assertEquals("Offline reading must trigger 0 network fetches", 0, networkCalls.get())
        } finally {
            pageStore.close()
        }
    }

    @Test
    fun offlineReflowEpubStagesToSharedCacheWithoutExposingPrivateSandbox() {
        val app = RuntimeEnvironment.getApplication()
        val store = OfflineComicStore(File(tempFolder.root, "offline-epub"))
        val scope = OfflineScopeKey.from("https://airplane.example.com", "u-epub")
        val content = "PK\u0003\u0004offline-epub-payload".toByteArray()

        val part = store.createEpubPartFile(scope.scopeHash, "epub-1").apply { writeBytes(content) }
        store.commitEpubPartFile(scope.scopeHash, "epub-1", part)
        store.writeManifest(
            OfflineBookManifest(
                scopeHash = scope.scopeHash,
                serverOrigin = scope.serverOrigin,
                userId = scope.userId,
                bookId = "epub-1",
                seriesId = "s-novel",
                seriesTitle = "Novel",
                bookTitle = "Vol 1",
                mediaKind = OfflineMediaKind.EPUB_REFLOW,
                status = OfflineDownloadStatus.COMPLETED,
                totalPages = 1,
                downloadedPages = 1,
                epubFileName = "Novel_Vol1.epub",
                updatedAtMs = 1000L,
            ),
        )

        val ds = OfflinePageDataSource(store, scope)
        val staged = ds.prepareOfflineEpubForExternalViewer(app, "epub-1")
        assertNotNull(staged)
        assertEquals("Novel_Vol1.epub", staged!!.second)
        assertTrue(staged.first.isFile)
        assertEquals(content.size.toLong(), staged.first.length())
        assertTrue(staged.first.canonicalPath.startsWith(File(app.cacheDir, "shared_books").canonicalPath))

        // Path-traversal epubFileName is sanitized cleanly and shared-epubs cache is pruned to <= 4 files.
        store.writeManifest(
            store.readManifest(scope.scopeHash, "epub-1")!!.copy(epubFileName = "../../../etc/passwd"),
        )
        repeat(6) {
            val s = ds.prepareOfflineEpubForExternalViewer(app, "epub-1")
            assertNotNull(s)
            assertFalse("Sanitized filename must not contain path separators", s!!.second.contains("/") || s.second.contains(".."))
            assertTrue(s.second.endsWith(".epub"))
        }
        val stagedFiles = File(app.cacheDir, "shared_books/shared-epubs").listFiles()?.filter { it.isFile }.orEmpty()
        assertTrue("Expected shared-epubs to be pruned to <= 4 files, got ${stagedFiles.size}", stagedFiles.size <= 4)
    }

    @Test
    fun offlineModeSkipsAutoProgressNetworkFlushMirrorsAlignToRemoteAndExemptsCookieChange() = runBlocking {
        val app = RuntimeEnvironment.getApplication()
        val prefs = app.getSharedPreferences("test_offline_zero_net_${System.nanoTime()}", Context.MODE_PRIVATE)
        val queueStore = SharedPreferencesProgressQueueStore(prefs)
        val comicStore = OfflineComicStore(File(tempFolder.root, "offline-zero-net"))
        val origin = ServerOrigin.parse("https://zero-net.example.com")
        val scope = OfflineScopeKey.from(origin, "u-zero")
        val pngBytes = encodeTinyPng(32, 48)
        seedCompletedComic(comicStore, scope, "s-1", "b-zero", "Vol 1", 1.0, listOf(pngBytes))

        val httpCalls = AtomicInteger(0)
        val countingClient = OkHttpClient.Builder().addInterceptor {
            httpCalls.incrementAndGet()
            throw IOException("Network must not be called in offlineMode")
        }.build()
        PlatformCookieStore.setCookie(origin.url, "fk115_session=initial-cookie")
        val session = ReaderPreferences.Session(origin, false)
        val api = ReaderApi(session, foregroundClient = countingClient).apply { seedUserId("u-zero") }

        val progress = ReaderProgress(
            api = api,
            incognito = false,
            queueStore = queueStore,
            onLocalRecorded = { bookId, page, completed ->
                comicStore.updateReadingProgress(scope.scopeHash, bookId, page, completed)
            },
            offlineMode = true,
        )
        val book = ReaderBook("b-zero", "s-1", "Vol 1", "1", 1)
        progress.viewed(book, page = 1, total = 1, pageFinished = true)
        assertNull(progress.flush())
        assertNull(progress.replayPersisted(force = true))
        assertEquals("offlineMode ReaderProgress must issue 0 HTTP calls", 0, httpCalls.get())
        assertTrue(comicStore.readManifest(scope.scopeHash, "b-zero")?.readCompleted == true)

        // alignToRemote also mirrors remote completion into OfflineComicStore via onLocalRecorded.
        comicStore.updateReadingProgress(scope.scopeHash, "b-zero", page = 1, completed = false)
        progress.alignToRemote(
            book = book,
            remotePage = 1,
            total = 1,
            remoteCompleted = true,
            remoteUpdatedAt = ProgressInstant(1_767_100_000_000L),
            rawUpdatedAt = "2027-01-02T11:00:00Z",
        )
        assertTrue(comicStore.readManifest(scope.scopeHash, "b-zero")?.readCompleted == true)

        // Changing cookies while reading in offlineMode must NOT throw 409 USER_CONTEXT_MISMATCH.
        PlatformCookieStore.setCookie(origin.url, "fk115_session=rotated-cookie")
        assertFalse(session.current())
        val ds = OfflinePageDataSource(comicStore, scope)
        val pageStore = ReaderPageStore(
            cacheDir = File(tempFolder.root, "offline-cookie-cache").apply { mkdirs() },
            api = api,
            offlinePageProvider = ds::resolvePageFile,
            offlineMode = true,
        )
        try {
            val loaded = OfflineReaderAdapter.loadBook(ds, "b-zero")!!
            val page1 = loaded.pagesResponse.pages.first()
            assertTrue(pageStore.hasCached(loaded.book, page1))
            pageStore.openWithOffload(loaded.book, page1, offloadRequest = null).use { opened ->
                assertEquals(pngBytes.size, opened.stream.readBytes().size)
            }
            pageStore.openCachedOnly(loaded.book, page1)!!.use { cached ->
                assertEquals(pngBytes.size, cached.readBytes().size)
            }
        } finally {
            pageStore.close()
        }
    }

    @Test
    fun offlineReflowEpubInReaderBookLoaderTriggersZeroNetworkReflowFallbackAndLocalOriginOpens(): Unit = runBlocking {
        val app = RuntimeEnvironment.getApplication()
        val store = OfflineComicStore(File(tempFolder.root, "offline-epub-loader"))
        val origin = ServerOrigin.parse("http://127.0.0.1:45678")
        val scope = OfflineScopeKey.from(origin, "u-local-epub", isLocal = true)
        assertEquals("local", scope.serverOrigin)

        val part = store.createEpubPartFile(scope.scopeHash, "epub-local-1").apply {
            writeBytes("PK\u0003\u0004local-reflow".toByteArray())
        }
        store.commitEpubPartFile(scope.scopeHash, "epub-local-1", part)
        store.writeManifest(
            OfflineBookManifest(
                scopeHash = scope.scopeHash,
                serverOrigin = "local",
                userId = "u-local-epub",
                bookId = "epub-local-1",
                seriesId = "s-local",
                seriesTitle = "Local Novel",
                bookTitle = "Vol 1",
                mediaKind = OfflineMediaKind.EPUB_REFLOW,
                status = OfflineDownloadStatus.COMPLETED,
                totalPages = 1,
                downloadedPages = 1,
                epubFileName = "LocalNovel.epub",
                updatedAtMs = 1000L,
            ),
        )

        val networkHits = AtomicInteger(0)
        val failClient = OkHttpClient.Builder().addInterceptor {
            networkHits.incrementAndGet()
            throw IOException("Zero network allowed in offlineMode")
        }.build()
        val session = ReaderPreferences.Session(origin, true)
        val api = ReaderApi(session, foregroundClient = failClient).apply { seedUserId("u-local-epub") }
        val pageStore = ReaderPageStore(
            cacheDir = File(tempFolder.root, "epub-loader-cache").apply { mkdirs() },
            api = api,
            offlineMode = true,
        )
        Robolectric.buildActivity(android.app.Activity::class.java).use { hostController ->
            val hostActivity = hostController.setup().get()
            try {
                val loader = ReaderBookLoader(
                    context = app,
                    api = api,
                    offlineMode = true,
                    settingsController = ReaderSettingsAndFilterController(
                        object : io.github.xjogger.fakekomga115.reader.controller.ReaderSettingsHost {
                            override val activity: android.app.Activity get() = hostActivity
                            override val readerScope get() = kotlinx.coroutines.CoroutineScope(kotlinx.coroutines.Dispatchers.Unconfined)
                            override val api: ReaderApi get() = api
                            override val seriesId: String get() = "s-local"
                            override val isEinkMode: Boolean get() = false
                            override val isClosing: Boolean get() = false
                            override val isDestroyed: Boolean get() = false
                            override val isResumed: Boolean get() = true
                            override val isReady: Boolean get() = false
                            override val isStatusVisible: Boolean get() = false
                            override val book: ReaderBook? get() = null
                            override val page: Int get() = 1
                            override val selectedPage: Int? get() = null
                            override val hasPrefetchJob: Boolean get() = false
                            override val effectiveMode: ReadingMode get() = ReadingMode.RIGHT_TO_LEFT
                            override val readingDirection = io.github.xjogger.fakekomga115.reader.model.SeriesReadingDirection()
                            override val bookReadingDirectionHint: ReadingMode? get() = null
                            override fun onSeriesTitleLoaded(title: String) {}
                            override fun onReadingDirectionLoaded(direction: io.github.xjogger.fakekomga115.reader.model.SeriesReadingDirection) {}
                            override fun onBackgroundSettingChanged() {}
                            override fun onShowGuideChanged(visible: Boolean) {}
                            override fun onFlashSettingChanged() {}
                            override fun onCancelInspecting() {}
                            override fun onConfigRefreshedForMagnifier(updated: io.github.xjogger.fakekomga115.reader.model.ReaderConfigSnapshot) {}
                            override fun onApplyBrightness() {}
                            override fun onApplyAppearance() {}
                            override fun onRenderViewer() {}
                            override fun onSyncFreeLoupeHost() {}
                            override fun onInspectWebtoon() {}
                            override fun onPrefetchNext() {}
                            override fun toast(message: String) {}
                        },
                    ),
                    offlineStore = store,
                    progressProvider = { null },
                )
                var fetched: ReaderBook? = null
                val caught = runCatching {
                    loader.loadBook(
                        bookId = "epub-local-1",
                        seriesId = "s-local",
                        store = pageStore,
                        sessionLowBandwidth = false,
                        lowBandwidthState = null,
                        onLowBandwidthState = {},
                        onFetchedBook = { fetched = it },
                        onStatusPoll = { _, _ -> },
                    )
                }.exceptionOrNull()
                assertTrue("Expected ReaderHttpError(422, EPUB_REFLOW_UNSUPPORTED), got $caught", caught is ReaderHttpError)
                val httpErr = caught as ReaderHttpError
                assertEquals(422, httpErr.status)
                assertEquals(EpubUnsupportedCode.REFLOW, httpErr.epubUnsupported?.code)
                assertEquals("epub-local-1", fetched?.id)
                assertEquals("reflow", fetched?.epubLayout)
                assertEquals("Zero network hits allowed when opening offline EPUB", 0, networkHits.get())
                assertTrue(loader.hasOfflineEpub("epub-local-1"))
                val staged = loader.prepareOfflineEpub("epub-local-1")
                assertNotNull(staged)
                assertEquals("LocalNovel.epub", staged!!.displayName)
            } finally {
                pageStore.close()
            }
        }
        shadowOf(Looper.getMainLooper()).idle()

        // NativeReaderActivity launched in offlineMode with raw origin="local" and no cookies must NOT immediately finish().
        val intent = Intent(app, NativeReaderActivity::class.java)
            .putExtra("origin", "local")
            .putExtra("local", false)
            .putExtra("sessionKey", "stale-or-empty")
            .putExtra("offlineUserId", "u-local-epub")
            .putExtra("offlineMode", true)
            .putExtra("seriesId", "s-local")
            .putExtra("bookId", "epub-local-1")
            .putExtra("page", 1)
            .putExtra("einkMode", true)
        Robolectric.buildActivity(NativeReaderActivity::class.java, intent).use { controller ->
            val activity = controller.setup().get()
            assertFalse("NativeReaderActivity must accept origin=\"local\" in offlineMode without finishing", activity.isFinishing)
        }
        shadowOf(Looper.getMainLooper()).idle()
        Unit
    }

    @Test
    fun progressReplayerEnforcesScopeHashIsolationAndMirrorsOfflineProgress() = runBlocking {
        val app = RuntimeEnvironment.getApplication()
        val prefs = app.getSharedPreferences("test_progress_scope_${System.nanoTime()}", Context.MODE_PRIVATE)
        val queueStore = SharedPreferencesProgressQueueStore(prefs)
        val comicStore = OfflineComicStore(File(tempFolder.root, "offline-prog"))

        val originA = ServerOrigin.parse("https://srv-a.example.com")
        val originB = ServerOrigin.parse("https://srv-b.example.com")
        PlatformCookieStore.setCookie(originA.url, "fk115_session=tok-a")
        PlatformCookieStore.setCookie(originB.url, "fk115_session=tok-b")

        val scopeA = OfflineScopeKey.from(originA, "user-A")
        val scopeAUser2 = OfflineScopeKey.from(originA, "user-B")
        seedCompletedComic(comicStore, scopeA, "s-1", "b-1", "Vol 1", 1.0, listOf(encodeTinyPng(16, 16)))

        // Offline API always throws IOException (simulating airplane mode).
        val offlineClient = OkHttpClient.Builder().addInterceptor { throw IOException("Airplane mode") }.build()
        val sessionA = ReaderPreferences.Session(originA, false)
        val offlineApiA = ReaderApi(sessionA, foregroundClient = offlineClient).apply { seedUserId("user-A") }

        val progress = ReaderProgress(
            api = offlineApiA,
            incognito = false,
            queueStore = queueStore,
            nowMillis = { 1_767_000_000_000L },
            onLocalRecorded = { bookId, page, completed ->
                comicStore.updateReadingProgress(scopeA.scopeHash, bookId, page, completed)
            },
        )
        progress.viewed(ReaderBook("b-1", "s-1", "Vol 1", "1", 1), page = 8, total = 10, pageFinished = true)

        // 1. OfflineComicStore manifest is updated immediately even before network sync!
        val updatedManifest = comicStore.readManifest(scopeA.scopeHash, "b-1")
        assertEquals(1, updatedManifest?.lastReadPage) // clamped to totalPages=1 in test stub
        assertFalse(updatedManifest?.readCompleted == true)

        // 2. Persisted entry carries exact scopeHash and is isolated from user-B and srv-B!
        val pendingA = queueStore.load(progressOriginKey(originA, false), "user-A")
        assertEquals(1, pendingA.size)
        assertEquals(scopeA.scopeHash, pendingA[0].scopeHash)
        assertTrue(queueStore.load(progressOriginKey(originA, false), "user-B").isEmpty())
        assertTrue(queueStore.load(progressOriginKey(originB, false), "user-A").isEmpty())
        assertFalse(scopeA.scopeHash == scopeAUser2.scopeHash)

        // 3. Replaying for user-B sends 0 requests; replaying for user-A sends 1 PATCH with client timestamp.
        val replayedUserIds = mutableListOf<String>()
        val replayedClientTimestamps = mutableListOf<String?>()
        val onlineClient = OkHttpClient.Builder().addInterceptor { chain ->
            val req = chain.request()
            replayedUserIds.add(req.header("X-FK115-User-Id").orEmpty())
            replayedClientTimestamps.add(req.header(ReaderApi.PROGRESS_CLIENT_UPDATED_AT_HEADER))
            Response.Builder()
                .request(req)
                .protocol(Protocol.HTTP_1_1)
                .code(204)
                .message("No Content")
                .header(ReaderApi.PROGRESS_UPDATED_AT_HEADER, "2027-01-02T10:15:00.000Z")
                .body(ByteArray(0).toResponseBody("text/plain".toMediaType()))
                .build()
        }.build()

        val syncedForWrongUser = ReaderProgressReplayer.replayAccountQueue(
            store = queueStore,
            session = sessionA,
            userId = "user-B",
            deviceId = "dev-1",
            apiFactory = { s, d -> ReaderApi(s, d, foregroundClient = onlineClient) },
        )
        assertTrue(syncedForWrongUser.isEmpty())
        assertTrue(replayedUserIds.isEmpty())

        val syncedForA = ReaderProgressReplayer.replayAccountQueue(
            store = queueStore,
            session = sessionA,
            userId = "user-A",
            deviceId = "dev-1",
            apiFactory = { s, d -> ReaderApi(s, d, foregroundClient = onlineClient) },
        )
        assertEquals(1, syncedForA.size)
        assertEquals(listOf("user-A"), replayedUserIds)
        assertFalse(replayedClientTimestamps.single().isNullOrBlank())

        // 4. Tampered scopeHash in SharedPreferences bucket is rejected fail-closed.
        val bucketKey = prefs.all.keys.first { it.startsWith("bucket_") }
        val tampered = JSONObject(prefs.getString(bucketKey, "{}")!!).put("scopeHash", "0".repeat(64))
        prefs.edit().putString(bucketKey, tampered.toString()).commit()
        assertTrue(queueStore.load(progressOriginKey(originA, false), "user-A").isEmpty())
    }

    private fun seedCompletedComic(
        store: OfflineComicStore,
        scope: OfflineScopeKey,
        seriesId: String,
        bookId: String,
        title: String,
        sort: Double,
        pagePayloads: List<ByteArray>,
    ) {
        val records = ArrayList<OfflinePageRecord>(pagePayloads.size)
        pagePayloads.forEachIndexed { idx, bytes ->
            val num = idx + 1
            val part = store.createPagePartFile(scope.scopeHash, bookId, num).apply { writeBytes(bytes) }
            val file = store.commitPagePartFile(scope.scopeHash, bookId, num, "png", part)
            records.add(OfflinePageRecord(num, file.name, "image/png", 64, 96, file.length()))
        }
        store.writePagesIndex(scope.scopeHash, OfflinePagesIndex(bookId, "RIGHT_TO_LEFT", records))
        store.writeManifest(
            OfflineBookManifest(
                scopeHash = scope.scopeHash,
                serverOrigin = scope.serverOrigin,
                userId = scope.userId,
                bookId = bookId,
                seriesId = seriesId,
                seriesTitle = "Offline Series",
                bookTitle = title,
                bookNumberLabel = sort.toInt().toString(),
                bookNumberSort = sort,
                mediaKind = OfflineMediaKind.COMIC_PAGES,
                qualityMode = OfflineQualityMode.ORIGINAL,
                totalPages = records.size,
                downloadedPages = records.size,
                bytesOnDisk = store.recomputeBookBytesOnDisk(scope.scopeHash, bookId),
                status = OfflineDownloadStatus.COMPLETED,
                readingDirection = "RIGHT_TO_LEFT",
                updatedAtMs = 1_700_000_000_000L,
            ),
        )
    }

    private fun encodeTinyPng(width: Int, height: Int): ByteArray {
        val bmp = Bitmap.createBitmap(width, height, Bitmap.Config.ARGB_8888)
        return try {
            val out = ByteArrayOutputStream()
            bmp.compress(Bitmap.CompressFormat.PNG, 100, out)
            out.toByteArray()
        } finally {
            bmp.recycle()
        }
    }
}
