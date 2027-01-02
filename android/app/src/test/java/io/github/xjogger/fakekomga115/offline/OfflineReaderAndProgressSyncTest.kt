package io.github.xjogger.fakekomga115.offline

import android.content.Context
import android.graphics.Bitmap
import io.github.xjogger.fakekomga115.reader.data.OfflineReaderAdapter
import io.github.xjogger.fakekomga115.reader.data.ReaderApi
import io.github.xjogger.fakekomga115.reader.data.ReaderBook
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
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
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
