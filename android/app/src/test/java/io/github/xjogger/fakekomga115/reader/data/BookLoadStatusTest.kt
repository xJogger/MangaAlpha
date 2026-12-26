package io.github.xjogger.fakekomga115.reader.data

import java.io.ByteArrayInputStream
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class BookLoadStatusTest {
    @Test
    fun lowBandwidthPromptRequiresBothThresholdsAndAnEligibleBook() {
        fun offer(
            bytes: Long = 1_572_864,
            elapsed: Long = 3_501,
            lowBandwidth: Boolean = false,
            dismissed: Boolean = false,
            local: Boolean = false,
        ) = shouldOfferOneShotLowBandwidth(bytes, elapsed, lowBandwidth, dismissed, local)

        assertTrue(offer())
        assertFalse(offer(bytes = 1_572_863))
        assertFalse(offer(elapsed = 3_500))
        assertFalse(offer(lowBandwidth = true))
        assertFalse(offer(dismissed = true))
        assertFalse(offer(local = true))
    }

    @Test
    fun originalPageUsesRawAndFallsBackOnlyFor404() = runBlocking {
        val paths = mutableListOf<String>()
        val raw = "/api/v1/books/book%20id/pages/2/raw?updateProgress=false"
        val lossless = "/api/v1/books/book%20id/pages/2?updateProgress=false&low_bw=0"
        assertEquals("/api/v1/books/book%20id/pages/2?updateProgress=false&low_bw=1", pageImagePath("book id", 2, true))
        val image = withOriginalPagePath("book id", 2) {
            paths += it
            if (it == raw) throw ReaderHttpError(404, "NOT_FOUND")
            "original"
        }
        assertEquals("original", image)
        assertEquals(listOf(raw, lossless), paths)
        paths.clear()
        val rawImage = withOriginalPagePath("book id", 2) {
            paths += it
            "original"
        }
        assertEquals("original", rawImage)
        assertEquals(listOf(raw), paths)
        paths.clear()
        val error = runCatching {
            withOriginalPagePath("book id", 2) {
                paths += it
                throw ReaderHttpError(403, "FORBIDDEN")
            }
        }.exceptionOrNull()
        assertEquals(403, (error as ReaderHttpError).status)
        assertEquals(listOf(raw), paths)
    }

    @Test
    fun parsesServerFieldsAndDisplaysBytesAndProvider() {
        val status = BookLoadStatus(JSONObject("""
            {
                "active":true, "bookId":"book", "stage":"downloading", "provider":"webdav",
                "message":"", "pageNumber":4, "bytesLoaded":524288, "bytesTotal":1048576,
                "pagesFound":6, "elapsedMs":2900
            }
        """.trimIndent()))
        assertEquals(BookLoadStatus(true, "book", "downloading", "", "webdav", 4, 524288, 1048576, 6, 2900), status)
        val display = loadProgressDisplay("正在打开漫画…", status, 1100)
        assertEquals("WebDAV 串流", display.provider)
        assertEquals("正在从网络源拉取数据分块…", display.message)
        assertEquals(.5f, display.fraction)
        assertEquals("50% · 512.0 KiB / 1.0 MiB", display.bytes)
        assertEquals("已发现 6 页 · 2 秒", display.context)

        val localizedEn = display.localized("en")
        assertEquals("WebDAV Stream", localizedEn.provider)
        assertEquals("Fetching remote chunks…", localizedEn.message)
        assertEquals("6 pages found · 2s", localizedEn.context)

        assertEquals("Google Drive", loadProviderLabel("gdrive"))
        assertEquals("远端 MangaAlpha", loadProviderLabel("remote_ma"))
        assertEquals("Suwayomi", loadProviderLabel("suwayomi"))
        assertEquals(
            "Remote MangaAlpha",
            loadProgressDisplay("正在加载漫画页面…", status.copy(provider = "remote_ma"), 2000).localized("en").provider,
        )
    }

    @Test
    fun idleResponsesAndMissingTotalsRemainIndeterminate() {
        val status = BookLoadStatus(JSONObject("""{"active":false,"bookId":"book","stage":"idle"}"""))
        val idle = loadProgressDisplay("正在打开漫画…", status, 800)
        assertEquals("正在打开漫画…", idle.message)
        assertNull(idle.provider)
        assertNull(idle.fraction)
        val active = status.copy(active = true, stage = "indexing", message = "正在读取索引", provider = "local", pagesFound = 8)
        assertEquals("正在读取索引", loadProgressDisplay("", active, 1000).message)
        val transfer = loadProgressDisplay("", active, 1000, PageTransfer(1024, -1))
        assertEquals("正在接收漫画页面…", transfer.message)
        assertEquals("本地归档", transfer.provider)
        assertEquals("1.0 KiB", transfer.bytes)
        assertNull(transfer.fraction)
    }

    @Test
    fun transferReportsStartAndCompletionWithoutRepeatingEof() {
        val reports = mutableListOf<PageTransfer>()
        val data = ByteArrayInputStream(ByteArray(9)).withByteProgress(9) { loaded, total ->
            reports += PageTransfer(loaded, total)
        }
        val buffer = ByteArray(3)
        repeat(5) { data.read(buffer) }
        assertEquals(listOf(PageTransfer(3, 9), PageTransfer(9, 9)), reports)
    }

    @Test
    fun pollingCancelsBeforeRevealAndDuringInFlightRequest() = runBlocking {
        val tooFast = launch { pollLoadStatus({ error("unexpected request") }) { error("unexpected progress") } }
        delay(20)
        tooFast.cancelAndJoin()

        val started = CompletableDeferred<Unit>()
        val cancelled = CompletableDeferred<Unit>()
        val updates = mutableListOf<BookLoadStatus?>()
        val job = launch {
            pollLoadStatus({
                try {
                    started.complete(Unit)
                    awaitCancellation()
                } finally {
                    cancelled.complete(Unit)
                }
            }, updates::add)
        }
        withTimeout(2000) { started.await() }
        assertEquals(listOf<BookLoadStatus?>(null), updates)
        job.cancelAndJoin()
        assertTrue(cancelled.isCompleted)
        assertEquals(1, updates.size)
    }
}
