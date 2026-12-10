package io.github.xjogger.fakekomga115.reader.data

import android.graphics.Rect
import java.io.IOException
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeout
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import io.github.xjogger.fakekomga115.selectPrefetchPages
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder

class ReaderPageStoreTest {
    @get:Rule val temporary = TemporaryFolder()
    private val book = ReaderBook("book", "series", "Volume", "1", 1)

    @Test
    fun lowBandwidthAndLosslessUseSeparateCachedFiles() = runBlocking {
        val requests = mutableListOf<PageCacheKey>()
        val store = ReaderPageStore(temporary.root, { true }) { key, _, transfer ->
            requests += key
            transfer(byteArrayOf(if (key.lowBw) 1 else 2).inputStream(), 1)
        }
        val page = ReaderPage(1, null)
        try {
            assertEquals(2, store.open(book, page).use { it.read() })
            store.lowBandwidth = true
            assertEquals(1, store.open(book, page).use { it.read() })
            store.lowBandwidth = false
            assertEquals(2, store.open(book, page).use { it.read() })
            store.lowBandwidth = true
            assertEquals(1, store.open(book, page).use { it.read() })
            assertEquals(listOf(PageCacheKey(book.id, 1, false), PageCacheKey(book.id, 1, true)), requests)
        } finally {
            store.close()
        }
    }

    @Test
    fun visible502RetriesSilently() = visiblePageRetry(502)

    @Test
    fun visible503RetriesSilently() = visiblePageRetry(503)

    private fun visiblePageRetry(status: Int) {
        runBlocking {
            var attempts = 0
            val delays = mutableListOf<Long>()
            val store = ReaderPageStore(temporary.root, { true }, { delays.add(it) }) { _, background, transfer ->
                assertEquals(false, background)
                if (++attempts == 1) throw ReaderHttpError(status, "TRANSIENT")
                transfer(byteArrayOf(42).inputStream(), 1)
            }
            try {
                val page = ReaderPage(1, null)
                repeat(2) { assertEquals(42, store.open(book, page).use { it.read() }) }
                assertEquals(2, attempts)
                assertEquals(listOf(400L), delays)
            } finally {
                store.close()
            }
        }
    }

    @Test
    fun prefetch502SurfacesFirstFailure() {
        assertPageFailure(background = true, expectedAttempts = 1)
    }

    @Test
    fun visibleRepeated502SurfacesSecondFailure() {
        assertPageFailure(background = false, expectedAttempts = 2)
    }

    private fun assertPageFailure(background: Boolean, expectedAttempts: Int) {
        runBlocking {
            var attempts = 0
            val store = ReaderPageStore(temporary.root, { true }, {}) { _, lowPriority, _ ->
                assertEquals(background, lowPriority)
                throw ReaderHttpError(502, "FAILURE_${++attempts}")
            }
            try {
                val page = ReaderPage(1, null)
                val failure = runCatching {
                    if (background) store.prefetch(book, page) else store.open(book, page).close()
                }.exceptionOrNull() as ReaderHttpError
                assertEquals(502, failure.status)
                assertEquals("FAILURE_$expectedAttempts", failure.code)
                assertEquals(expectedAttempts, attempts)
            } finally {
                store.close()
            }
        }
    }

    @Test
    fun cancellationDuringBackoffStopsVisibleRequest() {
        runBlocking {
            var attempts = 0
            val inBackoff = CompletableDeferred<Unit>()
            val store = ReaderPageStore(temporary.root, { true }, {
                inBackoff.complete(Unit)
                awaitCancellation()
            }) { _, _, _ ->
                attempts++
                throw ReaderHttpError(502, "TRANSIENT")
            }
            try {
                val load = launch { store.open(book, ReaderPage(1, null)).close() }
                withTimeout(5_000) {
                    inBackoff.await()
                    load.cancelAndJoin()
                }
                assertTrue(load.isCancelled)
                assertEquals(1, attempts)
                assertTrue(temporary.root.walkTopDown().none { it.isFile && it.extension == "part" })
            } finally {
                store.close()
            }
        }
    }

    @Test
    fun visibleRequestsPassActiveAndQueuedBackgroundRequests() {
        runBlocking {
            val backgroundStarted = Channel<Int>(Channel.UNLIMITED)
            val releaseBackground = CompletableDeferred<Unit>()
            val fetchCounts = mutableMapOf<Int, Int>()
            val pages = (1..3).map { ReaderPage(it, null) }
            val store = ReaderPageStore(temporary.root, { true }) { key, background, transfer ->
                val number = key.number
                synchronized(fetchCounts) {
                    fetchCounts[number] = (fetchCounts[number] ?: 0) + 1
                }
                if (background) {
                    backgroundStarted.send(number)
                    releaseBackground.await()
                }
                transfer(byteArrayOf(number.toByte()).inputStream(), 1)
            }
            try {
                // Page 1 occupies the single background permit; page 2 is queued behind it.
                val first = launch { store.prefetch(book, pages[0]) }
                assertEquals(1, withTimeout(5_000) { backgroundStarted.receive() })
                val queued = launch { store.prefetch(book, pages[1]) }
                withTimeout(5_000) { store.awaitBackgroundAttachedForTest(book, pages[1]) }

                // Foreground read for queued page 2 promotes out of background queue immediately,
                // and foreground read for unprefetched page 3 passes active background work too.
                assertEquals(2, withTimeout(5_000) { store.open(book, pages[1]).use { it.read() } })
                assertEquals(3, withTimeout(5_000) { store.open(book, pages[2]).use { it.read() } })
                queued.join()

                // Foreground read for active page 1 shares the in-flight fetch without starting a duplicate,
                // and cancelling the background caller does not interrupt the foreground caller.
                val visiblePage1 = async { store.open(book, pages[0]).use { it.read() } }
                withTimeout(5_000) { store.awaitForegroundAttachedForTest(book, pages[0]) }
                first.cancelAndJoin()
                releaseBackground.complete(Unit)
                assertEquals(1, withTimeout(5_000) { visiblePage1.await() })

                assertEquals(mapOf(1 to 1, 2 to 1, 3 to 1), synchronized(fetchCounts) { fetchCounts.toMap() })
            } finally {
                releaseBackground.complete(Unit)
                store.close()
            }
        }
    }

    @Test
    fun concurrentForegroundAndBackgroundShareSingleDownloadAndSurviveBackgroundCancel() = runBlocking {
        val fetchStarted = CompletableDeferred<Unit>()
        val allowFinish = CompletableDeferred<Unit>()
        val calls = AtomicInteger(0)
        val store = ReaderPageStore(temporary.root, { true }) { _, _, transfer ->
            calls.incrementAndGet()
            fetchStarted.complete(Unit)
            allowFinish.await()
            transfer(byteArrayOf(77, 88).inputStream(), 2)
        }
        val page = ReaderPage(2, null)
        try {
            val foreground = async { store.open(book, page).use { it.readBytes() } }
            withTimeout(5_000) { fetchStarted.await() }
            val background = launch { store.prefetch(book, page) }
            withTimeout(5_000) { store.awaitBackgroundAttachedForTest(book, page) }

            background.cancelAndJoin()
            allowFinish.complete(Unit)

            assertEquals(listOf(77.toByte(), 88.toByte()), withTimeout(5_000) { foreground.await().toList() })
            assertEquals(1, calls.get())
        } finally {
            allowFinish.complete(Unit)
            store.close()
        }
    }

    @Test
    fun backgroundHalfwayDownloadContinuesForForegroundAfterBackgroundCancels() = runBlocking {
        val started = CompletableDeferred<Unit>()
        val finish = CompletableDeferred<Unit>()
        val calls = AtomicInteger(0)
        val store = ReaderPageStore(temporary.root, { true }) { _, _, transfer ->
            calls.incrementAndGet()
            started.complete(Unit)
            finish.await()
            transfer(byteArrayOf(99).inputStream(), 1)
        }
        val page = ReaderPage(5, null)
        try {
            val bg = launch { store.prefetch(book, page) }
            withTimeout(5_000) { started.await() }

            val fg = async { store.open(book, page).use { it.read() } }
            withTimeout(5_000) { store.awaitForegroundAttachedForTest(book, page) }
            bg.cancelAndJoin()
            assertTrue(fg.isActive)
            finish.complete(Unit)

            assertEquals(99, withTimeout(5_000) { fg.await() })
            assertEquals(1, calls.get())
        } finally {
            finish.complete(Unit)
            store.close()
        }
    }

    @Test
    fun cancellingAllWaitersCancelsUnderlyingFetchAndRemovesPartFile() = runBlocking {
        val started = CompletableDeferred<Unit>()
        val cancelled = CompletableDeferred<Unit>()
        val store = ReaderPageStore(temporary.root, { true }) { _, _, transfer ->
            try {
                transfer(object : java.io.InputStream() {
                    override fun read(): Int = 1
                    override fun read(b: ByteArray, off: Int, len: Int): Int {
                        started.complete(Unit)
                        Thread.sleep(5)
                        b[off] = 1
                        return 1
                    }
                }, 1024 * 1024)
            } finally {
                cancelled.complete(Unit)
            }
        }
        val page = ReaderPage(3, null)
        try {
            val fg = launch { store.open(book, page).close() }
            withTimeout(5_000) { started.await() }
            val bg = launch { store.prefetch(book, page) }
            withTimeout(5_000) { store.awaitBackgroundAttachedForTest(book, page) }

            bg.cancelAndJoin()
            assertFalse(cancelled.isCompleted)
            fg.cancelAndJoin()
            withTimeout(5_000) { cancelled.await() }
            assertTrue(temporary.root.walkTopDown().none { it.isFile && it.extension == "part" })
        } finally {
            store.close()
        }
    }

    @Test
    fun selectPrefetchPagesSkipsMountedAdjacentPagesAndFillsQuota() {
        val pages = (1..10).map { ReaderPage(it, null) }
        assertEquals(listOf(3, 4, 5, 6), selectPrefetchPages(pages, currentPage = 1, skipPages = setOf(2)).map { it.number })
        assertEquals(listOf(5, 6, 7, 8), selectPrefetchPages(pages, currentPage = 2, skipPages = setOf(3, 4)).map { it.number })
        assertEquals(listOf(2, 3, 4, 5), selectPrefetchPages(pages, currentPage = 1, skipPages = setOf(1)).map { it.number })
        assertEquals(listOf(2, 3, 4, 5), selectPrefetchPages(pages, currentPage = 1, skipPages = emptySet()).map { it.number })
        assertEquals(listOf(9, 10), selectPrefetchPages(pages, currentPage = 7, skipPages = setOf(8)).map { it.number })
    }

    @Test
    fun activeDecodesDoNotHoldDownloadPermits() {
        runBlocking {
            val fetchStarted = Channel<Int>(Channel.UNLIMITED)
            val decoding = CountDownLatch(2)
            val unblock = CountDownLatch(1)
            val store = ReaderPageStore(temporary.root, { true }) { key, _, transfer ->
                val number = key.number
                transfer(byteArrayOf(number.toByte()).inputStream(), 1)
                fetchStarted.send(number)
            }
            try {
                val reads = (1..3).map { number ->
                    async {
                        store.read(book, ReaderPage(number, null)) {
                            decoding.countDown()
                            check(unblock.await(5, TimeUnit.SECONDS))
                            it.read()
                        }
                    }
                }
                withTimeout(5_000) { repeat(3) { fetchStarted.receive() } }
                val decodesStarted = withContext(Dispatchers.IO) { decoding.await(5, TimeUnit.SECONDS) }
                assertTrue(decodesStarted)
                assertEquals(4, withTimeout(5_000) {
                    store.open(book, ReaderPage(4, null)).use { it.read() }
                })
                unblock.countDown()
                assertEquals(listOf(1, 2, 3), reads.map { it.await() })
            } finally {
                unblock.countDown()
                store.close()
            }
        }
    }

    @Test
    fun rejectsMismatchedContentLengthAndEvictsFileAndDimensionsOnRetry() {
        runBlocking {
            var transfers = 0
            val page = ReaderPage(1, PageSize(20, 10)).apply {
                splitRegions[PageHalf.LEFT to true] = Rect(2, 0, 10, 10)
            }
            val store = ReaderPageStore(temporary.root, { true }) { _, _, transfer ->
                when (++transfers) {
                    1 -> transfer(byteArrayOf(1).inputStream(), 2)
                    2 -> transfer(byteArrayOf(2).inputStream(), 0)
                    3 -> transfer(byteArrayOf(3).inputStream(), -1)
                    else -> transfer(byteArrayOf(4).inputStream(), 1)
                }
            }
            try {
                repeat(2) {
                    val failure = runCatching { store.open(book, page).close() }.exceptionOrNull()
                    assertTrue(failure is IOException)
                }
                assertEquals(3, store.open(book, page).use { it.read() })
                val adjacent = ReaderPage(2, null)
                assertEquals(4, store.open(book, adjacent).use { it.read() })
                assertEquals(3, store.open(book, page).use { it.read() })
                assertEquals(4, transfers)

                store.evict(book, page)
                assertNull(page.size)
                assertTrue(page.splitRegions.isEmpty())
                assertEquals(4, store.open(book, page).use { it.read() })
                assertEquals(5, transfers)
            } finally {
                store.close()
            }
        }
    }

    @Test
    fun cancellingUnstartedLazyDownloadViaEvictOrCloseCompletesWaitersWithoutHanging() = runBlocking {
        for (mode in listOf("evict", "close")) {
            val fetchCalls = AtomicInteger(0)
            val page = ReaderPage(9, null)
            lateinit var store: ReaderPageStore
            store = ReaderPageStore(temporary.root, { true }) { _, _, transfer ->
                fetchCalls.incrementAndGet()
                transfer(byteArrayOf(7).inputStream(), 1)
            }
            store.beforeStartInFlightForTest = {
                // Cancel the LAZY job strictly before entry.job.start() is called!
                if (mode == "evict") {
                    store.evict(book, page)
                } else {
                    store.close()
                }
            }
            try {
                val failure = withTimeout(3_000) {
                    runCatching { store.open(book, page).use { it.read() } }.exceptionOrNull()
                }
                assertTrue("Expected CancellationException for $mode, got $failure", failure is CancellationException)
                assertEquals("Unstarted LAZY download should not invoke fetchPage on $mode", 0, fetchCalls.get())
            } finally {
                store.close()
            }
        }
    }

    @Test
    fun openCachedOnlyReturnsNullOnColdMissAndStreamsHitWithoutNetworkFetch() = runBlocking {
        val fetchCount = AtomicInteger(0)
        var sessionValid = true
        val payload = byteArrayOf(0x11, 0x22, 0x33, 0x44, 0x55)
        val store = ReaderPageStore(temporary.root, { sessionValid }) { _, _, transfer ->
            fetchCount.incrementAndGet()
            transfer(payload.inputStream(), payload.size.toLong())
        }
        val page = ReaderPage(1, null)
        try {
            // Cold miss: returns null immediately and never touches fetchPage.
            assertNull(store.openCachedOnly(book, page))
            assertEquals(0, fetchCount.get())

            // Warm cache via normal open() (1 fetch), then reset counter to verify zero fetches on openCachedOnly().
            assertEquals(payload.toList(), store.open(book, page).use { it.readBytes().toList() })
            assertEquals(1, fetchCount.get())
            fetchCount.set(0)

            // Hot hit: returns complete cached stream with fetchCount == 0.
            val cachedStream = store.openCachedOnly(book, page)
            assertTrue("Expected cached InputStream on hot hit", cachedStream != null)
            assertEquals(payload.toList(), cachedStream!!.use { it.readBytes().toList() })
            assertEquals(0, fetchCount.get())

            // Bandwidth separation + optional regular cache fallback when in lowBandwidth mode.
            store.lowBandwidth = true
            assertNull(store.openCachedOnly(book, page))
            assertEquals(0, fetchCount.get())
            val fallbackStream = store.openCachedOnly(book, page, fallbackToRegular = true)
            assertTrue("Expected fallback to regular cached file", fallbackStream != null)
            assertEquals(payload.toList(), fallbackStream!!.use { it.readBytes().toList() })
            assertEquals(0, fetchCount.get())
            store.lowBandwidth = false

            // Invalid session returns null without throwing or fetching.
            sessionValid = false
            assertNull(store.openCachedOnly(book, page))
            assertEquals(0, fetchCount.get())
            sessionValid = true

            // Closed store returns null without throwing or fetching.
            store.close()
            assertNull(store.openCachedOnly(book, page))
            assertEquals(0, fetchCount.get())
        } finally {
            store.close()
        }
    }
}
