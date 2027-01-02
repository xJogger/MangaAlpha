package io.github.xjogger.fakekomga115.offline

import io.github.xjogger.fakekomga115.shell.ServerOrigin
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config
import java.io.File

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class OfflineComicStoreAndScopeTest {
    @get:Rule
    val tempFolder = TemporaryFolder()

    @Test
    fun scopeKeyCanonicalizesOriginAndIsolatesTenantsAndLocalMode() {
        val a1 = OfflineScopeKey.from("https://Manga.Example.COM:443/", "user-1", isLocal = false)
        val a2 = OfflineScopeKey.from("https://manga.example.com", " user-1 ", isLocal = false)
        val b1 = OfflineScopeKey.from("https://manga.example.com", "user-2", isLocal = false)
        val srv2 = OfflineScopeKey.from("http://nas.local:25600", "user-1", isLocal = false)
        val local1 = OfflineScopeKey.from("http://127.0.0.1:41234", "user-1", isLocal = true)
        val local2 = OfflineScopeKey.from("http://127.0.0.1:59999", "user-1", isLocal = true)

        assertTrue(a1.isValid)
        assertEquals(64, a1.scopeHash.length)
        assertEquals(a1.scopeHash, a2.scopeHash)
        assertNotEquals(a1.scopeHash, b1.scopeHash)
        assertNotEquals(a1.scopeHash, srv2.scopeHash)
        assertEquals("local", local1.serverOrigin)
        assertEquals(local1.scopeHash, local2.scopeHash)
        assertNotEquals(a1.scopeHash, local1.scopeHash)

        // Multi-tenant isolation inside OfflineComicStore
        val store = OfflineComicStore(File(tempFolder.root, "offline_comics"))
        val mA = sampleManifest(a1, "0A1B2C3D4E5F6", "s-1", "Vol 1", 1.0)
        val mB = sampleManifest(b1, "0A1B2C3D4E5F6", "s-1", "Secret Vol 1", 1.0)
        store.writeManifest(mA)
        store.writeManifest(mB)

        assertTrue(File(store.rootDir, ".nomedia").isFile)
        assertEquals(listOf("Vol 1"), store.listManifests(a1.scopeHash).map { it.bookTitle })
        assertEquals(listOf("Secret Vol 1"), store.listManifests(b1.scopeHash).map { it.bookTitle })

        // Deleting in scope A never touches scope B.
        store.clearScope(a1.scopeHash)
        assertTrue(store.listManifests(a1.scopeHash).isEmpty())
        assertEquals(1, store.listManifests(b1.scopeHash).size)
    }

    @Test
    fun pathSafetyRejectsTraversalAndInvalidIdentifiers() {
        val store = OfflineComicStore(File(tempFolder.root, "offline_comics"))
        val scope = OfflineScopeKey.from("https://manga.example.com", "u-1")
        val badIds = listOf("", ".", "..", "../escape", "a/b", "a\\b", "book id", "book\u0000id")
        for (bad in badIds) {
            assertFalse("Expected invalid bookId: $bad", OfflinePathSafety.isValidId(bad))
            assertTrue(
                "Expected store.bookDir to throw for $bad",
                runCatching { store.bookDir(scope.scopeHash, bad) }.isFailure,
            )
            assertNull(store.readManifest(scope.scopeHash, bad))
        }
        assertFalse(OfflinePathSafety.isValidScopeHash("../etc"))
        assertFalse(OfflinePathSafety.isValidScopeHash("UPPERCASE01234567890123456789012"))
        assertTrue(
            "Expected store.scopeDir to throw for traversal scope",
            runCatching { store.scopeDir("../evil") }.isFailure,
        )
        // Standard physical bookId & #25 13-char TSID vc_id are both valid.
        assertTrue(OfflinePathSafety.isValidId("0H9K2M4P6Q8R0"))
        assertTrue(OfflinePathSafety.isValidId("book_123-abc"))
    }

    @Test
    fun atomicManifestRoundTripAndResumablePageScan() {
        val store = OfflineComicStore(File(tempFolder.root, "offline_comics"))
        val scope = OfflineScopeKey.from("https://manga.example.com", "u-1")
        val bookId = "0H9K2M4P6Q8R0"
        val manifest = sampleManifest(scope, bookId, "s-10", "Chapter 1", 1.0).copy(
            qualityMode = OfflineQualityMode.DATA_SAVER_1280,
            totalPages = 3,
            downloadedPages = 2,
            status = OfflineDownloadStatus.PAUSED,
            pauseReason = OfflinePauseReason.WIFI_ONLY,
            readingDirection = "RIGHT_TO_LEFT",
            lastReadPage = 2,
        )
        store.writeManifest(manifest)
        val loaded = store.readManifest(scope.scopeHash, bookId)
        assertEquals(manifest, loaded)
        assertFalse(File(store.bookDir(scope.scopeHash, bookId), "manifest.json.tmp").exists())

        // Write page 1 & page 2 cleanly plus a stale 00003.part and a zero-byte 00004.jpg.
        val p1Part = store.createPagePartFile(scope.scopeHash, bookId, 1).apply { writeBytes(byteArrayOf(1, 2, 3, 4)) }
        store.commitPagePartFile(scope.scopeHash, bookId, 1, "jpg", p1Part)
        val p2Part = store.createPagePartFile(scope.scopeHash, bookId, 2).apply { writeBytes(byteArrayOf(5, 6, 7, 8, 9)) }
        store.commitPagePartFile(scope.scopeHash, bookId, 2, "png", p2Part)
        val stalePart = store.createPagePartFile(scope.scopeHash, bookId, 3).apply { writeBytes(byteArrayOf(9, 9)) }
        val zeroPage = File(store.pagesDir(scope.scopeHash, bookId), "00004.jpg").apply { createNewFile() }

        val scanned = store.scanExistingCompletedPages(scope.scopeHash, bookId)
        assertEquals(setOf(1, 2), scanned.keys)
        assertEquals("00001.jpg", scanned[1]?.fileName)
        assertEquals("image/jpeg", scanned[1]?.mediaType)
        assertEquals(4L, scanned[1]?.sizeBytes)
        assertEquals("00002.png", scanned[2]?.fileName)
        assertEquals("image/png", scanned[2]?.mediaType)
        assertFalse("Stale .part must be pruned", stalePart.exists())
        assertFalse("Zero-byte page file must be pruned", zeroPage.exists())
    }

    @Test
    fun pageUrlsHonorQualityModeAndNeverAppendEinkFlag() {
        val origin = ServerOrigin.parse("https://manga.example.com")
        val origUrl = OfflineBatchPlanner.buildPageImageUrl(origin, "0H9K2M4P6Q8R0", 7, OfflineQualityMode.ORIGINAL)
        val saverUrl = OfflineBatchPlanner.buildPageImageUrl(origin, "0H9K2M4P6Q8R0", 7, OfflineQualityMode.DATA_SAVER_1280)

        assertEquals(
            "https://manga.example.com/api/v1/books/0H9K2M4P6Q8R0/pages/7?updateProgress=false&low_bw=0",
            origUrl,
        )
        assertEquals(
            "https://manga.example.com/api/v1/books/0H9K2M4P6Q8R0/pages/7?updateProgress=false&low_bw=1",
            saverUrl,
        )
        assertFalse("Offline ORIGINAL URL must never contain eink=1", origUrl.contains("eink="))
        assertFalse("Offline DATA_SAVER URL must never contain eink=1", saverUrl.contains("eink="))
    }

    @Test
    fun batchPlannerSupportsAllFourPresetsAndSkipsCompletedVolumes() {
        val candidates = (1..8).map { i ->
            OfflineDownloadRequest(
                bookId = "vc_$i",
                seriesId = "s-1",
                seriesTitle = "Series One",
                bookTitle = "Chapter $i",
                bookNumberSort = i.toDouble(),
                readCompleted = i <= 2,
            )
        }
        val existing = mapOf(
            "vc_3" to OfflineDownloadStatus.COMPLETED,
            "vc_4" to OfflineDownloadStatus.PAUSED,
        )

        val entire = OfflineBatchPlanner.selectBooks(candidates, OfflineBatchPreset.EntireSeries, existing)
        assertEquals(listOf("vc_1", "vc_2", "vc_4", "vc_5", "vc_6", "vc_7", "vc_8"), entire.map { it.bookId })

        val unread = OfflineBatchPlanner.selectBooks(candidates, OfflineBatchPreset.AllUnread, existing)
        assertEquals(listOf("vc_4", "vc_5", "vc_6", "vc_7", "vc_8"), unread.map { it.bookId })

        val next5 = OfflineBatchPlanner.selectBooks(
            candidates + OfflineDownloadRequest("vc_9", "s-1", "Series One", "Chapter 9", bookNumberSort = 9.0),
            OfflineBatchPreset.Next5Unread,
            existing,
        )
        assertEquals(listOf("vc_4", "vc_5", "vc_6", "vc_7", "vc_8"), next5.map { it.bookId })

        val custom = OfflineBatchPlanner.selectBooks(
            candidates,
            OfflineBatchPreset.CustomSelected(setOf("vc_7", "vc_3", "vc_2")),
            existing,
        )
        assertEquals(listOf("vc_2", "vc_7"), custom.map { it.bookId })
    }

    @Test
    fun magicByteSniffingDetectsCommonImageFormatsWithoutWebKit() {
        assertEquals("jpg" to "image/jpeg", OfflineBatchPlanner.inferImageExtensionAndMime(null, byteArrayOf(0xFF.toByte(), 0xD8.toByte(), 0xFF.toByte(), 0xE0.toByte())))
        assertEquals("png" to "image/png", OfflineBatchPlanner.inferImageExtensionAndMime(null, byteArrayOf(0x89.toByte(), 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A)))
        assertEquals("webp" to "image/webp", OfflineBatchPlanner.inferImageExtensionAndMime(null, "RIFF1234WEBP".toByteArray()))
        assertEquals("gif" to "image/gif", OfflineBatchPlanner.inferImageExtensionAndMime(null, "GIF89a......".toByteArray()))
        assertEquals("jpg" to "image/jpeg", OfflineBatchPlanner.inferImageExtensionAndMime("image/jpeg; charset=binary", byteArrayOf(0, 1, 2)))
        assertEquals("bin" to "application/octet-stream", OfflineBatchPlanner.inferImageExtensionAndMime(null, byteArrayOf(0, 1, 2)))
    }

    @Test
    fun deleteCompletedBooksRemovesOnlyReadVolumesAndReportsFreedBytes() {
        val store = OfflineComicStore(File(tempFolder.root, "offline_comics"))
        val scope = OfflineScopeKey.from("https://manga.example.com", "u-1")
        val readBook = sampleManifest(scope, "b-read", "s-1", "Vol 1", 1.0).copy(
            status = OfflineDownloadStatus.COMPLETED,
            readCompleted = true,
        )
        val unreadBook = sampleManifest(scope, "b-unread", "s-1", "Vol 2", 2.0).copy(
            status = OfflineDownloadStatus.COMPLETED,
            readCompleted = false,
        )
        store.writeManifest(readBook)
        store.writeManifest(unreadBook)
        store.writeCoverBytes(scope.scopeHash, "b-read", ByteArray(512) { 1 })

        val result = store.deleteCompletedBooks(scope.scopeHash)
        assertEquals(1, result.deletedBooks)
        assertTrue(result.freedBytes >= 512L)
        assertNull(store.readManifest(scope.scopeHash, "b-read"))
        assertNotNull(store.readManifest(scope.scopeHash, "b-unread"))
    }

    @Test
    fun separateStoreInstancesShareCanonicalRootLockAndAtomicPageCommitGuardsRaces() {
        val root = File(tempFolder.root, "offline_comics_lock")
        val storeA = OfflineComicStore(root)
        val storeB = OfflineComicStore(File(root.path + "/."))
        assertTrue(
            "Stores targeting the same canonical rootDir must share one lock monitor",
            OfflineComicStore.lockForRoot(storeA.rootDir) === OfflineComicStore.lockForRoot(storeB.rootDir),
        )

        val scope = OfflineScopeKey.from("https://manga.example.com", "u-lock")
        val manifest = sampleManifest(scope, "b-race", "s-1", "Vol Race", 1.0).copy(
            status = OfflineDownloadStatus.DOWNLOADING,
            totalPages = 4,
            downloadedPages = 1,
            parentBookId = "pack-001",
        )
        storeA.writeManifest(manifest)
        // Parent book ID round-trips cleanly.
        assertEquals("pack-001", storeB.readManifest(scope.scopeHash, "b-race")?.parentBookId)

        // Reader updates lastReadPage/readCompleted via storeB while page 2 commits via storeA.
        storeB.updateReadingProgress(scope.scopeHash, "b-race", page = 3, completed = true)
        val part2 = storeA.createPagePartFileIfDownloading(scope.scopeHash, "b-race", 2)!!
        part2.writeBytes(byteArrayOf(1, 2, 3, 4))
        val committed = storeA.commitPageAndUpdateProgressIfDownloading(
            scopeHash = scope.scopeHash,
            bookId = "b-race",
            pageNumber = 2,
            extension = "jpg",
            partFile = part2,
            mediaType = "image/jpeg",
            width = 800,
            height = 1200,
            writtenBytes = 4L,
        )
        assertNotNull(committed)
        assertEquals(2, committed!!.second.downloadedPages)
        assertEquals(3, committed.second.lastReadPage)
        assertTrue(committed.second.readCompleted)

        // Deleting the book prevents in-flight page 3 from resurrecting bookDir or manifest.
        val part3 = storeA.createPagePartFileIfDownloading(scope.scopeHash, "b-race", 3)!!
        part3.writeBytes(byteArrayOf(9, 9, 9))
        storeB.deleteBook(scope.scopeHash, "b-race")
        val lateCommit = storeA.commitPageAndUpdateProgressIfDownloading(
            scopeHash = scope.scopeHash,
            bookId = "b-race",
            pageNumber = 3,
            extension = "jpg",
            partFile = part3,
            mediaType = "image/jpeg",
            width = 800,
            height = 1200,
            writtenBytes = 3L,
        )
        assertNull(lateCommit)
        assertFalse(storeA.bookDir(scope.scopeHash, "b-race").exists())
        assertFalse(part3.exists())
    }

    @Test
    fun legacyManifestWithoutParentBookIdDeserializesWithEmptyDefault() {
        val scope = OfflineScopeKey.from("https://manga.example.com", "u-legacy")
        val json = sampleManifest(scope, "b-legacy", "s-1", "Legacy Vol", 1.0).toJson()
        json.remove("parentBookId")
        val parsed = OfflineBookManifest.fromJson(json)
        assertNotNull(parsed)
        assertEquals("", parsed!!.parentBookId)
    }

    private fun sampleManifest(
        scope: OfflineScopeKey,
        bookId: String,
        seriesId: String,
        title: String,
        sort: Double,
    ) = OfflineBookManifest(
        scopeHash = scope.scopeHash,
        serverOrigin = scope.serverOrigin,
        userId = scope.userId,
        bookId = bookId,
        seriesId = seriesId,
        seriesTitle = "Test Series",
        bookTitle = title,
        bookNumberLabel = sort.toInt().toString(),
        bookNumberSort = sort,
        updatedAtMs = 1_700_000_000_000L,
    )
}
