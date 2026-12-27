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

    @Test
    fun pinnedVisiblePagesSurviveLruEvictionAndAggressiveTrimMemoryUntilUnpinned() = runBlocking {
        val tenBytes = ByteArray(10) { it.toByte() }
        val fetchCounts = mutableMapOf<Int, Int>()
        val store = ReaderPageStore.forCacheLimitTest(
            cacheDir = temporary.root,
            maxCacheBytes = 25L, // fits at most 2 pages (20 bytes)
        ) { key, _, transfer ->
            synchronized(fetchCounts) {
                fetchCounts[key.number] = (fetchCounts[key.number] ?: 0) + 1
            }
            transfer(tenBytes.inputStream(), tenBytes.size.toLong())
        }
        val pages = (1..5).map { ReaderPage(it, null) }
        try {
            // Load pages 1 and 2 (double-page spread visible), pin both (page 1 pinned twice to verify refcount).
            assertEquals(10, store.open(book, pages[0]).use { it.readBytes().size })
            assertEquals(10, store.open(book, pages[1]).use { it.readBytes().size })
            store.pinPage(book.id, 1)
            store.pinPage(book.id, 1)
            store.pinPage(book.id, 2)
            assertEquals(2, store.pinnedRefCount(book.id, 1))
            assertEquals(1, store.pinnedRefCount(book.id, 2))
            assertTrue(store.isPagePinned(book.id, 1))
            assertTrue(store.isPagePinned(book.id, 2))

            // Load unpinned pages 3 & 4 -> exceeds 25B cap; unpinned page 3 is evicted while pinned 1 & 2 survive!
            assertEquals(10, store.open(book, pages[2]).use { it.readBytes().size })
            assertEquals(10, store.open(book, pages[3]).use { it.readBytes().size })
            assertTrue("Pinned page 1 must survive LRU eviction", store.hasCached(book, pages[0]))
            assertTrue("Pinned page 2 must survive LRU eviction", store.hasCached(book, pages[1]))
            assertFalse("Oldest unpinned page 3 should be evicted under LRU cap", store.hasCached(book, pages[2]))

            // Aggressive trimMemory(true) (0B target) must STILL spare pinned visible pages 1 & 2, evicting unpinned 4.
            store.trimMemory(aggressive = true)
            assertTrue("Pinned page 1 must survive aggressive trimMemory", store.hasCached(book, pages[0]))
            assertTrue("Pinned page 2 must survive aggressive trimMemory", store.hasCached(book, pages[1]))
            assertFalse("Unpinned page 4 must be evicted by aggressive trimMemory", store.hasCached(book, pages[3]))

            // One unpin on double-pinned page 1 keeps refcount = 1 (still protected!).
            store.unpinPage(book.id, 1)
            assertEquals(1, store.pinnedRefCount(book.id, 1))
            store.trimMemory(aggressive = true)
            assertTrue("Page 1 with remaining refcount 1 must stay pinned", store.hasCached(book, pages[0]))

            // Symmetric final unpin of pages 1 & 2 releases refcounts to 0 and allows normal eviction.
            store.unpinPage(book.id, 1)
            store.unpinPage(book.id, 2)
            assertEquals(0, store.pinnedRefCount(book.id, 1))
            assertEquals(0, store.pinnedRefCount(book.id, 2))
            assertFalse(store.isPagePinned(book.id, 1))
            assertFalse(store.isPagePinned(book.id, 2))
            store.trimMemory(aggressive = true)
            assertFalse("Unpinned page 1 must be evictable after symmetric unpin", store.hasCached(book, pages[0]))
            assertFalse("Unpinned page 2 must be evictable after symmetric unpin", store.hasCached(book, pages[1]))
        } finally {
            store.close()
        }
    }

    @Test
    fun slidingPrefetchWindowCancelsOnlySlidOutPageAndReusesOverlappingInFlightFetches() = runBlocking {
        val page1Started = CompletableDeferred<Unit>()
        val page1Cancelled = CompletableDeferred<Unit>()
        val page2Started = CompletableDeferred<Unit>()
        val page2Cancelled = AtomicInteger(0)
        val releaseDownloads = CompletableDeferred<Unit>()
        val fetchCounts = mutableMapOf<Int, Int>()
        val pages = (1..7).map { ReaderPage(it, null) }

        val store = ReaderPageStore(temporary.root, { true }) { key, _, transfer ->
            val num = key.number
            synchronized(fetchCounts) {
                fetchCounts[num] = (fetchCounts[num] ?: 0) + 1
            }
            if (num == 1) {
                page1Started.complete(Unit)
                try {
                    awaitCancellation()
                } finally {
                    page1Cancelled.complete(Unit)
                }
            } else if (num == 2) {
                page2Started.complete(Unit)
                try {
                    releaseDownloads.await()
                } catch (cancel: CancellationException) {
                    page2Cancelled.incrementAndGet()
                    throw cancel
                }
                transfer(byteArrayOf(num.toByte()).inputStream(), 1)
            } else {
                releaseDownloads.await()
                transfer(byteArrayOf(num.toByte()).inputStream(), 1)
            }
        }
        try {
            // 1. Initial sliding window: [1, 2, 3, 4, 5] -> page 1 starts first deterministically.
            val firstUpdate = store.updatePrefetchWindow(
                book = book,
                targets = (1..5).map { PrefetchWindowTarget(pages[it - 1]) },
                activeWindowPages = (1..5).toSet(),
            )
            assertEquals(setOf(1, 2, 3, 4, 5), firstUpdate.startedPages)
            assertTrue(firstUpdate.cancelledPages.isEmpty())
            withTimeout(5_000) { page1Started.await() }

            // 2. Slide window forward: [2, 3, 4, 5, 6] -> cancels active page 1, keeps [2..5], adds 6.
            val secondUpdate = store.updatePrefetchWindow(
                book = book,
                targets = (2..6).map { PrefetchWindowTarget(pages[it - 1]) },
                activeWindowPages = (2..6).toSet(),
            )
            assertEquals("Only slid-out page 1 must be cancelled", setOf(1), secondUpdate.cancelledPages)
            assertEquals("Overlap pages [2..5] must be preserved untouched", setOf(2, 3, 4, 5), secondUpdate.keptPages)
            assertEquals("Only newly entered page 6 must be started", setOf(6), secondUpdate.startedPages)

            // Wait for page 1 cancellation and page 2 to become actively in-flight.
            withTimeout(5_000) { page1Cancelled.await() }
            withTimeout(5_000) { page2Started.await() }

            // 3. Slide again while page 2 is mid-flight: [2, 3, 4, 5, 7] -> keeps active page 2 untouched!
            val thirdUpdate = store.updatePrefetchWindow(
                book = book,
                targets = listOf(2, 3, 4, 5, 7).map { PrefetchWindowTarget(pages[it - 1]) },
                activeWindowPages = setOf(2, 3, 4, 5, 7),
            )
            assertEquals(setOf(6), thirdUpdate.cancelledPages)
            assertEquals(setOf(2, 3, 4, 5), thirdUpdate.keptPages)
            assertEquals(setOf(7), thirdUpdate.startedPages)
            assertEquals("In-flight overlapping page 2 must NOT be cancelled", 0, page2Cancelled.get())

            releaseDownloads.complete(Unit)

            // Wait for all remaining window pages [2, 3, 4, 5, 7] to cache cleanly.
            val expectedCached = listOf(2, 3, 4, 5, 7)
            val deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(5)
            while (System.nanoTime() < deadline && expectedCached.any { !store.hasCached(book, pages[it - 1]) }) {
                Thread.sleep(10)
            }
            for (p in expectedCached) {
                assertTrue("Page $p should be cached after sliding window completion", store.hasCached(book, pages[p - 1]))
                assertEquals("Overlap page $p must be fetched strictly once", 1, synchronized(fetchCounts) { fetchCounts[p] })
            }
            assertEquals(0, page2Cancelled.get())
            assertEquals(1, synchronized(fetchCounts) { fetchCounts[1] })
            assertEquals(null, synchronized(fetchCounts) { fetchCounts[6] })
        } finally {
            releaseDownloads.complete(Unit)
            store.close()
        }
    }

    @Test
    fun failedPageRecordsStructuredStateAndForbidsImplicitRetryUntilExplicitRetryOrWindowReentry() = runBlocking {
        val failPage3 = AtomicInteger(1)
        val fetchCounts = mutableMapOf<Int, Int>()
        val pages = (1..10).map { ReaderPage(it, null) }

        val store = ReaderPageStore(temporary.root, { true }, retryDelay = {}) { key, _, transfer ->
            val num = key.number
            synchronized(fetchCounts) {
                fetchCounts[num] = (fetchCounts[num] ?: 0) + 1
            }
            if (num == 3 && failPage3.get() > 0) {
                throw ReaderHttpError(500, "SERVER_ERROR")
            }
            transfer(byteArrayOf(num.toByte()).inputStream(), 1)
        }
        try {
            // 1. Prefetch window containing failing page 3 -> records PageLoadState.Failed(HTTP, 500).
            store.updatePrefetchWindow(
                book = book,
                targets = listOf(PrefetchWindowTarget(pages[2])),
                activeWindowPages = setOf(2, 3, 4, 5),
            )
            val deadline1 = System.nanoTime() + TimeUnit.SECONDS.toNanos(5)
            while (System.nanoTime() < deadline1 && store.pageState(book.id, 3) !is PageLoadState.Failed) {
                Thread.sleep(10)
            }
            val failed3 = store.pageState(book.id, 3) as PageLoadState.Failed
            assertEquals(PageFailureKind.HTTP, failed3.kind)
            assertEquals(500, failed3.statusCode)
            assertEquals(1, synchronized(fetchCounts) { fetchCounts[3] })

            // Also mark page 4 as decode-failed (simulating viewer decode failure).
            store.markPageFailed(book.id, 4, IOException("Unsupported image"))
            val failed4 = store.pageState(book.id, 4) as PageLoadState.Failed
            assertEquals(PageFailureKind.DECODE, failed4.kind)

            // 2. Repeated sliding-window updates while pages 3 & 4 remain resident MUST NOT implicitly retry!
            repeat(3) {
                val res = store.updatePrefetchWindow(
                    book = book,
                    targets = listOf(PrefetchWindowTarget(pages[2]), PrefetchWindowTarget(pages[3])),
                    activeWindowPages = setOf(2, 3, 4, 5),
                )
                assertEquals(setOf(3, 4), res.skippedFailedPages)
                assertTrue(res.startedPages.isEmpty())
            }
            assertEquals("Failed page 3 must never implicitly retry while in window", 1, synchronized(fetchCounts) { fetchCounts[3] })

            // 3. Explicit retry via evict() clears page 4 failure and allows immediate reload.
            store.evict(book, pages[3])
            assertEquals(PageLoadState.Idle, store.pageState(book.id, 4))

            // 4. Sliding window completely past page 3 clears its failure so re-entering allows loading again.
            failPage3.set(0)
            store.updatePrefetchWindow(
                book = book,
                targets = listOf(PrefetchWindowTarget(pages[8])),
                activeWindowPages = setOf(8, 9, 10),
            )
            assertEquals("Leaving window must reset failed state for future re-entry", PageLoadState.Idle, store.pageState(book.id, 3))

            val reentry = store.updatePrefetchWindow(
                book = book,
                targets = listOf(PrefetchWindowTarget(pages[2])),
                activeWindowPages = setOf(2, 3, 4),
            )
            assertEquals(setOf(3), reentry.startedPages)
            val deadline2 = System.nanoTime() + TimeUnit.SECONDS.toNanos(5)
            while (System.nanoTime() < deadline2 && !store.hasCached(book, pages[2])) {
                Thread.sleep(10)
            }
            assertTrue(store.hasCached(book, pages[2]))
            assertEquals(PageLoadState.Ready, store.pageState(book.id, 3))
            assertEquals(2, synchronized(fetchCounts) { fetchCounts[3] })
        } finally {
            store.close()
        }
    }

    @Test
    fun selectSlidingPrefetchPagesIncludesForwardAndBackwardWindowExcludingSkipped() {
        val pages = (1..10).map { ReaderPage(it, null) }
        assertEquals(
            listOf(6, 7, 8, 9, 4),
            selectSlidingPrefetchPages(pages, currentPage = 5, skipPages = setOf(5)).map { it.number },
        )
        assertEquals(
            listOf(7, 8, 9, 10, 4),
            selectSlidingPrefetchPages(pages, currentPage = 5, skipPages = setOf(5, 6)).map { it.number },
        )
        assertEquals(
            listOf(2, 3, 4, 5),
            selectSlidingPrefetchPages(pages, currentPage = 1, skipPages = setOf(1)).map { it.number },
        )
    }
}
